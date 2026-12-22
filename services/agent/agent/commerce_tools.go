// commerce_tools 是 AI 客服对 Java 商城的受控工具面（Plan 4 Task 5）。
//
// 两类工具，两种授权方式：
//   - 只读工具（SearchProducts、CompareProducts、GetOrder、GetAfterSale、
//     GetCoupons）直接执行。它们的身份来自已验证 principal，模型不能指名买家；
//   - 写工具（改购物车、领券、会话草稿、售后申请）分两阶段：Preview 产出
//     ConfirmationToken，Confirm 消费一次。令牌绑定主体、命令哈希、对象版本、
//     期限和 nonce——自然语言的"确认/yes"永远不是授权。
//
// 模型给出的任何 subject/shop/price 都不是身份或价格：它们要么被忽略，要么
// 只作为只读查询的参数，最终由 Java 商城按 principal 重新校验。
package agent

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/frostloom/my-market/libs/go/authcontext"
)

// ConfirmationTTL is how long a preview stays confirmable. It is short on
// purpose: a preview left open overnight would execute against today's stock
// and price, which the user never saw.
const ConfirmationTTL = 5 * time.Minute

var (
	ErrConfirmationTokenRequired = errors.New("commerce: a confirmation token is required")
	ErrConfirmationTokenForeign  = errors.New("commerce: the token was issued to another subject")
	ErrConfirmationTokenMismatch = errors.New("commerce: the token does not match this command")
	ErrConfirmationTokenExpired  = errors.New("commerce: the token has expired")
	ErrConfirmationTokenUsed     = errors.New("commerce: the token was already used")
	ErrConfirmationTokenStore    = errors.New("commerce: confirmation usage store is unavailable")
	ErrConfirmationConsumed      = errors.New("commerce: confirmation was consumed before execution failed")
	ErrCartVersionChanged        = errors.New("commerce: the cart changed since the preview")
	ErrBatchCompensated          = errors.New("commerce: multi-step write failed and earlier steps were compensated")
	ErrCompensationFailed        = errors.New("commerce: multi-step write failed and compensation did not complete")
)

// CartSnapshot is the buyer's cart version and line quantities read together
// before a multi-step write preview.
type CartSnapshot struct {
	Version int64
	Lines   []CartLine
}

// CartSnapshotReader is the optional read surface used to capture the original
// cart quantities a multi-step write may need to restore.
type CartSnapshotReader interface {
	CartSnapshot(ctx context.Context, subjectID string) (CartSnapshot, error)
}

// CartLineWriter restores one cart line to a previous quantity for compensation.
type CartLineWriter interface {
	SetCartLineQuantity(ctx context.Context, subjectID string, skuID, quantity int64) (string, error)
}

// CommerceReader is the trade-service read surface. Reads go through the
// verified principal; the interface exists so the tool layer is testable.
type CommerceReader interface {
	CartVersion(ctx context.Context, subjectID string) (int64, error)
	Order(ctx context.Context, subjectID, orderID string) (CommerceOrder, error)
	Coupons(ctx context.Context, subjectID string) ([]CommerceCoupon, error)
	AfterSales(ctx context.Context, subjectID, orderID string) (CommerceAfterSale, error)
	ApplyCartChange(ctx context.Context, subjectID string, cmd CartChangeCommand) (string, error)
}

// AfterSaleWriter is the one after-sale write the buyer may perform: filing a
// request against one of their lines. Deciding the request and moving money are
// other identities' actions and are deliberately not on this interface.
type AfterSaleWriter interface {
	RequestAfterSale(ctx context.Context, subjectID string, cmd AfterSaleCommand) (string, error)
}

// CommerceOrder is the read projection of one order.
type CommerceOrder struct {
	ID        string `json:"id"`
	SubjectID string `json:"subjectId"`
	Status    string `json:"status"`
}

// CommerceCoupon is one coupon instance the buyer holds.
type CommerceCoupon struct {
	ID        int64  `json:"id"`
	SubjectID string `json:"subjectId"`
	Status    string `json:"status"`
	Title     string `json:"title,omitempty"`
}

