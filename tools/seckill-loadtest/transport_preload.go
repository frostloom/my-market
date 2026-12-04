package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"
)

// Preparation counts are separate from the measured POST transport lifecycles.
// Health success is readiness evidence, not proof that all POST writes overlap.
type transportWarmStats struct {
	ConfiguredClients      int   `json:"configured_clients"`
	CreatedClients         int   `json:"created_clients"`
	ReadyClients           int   `json:"ready_clients"`
	HealthAttempts         int   `json:"health_attempts"`
	HealthErrors           int   `json:"health_errors"`
	NotStarted             int   `json:"not_started"`
	PreparationDials       int64 `json:"preparation_dial_context_calls"`
	PreparationConnections int64 `json:"preparation_new_tcp_connections"`
	BurstDials             int64 `json:"burst_dial_context_calls"`
	BurstConnections       int64 `json:"burst_new_tcp_connections"`
}

type warmedBuyerClient struct {
	client    *http.Client
	transport *http.Transport
}

type transportWarmPool struct {
	clients                                                  []warmedBuyerClient
	ready                                                    []bool
	attempted                                                []bool
	preparation                                              atomic.Bool
	prepDials, prepConnections, burstDials, burstConnections atomic.Int64
	mu                                                       sync.Mutex
	closed                                                   bool
	connections                                              []net.Conn
	dialWG                                                   sync.WaitGroup
	closeOnce                                                sync.Once
	cancel                                                   context.CancelFunc
	life                                                     context.Context
}

func validateTransportPrewarm(enabled, preload bool) error {
	if enabled && !preload {
		return errors.New("transport prewarm requires -preload=true")
	}
	return nil
}

func prepareTransportPool(ctx context.Context, base string, n int) (*transportWarmPool, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" || u.Host == "" || n < 1 {
		return nil, errors.New("transport prewarm requires HTTP base and positive buyers")
	}
	life, cancel := context.WithCancel(ctx)
	p := &transportWarmPool{clients: make([]warmedBuyerClient, n), ready: make([]bool, n), attempted: make([]bool, n), cancel: cancel, life: life}
	p.preparation.Store(true)
	jobs := make(chan int)
	var workers sync.WaitGroup
	count := n
	if count > 200 {
		count = 200
	}
	for k := 0; k < count; k++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					continue
				}
				tr := &http.Transport{MaxConnsPerHost: 1, MaxIdleConns: 1, MaxIdleConnsPerHost: 1, DisableCompression: true, ForceAttemptHTTP2: false, IdleConnTimeout: 0, DialContext: p.dial}
				hc := &http.Client{Transport: tr, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
				// This index is written by only one worker and read after the worker join.
				p.clients[i] = warmedBuyerClient{client: hc, transport: tr}
				p.attempted[i] = true
				healthCtx, stop := context.WithTimeout(ctx, 10*time.Second)
				req, reqErr := http.NewRequestWithContext(healthCtx, "GET", base+"/healthz", nil)
				if reqErr == nil {
					res, callErr := hc.Do(req)
					if callErr == nil {
						_, readErr := io.Copy(io.Discard, res.Body)
						closeErr := res.Body.Close()
						p.ready[i] = res.StatusCode == 200 && !res.Close && readErr == nil && closeErr == nil && healthCtx.Err() == nil
					}
				}
				stop() // Child request timeout does not own the live idle connection.
			}
		}()
	}
dispatch:
	for i := 0; i < n; i++ {
		if ctx.Err() != nil {
			break
		}
		select {
		case jobs <- i:
		case <-ctx.Done():
			break dispatch
		}
	}
	close(jobs)
	workers.Wait()
	// Health Do may return while an abandoned transport dial is still finishing.
	// Shutdown joins those owned dials on any failure; successful readiness has one
	// assigned connection per client but does not assert future socket liveness.
	stats := p.snapshot()
	if ctx.Err() != nil || stats.ReadyClients != n {
		p.close()
		return p, errors.New("transport prewarm incomplete or failed")
	}
	p.preparation.Store(false)
	return p, nil
}

func (p *transportWarmPool) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, context.Canceled
	}
	p.dialWG.Add(1)
	p.mu.Unlock()
	defer p.dialWG.Done()
	prep := p.preparation.Load()
	if prep {
		p.prepDials.Add(1)
	} else {
		p.burstDials.Add(1)
	}
	child, stop := context.WithCancel(ctx)
	defer stop()
	stopLife := context.AfterFunc(p.life, stop)
	defer stopLife()
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(child, network, addr)
	if err != nil {
		return nil, err
	}
	if prep {
		p.prepConnections.Add(1)
	} else {
		p.burstConnections.Add(1)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		_ = conn.Close()
		return nil, context.Canceled
	}
	p.connections = append(p.connections, conn)
	return conn, nil
}

func (p *transportWarmPool) close() {
	if p == nil {
		return
	}
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		connections := append([]net.Conn(nil), p.connections...)
		p.mu.Unlock()
		p.cancel()
		for _, c := range p.clients {
			if c.transport != nil {
				c.transport.CloseIdleConnections()
			}
		}
		// Also close failed/active owned connections; an incomplete health body or
		// cancellation must not leave a private transport's connection behind.
		for _, c := range connections {
			_ = c.Close()
		}
		p.dialWG.Wait()
	})
}

func (p *transportWarmPool) snapshot() transportWarmStats {
	if p == nil {
		return transportWarmStats{}
	}
	s := transportWarmStats{ConfiguredClients: len(p.clients), PreparationDials: p.prepDials.Load(), PreparationConnections: p.prepConnections.Load(), BurstDials: p.burstDials.Load(), BurstConnections: p.burstConnections.Load()}
	for i, c := range p.clients {
		if c.client != nil {
			s.CreatedClients++
		}
		if p.attempted[i] {
			s.HealthAttempts++
		} else {
			s.NotStarted++
		}
		if p.ready[i] {
			s.ReadyClients++
		} else if p.attempted[i] {
			s.HealthErrors++
		}
	}
	return s
}

func burstTransportWarm(ctx context.Context, base string, activity uint64, buyers []Buyer, concurrency int, p *transportWarmPool, onStart func(time.Time)) ([]Outcome, BurstMetrics, time.Duration, float64) {
	out, m, duration, spread := measuredBurstCalls(ctx, base, activity, buyers, concurrency, func(i int) *http.Client { return p.clients[i].client }, onStart)
	p.close()
	s := p.snapshot()
	m.TransportPrewarm = &s
	// These are actual POST-phase dial counters, not health preparation dials.
	m.DialRequests, m.NewConnections = s.BurstDials, s.BurstConnections
	// Raw TCP handoffs are not performed by this mode; keep their counter zero.
	return out, m, duration, spread
}
