package main

// provider_refund.go: durable channel-compensation core for Task 7a.
//
// This file owns the SQL authority for a late/invalid provider receipt that must
// be returned through the original channel. It is NOT billing balance credit or
// a user-initiated refund: no billing/stock/fulfillment/order-status write ever
// happens here, and a pending intent is never reported as refunded. Task 7b
// (callback/worker/runtime wiring) is deliberately out of scope; the outbox
// message below is SQL-only and is never published by this task.
//
// EnqueueProviderRefundTx (caller-owned SQL tx):
//
//	validate bounded request + strict Callback evidence
//	→ locate order (ownership) → lock goods/activity prefix only for a managed
//	  order (no reprice) → lock order → payment anchor → refund intent
//	→ auto-eligible: intent pending + payment.status6 + NORMAL outbox in one TX.
//	Unknown trade / unsupported provider: status4 manual_review, no outbox,
//	no adapter call, no payment rewrite. First accepted evidence is immutable;
//	a conflicting replay is an explicit ErrProviderRefundConflict (never an
//	overwrite). Same provider/trade replay is an idempotent no-op.
//
// RunProviderRefund (short claim → external effect → short finish):
//
//	claim: goods/activity (managed) → order → payment → refund under the same
//	lock order, re-verifying the immutable intent/anchor/status6 and taking a
//	30s lease with generation+1/attempt+1 and a RowsAffected fence.
//	→ adapter Refund OUTSIDE every SQL lock with the stable refund_id.
//	finish: same anchor order, fence owner/generation/unexpired lease, then
//	intent status2 + payment status4 only when the adapter returned nil AND the
//	real execution is provable. Order terminal state, fulfillment and stock are
//	never touched. Any SQL/dependency/unknown error keeps the intent pending with
//	an uncapped (max 5m) backoff that never spends the legacy poison budget.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/mallmq"
	"github.com/frostloom/my-market/pkg/mallsale"
	mysqldrv "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// paymentStatusRefundPending is the explicit "channel compensation in flight"
// payment state. It is distinct from refunded: no money has moved yet. The
// legacy payment row never takes this value.
const paymentStatusRefundPending int8 = 6

// mall_provider_refunds.status vocabulary (db-schema comment).
const (
	providerRefundPending   int8 = 1
	providerRefundConfirmed int8 = 2
	providerRefundFailed    int8 = 3
	providerRefundManual    int8 = 4
)

// reason vocabulary: only these five values are ever accepted.
const (
	reasonOldQuote        = "old_quote"
	reasonWrongAmount     = "wrong_amount"
	reasonOrderTerminal   = "order_terminal"
	reasonUnknownTrade    = "unknown_trade"
	reasonReceiptConflict = "receipt_conflict"
)

const (
	providerRefundMaxCallback = 64 * 1024
	providerRefundBackoffCap  = 5 * time.Minute
)

// paymentCallbackSource is the durable mall_failed_messages source for a
// contradictory verified payment callback (Task7b). The message id is the hex
// SHA256 of the canonical callback bytes, so the exact receipt is auditable.
const paymentCallbackSource = "mall_payment_callbacks_v1"

// callbackEvidenceID is the stable isolation key for one canonical callback.
func callbackEvidenceID(canonical []byte) string {
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

var (
	// ErrProviderRefundNotReady reports that the durable refund core was invoked
	// without both explicit switches (providerRefundEnabled + rocketMQTasks).
	ErrProviderRefundNotReady = errors.New("mall-order: provider refunds require providerRefundEnabled and rocketMQTasks")
	// ErrProviderRefundConflict reports a replay that reuses the same
	// provider/trade with a different amount/owner/snapshot. The first evidence
	// is never overwritten.
	ErrProviderRefundConflict = errors.New("mall-order: provider refund evidence conflict")
	// ErrProviderRefundPermanent marks a definite bad immutable intent: the row
	// may be durably failed (status3) but a SQL/context error never is.
	ErrProviderRefundPermanent = errors.New("mall-order: definite provider refund intent failure")
	// ErrProviderRefundManual reports an explicit execution attempt against a
	// manual-review receipt. Manual rows are never automatically executable.
	ErrProviderRefundManual = errors.New("mall-order: manual-review refund is not automatically executable")
	// ErrProviderRefundUnsafe reports a claimed intent whose immutable evidence no
	// longer matches after an external effect was attempted. It is never confirmed
	// and needs operator recovery (the same refund id must not be replayed blindly).
	ErrProviderRefundUnsafe = errors.New("mall-order: provider refund evidence changed after effect")
)

// safeNil reports whether a ProviderRefund interface value is nil or wraps a nil
// pointer. A present-but-nil adapter is never "wired".
func safeNil(v ProviderRefund) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Ptr, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan, reflect.Interface:
		return rv.IsNil()
	}
	return false
}

// wiredAdapter returns the non-nil adapter for a provider, or nil if absent/nil.
func (s *Store) wiredAdapter(provider string) ProviderRefund {
	if s.providerRefunds == nil {
		return nil
	}
	if a, ok := s.providerRefunds[provider]; ok && !safeNil(a) {
		return a
	}
	return nil
}

// ProviderRefund is the channel refund adapter. A nil interface (including a
// typed nil) is never success; billing refunds are never reached from here.
type ProviderRefund interface {
	Refund(ctx context.Context, trade string, amount int64, refundID string) error
}

// ProviderRefundRequest is the bounded enqueue input. ManualReview is only a
// hint that an unknown receipt is expected; the SQL anchor still decides.
type ProviderRefundRequest struct {
	OrderNo         string
	TenantID        uint64
	PaymentRecordID uint64
	QuoteVersion    uint64
	Provider        string
	TradeNo         string
	AmountCent      int64
	Reason          string
	CallbackRaw     []byte
	ManualReview    bool
}