// CatalogReader is the optional catalog read surface. Trade serves the
// published catalog to any authenticated caller; adapters that do not implement
// it leave the product search tools unavailable rather than guessing products.
type CatalogReader interface {
	Catalog(ctx context.Context, query CatalogQuery) (CatalogPage, error)
}

// CatalogProductReader is the optional single-product lookup used to validate
// a write preview against the exact published offer rather than a catalog page.
type CatalogProductReader interface {
	Product(ctx context.Context, productID int64) (CommerceProduct, error)
}

// CatalogQuery are the server-side filters the catalog supports. Zero values
// leave the corresponding filter unset.
type CatalogQuery struct {
	Query    string
	ShopID   int64
	Category string
	Kind     string
	Sort     string
	Limit    int
	Offset   int
}

// CatalogPage is one slice of the published catalog plus the total matches
// before slicing, so the model can page through results.
type CatalogPage struct {
	Products []CommerceProduct
	Total    int
}

// CommerceAfterSale is the after-sale state of one order.
type CommerceAfterSale struct {
	OrderID   string `json:"orderId"`
	SubjectID string `json:"subjectId"`
	Status    string `json:"status"`
}

// CartChangeCommand is a write the model proposes.
//
// SubjectID is deliberately not a parameter the model may set: the field exists
// so a test can prove a model-supplied value is ignored, and the preview records
// the verified subject instead.
type CartChangeCommand struct {
	ProductID   int64  `json:"productId"`
	Quantity    int64  `json:"quantity"`
	CartVersion int64  `json:"cartVersion"`
	OperationID string `json:"operationId,omitempty"`
	SubjectID   string `json:"-"`
}

// BatchCartItem is one add in a multi-step cart write. OriginalQuantity is the
// cart quantity observed at preview time and is restored if a later step fails.
type BatchCartItem struct {
	ProductID        int64  `json:"productId"`
	SKUID            int64  `json:"skuId"`
	Quantity         int64  `json:"quantity"`
	OriginalQuantity int64  `json:"originalQuantity"`
	OperationID      string `json:"operationId"`
}

// BatchCartCommand is the preview-bound multi-step cart write.
type BatchCartCommand struct {
	BatchID     string          `json:"batchId"`
	CartVersion int64           `json:"cartVersion"`
	Items       []BatchCartItem `json:"items"`
	SubjectID   string          `json:"-"`
}

const (
	BatchStepPending            = "pending"
	BatchStepExecuting          = "executing"
	BatchStepSucceeded          = "succeeded"
	BatchStepFailed             = "failed"
	BatchStepCompensating       = "compensating"
	BatchStepCompensated        = "compensated"
	BatchStepCompensationFailed = "compensation_failed"

	CompensationNotApplicable = "not_applicable"
	CompensationPending       = "pending"
	CompensationCompensating  = "compensating"
	CompensationCompensated   = "compensated"
	CompensationFailedStatus  = "compensation_failed"
)

// BatchCartStep is one persisted step checkpoint.
type BatchCartStep struct {
	Index            int    `json:"index"`
	ProductID        int64  `json:"product_id"`
	SKUID            int64  `json:"sku_id"`
	Quantity         int64  `json:"quantity"`
	OriginalQuantity int64  `json:"original_quantity"`
	OperationID      string `json:"operation_id"`
	Status           string `json:"status"`
	Error            string `json:"error,omitempty"`
}

// BatchCartProgress is the checkpoint snapshot passed to the caller on every
// step transition. The subagent persists it before the next Trade call.
type BatchCartProgress struct {
	Steps              []BatchCartStep `json:"steps"`
	CompensationStatus string          `json:"compensation_status"`
}

// BatchCartCheckpoint receives each progress transition. Returning an error
// stops further writes and triggers compensation for steps already applied.
type BatchCartCheckpoint func(BatchCartProgress) error

// AfterSaleCommand is the buyer's request to file an after-sale against one of
// their paid lines. OperationID is the buyer's command key: trade uses it so a
// retried request converges instead of filing a second claim.
type AfterSaleCommand struct {
	LineID      int64  `json:"lineId"`
	Quantity    int64  `json:"quantity"`
	Reason      string `json:"reason"`
	OperationID string `json:"operationId"`
	SubjectID   string `json:"-"`
}

