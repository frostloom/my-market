package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/libs/go/authcontext"
)

type batchFakeReader struct {
	version  int64
	lines    map[int64]int64
	products map[int64]CommerceProduct
	applyErr map[int64]error
	patchErr map[int64]error
	applied  []int64
	patches  []string
}

func (r *batchFakeReader) CartVersion(context.Context, string) (int64, error) {
	return r.version, nil
}

func (r *batchFakeReader) Order(context.Context, string, string) (CommerceOrder, error) {
	return CommerceOrder{}, nil
}

func (r *batchFakeReader) Coupons(context.Context, string) ([]CommerceCoupon, error) {
	return nil, nil
}

func (r *batchFakeReader) AfterSales(context.Context, string, string) (CommerceAfterSale, error) {
	return CommerceAfterSale{}, nil
}

func (r *batchFakeReader) ApplyCartChange(_ context.Context, _ string, cmd CartChangeCommand) (string, error) {
	if err := r.applyErr[cmd.ProductID]; err != nil {
		return "", err
	}
	r.applied = append(r.applied, cmd.ProductID)
	r.version++
	return fmt.Sprintf("%d", r.version), nil
}

func (r *batchFakeReader) CartSnapshot(context.Context, string) (CartSnapshot, error) {
	lines := make([]CartLine, 0, len(r.lines))
	for sku, quantity := range r.lines {
		lines = append(lines, CartLine{SKU: sku, Quantity: quantity})
	}
	return CartSnapshot{Version: r.version, Lines: lines}, nil
}

func (r *batchFakeReader) SetCartLineQuantity(_ context.Context, _ string, skuID, quantity int64) (string, error) {
	if err := r.patchErr[skuID]; err != nil {
		return "", err
	}
	r.patches = append(r.patches, fmt.Sprintf("%d:%d", skuID, quantity))
	r.version++
	return fmt.Sprintf("%d", r.version), nil
}

func (r *batchFakeReader) Product(_ context.Context, id int64) (CommerceProduct, error) {
	product, ok := r.products[id]
	if !ok {
		return CommerceProduct{}, commerceUserErrorf("商品 %d 不存在或暂不可售", id)
	}
	return product, nil
}

func newBatchTools(t *testing.T, reader *batchFakeReader) *CommerceTools {
	t.Helper()
	tools, err := NewCommerceTools(CommerceConfig{
		Reader: reader,
		Now:    func() time.Time { return time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC) },
		Nonces: func() string { return "batch-nonce" },
	})
	if err != nil {
		t.Fatal(err)
	}
	return tools
}

func batchArgs(products ...int64) map[string]any {
	items := make([]map[string]any, 0, len(products))
	for _, id := range products {
		items = append(items, map[string]any{"product_id": float64(id), "quantity": float64(1)})
	}
	return map[string]any{"items": items}
}

func TestBatchAddToCartPreviewBindsCartSnapshotAndOperationIds(t *testing.T) {
	reader := &batchFakeReader{
		version: 3,
		lines:   map[int64]int64{101: 2},
		products: map[int64]CommerceProduct{
			101: {ID: 101, SKU: 101, ShopID: 7, Name: "模型A", AvailableStock: 5},
			102: {ID: 102, SKU: 102, ShopID: 8, Name: "模型B", AvailableStock: 9},
		},
	}
	tools := newBatchTools(t, reader)
	p := authcontext.Principal{SubjectID: "buyer-1"}
	preview, err := PreviewCommerceWrite(context.Background(), tools, p, commerceBatchAddToCart, batchArgs(101, 102))
	if err != nil {
		t.Fatalf("PreviewCommerceWrite: %v", err)
	}
	if preview.Token == "" || !strings.Contains(preview.Preview, "模型A") || !strings.Contains(preview.Preview, "模型B") ||
		!strings.Contains(preview.Preview, "恢复") {
		t.Fatalf("preview = %+v", preview)
	}
	if preview.Args["cart_version"] != int64(3) {
		t.Fatalf("resolved args = %+v", preview.Args)
	}
	items, ok := preview.Args["items"].([]map[string]any)
	if !ok || len(items) != 2 || items[0]["original_quantity"] != int64(2) ||
		items[1]["original_quantity"] != int64(0) || items[0]["operation_id"] == items[1]["operation_id"] {
		t.Fatalf("resolved items = %#v", preview.Args["items"])
	}

	reply, err := ConfirmCommerceWrite(context.Background(), tools, p, commerceBatchAddToCart, preview.Token, preview.Args)
	if err != nil {
		t.Fatalf("ConfirmCommerceWrite: %v", err)
	}
	if !strings.Contains(reply, "2 件") || len(reader.applied) != 2 || reader.applied[0] != 101 || reader.applied[1] != 102 {
		t.Fatalf("reply=%q applied=%v", reply, reader.applied)
	}
}

