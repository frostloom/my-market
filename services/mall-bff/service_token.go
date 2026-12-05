// service_token.go：BFF 调下游 gRPC 时出示的服务身份。
//
// 实现在 libs/go/servicecall —— mall-bff、mall-order worker、mall-seckill
// consumer 与 seckillctl 四个调用方共用同一份 client-credentials 缓存与
// interceptor。这个文件只保留 BFF 自己的接线，避免第二份实现漂移。
package main

import (
	"context"

	"github.com/frostloom/my-market/libs/go/servicecall"
	"google.golang.org/grpc"
)

// serviceTokenSource is the shared client-credentials source.
type serviceTokenSource = servicecall.Source

// serviceTokenSourceFromEnv builds a source from MARKET_OIDC_ISSUER,
// MARKET_SERVICE_CLIENT_ID and MARKET_SERVICE_CLIENT_SECRET.
func serviceTokenSourceFromEnv(get func(string) string) (*serviceTokenSource, error) {
	return servicecall.FromEnv(get)
}

// serviceAuthUnaryClient attaches the service token to every outbound call.
func serviceAuthUnaryClient(token func(context.Context) (string, error)) grpc.UnaryClientInterceptor {
	return (&tokenFuncSource{token: token}).UnaryClientInterceptor()
}

// tokenFuncSource adapts a token function to the shared interceptor's shape,
// for callers (and tests) that already have one.
type tokenFuncSource struct {
	token func(context.Context) (string, error)
}

func (s *tokenFuncSource) UnaryClientInterceptor() grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn,
		invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		token, err := s.token(ctx)
		if err != nil {
			return err
		}
		return servicecall.InterceptorWithToken(token)(ctx, method, req, reply, cc, invoker, opts...)
	}
}
