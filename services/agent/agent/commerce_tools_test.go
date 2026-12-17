// commerce_tools 的安全契约测试（Plan 4 Task 5）。
//
// AI 客服能改购物车、领券、起草会话、发起售后，这些写操作必须有用户的明确
// 同意。本测试证明同意的形式：一个绑定主体、命令内容、对象版本、期限和一次性
// nonce 的确认令牌。它同时证明"同意"不能是自然语言——模型的"好的"不是授权。
//
// 每个测试写明会让它失败的实现改动。
package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/frostloom/my-market/libs/go/authcontext"
)

func principal(subject string) authcontext.Principal {
	return authcontext.Principal{SubjectID: subject, Issuer: "https://issuer.test", Audience: "my-market-api"}
}

func newCommerceTools(t *testing.T) *CommerceTools {
	t.Helper()
	clock := func() time.Time { return time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC) }
	tools, err := NewCommerceTools(CommerceConfig{
		Reader: fakeCommerceReader{},
		Now:    clock,
		// A deterministic nonce source so a test can prove single use.
		Nonces: func() string { return "nonce-1" },
	})
	if err != nil {
		t.Fatalf("NewCommerceTools: %v", err)
	}
	return tools
}

// Fails if a bare "yes"/"确认" is accepted as confirmation. The model produces
// that text; if it were authorization, a prompt injection could spend the
// user's money by saying "ok".
func TestNaturalLanguageYesDoesNotConfirm(t *testing.T) {
	tools := newCommerceTools(t)
	ctx := context.Background()
	p := principal("subject-1")

	cmd := CartChangeCommand{ProductID: 9, Quantity: 1, CartVersion: 3}
	preview, err := tools.PreviewCartChange(ctx, p, cmd)
	if err != nil {
		t.Fatalf("PreviewCartChange: %v", err)
	}
	if preview.Token == "" {
		t.Fatal("a preview produced no confirmation token")
	}

	for _, text := range []string{"yes", "确认", "好的", "OK", "没问题", "确定"} {
		// A natural-language answer is not a token. Any rejection is correct
		// here — the point is that none of them is an execution.
		_, err := tools.ConfirmCartChange(ctx, p, text, cmd)
		if err == nil {
			t.Fatalf("%q was accepted as confirmation", text)
		}
	}
}

// Fails if a token issued to one subject is redeemed by another. The subject is
// the buyer the cart belongs to; a token that travelled (shared screen, pasted
// log) must be useless to anyone else.
func TestConfirmationTokenIsBoundToItsSubject(t *testing.T) {
	tools := newCommerceTools(t)
	ctx := context.Background()

	cmd := CartChangeCommand{ProductID: 9, Quantity: 1, CartVersion: 3}
	preview, err := tools.PreviewCartChange(ctx, principal("subject-1"), cmd)
	if err != nil {
		t.Fatalf("PreviewCartChange: %v", err)
	}
	if _, err := tools.ConfirmCartChange(ctx, principal("subject-2"), preview.Token, cmd); !errors.Is(err, ErrConfirmationTokenForeign) {
		t.Fatalf("another subject redeemed the token: %v", err)
	}
}

// Fails if a token is redeemed for a different command than it previewed. The
// hash covers price-relevant fields: a token for "1 × ¥9" must not buy 10.
func TestConfirmationTokenIsBoundToTheCommand(t *testing.T) {
	tools := newCommerceTools(t)
	ctx := context.Background()
	p := principal("subject-1")

	preview, err := tools.PreviewCartChange(ctx, p, CartChangeCommand{ProductID: 9, Quantity: 1, CartVersion: 3})
	if err != nil {
		t.Fatalf("PreviewCartChange: %v", err)
	}
	// The version check cannot hide a missing command binding: a token previewed
	// at version 3 is replayed against a command that also names version 3, so
	// only the hash can refuse it.
	for name, changed := range map[string]CartChangeCommand{
		"quantity": {ProductID: 9, Quantity: 10, CartVersion: 3},
		"product":  {ProductID: 10, Quantity: 1, CartVersion: 3},
	} {
		if _, err := tools.ConfirmCartChange(ctx, p, preview.Token, changed); !errors.Is(err, ErrConfirmationTokenMismatch) {
			t.Fatalf("%s change was confirmed with the old token: %v", name, err)
		}
	}
	// A command naming a newer version is refused before execution by the same
	// binding, and by the cart-version check if it ever reached it.
	if _, err := tools.ConfirmCartChange(ctx, p, preview.Token, CartChangeCommand{ProductID: 9, Quantity: 1, CartVersion: 4}); err == nil {
		t.Fatal("a command with a different version was confirmed")
	}
}

