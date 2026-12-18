package commerce

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/a2a"
)

type memoryEventRecorder struct {
	mu     sync.Mutex
	events []ActionEvent
}

func (r *memoryEventRecorder) RecordActionEvent(_ context.Context, ev ActionEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
	return nil
}

func (r *memoryEventRecorder) typesFor(actionID string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var types []string
	for _, ev := range r.events {
		if ev.ActionID == actionID {
			types = append(types, ev.EventType)
		}
	}
	return types
}

func testCommerceClient(t *testing.T, server *httptest.Server) *a2a.Client {
	t.Helper()
	return a2a.NewClient(server.URL+"/a2a/commerce", testControlToken, testSecret(), server.Client())
}

func previewWrite(t *testing.T, client *a2a.Client, ctx context.Context, caller a2a.CallerContext, skill, input string) confirmationOutput {
	t.Helper()
	task, err := client.SendMessage(ctx, caller, skill, json.RawMessage(input))
	if err != nil {
		t.Fatalf("preview %s: %v", skill, err)
	}
	if task.State != a2a.TaskInputRequired || len(task.Artifacts) != 1 {
		t.Fatalf("preview task = %+v", task)
	}
	artifact := task.Artifacts[0]
	if artifact.Name != ArtifactConfirmation {
		t.Fatalf("artifact name = %q, want %q", artifact.Name, ArtifactConfirmation)
	}
	if err := a2a.ValidateObject(confirmationOutputSchema, artifact.Data); err != nil {
		t.Fatalf("confirmation artifact schema: %v", err)
	}
	rawTask, _ := json.Marshal(task)
	for _, leak := range []string{testBuyerToken, `"token"`} {
		if strings.Contains(string(rawTask), leak) {
			t.Fatalf("preview task leaked %s: %s", leak, rawTask)
		}
	}
	var out confirmationOutput
	if err := json.Unmarshal(artifact.Data, &out); err != nil {
		t.Fatalf("decode confirmation: %v", err)
	}
	if !strings.HasPrefix(out.ActionID, "act_") || out.Status != actionStatusPendingConfirmation ||
		out.CancelPolicy != cancelPolicyBeforeExecute || out.ConfirmationLevel != 1 || out.Irreversible ||
		strings.TrimSpace(out.Summary) == "" {
		t.Fatalf("confirmation = %+v", out)
	}
	if _, err := time.Parse(time.RFC3339, out.ExpiresAt); err != nil {
		t.Fatalf("expires_at = %q: %v", out.ExpiresAt, err)
	}
	return out
}

func TestCommerceWritePreviewAndConfirmOwnedBySubagent(t *testing.T) {
	fake := &fakeTrade{}
	trade := httptest.NewServer(fake.handler(t))
	defer trade.Close()
	server := newTestCommerceServer(t, trade.URL)
	client := testCommerceClient(t, server)
	caller := testCaller()
	buyerCtx := a2a.WithBuyerToken(context.Background(), testBuyerToken)

	preview := previewWrite(t, client, buyerCtx, caller, SkillAddToCart, `{"product_id":101,"quantity":2}`)
	if !strings.Contains(preview.Summary, "101") || !strings.Contains(preview.Summary, "模型A") {
		t.Fatalf("preview summary = %q", preview.Summary)
	}
	if len(fake.cartBodies) != 0 {
		t.Fatalf("preview wrote cart before confirmation: %v", fake.cartBodies)
	}
	if preview.Args["product_id"] != float64(101) || preview.Args["quantity"] != float64(2) ||
		preview.Args["cart_version"] != float64(4) {
		t.Fatalf("resolved args = %v", preview.Args)
	}

	result, err := client.DecideAction(buyerCtx, caller, a2a.ActionDecisionRequest{
		ActionID: preview.ActionID, Decision: "confirm",
	})
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if result.State != actionStatusSucceeded || result.ErrorCode != "" ||
		!strings.Contains(result.StatusMessage, "已加入购物车") {
		t.Fatalf("confirm result = %+v", result)
	}
	if len(fake.cartBodies) != 1 || fake.cartBodies[0]["productId"] != float64(101) ||
		fake.cartBodies[0]["quantity"] != float64(2) || fake.cartBodies[0]["operationId"] == "" {
		t.Fatalf("cart writes = %v", fake.cartBodies)
	}
	requests := fake.snapshot()
	last := requests[len(requests)-1]
	if last.method != http.MethodPost || last.path != "/api/cart/lines" || last.auth != "Bearer "+testBuyerToken {
		t.Fatalf("confirm trade request = %+v", last)
	}

	// Replaying confirm returns the recorded result without touching trade again.
	replay, err := client.DecideAction(buyerCtx, caller, a2a.ActionDecisionRequest{
		ActionID: preview.ActionID, Decision: "confirm",
	})
	if err != nil {
		t.Fatalf("replay confirm: %v", err)
	}
	if replay.State != actionStatusSucceeded || replay.StatusMessage != result.StatusMessage {
		t.Fatalf("replay result = %+v", replay)
	}
	if len(fake.cartBodies) != 1 {
		t.Fatalf("replayed confirm wrote cart again: %v", fake.cartBodies)
	}

	// Another caller cannot confirm or cancel an action it does not own.
	next := previewWrite(t, client, buyerCtx, caller, SkillAddToCart, `{"product_id":101,"quantity":1}`)
	other := caller
	other.SubjectID = "other-buyer"
	foreign, err := client.DecideAction(buyerCtx, other, a2a.ActionDecisionRequest{ActionID: next.ActionID, Decision: "confirm"})
	if err != nil {
		t.Fatalf("foreign confirm: %v", err)
	}
	if foreign.ErrorCode != a2a.ActionErrorNotFound || foreign.State != "" {
		t.Fatalf("foreign result = %+v", foreign)
	}
	if len(fake.cartBodies) != 1 {
		t.Fatalf("foreign confirm wrote cart: %v", fake.cartBodies)
	}
}