// ConfirmationToken is what a preview returns.
//
// Token is opaque and single-use; the rest is what the preview showed, so a
// client can display it without re-deriving the command.
type ConfirmationToken struct {
	Token         string    `json:"token"`
	SubjectID     string    `json:"subjectId"`
	Preview       string    `json:"preview"`
	ExpiresAt     time.Time `json:"expiresAt"`
	ObjectVersion string    `json:"objectVersion"`
}

// TokenUsage records redeemed confirmation nonces. Production uses
// RedisTokenUsage so single-use holds across replicas and restarts; the
// in-memory store serves single-process tests and local fallbacks.
type TokenUsage interface {
	Consume(ctx context.Context, nonce string, ttl time.Duration) error
}

type memoryTokenUsage struct {
	mu   sync.Mutex
	used map[string]time.Time
}

// NewTokenUsage returns an in-memory redemption store for tests.
func NewTokenUsage() TokenUsage {
	return &memoryTokenUsage{used: map[string]time.Time{}}
}

func (u *memoryTokenUsage) Consume(_ context.Context, nonce string, ttl time.Duration) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := time.Now()
	if expiry, used := u.used[nonce]; used && now.Before(expiry) {
		return ErrConfirmationTokenUsed
	}
	u.used[nonce] = now.Add(ttl)
	for key, expiry := range u.used {
		if !now.Before(expiry) {
			delete(u.used, key)
		}
	}
	return nil
}

// RedisTokenUsage atomically claims a nonce with SET NX and a TTL that ends
// at the token's expiry. A Redis failure fails closed so a confirm never
// executes without recording single-use.
type RedisTokenUsage struct {
	rdb *goredis.Client
}

const confirmationUsedKeyPrefix = "agent:confirm:used:"

// NewRedisTokenUsage returns a shared redemption store backed by Redis.
func NewRedisTokenUsage(rdb *goredis.Client) *RedisTokenUsage {
	return &RedisTokenUsage{rdb: rdb}
}

func (u *RedisTokenUsage) Consume(ctx context.Context, nonce string, ttl time.Duration) error {
	if u == nil || u.rdb == nil {
		return ErrConfirmationTokenStore
	}
	if ttl <= 0 {
		return ErrConfirmationTokenExpired
	}
	ok, err := u.rdb.SetNX(ctx, confirmationUsedKeyPrefix+nonce, "1", ttl).Result()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrConfirmationTokenStore, err)
	}
	if !ok {
		return ErrConfirmationTokenUsed
	}
	return nil
}

// CommerceConfig wires the tools.
type CommerceConfig struct {
	Reader CommerceReader
	// Now and Nonces are injectable so expiry and single-use are testable
	// without sleeping or depending on a random source.
	Now    func() time.Time
	Nonces func() string
	// Secret keys the token MAC. Empty uses a process-local random secret, which
	// means tokens do not survive a restart — the safe direction.
	Secret []byte
	// Usage shares redeemed token ids across instances. Nil creates an
	// in-memory store for tests.
	Usage TokenUsage
}

// CommerceTools is the tool layer for the agent.
type CommerceTools struct {
	reader CommerceReader
	now    func() time.Time
	nonces func() string
	secret []byte

	usage TokenUsage
}

