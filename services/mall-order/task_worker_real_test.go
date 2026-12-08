package main

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/frostloom/my-market/gen/go/commerce"
	"github.com/frostloom/my-market/libs/go/authcontext"
	"github.com/frostloom/my-market/pkg/controlplane"
	"github.com/frostloom/my-market/pkg/mallmq"
	billingv1 "github.com/frostloom/my-market/pkg/proto/billing/v1"
	"github.com/frostloom/my-market/services/mall-order/internal/taskworker"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"
)

// Public-contract fake funds authority, not FakeOrderState: all order business
// transitions run in the standalone API against the real owned MySQL schema.
type task4bFunds struct {
	billingv1.UnimplementedBillingServiceServer
	mu            sync.Mutex
	token         string
	credits       map[string]int64
	subscriptions map[string]int64
	calls         map[string]int
}

func (f *task4bFunds) authorized(ctx context.Context) bool {
	md, _ := metadata.FromIncomingContext(ctx)
	v := md.Get(controlplane.MetadataKey)
	return len(v) == 1 && controlplane.Valid(v[0], f.token)
}
func (f *task4bFunds) Credit(ctx context.Context, r *billingv1.CreditRequest) (*billingv1.CreditReply, error) {
	if !f.authorized(ctx) {
		return nil, status.Error(codes.Unauthenticated, "token required")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := r.RefType + ":" + r.RefId
	if r.RefType != "mall" || !strings.HasSuffix(r.RefId, ":1") {
		return nil, status.Error(codes.InvalidArgument, "invalid frozen ref")
	}
	old, ok := f.credits[key]
	if ok && old != r.AmountCent {
		return nil, status.Error(codes.AlreadyExists, "ref mismatch")
	}
	f.credits[key] = r.AmountCent
	f.calls[key]++
	return &billingv1.CreditReply{Created: !ok, BalanceCent: r.AmountCent}, nil
}
func (f *task4bFunds) ActivateSubscription(ctx context.Context, r *billingv1.ActivateSubscriptionRequest) (*billingv1.ActivateSubscriptionReply, error) {
	if !f.authorized(ctx) {
		return nil, status.Error(codes.Unauthenticated, "token required")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	old, ok := f.subscriptions[r.Ref]
	if ok && old != r.PlanId {
		return nil, status.Error(codes.AlreadyExists, "ref mismatch")
	}
	f.subscriptions[r.Ref] = r.PlanId
	f.calls[r.Ref]++
	return &billingv1.ActivateSubscriptionReply{}, nil
}

type task4bProcess struct {
	cmd  *exec.Cmd
	done chan error
	log  *os.File
	name string
}

// runTagPattern is the exact 32-lowercase-hex run ID embedded in every owned
// process log filename.
var runTagPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// task4bStart launches one owned child. The log filename embeds THIS run's
// exact 32-hex ID and is created O_EXCL before cmd.Start, so a stale/foreign
// run log can never be mistaken for this run's evidence.
func task4bStart(t *testing.T, runID, name, path string, env []string, work string) *task4bProcess {
	t.Helper()
	if !runTagPattern.MatchString(runID) {
		t.Fatal("run ID must be exact 32 lowercase hex")
	}
	logName := "task-42-process-" + runID + "-" + name + "-" + fmt.Sprint(time.Now().UnixNano()) + ".log"
	out, e := os.OpenFile(filepath.Join(work, logName), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	cmd := exec.Command(path)
	cmd.Env = env
	cmd.Stdout = out
	cmd.Stderr = out
	if e := cmd.Start(); e != nil {
		out.Close()
		t.Fatal("process launch failed")
	}
	p := &task4bProcess{cmd: cmd, done: make(chan error, 1), log: out, name: name}
	go func() { p.done <- cmd.Wait(); out.Close() }()
	t.Cleanup(func() { p.stop(t) })
	return p
}
func (p *task4bProcess) stop(t *testing.T) {
	if p.cmd == nil {
		return
	}
	_ = p.cmd.Process.Signal(syscall.SIGCONT)
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case err := <-p.done:
		t.Logf("PROCESS_EXIT %s success=%v", p.name, err == nil)
		if err != nil {
			t.Errorf("%s process nonzero exit", p.name)
		}
	case <-time.After(14 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.done
		t.Errorf("%s required forced stop", p.name)
	}
	p.cmd = nil
}

// task4bAckIndex is metadata ONLY: the launcher independently re-reads the raw
// worker process log and performs the strict same-line match. This file never
// declares a record "proven" (no circular claim).
type task4bAckIndex struct {
	RunID     string           `json:"run_id"`
	Schema    string           `json:"schema"`
	Group     string           `json:"group"`
	StartedMs int64            `json:"started_ms"`
	CreatedMs int64            `json:"created_ms"`
	Entries   []task4bAckEntry `json:"entries"`
}

type task4bAckEntry struct {
	Stage      string `json:"stage"`
	LogPath    string `json:"log_path"`
	StartByte  int64  `json:"start_byte"`
	Kind       string `json:"kind"`
	ID         uint64 `json:"id"`
	Generation uint64 `json:"generation"`
	EventID    string `json:"event_id"`
}

// task4bRecordAck appends one expected ACK identity with the worker process log
// path and a pre-publish byte offset. It does NOT assert the ACK happened.
func (idx *task4bAckIndex) record(t *testing.T, stage string, p *task4bProcess, startByte int64, kind string, id, generation uint64, eventID string) {
	t.Helper()
	idx.Entries = append(idx.Entries, task4bAckEntry{Stage: stage, LogPath: p.log.Name(), StartByte: startByte, Kind: kind, ID: id, Generation: generation, EventID: eventID})
}

// task4bWriteAckIndex persists the index to the launcher-provided owned path.
func (idx *task4bAckIndex) write(t *testing.T, path string) {
	t.Helper()
	if path == "" {
		t.Fatal("TASK4B_ACK_INDEX path required")
	}
	idx.CreatedMs = time.Now().UnixMilli()
	b, e := json.MarshalIndent(idx, "", " ")
	if e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, append(b, '\n'), 0600); e != nil {
		t.Fatal(e)
	}
}

// task4bLogSize returns the current byte size of the process log, so a later
// assertion can require evidence written strictly after this point.
func task4bLogSize(t *testing.T, p *task4bProcess) int64 {
	t.Helper()
	b, e := os.ReadFile(p.log.Name())
	if e != nil {
		t.Fatal(e)
	}
	return int64(len(b))
}

// task4bLogTail returns everything written to the process log after offset.
func task4bLogTail(t *testing.T, p *task4bProcess, offset int64) string {
	t.Helper()
	b, e := os.ReadFile(p.log.Name())
	if e != nil {
		t.Fatal(e)
	}
	if int64(len(b)) < offset {
		return ""
	}
	return string(b[offset:])
}

// task4bIdentity is the realm stand-in for the probe. The order service
// verifies every business call, so a probe that called it without a token
// would be testing a service that no longer exists. It mints the same
// client-credentials token a real caller gets and publishes the key that
// signed it, which is exactly what the realm does.
type task4bIdentity struct {
	key      *rsa.PrivateKey
	kid      string
	issuer   string
	audience string
}

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// newTask4bIdentity starts a JWKS endpoint and a token endpoint on one loopback
// listener, and returns the issuer URL the order service must be configured
// with.
func newTask4bIdentity(t *testing.T) (*task4bIdentity, string) {
	t.Helper()
	key, e := rsa.GenerateKey(rand.Reader, 2048)
	if e != nil {
		t.Fatalf("generate key: %v", e)
	}
	ln, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatalf("listen: %v", e)
	}
	base := "http://" + ln.Addr().String()
	id := &task4bIdentity{key: key, kid: "task4b-key", issuer: base + "/realms/my-market", audience: "my-market-api"}
	pub := key.PublicKey
	entry := map[string]any{
		"kid": id.kid, "kty": "RSA", "use": "sig", "alg": "RS256",
		"n": b64url(pub.N.Bytes()),
		"e": b64url(big.NewInt(int64(pub.E)).Bytes()),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/realms/my-market/protocol/openid-connect/certs", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{entry}})
	})
	mux.HandleFunc("/realms/my-market/protocol/openid-connect/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.PostForm.Get("grant_type") != "client_credentials" {
			http.Error(w, "wrong grant", http.StatusBadRequest)
			return
		}
		header := b64url([]byte(`{"alg":"RS256","typ":"JWT","kid":"` + id.kid + `"}`))
		claims, _ := json.Marshal(map[string]any{
			"iss": id.issuer, "sub": "task4b-service-account", "azp": "commerce-edge-service",
			"aud": []string{id.audience}, "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
			"preferred_username": "service-account-commerce-edge-service",
		})
		input := header + "." + b64url(claims)
		digest := sha256.Sum256([]byte(input))
		sig, e := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		if e != nil {
			http.Error(w, "sign", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": input + "." + b64url(sig), "expires_in": 3600, "token_type": "Bearer"})
	})
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: mux}}
	srv.Start()
	t.Cleanup(srv.Close)
	return id, id.issuer
}

