package main

// Task8 admin HTTP surface (api-contract §9):
//
//	GET  /api/v1/admin/csrf
//	GET  /api/v1/admin/seckill/activities
//	POST /api/v1/admin/seckill/activities
//	POST /api/v1/admin/seckill/activities/:id/stop
//	GET  /api/v1/admin/seckill/failed
//	POST /api/v1/admin/seckill/failed/:kind/:id/requeue
//	GET  /api/v1/admin/order-tasks
//	POST /api/v1/admin/order-tasks/:kind/:id/requeue
//
// Write bodies are strict: ≤16 KiB, no missing/null/duplicate/unknown keys, and
// every numeric field is range-checked before any business RPC. operator always
// comes from the verified admin session; a body operator/tenant/admin/stop_at is
// rejected, never forwarded.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/frostloom/my-market/gen/go/commerce"
	"github.com/frostloom/my-market/pkg/mallerr"
)

const adminMaxPage = 100

// adminPage is the shared cursor page shape; items is always a non-nil array.
type adminPage struct {
	Items     []any  `json:"items"`
	NextAfter uint64 `json:"next_after"`
	HasMore   bool   `json:"has_more"`
}

func (a *App) adminAvailable(c *gin.Context) bool {
	if a.seckillAdmin == nil {
		abortWith(c, mallerr.E(mallerr.CodeUpstreamUnavailable, true, "秒杀管理服务不可用"))
		return false
	}
	return true
}

func (a *App) adminOrderAvailable(c *gin.Context) bool {
	if a.adminOrders == nil {
		abortWith(c, mallerr.E(mallerr.CodeUpstreamUnavailable, true, "订单管理服务不可用"))
		return false
	}
	return true
}

// handleAdminCSRF issues the session-bound CSRF token. The middleware has
// already verified the identity; the endpoint additionally requires same-origin
// for every credential source (a script never needs it).
func (a *App) handleAdminCSRF() gin.HandlerFunc {
	return func(c *gin.Context) {
		if method, _ := c.Get(ctxKeyAdminMethod); method != "jwt" && !a.admin.enabled {
			abortWith(c, mallerr.E(mallerr.CodeUpstreamUnavailable, true, "%s", a.admin.disabledWhy))
			return
		}
		if present, ok := a.admin.sameOrigin(c.Request); !present || !ok {
			abortWith(c, mallerr.E(mallerr.CodeAdminForbidden, false, "CSRF 端点要求同源 Origin"))
			return
		}
		token, ok := c.Get(ctxKeyAdminToken)
		if !ok {
			abortWith(c, mallerr.E(mallerr.CodeUnauthenticated, false, "管理员会话无效"))
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"csrf_token": a.admin.csrfTokenFor(token.(string))})
	}
}

// promotionJSON is the admin promotion view (snake_case HTTP shape).
func promotionJSON(v *mallv1.PromotionReply) gin.H {
	return gin.H{
		"activity_id":           v.GetActivityId(),
		"goods_id":              v.GetGoodsId(),
		"ordinary_price_cent":   v.GetOrdinaryPriceCent(),
		"seckill_price_cent":    v.GetSeckillPriceCent(),
		"quantity":              v.GetQuantity(),
		"start_at_ms":           v.GetStartAtMs(),
		"end_at_ms":             v.GetEndAtMs(),
		"effective_deadline_ms": v.GetEffectiveDeadlineMs(),
		"stop_at_ms":            v.GetStopAtMs(),
		"promotion_version":     v.GetPromotionVersion(),
		"sale_mode_version":     v.GetSaleModeVersion(),
		"promotion_state":       v.GetPromotionState(),
		"allocation_id":         v.GetAllocationId(),
		"allocation_source":     v.GetAllocationSource(),
	}
}

