// commerce_runtime 把受控商城工具接进 AI 客服的对话循环。
//
// 设计约束（见 docs/specs/identity-workspace-model.md）：
//   - AI 的 `tenant_id` 只是 workspace，绝不是商城买家；买家是已验证的
//     Keycloak `sub`。所以工具层的主体来自**调用者本次请求携带的、已被
//     trade-service 接受的 bearer**，不是 tenant。
//   - 客服会话的 tenant 来自 API key；一个 workspace key 不能凭 tenant 去改
//     另一个自然人的购物车。因此只有当请求同时带一个可被 trade 验证的
//     bearer 时，commerce 工具才启用；否则工具集保持关闭，答复说明原因。
//
// 通道：买家令牌走独立的 `X-Buyer-Authorization: Bearer <token>` 请求头，
// 与 chat 入口的租户 API key（Authorization）分离。部署通过 COMMERCE_TRADE_URL
// 指定 trade-service 地址；只有两者同时存在时，本轮对话才向模型开放商城工具，
// 否则工具集保持关闭，模型会说明需要买家登录。
package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// BuyerAuthorizationHeader carries the buyer's Keycloak bearer independently of
// the tenant API key in Authorization. A workspace key never doubles as a buyer
// identity, so the two credentials stay on separate headers.
const BuyerAuthorizationHeader = "X-Buyer-Authorization"

// BuyerTokenFromRequest extracts the buyer's own bearer from the dedicated
// buyer header. It never reads Authorization (the tenant API key).
func BuyerTokenFromRequest(r *http.Request) (string, bool) {
	value := strings.TrimSpace(r.Header.Get(BuyerAuthorizationHeader))
	if len(value) < len("Bearer ") || !strings.EqualFold(value[:len("Bearer ")], "Bearer ") {
		return "", false
	}
	token := strings.TrimSpace(value[len("Bearer "):])
	if token == "" {
		return "", false
	}
	return token, true
}

// CommerceRuntime is the per-request commerce capability. It is built only when
// the deployment enabled the tools and the caller supplied a bearer; a nil
// runtime means the tools are absent, which the toolbox reports as unavailable
// rather than silently doing nothing.
type CommerceRuntime struct {
	tools *CommerceTools
	token string
}

// NewCommerceRuntime builds the tools for one request. The reader calls trade
// with the caller's bearer, so every read and write is scoped to the same
// verified subject trade already accepts.
func NewCommerceRuntime(baseURL, token string) (*CommerceRuntime, error) {
	return newCommerceRuntime(baseURL, token, commerceTokenSecret, commerceTokenUsage)
}

// NewCommerceRuntimeWithConfirmation builds the runtime with the deployment's
// shared token secret and usage store, so a preview issued by one replica is
// redeemable once on another replica's confirmation request.
func NewCommerceRuntimeWithConfirmation(baseURL, token string, secret []byte, usage TokenUsage) (*CommerceRuntime, error) {
	return newCommerceRuntime(baseURL, token, secret, usage)
}

func newCommerceRuntime(baseURL, token string, secret []byte, usage TokenUsage) (*CommerceRuntime, error) {
	if strings.TrimSpace(baseURL) == "" {
		return nil, errors.New("commerce runtime: trade base URL is required")
	}
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("commerce runtime: the caller's bearer is required")
	}
	reader := NewHTTPCommerceReader(baseURL, func(context.Context) (string, error) { return token, nil })
	tools, err := NewCommerceTools(CommerceConfig{
		Reader: reader,
		Secret: secret,
		Usage:  usage,
	})
	if err != nil {
		return nil, err
	}
	return &CommerceRuntime{tools: tools, token: token}, nil
}

var (
	commerceTokenSecret = randomSecret()
	commerceTokenUsage  = NewTokenUsage()
)

type commerceRuntimeKey struct{}

// WithCommerceRuntime attaches the per-request commerce capability to ctx.
func WithCommerceRuntime(ctx context.Context, runtime *CommerceRuntime) context.Context {
	return context.WithValue(ctx, commerceRuntimeKey{}, runtime)
}

// commerceRuntimeFrom returns the request's commerce capability, or nil when
// the request carried no buyer token or the deployment disabled commerce.
func commerceRuntimeFrom(ctx context.Context) *CommerceRuntime {
	runtime, _ := ctx.Value(commerceRuntimeKey{}).(*CommerceRuntime)
	return runtime
}

