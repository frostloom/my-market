package seckill_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
)

// fakeLegacyReader is a read-only broker double. Every failure mode is reachable
// without a live broker; it never commits or resets an offset.
type fakeLegacyReader struct {
	parts     []seckill.LegacyKafkaPartition
	partsErr  error
	high      map[int]int64
	highErr   error
	committed map[int]int64
	commitErr error
}

func (f *fakeLegacyReader) Partitions(context.Context, string) ([]seckill.LegacyKafkaPartition, error) {
	return f.parts, f.partsErr
}

func (f *fakeLegacyReader) HighWatermarks(context.Context, string, []int) (map[int]int64, error) {
	return f.high, f.highErr
}

func (f *fakeLegacyReader) CommittedOffsets(context.Context, string, string, []int) (map[int]int64, error) {
	return f.committed, f.commitErr
}

func contiguous(ids ...int) []seckill.LegacyKafkaPartition {
	out := make([]seckill.LegacyKafkaPartition, len(ids))
	for i, id := range ids {
		out[i] = seckill.LegacyKafkaPartition{Topic: seckill.LegacyKafkaTopic, ID: id, LeaderHost: "127.0.0.1", LeaderPort: 39092}
	}
	return out
}

func TestTask9b2aBoundaryRoundTripIsExactAndImmutable(t *testing.T) {
	b := seckill.LegacyKafkaBoundary{Partitions: []seckill.LegacyPartitionBoundary{
		{Partition: 0, HighWatermark: 7, CommittedOffset: 7},
		{Partition: 1, HighWatermark: 9007199254740991, CommittedOffset: 9007199254740991},
	}}
	raw, err := seckill.EncodeLegacyBoundary(b)
	if err != nil {
		t.Fatal(err)
	}
	const want = `[{"partition":0,"high_watermark":7,"committed_offset":7},{"partition":1,"high_watermark":9007199254740991,"committed_offset":9007199254740991}]`
	if string(raw) != want {
		t.Fatalf("raw=%s", raw)
	}
	decoded, err := seckill.DecodeLegacyBoundary(raw)
	if err != nil {
		t.Fatal(err)
	}
	again, err := seckill.EncodeLegacyBoundary(decoded)
	if err != nil || string(again) != want {
		t.Fatalf("re-encode=%s err=%v", again, err)
	}
	if !decoded.Drained() {
		t.Fatal("fully committed boundary not drained")
	}
}

func TestTask9b2aBoundaryEmptySentinelIsNotDrained(t *testing.T) {
	raw, err := seckill.EncodeLegacyBoundary(seckill.LegacyKafkaBoundary{})
	if err != nil || string(raw) != "[]" {
		t.Fatalf("empty raw=%q err=%v", raw, err)
	}
	decoded, err := seckill.DecodeLegacyBoundary([]byte("[]"))
	if err != nil {
		t.Fatal(err)
	}
	if len(decoded.Partitions) != 0 || decoded.Drained() {
		t.Fatalf("empty sentinel must not be drained: %+v", decoded)
	}
}

func TestTask9b2aBoundaryRejectsUnsafeRaw(t *testing.T) {
	for name, raw := range map[string]string{
		"duplicate_partition": `[{"partition":0,"high_watermark":1,"committed_offset":1},{"partition":0,"high_watermark":1,"committed_offset":1}]`,
		"gap":                 `[{"partition":0,"high_watermark":1,"committed_offset":1},{"partition":2,"high_watermark":1,"committed_offset":1}]`,
		"unsorted":            `[{"partition":1,"high_watermark":1,"committed_offset":1},{"partition":0,"high_watermark":1,"committed_offset":1}]`,
		"negative":            `[{"partition":0,"high_watermark":-1,"committed_offset":1}]`,
		"fraction":            `[{"partition":0,"high_watermark":1.5,"committed_offset":1}]`,
		"exponent":            `[{"partition":0,"high_watermark":1e3,"committed_offset":1}]`,
		"string":              `[{"partition":0,"high_watermark":"1","committed_offset":1}]`,
		"null":                `[{"partition":0,"high_watermark":null,"committed_offset":1}]`,
		"unknown_field":       `[{"partition":0,"high_watermark":1,"committed_offset":1,"extra":2}]`,
		"duplicate_key":       `[{"partition":0,"high_watermark":1,"high_watermark":2,"committed_offset":1}]`,
		"missing_field":       `[{"partition":0,"high_watermark":1}]`,
		"overflow":            `[{"partition":0,"high_watermark":9223372036854775808,"committed_offset":1}]`,
		"not_array":           `{"partition":0}`,
		"trailing":            `[]{}`,
		"not_json":            `nope`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := seckill.DecodeLegacyBoundary([]byte(raw)); err == nil {
				t.Fatalf("unsafe raw accepted: %s", raw)
			}
		})
	}
}

