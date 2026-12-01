package proxy

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const sseThink = `data: {"model":"m","choices":[{"delta":{"reasoning_content":"hmm"}}]}` + "\n\n"

// stallAfterRole sends headers and the role chunk, then nothing.
func stallAfterRole(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	w.Header().Set("Content-Type", "text/event-stream")
	io.WriteString(w, sseRole)
	w.(http.Flusher).Flush()
	<-r.Context().Done()
}

func firstTokenRun(t *testing.T, alphaH http.HandlerFunc, timeout, firstToken time.Duration, body string) (rec *httptest.ResponseRecorder, alphaHits int64, logs string, took time.Duration) {
	t.Helper()
	var hits atomic.Int64
	alpha := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		alphaH(w, r)
	}))
	defer alpha.Close()
	beta := httptest.NewServer(healthyUpstream(0))
	defer beta.Close()

	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)

	s := failoverProxy(t, alpha.URL, beta.URL, timeout, firstToken)
	rec = httptest.NewRecorder()
	start := time.Now()
	s.handleChatCompletions(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)))
	return rec, hits.Load(), buf.String(), time.Since(start)
}

// A provider that sends its role chunk and then stalls is abandoned after
// first_token_timeout, not after its much longer provider timeout.
func TestFirstTokenTimeout_StallFallsBackEarly(t *testing.T) {
	rec, hits, logs, took := firstTokenRun(t, stallAfterRole, 5*time.Second, 150*time.Millisecond, streamBody)
	if hits != 1 {
		t.Fatalf("alpha hits = %d, want 1 (alpha must be tried first)", hits)
	}
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"hello"`) {
		t.Fatalf("want beta's answer, got %d %q", rec.Code, rec.Body.String())
	}
	if took > 2*time.Second {
		t.Fatalf("took %s: the provider timeout (5s) bounded the stall, not first_token_timeout", took)
	}
	if !strings.Contains(logs, "no first token within 150ms") {
		t.Fatalf("log does not name the first-token timeout:\n%s", logs)
	}
}

// Without first_token_timeout the stall still costs the provider timeout.
func TestFirstTokenTimeout_OffKeepsProviderTimeout(t *testing.T) {
	_, _, logs, took := firstTokenRun(t, stallAfterRole, 400*time.Millisecond, 0, streamBody)
	if took < 400*time.Millisecond {
		t.Fatalf("took %s, want at least the 400ms provider timeout", took)
	}
	if !strings.Contains(logs, "provider timeout 400ms") {
		t.Fatalf("log does not name the provider timeout:\n%s", logs)
	}
}

// A reasoning model that keeps thinking is not a stall: each reasoning chunk
// restarts the timer, so its answer still arrives even though the first
// content comes long after first_token_timeout.
func TestFirstTokenTimeout_ReasoningKeepsAlive(t *testing.T) {
	thinker := func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, sseRole)
		w.(http.Flusher).Flush()
		for range 8 { // 8 × 50ms = 400ms of thinking, ft = 150ms
			time.Sleep(50 * time.Millisecond)
			io.WriteString(w, sseThink)
			w.(http.Flusher).Flush()
		}
		io.WriteString(w, sseHello+sseWorld+sseDone)
	}
	rec, hits, _, _ := firstTokenRun(t, thinker, 5*time.Second, 150*time.Millisecond, streamBody)
	if hits != 1 || rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "hmm") {
		t.Fatalf("want alpha's streamed answer incl. its reasoning, got hits=%d %d %q", hits, rec.Code, rec.Body.String())
	}
}

// A buffered request cannot see a first token, so the timer does not apply.
func TestFirstTokenTimeout_BufferedUnaffected(t *testing.T) {
	slow := func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		time.Sleep(400 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"m","choices":[{"message":{"role":"assistant","content":"slow but fine"},"finish_reason":"stop"}]}`)
	}
	rec, hits, _, _ := firstTokenRun(t, slow, 5*time.Second, 100*time.Millisecond,
		`{"model":"auto","messages":[{"role":"user","content":"hi"}]}`)
	if hits != 1 || rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "slow but fine") {
		t.Fatalf("want alpha's buffered answer, got hits=%d %d %q", hits, rec.Code, rec.Body.String())
	}
}
