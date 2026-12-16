package main

import (
	"context"
	"net/http"
	"regexp"
	"time"

	"github.com/frostloom/my-market/gen/go/commerce"
	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/metrics"
	"github.com/gin-gonic/gin"
	"google.golang.org/grpc/codes"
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
		if a.cfg.SeckillOrderAuthority && isManagedSeckillOrder(reply.GetVoucher()) {
			order, found, err := a.lookupManagedSeckillOrder(ctx, reply.GetVoucher(), tenantID(c))
			if err != nil {
				abortWith(c, err)
				return
			}
			if found {
				c.JSON(http.StatusOK, gin.H{
					"voucher":  reply.GetVoucher(),
					"status":   managedVoucherStatus(order),
					"order_no": order.GetOrderNo(),
				})
				return
			}
		}
		c.JSON(http.StatusOK, gin.H{"voucher": reply.GetVoucher(), "status": reply.GetStatus(), "order_no": reply.GetOrderNo()})
	}
}

// lookupManagedSeckillOrder reads an S voucher's authoritative order state
// from Java Trade. A missing order is not an error: the reservation may still
// be waiting for its create command; callers fall back to the Go pending view.
func (a *App) lookupManagedSeckillOrder(ctx context.Context, voucher string, tenant uint64) (*mallv1.OrderReply, bool, error) {
	if a.orders == nil {
		return nil, false, nil
	}
	order, err := a.orders.GetOrder(ctx, &mallv1.GetOrderReq{TenantId: tenant, OrderNo: voucher})
	if status.Code(err) == codes.NotFound {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if order == nil || order.GetOrderNo() == "" || order.GetOrderNo() != voucher {
		return nil, false, mallerr.E(mallerr.CodeInternal, false, "秒杀订单权威响应异常")
	}
	return order, true, nil
}

// managedVoucherStatus maps Java Trade's order status onto the public voucher
// status enum.
func managedVoucherStatus(order *mallv1.OrderReply) string {
	switch order.GetStatus() {
	case "created":
		return "pending_payment"
	case "paid":
		return "paid"
	case "fulfilled":
		return "fulfilled"
	case "closed":
		if order.GetClosedReason() == "timeout" {
			return "timeout"
		}
		return "cancelled"
	case "refunding", "refunded":
		return "cancelled"
	default:
		return "pending_payment"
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
		if a.cfg.SeckillOrderAuthority && isManagedSeckillOrder(voucher) {
			order, found, err := a.lookupManagedSeckillOrder(ctx, voucher, tenantID(c))
			if err != nil {
				abortWith(c, err)
				return
			}
			if found {
				c.JSON(http.StatusOK, gin.H{"voucher": voucher, "status": managedVoucherStatus(order), "order_no": order.GetOrderNo()})
				return
			}
		}
		r, err := a.seckill.GetVoucher(ctx, &mallv1.VoucherReq{Voucher: voucher, TenantId: tenantID(c)})
		if err != nil {
			abortWith(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"voucher": r.GetVoucher(), "status": r.GetStatus(), "order_no": r.GetOrderNo()})
	}
}
