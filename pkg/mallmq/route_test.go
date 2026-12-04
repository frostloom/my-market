package mallmq

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	v2 "github.com/apache/rocketmq-clients/golang/v5/protocol/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"net"
	"strings"
	"testing"
	"time"
)

type routeProxy struct {
	v2.UnimplementedMessagingServiceServer
	response *v2.QueryRouteResponse
	requests int
	md       metadata.MD
	req      *v2.QueryRouteRequest
}

func (f *routeProxy) QueryRoute(ctx context.Context, r *v2.QueryRouteRequest) (*v2.QueryRouteResponse, error) {
	f.requests++
	f.md, _ = metadata.FromIncomingContext(ctx)
	f.req = r
	return f.response, nil
}
func TestTask3SignedReadOnlyRoute(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &routeProxy{}
	srv := grpc.NewServer()
	v2.RegisterMessagingServiceServer(srv, f)
	go srv.Serve(l)
	defer srv.Stop()
	c := validConfig()
	c.Endpoint = l.Addr().String()
	c.AccessKey = "route-test-ak"
	c.SecretKey = "route-test-sk"
	c.Topics = map[string]TopicType{"mall_seckill_orders_v2": Normal}
	queue := func() *v2.MessageQueue {
		return &v2.MessageQueue{Topic: &v2.Resource{Name: "mall_seckill_orders_v2"}, Permission: v2.Permission_READ_WRITE, AcceptMessageTypes: []v2.MessageType{v2.MessageType_NORMAL}}
	}
	good := func() *v2.QueryRouteResponse {
		return &v2.QueryRouteResponse{Status: &v2.Status{Code: v2.Code_OK}, MessageQueues: []*v2.MessageQueue{queue()}}
	}
	f.response = good()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := QueryRoute(ctx, c, "mall_seckill_orders_v2"); err != nil {
		t.Fatal("public read-only route not ready", err)
	}
	if f.requests != 1 || f.req.GetTopic().GetName() != "mall_seckill_orders_v2" || len(f.req.GetEndpoints().GetAddresses()) != 1 {
		t.Fatal("route must be explicit one bounded RPC")
	}
	date := f.md.Get("x-mq-date-time")
	auth := f.md.Get("authorization")
	if len(date) != 1 || len(auth) != 1 {
		t.Fatal("route omitted SDK signing metadata")
	}
	mac := hmac.New(sha1.New, []byte(c.SecretKey))
	mac.Write([]byte(date[0]))
	if !strings.Contains(auth[0], fmt.Sprintf("Signature=%s", hex.EncodeToString(mac.Sum(nil)))) {
		t.Fatal("route did not use public SDK signature")
	}
	for _, mutate := range []func(*v2.QueryRouteResponse){
		func(r *v2.QueryRouteResponse) { r.Status = nil }, func(r *v2.QueryRouteResponse) { r.Status.Code = v2.Code_FORBIDDEN }, func(r *v2.QueryRouteResponse) { r.MessageQueues = nil }, func(r *v2.QueryRouteResponse) { r.MessageQueues[0].Topic.Name = "foreign" }, func(r *v2.QueryRouteResponse) { r.MessageQueues[0].Permission = v2.Permission_READ }, func(r *v2.QueryRouteResponse) {
			r.MessageQueues[0].AcceptMessageTypes = []v2.MessageType{v2.MessageType_DELAY}
		},
	} {
		f.response = good()
		mutate(f.response)
		if err := QueryRoute(ctx, c, "mall_seckill_orders_v2"); err == nil {
			t.Fatal("invalid route accepted")
		}
	}
	before := f.requests
	if err := QueryRoute(ctx, c, "foreign"); err == nil || f.requests != before {
		t.Fatal("unconfigured topic must reject before RPC")
	}
}
