package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The token check accepts what it accepted before, with and without
// "Bearer "; only the way it compares has changed.
func TestAuth_TokenMatches(t *testing.T) {
	for _, tc := range []struct {
		header, token string
		want          bool
	}{
		{"Bearer secret", "secret", true},
		{"secret", "secret", true},
		{"Bearer secre", "secret", false},
		{"Bearer secretx", "secret", false},
		{"Bearer Secret", "secret", false},
		{"bearer secret", "secret", false},
		{"Bearer  secret", "secret", false},
		{"Bearer ", "secret", false},
		{"", "secret", false},
		// A token that itself starts with "Bearer " keeps working both ways.
		{"Bearer abc", "Bearer abc", true},
		{"Bearer Bearer abc", "Bearer abc", true},
	} {
		if got := tokenMatches(tc.header, tc.token); got != tc.want {
			t.Errorf("tokenMatches(%q, %q) = %v, want %v", tc.header, tc.token, got, tc.want)
		}
	}
}

func TestAuth_Middleware(t *testing.T) {
	reached := 0
	h := authMiddleware("secret", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached++ }))
	for header, want := range map[string]int{
		"Bearer secret": http.StatusOK,
		"secret":        http.StatusOK,
		"Bearer wrong":  http.StatusUnauthorized,
		"":              http.StatusUnauthorized,
	} {
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("Authorization %q: status = %d, want %d", header, rec.Code, want)
		}
	}
	if reached != 2 {
		t.Errorf("handler reached %d times, want 2", reached)
	}
}

// auth_token is read at start. A reload that changes it must say so: the log
// otherwise only reports "config hot-reloaded", although the previous token
// still opens the proxy.
func TestUpdateConfig_SaysThatANewTokenNeedsARestart(t *testing.T) {
	s := newTestServer("http://127.0.0.1:1", 0)
	withToken := func(token string) error {
		cfg := *s.config()
		cfg.Proxy.AuthToken = token
		return s.UpdateConfig(&cfg)
	}
	if err := withToken("tok-AAA"); err != nil {
		t.Fatal(err)
	}

	logs := captureLog(t)
	if err := withToken("tok-AAA"); err != nil {
		t.Fatal(err)
	}
	if got := logs.String(); got != "" {
		t.Errorf("unchanged token: log = %q, want nothing", got)
	}
	if err := withToken("tok-BBB"); err != nil {
		t.Fatal(err)
	}
	got := logs.String()
	if !strings.Contains(got, "auth_token changed") || !strings.Contains(got, "restart") {
		t.Errorf("changed token: log = %q, want a line that asks for a restart", got)
	}
	if strings.Contains(got, "tok-") {
		t.Errorf("log = %q must not print a token", got)
	}
}
