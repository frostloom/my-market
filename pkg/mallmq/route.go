package mallmq

import (
	"context"
	"errors"
	rmq "github.com/apache/rocketmq-clients/golang/v5"
	v2 "github.com/apache/rocketmq-clients/golang/v5/protocol/v2"
	"net"
	"strconv"
)

// QueryRoute checks a declared writable topic/type without sending any messages.
// Both signing and RPC construction use public SDK APIs and the identical
// immutable process factory used by Publisher/Receiver. No SDK Ping/private API.
func QueryRoute(ctx context.Context, c Config, topic string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.Validate(); err != nil {
		return err
	}
	c = c.snapshot()
	kind, ok := c.Topics[topic]
	if !ok {
		return errors.New("mallmq: route topic not configured")
	}
	if err := initTransport(c); err != nil {
		return err
	}
	signer, err := clientFactory(c)(sdkConfig(c))
	if err != nil {
		return err
	}
	// NewClient without Start is a signer only: no background client manager.
	rpc, err := rmq.NewRpcClient(c.Endpoint)
	if err != nil {
		return err
	}
	defer rpc.GracefulStop()
	host, port, _ := net.SplitHostPort(c.Endpoint)
	n, _ := strconv.Atoi(port)
	scheme := v2.AddressScheme_DOMAIN_NAME
	if ip := net.ParseIP(host); ip != nil {
		scheme = v2.AddressScheme_IPv6
		if ip.To4() != nil {
			scheme = v2.AddressScheme_IPv4
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, c.RequestTimeout)
	defer cancel()
	response, err := rpc.QueryRoute(signer.Sign(callCtx), &v2.QueryRouteRequest{Topic: &v2.Resource{Name: topic}, Endpoints: &v2.Endpoints{Scheme: scheme, Addresses: []*v2.Address{{Host: host, Port: int32(n)}}}})
	if err != nil {
		return err
	}
	if response == nil || response.Status == nil || response.Status.Code != v2.Code_OK {
		return errors.New("mallmq: route status not OK")
	}
	required := v2.MessageType_NORMAL
	if kind == Delay {
		required = v2.MessageType_DELAY
	}
	for _, queue := range response.MessageQueues {
		if queue == nil || queue.Topic == nil || queue.Topic.Name != topic || queue.Topic.ResourceNamespace != "" || (queue.Permission != v2.Permission_WRITE && queue.Permission != v2.Permission_READ_WRITE) {
			continue
		}
		for _, typ := range queue.AcceptMessageTypes {
			if typ == required {
				return nil
			}
		}
	}
	return errors.New("mallmq: route has no explicit writable queue of configured type")
}
