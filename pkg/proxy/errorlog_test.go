package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readErrorLog(t *testing.T, path string) []errorRecord {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var recs []errorRecord
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r errorRecord
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("bad line %q: %v", sc.Text(), err)
		}
		recs = append(recs, r)
	}
	return recs
}

func TestErrorLog_OffWhenPathEmpty(t *testing.T) {
	l, err := openErrorLog("")
	if l != nil || err != nil {
		t.Fatalf("want nil log, got %v %v", l, err)
	}
	l.record("p", "m", nil, errors.New("x"), "r") // nil-safe
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestErrorLog_RecordsStatusAndTruncatedMessage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "errors.jsonl")
	l, err := openErrorLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	l.record("groq", "gpt-oss-20b", &Response{StatusCode: 400, Body: []byte("{\"error\":\n  \"bad\"}")}, nil, "bad request")
	l.record("llm7", "m", nil, errors.New("dial tcp: timeout"), "network error")
	l.record("zai", "glm", &Response{StatusCode: 429, Body: []byte(strings.Repeat("x", 2000))}, nil, "rate limited")

	recs := readErrorLog(t, path)
	if len(recs) != 3 {
		t.Fatalf("want 3 lines, got %d", len(recs))
	}
	if r := recs[0]; r.Provider != "groq" || r.Model != "gpt-oss-20b" || r.Status != 400 || r.Message != `{"error": "bad"}` || r.Time == "" {
		t.Errorf("line 1: %+v", r)
	}
	if r := recs[1]; r.Status != 0 || r.Message != "dial tcp: timeout" {
		t.Errorf("line 2: %+v", r)
	}
	if n := len(recs[2].Message); n > errorLogMessageMax+len("…") {
		t.Errorf("message not truncated: %d bytes", n)
	}
}

func TestErrorLog_RotatesAtCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "errors.jsonl")
	if err := os.WriteFile(path, make([]byte, errorLogMaxBytes-10), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := openErrorLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.record("p", "m", &Response{StatusCode: 500}, nil, "server error")

	if st, err := os.Stat(path + ".1"); err != nil || st.Size() != errorLogMaxBytes-10 {
		t.Fatalf("old file not moved to .1: %v", err)
	}
	if recs := readErrorLog(t, path); len(recs) != 1 {
		t.Fatalf("want 1 line in the new file, got %d", len(recs))
	}
}

// Every failed upstream call in the chain lands in the log; a success does not.
func TestFallbackChain_WritesErrorLog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"'reasoning_content' is not supported"}}`, http.StatusBadRequest)
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "errors.jsonl")
	l, err := openErrorLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	fc, _, _ := newTestChain(srv.URL, "testprovider", "m")
	fc.ErrorLog = l
	fc.Execute(context.Background(), hiReq())

	recs := readErrorLog(t, path)
	if len(recs) != 1 {
		t.Fatalf("want 1 line, got %d", len(recs))
	}
	if r := recs[0]; r.Provider != "testprovider" || r.Model != "m" || r.Status != 400 ||
		!strings.Contains(r.Message, "reasoning_content") || r.Reason == "" {
		t.Errorf("got %+v", r)
	}
}