func TestTask9b2aBoundarySnapshotRequiresExactPartitions(t *testing.T) {
	ctx := context.Background()
	source := func(r *fakeLegacyReader) seckill.LegacyBoundarySource {
		s, err := seckill.NewLegacyBoundarySource(r, seckill.LegacyKafkaTopic, seckill.LegacyKafkaGroupDefault)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	t.Run("drained", func(t *testing.T) {
		b, err := source(&fakeLegacyReader{parts: contiguous(0, 1, 2), high: map[int]int64{0: 5, 1: 0, 2: 9}, committed: map[int]int64{0: 5, 1: 0, 2: 9}}).Snapshot(ctx)
		if err != nil || !b.Drained() || len(b.Partitions) != 3 {
			t.Fatalf("boundary=%+v err=%v", b, err)
		}
		if b.Topic != seckill.LegacyKafkaTopic || b.Group != seckill.LegacyKafkaGroupDefault {
			t.Fatalf("identity=%s/%s", b.Topic, b.Group)
		}
	})
	t.Run("lagging_is_reported_not_error", func(t *testing.T) {
		b, err := source(&fakeLegacyReader{parts: contiguous(0, 1), high: map[int]int64{0: 5, 1: 4}, committed: map[int]int64{0: 5, 1: 3}}).Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if b.Drained() {
			t.Fatal("lagging boundary reported drained")
		}
	})
	for name, reader := range map[string]*fakeLegacyReader{
		"missing_group_partition": {parts: contiguous(0, 1), high: map[int]int64{0: 1, 1: 1}, committed: map[int]int64{0: 1}},
		"uncommitted_minus_one":   {parts: contiguous(0), high: map[int]int64{0: 1}, committed: map[int]int64{0: -1}},
		"partition_error":         {parts: contiguous(0), highErr: errors.New("broker refused")},
		"holes":                   {parts: []seckill.LegacyKafkaPartition{{ID: 0}, {ID: 2}}, high: map[int]int64{0: 1, 2: 1}, committed: map[int]int64{0: 1, 2: 1}},
		"duplicate":               {parts: []seckill.LegacyKafkaPartition{{ID: 0}, {ID: 0}}, high: map[int]int64{0: 1}, committed: map[int]int64{0: 1}},
		"extra_committed":         {parts: contiguous(0), high: map[int]int64{0: 1, 9: 1}, committed: map[int]int64{0: 1, 9: 1}},
		"truncated_high":          {parts: contiguous(0, 1), high: map[int]int64{0: 1}, committed: map[int]int64{0: 1, 1: 1}},
		"empty_metadata":          {parts: nil, high: map[int]int64{}, committed: map[int]int64{}},
		"commit_read_error":       {parts: contiguous(0), high: map[int]int64{0: 1}, commitErr: errors.New("coordinator down")},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := source(reader).Snapshot(ctx); err == nil || !errors.Is(err, seckill.ErrLegacyKafkaBoundary) {
				t.Fatalf("unsafe snapshot accepted: %v", err)
			}
		})
	}
}

func TestTask9b2aBoundaryRefusesForeignTopicAndGroup(t *testing.T) {
	r := &fakeLegacyReader{parts: contiguous(0), high: map[int]int64{0: 1}, committed: map[int]int64{0: 1}}
	for _, topic := range []string{"", "seckill.orders.v2", "mall_seckill_orders_v2", "billing.events"} {
		if _, err := seckill.NewLegacyBoundarySource(r, topic, seckill.LegacyKafkaGroupDefault); err == nil {
			t.Fatalf("foreign topic %q accepted", topic)
		}
	}
	for _, group := range []string{"", " ", "has space", strings.Repeat("g", 121)} {
		if err := seckill.ValidateLegacyKafkaGroup(group); err == nil {
			t.Fatalf("unsafe group %q accepted", group)
		}
	}
	if _, err := seckill.NewKafkaLegacyBoundarySource(nil, seckill.LegacyKafkaTopic, seckill.LegacyKafkaGroupDefault); err == nil {
		t.Fatal("empty brokers accepted")
	}
}