func (a *App) handleAdminListPromotions() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !a.adminAvailable(c) {
			return
		}
		after, err := parseAdminUint(c.Query("after"), 0)
		if err != nil {
			abortWith(c, err)
			return
		}
		limit, err := parseAdminLimit(c.Query("limit"))
		if err != nil {
			abortWith(c, err)
			return
		}
		goodsID, err := parseAdminUint(c.Query("goods_id"), 0)
		if err != nil {
			abortWith(c, err)
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), rpcTimeout)
		defer cancel()
		reply, err := a.seckillAdmin.ListPromotionActivities(ctx, &mallv1.ListPromotionActivitiesReq{After: after, Limit: int32(limit), GoodsId: goodsID})
		if err != nil {
			abortWith(c, err)
			return
		}
		items := make([]any, 0, len(reply.GetItems()))
		for _, v := range reply.GetItems() {
			items = append(items, promotionJSON(v))
		}
		next, hasMore := nextAdminCursor(reply.GetItems(), func(v *mallv1.PromotionReply) uint64 { return v.GetActivityId() }, limit)
		c.JSON(http.StatusOK, adminPage{Items: items, NextAfter: next, HasMore: hasMore})
	}
}

func (a *App) handleAdminConfigurePromotion() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !a.adminAvailable(c) {
			return
		}
		var in struct {
			GoodsID                 *uint64 `json:"goods_id"`
			ExpectedSaleModeVersion *uint64 `json:"expected_sale_mode_version"`
			SeckillPriceCent        *int64  `json:"seckill_price_cent"`
			Quantity                *int32  `json:"quantity"`
			StartAtMs               *int64  `json:"start_at_ms"`
			EndAtMs                 *int64  `json:"end_at_ms"`
		}
		if !decodeAdminBody(c, &in) {
			return
		}
		if in.GoodsID == nil || in.ExpectedSaleModeVersion == nil || in.SeckillPriceCent == nil || in.Quantity == nil || in.StartAtMs == nil || in.EndAtMs == nil {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "goods_id/expected_sale_mode_version/seckill_price_cent/quantity/start_at_ms/end_at_ms 必填"))
			return
		}
		if *in.GoodsID == 0 || *in.GoodsID > 1<<53-1 || *in.ExpectedSaleModeVersion > 1<<53-1 {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "商品 ID/销售版本越界"))
			return
		}
		if *in.SeckillPriceCent < 1 || *in.SeckillPriceCent > 99999999999999 || *in.Quantity < 1 || *in.Quantity > 1000000 {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "价格/数量越界"))
			return
		}
		if *in.StartAtMs <= 0 || *in.EndAtMs <= *in.StartAtMs {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "活动时间窗非法"))
			return
		}
		operator, ok := adminOperatorFor(c)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), rpcTimeout)
		defer cancel()
		reply, err := a.seckillAdmin.ConfigurePromotion(ctx, &mallv1.ConfigurePromotionReq{
			GoodsId: *in.GoodsID, ExpectedSaleModeVersion: *in.ExpectedSaleModeVersion,
			SeckillPriceCent: *in.SeckillPriceCent, Quantity: *in.Quantity,
			StartAtMs: *in.StartAtMs, EndAtMs: *in.EndAtMs, Operator: operator,
		})
		if err != nil {
			abortWith(c, err)
			return
		}
		c.JSON(http.StatusOK, promotionJSON(reply))
	}
}

func (a *App) handleAdminStopPromotion() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !a.adminAvailable(c) {
			return
		}
		id, err := parseAdminUint(c.Param("id"), 0)
		if err != nil || id == 0 {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "活动号须为正整数"))
			return
		}
		var in struct {
			ExpectedPromotionVersion *uint64 `json:"expected_promotion_version"`
		}
		if !decodeAdminBody(c, &in) {
			return
		}
		if in.ExpectedPromotionVersion == nil || *in.ExpectedPromotionVersion == 0 || *in.ExpectedPromotionVersion > 1<<53-1 {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "expected_promotion_version 必填且在精确整数范围"))
			return
		}
		operator, ok := adminOperatorFor(c)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), rpcTimeout)
		defer cancel()
		reply, err := a.seckillAdmin.StopPromotion(ctx, &mallv1.StopPromotionReq{ActivityId: id, ExpectedPromotionVersion: *in.ExpectedPromotionVersion, Operator: operator})
		if err != nil {
			abortWith(c, err)
			return
		}
		c.JSON(http.StatusOK, promotionJSON(reply))
	}
}

