package main

import (
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"
)

// Wire is an observed attempt lifecycle, not a count of goroutines or sockets:
// successful WroteRequest -> first response byte, reassignment, or logical exit.
// A failed attempt is retired before its replacement can enter the gauge.
type wireGauge struct{ current, peak atomic.Int64 }

func updatePeak(peak *atomic.Int64, n int64) {
	for p := peak.Load(); n > p; p = peak.Load() {
		if peak.CompareAndSwap(p, n) {
			return
		}
	}
}

type AttemptMetrics struct {
	ConnectionRequested bool   `json:"connection_requested"`
	Assignments         int    `json:"assignments"`
	ReusedAssignments   int    `json:"reused_assignments"`
	WriteAttempts       int    `json:"write_attempts"`
	SuccessfulWrites    int    `json:"successful_writes"`
	WriteErrors         int    `json:"write_errors"`
	FirstResponseByte   bool   `json:"first_response_byte"`
	RetiredBy           string `json:"retired_by,omitempty"`
	// Nullable offsets from the actual Do start; nil means the callback or Do
	// was not observed. These are trace callbacks, not kernel delivery timings.
	GetConnMS           *float64 `json:"get_conn_ms"`
	GotConnMS           *float64 `json:"got_conn_ms"`
	WroteRequestMS      *float64 `json:"wrote_request_ms"`
	FirstResponseByteMS *float64 `json:"first_response_byte_ms"`
}
type TransportMetrics struct {
	ConnectionRequests      int              `json:"connection_requests"`
	RetryConnectionRequests int              `json:"retry_connection_requests"`
	Assignments             int              `json:"connection_assignments"`
	ReusedAssignments       int              `json:"reused_assignments"`
	WriteAttempts           int              `json:"write_attempts"`
	SuccessfulWrites        int              `json:"successful_writes"`
	WriteErrors             int              `json:"write_errors"`
	Reassignments           int              `json:"additional_connection_assignments"`
	AdditionalWriteAttempts int              `json:"additional_write_attempts"`
	Attempts                []AttemptMetrics `json:"attempts"`
}

// GetConn after the first is an observed replacement attempt in this single
// endpoint/no-redirect workload. Hooks measure Transport behavior, not delivery
// ACKs or kernel writes; WroteRequest(nil) can precede a later socket failure.
// Additional assignments/writes are trace evidence per logical request. They
// are intentionally separate: a reassignment need not have written anything,
// and successful HTTP response does not imply only one transport attempt.
type requestMetrics struct {
	mu               sync.Mutex
	gauge            *wireGauge
	stats            TransportMetrics
	active, finished bool
	now              func() time.Time
	doStart          time.Time
}

func newRequestMetrics(g *wireGauge) *requestMetrics {
	return &requestMetrics{gauge: g, now: time.Now}
}
func (m *requestMetrics) startCall(at time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.doStart = at
}

// Called under the existing metrics lock, using the time captured at hook entry.
// Preserve zero/negative observations and callback reordering rather than clamp
// or infer an unobserved event. The injected clock is configured before use.
func (m *requestMetrics) offset(at time.Time) *float64 {
	if m.doStart.IsZero() {
		return nil
	}
	ms := float64(at.Sub(m.doStart)) / float64(time.Millisecond)
	return &ms
}
func (m *requestMetrics) attempt() *AttemptMetrics {
	if len(m.stats.Attempts) == 0 {
		m.stats.Attempts = append(m.stats.Attempts, AttemptMetrics{})
	}
	return &m.stats.Attempts[len(m.stats.Attempts)-1]
}
func (m *requestMetrics) retire(reason string) {
	if m.active {
		m.gauge.current.Add(-1)
		m.active = false
	}
	if len(m.stats.Attempts) > 0 && m.attempt().RetiredBy == "" {
		m.attempt().RetiredBy = reason
	}
}
func (m *requestMetrics) trace() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		GetConn: func(_ string) {
			at := m.now()
			m.mu.Lock()
			defer m.mu.Unlock()
			m.retire("next_connection_request")
			m.stats.ConnectionRequests++
			if m.stats.ConnectionRequests > 1 {
				m.stats.RetryConnectionRequests++
			}
			m.stats.Attempts = append(m.stats.Attempts, AttemptMetrics{ConnectionRequested: true, GetConnMS: m.offset(at)})
		},
		GotConn: func(info httptrace.GotConnInfo) {
			at := m.now()
			m.mu.Lock()
			defer m.mu.Unlock()
			m.stats.Assignments++
			a := m.attempt()
			a.Assignments++
			if a.GotConnMS == nil {
				a.GotConnMS = m.offset(at)
			}
			if m.stats.Assignments > 1 {
				m.stats.Reassignments++
			}
			if info.Reused {
				m.stats.ReusedAssignments++
				a.ReusedAssignments++
			}
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			at := m.now()
			m.mu.Lock()
			defer m.mu.Unlock()
			m.stats.WriteAttempts++
			if m.stats.WriteAttempts > 1 {
				m.stats.AdditionalWriteAttempts++
			}
			a := m.attempt()
			a.WriteAttempts++
			if info.Err != nil {
				m.stats.WriteErrors++
				a.WriteErrors++
				m.retire("write_error")
				return
			}
			m.stats.SuccessfulWrites++
			a.SuccessfulWrites++
			if a.WroteRequestMS == nil {
				a.WroteRequestMS = m.offset(at)
			}
			if !m.active && !m.finished && !a.FirstResponseByte && a.RetiredBy == "" {
				m.active = true
				updatePeak(&m.gauge.peak, m.gauge.current.Add(1))
			}
		},
		GotFirstResponseByte: func() {
			at := m.now()
			m.mu.Lock()
			defer m.mu.Unlock()
			a := m.attempt()
			a.FirstResponseByte = true
			if a.FirstResponseByteMS == nil {
				a.FirstResponseByteMS = m.offset(at)
			}
			m.retire("first_response_byte")
		},
	}
}
func (m *requestMetrics) finish() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.finished = true
	m.retire("logical_request_finished")
}
func (m *requestMetrics) snapshot() TransportMetrics {
	m.mu.Lock()
	defer m.mu.Unlock()
	v := m.stats
	v.Attempts = append([]AttemptMetrics(nil), m.stats.Attempts...)
	return v
}
func addTransport(dst *TransportMetrics, s TransportMetrics) {
	dst.ConnectionRequests += s.ConnectionRequests
	dst.RetryConnectionRequests += s.RetryConnectionRequests
	dst.Assignments += s.Assignments
	dst.ReusedAssignments += s.ReusedAssignments
	dst.WriteAttempts += s.WriteAttempts
	dst.SuccessfulWrites += s.SuccessfulWrites
	dst.WriteErrors += s.WriteErrors
	dst.Reassignments += s.Reassignments
	dst.AdditionalWriteAttempts += s.AdditionalWriteAttempts
}
func startSpread(out []Outcome) float64 {
	min, max := 0.0, 0.0
	found := false
	for _, o := range out {
		if !o.Started {
			continue
		}
		if !found || o.StartMS < min {
			min = o.StartMS
		}
		if !found || o.StartMS > max {
			max = o.StartMS
		}
		found = true
	}
	return max - min
}
