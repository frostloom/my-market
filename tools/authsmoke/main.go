// authsmoke is a manual check that the gRPC server interceptor rejects calls
// that do not carry a verified service token, and admits one that does.
//
// It is not a test: it needs a running realm and a real signed token, so it
// runs as two commands. `authsmoke serve` starts a minimal GoodsService behind
// the interceptor; `authsmoke call` makes the five calls the plan's Step 5
// names and prints each result.
//
//	go run ./tools/authsmoke serve :19111 http://127.0.0.1:8080/realms/my-market my-market-api
//	go run ./tools/authsmoke call 127.0.0.1:19111 "$TOKEN"
package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/frostloom/my-market/libs/go/authcontext"
	"github.com/frostloom/my-market/services/mall-gen/mallv1"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: authsmoke serve|call ...")
	}
	switch os.Args[1] {
	case "serve":
		serve(os.Args[2], os.Args[3], os.Args[4])
	case "call":
		call(os.Args[2], os.Args[3])
	default:
		log.Fatalf("unknown subcommand %q", os.Args[1])
	}
}

type smokeServer struct {
	mallv1.UnimplementedGoodsServiceServer
}

func (smokeServer) ListCategories(ctx context.Context, _ *emptypb.Empty) (*mallv1.ListCategoriesReply, error) {
	principal, _ := authcontext.PrincipalFrom(ctx)
	log.Printf("handler reached: subject=%q service=%q roles=%v",
		principal.SubjectID, principal.ServiceSubjectID, principal.PlatformRoles)
	return &mallv1.ListCategoriesReply{}, nil
}

func serve(addr, issuer, audience string) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	cfg := authcontext.Config{
		Verifier: authcontext.NewVerifier(issuer, audience,
			authcontext.NewJWKS(issuer+"/protocol/openid-connect/certs")),
		Anonymous: map[string]bool{"/grpc.health.v1.Health/Check": true},
	}
	gs := grpc.NewServer(grpc.UnaryInterceptor(authcontext.UnaryServerInterceptor(cfg)))
	mallv1.RegisterGoodsServiceServer(gs, smokeServer{})
	healthpb.RegisterHealthServer(gs, health.NewServer())

	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
		<-sig
		gs.GracefulStop()
	}()
	fmt.Println("listening on", addr)
	if err := gs.Serve(ln); err != nil {
		log.Fatal(err)
	}
}

func call(addr, validToken string) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	client := mallv1.NewGoodsServiceClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	forged := "eyJhbGciOiJSUzI1NiIsImtpZCI6ImZha2UifQ.eyJzdWIiOiJhdHRhY2tlciJ9.c2ln"
	cases := []struct {
		name string
		ctx  context.Context
	}{
		{"no token", ctx},
		{"forged token", metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+forged)},
		{"two identities", metadata.AppendToOutgoingContext(ctx,
			"authorization", "Bearer "+validToken, "authorization", "Bearer "+forged)},
		{"valid service token", metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+validToken)},
	}
	for _, c := range cases {
		_, err := client.ListCategories(c.ctx, &emptypb.Empty{})
		fmt.Printf("%-22s code=%v\n", c.name, status.Code(err))
	}

	// Health must stay anonymous: it is the one method a probe calls when the
	// identity provider is down.
	_, err = healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
	if err != nil {
		fmt.Printf("%-22s code=%v\n", "health (anonymous)", status.Code(err))
	} else {
		fmt.Printf("%-22s code=%v\n", "health (anonymous)", codes.OK)
	}
}
