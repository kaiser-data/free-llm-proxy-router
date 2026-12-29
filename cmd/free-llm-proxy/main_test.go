package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
)

func TestRescanCatalog_FailedProviderKeepsPreviousEntries(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[{"id":"llama-new"}]}`))
	}))
	defer up.Close()
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer down.Close()

	path := filepath.Join(t.TempDir(), "catalog.json")
	prev := &catalog.Catalog{Version: 1, Entries: []catalog.CatalogEntry{
		{ProviderID: "cerebras", ModelID: "llama-old", IsFree: true},
		{ProviderID: "cerebras", ModelID: "llama-new", IsFree: true, ContextWindow: 8192},
		{ProviderID: "mistral", ModelID: "mistral-small", IsFree: true},
	}}
	if err := catalog.Save(prev, path); err != nil {
		t.Fatal(err)
	}

	providers := []config.ProviderConfig{
		{ID: "cerebras", BaseURL: up.URL, Enabled: true},
		{ID: "mistral", BaseURL: down.URL, Enabled: true},
	}
	if err := rescanCatalog(context.Background(), providers, path); err != nil {
		t.Fatal(err)
	}

	got, err := catalog.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, e := range got.Entries {
		have[e.ProviderID+"/"+e.ModelID] = true
	}
	if !have["cerebras/llama-new"] || have["cerebras/llama-old"] {
		t.Errorf("cerebras should be replaced by the new scan: %v", have)
	}
	// The provider's own list has no window; the scan must not lose the one
	// that free-llm-scan update filled in.
	if e := got.Find("cerebras", "llama-new"); e != nil && e.ContextWindow != 8192 {
		t.Errorf("window of llama-new = %d after the scan, want 8192", e.ContextWindow)
	}
	if !have["mistral/mistral-small"] {
		t.Errorf("mistral scan failed, its previous entries must be kept: %v", have)
	}
}

// Without a catalog of its own the proxy runs on the bundled one, so a first
// scheduled scan must keep that one's entries for a provider that is down.
func TestRescanCatalog_FirstScanKeepsBundledEntries(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer down.Close()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	orig := cfgFile
	t.Cleanup(func() { cfgFile = orig })
	cfgFile = filepath.Join(dir, "config.yaml")
	bundled := &catalog.Catalog{Version: 1, Entries: []catalog.CatalogEntry{
		{ProviderID: "groq2", ModelID: "m", IsFree: true},
		{ProviderID: "not-in-config", ModelID: "m", IsFree: true},
	}}
	if err := catalog.Save(bundled, filepath.Join(dir, "catalog.json")); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "own", "catalog.json")
	if err := rescanCatalog(context.Background(), []config.ProviderConfig{{ID: "groq2", BaseURL: down.URL, Enabled: true}}, path); err != nil {
		t.Fatal(err)
	}
	got, err := catalog.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Entries) != 1 || got.Entries[0].ProviderID != "groq2" {
		t.Errorf("own catalog after the scan = %+v, want only the bundled entry of groq2", got.Entries)
	}
}

// Credit-tier models are marked is_free too, but they spend a monthly credit:
// the startup log must not add them to the free count.
func TestModelCounts_SeparatesCreditFromFree(t *testing.T) {
	got := modelCounts([]catalog.CatalogEntry{
		{ModelID: "a", IsFree: true, TierType: "free"},
		{ModelID: "b", IsFree: true, TierType: "free"},
		{ModelID: "c", IsFree: true, TierType: "credit"},
	})
	if want := "2 free model(s), 1 on monthly credit"; got != want {
		t.Errorf("modelCounts = %q, want %q", got, want)
	}
}