// providerRefundRow is the mall_provider_refunds row (all columns are read by
// the finish fence, so a partial projection is never used).
type providerRefundRow struct {
	ID              uint64
	RefundID        string `gorm:"column:refund_id"`
	OrderNo         string `gorm:"column:order_no"`
	TenantID        uint64 `gorm:"column:tenant_id"`
	PaymentRecordID uint64 `gorm:"column:payment_record_id"`
	QuoteVersion    uint64 `gorm:"column:quote_version"`
	Provider        string `gorm:"column:provider"`
	ProviderTradeNo string `gorm:"column:provider_trade_no"`
	AmountCent      int64  `gorm:"column:amount_cent"`
	Reason          string `gorm:"column:reason"`
	CallbackRaw     []byte `gorm:"column:callback_raw"`
	Status          int8   `gorm:"column:status"`
	Generation      uint64 `gorm:"column:generation"`
	AttemptCount    uint64 `gorm:"column:attempt_count"`
	LeaseOwner      string `gorm:"column:lease_owner"`
	LeaseUntil      int64  `gorm:"column:lease_until"`
	NextRunAt       int64  `gorm:"column:next_run_at"`
	LastError       string `gorm:"column:last_error"`
	CreatedAt       int64  `gorm:"column:created_at"`
	UpdatedAt       int64  `gorm:"column:updated_at"`
}

func (providerRefundRow) TableName() string { return "mall_provider_refunds" }

// stableRefundID is the deterministic original-channel refund reference:
// provider-refund:<hex SHA256(provider \x00 trade)>. It is never random per
// attempt, so a provider retry reuses the same idempotency reference.
func stableRefundID(provider, trade string) string {
	sum := sha256.Sum256([]byte(provider + "\x00" + trade))
	return "provider-refund:" + hex.EncodeToString(sum[:])
}

func validProviderRefundReason(reason string) bool {
	switch reason {
	case reasonOldQuote, reasonWrongAmount, reasonOrderTerminal, reasonUnknownTrade, reasonReceiptConflict:
		return true
	}
	return false
}

// decodeRefundCallback strictly decodes the existing Callback JSON and checks it
// is real successful-deduction evidence for this exact request. Missing/null/
// duplicate/unknown keys or Paid=false never authorize an automatic refund.
func decodeRefundCallback(raw []byte, req ProviderRefundRequest) (Callback, error) {
	if len(raw) == 0 || len(raw) > providerRefundMaxCallback {
		return Callback{}, errors.New("mall-order: refund callback size invalid")
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return Callback{}, errors.New("mall-order: refund callback null")
	}
	// Reject duplicate top-level keys before map decode collapses them. A payload
	// with all seven fields plus a repeated critical field would otherwise pass the
	// field-set check and silently keep the last value.
	if err := rejectDuplicateTopLevelKeys(raw); err != nil {
		return Callback{}, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return Callback{}, errors.New("mall-order: refund callback JSON invalid")
	}
	// The existing Callback has a fixed field set; reject unknown/duplicate keys.
	allowed := map[string]bool{"OrderNo": true, "Provider": true, "TradeNo": true, "Paid": true,
		"AmountCent": true, "SignatureVerified": true, "TenantID": true}
	if len(fields) != len(allowed) {
		return Callback{}, errors.New("mall-order: refund callback field set invalid")
	}
	for key, v := range fields {
		if !allowed[key] || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return Callback{}, errors.New("mall-order: refund callback key invalid")
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var cb Callback
	if err := dec.Decode(&cb); err != nil {
		return Callback{}, errors.New("mall-order: refund callback decode invalid")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return Callback{}, errors.New("mall-order: refund callback trailing JSON")
	}
	if cb.OrderNo != req.OrderNo || cb.Provider != req.Provider || cb.TradeNo != req.TradeNo ||
		!cb.Paid || cb.AmountCent != req.AmountCent {
		return Callback{}, errors.New("mall-order: refund callback does not match request")
	}
	if cb.TenantID != 0 && cb.TenantID != req.TenantID {
		return Callback{}, errors.New("mall-order: refund callback tenant mismatch")
	}
	return cb, nil
}

// rejectDuplicateTopLevelKeys token-walks the raw JSON and rejects a repeated
// key in the top-level object. Nested values are skipped as opaque tokens.
func rejectDuplicateTopLevelKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return errors.New("mall-order: refund callback JSON invalid")
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return errors.New("mall-order: refund callback must be a JSON object")
	}
	seen := map[string]bool{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return errors.New("mall-order: refund callback JSON invalid")
		}
		key, ok := keyTok.(string)
		if !ok {
			return errors.New("mall-order: refund callback key invalid")
		}
		if seen[key] {
			return fmt.Errorf("mall-order: refund callback duplicate key %q", key)
		}
		seen[key] = true
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return errors.New("mall-order: refund callback value invalid")
		}
	}
	if _, err := dec.Token(); err != nil {
		return errors.New("mall-order: refund callback JSON invalid")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("mall-order: refund callback trailing JSON")
	}
	return nil
}

// canonicalCallback re-encodes the decoded Callback deterministically so the
// first accepted evidence is a canonical bounded JSON document.
func canonicalCallback(cb Callback) ([]byte, error) {
	raw, err := json.Marshal(cb)
	if err != nil {
		return nil, err
	}
	if len(raw) > providerRefundMaxCallback {
		return nil, errors.New("mall-order: canonical refund callback too large")
	}
	return raw, nil
}

func (s *Store) providerRefundReady() bool { return s.providerRefundEnabled && s.rocketMQTasks }

