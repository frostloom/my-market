package seckill

// OrderEvent is the sole wire-data contract between seckill producers and workers.
// Proto field mapping belongs to the future worker, not this shared event type.
type OrderEvent struct {
	Voucher     string `json:"voucher"`
	ActivityID  uint64 `json:"activity_id"`
	TenantID    uint64 `json:"tenant_id"`
	GoodsID     uint64 `json:"goods_id"`
	PriceCent   int64  `json:"price_cent"`
	FaceCent    int64  `json:"face_cent"`
	BonusCent   int64  `json:"bonus_cent"`
	ItemType    int8   `json:"item_type"`
	CreatedAtMs int64  `json:"created_ms"`
}
