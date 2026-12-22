package commerce

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/frostloom/my-market/pkg/a2a"
)

type batchTrade struct {
	mu          sync.Mutex
	version     int64
	lines       map[int64]int64
	failProduct int64
	restores    []string
	requests    []string
}

func newBatchTrade() *batchTrade {
	return &batchTrade{version: 4, lines: map[int64]int64{101: 2}}
}

func (b *batchTrade) handler() http.Handler {
	mux := http.NewServeMux()
	writeCart := func(w http.ResponseWriter) {
		lines := make([]map[string]any, 0, len(b.lines))
		for sku, quantity := range b.lines {
			lines = append(lines, map[string]any{"skuId": sku, "quantity": quantity})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"cartVersion": b.version, "lines": lines})
	}
	mux.HandleFunc("/api/catalog/products/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		id := strings.TrimPrefix(r.URL.Path, "/api/catalog/products/")
		switch id {
		case "101":
			_, _ = w.Write([]byte(`{"productId":101,"skuId":101,"shopId":7,"shopName":"店铺甲","name":"模型A","availableStock":5}`))
		case "102":
			_, _ = w.Write([]byte(`{"productId":102,"skuId":102,"shopId":8,"shopName":"店铺乙","name":"模型B","availableStock":9}`))
		default:
			http.NotFound(w, r)
		}
	})
	mux.HandleFunc("/api/cart", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.requests = append(b.requests, "GET /api/cart")
		w.Header().Set("Content-Type", "application/json")
		writeCart(w)
	})
	mux.HandleFunc("/api/cart/lines", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		b.mu.Lock()
		defer b.mu.Unlock()
		productID := int64(body["productId"].(float64))
		quantity := int64(body["quantity"].(float64))
		b.requests = append(b.requests, "POST /api/cart/lines:"+strconv.FormatInt(productID, 10))
		if productID == b.failProduct {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"message":"cart write failed"}}`))
			return
		}
		b.lines[productID] += quantity
		b.version++
		w.Header().Set("Content-Type", "application/json")
		writeCart(w)
	})
	mux.HandleFunc("/api/cart/lines/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		skuID, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/cart/lines/"), 10, 64)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		quantity := int64(body["quantity"].(float64))
		b.mu.Lock()
		defer b.mu.Unlock()
		b.restores = append(b.restores, strconv.FormatInt(skuID, 10)+":"+strconv.FormatInt(quantity, 10))
		b.requests = append(b.requests, "PATCH /api/cart/lines/"+strconv.FormatInt(skuID, 10))
		if quantity == 0 {
			delete(b.lines, skuID)
		} else {
			b.lines[skuID] = quantity
		}
		b.version++
		w.Header().Set("Content-Type", "application/json")
		writeCart(w)
	})
	return mux
}

func TestCommerceBatchAddToCartCompensatesAcrossActionCheckpoints(t *testing.T) {
	trade := newBatchTrade()
	trade.failProduct = 102
	server := httptest.NewServer(trade.handler())
	defer server.Close()
	store := NewMemoryActionStore()
	recorder := &memoryEventRecorder{}
	commerceServer := newTestCommerceServerWithOptions(t, server.URL,
		WithActionStore(store), WithEventRecorder(recorder))
	client := testCommerceClient(t, commerceServer)
	caller := testCaller()
	ctx := context.Background()
	buyerCtx := a2a.WithBuyerToken(ctx, testBuyerToken)

	preview := previewWrite(t, client, buyerCtx, caller, SkillBatchAddToCart,
		`{"items":[{"product_id":101,"quantity":1},{"product_id":102,"quantity":1}]}`)
	if !strings.Contains(preview.Summary, "模型A") || !strings.Contains(preview.Summary, "模型B") ||
		!strings.Contains(preview.Summary, "恢复") {
		t.Fatalf("preview summary = %q", preview.Summary)
	}
	result, err := client.DecideAction(buyerCtx, caller, a2a.ActionDecisionRequest{
		ActionID: preview.ActionID, Decision: "confirm",
	})
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if result.State != actionStatusFailed || result.CompensationStatus != "compensated" ||
		!strings.Contains(result.StatusMessage, "恢复原数量") || result.Retryable {
		t.Fatalf("confirm result = %+v", result)
	}
	wantRestores := []string{"102:0", "101:2"}
	if strings.Join(trade.restores, ",") != strings.Join(wantRestores, ",") {
		t.Fatalf("restores = %v, want %v", trade.restores, wantRestores)
	}
	if trade.lines[101] != 2 || trade.lines[102] != 0 || trade.version == 4 {
		t.Fatalf("cart after compensation = %v version=%d", trade.lines, trade.version)
	}

	rec, found, err := store.Get(ctx, preview.ActionID)
	if err != nil || !found {
		t.Fatalf("load action record: found=%v err=%v", found, err)
	}
	if rec.Status != actionStatusFailed || rec.CompensationStatus != "compensated" || rec.Token != "" ||
		len(rec.Steps) != 2 || rec.Steps[0].Status != "compensated" || rec.Steps[1].Status != "compensated" {
		t.Fatalf("action record = %+v", rec)
	}
	if rec.Steps[0].OriginalQuantity != 2 || rec.Steps[1].OriginalQuantity != 0 {
		t.Fatalf("step baselines = %+v", rec.Steps)
	}
	types := strings.Join(recorder.typesFor(preview.ActionID), ",")
	for _, want := range []string{"action.step_checkpoint", "action.compensating", "action.compensated", "action.failed"} {
		if !strings.Contains(types, want) {
			t.Fatalf("events %q missing %q", types, want)
		}
	}

	// A later successful batch records succeeded steps and no compensation failure.
	trade.failProduct = 0
	successPreview := previewWrite(t, client, buyerCtx, caller, SkillBatchAddToCart,
		`{"items":[{"product_id":101,"quantity":1},{"product_id":102,"quantity":1}]}`)
	success, err := client.DecideAction(buyerCtx, caller, a2a.ActionDecisionRequest{
		ActionID: successPreview.ActionID, Decision: "confirm",
	})
	if err != nil {
		t.Fatalf("confirm success: %v", err)
	}
	if success.State != actionStatusSucceeded || !strings.Contains(success.StatusMessage, "2 件") {
		t.Fatalf("success result = %+v", success)
	}
	rec, _, _ = store.Get(ctx, successPreview.ActionID)
	if rec.Status != actionStatusSucceeded || len(rec.Steps) != 2 ||
		rec.Steps[0].Status != "succeeded" || rec.Steps[1].Status != "succeeded" {
		t.Fatalf("success record = %+v", rec)
	}
}