// outgoing attaches the control-plane token and a verified service token, the
// two credentials every real caller of the order service presents.
func (id *task4bIdentity) outgoing(t *testing.T, token string) context.Context {
	t.Helper()
	ctx := metadata.AppendToOutgoingContext(context.Background(), controlplane.MetadataKey, token)
	req, e := http.NewRequest(http.MethodPost, id.issuer+"/protocol/openid-connect/token", strings.NewReader("grant_type=client_credentials"))
	if e != nil {
		t.Fatal(e)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, e := http.DefaultClient.Do(req)
	if e != nil {
		t.Fatalf("token endpoint: %v", e)
	}
	defer resp.Body.Close()
	var doc struct {
		AccessToken string `json:"access_token"`
	}
	if e := json.NewDecoder(resp.Body).Decode(&doc); e != nil || doc.AccessToken == "" {
		t.Fatalf("token endpoint returned no token: %v", e)
	}
	md := authcontext.AuthMetadata(doc.AccessToken)
	return metadata.AppendToOutgoingContext(ctx, "authorization", md.Get("authorization")[0])
}

func task4bPort(t *testing.T) string {
	t.Helper()
	ln, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

// task4bStopped reports whether the OS has actually stopped the process, so a
// "still pending" assertion after SIGSTOP is observable absence of consumption.
func task4bStopped(pid int) bool {
	b, e := exec.Command("ps", "-o", "stat=", "-p", fmt.Sprint(pid)).Output()
	if e != nil {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(string(b)), "T")
}
func task4bPoll(t *testing.T, p *task4bProcess, timeout time.Duration, fn func() bool) {
	t.Helper()
	end := time.Now().Add(timeout)
	for time.Now().Before(end) {
		if fn() {
			return
		}
		select {
		case <-p.done:
			t.Fatalf("%s exited before expected state (see redacted process log)", p.name)
		default:
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("bounded runtime proof deadline reached")
}
func TestTask4bRealIndependentWorker(t *testing.T) {
	if os.Getenv("TASK4B_REAL_PROBE") != "1" {
		t.Skip("opt-in owned standalone MQ runtime gate; run scripts/r4_verify_order_worker.py")
	}
	schema := os.Getenv("TASK4B_SCHEMA")
	if !strings.HasPrefix(schema, "market_rmq_worker_") || os.Getenv("R4_VERIFICATION_PROJECT") != "my-market-r4-verify" || os.Getenv("R4_VERIFICATION_OWNER") != "task9-020a775-r4-seckill" {
		t.Fatal("owned runtime scope required")
	}
	s := openOrderTestStore(t)
	var actual string
	if e := s.db.Raw("SELECT DATABASE()").Scan(&actual).Error; e != nil || actual != schema {
		t.Fatal("owned schema mismatch")
	}
	root, e := filepath.Abs("../..")
	if e != nil {
		t.Fatal(e)
	}
	work := filepath.Join(root, ".superpowers/sdd/2026-11-29-商城RocketMQ与秒杀到期改价")
	token := os.Getenv("CONTROL_PLANE_TOKEN")
	// runID must match the schema suffix (launcher-generated 32-hex). Every
	// owned process log filename embeds it so evidence is run-bound.
	runID := strings.TrimPrefix(schema, "market_rmq_worker_")
	if !runTagPattern.MatchString(runID) || os.Getenv("TASK4B_RUN_ID") != runID {
		t.Fatal("run ID must equal TASK4B_SCHEMA suffix and TASK4B_RUN_ID")
	}
	// Metadata-only ACK index: the launcher independently re-reads each raw
	// process log at the recorded offset and does the strict same-line match.
	index := &task4bAckIndex{RunID: runID, Schema: schema, Group: os.Getenv("TASK4B_VERIFY_GROUP"), StartedMs: time.Now().UnixMilli()}
	defer index.write(t, os.Getenv("TASK4B_ACK_INDEX"))
	funds := &task4bFunds{token: token, credits: map[string]int64{}, subscriptions: map[string]int64{}, calls: map[string]int{}}
	billingLn, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	billingGS := grpc.NewServer()
	billingv1.RegisterBillingServiceServer(billingGS, funds)
	go billingGS.Serve(billingLn)
	defer billingGS.Stop()
	grpcAddr, httpAddr, workerHTTP := task4bPort(t), task4bPort(t), task4bPort(t)
	// The order service authenticates every business call, and so does its
	// worker on the way back. Both processes get the same stand-in realm and
	// service credential the deployment gives them; without it the probe would
	// prove only that an unauthenticated caller is refused.
	identity, issuer := newTask4bIdentity(t)
	env := append(os.Environ(),
		"ORDER_TASK_TRANSPORT=rocketmq", "ORDER_GRPC_ADDR="+grpcAddr, "ORDER_HTTP_ADDR="+httpAddr,
		"BILLING_ADDR="+billingLn.Addr().String(), "ORDER_ADDR="+grpcAddr, "ORDER_WORKER_HTTP_ADDR="+workerHTTP,
		"MARKET_OIDC_ISSUER="+issuer, "MARKET_OIDC_AUDIENCE=my-market-api",
		"MARKET_SERVICE_CLIENT_ID=commerce-edge-service", "MARKET_SERVICE_CLIENT_SECRET=task4b-secret")
	api := task4bStart(t, runID, "api", filepath.Join(work, "runtime/order-api"), env, work)
	clientHTTP := &http.Client{Timeout: 6 * time.Second}
	healthy := func(addr string) bool {
		r, e := clientHTTP.Get("http://" + addr + "/healthz")
		if e != nil {
			return false
		}
		r.Body.Close()
		return r.StatusCode == 200
	}
	task4bPoll(t, api, 25*time.Second, func() bool { return healthy(httpAddr) })
	conn, e := grpc.NewClient(grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close()
	orders := mallv1.NewOrderServiceClient(conn)
	ctx := identity.outgoing(t, token)
	create := func(idem string, goods uint64) *mallv1.OrderReply {
		call, end := context.WithTimeout(ctx, 5*time.Second)
		defer end()
		var r *mallv1.OrderReply
		var e error
		if goods == 201 {
			r, e = orders.CreateRechargeOrder(call, &mallv1.CreateRechargeOrderReq{TenantId: 9910042, IdemKey: idem, GoodsId: goods})
		} else {
			r, e = orders.CreateCartOrder(call, &mallv1.CreateCartOrderReq{TenantId: 9910042, IdemKey: idem, Lines: []*mallv1.Line{{GoodsId: goods, Qty: 1}}})
		}
		if e != nil {
			t.Fatal("real CreateOrder RPC failed", status.Code(e))
		}
		return r
	}
	paid := func(r *mallv1.OrderReply) {
		call, end := context.WithTimeout(ctx, 5*time.Second)
		defer end()
		_, e := orders.MarkPaid(call, &mallv1.MarkPaidReq{TenantId: 9910042, OrderNo: r.OrderNo, Provider: "mock", ProviderTradeNo: "task4b-" + r.OrderNo, Paid: true, AmountCent: r.AmountCent, SignatureVerified: false})
		if e != nil {
			t.Fatal("owned mock MarkPaid RPC failed", status.Code(e))
		}
	}
	ship := create("task4b-ship", 101)
	paid(ship)
	var state int8
	if e := s.db.Table("mall_orders").Select("status").Where("order_no=?", ship.OrderNo).Scan(&state).Error; e != nil {
		t.Fatal(e)
	}
	if state != orderStatusPaid {
		t.Fatal("API executed MQ fulfillment before worker start")
	}
	t.Log("PROOF paused/absent consumer: paid actual SQL remains pending while API relays only")
	worker := task4bStart(t, runID, "worker", filepath.Join(work, "runtime/order-worker"), env, work)
	workerStart := time.Now()
	task4bPoll(t, worker, 25*time.Second, func() bool { return healthy(workerHTTP) })
	// Wait for one completed Receive before any later stop; a stop during the5s
	// long-poll can produce a cancelled transport stream and defer queued
	// delivery, so the proof first observes a real consumer cycle.
	task4bPoll(t, worker, 15*time.Second, func() bool {
		b, _ := os.ReadFile(worker.log.Name())
		return strings.Contains(string(b), "order worker receive complete")
	})
	sqlStatus := func(no string, want int8) bool {
		var row orderRow
		if s.db.Where("order_no=?", no).First(&row).Error != nil {
			return false
		}
		return row.Status == want
	}
	task4bPoll(t, worker, 20*time.Second, func() bool { return sqlStatus(ship.OrderNo, orderStatusFulfilled) })
	// The recovery loop's first tick is 30s after worker start; a terminal state
	// observed within that window proves MQ wakeup, not the recovery scan.
	if elapsed := time.Since(workerStart); elapsed >= taskworker.RecoverInterval {
		t.Fatalf("terminal after %s exceeds recovery interval; cannot attribute to MQ wakeup", elapsed)
	}
	t.Log("PROOF real NORMAL MQ -> independent worker -> token RPC -> actual SQL fulfilled before the 30s recovery tick")
	// Stable-ref replay coverage is exercised once below on the credit order;
	// the earlier ship-order duplicate replay was removed to avoid dead code.
	cfg, e := taskworker.ConfigFromEnv(os.Getenv)
	if e != nil {
		t.Fatal(e)
	}
	pub, e := newTaskPublishers(cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer pub.Close()
	// Controlled consumer restart (not a startup-only claim). The absence proof
	// is the initial phase above (paid order stayed pending with no worker); here
	// we stop the worker and prove the requeued work cannot progress without it,
	// then start one fresh worker. A graceful stop is used instead of SIGSTOP so
	// an in-flight long-poll cannot hold new deliveries invisible for 30s.
	worker.stop(t)
	// Legal requeue of a known pre-effect failure (owned fault injection). The
	// RPC requeue writes its own authoritative outbox wake message.
	badOrder := create("task4b-requeue", 102)
	paid(badOrder)
	var badTask executionTaskRow
	if e := s.db.Where("order_no=?", badOrder.OrderNo).First(&badTask).Error; e != nil {
		t.Fatal(e)
	}
	if e := s.db.Model(&executionTaskRow{}).Where("id=?", badTask.ID).Updates(map[string]any{"status": taskStatusFailed, "last_error": "owned pre-effect failure", "effect_state": 0}).Error; e != nil {
		t.Fatal(e)
	}
	// Record the requeue INTENT before the wake is published: the expected
	// (kind,id,generation,eventID). The fresh worker log is created O_EXCL at
	// start, so its baseline offset is 0 fixed before the process runs; a
	// post-health snapshot could miss an ACK written during the health wait.
	requeueGen := badTask.Generation + 1
	requeueEvent := fmt.Sprintf("order.fulfillment:%d:%d", badTask.ID, requeueGen)
	if _, e := orders.RequeueOrderTask(ctx, &mallv1.RequeueOrderTaskReq{TaskKind: "fulfillment", TaskId: badTask.ID, ExpectedGeneration: badTask.Generation, Operator: "owned-task4b-probe", Reason: "retry known pre-effect failure"}); e != nil {
		t.Fatal("legal RPC requeue failed", status.Code(e))
	}
	// Dedicated envelope-mismatch fixture through the same legacy Store entry so
	// NO authoritative outbox message exists for it; its next_run_at is pushed
	// out so the 30s recovery scan cannot legitimately fulfill it mid-assertion.
	s.rocketMQTasks = false
	mismatchOrder, e := s.CreateRechargeOrder(context.Background(), 9910042, 201, "task4b-mismatch")
	if e != nil {
		t.Fatal(e)
	}
	if e := s.MarkPaidTx(ctx, Callback{OrderNo: mismatchOrder.OrderNo, Provider: "mock", TradeNo: "t-task4b-mismatch", Paid: true, AmountCent: mismatchOrder.AmountCent}); e != nil {
		t.Fatal(e)
	}
	s.rocketMQTasks = true
	var mismatchTask executionTaskRow
	if e := s.db.Where("order_no=?", mismatchOrder.OrderNo).First(&mismatchTask).Error; e != nil {
		t.Fatal(e)
	}
	if mismatchTask.Generation != 0 || mismatchTask.EffectState != 0 || mismatchTask.Status != taskStatusPending {
		t.Fatalf("mismatch fixture not a clean legacy pending row: %+v", mismatchTask)
	}
	if e := s.db.Model(&executionTaskRow{}).Where("id=?", mismatchTask.ID).Update("next_run_at", time.Now().Add(time.Hour).Truncate(time.Millisecond)).Error; e != nil {
		t.Fatal(e)
	}
	// While no worker process exists, none of the requeued work may have produced
	// a business effect yet.
	if sqlStatus(badOrder.OrderNo, orderStatusFulfilled) || sqlStatus(mismatchOrder.OrderNo, orderStatusFulfilled) {
		t.Fatal("stopped worker proof not pending")
	}
	// Start exactly one fresh worker. Its log file is created O_EXCL before the
	// process runs, so the ACK baseline offset is 0 fixed BEFORE startup (not a
	// post-health snapshot that could miss an ACK written during the wait).
	worker = task4bStart(t, runID, "worker-resume", filepath.Join(work, "runtime/order-worker"), env, work)
	task4bPoll(t, worker, 25*time.Second, func() bool { return healthy(workerHTTP) })
	badAck := fmt.Sprintf("ack_confirmed kind=fulfillment id=%d generation=%d", badTask.ID, requeueGen)
	badEvent := "eventID=" + requeueEvent
	task4bPoll(t, worker, 40*time.Second, func() bool { return sqlStatus(badOrder.OrderNo, orderStatusFulfilled) })
	task4bPoll(t, worker, 20*time.Second, func() bool {
		tail := task4bLogTail(t, worker, 0)
		return strings.Contains(tail, badAck) && strings.Contains(tail, badEvent)
	})
	index.record(t, "requeue", worker, 0, "fulfillment", badTask.ID, requeueGen, requeueEvent)
	t.Log("PROOF stopped consumer cannot progress requeue; one fresh worker fulfills it with exact ack_confirmed evidence")
	// Publish the wrong-aggregate message and the poison raw only after the
	// requeue wake is fully drained, so each consumes one Receive cycle.
	mismatchPayload, _ := json.Marshal(map[string]uint64{"task_id": mismatchTask.ID, "generation": mismatchTask.Generation})
	mismatchEnvelope := mallmq.Envelope{EventID: fmt.Sprintf("order.fulfillment:%d:%d", mismatchTask.ID, mismatchTask.Generation), EventType: "order.fulfillment", SchemaVersion: 1, AggregateID: "M-WRONG-AGGREGATE-0001", AggregateVersion: 1, OccurredAtMs: time.Now().UnixMilli(), Payload: mismatchPayload}
	mismatchRaw, _ := json.Marshal(mismatchEnvelope)
	if e := pub.Publish(ctx, taskworker.WorkTopic, mismatchEnvelope, time.Time{}); e != nil {
		t.Fatal("mismatch probe publish failed")
	}
	task4bPoll(t, worker, 40*time.Second, func() bool {
		var row failedMessageRow
		if s.db.Where("body=?", mismatchRaw).First(&row).Error != nil {
			return false
		}
		return strings.Contains(row.LastError, "TASK_ENVELOPE_MISMATCH")
	})
	badEnvelope := mallmq.Envelope{EventID: "task4b-poison-" + schema, EventType: "invalid.owned", SchemaVersion: 1, AggregateID: "owned", AggregateVersion: 1, OccurredAtMs: time.Now().UnixMilli(), Payload: json.RawMessage(`{}`)}
	raw, _ := json.Marshal(badEnvelope)
	if e := pub.Publish(ctx, taskworker.WorkTopic, badEnvelope, time.Time{}); e != nil {
		t.Fatal("poison probe publish failed")
	}
	task4bPoll(t, worker, 40*time.Second, func() bool {
		var n int64
		_ = s.db.Model(&failedMessageRow{}).Where("body=?", raw).Count(&n).Error
		return n == 1
	})
	// The mismatch message is the ONLY message published for that order; the
	// correct task must remain exactly as paid (pending, gen0, effect0) with no
	// credit effect and no recovery audit.
	var mismatchTaskAfter executionTaskRow
	if e := s.db.Where("id=?", mismatchTask.ID).First(&mismatchTaskAfter).Error; e != nil {
		t.Fatal(e)
	}
	if mismatchTaskAfter.Generation != mismatchTask.Generation || mismatchTaskAfter.Status != taskStatusPending || mismatchTaskAfter.EffectState != 0 || mismatchTaskAfter.LeaseOwner != "" || mismatchTaskAfter.LeaseUntil != 0 {
		t.Fatalf("wrong aggregate mutated healthy task: %+v", mismatchTaskAfter)
	}
	if !sqlStatus(mismatchOrder.OrderNo, orderStatusPaid) {
		t.Fatal("wrong aggregate changed the paid order status")
	}
	funds.mu.Lock()
	mismatchCalls := funds.calls["mall:"+mismatchOrder.OrderNo+":1"]
	funds.mu.Unlock()
	if mismatchCalls != 0 {
		t.Fatalf("wrong aggregate caused %d credit effects, want 0", mismatchCalls)
	}
	var mismatchAudits int64
	_ = s.db.Model(&taskAuditRow{}).Where("source=? AND message_id=?", "fulfillment", fmt.Sprint(mismatchTask.ID)).Count(&mismatchAudits).Error
	if mismatchAudits != 0 {
		t.Fatal("wrong aggregate appended a recovery audit")
	}
	t.Log("PROOF controlled worker stop/resume, safe requeue audit, exact poison bytes and dedicated TASK_ENVELOPE_MISMATCH raw durable in actual SQL")
	// Credit + subscribe use fake funds RPC. Real order SQL and MQ remain actual.
	credit := create("task4b-credit", 201)
	paid(credit)
	sub := create("task4b-subscribe", 301)
	paid(sub)
	task4bPoll(t, worker, 20*time.Second, func() bool {
		return sqlStatus(credit.OrderNo, orderStatusFulfilled) && sqlStatus(sub.OrderNo, orderStatusFulfilled)
	})
	funds.mu.Lock()
	creditAmount := funds.credits["mall:"+credit.OrderNo+":1"]
	plan := funds.subscriptions[sub.OrderNo+":1"]
	funds.mu.Unlock()
	if creditAmount != 1000 || plan <= 0 {
		t.Fatal("funds fake frozen refs mismatch")
	}
	// Stable frozen-ref replay: the same original event re-delivered after
	// success is a terminal no-op and must not double-credit the fake authority.
	var creditTask executionTaskRow
	if e := s.db.Where("order_no=?", credit.OrderNo).First(&creditTask).Error; e != nil {
		t.Fatal(e)
	}
	creditPayload, _ := json.Marshal(map[string]uint64{"task_id": creditTask.ID, "generation": creditTask.Generation})
	creditReplay := mallmq.Envelope{EventID: fmt.Sprintf("order.fulfillment:%d:%d", creditTask.ID, creditTask.Generation), EventType: "order.fulfillment", SchemaVersion: 1, AggregateID: credit.OrderNo, AggregateVersion: 1, OccurredAtMs: time.Now().UnixMilli(), Payload: creditPayload}
	// Capture the log position BEFORE publishing so the evidence below must come
	// from THIS replay, never from an earlier pass or an empty Receive.
	replayBefore := task4bLogSize(t, worker)
	if e := pub.Publish(ctx, taskworker.WorkTopic, creditReplay, time.Time{}); e != nil {
		t.Fatal("credit replay publish failed")
	}
	// Require this run's exact successful RPC + confirmed ACK for the replay's
	// (kind,id,generation,eventID), observed only after the pre-publish offset.
	ackLine := fmt.Sprintf("ack_confirmed kind=fulfillment id=%d generation=%d", creditTask.ID, creditTask.Generation)
	eventLine := "eventID=" + creditReplay.EventID
	task4bPoll(t, worker, 20*time.Second, func() bool {
		tail := task4bLogTail(t, worker, replayBefore)
		return strings.Contains(tail, ackLine) && strings.Contains(tail, eventLine)
	})
	index.record(t, "credit_replay", worker, replayBefore, "fulfillment", creditTask.ID, creditTask.Generation, creditReplay.EventID)
	funds.mu.Lock()
	replayCalls := funds.calls["mall:"+credit.OrderNo+":1"]
	funds.mu.Unlock()
	if replayCalls != 1 || !sqlStatus(credit.OrderNo, orderStatusFulfilled) {
		t.Fatalf("stable ref replay calls=%d want 1 and order still fulfilled", replayCalls)
	}
	// The replayed task generation must be unchanged: a terminal no-op ACK, not
	// a second execution.
	if got := taskByID(t, s, creditTask.ID); got.Generation != creditTask.Generation {
		t.Fatalf("replay mutated generation %d -> %d", creditTask.Generation, got.Generation)
	}
	t.Log("PROOF credit/subscription fake public funds authority, stable frozen-ref replay single effect with exact ack_confirmed evidence; no real money/payment or billing SQL")
	// Controlled owned time fixture: freeze relay before aging CreatedAt and all
	// original ordinary due fields together to CreatedAt+30min, not a policy change.
	if e := api.cmd.Process.Signal(syscall.SIGSTOP); e != nil {
		t.Fatal(e)
	}
	task4bPoll(t, api, 5*time.Second, func() bool { return task4bStopped(api.cmd.Process.Pid) })
	old := time.Now().Truncate(time.Millisecond).Add(-orderTimeout + 8*time.Second)
	// Create in legacy mode only while the API relay is frozen: no deadline or
	// outbox row may exist before this fixture's CreatedAt is aged.
	s.rocketMQTasks = false
	ordinary, e := s.CreateCartOrder(context.Background(), 9910042, "task4b-timeout", []Line{{GoodsID: 103, Qty: 1}})
	if e != nil {
		t.Fatal(e)
	}
	var preDeadlines, preOutbox int64
	if e := s.db.Model(&deadlineRow{}).Where("order_no=?", ordinary.OrderNo).Count(&preDeadlines).Error; e != nil {
		t.Fatal(e)
	}
	if e := s.db.Model(&messageOutboxRow{}).Where("aggregate_id=?", ordinary.OrderNo).Count(&preOutbox).Error; e != nil {
		t.Fatal(e)
	}
	if preDeadlines != 0 || preOutbox != 0 {
		t.Fatalf("legacy timeout fixture already wrote deadline=%d outbox=%d", preDeadlines, preOutbox)
	}
	if e := s.db.Model(&orderRow{}).Where("order_no=?", ordinary.OrderNo).Update("created_at", old).Error; e != nil {
		t.Fatal(e)
	}
	var ordinaryRow orderRow
	if e := s.db.Where("order_no=?", ordinary.OrderNo).First(&ordinaryRow).Error; e != nil {
		t.Fatal(e)
	}
	s.rocketMQTasks = true
	if e := s.db.Transaction(func(tx *gorm.DB) error { return s.scheduleOrdinaryDeadlineTx(ctx, tx, ordinaryRow) }); e != nil {
		t.Fatal(e)
	}
	if e := api.cmd.Process.Signal(syscall.SIGCONT); e != nil {
		t.Fatal(e)
	}
	task4bPoll(t, worker, 20*time.Second, func() bool { return sqlStatus(ordinary.OrderNo, orderStatusClosed) })
	var dl deadlineRow
	if e := s.db.Where("order_no=?", ordinary.OrderNo).First(&dl).Error; e != nil {
		t.Fatal(e)
	}
	if dl.Status != deadlineDone || dl.DueAt != ordinaryRow.CreatedAt.Add(orderTimeout).UnixMilli() {
		t.Fatal("ordinary original due mismatch")
	}
	t.Log("PROOF real DELAY ordinary timeout -> independent worker -> actual SQL closed; controlled owned CreatedAt fixture, no deadline policy shortcut")
	// Stop worker, create missing-deadline old legacy order, restart and let30s
	// recovery scan converge through token RPC (explicitly distinct from MQ proof).
	worker.stop(t)
	s.rocketMQTasks = false
	missing, e := s.CreateCartOrder(context.Background(), 9910042, "task4b-missing", []Line{{GoodsID: 104, Qty: 1}})
	if e != nil {
		t.Fatal(e)
	}
	if e := s.db.Model(&orderRow{}).Where("order_no=?", missing.OrderNo).Update("created_at", time.Now().Add(-31*time.Minute).Truncate(time.Millisecond)).Error; e != nil {
		t.Fatal(e)
	}
	worker = task4bStart(t, runID, "worker-recover", filepath.Join(work, "runtime/order-worker"), env, work)
	task4bPoll(t, worker, 50*time.Second, func() bool { return sqlStatus(missing.OrderNo, orderStatusClosed) })
	t.Log("PROOF worker restart recovery RunDue(limit100) closes missing original deadline via actual SQL; not substituted for MQ proof")
	// Authoritative future DELAY messages are intentionally retained, never
	// edited to force drain. The launcher preserves this owned evidence schema.
	task4bPoll(t, worker, 20*time.Second, func() bool {
		var n int64
		_ = s.db.Model(&messageOutboxRow{}).Where("status=?", messagePending).Count(&n).Error
		return n == 0
	})
	var audits int64
	_ = s.db.Model(&taskAuditRow{}).Where("operator=?", "owned-task4b-probe").Count(&audits).Error
	if audits != 1 {
		t.Fatal("safe requeue audit not appended")
	}
	worker.stop(t)
	api.stop(t)
	t.Log("TASK4B_ACTUAL_SQL_REAL_MQ_STANDALONE_PROCESS_PROOF_COMPLETE")
}
