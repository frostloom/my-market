package main

import (
	"errors"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
)

// ErrProviderRefundRequired reports a provider success callback that cannot be
// safely turned into a paid order under the current quotation (unknown/old/
// wrong-amount/closed trade). Before Task7 owns durable channel refunds the
// callback must not be ACKed as a completed payment: the error is retryable so
// the provider keeps retrying until refund wiring lands. It maps to
// MALL_50003/Unavailable and never writes a fake SQL refund.
var ErrProviderRefundRequired = mallerr.E(mallerr.CodeUpstreamUnavailable, true,
	"支付成功回调无法按当前报价成交，需渠道退款处理")

// QuoteChangedError is the local typed quote-changed carrier. It wraps the
// contract code (MALL_30009) while carrying the authoritative current quote so
// the gRPC layer can emit a typed mallv1.OrderQuote detail instead of stuffing
// JSON into the message. The generic mallerr package never imports mallv1.
type QuoteChangedError struct {
	Current Quote
}

func (e *QuoteChangedError) Error() string {
	return "报价已变更，请按当前报价重新确认支付"
}

func (e *QuoteChangedError) Unwrap() error {
	return mallerr.E(mallerr.CodeQuoteChanged, true, "报价已变更，请按当前报价重新确认支付")
}

// newQuoteChanged builds the typed carrier for a refreshed current quote.
func newQuoteChanged(q Quote) error { return &QuoteChangedError{Current: q} }

// protoQuote maps the local quotation view to the wire contract (nil stays nil
// so ordinary/legacy orders keep a null quote).
func protoQuote(q *Quote) *mallv1.OrderQuote {
	if q == nil {
		return nil
	}
	return &mallv1.OrderQuote{
		Version:            q.Version,
		Phase:              q.Phase,
		AmountCent:         q.AmountCent,
		DiscountDeadlineMs: q.DiscountDeadline.UnixMilli(),
		PaymentDeadlineMs:  q.PaymentDeadline.UnixMilli(),
	}
}

// toQuoteGRPCError converts the typed quote-changed carrier into the pinned
// wire shape: FailedPrecondition with exactly two details — the standard mall
// ErrorInfo (Reason=MALL_30009, retryable=true) and the typed mallv1.OrderQuote.
// Every other error keeps the generic mallerr mapping.
func toQuoteGRPCError(err error) error {
	var qe *QuoteChangedError
	if !errors.As(err, &qe) {
		return mallerr.ToGRPC(err)
	}
	st := status.New(codes.FailedPrecondition, qe.Error())
	withDetails, derr := st.WithDetails(
		&errdetails.ErrorInfo{Reason: string(mallerr.CodeQuoteChanged), Domain: "mall", Metadata: map[string]string{"retryable": "true"}},
		protoQuote(&qe.Current),
	)
	if derr != nil {
		return mallerr.ToGRPC(qe.Unwrap())
	}
	return withDetails.Err()
}