// EnqueueProviderRefundTx writes one durable intent in the caller-owned SQL tx.
// Lock order (managed only): goods → activity (no reprice) → order → payment →
// refund. A caller that already holds the same locks may re-enter; this method
// never takes an order lock before waiting on goods/activity.
func (s *Store) EnqueueProviderRefundTx(ctx context.Context, tx *gorm.DB, request ProviderRefundRequest, now time.Time) (uint64, error) {
	if !s.providerRefundReady() {
		return 0, ErrProviderRefundNotReady
	}
	if tx == nil {
		return 0, errors.New("mall-order: provider refund requires a transaction")
	}
	if err := validateProviderRefundRequest(request); err != nil {
		return 0, err
	}
	cb, err := decodeRefundCallback(request.CallbackRaw, request)
	if err != nil {
		return 0, mallerr.E(mallerr.CodeInvalidParam, false, "%v", err)
	}
	raw, err := canonicalCallback(cb)
	if err != nil {
		return 0, mallerr.E(mallerr.CodeInvalidParam, false, "%v", err)
	}
	instant, err := taskInstant(now)
	if err != nil {
		return 0, mallerr.E(mallerr.CodeInvalidParam, false, "退款受理时钟非法")
	}
	// Managed order? The goods/activity prefix is taken before the order lock,
	// exactly like every other managed adjudication, and never reprices.
	probe, found, perr := s.loadManagedProbe(ctx, "order_no=?", request.OrderNo)
	if perr != nil {
		return 0, perr
	}
	managed := found && (probe.managedMarker || probe.CurrentQuoteVersion > 0)
	if managed {
		if !s.managedReady() {
			return 0, ErrQuoteNotReady
		}
		if _, _, _, _, _, err := s.lockManagedQuotePrefixTx(ctx, tx, request.OrderNo, func() time.Time { return now }, nil); err != nil {
			return 0, err
		}
	}
	var order managedOrderRow
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", request.OrderNo).Take(&order).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, mallerr.E(mallerr.CodeOrderNotFound, false, "订单不存在: %s", request.OrderNo)
		}
		return 0, fmt.Errorf("mall-order: lock refund order %s: %w", request.OrderNo, err)
	}
	if order.TenantID != request.TenantID {
		return 0, mallerr.E(mallerr.CodeOrderNotFound, false, "订单不存在: %s", request.OrderNo)
	}
	refundID := stableRefundID(request.Provider, request.TradeNo)

	// Resolve the payment anchor BEFORE the refund row. Lock order is
	// order → payment → refund; a prior provider/trade lookup here would take a
	// gap lock on uk_provider_trade ahead of the payment row. The charged callback
	// amount may differ from the original payment row (wrong-amount refund); the
	// original amount/quote_version are preserved, never overwritten.
	var payment managedPaymentRow
	known := false
	if request.PaymentRecordID != 0 {
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", request.PaymentRecordID).Take(&payment).Error
		switch {
		case err == nil:
			// A foreign payment row is an explicit conflict, never disguised as an
			// unknown trade: its ID/order/provider/trade must match the request
			// (tenant ownership is already checked on the locked order row).
			if payment.OrderNo != request.OrderNo ||
				payment.Provider != request.Provider || payment.ProviderTradeNo != request.TradeNo {
				return 0, fmt.Errorf("%w: payment anchor %d", ErrProviderRefundConflict, request.PaymentRecordID)
			}
			known = true
		case errors.Is(err, gorm.ErrRecordNotFound):
			known = false
		default:
			return 0, fmt.Errorf("mall-order: lock refund payment %d: %w", request.PaymentRecordID, err)
		}
	}
	adapter := s.wiredAdapter(request.Provider)
	// A known payment row with the exact same quote version is auto-eligible.
	// Task7b extends this to a legacy ordinary order whose payment carries
	// quote_version 0 (positive PaymentRecordID, no managed marker). A managed
	// order still requires a positive quote version: a zero version is never
	// inferred as "legacy".
	//
	// Task9b2b adds the ONE exception: a canonical policy3 (normalized legacy)
	// trade whose original pre-migration payment carries quote_version 0 and whose
	// origin/cutover are proven from the SAME held locks. That exception is
	// re-derived here, never trusted from a caller boolean or the current version
	// alone.
	versionMatches := known && payment.QuoteVersion == request.QuoteVersion
	legacyNormalizedZero := false
	if known && request.QuoteVersion == 0 && managed {
		proof := providerRefundRow{PaymentRecordID: payment.ID, Provider: request.Provider, ProviderTradeNo: request.TradeNo}
		ok, perr := s.verifyNormalizedLegacyRefundSource(tx, &proof, &order, &payment)
		if perr != nil {
			// A SQL/dependency error is never silently downgraded to a manual row: it
			// must propagate so the caller retries and nothing durable is written.
			return 0, fmt.Errorf("mall-order: verify normalized legacy refund source: %w", perr)
		}
		legacyNormalizedZero = ok
	}
	autoEligible := adapter != nil && versionMatches && (request.QuoteVersion != 0 || !managed || legacyNormalizedZero)
	if autoEligible {
		switch payment.Status {
		case paymentStatusCreated, paymentStatusFailed, paymentStatusInvalidated:
			// A verified successful deduction of an old/invalid trade may move to
			// refund_pending. A currently paid main trade is never auto-refunded here
			// (Task7b owns valid-paid replay); refunded/refund_pending are terminal.
		case paymentStatusPaid:
			autoEligible = false
		default:
			autoEligible = false
		}
	}
	// The anchor is retained for a known trade even when the row becomes manual.
	anchorID, anchorVersion := uint64(0), uint64(0)
	if known {
		anchorID, anchorVersion = payment.ID, payment.QuoteVersion
	}
	accepted := providerRefundRequestFromRow(providerRefundRow{
		RefundID: refundID, OrderNo: request.OrderNo, TenantID: request.TenantID,
		PaymentRecordID: anchorID, QuoteVersion: anchorVersion, Provider: request.Provider,
		ProviderTradeNo: request.TradeNo, AmountCent: request.AmountCent, CallbackRaw: raw,
	})
	reason := request.Reason
	if !autoEligible {
		reason = manualReason(request.Reason)
	}
	accepted.Reason = reason

	// A prior intent for this exact provider/trade is authoritative. Same
	// accepted evidence is idempotent; a different amount/owner/snapshot is a
	// conflict and the first row is never overwritten.
	var prior providerRefundRow
	priorErr := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("provider=? AND provider_trade_no=?", request.Provider, request.TradeNo).Take(&prior).Error
	if priorErr == nil {
		return matchProviderRefundReplay(&prior, accepted)
	}
	if !errors.Is(priorErr, gorm.ErrRecordNotFound) {
		return 0, fmt.Errorf("mall-order: load prior refund: %w", priorErr)
	}

	if !autoEligible {
		row := providerRefundRow{RefundID: refundID, OrderNo: request.OrderNo, TenantID: request.TenantID,
			PaymentRecordID: anchorID, QuoteVersion: anchorVersion, Provider: request.Provider, ProviderTradeNo: request.TradeNo,
			AmountCent: request.AmountCent, Reason: reason, CallbackRaw: raw,
			Status: providerRefundManual, NextRunAt: instant, CreatedAt: instant, UpdatedAt: instant}
		return s.insertProviderRefundTx(ctx, tx, row, accepted)
	}

	row := providerRefundRow{RefundID: refundID, OrderNo: request.OrderNo, TenantID: request.TenantID,
		PaymentRecordID: payment.ID, QuoteVersion: request.QuoteVersion, Provider: request.Provider,
		ProviderTradeNo: request.TradeNo, AmountCent: request.AmountCent, Reason: request.Reason,
		CallbackRaw: raw, Status: providerRefundPending, NextRunAt: instant, CreatedAt: instant, UpdatedAt: instant}
	id, err := s.insertProviderRefundTx(ctx, tx, row, accepted)
	if err != nil {
		return 0, err
	}
	res := tx.Model(&managedPaymentRow{}).Where("id=? AND status=?", payment.ID, payment.Status).
		Updates(map[string]any{"status": paymentStatusRefundPending})
	if res.Error != nil {
		return 0, fmt.Errorf("mall-order: mark refund pending %s: %w", request.OrderNo, res.Error)
	}
	if res.RowsAffected != 1 {
		return 0, ErrTaskConflict
	}
	payload, err := json.Marshal(struct {
		TaskID     uint64 `json:"task_id"`
		Generation uint64 `json:"generation"`
	}{id, row.Generation})
	if err != nil {
		return 0, err
	}
	event := mallmq.Envelope{
		EventID: fmt.Sprintf("order.provider_refund:%d:%d", id, row.Generation), EventType: "order.provider_refund",
		SchemaVersion: 1, AggregateID: request.OrderNo, AggregateVersion: 1, OccurredAtMs: row.CreatedAt,
		Payload: payload,
	}
	if err := s.EnqueueMessageTx(ctx, tx, event, "mall_order_work_v1", time.Time{}); err != nil {
		return 0, err
	}
	return id, nil
}

