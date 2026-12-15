package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Cursor's Azure OpenAI setting puts the model in the path and the key in an
// api-key header, and may send no model in the body.
func TestAzureDeploymentRoute(t *testing.T) {
	var sent string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent = string(b)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer up.Close()

	s := newTestServer(up.URL, 0)
	mux := http.NewServeMux()
	mux.HandleFunc(azureRoute, s.handleAzureChat)
	h := authMiddleware("secret", mux)

	req := httptest.NewRequest(http.MethodPost,
		"/openai/deployments/auto/chat/completions?api-version=2025-01-01",
		strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("api-key", "secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(sent, `"messages"`) {
		t.Fatalf("upstream body lost the messages: %s", sent)
	}

	req = httptest.NewRequest(http.MethodPost, "/openai/deployments/auto/chat/completions", strings.NewReader(`{}`))
	req.Header.Set("api-key", "wrong")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong api-key: status %d, want 401", rec.Code)
	}
}
