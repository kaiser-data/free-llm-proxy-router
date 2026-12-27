package proxy

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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

// While a pinned model rests, each request says so in one line, next to its
// own. The start of the cooldown is already in the log, and an agent repeats
// the request for every message, often onto an SD card.
func TestRequestLog_RestingPinnedModelIsOneLine(t *testing.T) {
	for _, tc := range []struct {
		name string
		rest []string // cooldown keys
	}{
		{"model", []string{"alpha/m"}},
		{"provider", []string{"alpha"}},
		{"every key", []string{"alpha/m#1", "alpha/m#2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FLPR_TEST_REST_KEY", "k1")
			t.Setenv("FLPR_TEST_REST_KEY_2", "k2")
			alpha, beta := httptest.NewServer(answers("alpha")), httptest.NewServer(answers("beta"))
			defer alpha.Close()
			defer beta.Close()
			s := failoverProxy(t, alpha.URL, beta.URL, 5*time.Second, 0)
			s.config().Providers[0].APIKeyEnv = "FLPR_TEST_REST_KEY"
			for _, key := range tc.rest {
				s.rateLimiter.SetCooldown(key, time.Now().Add(time.Hour))
			}

			logs := captureLog(t)
			if rec := postLogged(s, pinnedAlpha); rec.Header().Get("X-Used-Model") != "beta" {
				t.Fatalf("status %d, headers %v, want an answer from beta", rec.Code, rec.Header())
			}
			lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
			if len(lines) != 2 || !strings.Contains(lines[0], `"alpha/m" is resting`) || !strings.HasSuffix(lines[1], `model="beta"`) {
				t.Errorf("want one line on the resting model and the request's own, got %d:\n%s", len(lines), logs)
			}
		})
	}
}

// A pinned model that was asked and failed is still reported as failed, and
// the log says how long it rests.
func TestRequestLog_FailedPinnedModel(t *testing.T) {
	alpha := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer alpha.Close()
	beta := httptest.NewServer(answers("beta"))
	defer beta.Close()
	s := failoverProxy(t, alpha.URL, beta.URL, 5*time.Second, 0)

	logs := captureLog(t)
	postLogged(s, pinnedAlpha)
	for _, want := range []string{"alpha/m rate limited — cooldown 1m", `all providers failed for "alpha/m"`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %q:\n%s", want, logs)
		}
	}
}