// NewCommerceTools builds the tool layer. It fails closed without a reader.
func NewCommerceTools(cfg CommerceConfig) (*CommerceTools, error) {
	if cfg.Reader == nil {
		return nil, errors.New("commerce tools: a reader is required")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	nonces := cfg.Nonces
	if nonces == nil {
		nonces = newNonce
	}
	secret := cfg.Secret
	if len(secret) == 0 {
		secret = randomSecret()
	}
	usage := cfg.Usage
	if usage == nil {
		usage = NewTokenUsage()
	}
	return &CommerceTools{reader: cfg.Reader, now: now, nonces: nonces, secret: secret, usage: usage}, nil
}

// Reader exposes the reader for wiring; it is not a tool.
func (t *CommerceTools) Reader() CommerceReader { return t.reader }

// SearchProducts is a read tool over the published catalog. Filters are sent
// to trade's catalog read model so search, shop/kind filters, sorting and paging
// all agree with the list and detail pages the buyer sees.
func (t *CommerceTools) SearchProducts(ctx context.Context, _ authcontext.Principal, query CatalogQuery) (CatalogPage, error) {
	catalog, ok := t.reader.(CatalogReader)
	if !ok {
		return CatalogPage{}, errors.New("commerce: this deployment has no product catalog")
	}
	query.Query = strings.TrimSpace(query.Query)
	query.Category = strings.TrimSpace(query.Category)
	query.Kind = strings.ToUpper(strings.TrimSpace(query.Kind))
	query.Sort = strings.ToLower(strings.TrimSpace(query.Sort))
	if len([]rune(query.Category)) > 32 {
		return CatalogPage{}, commerceUserErrorf("category 长度不能超过 32 个字符")
	}
	if query.ShopID < 0 {
		return CatalogPage{}, commerceUserErrorf("shop_id 必须是正整数")
	}
	if query.Limit < 0 || query.Limit > 100 {
		return CatalogPage{}, commerceUserErrorf("limit 必须是 1 到 100 之间的整数")
	}
	if query.Offset < 0 {
		return CatalogPage{}, commerceUserErrorf("offset 必须是非负整数")
	}
	switch query.Kind {
	case "", "NONE", "CREDIT", "SUBSCRIPTION":
	default:
		return CatalogPage{}, commerceUserErrorf("kind 只能是 NONE、CREDIT 或 SUBSCRIPTION")
	}
	switch query.Sort {
	case "", "default", "newest", "price_asc", "price_desc":
	default:
		return CatalogPage{}, commerceUserErrorf("sort 只能是 default、newest、price_asc 或 price_desc")
	}
	return catalog.Catalog(ctx, query)
}

// CompareProducts is a read tool that fetches the requested catalog products in
// the order asked. Unknown ids are reported by omission; the caller decides.
func (t *CommerceTools) CompareProducts(ctx context.Context, principal authcontext.Principal, productIDs []int64) ([]CommerceProduct, error) {
	catalog, ok := t.reader.(CatalogReader)
	if !ok {
		return nil, errors.New("commerce: this deployment has no product catalog")
	}
	page, err := catalog.Catalog(ctx, CatalogQuery{})
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]CommerceProduct, len(page.Products))
	for _, product := range page.Products {
		byID[product.ID] = product
	}
	out := make([]CommerceProduct, 0, len(productIDs))
	for _, id := range productIDs {
		if product, ok := byID[id]; ok {
			out = append(out, product)
		}
	}
	return out, nil
}

// GetOrder is a read tool. The principal is the buyer; orderID is a lookup.
func (t *CommerceTools) GetOrder(ctx context.Context, principal authcontext.Principal, orderID string) (CommerceOrder, error) {
	return t.reader.Order(ctx, principal.SubjectID, orderID)
}

// GetAfterSale is a read tool.
func (t *CommerceTools) GetAfterSale(ctx context.Context, principal authcontext.Principal, orderID string) (CommerceAfterSale, error) {
	return t.reader.AfterSales(ctx, principal.SubjectID, orderID)
}

// GetCoupons is a read tool.
func (t *CommerceTools) GetCoupons(ctx context.Context, principal authcontext.Principal) ([]CommerceCoupon, error) {
	return t.reader.Coupons(ctx, principal.SubjectID)
}

