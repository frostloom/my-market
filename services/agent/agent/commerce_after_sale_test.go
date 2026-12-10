// 售后申请的两阶段工具契约（Plan 4 Task 5：AI 售后只创建申请）。
//
// 为什么单独成文件：`commerce_tools.go` 的确认令牌机制此前只覆盖改购物车。
// 计划要求的四对写工具里，改购物车与售后申请是 AI 客服实际会用的两对；
// 售后尤其重要——它不能是"直接退款"，只能创建一条待商户处理的申请。
//
// 每个测试写明会让它失败的实现改动。
package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// afterSaleReader records what the tool asked for. It extends the read surface
// with the one after-sale write the buyer may perform.
type afterSaleReader struct {
	fakeCommerceReader
	requested *AfterSaleCommand
}

func (r *afterSaleReader) RequestAfterSale(_ context.Context, _ string, cmd AfterSaleCommand) (string, error) {
	copied := cmd
	r.requested = &copied
	return "request-5", nil
}

func newAfterSaleTools(t *testing.T) (*CommerceTools, *afterSaleReader) {
	t.Helper()
	reader := &afterSaleReader{}
	tools, err := NewCommerceTools(CommerceConfig{
		Reader: reader,
		Now:    func() time.Time { return time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC) },
		Nonces: func() string { return "nonce-as" },
	})
	if err != nil {
		t.Fatalf("NewCommerceTools: %v", err)
	}
	return tools, reader
}

// TestAfterSaleIsPreviewedThenConfirmed fails if the after-sale write can run
// without a token. An AI that files a refund request the user never saw is the
// failure this two-phase shape exists to prevent.
func TestAfterSaleIsPreviewedThenConfirmed(t *testing.T) {
	tools, reader := newAfterSaleTools(t)
	ctx := context.Background()
	p := principal("subject-1")
	cmd := AfterSaleCommand{LineID: 42, Quantity: 1, Reason: "商品破损", OperationID: "op-as-1"}

	if _, err := tools.ConfirmAfterSaleRequest(ctx, p, "", cmd); !errors.Is(err, ErrConfirmationTokenRequired) {
		t.Fatalf("a confirm without a token ran: %v", err)
	}
	if reader.requested != nil {
		t.Fatal("the reader was called before the user confirmed")
	}

	preview, err := tools.PreviewAfterSaleRequest(ctx, p, cmd)
	if err != nil {
		t.Fatalf("PreviewAfterSaleRequest: %v", err)
	}
	if preview.Token == "" || preview.Preview == "" {
		t.Fatalf("preview produced no token or text: %+v", preview)
	}
	id, err := tools.ConfirmAfterSaleRequest(ctx, p, preview.Token, cmd)
	if err != nil {
		t.Fatalf("ConfirmAfterSaleRequest: %v", err)
	}
	if id != "request-5" {
		t.Fatalf("confirm returned %q, want the created request id", id)
	}
	if reader.requested == nil || reader.requested.LineID != 42 || reader.requested.Reason != "商品破损" {
		t.Fatalf("the reader got %+v, want the previewed command", reader.requested)
	}
}

// TestAfterSaleTokenBindsTheLineAndReason fails if a token previewed for one
// line can confirm a different line or reason. The user approved a specific
// request; anything else is a different request.
func TestAfterSaleTokenBindsTheLineAndReason(t *testing.T) {
	tools, _ := newAfterSaleTools(t)
	ctx := context.Background()
	p := principal("subject-1")
	preview, err := tools.PreviewAfterSaleRequest(ctx, p,
		AfterSaleCommand{LineID: 42, Quantity: 1, Reason: "破损", OperationID: "op-1"})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	for name, changed := range map[string]AfterSaleCommand{
		"line":   {LineID: 43, Quantity: 1, Reason: "破损", OperationID: "op-1"},
		"reason": {LineID: 42, Quantity: 1, Reason: "不想要了", OperationID: "op-1"},
		"qty":    {LineID: 42, Quantity: 2, Reason: "破损", OperationID: "op-1"},
	} {
		if _, err := tools.ConfirmAfterSaleRequest(ctx, p, preview.Token, changed); !errors.Is(err, ErrConfirmationTokenMismatch) {
			t.Fatalf("%s change was confirmed with the old token: %v", name, err)
		}
	}
}

// TestAfterSaleTokenIsSingleUse fails if one preview can file two requests.
// Two requests against one line is a duplicate claim the merchant must not see.
func TestAfterSaleTokenIsSingleUse(t *testing.T) {
	tools, _ := newAfterSaleTools(t)
	ctx := context.Background()
	p := principal("subject-1")
	cmd := AfterSaleCommand{LineID: 42, Quantity: 1, Reason: "破损", OperationID: "op-1"}
	preview, err := tools.PreviewAfterSaleRequest(ctx, p, cmd)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if _, err := tools.ConfirmAfterSaleRequest(ctx, p, preview.Token, cmd); err != nil {
		t.Fatalf("first confirm: %v", err)
	}
	if _, err := tools.ConfirmAfterSaleRequest(ctx, p, preview.Token, cmd); !errors.Is(err, ErrConfirmationTokenUsed) {
		t.Fatalf("the token filed a second request: %v", err)
	}
}

// TestAfterSaleRequiresAnOperationID fails if a request is filed without the
// buyer's command key. Trade uses it to make a retried request converge; a
// missing key would make every retry a new claim.
func TestAfterSaleRequiresAnOperationID(t *testing.T) {
	tools, _ := newAfterSaleTools(t)
	if _, err := tools.PreviewAfterSaleRequest(context.Background(), principal("subject-1"),
		AfterSaleCommand{LineID: 42, Quantity: 1, Reason: "破损"}); err == nil ||
		!strings.Contains(err.Error(), "operation") {
		t.Fatalf("a preview without an operation id was accepted: %v", err)
	}
}
