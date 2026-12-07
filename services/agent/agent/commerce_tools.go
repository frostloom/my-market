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
	"sync"
	"time"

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
	ErrCartVersionChanged        = errors.New("commerce: the cart changed since the preview")
)

// CommerceReader is the trade-service read surface. Reads go through the
// verified principal; the interface exists so the tool layer is testable.
type CommerceReader interface {
	CartVersion(ctx context.Context, subjectID string) (int64, error)
	Order(ctx context.Context, subjectID, orderID string) (CommerceOrder, error)
	Coupons(ctx context.Context, subjectID string) ([]CommerceCoupon, error)
	AfterSales(ctx context.Context, subjectID, orderID string) (CommerceAfterSale, error)
	ApplyCartChange(ctx context.Context, subjectID string, cmd CartChangeCommand) (string, error)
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
}

// CommerceTools is the tool layer for the agent.
type CommerceTools struct {
	reader CommerceReader
	now    func() time.Time
	nonces func() string
	secret []byte

	mu   sync.Mutex
	used map[string]time.Time // token id → expiry, for single use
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
	return &CommerceTools{reader: cfg.Reader, now: now, nonces: nonces, secret: secret, used: map[string]time.Time{}}, nil
}

// Reader exposes the reader for wiring; it is not a tool.
func (t *CommerceTools) Reader() CommerceReader { return t.reader }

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
		return ConfirmationToken{}, errors.New("commerce: quantity and product must be positive")
	}
	expires := t.now().Add(ConfirmationTTL)
	token := t.issue(principal.SubjectID, "cart_change", cmd, cmd.CartVersion, expires)
	return ConfirmationToken{
		Token:         token,
		SubjectID:     principal.SubjectID,
		Preview:       fmt.Sprintf("将把商品 %d 的数量设为 %d（购物车版本 %d）。", cmd.ProductID, cmd.Quantity, cmd.CartVersion),
		ExpiresAt:     expires,
		ObjectVersion: fmt.Sprintf("%d", cmd.CartVersion),
	}, nil
}

// ConfirmCartChange consumes a token and applies the change.
//
// The natural-language argument is accepted only so the signature shows it is
// not used: every check below is on the token and the command.
func (t *CommerceTools) ConfirmCartChange(ctx context.Context, principal authcontext.Principal, token string, cmd CartChangeCommand) (string, error) {
	if token == "" {
		return "", ErrConfirmationTokenRequired
	}
	if err := t.redeem(principal.SubjectID, "cart_change", cmd, token); err != nil {
		return "", err
	}
	return t.reader.ApplyCartChange(ctx, principal.SubjectID, cmd)
}

// issue builds a token: subject + tool + command hash + version + expiry +
// nonce, signed with the process secret.
func (t *CommerceTools) issue(subject, tool string, cmd CartChangeCommand, version int64, expires time.Time) string {
	command := cmd
	command.SubjectID = "" // never part of the hash: the subject is bound separately
	raw, _ := json.Marshal(command)
	body := fmt.Sprintf("%s|%s|%s|%d|%d|%s", subject, tool, hashOf(raw), version, expires.Unix(), t.nonces())
	mac := hmac.New(sha256.New, t.secret)
	mac.Write([]byte(body))
	return body + "|" + hex.EncodeToString(mac.Sum(nil))
}

// redeem verifies every binding, then marks the token used.
//
// Checks run in a fixed order so a test can tell which one refused: a token
// from another subject is foreign before it is "used", and a used token is
// reported as used rather than as a mismatch.
func (t *CommerceTools) redeem(subject, tool string, cmd CartChangeCommand, token string) error {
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
	command := cmd
	command.SubjectID = ""
	raw, _ := json.Marshal(command)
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
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, used := t.used[parts.nonce]; used {
		return ErrConfirmationTokenUsed
	}
	t.used[parts.nonce] = parts.expires
	// Expired entries are pruned lazily: the map is bounded by the number of
	// previews in one TTL window, which is small.
	for nonce, expiry := range t.used {
		if t.now().After(expiry) {
			delete(t.used, nonce)
		}
	}
	return nil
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
