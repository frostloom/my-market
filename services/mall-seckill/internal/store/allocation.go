package store

// AllocationRow is the durable budget. Task5a only creates untouched allocations;
// reservation, stop, and immutable returns execution belong to Task5b.
type AllocationRow struct {
	ID, ActivityID, GoodsID                  uint64
	Source                                   string
	Total, Reserved, Sold, Returned, Version uint64
	CreatedAtMs, UpdatedAtMs                 int64
}

func (AllocationRow) TableName() string { return "mall_inventory_allocations" }

type InventoryReturnRow struct {
	ID, AllocationID uint64
	ReturnKey        string
	Kind             int8
	Quantity         uint64
	Destination      string
	Version          uint64
	CreatedAtMs      int64
}

func (InventoryReturnRow) TableName() string { return "mall_inventory_returns" }
