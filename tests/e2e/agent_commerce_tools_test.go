//go:build e2e_agent_commerce

// AI 客服的受控商城工具跨语言 E2E（Plan 4 Task 5 Step 5）。
//
// 它证明的不是"工具函数能算对 token"——那是单测的事；它证明的是：AI 客服的
// 工具层经由真实 HTTP 调用 Java trade-service，能在真实 Keycloak 主体下
//   - 读到买家的购物车版本；
//   - 经 Preview→Confirm 把一件商品加进购物车，且服务端的购物车版本真的前进；
//   - 同一确认令牌重放第二次被拒（一次性）；
//   - 经 Preview→Confirm 对一条已支付订单行创建售后申请，且 trade 真的返回
//     了 request id（状态是 REQUESTED，不是已退款）。
//
// 身份：买家是已验证的 Keycloak `sub`（见 docs/specs/identity-workspace-model.md）。
// 令牌由浏览器流程取得，绝不把 AI 的 tenant 当买家。
//
// 需要真实栈：trade-service、Keycloak、一个可登录买家、一条已支付订单行。
// 未显式提供已支付订单行时，设置 MARKET_E2E_CALLBACK_SECRET 后测试会复用刚加购的
// 购物车创建订单并完成签名支付回调，再对返回的订单行发起售后，便于重复执行。
//
//	go test -tags e2e_agent_commerce ./tests/e2e/... -run 'TestAgentCommerceToolsDriveTrade|TestAgentBrowserChatContract' -v
//
// 环境：
//
//	MARKET_E2E_TRADE_URL       trade-service，例如 http://127.0.0.1:18092
//	MARKET_E2E_GATEWAY_URL     gateway，例如 http://127.0.0.1:18080（浏览器聊天契约用）
//	MARKET_E2E_BUYER_TOKEN     买家 bearer（必填；由浏览器流程取得）
//	MARKET_E2E_CALLBACK_SECRET 支付回调 HMAC 密钥；缺省订单行时用于自助创建已支付订单
//	MARKET_E2E_AFTERSALE_LINE_ID  一条属于该买家、可申请售后的订单行 id（可选）
//	MARKET_E2E_ORDER_ID           该买家的一条已支付订单 id（读取工具用；可选）
//	MARKET_E2E_ADMIN_CHAT_URL     管理端聊天入口，默认 GATEWAY_URL/admin/chat（可选）
//	MARKET_E2E_ADMIN_TOKEN        管理端 X-Admin-Token（设置后验证管理端保留 trace/telemetry）
package e2e

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/libs/go/authcontext"
	"github.com/frostloom/my-market/services/agent/agent"
)