// insertProviderRefundTx inserts one intent. A duplicate provider/trade key is
// re-read with a current locking read (not the REPEATABLE READ absence snapshot)
// and compared to the first receipt: an identical normalized request is the
// idempotent first id, anything else is a typed conflict. Other SQL errors
// (e.g. deadlock 1213) stay raw/retryable and never become a conflict.
func (s *Store) insertProviderRefundTx(ctx context.Context, tx *gorm.DB, row providerRefundRow, accepted ProviderRefundRequest) (uint64, error) {
	err := tx.Create(&row).Error
	if err == nil {
		return row.ID, nil
	}
	var me *mysqldrv.MySQLError
	if !errors.As(err, &me) || me.Number != mysqlErrDupEntry {
		return 0, fmt.Errorf("mall-order: insert refund intent: %w", err)
	}
	var prior providerRefundRow
	if e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("provider=? AND provider_trade_no=?", row.Provider, row.ProviderTradeNo).Take(&prior).Error; e != nil {
		return 0, fmt.Errorf("mall-order: reread duplicate refund: %w", e)
	}
	return matchProviderRefundReplay(&prior, accepted)
}

// manualReason preserves a known receipt-conflict reason, otherwise marks an
// unknown receipt so an operator can see why it needs review.
func manualReason(reason string) string {
	if validProviderRefundReason(reason) {
		return reason
	}
	return reasonUnknownTrade
}

func validateProviderRefundRequest(req ProviderRefundRequest) error {
	if !taskASCII(req.OrderNo, 21) || req.TenantID == 0 || req.TenantID > seckillMaxExactID {
		return mallerr.E(mallerr.CodeInvalidParam, false, "退款订单/租户非法")
	}
	if !taskASCII(req.Provider, 16) || !taskASCII(req.TradeNo, 128) {
		return mallerr.E(mallerr.CodeInvalidParam, false, "退款渠道/交易号非法")
	}
	if req.AmountCent <= 0 || req.AmountCent > seckillMaxCent {
		return mallerr.E(mallerr.CodeInvalidParam, false, "退款金额非法: %d", req.AmountCent)
	}
	if !validProviderRefundReason(req.Reason) {
		return mallerr.E(mallerr.CodeInvalidParam, false, "退款原因非法: %s", req.Reason)
	}
	return nil
}