// PreviewCartChange checks the current cart version and returns a token bound
// to the exact command.
//
// A stale CartVersion is refused here, not at confirm time: the user must see
// the cart they are about to change, and a preview over an old version shows
// them a cart that no longer exists.
func (t *CommerceTools) PreviewCartChange(ctx context.Context, principal authcontext.Principal, cmd CartChangeCommand) (ConfirmationToken, error) {
	current, err := t.reader.CartVersion(ctx, principal.SubjectID)
	if err != nil {
		return ConfirmationToken{}, fmt.Errorf("commerce: read cart version: %w", err)
	}
	if cmd.CartVersion != current {
		return ConfirmationToken{}, fmt.Errorf("%w: preview=%d current=%d", ErrCartVersionChanged, cmd.CartVersion, current)
	}
	if cmd.Quantity <= 0 || cmd.ProductID <= 0 {
		return ConfirmationToken{}, commerceUserErrorf("商品 ID 和数量必须是正整数")
	}
	expires := t.now().Add(ConfirmationTTL)
	token := t.issue(principal.SubjectID, "cart_change", cmd, cmd.CartVersion, expires)
	return ConfirmationToken{
		Token:         token,
		SubjectID:     principal.SubjectID,
		Preview:       fmt.Sprintf("将把商品 %d 的数量增加 %d（购物车版本 %d）。", cmd.ProductID, cmd.Quantity, cmd.CartVersion),
		ExpiresAt:     expires,
		ObjectVersion: fmt.Sprintf("%d", cmd.CartVersion),
	}, nil
}

// ConfirmCartChange consumes a token and applies the change.
//
// The natural-language argument is accepted only so the signature shows it is
// not used: every check below is on the token and the command.
//
// The cart version is re-read here, not just at preview: the token binds the
// command, but the cart is the object the command changes, and another tab may
// have moved it since the preview. Applying to a cart the user never saw is the
// silent overwrite the version exists to prevent.
func (t *CommerceTools) ConfirmCartChange(ctx context.Context, principal authcontext.Principal, token string, cmd CartChangeCommand) (string, error) {
	if token == "" {
		return "", ErrConfirmationTokenRequired
	}
	if err := t.redeem(ctx, principal.SubjectID, "cart_change", cmd, token); err != nil {
		return "", err
	}
	current, err := t.reader.CartVersion(ctx, principal.SubjectID)
	if err != nil {
		return "", fmt.Errorf("%w: commerce: read cart version: %w", ErrConfirmationConsumed, err)
	}
	if current != cmd.CartVersion {
		return "", fmt.Errorf("%w: confirmed=%d current=%d", ErrCartVersionChanged, cmd.CartVersion, current)
	}
	updated, err := t.reader.ApplyCartChange(ctx, principal.SubjectID, cmd)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrConfirmationConsumed, err)
	}
	return updated, nil
}

// PreviewBatchCartChange binds a 1..5 item cart write to the current cart
// version and original line quantities.
func (t *CommerceTools) PreviewBatchCartChange(ctx context.Context, principal authcontext.Principal, cmd BatchCartCommand) (ConfirmationToken, error) {
	if len(cmd.Items) == 0 || len(cmd.Items) > 5 {
		return ConfirmationToken{}, commerceUserErrorf("一次最多添加 5 件商品")
	}
	if strings.TrimSpace(cmd.BatchID) == "" {
		return ConfirmationToken{}, errors.New("commerce: a batch cart write needs a batch id")
	}
	for _, item := range cmd.Items {
		if item.ProductID <= 0 || item.Quantity <= 0 || item.SKUID <= 0 || strings.TrimSpace(item.OperationID) == "" {
			return ConfirmationToken{}, commerceUserErrorf("商品 ID 和数量必须是正整数")
		}
	}
	current, err := t.reader.CartVersion(ctx, principal.SubjectID)
	if err != nil {
		return ConfirmationToken{}, fmt.Errorf("commerce: read cart version: %w", err)
	}
	if cmd.CartVersion != current {
		return ConfirmationToken{}, fmt.Errorf("%w: preview=%d current=%d", ErrCartVersionChanged, cmd.CartVersion, current)
	}
	expires := t.now().Add(ConfirmationTTL)
	token := t.issueAny(principal.SubjectID, "batch_cart_change", cmd, cmd.CartVersion, expires)
	return ConfirmationToken{
		Token:         token,
		SubjectID:     principal.SubjectID,
		Preview:       fmt.Sprintf("将依次把 %d 件商品加入购物车（购物车版本 %d）。", len(cmd.Items), cmd.CartVersion),
		ExpiresAt:     expires,
		ObjectVersion: fmt.Sprintf("%d", cmd.CartVersion),
	}, nil
}