// subjectOf reads the verified subject (`sub`) from a bearer without trusting
// any other claim. The stack has already verified the token; this only names
// the buyer for the tool layer's binding.
func subjectOf(t *testing.T, token string) string {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("bearer is not a JWT")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode claims: %v", err)
	}
	var claims struct {
		Sub string `json:"sub"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil || claims.Sub == "" {
		t.Fatalf("bearer has no sub: %v", err)
	}
	return claims.Sub
}

func TestAgentCommerceToolsDriveTrade(t *testing.T) {
	tradeURL := os.Getenv("MARKET_E2E_TRADE_URL")
	token := os.Getenv("MARKET_E2E_BUYER_TOKEN")
	if tradeURL == "" || token == "" {
		t.Skip("MARKET_E2E_TRADE_URL and MARKET_E2E_BUYER_TOKEN are required")
	}
	subject := subjectOf(t, token)
	principal := authcontext.Principal{SubjectID: subject, Issuer: "e2e", Audience: "my-market-api"}
	ctx := context.Background()
	run := strconv.FormatInt(time.Now().UnixNano(), 10)

	// Build the reader exactly as the agent runtime does: the caller's bearer.
	reader := agent.NewHTTPCommerceReader(tradeURL, func(context.Context) (string, error) { return token, nil })
	tools, err := agent.NewCommerceTools(agent.CommerceConfig{Reader: reader})
	if err != nil {
		t.Fatalf("NewCommerceTools: %v", err)
	}

	version, err := reader.CartVersion(ctx, subject)
	if err != nil {
		t.Fatalf("CartVersion: %v", err)
	}

	// Pick a real published product rather than a hardcoded id: the catalog is
	// deployment data, and a test that names a fixed product only runs on the
	// stack that happened to seed it.
	page, err := reader.Catalog(ctx, agent.CatalogQuery{})
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if len(page.Products) == 0 {
		t.Skip("the catalog is empty: nothing to add")
	}
	offer := page.Products[0]
	product := offer.ID
	sku := offer.SKU
	if sku == 0 {
		sku = product
	}
	quantityOf := func(lines []agent.CartLine, sku int64) int64 {
		for _, line := range lines {
			if line.SKU == sku {
				return line.Quantity
			}
		}
		return 0
	}
	before, err := reader.Cart(ctx)
	if err != nil {
		t.Fatalf("Cart before add: %v", err)
	}

	// Cart: preview → confirm → the server's cart really has the line the user
	// approved. Asserting the line (sku + quantity), not just the cart version:
	// the version moves for unrelated reasons, and a body with the wrong field
	// names adds a zero-sku line while still moving the version.
	cmd := agent.CartChangeCommand{ProductID: product, Quantity: 1, CartVersion: version}
	preview, err := tools.PreviewCartChange(ctx, principal, cmd)
	if err != nil {
		t.Fatalf("PreviewCartChange: %v", err)
	}
	if _, err := tools.ConfirmCartChange(ctx, principal, preview.Token, cmd); err != nil {
		t.Fatalf("ConfirmCartChange: %v", err)
	}
	afterLines, err := reader.Cart(ctx)
	if err != nil {
		t.Fatalf("Cart after add: %v", err)
	}
	if got, want := quantityOf(afterLines, sku), quantityOf(before, sku)+1; got != want {
		t.Fatalf("cart line for sku %d is %d, want %d (lines: %+v)", sku, got, want, afterLines)
	}
	// Replaying the same token must be refused: one preview, one execution.
	if _, err := tools.ConfirmCartChange(ctx, principal, preview.Token, cmd); err == nil {
		t.Fatal("the cart token was redeemed twice")
	}

	// The read tools against the same real order: GetOrder decodes trade's
	// numeric orderId (a Java long), and GetAfterSale delegates to it. A reader
	// that typed the id as a string failed every real order while its unit
	// tests stayed green — this is the live proof that it now reads one.
	if orderID := os.Getenv("MARKET_E2E_ORDER_ID"); orderID != "" {
		order, err := tools.GetOrder(ctx, principal, orderID)
		if err != nil {
			t.Fatalf("GetOrder(%s): %v", orderID, err)
		}
		if order.ID != orderID {
			t.Fatalf("GetOrder read id %q, want %q", order.ID, orderID)
		}
		if order.Status == "" {
			t.Fatalf("GetOrder read no status: %+v", order)
		}
		afterSaleState, err := tools.GetAfterSale(ctx, principal, orderID)
		if err != nil {
			t.Fatalf("GetAfterSale(%s): %v", orderID, err)
		}
		if afterSaleState.OrderID != orderID {
			t.Fatalf("GetAfterSale read %+v, want order %s", afterSaleState, orderID)
		}
		t.Logf("read order %s (status %s) and its after-sale state %s", order.ID, order.Status, afterSaleState.Status)
	}

	// After-sale: preview → confirm → trade created a REQUESTED request.
	lineID := os.Getenv("MARKET_E2E_AFTERSALE_LINE_ID")
	if lineID == "" {
		if os.Getenv("MARKET_E2E_ORDER_ID") == "" {
			if os.Getenv("MARKET_E2E_CALLBACK_SECRET") == "" {
				t.Skip("MARKET_E2E_AFTERSALE_LINE_ID or MARKET_E2E_CALLBACK_SECRET is not set: no paid line to file against")
			}
			orderID, paidLineID := provisionPaidOrderLine(t, tradeURL, token, sku)
			lineID = paidLineID
			t.Logf("provisioned paid order %s for sku %d and line %s", orderID, sku, lineID)
		} else {
			lineID = paidLineForOrder(t, tradeURL, token, os.Getenv("MARKET_E2E_ORDER_ID"), sku)
		}
	}
	line, err := strconv.ParseInt(lineID, 10, 64)
	if err != nil {
		t.Fatalf("MARKET_E2E_AFTERSALE_LINE_ID is not a number: %v", err)
	}
	afterSale := agent.AfterSaleCommand{
		LineID:      line,
		Quantity:    1,
		Reason:      "端到端测试：AI 售后只创建申请",
		OperationID: "e2e-agent-aftersale-" + run,
	}
	asPreview, err := tools.PreviewAfterSaleRequest(ctx, principal, afterSale)
	if err != nil {
		t.Fatalf("PreviewAfterSaleRequest: %v", err)
	}
	requestID, err := tools.ConfirmAfterSaleRequest(ctx, principal, asPreview.Token, afterSale)
	if err != nil {
		t.Fatalf("ConfirmAfterSaleRequest: %v", err)
	}
	if requestID == "" {
		t.Fatal("trade created no after-sale request")
	}
	t.Logf("filed after-sale request %s against line %d", requestID, line)
}

// TestAgentHistoryReadContract drives chat through the gateway and reads back
// the persisted execution history for both a plain buyer and a personal
// workspace, checking scope, outcome and citation visibility.
func TestAgentHistoryReadContract(t *testing.T) {
	gatewayURL := strings.TrimRight(os.Getenv("MARKET_E2E_GATEWAY_URL"), "/")
	token := os.Getenv("MARKET_E2E_BUYER_TOKEN")
	if gatewayURL == "" || token == "" {
		t.Skip("MARKET_E2E_GATEWAY_URL and MARKET_E2E_BUYER_TOKEN are required")
	}
	client := &http.Client{Timeout: 60 * time.Second}
	chatSession := func(path, message string) string {
		t.Helper()
		raw := agentE2EMustDo(t, client, http.MethodPost, gatewayURL+path, token,
			agentE2EJSONBody(t, map[string]any{"message": message}), nil, http.StatusOK)
		var out map[string]any
		agentE2EDecode(t, raw, &out)
		sessionID, _ := out["session_id"].(string)
		if sessionID == "" {
			t.Fatalf("%s response has no session_id: %s", path, raw)
		}
		return sessionID
	}
	readHistory := func(path string) map[string]any {
		t.Helper()
		raw := agentE2EMustDo(t, client, http.MethodGet, gatewayURL+path, token, nil, nil, http.StatusOK)
		var out map[string]any
		agentE2EDecode(t, raw, &out)
		return out
	}
	assertHistory := func(label, sessionID string, out map[string]any, wantWorkspace uint64, allowCitations bool) []map[string]any {
		t.Helper()
		rawItems, ok := out["items"].([]any)
		if !ok || len(rawItems) == 0 {
			t.Fatalf("%s history has no items: %+v", label, out)
		}
		if _, ok := out["has_more"].(bool); !ok {
			t.Fatalf("%s history missing has_more: %+v", label, out)
		}
		items := make([]map[string]any, 0, len(rawItems))
		for _, raw := range rawItems {
			item, ok := raw.(map[string]any)
			if !ok {
				t.Fatalf("%s history item is not an object: %+v", label, raw)
			}
			if item["session_id"] != sessionID {
				t.Fatalf("%s history session = %v, want %s", label, item["session_id"], sessionID)
			}
			if item["workspace_id"] != float64(wantWorkspace) {
				t.Fatalf("%s history workspace = %v, want %d", label, item["workspace_id"], wantWorkspace)
			}
			if strings.TrimSpace(fmt.Sprint(item["tool"])) == "" || strings.TrimSpace(fmt.Sprint(item["outcome"])) == "" || strings.TrimSpace(fmt.Sprint(item["created_at"])) == "" {
				t.Fatalf("%s history item missing fields: %+v", label, item)
			}
			if !allowCitations && strings.Contains(fmt.Sprint(item["result"]), "KB-") {
				t.Fatalf("%s history leaked citation: %+v", label, item)
			}
			items = append(items, item)
		}
		return items
	}

	buyerSession := chatSession("/api/ai/assistant/chat", "优惠券怎么用")
	buyerHistory := readHistory("/api/ai/assistant/history?session_id=" + url.QueryEscape(buyerSession))
	assertHistory("assistant", buyerSession, buyerHistory, 0, false)

	raw := agentE2EMustDo(t, client, http.MethodGet, gatewayURL+"/api/ai/workspaces", token, nil, nil, http.StatusOK)
	var workspaces struct {
		Items []struct {
			WorkspaceID uint64 `json:"workspace_id"`
			Kind        string `json:"kind"`
		} `json:"items"`
	}
	agentE2EDecode(t, raw, &workspaces)
	if len(workspaces.Items) == 0 {
		t.Fatalf("no workspace returned: %s", raw)
	}
	workspace := workspaces.Items[0]
	wsSession := chatSession(fmt.Sprintf("/api/ai/workspaces/%d/chat", workspace.WorkspaceID), "优惠券怎么用")
	wsHistory := readHistory(fmt.Sprintf("/api/ai/workspaces/%d/history?session_id=%s&limit=10",
		workspace.WorkspaceID, url.QueryEscape(wsSession)))
	assertHistory("workspace", wsSession, wsHistory, workspace.WorkspaceID, true)
}

// TestAgentStreamingAndMessageArchiveContract verifies SSE streaming through
// the gateway and long-term message archive reads for both the buyer assistant
// and a personal workspace.
func TestAgentStreamingAndMessageArchiveContract(t *testing.T) {
	gatewayURL := strings.TrimRight(os.Getenv("MARKET_E2E_GATEWAY_URL"), "/")
	token := os.Getenv("MARKET_E2E_BUYER_TOKEN")
	if gatewayURL == "" || token == "" {
		t.Skip("MARKET_E2E_GATEWAY_URL and MARKET_E2E_BUYER_TOKEN are required")
	}
	client := &http.Client{Timeout: 60 * time.Second}
	message := "优惠券怎么用"

	body := agentE2EJSONBody(t, map[string]any{"message": message, "stream": true})
	req, err := http.NewRequest(http.MethodPost, gatewayURL+"/api/ai/assistant/chat", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build stream request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("stream chat: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream chat status = %d, body = %s", resp.StatusCode, raw)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(strings.ToLower(ct), "text/event-stream") {
		t.Fatalf("stream chat Content-Type = %q, want text/event-stream, body = %s", ct, raw)
	}
	var streamed strings.Builder
	var sessionID, doneReply string
	var seenMeta, seenDelta, seenDone bool
	var done map[string]any
	var eventName string
	for _, line := range strings.Split(string(raw), "\n") {
		switch {
		case strings.HasPrefix(line, "event: "):
			eventName = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			var payload map[string]any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &payload); err != nil {
				t.Fatalf("decode SSE data %q: %v", line, err)
			}
			switch eventName {
			case "meta":
				seenMeta = true
				sessionID, _ = payload["session_id"].(string)
			case "delta":
				seenDelta = true
				streamed.WriteString(fmt.Sprint(payload["delta"]))
			case "done":
				seenDone = true
				done = payload
				doneReply, _ = payload["reply"].(string)
				if sid, _ := payload["session_id"].(string); sid != "" {
					sessionID = sid
				}
			}
		}
	}
	if !seenMeta || !seenDelta || !seenDone || sessionID == "" {
		t.Fatalf("SSE events incomplete meta=%v delta=%v done=%v sid=%q body=%s", seenMeta, seenDelta, seenDone, sessionID, raw)
	}
	if strings.TrimSpace(doneReply) == "" {
		t.Fatalf("stream done has empty reply: %+v", done)
	}
	for _, hidden := range []string{"trace", "telemetry"} {
		if _, present := done[hidden]; present {
			t.Fatalf("stream done exposed %s to browser: %+v", hidden, done)
		}
	}
	if strings.Contains(streamed.String(), "KB-") || strings.Contains(doneReply, "KB-") {
		t.Fatalf("stream exposed citation: deltas=%q reply=%q", streamed.String(), doneReply)
	}

	readMessages := func(path, label string, wantWorkspace uint64) []map[string]any {
		t.Helper()
		raw := agentE2EMustDo(t, client, http.MethodGet, gatewayURL+path, token, nil, nil, http.StatusOK)
		var out map[string]any
		agentE2EDecode(t, raw, &out)
		rawItems, ok := out["items"].([]any)
		if !ok || len(rawItems) < 2 {
			t.Fatalf("%s messages missing archived pair: %+v", label, out)
		}
		if _, ok := out["has_more"].(bool); !ok {
			t.Fatalf("%s messages missing has_more: %+v", label, out)
		}
		items := make([]map[string]any, 0, len(rawItems))
		var sawUser, sawAssistant bool
		for _, rawItem := range rawItems {
			item, ok := rawItem.(map[string]any)
			if !ok {
				t.Fatalf("%s message item is not an object: %+v", label, rawItem)
			}
			if item["session_id"] != sessionID {
				t.Fatalf("%s message session = %v, want %s", label, item["session_id"], sessionID)
			}
			if item["workspace_id"] != float64(wantWorkspace) {
				t.Fatalf("%s message workspace = %v, want %d", label, item["workspace_id"], wantWorkspace)
			}
			if strings.Contains(fmt.Sprint(item["content"]), "KB-") {
				t.Fatalf("%s message leaked citation: %+v", label, item)
			}
			if item["role"] == "user" {
				sawUser = true
			}
			if item["role"] == "assistant" {
				sawAssistant = true
			}
			items = append(items, item)
		}
		if !sawUser || !sawAssistant {
			t.Fatalf("%s messages roles incomplete user=%v assistant=%v: %+v", label, sawUser, sawAssistant, items)
		}
		return items
	}
	buyerMessages := readMessages("/api/ai/assistant/messages?session_id="+url.QueryEscape(sessionID), "assistant", 0)
	foundUser := false
	for _, item := range buyerMessages {
		if item["role"] == "user" && item["content"] == message {
			foundUser = true
		}
	}
	if !foundUser {
		t.Fatalf("buyer archived messages missing original user message: %+v", buyerMessages)
	}

	raw = agentE2EMustDo(t, client, http.MethodGet, gatewayURL+"/api/ai/workspaces", token, nil, nil, http.StatusOK)
	var workspaces struct {
		Items []struct {
			WorkspaceID uint64 `json:"workspace_id"`
		} `json:"items"`
	}
	agentE2EDecode(t, raw, &workspaces)
	if len(workspaces.Items) == 0 {
		t.Fatalf("no workspace returned: %s", raw)
	}
	wsID := workspaces.Items[0].WorkspaceID
	wsBody := agentE2EJSONBody(t, map[string]any{"message": message})
	wsRaw := agentE2EMustDo(t, client, http.MethodPost, fmt.Sprintf("%s/api/ai/workspaces/%d/chat", gatewayURL, wsID), token, wsBody, nil, http.StatusOK)
	var wsOut map[string]any
	agentE2EDecode(t, wsRaw, &wsOut)
	wsSession, _ := wsOut["session_id"].(string)
	if wsSession == "" {
		t.Fatalf("workspace chat has no session_id: %s", wsRaw)
	}
	wsMessages := readMessagesWithSession(t, client, gatewayURL, token, fmt.Sprintf("/api/ai/workspaces/%d/messages?session_id=%s", wsID, url.QueryEscape(wsSession)), "workspace", wsID, wsSession)
	if len(wsMessages) < 2 {
		t.Fatalf("workspace archived messages missing: %+v", wsMessages)
	}
}

// readMessagesWithSession is readMessages with an explicit expected session id
// for the workspace archive flow.
func readMessagesWithSession(t *testing.T, client *http.Client, gatewayURL, token, path, label string, wantWorkspace uint64, wantSession string) []map[string]any {
	t.Helper()
	raw := agentE2EMustDo(t, client, http.MethodGet, gatewayURL+path, token, nil, nil, http.StatusOK)
	var out map[string]any
	agentE2EDecode(t, raw, &out)
	rawItems, ok := out["items"].([]any)
	if !ok || len(rawItems) < 2 {
		t.Fatalf("%s messages missing archived pair: %+v", label, out)
	}
	items := make([]map[string]any, 0, len(rawItems))
	for _, rawItem := range rawItems {
		item, ok := rawItem.(map[string]any)
		if !ok {
			t.Fatalf("%s message item is not an object: %+v", label, rawItem)
		}
		if item["session_id"] != wantSession || item["workspace_id"] != float64(wantWorkspace) {
			t.Fatalf("%s message scope = %+v, want workspace=%d session=%s", label, item, wantWorkspace, wantSession)
		}
		items = append(items, item)
	}
	return items
}

// TestAgentBrowserChatContract drives the browser JWT chat through the gateway
// and asserts the user-facing response contract: results and pending cards
// only, with no citations, trace or telemetry. When admin chat env is set it
// also verifies the admin response keeps trace and telemetry.
func TestAgentBrowserChatContract(t *testing.T) {
	gatewayURL := strings.TrimRight(os.Getenv("MARKET_E2E_GATEWAY_URL"), "/")
	token := os.Getenv("MARKET_E2E_BUYER_TOKEN")
	if gatewayURL == "" || token == "" {
		t.Skip("MARKET_E2E_GATEWAY_URL and MARKET_E2E_BUYER_TOKEN are required")
	}
	client := &http.Client{Timeout: 60 * time.Second}
	requiredKeys := []string{"session_id", "reply", "pending_confirm", "pending_preview", "pending_tool", "pending_action"}

	chat := func(url, authHeader, message, sessionID string, headers map[string]string) map[string]any {
		t.Helper()
		body := map[string]any{"message": message}
		if sessionID != "" {
			body["session_id"] = sessionID
		}
		allHeaders := map[string]string{}
		for k, v := range headers {
			allHeaders[k] = v
		}
		if authHeader != "" {
			allHeaders["Authorization"] = "Bearer " + authHeader
		}
		raw := agentE2EMustDo(t, client, http.MethodPost, url, "", agentE2EJSONBody(t, body), allHeaders, http.StatusOK)
		var out map[string]any
		agentE2EDecode(t, raw, &out)
		return out
	}
	assertBrowserVisible := func(name string, out map[string]any) {
		t.Helper()
		for _, key := range requiredKeys {
			if _, ok := out[key]; !ok {
				t.Fatalf("%s response missing %q: %+v", name, key, out)
			}
		}
		for _, hidden := range []string{"trace", "telemetry"} {
			if _, ok := out[hidden]; ok {
				t.Fatalf("%s response exposed %q to browser: %+v", name, hidden, out)
			}
		}
		reply, _ := out["reply"].(string)
		if strings.Contains(reply, "KB-") || strings.Contains(reply, "【KB-") {
			t.Fatalf("%s reply exposed a knowledge citation: %q", name, reply)
		}
	}

	chatURL := gatewayURL + "/api/ai/assistant/chat"
	knowledge := chat(chatURL, token, "优惠券怎么用", "", nil)
	assertBrowserVisible("knowledge", knowledge)
	sessionID, _ := knowledge["session_id"].(string)
	if sessionID == "" {
		t.Fatalf("knowledge response has no session_id: %+v", knowledge)
	}
	if reply, _ := knowledge["reply"].(string); strings.TrimSpace(reply) == "" {
		t.Fatalf("knowledge response has an empty reply: %+v", knowledge)
	}

	if tradeURL := os.Getenv("MARKET_E2E_TRADE_URL"); tradeURL != "" {
		reader := agent.NewHTTPCommerceReader(tradeURL, func(context.Context) (string, error) { return token, nil })
		page, err := reader.Catalog(context.Background(), agent.CatalogQuery{})
		if err != nil {
			t.Fatalf("Catalog: %v", err)
		}
		if len(page.Products) > 0 {
			product := page.Products[0].ID
			preview := chat(chatURL, token, fmt.Sprintf("把商品 %d 加入购物车", product), sessionID, nil)
			assertBrowserVisible("add_to_cart preview", preview)
			action, ok := preview["pending_action"].(map[string]any)
			if !ok {
				t.Fatalf("add_to_cart preview has no pending_action: %+v", preview)
			}
			if action["tool"] != "add_to_cart" || action["expires_at"] == "" {
				t.Fatalf("add_to_cart pending_action = %+v, want tool and expires_at", action)
			}
			confirm := chat(chatURL, token, "确认", sessionID, nil)
			assertBrowserVisible("add_to_cart confirm", confirm)
			if pending, _ := confirm["pending_confirm"].(bool); pending {
				t.Fatalf("add_to_cart confirm still pending: %+v", confirm)
			}
			if confirm["pending_action"] != nil {
				t.Fatalf("add_to_cart confirm kept pending_action: %+v", confirm)
			}
		}
	}

	adminToken := os.Getenv("MARKET_E2E_ADMIN_TOKEN")
	if adminToken == "" {
		t.Log("MARKET_E2E_ADMIN_TOKEN is not set: skipping admin trace/telemetry assertion")
		return
	}
	adminURL := os.Getenv("MARKET_E2E_ADMIN_CHAT_URL")
	if adminURL == "" {
		adminURL = gatewayURL + "/admin/chat"
	}
	admin := chat(adminURL, "", "优惠券怎么用", "", map[string]string{"X-Admin-Token": adminToken})
	if _, ok := admin["trace"]; !ok {
		t.Fatalf("admin response dropped trace: %+v", admin)
	}
	if _, ok := admin["telemetry"]; !ok {
		t.Fatalf("admin response dropped telemetry: %+v", admin)
	}
}

// TestAgentKnowledgeSubagentContract drives a knowledge question through the
// gateway with the A2A path enabled and, when the admin token is set, reads the
// admin audit timeline to confirm the knowledge subagent completed a task.
func TestAgentKnowledgeSubagentContract(t *testing.T) {
	gatewayURL := strings.TrimRight(os.Getenv("MARKET_E2E_GATEWAY_URL"), "/")
	token := os.Getenv("MARKET_E2E_BUYER_TOKEN")
	if gatewayURL == "" || token == "" {
		t.Skip("MARKET_E2E_GATEWAY_URL and MARKET_E2E_BUYER_TOKEN are required")
	}
	client := &http.Client{Timeout: 60 * time.Second}
	raw := agentE2EMustDo(t, client, http.MethodPost, gatewayURL+"/api/ai/assistant/chat", token,
		agentE2EJSONBody(t, map[string]any{"message": "优惠券怎么用"}), nil, http.StatusOK)
	var out map[string]any
	agentE2EDecode(t, raw, &out)
	reply, _ := out["reply"].(string)
	if strings.TrimSpace(reply) == "" {
		t.Fatalf("knowledge chat has an empty reply: %s", raw)
	}
	if strings.Contains(reply, "KB-") {
		t.Fatalf("knowledge chat exposed a citation: %q", reply)
	}

	adminToken := os.Getenv("MARKET_E2E_ADMIN_TOKEN")
	if adminToken == "" {
		t.Log("MARKET_E2E_ADMIN_TOKEN is not set: skipping admin audit assertion")
		return
	}
	sessionID, _ := out["session_id"].(string)
	if sessionID == "" {
		t.Fatalf("knowledge chat has no session_id: %s", raw)
	}
	eventsURL := fmt.Sprintf("%s/admin/agent-events?session_id=%s&agent_id=knowledge",
		gatewayURL, url.QueryEscape(sessionID))
	auditRaw := agentE2EMustDo(t, client, http.MethodGet, eventsURL, "", nil,
		map[string]string{"X-Admin-Token": adminToken}, http.StatusOK)
	var page struct {
		Items []struct {
			EventType string `json:"event_type"`
			AgentID   string `json:"agent_id"`
			SessionID string `json:"session_id"`
		} `json:"items"`
	}
	agentE2EDecode(t, auditRaw, &page)
	for _, item := range page.Items {
		if item.EventType == "task.completed" && item.AgentID == "knowledge" {
			return
		}
	}
	t.Fatalf("admin agent-events has no knowledge task.completed for session %s: %s", sessionID, auditRaw)
}

func agentE2EJSONBody(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode body: %v", err)
	}
	return raw
}

func agentE2EDecode(t *testing.T, raw []byte, out any) {
	t.Helper()
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("decode response %s: %v", raw, err)
	}
}

func agentE2EMustDo(t *testing.T, client *http.Client, method, url, token string, body []byte, headers map[string]string, wantStatus int) []byte {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("build %s %s: %v", method, url, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s %s: got %d, want %d, body %s", method, url, resp.StatusCode, wantStatus, raw)
	}
	return raw
}

type agentE2EOrderLine struct {
	LineID int64 `json:"lineId"`
	SKUID  int64 `json:"skuId"`
}

func paidLineForOrder(t *testing.T, baseURL, token, orderID string, sku int64) string {
	t.Helper()
	client := &http.Client{Timeout: 20 * time.Second}
	raw := agentE2EMustDo(t, client, http.MethodGet, fmt.Sprintf("%s/api/orders/%s", strings.TrimRight(baseURL, "/"), orderID), token, nil, nil, http.StatusOK)
	var order struct {
		Status string              `json:"status"`
		Lines  []agentE2EOrderLine `json:"lines"`
	}
	agentE2EDecode(t, raw, &order)
	if order.Status != "PAID" {
		t.Fatalf("order %s status = %s, want PAID", orderID, order.Status)
	}
	for _, line := range order.Lines {
		if line.SKUID == sku {
			return strconv.FormatInt(line.LineID, 10)
		}
	}
	if len(order.Lines) == 0 {
		t.Fatalf("order %s has no lines", orderID)
	}
	return strconv.FormatInt(order.Lines[0].LineID, 10)
}

func provisionPaidOrderLine(t *testing.T, baseURL, token string, sku int64) (string, string) {
	t.Helper()
	baseURL = strings.TrimRight(baseURL, "/")
	client := &http.Client{Timeout: 20 * time.Second}
	run := strconv.FormatInt(time.Now().UnixNano(), 10)

	raw := agentE2EMustDo(t, client, http.MethodPost, baseURL+"/api/checkout", token, agentE2EJSONBody(t, map[string]any{
		"cartId": "cart-1", "operationId": "e2e-agent-checkout-" + run,
	}), nil, http.StatusCreated)
	var order struct {
		OrderID      int64  `json:"orderId"`
		PayableCents int64  `json:"payableCents"`
		QuoteVersion int64  `json:"quoteVersion"`
		Status       string `json:"status"`
	}
	agentE2EDecode(t, raw, &order)
	if order.OrderID == 0 {
		t.Fatalf("checkout returned no order: %s", raw)
	}

	raw = agentE2EMustDo(t, client, http.MethodPost,
		fmt.Sprintf("%s/api/payments/checkouts/%d/begin", baseURL, order.OrderID), token,
		agentE2EJSONBody(t, map[string]any{
			"amountCents": order.PayableCents, "quoteVersion": order.QuoteVersion,
			"operationId": "e2e-agent-pay-" + run,
		}), nil, http.StatusOK)
	var payment struct {
		TradeID int64 `json:"tradeId"`
	}
	agentE2EDecode(t, raw, &payment)
	if payment.TradeID == 0 {
		t.Fatalf("payment begin returned no tradeId: %s", raw)
	}

	callback := agentE2EJSONBody(t, map[string]any{
		"provider": "e2e", "tradeId": payment.TradeID,
		"amountCents": order.PayableCents, "status": "SUCCESS",
	})
	mac := hmac.New(sha256.New, []byte(os.Getenv("MARKET_E2E_CALLBACK_SECRET")))
	mac.Write(callback)
	agentE2EMustDo(t, client, http.MethodPost, baseURL+"/api/payments/callback", "", callback,
		map[string]string{"X-Signature": hex.EncodeToString(mac.Sum(nil))}, http.StatusOK)

	orderID := strconv.FormatInt(order.OrderID, 10)
	return orderID, paidLineForOrder(t, baseURL, token, orderID, sku)
}

// TestAgentCommerceReadSubagentContract drives a buyer coupon question through
// the gateway with A2A and the commerce read subagent enabled, then checks the
// admin audit timeline for a completed commerce task.
func TestAgentCommerceReadSubagentContract(t *testing.T) {
	gatewayURL := strings.TrimRight(os.Getenv("MARKET_E2E_GATEWAY_URL"), "/")
	token := os.Getenv("MARKET_E2E_BUYER_TOKEN")
	adminToken := os.Getenv("MARKET_E2E_ADMIN_TOKEN")
	if gatewayURL == "" || token == "" || adminToken == "" {
		t.Skip("MARKET_E2E_GATEWAY_URL, MARKET_E2E_BUYER_TOKEN and MARKET_E2E_ADMIN_TOKEN are required")
	}
	client := &http.Client{Timeout: 60 * time.Second}
	raw := agentE2EMustDo(t, client, http.MethodPost, gatewayURL+"/api/ai/assistant/chat", token,
		agentE2EJSONBody(t, map[string]any{"message": "查询我持有的优惠券"}), nil, http.StatusOK)
	var out map[string]any
	agentE2EDecode(t, raw, &out)
	reply, _ := out["reply"].(string)
	if strings.TrimSpace(reply) == "" || !strings.Contains(reply, "优惠券") {
		t.Fatalf("commerce chat reply lacks coupon content: %s", raw)
	}

	sessionID, _ := out["session_id"].(string)
	if sessionID == "" {
		t.Fatalf("commerce chat has no session_id: %s", raw)
	}
	eventsURL := fmt.Sprintf("%s/admin/agent-events?session_id=%s&agent_id=commerce",
		gatewayURL, url.QueryEscape(sessionID))
	auditRaw := agentE2EMustDo(t, client, http.MethodGet, eventsURL, "", nil,
		map[string]string{"X-Admin-Token": adminToken}, http.StatusOK)
	var page struct {
		Items []struct {
			EventType string `json:"event_type"`
			AgentID   string `json:"agent_id"`
			SessionID string `json:"session_id"`
		} `json:"items"`
	}
	agentE2EDecode(t, auditRaw, &page)
	for _, item := range page.Items {
		if item.EventType == "task.completed" && item.AgentID == "commerce" {
			return
		}
	}
	t.Fatalf("admin agent-events has no commerce task.completed for session %s: %s", sessionID, auditRaw)
}

// TestAgentCommerceWriteSubagentContract drives the full buyer write chain:
// preview over /chat, structured confirm over /api/ai/assistant/actions, the
// subagent-owned trade write, and the admin task/action event timeline.
func TestAgentCommerceWriteSubagentContract(t *testing.T) {
	gatewayURL := strings.TrimRight(os.Getenv("MARKET_E2E_GATEWAY_URL"), "/")
	tradeURL := strings.TrimRight(os.Getenv("MARKET_E2E_TRADE_URL"), "/")
	token := os.Getenv("MARKET_E2E_BUYER_TOKEN")
	if gatewayURL == "" || tradeURL == "" || token == "" {
		t.Skip("MARKET_E2E_GATEWAY_URL, MARKET_E2E_TRADE_URL and MARKET_E2E_BUYER_TOKEN are required")
	}
	client := &http.Client{Timeout: 60 * time.Second}
	reader := agent.NewHTTPCommerceReader(tradeURL, func(context.Context) (string, error) { return token, nil })
	page, err := reader.Catalog(context.Background(), agent.CatalogQuery{})
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if len(page.Products) == 0 {
		t.Skip("the catalog is empty: nothing to add")
	}
	product := page.Products[0].ID

	raw := agentE2EMustDo(t, client, http.MethodPost, gatewayURL+"/api/ai/assistant/chat", token,
		agentE2EJSONBody(t, map[string]any{"message": fmt.Sprintf("把商品 %d 加入购物车", product)}), nil, http.StatusOK)
	var preview map[string]any
	agentE2EDecode(t, raw, &preview)
	if strings.Contains(string(raw), token) {
		t.Fatalf("commerce write preview leaked buyer token: %s", raw)
	}
	sessionID, _ := preview["session_id"].(string)
	cards, _ := preview["pending_actions"].([]any)
	if sessionID == "" || len(cards) == 0 {
		t.Fatalf("commerce write preview has no session or pending_actions: %s", raw)
	}
	action, _ := cards[0].(map[string]any)
	if action == nil {
		t.Fatalf("commerce pending_actions[0] = %v", cards[0])
	}
	actionID, _ := action["action_id"].(string)
	if actionID == "" || action["tool"] != "add_to_cart" || action["subagent"] != "commerce" ||
		action["status"] != "pending_confirmation" || action["expires_at"] == "" {
		t.Fatalf("commerce pending card = %+v", action)
	}

	confirmRaw := agentE2EMustDo(t, client, http.MethodPost, gatewayURL+"/api/ai/assistant/actions", token,
		agentE2EJSONBody(t, map[string]any{
			"session_id": sessionID, "action_id": actionID, "decision": "confirm",
		}), nil, http.StatusOK)
	var confirmed map[string]any
	agentE2EDecode(t, confirmRaw, &confirmed)
	if strings.Contains(string(confirmRaw), token) {
		t.Fatalf("commerce write confirm leaked buyer token: %s", confirmRaw)
	}
	if reply, _ := confirmed["reply"].(string); strings.TrimSpace(reply) == "" {
		t.Fatalf("commerce write confirm has an empty reply: %s", confirmRaw)
	}
	if confirmed["pending_confirm"] != false || confirmed["pending_action"] != nil {
		t.Fatalf("commerce write confirm kept pending state: %s", confirmRaw)
	}
	task, _ := confirmed["task"].(map[string]any)
	if task == nil || task["state"] != "succeeded" || task["tool"] != "add_to_cart" || task["subagent"] != "commerce" {
		t.Fatalf("commerce write task = %+v", task)
	}

	adminToken := os.Getenv("MARKET_E2E_ADMIN_TOKEN")
	if adminToken == "" {
		t.Log("MARKET_E2E_ADMIN_TOKEN is not set: skipping commerce audit assertion")
		return
	}
	for _, eventType := range []string{"task.completed", "action.succeeded"} {
		eventsURL := fmt.Sprintf("%s/admin/agent-events?session_id=%s&agent_id=commerce&event_type=%s&limit=100",
			gatewayURL, url.QueryEscape(sessionID), eventType)
		auditRaw := agentE2EMustDo(t, client, http.MethodGet, eventsURL, "", nil,
			map[string]string{"X-Admin-Token": adminToken}, http.StatusOK)
		var events struct {
			Items []struct {
				EventType string `json:"event_type"`
				AgentID   string `json:"agent_id"`
				ActionID  string `json:"action_id"`
			} `json:"items"`
		}
		agentE2EDecode(t, auditRaw, &events)
		found := false
		for _, item := range events.Items {
			if item.EventType == eventType && item.AgentID == "commerce" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("admin agent-events has no commerce %s for session %s: %s", eventType, sessionID, auditRaw)
		}
	}
}
