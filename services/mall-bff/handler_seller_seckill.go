package main

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/frostloom/my-market/gen/go/commerce"
	"github.com/frostloom/my-market/pkg/mallerr"
)

// handleSeckillCatalog lists on-sale mall goods so a signed-in merchant can pick
// a product when configuring a seckill activity. The commerce group is closed
// when COMMERCE_ENTRY=java, so this read lives on the authed group alongside
// the buyer seckill endpoints.
func (a *App) handleSeckillCatalog() gin.HandlerFunc {
	return func(c *gin.Context) {
		if a.goods == nil {
			abortWith(c, mallerr.E(mallerr.CodeUpstreamUnavailable, true, "商品服务不可用"))
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), rpcTimeout)
		defer cancel()
		reply, err := a.goods.ListGoods(ctx, &mallv1.ListGoodsReq{Page: &mallv1.PageReq{PageSize: 50}})
		if err != nil {
			abortWith(c, err)
			return
		}
		items := make([]goodsJSON, 0, len(reply.GetItems()))
		for _, it := range reply.GetItems() {
			if !it.GetOnSale() {
				continue
			}
			items = append(items, toGoodsJSON(it))
		}
		c.JSON(http.StatusOK, gin.H{"items": items})
	}
}
