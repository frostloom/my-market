package mallmq

import (
	"context"
	"errors"
	v2 "github.com/apache/rocketmq-clients/golang/v5/protocol/v2"
	"google.golang.org/grpc"
	"sync/atomic"
)

const ackMethod = "/apache.rocketmq.v2.MessagingService/AckMessage"

type ackProofKey struct{}
type ackProof struct {
	id, handle string
	validated  atomic.Bool
}

// v5.5.1 AckMessageActivity sets INTERNAL_SERVER_ERROR for empty results.
// We fail closed even if a peer mistakenly marks an empty reply OK.
func validateAck(req *v2.AckMessageRequest, res *v2.AckMessageResponse) error {
	if req == nil || res == nil || res.Status == nil || res.Status.Code != v2.Code_OK || len(req.Entries) == 0 || len(res.Entries) != len(req.Entries) {
		return errors.New("mallmq: ACK missing or non-OK result")
	}
	type identity struct{ id, handle string }
	want := make(map[identity]bool, len(req.Entries))
	for _, e := range req.Entries {
		if e == nil || e.MessageId == "" || e.ReceiptHandle == "" {
			return errors.New("mallmq: ACK invalid request identity")
		}
		k := identity{e.MessageId, e.ReceiptHandle}
		if want[k] {
			return errors.New("mallmq: ACK duplicate request identity")
		}
		want[k] = true
	}
	for _, e := range res.Entries {
		if e == nil || e.Status == nil || e.Status.Code != v2.Code_OK {
			return errors.New("mallmq: ACK rejected entry")
		}
		k := identity{e.MessageId, e.ReceiptHandle}
		if !want[k] {
			return errors.New("mallmq: ACK mismatched result identity")
		}
		delete(want, k)
	}
	if len(want) != 0 {
		return errors.New("mallmq: ACK incomplete result")
	}
	return nil
}
func ackInterceptor(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	if err := invoke(ctx, method, req, reply, cc, opts...); err != nil {
		return err
	}
	if method != ackMethod {
		return nil
	}
	r, ok := req.(*v2.AckMessageRequest)
	if !ok {
		return errors.New("mallmq: ACK unexpected request type")
	}
	s, ok := reply.(*v2.AckMessageResponse)
	if !ok {
		return errors.New("mallmq: ACK unexpected response type")
	}
	if err := validateAck(r, s); err != nil {
		return err
	}
	if proof, ok := ctx.Value(ackProofKey{}).(*ackProof); ok {
		if len(r.Entries) != 1 || r.Entries[0].MessageId != proof.id || r.Entries[0].ReceiptHandle != proof.handle {
			return errors.New("mallmq: ACK differs from delivery receipt")
		}
		proof.validated.Store(true)
	}
	return nil
}