// Tools exposes the tool layer to the dialogue loop.
func (c *CommerceRuntime) Tools() *CommerceTools {
	if c == nil {
		return nil
	}
	return c.tools
}

// commerceUnavailable is the reply when a caller asks for a cart or after-sale
// action but the turn has no verified buyer identity. It names the missing
// thing instead of pretending the action happened.
func commerceUnavailable() string {
	return "这项操作需要你以商城买家的身份登录后再试；当前会话没有可验证的买家身份，我没有做任何改动。"
}

var errCommerceUpstream = errors.New("commerce: upstream request failed")

// commerceUserError is a validation failure whose message is safe to show to
// the buyer. Reader and upstream detail stays in Error() for logs.
type commerceUserError struct {
	message string
}

func (e *commerceUserError) Error() string { return e.message }

func commerceUserErrorf(format string, args ...any) error {
	return &commerceUserError{message: fmt.Sprintf(format, args...)}
}

// commerceUpstreamError keeps the HTTP path, status and response body for
// logs/admin diagnostics while exposing only the domain message or a generic
// status sentence to the buyer.
type commerceUpstreamError struct {
	Method  string
	Path    string
	Status  int
	Message string
	Body    string
}

func (e *commerceUpstreamError) Unwrap() error { return errCommerceUpstream }

func (e *commerceUpstreamError) Error() string {
	detail := e.Message
	if detail == "" {
		detail = e.Body
	}
	return fmt.Sprintf("commerce reader: %s %s → %d: %s", e.Method, e.Path, e.Status, detail)
}

func (e *commerceUpstreamError) userMessage() string {
	if message := strings.TrimSpace(e.Message); message != "" {
		if len(message) > 200 {
			return message[:200]
		}
		return message
	}
	switch {
	case e.Status == 404:
		return "没有找到对应的商城记录。"
	case e.Status == 403:
		return "无权执行该商城操作。"
	case e.Status == 409:
		return "商城数据已变化，请刷新后重试。"
	case e.Status >= 400 && e.Status < 500:
		return "商城请求未能完成，请检查输入后重试。"
	default:
		return "商城服务暂不可用，请稍后重试。"
	}
}

// CommerceErrorReply returns a buyer-safe sentence for a commerce tool failure
// without leaking internal transport or storage detail.
func CommerceErrorReply(err error) string {
	return commerceErrorReply(err)
}

// commerceErrorReply turns a tool failure into a user-facing sentence without
// leaking internal transport or storage detail.
func commerceErrorReply(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, errCommerceUnavailable) {
		return commerceUnavailable()
	}
	if errors.Is(err, ErrCompensationFailed) {
		return "执行失败且购物车数量恢复未确认，请立即检查购物车并联系客服。"
	}
	if errors.Is(err, ErrBatchCompensated) {
		return "执行失败，之前已加入的商品已恢复原数量，请确认后重试。"
	}
	if errors.Is(err, ErrConfirmationTokenRequired) || errors.Is(err, ErrConfirmationTokenMismatch) ||
		errors.Is(err, ErrConfirmationTokenForeign) || errors.Is(err, ErrConfirmationTokenExpired) ||
		errors.Is(err, ErrConfirmationTokenUsed) {
		return "这次确认已失效或不匹配当前操作，请重新预览后再确认。"
	}
	if errors.Is(err, ErrConfirmationTokenStore) {
		return "确认服务暂不可用，本次操作没有执行，请稍后重试。"
	}
	if errors.Is(err, ErrCartVersionChanged) {
		return "购物车已变化，请重新预览后再确认。"
	}
	if errors.Is(err, ErrConfirmationConsumed) {
		return "本次确认已失效，操作可能已经提交。请先查看当前状态；如需继续，请重新预览后再确认。"
	}
	var userErr *commerceUserError
	if errors.As(err, &userErr) {
		return userErr.message
	}
	var upstreamErr *commerceUpstreamError
	if errors.As(err, &upstreamErr) {
		return upstreamErr.userMessage()
	}
	if errors.Is(err, errCommerceUpstream) {
		return "商城服务暂不可用，请稍后重试。"
	}
	return "操作没有完成，请稍后重试。"
}