// failedTaskJSON exposes only the payload digest and size, never the raw source.
func failedTaskJSON(v *mallv1.FailedSeckillTask) gin.H {
	sum := sha256.Sum256(v.GetOriginalPayload())
	return gin.H{
		"task_id":        v.GetTaskId(),
		"kind":           v.GetKind(),
		"activity_id":    v.GetActivityId(),
		"voucher":        v.GetVoucher(),
		"generation":     v.GetGeneration(),
		"last_error":     v.GetLastError(),
		"payload_sha256": hex.EncodeToString(sum[:]),
		"payload_size":   len(v.GetOriginalPayload()),
	}
}

func (a *App) handleAdminListFailedSeckill() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !a.adminAvailable(c) {
			return
		}
		if kind := c.Query("kind"); kind != "managed_create" {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "kind 仅支持 managed_create"))
			return
		}
		after, err := parseAdminUint(c.Query("after"), 0)
		if err != nil {
			abortWith(c, err)
			return
		}
		limit, err := parseAdminLimit(c.Query("limit"))
		if err != nil {
			abortWith(c, err)
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), rpcTimeout)
		defer cancel()
		reply, err := a.seckillAdmin.ListFailedSeckillTasks(ctx, &mallv1.ListFailedSeckillTasksReq{Kind: "managed_create", After: after, Limit: int32(limit)})
		if err != nil {
			abortWith(c, err)
			return
		}
		items := make([]any, 0, len(reply.GetItems()))
		for _, v := range reply.GetItems() {
			items = append(items, failedTaskJSON(v))
		}
		next, hasMore := nextAdminCursor(reply.GetItems(), func(v *mallv1.FailedSeckillTask) uint64 { return v.GetTaskId() }, limit)
		c.JSON(http.StatusOK, adminPage{Items: items, NextAfter: next, HasMore: hasMore})
	}
}

func (a *App) handleAdminRequeueSeckill() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !a.adminAvailable(c) {
			return
		}
		if kind := c.Param("kind"); kind != "managed_create" {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "kind 仅支持 managed_create"))
			return
		}
		id, err := parseAdminUint(c.Param("id"), 0)
		if err != nil || id == 0 {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "任务号须为正整数"))
			return
		}
		var in struct {
			ExpectedGeneration *uint64 `json:"expected_generation"`
			Reason             *string `json:"reason"`
		}
		if !decodeAdminBody(c, &in) {
			return
		}
		if in.ExpectedGeneration == nil || *in.ExpectedGeneration > 1<<53-1 {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "expected_generation 必填且在精确整数范围"))
			return
		}
		reason, ok := adminReasonFor(c, in.Reason)
		if !ok {
			return
		}
		operator, ok := adminOperatorFor(c)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), rpcTimeout)
		defer cancel()
		if _, err := a.seckillAdmin.RequeueSeckillTask(ctx, &mallv1.RequeueSeckillTaskReq{
			Kind: "managed_create", TaskId: id, ExpectedGeneration: *in.ExpectedGeneration, Operator: operator, Reason: reason,
		}); err != nil {
			abortWith(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"requeued": true, "task_id": id, "kind": "managed_create"})
	}
}

