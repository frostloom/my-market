package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"google.golang.org/grpc"

	client "github.com/frostloom/my-market/pkg/gatewayclient"
	billingv1 "github.com/frostloom/my-market/pkg/proto/billing/v1"
)

type authStub struct {
	billingv1.UnimplementedBillingServiceServer
	wantHash string
}

func (s *authStub) ValidateAPIKey(_ context.Context, req *billingv1.ValidateAPIKeyRequest) (*billingv1.ValidateAPIKeyResponse, error) {
	return &billingv1.ValidateAPIKeyResponse{Valid: req.ApiKeyHash == s.wantHash, TenantId: 9, ApiKeyId: 3}, nil
}

func billingClient(t *testing.T, stub *authStub) *client.Billing {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	billingv1.RegisterBillingServiceServer(server, stub)
	go server.Serve(listener)
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
	})
	cli, err := client.NewBilling(listener.Addr().String(), "token")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return cli
}

func TestAPIKeyMapsUpstreamOutageTo503(t *testing.T) {
	gin.SetMode(gin.TestMode)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	cli, err := client.NewBilling(addr, "token")
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	router := gin.New()
	router.GET("/test", APIKey(cli), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	req.Header.Set("Authorization", "Bearer sk-any")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503, body=%s", w.Code, w.Body.String())
	}
}

func TestAPIKeyNormalizesLegacyHeaderForUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	key := "sk-legacy"
	sum := sha256.Sum256([]byte(key))
	cli := billingClient(t, &authStub{wantHash: hex.EncodeToString(sum[:])})

	router := gin.New()
	router.POST("/portal/chat", APIKey(cli), func(c *gin.Context) {
		if c.GetHeader("Authorization") != "Bearer "+key {
			t.Errorf("Authorization = %q, want normalized bearer", c.GetHeader("Authorization"))
		}
		c.Status(http.StatusNoContent)
	})
	req := httptest.NewRequest(http.MethodPost, "/portal/chat", strings.NewReader(`{}`))
	req.Header.Set("api-key", key)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", w.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/portal/chat", strings.NewReader(`{}`))
	req.Header.Set("api-key", "sk-wrong")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("invalid key status = %d, want 401", w.Code)
	}
}

func TestPortalAndAdminSessionsMapOutageTo503(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer upstream.Close()

	router := gin.New()
	router.GET("/portal/test", PortalSession(upstream.URL, nil, ""), func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})
	router.GET("/admin/test", AdminSession(upstream.URL, "", "", slog.Default()), func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})

	req := httptest.NewRequest(http.MethodGet, "/portal/test", nil)
	req.AddCookie(&http.Cookie{Name: "agw_user", Value: "session"})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("portal outage status = %d, want 503", w.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/admin/test", nil)
	req.AddCookie(&http.Cookie{Name: "agw_admin", Value: "session"})
	w = httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("admin outage status = %d, want 503, body=%s", w.Code, w.Body.String())
	}
}
