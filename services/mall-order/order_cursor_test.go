package main

import (
	"testing"
	"time"

	"github.com/frostloom/my-market/pkg/mallpage"
)

// TestToProtoOrderCarriesItsSourceCursor prevents the hybrid BFF list from
// losing rows when it consumes only part of the legacy source page.
func TestToProtoOrderCarriesItsSourceCursor(t *testing.T) {
	created := time.Unix(1700000000, 123000000).UTC()
	got := toProtoOrder(&Order{ID: 42, OrderNo: "M20261212000000000001", CreatedAt: created})

	at, id, err := mallpage.DecodeCursor(got.GetCursor())
	if err != nil || !at.Equal(created) || id != 42 {
		t.Fatalf("cursor=%q decoded=(%v,%d,%v)", got.GetCursor(), at, id, err)
	}
}
