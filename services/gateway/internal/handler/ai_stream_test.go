package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/frostloom/my-market/libs/go/authcontext"
)

func TestAIChatProxyStreamsSSE(t *testing.T) {
	const sse = "event: meta\ndata: {\"session_id\":\"sid_1\"}\n\nevent: delta\ndata: {\"delta\":\"你好\"}\n\nevent: done\ndata: {\"reply\":\"你好\"}\n\n"
	var accept string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accept = r.Header.Get("Accept")
		raw, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(raw), `"stream":true`) {
			t.Errorf("upstream body = %s, want stream=true", raw)
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(sse))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
	}))
	defer upstream.Close()

	router := newAITestRouter(&authcontext.Principal{SubjectID: "buyer-1"}, "http://billing.invalid", upstream.URL)
	req := httptest.NewRequest(http.MethodPost, "/api/ai/assistant/chat", strings.NewReader(`{"message":"你好","stream":true}`))
	req.Header.Set("Authorization", "Bearer eyJhbGciOiJSUzI1NiJ9.payload.sig")
	req.Header.Set("Accept", "text/event-stream")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if accept != "text/event-stream" {
		t.Fatalf("upstream Accept = %q", accept)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q", ct)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	if w.Body.String() != sse {
		t.Fatalf("body = %q, want %q", w.Body.String(), sse)
	}
}