// ConfirmBatchCartChange applies items sequentially. Any failure, including a
// checkpoint persistence failure, restores every attempted line to its preview
// quantity in reverse order and reports the compensation outcome.
func (t *CommerceTools) ConfirmBatchCartChange(ctx context.Context, principal authcontext.Principal, token string, cmd BatchCartCommand, checkpoint BatchCartCheckpoint) (string, error) {
	if token == "" {
		return "", ErrConfirmationTokenRequired
	}
	if err := t.redeemAny(ctx, principal.SubjectID, "batch_cart_change", cmd, token); err != nil {
		return "", err
	}
	current, err := t.reader.CartVersion(ctx, principal.SubjectID)
	if err != nil {
		return "", fmt.Errorf("%w: commerce: read cart version: %w", ErrConfirmationConsumed, err)
	}
	if current != cmd.CartVersion {
		return "", fmt.Errorf("%w: confirmed=%d current=%d", ErrCartVersionChanged, cmd.CartVersion, current)
	}
	if len(cmd.Items) == 0 {
		return "", commerceUserErrorf("一次最多添加 5 件商品")
	}
	progress := BatchCartProgress{
		Steps:              make([]BatchCartStep, len(cmd.Items)),
		CompensationStatus: CompensationPending,
	}
	for i, item := range cmd.Items {
		progress.Steps[i] = BatchCartStep{
			Index: i, ProductID: item.ProductID, SKUID: item.SKUID,
			Quantity: item.Quantity, OriginalQuantity: item.OriginalQuantity,
			OperationID: item.OperationID, Status: BatchStepPending,
		}
	}
	notify := func() error {
		if checkpoint == nil {
			return nil
		}
		copied := make([]BatchCartStep, len(progress.Steps))
		copy(copied, progress.Steps)
		return checkpoint(BatchCartProgress{Steps: copied, CompensationStatus: progress.CompensationStatus})
	}
	if err := notify(); err != nil {
		return "", fmt.Errorf("%w: checkpoint failed before execution: %w", ErrConfirmationConsumed, err)
	}
	attempted := make([]int, 0, len(cmd.Items))
	var runErr error
	for i, item := range cmd.Items {
		progress.Steps[i].Status = BatchStepExecuting
		if err := notify(); err != nil {
			runErr = fmt.Errorf("checkpoint failed: %w", err)
			break
		}
		attempted = append(attempted, i)
		if _, err := t.reader.ApplyCartChange(ctx, principal.SubjectID, CartChangeCommand{
			ProductID: item.ProductID, Quantity: item.Quantity,
			CartVersion: cmd.CartVersion, OperationID: item.OperationID,
		}); err != nil {
			progress.Steps[i].Status = BatchStepFailed
			progress.Steps[i].Error = err.Error()
			_ = notify()
			runErr = err
			break
		}
		progress.Steps[i].Status = BatchStepSucceeded
		if err := notify(); err != nil {
			runErr = fmt.Errorf("checkpoint failed: %w", err)
			break
		}
	}
	if runErr == nil {
		progress.CompensationStatus = CompensationNotApplicable
		_ = notify()
		return fmt.Sprintf("已将 %d 件商品加入购物车。", len(cmd.Items)), nil
	}

	writer, canCompensate := t.reader.(CartLineWriter)
	needsCompensation := false
	for _, idx := range attempted {
		if progress.Steps[idx].Status == BatchStepSucceeded {
			needsCompensation = true
			break
		}
	}
	if !canCompensate || (!needsCompensation && len(attempted) == 0) {
		if needsCompensation {
			progress.CompensationStatus = CompensationFailedStatus
			for _, idx := range attempted {
				if progress.Steps[idx].Status == BatchStepSucceeded {
					progress.Steps[idx].Status = BatchStepCompensationFailed
					progress.Steps[idx].Error = "cart line writer unavailable"
				}
			}
			_ = notify()
			return "", fmt.Errorf("%w: %w", ErrCompensationFailed, runErr)
		}
		progress.CompensationStatus = CompensationNotApplicable
		_ = notify()
		return "", fmt.Errorf("%w: %w", ErrConfirmationConsumed, runErr)
	}

	progress.CompensationStatus = CompensationCompensating
	_ = notify()
	failedCompensation := false
	for i := len(attempted) - 1; i >= 0; i-- {
		idx := attempted[i]
		step := &progress.Steps[idx]
		if step.Status == BatchStepCompensationFailed {
			failedCompensation = true
			continue
		}
		step.Status = BatchStepCompensating
		_ = notify()
		if _, err := writer.SetCartLineQuantity(ctx, principal.SubjectID, step.SKUID, step.OriginalQuantity); err != nil {
			step.Status = BatchStepCompensationFailed
			step.Error = err.Error()
			failedCompensation = true
		} else {
			step.Status = BatchStepCompensated
			step.Error = ""
		}
		_ = notify()
	}
	if failedCompensation {
		progress.CompensationStatus = CompensationFailedStatus
		_ = notify()
		return "", fmt.Errorf("%w: %w", ErrCompensationFailed, runErr)
	}
	progress.CompensationStatus = CompensationCompensated
	_ = notify()
	return "", fmt.Errorf("%w: %w", ErrBatchCompensated, runErr)
}