func TestCommerceAfterSalePreviewAndConfirmThroughActionDecision(t *testing.T) {
	fake := &fakeTrade{}
	trade := httptest.NewServer(fake.handler(t))
	defer trade.Close()
	server := newTestCommerceServer(t, trade.URL)
	client := testCommerceClient(t, server)
	caller := testCaller()
	buyerCtx := a2a.WithBuyerToken(context.Background(), testBuyerToken)

	preview := previewWrite(t, client, buyerCtx, caller, SkillRequestAfterSale,
		`{"line_id":77,"quantity":1,"reason":"不想要了"}`)
	operationID, _ := preview.Args["operation_id"].(string)
	if operationID == "" || preview.Args["line_id"] != float64(77) {
		t.Fatalf("resolved args = %v", preview.Args)
	}
	result, err := client.DecideAction(buyerCtx, caller, a2a.ActionDecisionRequest{
		ActionID: preview.ActionID, Decision: "confirm",
	})
	if err != nil {
		t.Fatalf("confirm after-sale: %v", err)
	}
	if result.State != actionStatusSucceeded || !strings.Contains(result.StatusMessage, "申请编号 501") {
		t.Fatalf("confirm result = %+v", result)
	}
	if len(fake.afterSaleBodies) != 1 || fake.afterSaleBodies[0]["operationId"] != operationID ||
		fake.afterSaleBodies[0]["quantity"] != float64(1) || fake.afterSaleBodies[0]["reason"] != "不想要了" {
		t.Fatalf("after-sale writes = %v", fake.afterSaleBodies)
	}
	replay, err := client.DecideAction(buyerCtx, caller, a2a.ActionDecisionRequest{
		ActionID: preview.ActionID, Decision: "confirm",
	})
	if err != nil || replay.State != actionStatusSucceeded || len(fake.afterSaleBodies) != 1 {
		t.Fatalf("replay after-sale = %+v err=%v bodies=%v", replay, err, fake.afterSaleBodies)
	}
}

