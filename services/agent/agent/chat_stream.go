package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
)

// deltaEmitter receives model answer fragments during a streaming turn.
type deltaEmitter func(string) error

type deltaEmitterKey struct{}

func withDeltaEmitter(ctx context.Context, emit deltaEmitter) context.Context {
	return context.WithValue(ctx, deltaEmitterKey{}, emit)
}

func deltaEmitterFrom(ctx context.Context) deltaEmitter {
	emit, _ := ctx.Value(deltaEmitterKey{}).(deltaEmitter)
	return emit
}

// chatModel uses provider streaming when the request is an SSE turn and the
// client supports it; scripted clients emit their full answer as one delta.
func (h *Handler) chatModel(ctx context.Context, messages []Message, tools []Tool) (*Message, error) {
	emit := deltaEmitterFrom(ctx)
	if emit == nil {
		return h.llm.Chat(ctx, messages, tools)
	}
	if streamer, ok := h.llm.(llmStreamChat); ok {
		return streamer.ChatStream(ctx, messages, tools, emit)
	}
	msg, err := h.llm.Chat(ctx, messages, tools)
	if err != nil {
		return nil, err
	}
	if len(msg.ToolCalls) == 0 && msg.Content != "" {
		if emitErr := emit(msg.Content); emitErr != nil {
			return nil, emitErr
		}
	}
	return msg, nil
}

var (
	browserCitationCompletePattern = regexp.MustCompile(`\s*[\[【]KB-\d+(?::\d+)?[\]】]`)
	browserCitationPrefixPattern   = regexp.MustCompile(`^[\[【](K(B(-\d*(:\d*)?)?)?)?[\]】]?$`)
)

// citationStreamFilter removes knowledge-base citation markers from browser
// deltas while holding back a trailing fragment that could become a citation
// once the next token arrives.
type citationStreamFilter struct {
	enabled bool
	buf     string
}

func (f *citationStreamFilter) Push(delta string) string {
	if !f.enabled {
		return delta
	}
	f.buf += delta
	f.buf = browserCitationCompletePattern.ReplaceAllString(f.buf, "")
	cut := len(f.buf)
	for i := 0; i < len(f.buf); i++ {
		if f.buf[i] != '[' && !strings.HasPrefix(f.buf[i:], "【") {
			continue
		}
		if browserCitationPrefixPattern.MatchString(f.buf[i:]) {
			cut = i
			break
		}
	}
	if cut == len(f.buf) {
		// Hold trailing whitespace so a citation marker split into the next
		// chunk still takes its leading space with it.
		for cut > 0 && isStreamSpace(f.buf[cut-1]) {
			cut--
		}
	}
	if cut < len(f.buf) && (f.buf[cut] == '[' || strings.HasPrefix(f.buf[cut:], "【")) {
		for cut > 0 && isStreamSpace(f.buf[cut-1]) {
			cut--
		}
	}
	out := f.buf[:cut]
	f.buf = f.buf[cut:]
	return out
}

func isStreamSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func (f *citationStreamFilter) Flush() string {
	if !f.enabled {
		out := f.buf
		f.buf = ""
		return out
	}
	out := browserCitationCompletePattern.ReplaceAllString(f.buf, "")
	f.buf = ""
	return out
}

type sseWriter struct {
	w http.ResponseWriter
}

func newSSEWriter(w http.ResponseWriter) *sseWriter { return &sseWriter{w: w} }

func (s *sseWriter) start() error {
	h := s.w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	s.w.WriteHeader(http.StatusOK)
	return http.NewResponseController(s.w).Flush()
}

func (s *sseWriter) event(name string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := s.w.Write([]byte("event: " + name + "\ndata: " + string(raw) + "\n\n")); err != nil {
		return err
	}
	return http.NewResponseController(s.w).Flush()
}

func acceptsEventStream(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream")
}
