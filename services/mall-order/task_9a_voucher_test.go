package main

import (
	"testing"
)

// TestTask9aSeckillVoucherShapes proves the order authority accepts both the
// managed S format and the legacy M format, while still rejecting the ordinary
// M+000000 number so the trusted ordinary payment path is not widened.
func TestTask9aSeckillVoucherShapes(t *testing.T) {
	valid := []string{
		"M20261128123456000001",
		"S20261128123456000001",
		"S20240229000000000001",
		"S20261231235959999999",
	}
	for _, v := range valid {
		if !validSeckillVoucher(v) {
			t.Fatalf("%q rejected", v)
		}
	}
	invalid := []string{
		"M20261128123456000000",
		"S20261128123456000000",
		"S20261328000000000001",
		"S2026112812345600000",
		"S202611281234560000011",
		"A20261128123456000001",
		"202611281234560000001",
		"S20261128123456abcdef",
	}
	for _, v := range invalid {
		if validSeckillVoucher(v) {
			t.Fatalf("%q accepted", v)
		}
	}
	// The legacy create gate is M-only: an S voucher can never anchor a legacy
	// kind3 order that a later managed acceptance would collide with.
	for _, v := range []string{"M20261128123456000001", "M20240229000000000001"} {
		if !requireLegacySeckillVoucher(v) {
			t.Fatalf("legacy gate rejected %q", v)
		}
	}
	for _, v := range []string{"S20261128123456000001", "M20261128123456000000", "bogus"} {
		if requireLegacySeckillVoucher(v) {
			t.Fatalf("legacy gate accepted %q", v)
		}
	}
}