func TestCommerceActionPauseResumeCancelAndAudit(t *testing.T) {
	recorder := &memoryEventRecorder{}
	fake := &fakeTrade{}
	trade := httptest.NewServer(fake.handler(t))
	defer trade.Close()
	server := newTestCommerceServerWithOptions(t, trade.URL, WithEventRecorder(recorder))
	client := testCommerceClient(t, server)
	caller := testCaller()
	buyerCtx := a2a.WithBuyerToken(context.Background(), testBuyerToken)

	preview := previewWrite(t, client, buyerCtx, caller, SkillAddToCart, `{"product_id":101,"quantity":2}`)
	paused, err := client.DecideAction(buyerCtx, caller, a2a.ActionDecisionRequest{ActionID: preview.ActionID, Decision: "pause"})
	if err != nil || paused.State != actionStatusPaused || !strings.Contains(paused.StatusMessage, "已暂停") {
		t.Fatalf("pause = %+v err=%v", paused, err)
	}
	blocked, err := client.DecideAction(buyerCtx, caller, a2a.ActionDecisionRequest{ActionID: preview.ActionID, Decision: "confirm"})
	if err != nil || blocked.ErrorCode != a2a.ActionErrorInvalidState || blocked.State != actionStatusPaused {
		t.Fatalf("confirm paused = %+v err=%v", blocked, err)
	}
	resumed, err := client.DecideAction(buyerCtx, caller, a2a.ActionDecisionRequest{ActionID: preview.ActionID, Decision: "resume"})
	if err != nil || resumed.State != actionStatusPendingConfirmation || !strings.Contains(resumed.StatusMessage, "已恢复") {
		t.Fatalf("resume = %+v err=%v", resumed, err)
	}
	cancelled, err := client.DecideAction(buyerCtx, caller, a2a.ActionDecisionRequest{ActionID: preview.ActionID, Decision: "cancel"})
	if err != nil || cancelled.State != actionStatusCancelled || !strings.Contains(cancelled.StatusMessage, "已取消") {
		t.Fatalf("cancel = %+v err=%v", cancelled, err)
	}
	afterCancel, err := client.DecideAction(buyerCtx, caller, a2a.ActionDecisionRequest{ActionID: preview.ActionID, Decision: "confirm"})
	if err != nil || afterCancel.ErrorCode != a2a.ActionErrorInvalidState {
		t.Fatalf("confirm after cancel = %+v err=%v", afterCancel, err)
	}
	if len(fake.cartBodies) != 0 {
		t.Fatalf("pause/resume/cancel wrote cart: %v", fake.cartBodies)
	}
	types := strings.Join(recorder.typesFor(preview.ActionID), ",")
	for _, want := range []string{"card.created", "card.paused", "card.resumed", "card.cancelled"} {
		if !strings.Contains(types, want) {
			t.Fatalf("action events %q missing %q", types, want)
		}
	}
}

func TestCommerceActionExpiresAndRequiresBuyerToken(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	fake := &fakeTrade{}
	trade := httptest.NewServer(fake.handler(t))
	defer trade.Close()
	server := newTestCommerceServerWithOptions(t, trade.URL, WithNow(func() time.Time { return now }))
	client := testCommerceClient(t, server)
	caller := testCaller()
	buyerCtx := a2a.WithBuyerToken(context.Background(), testBuyerToken)

	preview := previewWrite(t, client, buyerCtx, caller, SkillAddToCart, `{"product_id":101,"quantity":2}`)
	// A decision without the buyer bearer cannot execute the write.
	noBuyer, err := client.DecideAction(context.Background(), caller, a2a.ActionDecisionRequest{
		ActionID: preview.ActionID, Decision: "confirm",
	})
	if err != nil {
		t.Fatalf("confirm without buyer: %v", err)
	}
	if noBuyer.ErrorCode != a2a.ActionErrorBuyerRequired || noBuyer.State != actionStatusPendingConfirmation {
		t.Fatalf("confirm without buyer = %+v", noBuyer)
	}
	if len(fake.cartBodies) != 0 {
		t.Fatalf("confirm without buyer wrote cart: %v", fake.cartBodies)
	}

	// The same action executes once the buyer bearer is present.
	confirmed, err := client.DecideAction(buyerCtx, caller, a2a.ActionDecisionRequest{
		ActionID: preview.ActionID, Decision: "confirm",
	})
	if err != nil || confirmed.State != actionStatusSucceeded {
		t.Fatalf("confirm with buyer = %+v err=%v", confirmed, err)
	}

	another := previewWrite(t, client, buyerCtx, caller, SkillAddToCart, `{"product_id":101,"quantity":1}`)
	now = now.Add(6 * time.Minute)
	expired, err := client.DecideAction(buyerCtx, caller, a2a.ActionDecisionRequest{
		ActionID: another.ActionID, Decision: "confirm",
	})
	if err != nil {
		t.Fatalf("expired confirm: %v", err)
	}
	if expired.State != actionStatusExpired || expired.ErrorCode != a2a.ActionErrorExpired {
		t.Fatalf("expired result = %+v", expired)
	}
	if len(fake.cartBodies) != 1 {
		t.Fatalf("expired action wrote cart: %v", fake.cartBodies)
	}
}