// providerRefundRequestFromRow projects the immutable accepted fields of a stored
// row back into a request shape for evidence re-validation.
func providerRefundRequestFromRow(row providerRefundRow) ProviderRefundRequest {
	return ProviderRefundRequest{OrderNo: row.OrderNo, TenantID: row.TenantID, PaymentRecordID: row.PaymentRecordID,
		QuoteVersion: row.QuoteVersion, Provider: row.Provider, TradeNo: row.ProviderTradeNo,
		AmountCent: row.AmountCent, Reason: row.Reason, CallbackRaw: row.CallbackRaw}
}

// matchProviderRefundReplay compares a replay's normalized accepted request
// against the first stored receipt. It is idempotent only when the whole semantic
// identity matches; anything else is a conflict and the first row is untouched.
func matchProviderRefundReplay(prior *providerRefundRow, accepted ProviderRefundRequest) (uint64, error) {
	same := prior.RefundID == stableRefundID(accepted.Provider, accepted.TradeNo) && prior.OrderNo == accepted.OrderNo &&
		prior.TenantID == accepted.TenantID && prior.PaymentRecordID == accepted.PaymentRecordID &&
		prior.QuoteVersion == accepted.QuoteVersion && prior.AmountCent == accepted.AmountCent &&
		prior.Reason == accepted.Reason && string(prior.CallbackRaw) == string(accepted.CallbackRaw)
	if !same {
		return 0, fmt.Errorf("%w: %s/%s", ErrProviderRefundConflict, accepted.Provider, accepted.TradeNo)
	}
	return prior.ID, nil
}

// RunProviderRefund executes one pending intent: short claim, external adapter
// call, short finish. The SQL transaction is never held across the adapter call.
func (s *Store) RunProviderRefund(ctx context.Context, id, generation uint64) error {
	if !s.providerRefundReady() {
		return ErrProviderRefundNotReady
	}
	if id == 0 {
		return errors.New("mall-order: positive refund ID required")
	}
	callCtx, cancel := context.WithTimeout(ctx, taskAction)
	claim, err := s.claimProviderRefund(callCtx, id, generation)
	cancel()
	if err != nil {
		return err
	}
	if claim == nil {
		return nil // terminal / manual / stale generation: idempotent no-op
	}
	adapter := s.wiredAdapter(claim.row.Provider)
	if adapter == nil {
		// A nil/unwired adapter after a claim is a policy manual, never a fake
		// success: leave the intent pending with a clear error (7b decides policy).
		return s.finishProviderRefund(ctx, *claim, fmt.Errorf("%w: no wired adapter for %q",
			ErrProviderRefundPermanent, claim.row.Provider))
	}
	// The adapter gets a fresh 5s budget AFTER the claim commits; it is never
	// bounded by the claim's remaining budget.
	effectCtx, effectCancel := context.WithTimeout(ctx, taskAction)
	effectErr := adapter.Refund(effectCtx, claim.row.ProviderTradeNo, claim.row.AmountCent, claim.row.RefundID)
	if effectErr == nil {
		effectErr = effectCtx.Err()
	}
	effectCancel()
	return s.finishProviderRefund(ctx, *claim, effectErr)
}

// providerRefundClaim is the committed claim receipt plus the immutable row.
type providerRefundClaim struct {
	row   providerRefundRow
	owner string
}

func (s *Store) claimProviderRefund(ctx context.Context, id, generation uint64) (*providerRefundClaim, error) {
	owner, err := receiptOwner()
	if err != nil {
		return nil, err
	}
	var claim *providerRefundClaim
	var poison error
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var identity providerRefundRow
		if err := tx.Where("id=?", id).Take(&identity).Error; err != nil {
			return err
		}
		// Lock order: managed goods → activity → order → payment → refund. The
		// managed identity is the row marker itself; a plain ordinary order takes
		// no managed prefix. A managed marker with managedQuotes off fails closed.
		if err := s.lockRefundAnchorPrefixTx(ctx, tx, identity.OrderNo, s.clock); err != nil {
			return err
		}
		var order managedOrderRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", identity.OrderNo).Take(&order).Error; err != nil {
			return err
		}
		var payment managedPaymentRow
		if identity.PaymentRecordID != 0 {
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", identity.PaymentRecordID).Take(&payment).Error; err != nil {
				return err
			}
		}
		var row providerRefundRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", id).Take(&row).Error; err != nil {
			return err
		}
		// The RPC supplies an untrusted business anchor. Compare it against the
		// durable row identity inside this locked claim (never a broker id).
		if err := checkTaskAnchor(ctx, row.OrderNo); err != nil {
			return err
		}
		now := s.clock()
		if generation > row.Generation {
			return ErrTaskConflict
		}
		// Manual receipts are never automatically executable; an explicit run
		// against one is a stable refusal, not a lease/conflict race.
		if row.Status == providerRefundManual {
			return ErrProviderRefundManual
		}
		// A durable failed row is an explicit poison for the 7b RPC classifier; it
		// is never silently reported as business success. A row carrying the unsafe
		// post-effect marker is NOT poison: it must stay TASK_UNSAFE on every
		// redelivery, never be reclassified and ACKed. Confirmed/stale generations
		// remain idempotent no-ops.
		if row.Status == providerRefundFailed {
			if row.LastError == taskError(ErrProviderRefundUnsafe) {
				return ErrTaskUnsafeRecovery
			}
			return ErrTaskPoison
		}
		if row.Status == providerRefundConfirmed || generation < row.Generation {
			return nil
		}
		if row.Status != providerRefundPending {
			return nil
		}
		if row.LeaseUntil > now.UnixMilli() || row.NextRunAt > now.UnixMilli() {
			return nil // leased by another owner or not yet due
		}
		// A definite bad immutable intent is durably failed (status3) under the
		// row lock and reported as typed poison AFTER commit. A transient SQL/ctx
		// error is returned raw and never poisons.
		if verr := s.verifyProviderRefundAnchor(tx, &row, &order, &payment); verr != nil {
			if errors.Is(verr, ErrProviderRefundPermanent) {
				if ferr := s.failProviderRefundTx(tx, &row, verr, now, ""); ferr != nil {
					return ferr
				}
				poison = verr
				return nil
			}
			return verr
		}
		if row.Generation == ^uint64(0) || row.AttemptCount == ^uint64(0) {
			return errors.New("mall-order: refund counter overflow")
		}
		next := row.Generation + 1
		attempt := row.AttemptCount + 1
		res := tx.Model(&providerRefundRow{}).Where("id=? AND status=? AND generation=? AND lease_until<=?",
			row.ID, providerRefundPending, row.Generation, now.UnixMilli()).
			Updates(map[string]any{"generation": next, "attempt_count": attempt, "lease_owner": owner,
				"lease_until": now.UnixMilli() + taskLease.Milliseconds(), "updated_at": now.UnixMilli()})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrTaskLeaseLost
		}
		row.Generation, row.AttemptCount, row.LeaseOwner = next, attempt, owner
		row.LeaseUntil = now.UnixMilli() + taskLease.Milliseconds()
		claim = &providerRefundClaim{row: row, owner: owner}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if poison != nil {
		return nil, fmt.Errorf("%w: %v", ErrTaskPoison, poison)
	}
	return claim, nil
}

