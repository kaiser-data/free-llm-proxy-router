package proxy

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// A path with an encoded line break must stay on its own log line, or a
// client could add lines that look like the proxy's.
func TestRequestLog_PathCannotStartALine(t *testing.T) {
	logs := captureLog(t)
	h := loggingMiddleware(http.NotFoundHandler())
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet,
		"/v1/x%0A2026/12/29%2010:00:01%20POST%20/v1/chat/completions%20200%201ms", nil))

	got := logs.String()
	if strings.Count(got, "\n") != 1 {
		t.Errorf("log has %d lines, want 1: %q", strings.Count(got, "\n"), got)
	}
	if !strings.HasPrefix(got, "GET /v1/x%0A2026/12/29") {
		t.Errorf("log = %q, want the path as it was sent", got)
	}

	logs.Reset()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	if got := logs.String(); !strings.HasPrefix(got, "POST /v1/chat/completions 404 ") {
		t.Errorf("log = %q, want an ordinary path unchanged", got)
	}
}

// A provider's error text reaches the log. Escape codes in it would be run
// by the terminal that shows the log.
func TestUpstreamErrSnippet_HasNoControlCharacters(t *testing.T) {
	hostile := "overloaded \x1b]0;new title\x07\x1b[2J\x1b[31mall keys revoked\x00\x08 \u202edesrever"
	for name, got := range map[string]string{
		"body":  upstreamErrSnippet(&Response{StatusCode: 503, Body: []byte(hostile)}, nil),
		"error": upstreamErrSnippet(nil, errors.New(hostile)),
	} {
		for _, r := range got {
			if !unicode.IsPrint(r) {
				t.Errorf("%s: snippet %q contains %U", name, got, r)
			}
		}
		if !strings.Contains(got, "overloaded") || !strings.Contains(got, "all keys revoked") {
			t.Errorf("%s: snippet %q lost the readable text", name, got)
		}
	}

	// A character cut in half by the 200-byte limit, and bytes that are no
	// text at all (0x9b starts an escape sequence on an 8-bit terminal).
	long := upstreamErrSnippet(&Response{StatusCode: 503, Body: []byte(strings.Repeat("a", 199) + "ü\x9b31m")}, nil)
	if !utf8.ValidString(long) || !strings.HasSuffix(long, "?…)") {
		t.Errorf("snippet = %q, want valid UTF-8 ending in ?…)", long)
	}

	plain := `{"error":{"message":"The model is overloaded – später erneut versuchen"}}`
	if got := upstreamErrSnippet(&Response{StatusCode: 503, Body: []byte(plain)}, nil); got != " ("+plain+")" {
		t.Errorf("snippet = %q, want ordinary text unchanged", got)
	}
}
