package mallmq

import (
	"context"
	v2 "github.com/apache/rocketmq-clients/golang/v5/protocol/v2"
	"google.golang.org/grpc"
	"testing"
)

func okAck() *v2.AckMessageResponse {
	return &v2.AckMessageResponse{Status: &v2.Status{Code: v2.Code_OK}, Entries: []*v2.AckMessageResultEntry{{MessageId: "m1", ReceiptHandle: "r1", Status: &v2.Status{Code: v2.Code_OK}}}}
}
func ackReq() *v2.AckMessageRequest {
	return &v2.AckMessageRequest{Entries: []*v2.AckMessageEntry{{MessageId: "m1", ReceiptHandle: "r1"}}}
}
func TestAckRejectsNonOKEmptyAndMismatchedResult(t *testing.T) {
	tests := []struct {
		name   string
		change func(*v2.AckMessageResponse)
	}{
		{"top-reject", func(r *v2.AckMessageResponse) { r.Status.Code = v2.Code_INTERNAL_SERVER_ERROR }}, {"empty", func(r *v2.AckMessageResponse) { r.Entries = nil }}, {"id", func(r *v2.AckMessageResponse) { r.Entries[0].MessageId = "other" }}, {"receipt", func(r *v2.AckMessageResponse) { r.Entries[0].ReceiptHandle = "other" }}, {"entry-reject", func(r *v2.AckMessageResponse) { r.Entries[0].Status.Code = v2.Code_INTERNAL_SERVER_ERROR }}, {"nil-status", func(r *v2.AckMessageResponse) { r.Status = nil }}, {"nil-entry", func(r *v2.AckMessageResponse) { r.Entries[0] = nil }}, {"duplicate", func(r *v2.AckMessageResponse) { r.Entries = append(r.Entries, r.Entries[0]) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := okAck()
			tt.change(r)
			confirmed := false
			invoke := func(_ context.Context, _ string, _, reply any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
				dst := reply.(*v2.AckMessageResponse)
				dst.Status = r.Status
				dst.Entries = r.Entries
				return nil
			}
			err := ackInterceptor(context.Background(), "/apache.rocketmq.v2.MessagingService/AckMessage", ackReq(), new(v2.AckMessageResponse), nil, invoke)
			if err == nil {
				confirmed = true
			}
			if confirmed {
				t.Fatal("rejected ACK recorded confirmed")
			}
		})
	}
	if err := validateAck(ackReq(), okAck()); err != nil {
		t.Fatal(err)
	}
}
