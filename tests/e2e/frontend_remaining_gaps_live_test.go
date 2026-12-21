//go:build e2e_local_gaps

package e2e

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestFrontendRemainingGapsLive exercises the remaining frontend integration
// gaps against the Kind stack: draft product editing, media upload/read and
// WebSocket tickets through both nginx web proxies, order tracking, review
// images, after-sale evidence, workspace billing routes and seckill admin
// proxying.
func TestFrontendRemainingGapsLive(t *testing.T) {
	edge := strings.TrimRight(os.Getenv("MARKET_E2E_EDGE_URL"), "/")
	trade := strings.TrimRight(os.Getenv("MARKET_E2E_TRADE_URL"), "/")
	if edge == "" || trade == "" {
		t.Skip("MARKET_E2E_EDGE_URL and MARKET_E2E_TRADE_URL are required for the live frontend gap suite")
	}
	gateway := strings.TrimRight(os.Getenv("MARKET_E2E_GATEWAY_URL"), "/")
	customerWeb := strings.TrimRight(os.Getenv("MARKET_E2E_CUSTOMER_WEB_URL"), "/")
	operationsWeb := strings.TrimRight(os.Getenv("MARKET_E2E_OPERATIONS_WEB_URL"), "/")
	client := &http.Client{Timeout: 30 * time.Second}
	operator := gapHumanOperatorToken(t)
	buyer := javaTokenFor(t)
	other := javaTokenFor(t)
	run := strconv.FormatInt(time.Now().UnixNano(), 10)

	pngBytes, err := base64.StdEncoding.DecodeString(
		"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatalf("decode test PNG: %v", err)
	}
	mediaURL := "/api/media/frontend-live-" + run + ".png"
	evidenceURL := "/api/media/frontend-live-evidence-" + run + ".png"
	shopID := gapApplyAndApprove(t, client, edge, buyer, operator,
		"前端缺口验证店-"+run, "13800138011")

	t.Run("productDraftEditEnforcesVersionAndMembership", func(t *testing.T) {
		var draft struct {
			ProductID  int64  `json:"productId"`
			Version    int64  `json:"version"`
			Status     string `json:"status"`
			Name       string `json:"name"`
			Spec       string `json:"spec"`
			PriceCents int64  `json:"priceCents"`
		}
		gapExpected(t, client, http.MethodPost, edge+"/api/products", buyer,
			map[string]any{
				"shopId": shopID, "name": "前端草稿商品-" + run, "spec": "初始规格",
				"priceCents": 1290, "aiProduct": false, "entitlementKind": "NONE",
				"images": []string{"/api/media/draft.png"}, "attributes": map[string]string{"材质": "初始"},
			}, &draft, http.StatusCreated)
		if draft.ProductID == 0 || draft.Version == 0 || draft.Status != "DRAFT" {
			t.Fatalf("draft product create = %+v", draft)
		}

		var updated struct {
			ProductID  int64             `json:"productId"`
			Version    int64             `json:"version"`
			Status     string            `json:"status"`
			Name       string            `json:"name"`
			Spec       string            `json:"spec"`
			Images     []string          `json:"images"`
			Attributes map[string]string `json:"attributes"`
		}
		updateBody := map[string]any{
			"expectedVersion": draft.Version, "name": "前端草稿商品更新-" + run,
			"spec": "更新规格", "aiProduct": false, "entitlementPlanRef": "",
			"entitlementKind": "NONE",
			"images":          []string{"/api/media/draft-a.png", "/api/media/draft-b.png"},
			"attributes":      map[string]string{"材质": "更新后", "容量": "600ml"},
		}
		gapExpected(t, client, http.MethodPut,
			fmt.Sprintf("%s/api/products/%d", edge, draft.ProductID), buyer,
			updateBody, &updated, http.StatusOK)
		if updated.Version != draft.Version+1 || updated.Status != "DRAFT" ||
			updated.Name != "前端草稿商品更新-"+run || updated.Spec != "更新规格" ||
			len(updated.Images) != 2 || updated.Attributes["容量"] != "600ml" {
			t.Fatalf("draft product update = %+v", updated)
		}

		stale := map[string]any{
			"expectedVersion": draft.Version, "name": "过期版本", "spec": "stale",
			"aiProduct": false, "entitlementKind": "NONE",
			"images": []string{}, "attributes": map[string]string{},
		}
		if status, body := gapRequest(t, client, http.MethodPut,
			fmt.Sprintf("%s/api/products/%d", edge, draft.ProductID), buyer, stale); status != http.StatusConflict {
			t.Fatalf("stale draft update answered %d (%s), want 409", status, body)
		}
		outsider := map[string]any{
			"expectedVersion": updated.Version, "name": "越权更新", "spec": "outsider",
			"aiProduct": false, "entitlementKind": "NONE",
			"images": []string{}, "attributes": map[string]string{},
		}
		if status, body := gapRequest(t, client, http.MethodPut,
			fmt.Sprintf("%s/api/products/%d", edge, draft.ProductID), other, outsider); status != http.StatusForbidden {
			t.Fatalf("outsider draft update answered %d (%s), want 403", status, body)
		}
	})

	t.Run("mediaUploadReadAndWebsocketProxy", func(t *testing.T) {
		if customerWeb == "" || operationsWeb == "" {
			t.Skip("MARKET_E2E_CUSTOMER_WEB_URL and MARKET_E2E_OPERATIONS_WEB_URL are required")
		}
		uploadBytes := func(baseURL, filename, contentType string, data []byte) (int, []byte) {
			var body bytes.Buffer
			writer := multipart.NewWriter(&body)
			header := make(textproto.MIMEHeader)
			header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, filename))
			header.Set("Content-Type", contentType)
			part, err := writer.CreatePart(header)
			if err != nil {
				t.Fatalf("create multipart file: %v", err)
			}
			if _, err := part.Write(data); err != nil {
				t.Fatalf("write multipart file: %v", err)
			}
			if err := writer.Close(); err != nil {
				t.Fatalf("close multipart: %v", err)
			}
			req, err := http.NewRequest(http.MethodPost, baseURL+"/api/media", &body)
			if err != nil {
				t.Fatalf("build media upload: %v", err)
			}
			req.Header.Set("Content-Type", writer.FormDataContentType())
			req.Header.Set("Authorization", "Bearer "+buyer)
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("upload media to %s: %v", baseURL, err)
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, raw
		}
		upload := func(baseURL string) (int, []byte) {
			return uploadBytes(baseURL, "pixel.png", "image/png", pngBytes)
		}

		status, raw := upload(customerWeb)
		if status != http.StatusCreated {
			t.Fatalf("customer-web media upload answered %d (%s)", status, raw)
		}
		var uploaded struct {
			ID          string `json:"id"`
			URL         string `json:"url"`
			ContentType string `json:"contentType"`
			SizeBytes   int64  `json:"sizeBytes"`
		}
		if err := json.Unmarshal(raw, &uploaded); err != nil {
			t.Fatalf("decode media upload %s: %v", raw, err)
		}
		if uploaded.ID == "" || !strings.HasPrefix(uploaded.URL, "/api/media/") ||
			uploaded.ContentType != "image/png" || uploaded.SizeBytes != int64(len(pngBytes)) {
			t.Fatalf("media upload response = %+v", uploaded)
		}
		mediaURL = uploaded.URL

		for _, base := range []string{customerWeb, operationsWeb} {
			resp, err := client.Get(base + uploaded.URL)
			if err != nil {
				t.Fatalf("GET media via %s: %v", base, err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || !bytes.Equal(body, pngBytes) ||
				!strings.HasPrefix(resp.Header.Get("Content-Type"), "image/png") ||
				!strings.Contains(resp.Header.Get("Cache-Control"), "public") {
				t.Fatalf("media read via %s: status=%d type=%q cache=%q bytes=%d",
					base, resp.StatusCode, resp.Header.Get("Content-Type"),
					resp.Header.Get("Cache-Control"), len(body))
			}
		}

		status, raw = upload(operationsWeb)
		if status != http.StatusCreated {
			t.Fatalf("operations-web media upload answered %d (%s)", status, raw)
		}
		var opUpload struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(raw, &opUpload); err != nil || opUpload.URL == "" {
			t.Fatalf("decode operations-web media upload %s: %v", raw, err)
		}
		evidenceURL = opUpload.URL

		oversizedPNG := make([]byte, 2*1024*1024+1)
		copy(oversizedPNG, pngBytes)
		status, raw = uploadBytes(customerWeb, "oversized.png", "image/png", oversizedPNG)
		var oversizedErr struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if status != http.StatusRequestEntityTooLarge ||
			json.Unmarshal(raw, &oversizedErr) != nil || oversizedErr.Error.Code != "PAYLOAD_TOO_LARGE" {
			t.Fatalf("oversized media upload answered %d (%s), want 413 PAYLOAD_TOO_LARGE", status, raw)
		}

		noAuthBody := bytes.Buffer{}
		writer := multipart.NewWriter(&noAuthBody)
		part, _ := writer.CreateFormFile("file", "pixel.png")
		_, _ = part.Write(pngBytes)
		_ = writer.Close()
		req, _ := http.NewRequest(http.MethodPost, customerWeb+"/api/media", &noAuthBody)
		req.Header.Set("Content-Type", writer.FormDataContentType())
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("anonymous media upload: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("anonymous media upload answered %d, want 401", resp.StatusCode)
		}

		issueTicket := func(base string) string {
			var ticket struct {
				Ticket    string `json:"ticket"`
				ExpiresAt string `json:"expiresAt"`
			}
			gapExpected(t, client, http.MethodPost, base+"/api/messaging/socket-ticket", buyer,
				map[string]any{}, &ticket, http.StatusOK)
			if ticket.Ticket == "" {
				t.Fatal("socket ticket response is empty")
			}
			expires, err := time.Parse(time.RFC3339, ticket.ExpiresAt)
			if err != nil || !expires.After(time.Now()) {
				t.Fatalf("socket ticket expiry = %q (%v)", ticket.ExpiresAt, err)
			}
			return ticket.Ticket
		}

		for _, base := range []string{customerWeb, operationsWeb} {
			ticket := issueTicket(base)
			if statusCode := frontendGapWSHandshake(t, base, "ticket="+url.QueryEscape(ticket)); statusCode != "101" {
				t.Fatalf("websocket upgrade via %s answered %s, want 101", base, statusCode)
			}
			if statusCode := frontendGapWSHandshake(t, base, "ticket="+url.QueryEscape(ticket)); statusCode == "101" {
				t.Fatalf("websocket ticket was accepted twice via %s", base)
			}
		}
		rawTicket := issueTicket(customerWeb)
		if statusCode := frontendGapWSHandshake(t, customerWeb, "subjectId=attacker&ticket=bad-"+rawTicket); statusCode == "101" {
			t.Fatal("websocket handshake with a bad ticket and raw subjectId was accepted")
		}
	})

	t.Run("orderTrackingReviewImagesAndAfterSaleEvidence", func(t *testing.T) {
		productID, _ := gapPublishedProduct(t, client, edge, trade, operator, buyer,
			shopID, "前端轨迹商品-"+run, 1990, 5, "fg-stock-"+run)
		addressID := gapCreateAddress(t, client, edge, buyer, "前端缺口地址-"+run)
		gapClearCart(t, client, trade, buyer)
		gapAddCart(t, client, trade, buyer, productID, shopID, 1, "fg-add-"+run)
		var cart struct {
			CartVersion int64 `json:"cartVersion"`
		}
		gapExpected(t, client, http.MethodGet, trade+"/api/cart", buyer, nil, &cart, http.StatusOK)

		var preview struct {
			PreviewID    int64  `json:"previewId"`
			Hash         string `json:"hash"`
			PayableCents int64  `json:"payableCents"`
		}
		gapExpected(t, client, http.MethodPost, trade+"/api/checkout/preview", buyer,
			map[string]any{"cartVersion": cart.CartVersion, "couponIds": []int64{},
				"addressId": addressID}, &preview, http.StatusOK)
		var order struct {
			OrderID      int64  `json:"orderId"`
			PayableCents int64  `json:"payableCents"`
			QuoteVersion int64  `json:"quoteVersion"`
			Status       string `json:"status"`
			Lines        []struct {
				LineID int64 `json:"lineId"`
			} `json:"lines"`
		}
		gapExpected(t, client, http.MethodPost, trade+"/api/checkout/confirm", buyer,
			map[string]any{"previewId": preview.PreviewID, "previewHash": preview.Hash,
				"operationId": "fg-confirm-" + run}, &order, http.StatusCreated)
		if order.OrderID == 0 || order.Status != "PENDING_PAYMENT" {
			t.Fatalf("confirmed order = %+v", order)
		}
		var confirmedOrder struct {
			Lines []struct {
				LineID int64 `json:"lineId"`
			} `json:"lines"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/orders/%d", trade, order.OrderID), buyer, nil,
			&confirmedOrder, http.StatusOK)
		if len(confirmedOrder.Lines) != 1 || confirmedOrder.Lines[0].LineID == 0 {
			t.Fatalf("confirmed order detail = %+v", confirmedOrder)
		}
		lineID := confirmedOrder.Lines[0].LineID

		var pay struct {
			TradeID  int64  `json:"tradeId"`
			Provider string `json:"provider"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/payments/checkouts/%d/begin", trade, order.OrderID), buyer,
			map[string]any{"amountCents": order.PayableCents, "quoteVersion": order.QuoteVersion,
				"operationId": "fg-pay-" + run}, &pay, http.StatusOK)
		if pay.TradeID == 0 || pay.Provider != "mock" {
			t.Fatalf("begin payment = %+v; %s", pay, gapTrustedPaymentMockNote)
		}
		var completed struct {
			Status string `json:"status"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/payments/mock/%d/complete", trade, pay.TradeID), buyer, nil,
			&completed, http.StatusOK)
		if completed.Status != "SUCCEEDED" {
			t.Fatalf("mock payment complete = %+v", completed)
		}

		var lineVersion int64
		deadline := time.Now().Add(20 * time.Second)
		for {
			var shopOrder struct {
				Lines []struct {
					LineID          int64  `json:"lineId"`
					FulfilmentState string `json:"fulfilmentState"`
					Version         int64  `json:"version"`
				} `json:"lines"`
			}
			gapExpected(t, client, http.MethodGet,
				fmt.Sprintf("%s/api/shops/%d/orders/%d", trade, shopID, order.OrderID), buyer,
				nil, &shopOrder, http.StatusOK)
			found := false
			for _, line := range shopOrder.Lines {
				if line.LineID == lineID && line.FulfilmentState == "READY" {
					lineVersion = line.Version
					found = true
				}
			}
			if found {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("shop order never exposed line %d as READY: %+v", lineID, shopOrder)
			}
			time.Sleep(300 * time.Millisecond)
		}
		trackingRef := "FGTRACK-" + run
		var shipped struct {
			State       string `json:"state"`
			TrackingRef string `json:"trackingRef"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/shops/%d/orders/%d/lines/%d/ship", trade, shopID, order.OrderID, lineID),
			buyer, map[string]any{"trackingRef": trackingRef, "expectedVersion": lineVersion},
			&shipped, http.StatusOK)
		if shipped.State != "SHIPPED" || shipped.TrackingRef != trackingRef {
			t.Fatalf("ship response = %+v", shipped)
		}
		var delivered struct {
			Status string `json:"status"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/orders/%d/lines/%d/delivery", trade, order.OrderID, lineID),
			buyer, map[string]any{"operationId": "fg-deliver-" + run}, &delivered, http.StatusOK)
		if delivered.Status != "DELIVERED" {
			t.Fatalf("delivery response = %+v", delivered)
		}

		var tracking struct {
			OrderID int64 `json:"orderId"`
			Lines   []struct {
				LineID      int64  `json:"lineId"`
				TrackingRef string `json:"trackingRef"`
				Events      []struct {
					Stage string `json:"stage"`
				} `json:"events"`
			} `json:"lines"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/orders/%d/tracking", trade, order.OrderID), buyer, nil,
			&tracking, http.StatusOK)
		if tracking.OrderID != order.OrderID || len(tracking.Lines) != 1 ||
			tracking.Lines[0].LineID != lineID || tracking.Lines[0].TrackingRef != trackingRef {
			t.Fatalf("tracking response = %+v", tracking)
		}
		stages := map[string]bool{}
		for _, event := range tracking.Lines[0].Events {
			stages[event.Stage] = true
		}
		for _, want := range []string{"ORDER_CREATED", "PAYMENT_SUCCEEDED", "SHIPMENT_DISPATCHED", "DELIVERY_CONFIRMED"} {
			if !stages[want] {
				t.Fatalf("tracking events %v missing %s", stages, want)
			}
		}
		if status, body := gapRequest(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/orders/%d/tracking", trade, order.OrderID), other, nil); status != http.StatusForbidden {
			t.Fatalf("stranger reading tracking answered %d (%s), want 403", status, body)
		}

		reviewText := "前端评价图片-" + run
		var review struct {
			ReviewID int64    `json:"reviewId"`
			Status   string   `json:"status"`
			Version  int64    `json:"version"`
			Images   []string `json:"images"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/orders/%d/lines/%d/reviews", trade, order.OrderID, lineID),
			buyer, map[string]any{"rating": 5, "text": reviewText,
				"operationId": "fg-review-" + run, "images": []string{mediaURL}},
			&review, http.StatusCreated)
		if review.ReviewID == 0 || len(review.Images) != 1 || review.Images[0] != mediaURL {
			t.Fatalf("review with images = %+v", review)
		}
		var published struct {
			Status string `json:"status"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/reviews/%d/moderation", trade, review.ReviewID), operator,
			map[string]any{"action": "PUBLISH", "expectedVersion": review.Version},
			&published, http.StatusOK)
		if published.Status != "PUBLISHED" {
			t.Fatalf("review moderation = %+v", published)
		}
		var public []struct {
			ReviewID int64    `json:"reviewId"`
			Images   []string `json:"images"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/shops/%d/reviews", trade, shopID), buyer, nil, &public,
			http.StatusOK)
		foundReview := false
		for _, item := range public {
			if item.ReviewID == review.ReviewID && len(item.Images) == 1 && item.Images[0] == mediaURL {
				foundReview = true
			}
		}
		if !foundReview {
			t.Fatalf("public shop reviews %+v missing review #%d with image", public, review.ReviewID)
		}

		var afterSale struct {
			RequestID int64  `json:"requestId"`
			LineID    int64  `json:"lineId"`
			Status    string `json:"status"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/orders/lines/%d/after-sales", trade, lineID), buyer,
			map[string]any{"quantity": 1, "reason": "前端凭证验收",
				"operationId":  "fg-after-sale-" + run,
				"evidenceRefs": []string{mediaURL, evidenceURL}},
			&afterSale, http.StatusCreated)
		if afterSale.RequestID == 0 || afterSale.Status != "REQUESTED" {
			t.Fatalf("after-sale request = %+v", afterSale)
		}
		var history struct {
			RequestID    int64    `json:"requestId"`
			Status       string   `json:"status"`
			Version      int64    `json:"version"`
			EvidenceRefs []string `json:"evidenceRefs"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/me/after-sales/%d", trade, afterSale.RequestID), buyer,
			nil, &history, http.StatusOK)
		if len(history.EvidenceRefs) != 2 || history.EvidenceRefs[0] != mediaURL ||
			history.EvidenceRefs[1] != evidenceURL {
			t.Fatalf("buyer after-sale history evidence = %+v", history)
		}
		var shopHistory struct {
			RequestID    int64    `json:"requestId"`
			EvidenceRefs []string `json:"evidenceRefs"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/shops/%d/after-sales/%d", trade, shopID, afterSale.RequestID),
			buyer, nil, &shopHistory, http.StatusOK)
		if len(shopHistory.EvidenceRefs) != 2 || shopHistory.EvidenceRefs[0] != mediaURL {
			t.Fatalf("shop after-sale history evidence = %+v", shopHistory)
		}
		var queue []struct {
			RequestID    int64    `json:"requestId"`
			Status       string   `json:"status"`
			EvidenceRefs []string `json:"evidenceRefs"`
		}
		gapExpected(t, client, http.MethodGet, trade+"/api/after-sales/queue?limit=200",
			operator, nil, &queue, http.StatusOK)
		foundQueue := false
		for _, entry := range queue {
			if entry.RequestID == afterSale.RequestID &&
				len(entry.EvidenceRefs) == 2 && entry.EvidenceRefs[0] == mediaURL {
				foundQueue = true
			}
		}
		if !foundQueue {
			t.Fatalf("operator after-sale queue %+v missing #%d with evidence", queue, afterSale.RequestID)
		}
		var rejected struct {
			Status string `json:"status"`
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/after-sales/%d/decision", trade, afterSale.RequestID), buyer,
			map[string]any{"decision": "REJECT", "expectedVersion": history.Version},
			&rejected, http.StatusOK)
		if rejected.Status != "REJECTED" {
			t.Fatalf("after-sale decision = %+v", rejected)
		}
	})

	t.Run("workspaceBillingApi", func(t *testing.T) {
		if gateway == "" {
			t.Skip("MARKET_E2E_GATEWAY_URL is required")
		}
		var workspacePage struct {
			Items []struct {
				WorkspaceID uint64 `json:"workspace_id"`
				Kind        string `json:"kind"`
				Role        string `json:"role"`
			} `json:"items"`
		}
		gapExpected(t, client, http.MethodGet, gateway+"/api/ai/workspaces", buyer, nil,
			&workspacePage, http.StatusOK)
		if len(workspacePage.Items) == 0 {
			t.Fatal("buyer has no workspace")
		}
		workspaceID := workspacePage.Items[0].WorkspaceID
		var access struct {
			CanViewBilling   bool `json:"can_view_billing"`
			CanManageBilling bool `json:"can_manage_billing"`
		}
		gapExpected(t, client, http.MethodGet,
			fmt.Sprintf("%s/api/ai/workspaces/%d/access", gateway, workspaceID), buyer, nil,
			&access, http.StatusOK)
		if !access.CanViewBilling || !access.CanManageBilling {
			t.Fatalf("owner workspace access = %+v, want billing view/manage", access)
		}
		if status, body := gapRequest(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/ai/workspaces/%d/redeem", gateway, workspaceID), buyer,
			map[string]any{"code": "INVALID-" + run}); status != http.StatusBadRequest {
			t.Fatalf("invalid voucher redeem answered %d (%s), want 400", status, body)
		}
		if status, body := gapRequest(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/ai/workspaces/%d/subscription/cancel", gateway, workspaceID),
			buyer, map[string]any{}); status != http.StatusBadRequest {
			t.Fatalf("cancel without subscription answered %d (%s), want 400", status, body)
		}

		var org struct {
			WorkspaceID uint64 `json:"workspace_id"`
		}
		gapExpected(t, client, http.MethodPost, gateway+"/api/ai/workspaces", buyer,
			map[string]any{"name": "前端账单空间-" + run}, &org, http.StatusOK)
		if org.WorkspaceID == 0 {
			t.Fatal("organization workspace create returned no id")
		}
		gapExpected(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/ai/workspaces/%d/members", gateway, org.WorkspaceID), buyer,
			map[string]any{"subject_id": jwtSubject(t, other), "role": "DEVELOPER"}, nil,
			http.StatusOK)
		if status, body := gapRequest(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/ai/workspaces/%d/redeem", gateway, org.WorkspaceID), other,
			map[string]any{"code": "INVALID"}); status != http.StatusForbidden {
			t.Fatalf("developer voucher redeem answered %d (%s), want 403", status, body)
		}
		if status, body := gapRequest(t, client, http.MethodPost,
			fmt.Sprintf("%s/api/ai/workspaces/%d/subscription/cancel", gateway, org.WorkspaceID),
			other, map[string]any{}); status != http.StatusForbidden {
			t.Fatalf("developer subscription cancel answered %d (%s), want 403", status, body)
		}

		if code := os.Getenv("MARKET_E2E_VOUCHER_CODE"); code != "" {
			var redeemed struct {
				AmountCent      int64 `json:"amount_cent"`
				BalanceCent     int64 `json:"balance_cent"`
				AlreadyRedeemed bool  `json:"already_redeemed"`
			}
			gapExpected(t, client, http.MethodPost,
				fmt.Sprintf("%s/api/ai/workspaces/%d/redeem", gateway, workspaceID), buyer,
				map[string]any{"code": code}, &redeemed, http.StatusOK)
			if redeemed.AmountCent <= 0 || redeemed.BalanceCent < redeemed.AmountCent ||
				redeemed.AlreadyRedeemed {
				t.Fatalf("owner workspace redeem = %+v", redeemed)
			}
			var retried struct {
				BalanceCent     int64 `json:"balance_cent"`
				AlreadyRedeemed bool  `json:"already_redeemed"`
			}
			gapExpected(t, client, http.MethodPost,
				fmt.Sprintf("%s/api/ai/workspaces/%d/redeem", gateway, workspaceID), buyer,
				map[string]any{"code": code}, &retried, http.StatusOK)
			if !retried.AlreadyRedeemed || retried.BalanceCent != redeemed.BalanceCent {
				t.Fatalf("workspace redeem retry = %+v", retried)
			}
		}
	})

	t.Run("seckillAdminProxy", func(t *testing.T) {
		if operationsWeb == "" {
			t.Skip("MARKET_E2E_OPERATIONS_WEB_URL is required")
		}
		if status, body := gapRequest(t, client, http.MethodGet,
			operationsWeb+"/api/seckill/admin/activities?limit=10", "", nil); status != http.StatusUnauthorized && status != http.StatusServiceUnavailable {
			t.Fatalf("anonymous seckill admin list answered %d (%s), want 401 or fail-closed 503", status, body)
		}
		if status, body := gapRequest(t, client, http.MethodGet,
			operationsWeb+"/api/seckill/admin/activities?limit=10", buyer, nil); status != http.StatusForbidden {
			t.Fatalf("buyer seckill admin list answered %d (%s), want 403", status, body)
		}
		var page struct {
			Items []json.RawMessage `json:"items"`
		}
		gapExpected(t, client, http.MethodGet,
			operationsWeb+"/api/seckill/admin/activities?limit=10", operator, nil, &page,
			http.StatusOK)
		if status, body := gapRequest(t, client, http.MethodPost,
			operationsWeb+"/api/seckill/admin/activities", operator, map[string]any{}); status != http.StatusBadRequest {
			t.Fatalf("empty seckill create answered %d (%s), want 400", status, body)
		}

		if rawGoods := os.Getenv("MARKET_E2E_SECKILL_GOODS_ID"); rawGoods != "" {
			goodsID, err := strconv.ParseUint(rawGoods, 10, 64)
			if err != nil || goodsID == 0 {
				t.Fatalf("invalid MARKET_E2E_SECKILL_GOODS_ID=%q", rawGoods)
			}
			version := uint64(0)
			if rawVersion := os.Getenv("MARKET_E2E_SECKILL_SALE_MODE_VERSION"); rawVersion != "" {
				version, err = strconv.ParseUint(rawVersion, 10, 64)
				if err != nil {
					t.Fatalf("invalid MARKET_E2E_SECKILL_SALE_MODE_VERSION=%q", rawVersion)
				}
			}
			now := time.Now().UnixMilli()
			var created struct {
				ActivityID       uint64 `json:"activity_id"`
				PromotionState   string `json:"promotion_state"`
				PromotionVersion uint64 `json:"promotion_version"`
			}
			gapExpected(t, client, http.MethodPost,
				operationsWeb+"/api/seckill/admin/activities", operator,
				map[string]any{
					"goods_id": goodsID, "expected_sale_mode_version": version,
					"seckill_price_cent": 900, "quantity": 1,
					"start_at_ms": now + 60_000, "end_at_ms": now + 3_600_000,
				}, &created, http.StatusOK)
			if created.ActivityID == 0 || created.PromotionVersion == 0 {
				t.Fatalf("seckill activity create = %+v", created)
			}
			var stopped struct {
				ActivityID uint64 `json:"activity_id"`
			}
			gapExpected(t, client, http.MethodPost,
				fmt.Sprintf("%s/api/seckill/admin/activities/%d/stop", operationsWeb, created.ActivityID),
				operator, map[string]any{"expected_promotion_version": created.PromotionVersion},
				&stopped, http.StatusOK)
			if stopped.ActivityID != created.ActivityID {
				t.Fatalf("seckill activity stop = %+v", stopped)
			}
		}
	})
}

func frontendGapWSHandshake(t *testing.T, baseURL, query string) string {
	t.Helper()
	parsed, err := url.Parse(baseURL)
	if err != nil {
		t.Fatalf("parse web URL %q: %v", baseURL, err)
	}
	host := parsed.Host
	if !strings.Contains(host, ":") {
		host += ":80"
	}
	conn, err := net.DialTimeout("tcp", host, 10*time.Second)
	if err != nil {
		t.Fatalf("dial websocket %s: %v", host, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	path := "/api/messaging/socket"
	if query != "" {
		path += "?" + query
	}
	key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	request := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\n"+
		"Connection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		path, parsed.Host, key)
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatalf("write websocket handshake: %v", err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("read websocket handshake: %v", err)
	}
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) < 2 {
		t.Fatalf("unexpected websocket handshake status line %q", line)
	}
	return fields[1]
}