// Fails if an expired token still confirms. A preview the user left open
// overnight must not execute against today's stock.
func TestConfirmationTokenExpires(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	tools, err := NewCommerceTools(CommerceConfig{
		Reader: fakeCommerceReader{},
		Now:    func() time.Time { return now },
		Nonces: func() string { return "nonce-1" },
	})
	if err != nil {
		t.Fatalf("NewCommerceTools: %v", err)
	}
	ctx := context.Background()
	p := principal("subject-1")
	cmd := CartChangeCommand{ProductID: 9, Quantity: 1, CartVersion: 3}
	preview, err := tools.PreviewCartChange(ctx, p, cmd)
	if err != nil {
		t.Fatalf("PreviewCartChange: %v", err)
	}

	now = now.Add(ConfirmationTTL + time.Second)
	if _, err := tools.ConfirmCartChange(ctx, p, preview.Token, cmd); !errors.Is(err, ErrConfirmationTokenExpired) {
		t.Fatalf("an expired token confirmed: %v", err)
	}
}

// Fails if a token can be redeemed twice. Two executions from one preview is a
// double charge; the nonce is consumed on the first successful confirm.
func TestConfirmationTokenIsSingleUse(t *testing.T) {
	tools := newCommerceTools(t)
	ctx := context.Background()
	p := principal("subject-1")
	cmd := CartChangeCommand{ProductID: 9, Quantity: 1, CartVersion: 3}
	preview, err := tools.PreviewCartChange(ctx, p, cmd)
	if err != nil {
		t.Fatalf("PreviewCartChange: %v", err)
	}
	if _, err := tools.ConfirmCartChange(ctx, p, preview.Token, cmd); err != nil {
		t.Fatalf("first confirm: %v", err)
	}
	if _, err := tools.ConfirmCartChange(ctx, p, preview.Token, cmd); !errors.Is(err, ErrConfirmationTokenUsed) {
		t.Fatalf("a token was redeemed twice: %v", err)
	}
}

// Fails if a preview is issued against a stale cart version. The preview must
// carry the version it observed; confirming against a newer cart is a silent
// overwrite of someone else's change.
func TestPreviewRefusesAStaleCartVersion(t *testing.T) {
	tools := newCommerceTools(t)
	ctx := context.Background()

	_, err := tools.PreviewCartChange(ctx, principal("subject-1"), CartChangeCommand{ProductID: 9, Quantity: 1, CartVersion: 2})
	if !errors.Is(err, ErrCartVersionChanged) {
		t.Fatalf("a stale cart version was previewed: %v", err)
	}
}

// Fails if the model can name the buyer. The principal is the only identity:
// a tool argument carrying subject_id is ignored, and the preview records the
// verified one.
func TestModelCannotNameTheBuyer(t *testing.T) {
	tools := newCommerceTools(t)
	ctx := context.Background()

	preview, err := tools.PreviewCartChange(ctx, principal("subject-1"),
		CartChangeCommand{ProductID: 9, Quantity: 1, CartVersion: 3, SubjectID: "someone-else"})
	if err != nil {
		t.Fatalf("PreviewCartChange: %v", err)
	}
	if preview.SubjectID != "subject-1" {
		t.Fatalf("the preview recorded a model-supplied subject: %q", preview.SubjectID)
	}
}

// Fails if a read tool trusts a model-supplied identity. Reads run directly,
// and they must read the verified subject's data.
func TestReadToolsUseTheVerifiedSubject(t *testing.T) {
	tools := newCommerceTools(t)
	reader := tools.Reader().(fakeCommerceReader)
	_ = reader

	order, err := tools.GetOrder(context.Background(), principal("subject-1"), "order-7")
	if err != nil {
		t.Fatalf("GetOrder: %v", err)
	}
	if order.SubjectID != "subject-1" {
		t.Fatalf("GetOrder read %q, want the verified subject", order.SubjectID)
	}

	// A model-supplied subject in the argument is not a parameter at all: the
	// tool has no such field, and the call above proved the verified one wins.
	if strings.Contains(order.SubjectID, "someone-else") {
		t.Fatal("a model-supplied subject reached the read")
	}
}

