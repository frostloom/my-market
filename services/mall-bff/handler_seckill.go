package main

import (
	"context"
	"net/http"
	"regexp"
	"time"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/metrics"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/gin-gonic/gin"
	"google.golang.org/grpc/status"
)

// A managed S voucher and a legacy M voucher are both accepted; the timestamp
// and non-zero sequence checks below still reject a random ordinary order number.
var seckillVoucherPattern = regexp.MustCompile(`^[MS][0-9]{20}$`)

// Fixed outcomes only; neither error messages nor transport details are labels.
func seckillStageOutcome(err error) string {
	if err == nil {
		return "ok"
	}
	httpStatus := mallerr.HTTPStatus(err)
	if code, _, ok := mallerr.FromGRPC(err); ok {
		if info, exists := mallerr.Codes[code]; exists {
			httpStatus = info.HTTP
		}
	} else if st, ok := status.FromError(err); ok {
		httpStatus, _ = coarseMap(st.Code())
	}
	if httpStatus >= 400 && httpStatus < 500 {
		return "rejected"
	}
	return "error"
}

func (a *App) seckillAvailable(c *gin.Context) bool {
	if a.seckill == nil {
		abortWith(c, mallerr.E(mallerr.CodeUpstreamUnavailable, true, "秒杀服务不可用"))
		return false
	}
	return true
}
func (a *App) handleSeckillActivities() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !a.seckillAvailable(c) {
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), rpcTimeout)
		defer cancel()
		r, err := a.seckill.ListActivities(ctx, &mallv1.ListActivitiesReq{})
		if err != nil {
			abortWith(c, err)
			return
		}
		items := make([]gin.H, 0, len(r.GetItems()))
		for _, v := range r.GetItems() {
			items = append(items, gin.H{"id": v.GetId(), "goods": toGoodsJSON(v.GetGoods()), "seckill_price_cent": v.GetSeckillPriceCent(), "remain": v.GetRemain(), "start_at": v.GetStartAt(), "end_at": v.GetEndAt(), "status": v.GetStatus()})
		}
		c.JSON(http.StatusOK, gin.H{"items": items})
	}
}
func (a *App) handleSeckillBuy() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !a.seckillAvailable(c) {
			return
		}
		id, err := parseUintStr(c.Param("id"))
		if err != nil || id == 0 || id > 1<<53-1 {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "活动号须为正整数"))
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), rpcTimeout)
		defer cancel()
		start := time.Now()
		r, err := a.seckill.Buy(ctx, &mallv1.BuyReq{ActivityId: id, TenantId: tenantID(c)})
		duration := time.Since(start)
		metrics.ObserveSeckillStage("bff", "grpc_buy", seckillStageOutcome(err), duration)
		if err != nil {
			abortWith(c, err)
			return
		}
		c.JSON(http.StatusAccepted, gin.H{"voucher": r.GetVoucher(), "status": "queued"})
	}
}

// Recover the caller's activity reservation after a lost or uncertain response.
// The tenant is always obtained from server-side session auth, never input JSON.
func (a *App) handleSeckillBuyerReservation() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !a.seckillAvailable(c) {
			return
		}
		id, err := parseUintStr(c.Param("id"))
		if err != nil || id == 0 || id > 1<<53-1 {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "活动号须为正整数"))
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), rpcTimeout)
		defer cancel()
		reply, err := a.seckill.GetBuyerReservation(ctx, &mallv1.BuyerReservationReq{ActivityId: id, TenantId: tenantID(c)})
		if err != nil {
			abortWith(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"voucher": reply.GetVoucher(), "status": reply.GetStatus(), "order_no": reply.GetOrderNo()})
	}
}
func (a *App) handleSeckillVoucher() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !a.seckillAvailable(c) {
			return
		}
		voucher := c.Param("voucher")
		if !seckillVoucherPattern.MatchString(voucher) {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "凭证号格式不正确"))
			return
		}
		if _, err := time.Parse("20060102150405", voucher[1:15]); err != nil || voucher[15:] == "000000" {
			abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "凭证日期或序列不正确"))
			return
		}
		if voucher[0] == 'S' {
			seq := 0
			for _, ch := range voucher[15:] {
				seq = seq*10 + int(ch-'0')
			}
			if seq < 1 || seq > 999999 {
				abortWith(c, mallerr.E(mallerr.CodeInvalidParam, false, "凭证序列超出范围"))
				return
			}
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), rpcTimeout)
		defer cancel()
		r, err := a.seckill.GetVoucher(ctx, &mallv1.VoucherReq{Voucher: voucher, TenantId: tenantID(c)})
		if err != nil {
			abortWith(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"voucher": r.GetVoucher(), "status": r.GetStatus(), "order_no": r.GetOrderNo()})
	}
}