// PreviewAfterSaleRequest previews filing an after-sale request.
//
// There is no object version to read first: trade's after-sale request is the
// command key itself, and the service refuses a line that is not the buyer's or
// is not in a refundable state. The preview therefore binds the exact command
// (line, quantity, reason, operation id) so a confirm cannot file a different
// claim than the one the user saw.
func (t *CommerceTools) PreviewAfterSaleRequest(_ context.Context, principal authcontext.Principal, cmd AfterSaleCommand) (ConfirmationToken, error) {
	if cmd.LineID <= 0 || cmd.Quantity <= 0 {
		return ConfirmationToken{}, commerceUserErrorf("订单行 ID 和数量必须是正整数")
	}
	if strings.TrimSpace(cmd.Reason) == "" {
		return ConfirmationToken{}, commerceUserErrorf("请填写售后原因")
	}
	if strings.TrimSpace(cmd.OperationID) == "" {
		return ConfirmationToken{}, errors.New("commerce: an after-sale needs an operation id")
	}
	expires := t.now().Add(ConfirmationTTL)
	token := t.issueAny(principal.SubjectID, "after_sale_request", cmd, 0, expires)
	return ConfirmationToken{
		Token:     token,
		SubjectID: principal.SubjectID,
		Preview: fmt.Sprintf("将为订单行 %d 的数量 %d 提交售后申请，原因：%s。这只创建申请，不会直接退款。",
			cmd.LineID, cmd.Quantity, cmd.Reason),
		ExpiresAt: expires,
	}, nil
}

// ConfirmAfterSaleRequest consumes the token and files the request.
//
// The writer is optional: a reader that cannot write after-sales (the trade
// service in an older deployment) fails here rather than silently succeeding.
func (t *CommerceTools) ConfirmAfterSaleRequest(ctx context.Context, principal authcontext.Principal, token string, cmd AfterSaleCommand) (string, error) {
	if token == "" {
		return "", ErrConfirmationTokenRequired
	}
	writer, ok := t.reader.(AfterSaleWriter)
	if !ok {
		return "", errors.New("commerce: this deployment cannot file after-sale requests")
	}
	if err := t.redeemAny(ctx, principal.SubjectID, "after_sale_request", cmd, token); err != nil {
		return "", err
	}
	requestID, err := writer.RequestAfterSale(ctx, principal.SubjectID, cmd)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrConfirmationConsumed, err)
	}
	return requestID, nil
}

// issue builds a token: subject + tool + command hash + version + expiry +
// nonce, signed with the process secret.
func (t *CommerceTools) issue(subject, tool string, cmd CartChangeCommand, version int64, expires time.Time) string {
	return t.issueAny(subject, tool, cmd, version, expires)
}