// failProviderRefundTx durably marks a definite-bad pending row failed under the
// row lock (status3 + last_error, lease cleared). When owner is non-empty it
// fences the active claim (generation/owner/unexpired lease); otherwise it fences
// the unleased claim-time row (status/generation/expired lease). It never
// rewrites the immutable identity/raw.
func (s *Store) failProviderRefundTx(tx *gorm.DB, row *providerRefundRow, cause error, now time.Time, owner string) error {
	q := tx.Model(&providerRefundRow{}).Where("id=? AND status=? AND generation=?", row.ID, providerRefundPending, row.Generation)
	if owner == "" {
		q = q.Where("lease_until<=?", now.UnixMilli())
	} else {
		q = q.Where("lease_owner=? AND lease_until>?", owner, now.UnixMilli())
	}
	res := q.Updates(map[string]any{"status": providerRefundFailed, "lease_owner": "", "lease_until": 0,
		"last_error": taskError(cause), "updated_at": now.UnixMilli()})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return ErrTaskLeaseLost
	}
	return nil
}

// lockRefundAnchorPrefixTx takes the managed goods→activity prefix only for a row
// carrying the managed marker (positive current version or an immutable origin),
// never for a plain ordinary order. A managed marker with managedQuotes off
// fails closed; no quote adjudication happens after the order lock.
func (s *Store) lockRefundAnchorPrefixTx(ctx context.Context, tx *gorm.DB, orderNo string, clock lockedQuoteClock) error {
	probe, found, err := s.loadManagedProbe(ctx, "order_no=?", orderNo)
	if err != nil {
		return err
	}
	if !found || (!probe.managedMarker && probe.CurrentQuoteVersion == 0) {
		return nil // ordinary order: no managed prefix
	}
	if !s.managedReady() {
		return ErrQuoteNotReady
	}
	_, _, _, _, _, err = s.lockManagedQuotePrefixTx(ctx, tx, orderNo, clock, nil)
	return err
}

// verifyProviderRefundAnchor re-checks the immutable intent against the locked
// order/payment AND re-validates the stored callback evidence. A permanent
// mismatch is typed so the caller can durably fail the row; a transient
// lock/read error is not. A quote version 0 is legal only for (a) a non-managed
// (ordinary) order with a known positive payment anchor, or (b) a Task9b2b
// normalized legacy kind3 trade whose canonical policy3 origin/cutover and
// pre-migration original payment are proven from the SAME held locks.
func (s *Store) verifyProviderRefundAnchor(tx *gorm.DB, row *providerRefundRow, order *managedOrderRow, payment *managedPaymentRow) error {
	permanent := func(format string, a ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrProviderRefundPermanent}, a...)...)
	}
	if row.PaymentRecordID == 0 || order == nil || payment == nil {
		return permanent("manual intent not executable")
	}
	managed := order.managedMarker || order.CurrentQuoteVersion > 0
	if row.QuoteVersion == 0 && managed {
		// A managed marker with a zero version is normally never inferred as
		// legacy. The ONLY exception is the Task9b2b normalized legacy trade: its
		// canonical origin3 + confirmed cutover and the original pre-migration
		// payment row (quote_version 0, created before the migration instant) prove
		// it. A SQL/dependency error propagates; a definitive non-canonical source is
		// a permanent (poison) intent.
		ok, verr := s.verifyNormalizedLegacyRefundSource(tx, row, order, payment)
		if verr != nil {
			return verr
		}
		if !ok {
			return permanent("zero-version refund without canonical normalized source")
		}
	}
	return s.verifyProviderRefundAnchorBody(row, order, payment, permanent)
}