func failedOrderTaskJSON(v *mallv1.FailedOrderTask) gin.H {
	sum := sha256.Sum256(v.GetOriginalPayload())
	return gin.H{
		"task_kind":           v.GetTaskKind(),
		"task_id":             v.GetTaskId(),
		"generation":          v.GetGeneration(),
		"order_no":            v.GetOrderNo(),
		"line_no":             v.GetLineNo(),
		"task_type":           v.GetTaskType(),
		"retry_count":         v.GetRetryCount(),
		"dependency_attempts": v.GetDependencyAttempts(),
		"effect_state":        v.GetEffectState(),
		"last_error":          v.GetLastError(),
		"payload_sha256":      hex.EncodeToString(sum[:]),
		"payload_size":        len(v.GetOriginalPayload()),
	}
}

var adminOrderKinds = map[string]struct{}{
	"fulfillment": {}, "deadline": {}, "failed_message": {}, "message_outbox": {}, "provider_refund": {},
}

func (a *App) handleAdminListOrderTasks() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !a.adminOrderAvailable(c) {
			return
		}
		kind := c.Query("kind")
		if _, ok := adminOrderKinds[kind]; !ok {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "不支持的订单任务类型"))
			return
		}
		after, err := parseAdminUint(c.Query("after"), 0)
		if err != nil {
			abortWith(c, err)
			return
		}
		limit, err := parseAdminLimit(c.Query("limit"))
		if err != nil {
			abortWith(c, err)
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), rpcTimeout)
		defer cancel()
		reply, err := a.adminOrders.ListFailedOrderTasks(ctx, &mallv1.ListFailedOrderTasksReq{TaskKind: kind, After: after, Limit: int32(limit)})
		if err != nil {
			abortWith(c, err)
			return
		}
		items := make([]any, 0, len(reply.GetItems()))
		for _, v := range reply.GetItems() {
			items = append(items, failedOrderTaskJSON(v))
		}
		next, hasMore := nextAdminCursor(reply.GetItems(), func(v *mallv1.FailedOrderTask) uint64 { return v.GetTaskId() }, limit)
		c.JSON(http.StatusOK, adminPage{Items: items, NextAfter: next, HasMore: hasMore})
	}
}

func (a *App) handleAdminRequeueOrderTask() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !a.adminOrderAvailable(c) {
			return
		}
		kind := c.Param("kind")
		if _, ok := adminOrderKinds[kind]; !ok {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "不支持的订单任务类型"))
			return
		}
		id, err := parseAdminUint(c.Param("id"), 0)
		if err != nil || id == 0 {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "任务号须为正整数"))
			return
		}
		var in struct {
			ExpectedGeneration *uint64 `json:"expected_generation"`
			Reason             *string `json:"reason"`
		}
		if !decodeAdminBody(c, &in) {
			return
		}
		if in.ExpectedGeneration == nil || *in.ExpectedGeneration > 1<<53-1 {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "expected_generation 必填且在精确整数范围"))
			return
		}
		reason, ok := adminReasonFor(c, in.Reason)
		if !ok {
			return
		}
		operator, ok := adminOperatorFor(c)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), rpcTimeout)
		defer cancel()
		if _, err := a.adminOrders.RequeueOrderTask(ctx, &mallv1.RequeueOrderTaskReq{
			TaskKind: kind, TaskId: id, ExpectedGeneration: *in.ExpectedGeneration, Operator: operator, Reason: reason,
		}); err != nil {
			abortWith(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"requeued": true, "task_id": id, "kind": kind})
	}
}

// ---------------------------------------------------------------------------
// admin body/param helpers

// forbiddenAdminFields are never accepted from an admin request body: identity
// and stop instants are server-owned.
var forbiddenAdminFields = []string{"operator", "tenant_id", "tenant", "admin", "stop_at", "stop_at_ms", "now"}

