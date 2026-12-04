package app_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/frostloom/my-market/pkg/mallerr"
	"github.com/frostloom/my-market/pkg/metrics"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	"github.com/prometheus/client_golang/prometheus"
)

func buyStageCounts(t *testing.T) map[string]uint64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]uint64{}
	for _, f := range families {
		if f.GetName() != "mall_seckill_stage_duration_seconds" {
			continue
		}
		for _, m := range f.Metric {
			labels := map[string]string{}
			for _, l := range m.Label {
				labels[l.GetName()] = l.GetValue()
			}
			if len(labels) != 3 {
				t.Fatalf("unexpected labels %v", labels)
			}
			if labels["service"] == "seckill" {
				counts[labels["stage"]+"/"+labels["outcome"]] = m.GetHistogram().GetSampleCount()
			}
		}
	}
	return counts
}

func TestStageBuyOutcomesPreserveReservationSemantics(t *testing.T) {
	for _, tc := range []struct {
		name, reserve, publish, total string
		publishErr                    error
		code                          mallerr.Code
	}{
		{name: "success", reserve: "ok", publish: "ok", total: "ok"},
		{name: "sold_out", reserve: "rejected", total: "rejected", code: mallerr.CodeSeckillSoldOut},
		{name: "corrupt", reserve: "error", total: "error", code: mallerr.CodeInternal},
		{name: "redis_error", reserve: "error", total: "error", code: mallerr.CodeUpstreamUnavailable},
		{name: "unknown_publish", reserve: "ok", publish: "error", total: "error", publishErr: errors.New("private-kafka-address"), code: mallerr.CodeUpstreamUnavailable},
		{name: "not_sent", reserve: "ok", publish: "error", total: "error", publishErr: &seckill.DefinitelyNotSentError{Cause: errors.New("private-pre-send-detail")}, code: mallerr.CodeUpstreamUnavailable},
		{name: "invalid", total: "rejected", code: mallerr.CodeInvalidParam},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rdb := redisFixture(t)
			stock := 10
			if tc.name == "sold_out" {
				stock = 0
			}
			warm(t, rdb, activity, stock)
			if tc.name == "corrupt" {
				if err := rdb.Set(context.Background(), seckill.StockKey(activity), "broken", 0).Err(); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "redis_error" {
				_ = rdb.Close()
			}
			p := &fakeProducer{err: tc.publishErr}
			src := &countingSource{}
			before := buyStageCounts(t)
			id := activity
			if tc.name == "invalid" {
				id = 0
			}
			v, err := service(src, rdb, p, nil).Buy(context.Background(), id, tenant)
			if tc.code == "" {
				if err != nil || v != voucher {
					t.Fatalf("buy=%q err=%v", v, err)
				}
			} else {
				checkCode(t, err, tc.code)
				if v != "" {
					t.Fatal("failure returned voucher")
				}
			}
			want := map[string]uint64{"buy_total/" + tc.total: 1}
			if tc.reserve != "" {
				want["reserve/"+tc.reserve] = 1
			}
			if tc.publish != "" {
				want["kafka_publish/"+tc.publish] = 1
			}
			after := buyStageCounts(t)
			for _, stage := range []string{"buy_total", "reserve", "kafka_publish"} {
				for _, outcome := range []string{"ok", "rejected", "error"} {
					key := stage + "/" + outcome
					if delta := after[key] - before[key]; delta != want[key] {
						t.Fatalf("%s delta=%d want=%d", key, delta, want[key])
					}
				}
			}
			if src.lists+src.gets+src.tickets != 0 || p.calls != int(want["kafka_publish/"+tc.publish]) {
				t.Fatal("Buy dependency calls changed")
			}
			switch tc.name {
			case "success", "unknown_publish":
				checkReservation(t, rdb, activity, 9, true)
			case "not_sent", "invalid":
				checkReservation(t, rdb, activity, 10, false)
			}
		})
	}
	rr := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rr, httptest.NewRequest("GET", "/metrics", nil))
	for _, fragment := range []string{
		`outcome="ok",service="seckill",stage="reserve",le="0.03"`,
		`outcome="error",service="seckill",stage="kafka_publish"`,
		`outcome="rejected",service="seckill",stage="buy_total"`,
	} {
		if rr.Code != 200 || !strings.Contains(rr.Body.String(), fragment) {
			t.Fatalf("missing aggregate stage output %q", fragment)
		}
	}
	for _, secret := range []string{voucher, "920001", "private-kafka-address", "private-pre-send-detail"} {
		if strings.Contains(rr.Body.String(), secret) {
			t.Fatalf("metric leaked %q", secret)
		}
	}
}