// verifyNormalizedLegacyRefundSource proves the ONLY zero-version exception: a
// canonical policy3 origin whose cutover is confirmed, a known positive payment
// anchor created BEFORE the migration instant (origin.CreatedAtMS), and an order
// that is already past the quote-1 migration (invalidated/refund_pending). It is
// re-derived from the SAME held locks on every enqueue/claim/finish/requeue and
// never trusts a caller boolean or the current quote version alone.
//
// The bound is the MIGRATION instant (origin.CreatedAtMS), not the original order
// creation (origin.AcceptedAtMS): a real legacy trade is created a few seconds
// AFTER the order row, so binding to order creation would reject every real old
// trade. A payment created after the migration is a newly created quote-1-era trade
// and is never auto-refunded here.
func (s *Store) verifyNormalizedLegacyRefundSource(tx *gorm.DB, row *providerRefundRow, order *managedOrderRow, payment *managedPaymentRow) (bool, error) {
	if order.Kind != orderKindSeckill || row.PaymentRecordID == 0 || payment == nil || payment.ID != row.PaymentRecordID {
		return false, nil
	}
	var origin quoteOriginRow
	if err := tx.WithContext(tx.Statement.Context).Where("order_no=?", order.OrderNo).Take(&origin).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, err
	}
	if origin.PolicyVersion != mallsale.PolicyNormalizedLegacy || origin.AllocationID != 0 ||
		origin.EventID != "legacy.normalized:"+order.OrderNo || origin.TenantID != order.TenantID {
		return false, nil
	}
	cutover, err := s.lockLegacyCutoverByID(tx, origin.PromotionVersion)
	if err != nil {
		return false, err
	}
	if err := validateCutoverShape(cutover); err != nil {
		return false, err
	}
	if cutover.ID != origin.PromotionVersion || cutover.ActivityID != origin.ActivityID || cutover.GoodsID != origin.GoodsID {
		return false, nil
	}
	// The refunded trade must be the ORIGINAL pre-migration payment: quote version
	// 0, positive anchor, provider/trade match, created at or before the MIGRATION
	// instant (origin.CreatedAtMS). A real legacy trade is created a few seconds
	// after the order and before the freeze/migration, so only the migration instant
	// is an upper bound.
	if payment.QuoteVersion != 0 || payment.OrderNo != order.OrderNo ||
		payment.Provider != row.Provider || payment.ProviderTradeNo != row.ProviderTradeNo {
		return false, nil
	}
	if origin.CreatedAtMS <= 0 || payment.CreatedAt.IsZero() || payment.CreatedAt.UnixMilli() > origin.CreatedAtMS {
		return false, nil
	}
	// The order must have left the migration's created state (its old trade was
	// invalidated when the quote was written); a still-created order cannot be a
	// zero-version refund source.
	if order.Status == orderStatusCreated && order.CurrentQuoteVersion == 0 {
		return false, nil
	}
	return true, nil
}

// verifyProviderRefundAnchorBody is the shared immutable-evidence check for a
// positive-version (or ordinary zero-version) refund. It is split out so the
// policy3 zero-version exception above and the strict policy2/ordinary path share
// exactly one receipt/anchor verification.
func (s *Store) verifyProviderRefundAnchorBody(row *providerRefundRow, order *managedOrderRow, payment *managedPaymentRow, permanent func(string, ...any) error) error {
	if !validProviderRefundReason(row.Reason) || !taskASCII(row.Provider, 16) || !taskASCII(row.ProviderTradeNo, 128) {
		return permanent("row identity")
	}
	if order.OrderNo != row.OrderNo || order.TenantID != row.TenantID {
		return permanent("order identity")
	}
	if payment.ID != row.PaymentRecordID || payment.OrderNo != row.OrderNo || payment.Provider != row.Provider ||
		payment.ProviderTradeNo != row.ProviderTradeNo || payment.QuoteVersion != row.QuoteVersion {
		return permanent("payment anchor")
	}
	if row.AmountCent <= 0 || row.AmountCent > seckillMaxCent || payment.Status != paymentStatusRefundPending {
		return permanent("payment not refund_pending")
	}
	if stableRefundID(row.Provider, row.ProviderTradeNo) != row.RefundID {
		return permanent("refund id")
	}
	// The stored raw must still decode against the row's own immutable fields and
	// be canonical, so a direct DB edit cannot authorize a different receipt.
	cb, err := decodeRefundCallback(row.CallbackRaw, providerRefundRequestFromRow(*row))
	if err != nil {
		return permanent("callback evidence: %v", err)
	}
	canonical, err := canonicalCallback(cb)
	if err != nil || !bytes.Equal(canonical, row.CallbackRaw) {
		return permanent("callback evidence non-canonical")
	}
	return nil
}

// sameProviderRefundEvidence compares the immutable current row with the claimed
// snapshot so a same-generation/owner SQL tool tamper cannot confirm a different
// receipt after the external effect.
func sameProviderRefundEvidence(claimed, current *providerRefundRow) bool {
	return claimed.ID == current.ID && claimed.RefundID == current.RefundID &&
		claimed.OrderNo == current.OrderNo && claimed.TenantID == current.TenantID &&
		claimed.PaymentRecordID == current.PaymentRecordID && claimed.QuoteVersion == current.QuoteVersion &&
		claimed.Provider == current.Provider && claimed.ProviderTradeNo == current.ProviderTradeNo &&
		claimed.AmountCent == current.AmountCent && claimed.Reason == current.Reason &&
		bytes.Equal(claimed.CallbackRaw, current.CallbackRaw)
}

