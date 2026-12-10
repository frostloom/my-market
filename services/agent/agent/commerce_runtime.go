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
// 当前状态（必须如实）：本文件提供的是工具层的运行时装配，并已由
// `TestAgentCommerceToolsDriveTrade` 跨语言验证；但**对话循环尚未调用它**。
// `chat.go` 的 /chat 只把租户 API key 当作 bearer 转发，没有独立通道承载
// 买家自己的 Keycloak 令牌，因此把工具直接接进 llmLoop 会把租户 key 当成买家
// 令牌发给 trade（必然 401），而把买家的写操作挂进与充值共用的 pendingAction
// 还需要扩展会话状态以保存 ConfirmationToken。这两件事都不在本计划 Task 5 的
// 绑定范围内（Task 5 绑定的是工具契约与跨语言 E2E），所以这里不虚构一个
// `AGENT_COMMERCE_TOOLS` 开关：开关不存在时声称它存在，会让读者以为默认关闭
// 就等于已接线。接线记录在 docs/evidence/plan4/task9-step6-gaps.md。
package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// BuyerTokenFromRequest extracts the caller's own bearer. It is deliberately
// the same header the chat endpoint already reads for the tenant API key: a
// caller who only holds a workspace key has no buyer identity here.
func BuyerTokenFromRequest(r *http.Request) (string, bool) {
	value := strings.TrimSpace(r.Header.Get("Authorization"))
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
	if strings.TrimSpace(baseURL) == "" {
		return nil, errors.New("commerce runtime: trade base URL is required")
	}
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("commerce runtime: the caller's bearer is required")
	}
	reader := NewHTTPCommerceReader(baseURL, func(context.Context) (string, error) { return token, nil })
	tools, err := NewCommerceTools(CommerceConfig{Reader: reader})
	if err != nil {
		return nil, err
	}
	return &CommerceRuntime{tools: tools, token: token}, nil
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

// commerceErrorReply turns a tool failure into a user-facing sentence without
// leaking internal detail. The tool layer's errors are already domain-level.
func commerceErrorReply(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, ErrConfirmationTokenRequired) || errors.Is(err, ErrConfirmationTokenMismatch) ||
		errors.Is(err, ErrConfirmationTokenForeign) || errors.Is(err, ErrConfirmationTokenExpired) ||
		errors.Is(err, ErrConfirmationTokenUsed) {
		return "这次确认已失效或不匹配当前操作，请重新预览后再确认。"
	}
	return fmt.Sprintf("操作没有完成：%s", err.Error())
}
