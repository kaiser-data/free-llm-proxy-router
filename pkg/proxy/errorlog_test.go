package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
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
	l.record("p", "m", nil, 0, nil, errors.New("x"), "r") // nil-safe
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

	l.record("groq", "gpt-oss-20b", nil, 0, &Response{StatusCode: 400, Body: []byte("{\"error\":\n  \"bad\"}")}, nil, "bad request")
	l.record("llm7", "m", nil, 0, nil, errors.New("dial tcp: timeout"), "network error")
	l.record("zai", "glm", nil, 0, &Response{StatusCode: 429, Body: []byte(strings.Repeat("x", 2000))}, nil, "rate limited")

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
	l.record("p", "m", nil, 0, &Response{StatusCode: 500}, nil, "server error")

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

// Every line says how long the prompt was and whether the request had tools, so
// a real context limit and a model without tool support stand out among the
// other errors. False and 0 are written out: older lines have neither field.
func TestErrorLog_SaysPromptSizeAndTools(t *testing.T) {
	const tools = `"tools":[{"type":"function","function":{"name":"f"}}],`
	prompt := strings.Repeat("abcd", 100) // about 100 tokens
	cases := []struct {
		name, model, tools, prompt string
		offline                    bool
		want                       string
	}{
		{"with tools", "auto", tools, prompt, false, `"est_prompt_tokens":100,"had_tools":true`},
		{"without tools", "auto", "", prompt, false, `"est_prompt_tokens":100,"had_tools":false`},
		{"empty tools list", "auto", `"tools":[],`, prompt, false, `"est_prompt_tokens":100,"had_tools":false`},
		{"very short prompt", "auto", "", "hi", false, `"est_prompt_tokens":0,"had_tools":false`},
		{"pinned model", "m", tools, prompt, false, `"est_prompt_tokens":100,"had_tools":true`},
		{"no answer", "auto", tools, prompt, true, `"est_prompt_tokens":100,"had_tools":true`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, `{"error":{"message":"no"}}`, http.StatusBadRequest)
			}))
			defer up.Close()
			if c.offline {
				up.Close()
			}
			errFile := filepath.Join(t.TempDir(), "errors.jsonl")
			captureLog(t)
			post(singleProviderServer(up.URL, func(cfg *config.Config) { cfg.Proxy.ErrorLog = errFile }),
				`{"model":"`+c.model+`",`+c.tools+`"messages":[{"role":"user","content":"`+c.prompt+`"}]}`)

			b, _ := os.ReadFile(errFile)
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			for _, line := range lines {
				if !strings.Contains(line, c.want) {
					t.Errorf("line misses %s:\n%s", c.want, line)
				}
			}
		})
	}
}

// A provider that rejects a request may quote it in the error text. That text
// must not reach the normal log; other errors still say what went wrong.
func TestLog_LeavesOutTextOfRejectedRequests(t *testing.T) {
	cases := []struct {
		name   string
		status int
		text   string
		logged bool
	}{
		{"400", 400, "invalid message: SECRET", false},
		{"400 prompt too long", 400, "maximum context length is 10 tokens: SECRET", false},
		{"400 that names the model", 400, "unknown model in SECRET", false},
		{"413", 413, "too large: SECRET", false},
		{"422", 422, "cannot parse SECRET", false},
		{"403 moderation", 403, "input was flagged: SECRET", false},
		{"404", 404, "no endpoints for SECRET", true},
		{"500", 500, "upstream SECRET broke", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(c.status)
				io.WriteString(w, `{"error":{"message":"`+c.text+`"}}`)
			}))
			defer up.Close()
			errFile := filepath.Join(t.TempDir(), "errors.jsonl")
			logs := captureLog(t)
			post(singleProviderServer(up.URL, func(cfg *config.Config) { cfg.Proxy.ErrorLog = errFile }), `{"model":"auto","messages":[{"role":"user","content":"hi"}]}`)

			if got := strings.Contains(logs.String(), "SECRET"); got != c.logged {
				t.Errorf("error text in the normal log = %v, want %v:\n%s", got, c.logged, logs)
			}
			if !strings.Contains(logs.String(), strconv.Itoa(c.status)) && !c.logged {
				t.Errorf("the normal log does not name the status %d:\n%s", c.status, logs)
			}
			if b, _ := os.ReadFile(errFile); !strings.Contains(string(b), "SECRET") {
				t.Errorf("proxy.error_log misses the error text: %s", b)
			}
		})
	}
}
