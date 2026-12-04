package main

import (
	"encoding/json"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
	"google.golang.org/protobuf/reflect/protoreflect"
	"testing"
)

func TestTask5aGoodsProjection(t *testing.T) {
	g := &mallv1.GoodsItem{Id: 1, PriceCent: 100, Type: 1}
	fields := g.ProtoReflect().Descriptor().Fields()
	for _, f := range []struct {
		name string
		tag  int
	}{
		{"sale_mode", 17}, {"active_promotion_id", 18}, {"sale_mode_version", 19}, {"effective_price_cent", 20}, {"promotion_deadline_ms", 21},
	} {
		d := fields.ByName(protoreflect.Name(f.name))
		if d == nil || int(d.Number()) != f.tag {
			t.Errorf("additive field %s must use tag %d", f.name, f.tag)
		}
	}
	raw, e := json.Marshal(toGoodsJSON(g))
	if e != nil {
		t.Fatal(e)
	}
	var view map[string]any
	if e = json.Unmarshal(raw, &view); e != nil {
		t.Fatal(e)
	}
	if view["sale_mode"] != "ordinary" || view["effective_price_cent"] != float64(100) {
		t.Errorf("ordinary defaults missing: %s", raw)
	}
	for _, key := range []string{"active_promotion_id", "sale_mode_version", "promotion_deadline_ms"} {
		if _, ok := view[key]; !ok {
			t.Errorf("missing always-present %s", key)
		}
	}
}
