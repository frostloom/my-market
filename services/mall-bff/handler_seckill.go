package main

import (
	"context"
	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"github.com/gin-gonic/gin"
	"net/http"
	"regexp"
	"time"
)

var seckillVoucherPattern = regexp.MustCompile(`^M[0-9]{20}$`)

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
		r, err := a.seckill.Buy(ctx, &mallv1.BuyReq{ActivityId: id, TenantId: tenantID(c)})
		if err != nil {
			abortWith(c, err)
			return
		}
		c.JSON(http.StatusAccepted, gin.H{"voucher": r.GetVoucher(), "status": "queued"})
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