func TestBatchAddToCartCompensatesEarlierStepsInReverseOnFailure(t *testing.T) {
	reader := &batchFakeReader{
		version:  3,
		lines:    map[int64]int64{101: 2},
		applyErr: map[int64]error{102: errors.New("trade unavailable")},
		products: map[int64]CommerceProduct{
			101: {ID: 101, SKU: 101, ShopID: 7, Name: "模型A", AvailableStock: 5},
			102: {ID: 102, SKU: 102, ShopID: 8, Name: "模型B", AvailableStock: 9},
		},
	}
	tools := newBatchTools(t, reader)
	p := authcontext.Principal{SubjectID: "buyer-1"}
	preview, err := PreviewCommerceWrite(context.Background(), tools, p, commerceBatchAddToCart, batchArgs(101, 102))
	if err != nil {
		t.Fatal(err)
	}
	var checkpoints []BatchCartProgress
	_, err = ConfirmCommerceWriteWithCheckpoint(context.Background(), tools, p, commerceBatchAddToCart,
		preview.Token, preview.Args, func(progress BatchCartProgress) error {
			checkpoints = append(checkpoints, progress)
			return nil
		})
	if !errors.Is(err, ErrBatchCompensated) {
		t.Fatalf("err = %v, want ErrBatchCompensated", err)
	}
	if reply := commerceErrorReply(err); !strings.Contains(reply, "恢复原数量") {
		t.Fatalf("reply = %q", reply)
	}
	if len(reader.patches) != 2 || reader.patches[0] != "102:0" || reader.patches[1] != "101:2" {
		t.Fatalf("patches = %v, want reverse-order restore of 102 then 101", reader.patches)
	}
	last := checkpoints[len(checkpoints)-1]
	if last.CompensationStatus != CompensationCompensated || len(last.Steps) != 2 {
		t.Fatalf("last checkpoint = %+v", last)
	}
	for _, step := range last.Steps {
		if step.Status != BatchStepCompensated {
			t.Fatalf("step = %+v, want compensated", step)
		}
	}
}

func TestBatchAddToCartReportsCompensationFailure(t *testing.T) {
	reader := &batchFakeReader{
		version:  3,
		lines:    map[int64]int64{},
		applyErr: map[int64]error{102: errors.New("trade unavailable")},
		patchErr: map[int64]error{101: errors.New("restore failed")},
		products: map[int64]CommerceProduct{
			101: {ID: 101, SKU: 101, ShopID: 7, Name: "模型A", AvailableStock: 5},
			102: {ID: 102, SKU: 102, ShopID: 8, Name: "模型B", AvailableStock: 9},
		},
	}
	tools := newBatchTools(t, reader)
	p := authcontext.Principal{SubjectID: "buyer-1"}
	preview, err := PreviewCommerceWrite(context.Background(), tools, p, commerceBatchAddToCart, batchArgs(101, 102))
	if err != nil {
		t.Fatal(err)
	}
	var last BatchCartProgress
	_, err = ConfirmCommerceWriteWithCheckpoint(context.Background(), tools, p, commerceBatchAddToCart,
		preview.Token, preview.Args, func(progress BatchCartProgress) error {
			last = progress
			return nil
		})
	if !errors.Is(err, ErrCompensationFailed) {
		t.Fatalf("err = %v, want ErrCompensationFailed", err)
	}
	if last.CompensationStatus != CompensationFailedStatus {
		t.Fatalf("compensation status = %q", last.CompensationStatus)
	}
	if last.Steps[0].Status != BatchStepCompensationFailed || last.Steps[1].Status != BatchStepCompensated {
		t.Fatalf("steps = %+v", last.Steps)
	}
	if reply := commerceErrorReply(err); !strings.Contains(reply, "联系客服") {
		t.Fatalf("reply = %q", reply)
	}
}

func TestBatchAddToCartRejectsInvalidItemSets(t *testing.T) {
	reader := &batchFakeReader{
		version: 3,
		products: map[int64]CommerceProduct{
			101: {ID: 101, SKU: 101, ShopID: 7, Name: "模型A", AvailableStock: 5},
		},
	}
	tools := newBatchTools(t, reader)
	p := authcontext.Principal{SubjectID: "buyer-1"}

	if _, err := PreviewCommerceWrite(context.Background(), tools, p, commerceBatchAddToCart, map[string]any{"items": []any{}}); err == nil {
		t.Fatal("empty items accepted")
	}
	duplicate := map[string]any{"items": []map[string]any{
		{"product_id": float64(101), "quantity": float64(1)},
		{"product_id": float64(101), "quantity": float64(1)},
	}}
	if _, err := PreviewCommerceWrite(context.Background(), tools, p, commerceBatchAddToCart, duplicate); err == nil ||
		!strings.Contains(commerceErrorReply(err), "合并数量") {
		t.Fatalf("duplicate items err = %v", err)
	}
	items := make([]map[string]any, 6)
	for i := range items {
		items[i] = map[string]any{"product_id": float64(100 + i), "quantity": float64(1)}
	}
	if _, err := PreviewCommerceWrite(context.Background(), tools, p, commerceBatchAddToCart, map[string]any{"items": items}); err == nil {
		t.Fatal("six items accepted")
	}
}

func TestHTTPCommerceReaderRestoresCartLineWithPatch(t *testing.T) {
	var method, path, auth, body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, auth = r.Method, r.URL.Path, r.Header.Get("Authorization")
		buf := make([]byte, 128)
		n, _ := r.Body.Read(buf)
		body = string(buf[:n])
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"cartVersion":8,"lines":[]}`))
	}))
	defer server.Close()
	reader := NewHTTPCommerceReader(server.URL, func(context.Context) (string, error) { return "buyer-jwt", nil })
	version, err := reader.SetCartLineQuantity(context.Background(), "buyer-1", 101, 2)
	if err != nil {
		t.Fatalf("SetCartLineQuantity: %v", err)
	}
	if version != "8" || method != http.MethodPatch || path != "/api/cart/lines/101" ||
		auth != "Bearer buyer-jwt" || !strings.Contains(body, `"quantity":2`) {
		t.Fatalf("version=%s method=%s path=%s auth=%s body=%s", version, method, path, auth, body)
	}
}