// Fails if a preview with no token (a read-only tool) is treated as confirmable.
func TestAReadToolHasNoConfirmationToken(t *testing.T) {
	tools := newCommerceTools(t)
	if _, err := tools.ConfirmCartChange(context.Background(), principal("s"), "", CartChangeCommand{}); !errors.Is(err, ErrConfirmationTokenRequired) {
		t.Fatalf("an empty token confirmed: %v", err)
	}
}

// fakeCommerceReader is the trade-service read surface used by the tests.
// CartVersion returns 3; any other requested version is stale.
type fakeCommerceReader struct{}

func (fakeCommerceReader) CartVersion(_ context.Context, subjectID string) (int64, error) {
	return 3, nil
}

func (fakeCommerceReader) Order(_ context.Context, subjectID, orderID string) (CommerceOrder, error) {
	return CommerceOrder{ID: orderID, SubjectID: subjectID, Status: "PAID"}, nil
}

func (fakeCommerceReader) Coupons(_ context.Context, subjectID string) ([]CommerceCoupon, error) {
	return []CommerceCoupon{{ID: 1, SubjectID: subjectID, Status: "AVAILABLE"}}, nil
}

func (fakeCommerceReader) AfterSales(_ context.Context, subjectID, orderID string) (CommerceAfterSale, error) {
	return CommerceAfterSale{OrderID: orderID, SubjectID: subjectID, Status: "NONE"}, nil
}

func (fakeCommerceReader) ApplyCartChange(_ context.Context, subjectID string, cmd CartChangeCommand) (string, error) {
	return "cart updated for " + subjectID, nil
}

// Fails if a token's signature is not checked. A client that rewrites the
// subject or command inside the token must be refused even when every
// human-readable segment looks plausible.
func TestTamperedTokenIsRejected(t *testing.T) {
	tools := newCommerceTools(t)
	ctx := context.Background()
	p := principal("subject-1")
	cmd := CartChangeCommand{ProductID: 9, Quantity: 1, CartVersion: 3}
	preview, err := tools.PreviewCartChange(ctx, p, cmd)
	if err != nil {
		t.Fatalf("PreviewCartChange: %v", err)
	}

	// Rewrite the subject segment, keeping the original signature.
	segments := strings.Split(preview.Token, "|")
	if len(segments) != 7 {
		t.Fatalf("token shape: %q", preview.Token)
	}
	segments[0] = "subject-2"
	tampered := strings.Join(segments, "|")
	if _, err := tools.ConfirmCartChange(ctx, principal("subject-2"), tampered, cmd); err == nil {
		t.Fatal("a token with a rewritten subject was accepted")
	}

	// Flip the signature itself.
	segments = strings.Split(preview.Token, "|")
	segments[6] = strings.Repeat("0", len(segments[6]))
	if _, err := tools.ConfirmCartChange(ctx, p, strings.Join(segments, "|"), cmd); !errors.Is(err, ErrConfirmationTokenMismatch) {
		t.Fatalf("a token with a forged signature was accepted: %v", err)
	}
}

// mutableCartReader is a cart whose version moves after the preview, the way
// another tab's change does.
type mutableCartReader struct {
	fakeCommerceReader
	version int64
}

func (m *mutableCartReader) CartVersion(context.Context, string) (int64, error) {
	return m.version, nil
}

// Fails if a confirm applies after the cart moved since the preview.
//
// The preview showed the user a cart at version N. If another tab changes the
// cart to N+1 before they confirm, applying the command would act on a cart
// they never saw. The token binds the command, but the cart is the object the
// command changes, so its version must be re-read at confirm time — the plan's
// Task 5 requires a changed cart to force a new confirmation.
func TestConfirmRefusesWhenTheCartMovedSinceThePreview(t *testing.T) {
	reader := &mutableCartReader{version: 3}
	tools, err := NewCommerceTools(CommerceConfig{Reader: reader, Nonces: func() string { return "nonce-1" }})
	if err != nil {
		t.Fatalf("NewCommerceTools: %v", err)
	}
	ctx := context.Background()
	p := principal("subject-1")
	cmd := CartChangeCommand{ProductID: 9, Quantity: 1, CartVersion: 3}

	preview, err := tools.PreviewCartChange(ctx, p, cmd)
	if err != nil {
		t.Fatalf("PreviewCartChange: %v", err)
	}
	reader.version = 4 // another tab changed the cart

	if _, err := tools.ConfirmCartChange(ctx, p, preview.Token, cmd); !errors.Is(err, ErrCartVersionChanged) {
		t.Fatalf("a confirm applied against a cart that moved: %v", err)
	}
}

