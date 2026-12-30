package scan

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
)

// Every scanner's output passes the non-chat filter, including scanners
// (OpenRouter, HuggingFace, GitHub) that do not filter themselves.
func TestDropNonChat(t *testing.T) {
	in := []catalog.CatalogEntry{
		{ProviderID: "openrouter", ModelID: "meta-llama/llama-guard-4-12b"},
		{ProviderID: "openrouter", ModelID: "qwen/qwen3-coder:free"},
	}
	got := dropNonChat(in)
	if len(got) != 1 || got[0].ModelID != "qwen/qwen3-coder:free" {
		t.Errorf("dropNonChat = %+v", got)
	}
}

// Api.Airforce marked all its models "tier": "paid" in December 2026, and the
// refresh kept listing 20 old ones as free. Old entries may go only when the
// provider says so: an outage, an empty list or a renamed field proves nothing.
func TestScanAll_OldEntriesOfProviderWithoutFreeModels(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   int // old entries left after the scan
	}{
		{"every model marked paid", 200, `{"data":[{"id":"gpt-oss-20b","tier":"paid"},{"id":"kimi-k3","tier":"paid"}]}`, 0},
		{"empty list", 200, `{"data":[]}`, 1},
		{"free field gone", 200, `{"data":[{"id":"gpt-oss-20b"},{"id":"kimi-k3"}]}`, 1},
		{"free field missing on one model", 200, `{"data":[{"id":"gpt-oss-20b","tier":"paid"},{"id":"kimi-k3"}]}`, 1},
		{"outage", 503, `down`, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			}))
			defer srv.Close()
			gateway := config.ProviderConfig{ID: "gateway", BaseURL: srv.URL, Enabled: true,
				Discovery: config.DiscoveryConfig{FreeDetectField: "tier", FreeDetectValue: "free"}}
			old := &catalog.Catalog{Entries: []catalog.CatalogEntry{
				{ProviderID: "gateway", ModelID: "gpt-oss-20b", IsFree: true},
			}}

			cat, err := NewDispatcher().ScanAll(context.Background(), []config.ProviderConfig{gateway})
			if err != nil {
				t.Fatal(err)
			}
			cat.KeepUnscanned(old)

			if got := len(cat.ByProvider("gateway")); got != tt.want {
				t.Errorf("%d old entries left, want %d", got, tt.want)
			}
		})
	}
}

// Since 28 Dec 2026 ModelScope lists 41 models twice, as "model" and as
// "model:auto". They count once; a model listed only as ":auto" stays.
func TestScanAll_AutoVariantCountsOnce(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":[{"id":"zai/glm-5.2"},{"id":"zai/glm-5.2:auto"},{"id":"qwen/qwen4:auto"},{"id":"qwen/qwen4"},{"id":"zai/glm-5.4:auto"}]}`)
	}))
	defer srv.Close()
	cat, err := NewDispatcher().ScanAll(context.Background(), []config.ProviderConfig{{ID: "modelscope", BaseURL: srv.URL, Enabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range cat.Entries {
		got = append(got, e.ModelID)
	}
	if want := "zai/glm-5.2 qwen/qwen4 zai/glm-5.4:auto"; strings.Join(got, " ") != want {
		t.Errorf("scanned %v, want %s", got, want)
	}
}

// Switching a provider off is not removing it: its models stay in the list, so
// that they are there when it is switched on again.
func TestScanAll_DisabledProviderKeepsItsEntries(t *testing.T) {
	old := &catalog.Catalog{Entries: []catalog.CatalogEntry{
		{ProviderID: "off", ModelID: "m", IsFree: true},
		{ProviderID: "removed", ModelID: "m", IsFree: true},
	}}
	cat, err := NewDispatcher().ScanAll(context.Background(), []config.ProviderConfig{{ID: "off", Enabled: false}})
	if err != nil {
		t.Fatal(err)
	}
	if kept := cat.KeepUnscanned(old); len(kept) != 1 || kept[0] != "off" {
		t.Errorf("kept = %v, want [off]", kept)
	}
}