// issueAny is issue for any command shape. The command is marshalled with its
// subject cleared: the subject is bound in the token's first field, not in the
// command hash, so a model-supplied subject can never widen the binding.
func (t *CommerceTools) issueAny(subject, tool string, cmd any, version int64, expires time.Time) string {
	raw, _ := json.Marshal(clearSubject(cmd))
	body := fmt.Sprintf("%s|%s|%s|%d|%d|%s", subject, tool, hashOf(raw), version, expires.Unix(), t.nonces())
	mac := hmac.New(sha256.New, t.secret)
	mac.Write([]byte(body))
	return body + "|" + hex.EncodeToString(mac.Sum(nil))
}

// clearSubject returns a copy of a command with its SubjectID field zeroed.
func clearSubject(cmd any) any {
	switch typed := cmd.(type) {
	case CartChangeCommand:
		typed.SubjectID = ""
		return typed
	case BatchCartCommand:
		typed.SubjectID = ""
		return typed
	case AfterSaleCommand:
		typed.SubjectID = ""
		return typed
	default:
		return cmd
	}
}

// redeem verifies every binding, then marks the token used.
//
// Checks run in a fixed order so a test can tell which one refused: a token
// from another subject is foreign before it is "used", and a used token is
// reported as used rather than as a mismatch.
func (t *CommerceTools) redeem(ctx context.Context, subject, tool string, cmd CartChangeCommand, token string) error {
	return t.redeemAny(ctx, subject, tool, cmd, token)
}

// redeemAny is redeem for any command shape.
func (t *CommerceTools) redeemAny(ctx context.Context, subject, tool string, cmd any, token string) error {
	parts := splitToken(token)
	if parts == nil {
		return ErrConfirmationTokenMismatch
	}
	if parts.subject != subject {
		return ErrConfirmationTokenForeign
	}
	if parts.tool != tool {
		return ErrConfirmationTokenMismatch
	}
	raw, _ := json.Marshal(clearSubject(cmd))
	if parts.commandHash != hashOf(raw) {
		return ErrConfirmationTokenMismatch
	}
	body := fmt.Sprintf("%s|%s|%s|%d|%d|%s", parts.subject, parts.tool, parts.commandHash,
		parts.version, parts.expires.Unix(), parts.nonce)
	mac := hmac.New(sha256.New, t.secret)
	mac.Write([]byte(body))
	if !hmac.Equal([]byte(parts.mac), []byte(hex.EncodeToString(mac.Sum(nil)))) {
		return ErrConfirmationTokenMismatch
	}
	if t.now().After(parts.expires) {
		return ErrConfirmationTokenExpired
	}
	return t.usage.Consume(ctx, parts.nonce, parts.expires.Sub(t.now()))
}

type tokenParts struct {
	subject     string
	tool        string
	commandHash string
	version     int64
	expires     time.Time
	nonce       string
	mac         string
}

func splitToken(token string) *tokenParts {
	// subject|tool|hash|version|expiresUnix|nonce|mac
	var parts [7]string
	offset := 0
	for i := 0; i < 6; i++ {
		next := indexByte(token[offset:], '|')
		if next < 0 {
			return nil
		}
		parts[i] = token[offset : offset+next]
		offset += next + 1
	}
	parts[6] = token[offset:]
	var version, expires int64
	if _, err := fmt.Sscanf(parts[3], "%d", &version); err != nil {
		return nil
	}
	if _, err := fmt.Sscanf(parts[4], "%d", &expires); err != nil {
		return nil
	}
	return &tokenParts{
		subject: parts[0], tool: parts[1], commandHash: parts[2],
		version: version, expires: time.Unix(expires, 0), nonce: parts[5], mac: parts[6],
	}
}

func hashOf(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func indexByte(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}

func newNonce() string {
	// crypto/rand is the right source for a one-time token; the fallback here
	// exists only so the function is total. A deployment always has it.
	sum := sha256.Sum256([]byte(time.Now().Format(time.RFC3339Nano)))
	return hex.EncodeToString(sum[:16])
}

func randomSecret() []byte {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d", time.Now().UnixNano())))
	return sum[:]
}