// finishProviderRefund records the outcome under the same anchor lock order. It
// only confirms when the adapter returned nil and a real execution is provable.
// A failed effect is committed as a durable backoff; the error is returned only
// after that transaction commits (never by rolling it back).
func (s *Store) finishProviderRefund(ctx context.Context, claim providerRefundClaim, actionErr error) error {
	markCtx, cancel := context.WithTimeout(ctx, taskAction)
	defer cancel()
	var unsafe, poisoned bool
	err := s.db.WithContext(markCtx).Transaction(func(tx *gorm.DB) error {
		// Same anchor order as claim: managed goods/activity (marker only) →
		// order → payment → refund. No quote adjudication after the order lock.
		// The 5s finish budget bounds the prefix probe/pre-read too.
		if err := s.lockRefundAnchorPrefixTx(markCtx, tx, claim.row.OrderNo, s.clock); err != nil {
			return err
		}
		var order managedOrderRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_no=?", claim.row.OrderNo).Take(&order).Error; err != nil {
			return err
		}
		var payment managedPaymentRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", claim.row.PaymentRecordID).Take(&payment).Error; err != nil {
			return err
		}
		var current providerRefundRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", claim.row.ID).Take(&current).Error; err != nil {
			return err
		}
		now := s.clock().UnixMilli()
		// A stale execution (old generation/owner) has lost the fence.
		if current.Generation != claim.row.Generation || current.LeaseOwner != claim.owner {
			return ErrTaskLeaseLost
		}
		if current.Status != providerRefundPending || current.LeaseUntil <= now {
			return ErrTaskLeaseLost
		}
		// The immutable evidence must still equal the CLAIMED snapshot and the
		// current payment anchor, before any status4 is written.
		if !sameProviderRefundEvidence(&claim.row, &current) {
			// The evidence changed underneath us after the claim. Never confirm;
			// make it visibly unsafe for operator recovery (committed), then
			// report unsafe after commit.
			if uerr := s.markProviderRefundUnsafeTx(tx, &current, now); uerr != nil {
				return uerr
			}
			unsafe = true
			return nil
		}
		if verr := s.verifyProviderRefundAnchor(tx, &current, &order, &payment); verr != nil {
			if errors.Is(verr, ErrProviderRefundPermanent) {
				// A permanent verification failure AFTER the effect was attempted
				// (the adapter may have returned nil) must never be reported as
				// success: the row is committed visibly unsafe and the caller gets
				// ErrTaskUnsafeRecovery after commit. A pre-effect bad intent
				// (actionErr != nil) is handled by the adapter-error branch below.
				if actionErr == nil {
					if uerr := s.markProviderRefundUnsafeTx(tx, &current, now); uerr != nil {
						return uerr
					}
					unsafe = true
					return nil
				}
				// Effect outcome is already unknown: also unsafe, never a blind retry.
				if uerr := s.markProviderRefundUnsafeTx(tx, &current, now); uerr != nil {
					return uerr
				}
				unsafe = true
				return nil
			}
			return verr
		}
		if actionErr != nil {
			// A definite permanent adapter error is durably failed; any other
			// (dependency/SQL/ctx/unknown) error keeps pending with backoff.
			if errors.Is(actionErr, ErrProviderRefundPermanent) {
				if ferr := s.failProviderRefundTx(tx, &current, actionErr, time.UnixMilli(now), claim.owner); ferr != nil {
					return ferr
				}
				poisoned = true
				return nil
			}
			backoff := providerRefundBackoff(current.AttemptCount)
			next := now + backoff.Milliseconds()
			res := tx.Model(&providerRefundRow{}).Where("id=? AND status=? AND generation=? AND lease_owner=? AND lease_until>?",
				current.ID, providerRefundPending, current.Generation, claim.owner, now).
				Updates(map[string]any{"lease_owner": "", "lease_until": 0, "next_run_at": next,
					"last_error": taskError(actionErr), "updated_at": now})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return ErrTaskLeaseLost
			}
			return nil // commit the backoff; actionErr is returned after commit
		}
		res := tx.Model(&providerRefundRow{}).Where("id=? AND status=? AND generation=? AND lease_owner=? AND lease_until>?",
			current.ID, providerRefundPending, current.Generation, claim.owner, now).
			Updates(map[string]any{"status": providerRefundConfirmed, "lease_owner": "", "lease_until": 0,
				"last_error": "", "updated_at": now})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrTaskLeaseLost
		}
		payRes := tx.Model(&managedPaymentRow{}).Where("id=? AND status=?", payment.ID, paymentStatusRefundPending).
			Updates(map[string]any{"status": paymentStatusRefunded})
		if payRes.Error != nil {
			return payRes.Error
		}
		if payRes.RowsAffected != 1 {
			return ErrTaskLeaseLost
		}
		return nil
	})
	if err != nil {
		return err
	}
	if unsafe {
		return fmt.Errorf("%w: immutable evidence changed after effect", ErrTaskUnsafeRecovery)
	}
	// A committed permanent outcome is reported as typed poison; a committed
	// backoff returns the original transient error.
	if poisoned {
		return fmt.Errorf("%w: %v", ErrTaskPoison, actionErr)
	}
	return actionErr
}

// markProviderRefundUnsafeTx makes a claimed row visibly unsafe for operator
// recovery: it is durably failed (status3) with the unsafe marker, never
// confirmed, and the payment is never moved to refunded.
func (s *Store) markProviderRefundUnsafeTx(tx *gorm.DB, current *providerRefundRow, now int64) error {
	res := tx.Model(&providerRefundRow{}).Where("id=? AND status=? AND generation=? AND lease_owner=? AND lease_until>?",
		current.ID, providerRefundPending, current.Generation, current.LeaseOwner, now).
		Updates(map[string]any{"status": providerRefundFailed, "lease_owner": "", "lease_until": 0,
			"last_error": taskError(ErrProviderRefundUnsafe), "updated_at": now})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return ErrTaskLeaseLost
	}
	return nil
}

// providerRefundBackoff is uncapped (max 5m) and never spends the legacy poison
// budget; the attempt counter only drives the delay.
func providerRefundBackoff(attempt uint64) time.Duration {
	d := retryDelay(attempt)
	backoff := time.Duration(d) * time.Millisecond
	if backoff > providerRefundBackoffCap {
		backoff = providerRefundBackoffCap
	}
	return backoff
}
