package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"unsafe"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
)

// The metrics read who answered and how many other providers failed first.
func TestFallbackChain_ServedBy(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"no"}}`, http.StatusNotFound)
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(okBody)) }))
	defer good.Close()

	fc, _, _ := newTestChain(bad.URL, "a", "1")
	fc.Cfg.Fallback.MaxAttempts = 5
	fc.Cfg.Providers = []config.ProviderConfig{
		{ID: "a", BaseURL: bad.URL, Enabled: true}, {ID: "b", BaseURL: good.URL, Enabled: true},
	}
	fc.Strategy = listStrategy{{ProviderID: "a", ModelID: "1"}, {ProviderID: "a", ModelID: "2"}, {ProviderID: "b", ModelID: "ok"}}
	if _, err := fc.Execute(context.Background(), Request{Messages: []map[string]any{{"role": "user", "content": "hi"}}}); err != nil {
		t.Fatal(err)
	}
	if fc.servedBy != "b" || fc.failedBefore != 1 {
		t.Errorf("served by %q after %d other providers, want b after 1", fc.servedBy, fc.failedBefore)
	}
}

// One Response is allocated per upstream call; 80 bytes is a size class.
func TestResponse_Size(t *testing.T) {
	if n := unsafe.Sizeof(Response{}); n > 80 {
		t.Errorf("Response is %d bytes, want at most 80", n)
	}
}
