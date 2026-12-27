package proxy

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// captureLog collects the log output of one test, without timestamps.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	return &buf
}

// postLogged sends one chat request through the request log, as Start wires it.
func postLogged(s *Server, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h := loggingMiddleware(http.HandlerFunc(s.handleChatCompletions))
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)))
	return rec
}

// The request line names the model that answered, on every route: with
// "auto" or after a fallback nothing else in the log tells.
func TestRequestLog_NamesTheModelThatAnswered(t *testing.T) {
	const q = `"messages":[{"role":"user","content":"hi"}]}`
	for _, tc := range []struct{ name, body string }{
		{"auto", `{"model":"auto",` + q},
		{"auto, stream", `{"model":"auto","stream":true,` + q},
		{"pinned", `{"model":"alpha/m",` + q},
		{"pinned, stream", `{"model":"alpha/m","stream":true,` + q},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, `{"model":"answering-model","choices":[{"message":{"content":"secret answer"},"finish_reason":"stop"}]}`)
			}))
			defer upstream.Close()
			s := singleProviderServer(upstream.URL, nil)
			logs := captureLog(t)
			rec := postLogged(s, tc.body)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			if got := rec.Header().Get("X-Used-Model"); got != "answering-model" {
				t.Errorf("X-Used-Model = %q, want answering-model", got)
			}
			if got := logs.String(); !strings.HasSuffix(got, ` model="answering-model"`+"\n") || strings.Contains(got, "secret") {
				t.Errorf("log = %q, want it to name answering-model and no content", got)
			}
		})
	}
}