// decodeAdminBody enforces a 16 KiB strict JSON object with no duplicate keys,
// no unknown keys, and no forbidden identity fields.
func decodeAdminBody(c *gin.Context, into any) bool {
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, adminMaxBody+1))
	if err != nil {
		abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "请求体读取失败"))
		return false
	}
	if len(raw) > adminMaxBody {
		abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "请求体超过 16KiB"))
		return false
	}
	if len(raw) == 0 {
		abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "缺少 JSON 请求体"))
		return false
	}
	var keys map[string]json.RawMessage
	dup, err := hasDuplicateJSONKeys(raw)
	if err != nil || dup {
		abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "请求体须为无重复键的 JSON 对象"))
		return false
	}
	if err := json.Unmarshal(raw, &keys); err != nil {
		abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "请求体须为 JSON 对象"))
		return false
	}
	for _, field := range forbiddenAdminFields {
		if _, ok := keys[field]; ok {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "请求体不允许字段 %s（由服务端身份决定）", field))
			return false
		}
	}
	for key, value := range keys {
		if string(value) == "null" {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "字段 %s 不允许为 null", key))
			return false
		}
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "请求体字段非法: %s", adminSafeDecodeError(err)))
		return false
	}
	if dec.More() {
		abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "请求体含多余内容"))
		return false
	}
	return true
}

// hasDuplicateJSONKeys reports duplicate top-level keys without echoing content.
func hasDuplicateJSONKeys(raw []byte) (bool, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	if _, err := dec.Token(); err != nil {
		return false, err
	}
	seen := map[string]struct{}{}
	for dec.More() {
		keyToken, err := dec.Token()
		if err != nil {
			return false, err
		}
		key, ok := keyToken.(string)
		if !ok {
			return false, errors.New("non-string key")
		}
		if _, exists := seen[key]; exists {
			return true, nil
		}
		seen[key] = struct{}{}
		var discard json.RawMessage
		if err := dec.Decode(&discard); err != nil {
			return false, err
		}
	}
	return false, nil
}

// adminSafeDecodeError keeps only the stable prefix of a JSON decode error.
func adminSafeDecodeError(err error) string {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) && typeErr.Field != "" {
		return "字段 " + typeErr.Field + " 类型不匹配"
	}
	if strings.Contains(err.Error(), "unknown field") {
		return "存在未知字段"
	}
	return "格式非法"
}

func adminOperatorFor(c *gin.Context) (string, bool) {
	ident, ok := adminIdentityFrom(c)
	if !ok || ident.Username == "" {
		abortWith(c, mallerr.E(mallerr.CodeUnauthenticated, false, "管理员会话无效"))
		return "", false
	}
	return ident.Username, true
}

func adminReasonFor(c *gin.Context, reason *string) (string, bool) {
	if reason == nil || strings.TrimSpace(*reason) == "" || len([]rune(*reason)) > 512 {
		abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "reason 须为 1..512 个字符"))
		return "", false
	}
	return *reason, true
}

// parseAdminUint parses an optional positive uint64 query/param with a 2^53-1 cap.
func parseAdminUint(raw string, def uint64) (uint64, error) {
	if raw == "" {
		return def, nil
	}
	v, err := parseUintStr(raw)
	if err != nil || v > 1<<53-1 {
		return 0, mallerr.E(mallerr.CodeInvalidParam, false, "参数须为 ≤2^53-1 的整数")
	}
	return v, nil
}

func parseAdminLimit(raw string) (int, error) {
	if raw == "" {
		return adminMaxPage, nil
	}
	v, err := parseUintStr(raw)
	if err != nil || v < 1 || v > adminMaxPage {
		return 0, mallerr.E(mallerr.CodeInvalidParam, false, "limit 须为 1..100")
	}
	return int(v), nil
}

// nextAdminCursor derives the stable cursor from the page's highest ID. Items are
// ID-ascending, so a full page means the last ID continues the next page.
func nextAdminCursor[T any](rows []T, idOf func(T) uint64, limit int) (uint64, bool) {
	if len(rows) < limit {
		return 0, false
	}
	max := idOf(rows[len(rows)-1])
	return max, max != 0
}
