package mallmq

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	rmq "github.com/apache/rocketmq-clients/golang/v5"
	v2 "github.com/apache/rocketmq-clients/golang/v5/protocol/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Actual official SDK clients talk to a controlled public protocol server. No
// internal SDK Store, fabricated MessageView, reflection or direct adapter RPC.
type fakeProxy struct {
	v2.UnimplementedMessagingServiceServer
	endpoints  *v2.Endpoints
	mu         sync.Mutex
	response   *v2.AckMessageResponse
	attempt    int32
	ackCalls   int
	receiveRPC func(*v2.ReceiveMessageRequest, v2.MessagingService_ReceiveMessageServer) error
	echoAck    bool
}

func (f *fakeProxy) QueryRoute(_ context.Context, r *v2.QueryRouteRequest) (*v2.QueryRouteResponse, error) {
	return &v2.QueryRouteResponse{Status: &v2.Status{Code: v2.Code_OK}, MessageQueues: []*v2.MessageQueue{{Id: 0, Topic: r.Topic, Permission: v2.Permission_READ_WRITE, AcceptMessageTypes: []v2.MessageType{v2.MessageType_NORMAL}, Broker: &v2.Broker{Name: "fake", Id: 0, Endpoints: f.endpoints}}}}, nil
}
func (f *fakeProxy) Telemetry(s v2.MessagingService_TelemetryServer) error {
	for {
		r, err := s.Recv()
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if r.GetSettings() != nil {
			if err := s.Send(&v2.TelemetryCommand{Command: &v2.TelemetryCommand_Settings{Settings: r.GetSettings()}}); err != nil {
				return err
			}
		}
	}
}
func (f *fakeProxy) Heartbeat(context.Context, *v2.HeartbeatRequest) (*v2.HeartbeatResponse, error) {
	return &v2.HeartbeatResponse{Status: &v2.Status{Code: v2.Code_OK}}, nil
}
func (f *fakeProxy) NotifyClientTermination(context.Context, *v2.NotifyClientTerminationRequest) (*v2.NotifyClientTerminationResponse, error) {
	return &v2.NotifyClientTerminationResponse{Status: &v2.Status{Code: v2.Code_OK}}, nil
}
func (f *fakeProxy) ReceiveMessage(r *v2.ReceiveMessageRequest, s v2.MessagingService_ReceiveMessageServer) error {
	if f.receiveRPC != nil {
		return f.receiveRPC(r, s)
	}
	f.mu.Lock()
	f.attempt++
	attempt := f.attempt
	f.mu.Unlock()
	raw, _ := json.Marshal(validEvent())
	hash := md5.Sum(raw)
	if err := s.Send(&v2.ReceiveMessageResponse{Content: &v2.ReceiveMessageResponse_Status{Status: &v2.Status{Code: v2.Code_OK}}}); err != nil {
		return err
	}
	handle := "r" + strconv.Itoa(int(attempt))
	return s.Send(&v2.ReceiveMessageResponse{Content: &v2.ReceiveMessageResponse_Message{Message: &v2.Message{Topic: r.MessageQueue.Topic, Body: raw, SystemProperties: &v2.SystemProperties{MessageId: "m1", ReceiptHandle: &handle, DeliveryAttempt: &attempt, BodyEncoding: v2.Encoding_IDENTITY, BodyDigest: &v2.Digest{Type: v2.DigestType_MD5, Checksum: strings.ToUpper(hex.EncodeToString(hash[:]))}}}}})
}
func (f *fakeProxy) AckMessage(_ context.Context, req *v2.AckMessageRequest) (*v2.AckMessageResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ackCalls++
	if f.echoAck {
		res := &v2.AckMessageResponse{Status: &v2.Status{Code: v2.Code_OK}}
		for _, e := range req.Entries {
			res.Entries = append(res.Entries, &v2.AckMessageResultEntry{MessageId: e.MessageId, ReceiptHandle: e.ReceiptHandle, Status: &v2.Status{Code: v2.Code_OK}})
		}
		return res, nil
	}
	return f.response, nil
}
func fix1Receiver(t *testing.T, receiveRPC func(*v2.ReceiveMessageRequest, v2.MessagingService_ReceiveMessageServer) error) (Receiver, *fakeProxy) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeProxy{endpoints: &v2.Endpoints{Scheme: v2.AddressScheme_IPv4, Addresses: []*v2.Address{{Host: "127.0.0.1", Port: int32(l.Addr().(*net.TCPAddr).Port)}}}, receiveRPC: receiveRPC, echoAck: true}
	s := grpc.NewServer()
	v2.RegisterMessagingServiceServer(s, f)
	go s.Serve(l)
	t.Cleanup(s.Stop)
	c := validConfig()
	c.Endpoint = l.Addr().String()
	c.ConsumerGroup = "mall_verify_fix1"
	c.Topics = map[string]TopicType{"mall_verify_normal": Normal}
	rx, err := NewReceiver(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rx.Close() })
	return rx, f
}
func TestFix1MixedBatchUsesPerItemValidation(t *testing.T) {
	good, _ := json.Marshal(validEvent())
	bad := []byte(`broken`)
	rx, f := fix1Receiver(t, func(r *v2.ReceiveMessageRequest, s v2.MessagingService_ReceiveMessageServer) error {
		if err := s.Send(&v2.ReceiveMessageResponse{Content: &v2.ReceiveMessageResponse_Status{Status: &v2.Status{Code: v2.Code_OK}}}); err != nil {
			return err
		}
		for i, raw := range [][]byte{good, bad} {
			id := fmt.Sprintf("mix-%d", i)
			handle := id + "-receipt"
			digest := md5.Sum(raw)
			if err := s.Send(&v2.ReceiveMessageResponse{Content: &v2.ReceiveMessageResponse_Message{Message: &v2.Message{Topic: r.MessageQueue.Topic, Body: raw, SystemProperties: &v2.SystemProperties{MessageId: id, ReceiptHandle: &handle, BodyEncoding: v2.Encoding_IDENTITY, BodyDigest: &v2.Digest{Type: v2.DigestType_MD5, Checksum: strings.ToUpper(hex.EncodeToString(digest[:]))}}}}}); err != nil {
				return err
			}
		}
		return nil
	})
	ds, err := rx.Receive(context.Background(), 2, 10*time.Second)
	if err != nil {
		t.Fatal("payload poison must not fail whole batch", err)
	}
	if len(ds) != 2 || ds[0].ValidationError != nil || ds[1].ValidationError == nil {
		t.Fatal("missing deterministic per-item validation", ds)
	}
	for i, d := range ds {
		b, _ := json.Marshal(d)
		var fields map[string]any
		json.Unmarshal(b, &fields)
		if fields["MessageID"] != fmt.Sprintf("mix-%d", i) || fields["Topic"] != "mall_verify_normal" {
			t.Fatal("broker identity must survive valid and malformed envelopes", fields["MessageID"], fields["Topic"])
		}
	}
	if string(ds[1].Raw) != "broken" || ds[1].Receipt == nil {
		t.Fatal("poison raw/opaque receipt lost")
	}
	committed, isolated := false, false
	process := func(d Delivery) error {
		if d.ValidationError != nil && !isolated {
			return errors.New("isolation not committed")
		}
		if d.ValidationError == nil && !committed {
			return errors.New("business not committed")
		}
		return rx.Ack(context.Background(), d)
	}
	if process(ds[0]) == nil || process(ds[1]) == nil {
		t.Fatal("commit required")
	}
	f.mu.Lock()
	before := f.ackCalls
	f.mu.Unlock()
	if before != 0 {
		t.Fatal("ACK before either commit")
	}
	committed = true
	if err := process(ds[0]); err != nil {
		t.Fatal(err)
	}
	if process(ds[1]) == nil {
		t.Fatal("bad item ACK before isolation")
	}
	isolated = true
	if err := process(ds[1]); err != nil {
		t.Fatal(err)
	}
}
func TestFix1IdlePollUsesSumBudget(t *testing.T) {
	rx, _ := fix1Receiver(t, func(_ *v2.ReceiveMessageRequest, s v2.MessagingService_ReceiveMessageServer) error {
		timer := time.NewTimer(5200 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-s.Context().Done():
			return s.Context().Err()
		case <-timer.C:
		}
		return s.Send(&v2.ReceiveMessageResponse{Content: &v2.ReceiveMessageResponse_Status{Status: &v2.Status{Code: v2.Code_MESSAGE_NOT_FOUND}}})
	})
	start := time.Now()
	ds, err := rx.Receive(context.Background(), 1, 10*time.Second)
	if err != nil || len(ds) != 0 {
		t.Fatalf("idle poll after request timeout within sum must succeed empty: %v %d", err, len(ds))
	}
	if time.Since(start) < 5*time.Second {
		t.Fatal("fake poll completed too early")
	}
}
func TestFix1CallerCancellationAndStatusFailure(t *testing.T) {
	t.Run("cancel", func(t *testing.T) {
		started := make(chan struct{})
		rx, _ := fix1Receiver(t, func(_ *v2.ReceiveMessageRequest, s v2.MessagingService_ReceiveMessageServer) error {
			close(started)
			<-s.Context().Done()
			return s.Context().Err()
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() { <-started; cancel() }()
		start := time.Now()
		ds, err := rx.Receive(ctx, 1, 10*time.Second)
		if !errors.Is(err, context.Canceled) || len(ds) != 0 {
			t.Fatalf("caller cancellation not preserved: %v", err)
		}
		if time.Since(start) > time.Second {
			t.Fatal("slow cancellation")
		}
	})
	t.Run("earlierdeadline", func(t *testing.T) {
		rx, _ := fix1Receiver(t, func(_ *v2.ReceiveMessageRequest, s v2.MessagingService_ReceiveMessageServer) error {
			<-s.Context().Done()
			return s.Context().Err()
		})
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		ds, err := rx.Receive(ctx, 1, 10*time.Second)
		if !errors.Is(err, context.DeadlineExceeded) || len(ds) != 0 {
			t.Fatalf("caller deadline not preserved: %v", err)
		}
	})
	t.Run("status", func(t *testing.T) {
		rx, _ := fix1Receiver(t, func(_ *v2.ReceiveMessageRequest, s v2.MessagingService_ReceiveMessageServer) error {
			return s.Send(&v2.ReceiveMessageResponse{Content: &v2.ReceiveMessageResponse_Status{Status: &v2.Status{Code: v2.Code_INTERNAL_SERVER_ERROR}}})
		})
		ds, err := rx.Receive(context.Background(), 1, 10*time.Second)
		if err == nil || len(ds) != 0 {
			t.Fatal("real status failure swallowed")
		}
	})
}

type fix1NilConsumer struct{ views []*rmq.MessageView }

func (f fix1NilConsumer) Receive(context.Context, int32, time.Duration) ([]*rmq.MessageView, error) {
	return f.views, nil
}
func (f fix1NilConsumer) Ack(context.Context, *rmq.MessageView) error {
	return errors.New("not called")
}
func TestFix1NilProtocolViewPreservesAvailableItems(t *testing.T) {
	good, _ := json.Marshal(validEvent())
	rx, _ := fix1Receiver(t, func(r *v2.ReceiveMessageRequest, s v2.MessagingService_ReceiveMessageServer) error {
		handle := "nil-test"
		digest := md5.Sum(good)
		if err := s.Send(&v2.ReceiveMessageResponse{Content: &v2.ReceiveMessageResponse_Status{Status: &v2.Status{Code: v2.Code_OK}}}); err != nil {
			return err
		}
		return s.Send(&v2.ReceiveMessageResponse{Content: &v2.ReceiveMessageResponse_Message{Message: &v2.Message{Topic: r.MessageQueue.Topic, Body: good, SystemProperties: &v2.SystemProperties{MessageId: "nil-test", ReceiptHandle: &handle, BodyEncoding: v2.Encoding_IDENTITY, BodyDigest: &v2.Digest{Type: v2.DigestType_MD5, Checksum: strings.ToUpper(hex.EncodeToString(digest[:]))}}}}})
	})
	original, err := rx.Receive(context.Background(), 1, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// Reuse actual SDK-received view only, not a fabricated MessageView.
	view := original[0].Receipt.(*opaqueReceipt).view
	testReceiver := &receiver{cfg: validConfig(), consume: fix1NilConsumer{views: []*rmq.MessageView{view, nil}}}
	ds, err := testReceiver.Receive(context.Background(), 2, 10*time.Second)
	if err == nil || len(ds) != 1 || ds[0].Receipt == nil || ds[0].ValidationError != nil {
		t.Fatalf("nil view protocol failure must retain usable item: %v len=%d", err, len(ds))
	}
}

func TestFix1TransportFailureIsNotEmpty(t *testing.T) {
	rx, _ := fix1Receiver(t, func(_ *v2.ReceiveMessageRequest, _ v2.MessagingService_ReceiveMessageServer) error {
		return status.Error(codes.Unavailable, "controlled receive failure")
	})
	ds, err := rx.Receive(context.Background(), 1, 10*time.Second)
	if err == nil || len(ds) != 0 {
		t.Fatal("transport failure cannot be successful empty poll")
	}
}

func TestPublicSDKTransportRejectsBadAckAndKeepsDuplicateReceipt(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	f := &fakeProxy{endpoints: &v2.Endpoints{Scheme: v2.AddressScheme_IPv4, Addresses: []*v2.Address{{Host: "127.0.0.1", Port: int32(port)}}}}
	server := grpc.NewServer()
	v2.RegisterMessagingServiceServer(server, f)
	go server.Serve(l)
	defer server.Stop()
	c := validConfig()
	c.Endpoint = l.Addr().String()
	c.Topics = map[string]TopicType{"mall_verify_normal": Normal}
	c.ConsumerGroup = "mall_verify_fake"
	rx, err := NewReceiver(c)
	if err != nil {
		t.Fatal(err)
	}
	defer rx.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	first, err := rx.Receive(ctx, 1, 10*time.Second)
	if err != nil || len(first) != 1 {
		t.Fatalf("receive: %v len=%d", err, len(first))
	}
	for _, resp := range []*v2.AckMessageResponse{{Status: &v2.Status{Code: v2.Code_INTERNAL_SERVER_ERROR}}, {Status: &v2.Status{Code: v2.Code_OK}}, {Status: &v2.Status{Code: v2.Code_OK}, Entries: []*v2.AckMessageResultEntry{{MessageId: "wrong", ReceiptHandle: "r1", Status: &v2.Status{Code: v2.Code_OK}}}}} {
		f.mu.Lock()
		f.response = resp
		f.mu.Unlock()
		if err := rx.Ack(ctx, first[0]); err == nil {
			t.Fatal("SDK nonOK/empty/mismatched ACK recorded confirmed")
		}
	}
	// Transport supplies a fresh opaque receipt on a duplicate business event.
	second, err := rx.Receive(ctx, 1, 10*time.Second)
	if err != nil || len(second) != 1 {
		t.Fatalf("duplicate: %v", err)
	}
	if first[0].Event.EventID != second[0].Event.EventID || first[0].Receipt == second[0].Receipt {
		t.Fatal("duplicate identity/opaque receipt not observable")
	}
	if _, exposed := first[0].Receipt.(*v2.AckMessageEntry); exposed {
		t.Fatal("protocol receipt exposed")
	}
	foreign := &receiver{cfg: c}
	if err := foreign.Ack(ctx, first[0]); err == nil {
		t.Fatal("foreign receipt accepted")
	}
	f.mu.Lock()
	f.response = &v2.AckMessageResponse{Status: &v2.Status{Code: v2.Code_OK}, Entries: []*v2.AckMessageResultEntry{{MessageId: "m1", ReceiptHandle: "r2", Status: &v2.Status{Code: v2.Code_OK}}}}
	f.mu.Unlock()
	if err := rx.Ack(ctx, first[0]); err == nil {
		t.Fatal("stale receipt accepted against fresh reply")
	}
	// Business failure upstream: no Ack call. Only after durable commit is modeled
	// may the caller acknowledge. This is not a substitute for future SQL tests.
	businessCommitted := false
	process := func() error {
		if !businessCommitted {
			return errors.New("transaction rolled back")
		}
		return rx.Ack(ctx, second[0])
	}
	f.mu.Lock()
	before := f.ackCalls
	f.mu.Unlock()
	if process() == nil {
		t.Fatal("failure ignored")
	}
	f.mu.Lock()
	after := f.ackCalls
	f.mu.Unlock()
	if after != before {
		t.Fatal("ACK before business commit")
	}
	businessCommitted = true
	if err := process(); err != nil {
		t.Fatal(err)
	}
}