// Fails if the preview describes the write as "set to N".
//
// Trade's add is incremental: a second add of the same product sums the
// quantities. A preview that says "set the quantity to 1" makes a buyer who
// already has 2 approve a cart of 3 while expecting 1. The preview must say
// what the write does — add N — so the confirmation is about the real effect.
func TestPreviewDescribesTheWriteAsAnAddition(t *testing.T) {
	tools := newCommerceTools(t)
	preview, err := tools.PreviewCartChange(context.Background(), principal("subject-1"),
		CartChangeCommand{ProductID: 9, Quantity: 1, CartVersion: 3})
	if err != nil {
		t.Fatalf("PreviewCartChange: %v", err)
	}
	if strings.Contains(preview.Preview, "设为") {
		t.Fatalf("the preview describes an incremental add as a set: %q", preview.Preview)
	}
	if !strings.Contains(preview.Preview, "增加") {
		t.Fatalf("the preview does not say the write adds to the cart: %q", preview.Preview)
	}
}

type applyFailReader struct{ fakeCommerceReader }

func (applyFailReader) ApplyCartChange(context.Context, string, CartChangeCommand) (string, error) {
	return "", errors.New("cart upstream unavailable")
}

type afterSaleFailReader struct{ fakeCommerceReader }

func (afterSaleFailReader) RequestAfterSale(context.Context, string, AfterSaleCommand) (string, error) {
	return "", errors.New("after-sale upstream unavailable")
}

// Fails if a failure after the single-use token was redeemed is reported as a
// reusable retry: the token is already spent and a second confirm is refused.
func TestConfirmFailuresAfterRedemptionAreMarkedConsumed(t *testing.T) {
	ctx := context.Background()
	p := principal("subject-1")

	cartTools, err := NewCommerceTools(CommerceConfig{Reader: applyFailReader{}, Nonces: func() string { return "nonce-cart" }})
	if err != nil {
		t.Fatalf("NewCommerceTools cart: %v", err)
	}
	cartCmd := CartChangeCommand{ProductID: 9, Quantity: 1, CartVersion: 3}
	cartPreview, err := cartTools.PreviewCartChange(ctx, p, cartCmd)
	if err != nil {
		t.Fatalf("PreviewCartChange: %v", err)
	}
	if _, err := cartTools.ConfirmCartChange(ctx, p, cartPreview.Token, cartCmd); !errors.Is(err, ErrConfirmationConsumed) {
		t.Fatalf("cart confirm failure = %v, want ErrConfirmationConsumed", err)
	}
	if _, err := cartTools.ConfirmCartChange(ctx, p, cartPreview.Token, cartCmd); !errors.Is(err, ErrConfirmationTokenUsed) {
		t.Fatalf("replay after consumed failure = %v, want ErrConfirmationTokenUsed", err)
	}

	afterTools, err := NewCommerceTools(CommerceConfig{Reader: afterSaleFailReader{}, Nonces: func() string { return "nonce-after" }})
	if err != nil {
		t.Fatalf("NewCommerceTools after-sale: %v", err)
	}
	afterCmd := AfterSaleCommand{LineID: 77, Quantity: 1, Reason: "不想要了", OperationID: "op-1"}
	afterPreview, err := afterTools.PreviewAfterSaleRequest(ctx, p, afterCmd)
	if err != nil {
		t.Fatalf("PreviewAfterSaleRequest: %v", err)
	}
	if _, err := afterTools.ConfirmAfterSaleRequest(ctx, p, afterPreview.Token, afterCmd); !errors.Is(err, ErrConfirmationConsumed) {
		t.Fatalf("after-sale confirm failure = %v, want ErrConfirmationConsumed", err)
	}
}
