package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/scan"
)

func TestCheckScanTargets(t *testing.T) {
	cases := []struct {
		name      string
		providers []config.ProviderConfig
		wantErr   string
	}{
		{"no config at all", nil, "no providers configured"},
		{"all disabled", []config.ProviderConfig{{ID: "a"}, {ID: "b"}}, "--all-providers"},
		{"one enabled", []config.ProviderConfig{{ID: "a"}, {ID: "b", Enabled: true}}, ""},
	}
	for _, c := range cases {
		err := checkScanTargets(c.providers)
		if c.wantErr == "" {
			if err != nil {
				t.Errorf("%s: unexpected error %v", c.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.wantErr) {
			t.Errorf("%s: err = %v, want it to mention %q", c.name, err, c.wantErr)
		}
	}
}

func TestEnrichCatalog(t *testing.T) {
	orig := enrichFn
	t.Cleanup(func() { enrichFn = orig })

	calls := 0
	enrichFn = func(ctx context.Context, c *http.Client, e []catalog.CatalogEntry) (scan.EnrichResult, error) {
		calls++
		return scan.EnrichResult{}, errors.New("models.dev offline")
	}
	entries := []catalog.CatalogEntry{{ProviderID: "p", ModelID: "m"}}

	enrichCatalog(context.Background(), entries, true)
	if calls != 0 {
		t.Fatalf("--no-enrich must not fetch models.dev, got %d calls", calls)
	}

	// Without the flag the fetch runs, and its failure stays non-fatal.
	enrichCatalog(context.Background(), entries, false)
	if calls != 1 {
		t.Fatalf("enrich calls = %d, want 1", calls)
	}
}

// The weekly refresh keeps old entries of providers it did not scan
// (--keep-unscanned), so a provider dropped from the config would stay in the
// bundled list, and in the "N free models" headline, for ever.
func TestBundledCatalogHasOnlyConfiguredProviders(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg, err := config.Load("../../configs/config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Load("../../configs/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	configured := make(map[string]bool)
	for _, p := range cfg.Providers {
		configured[p.ID] = true
	}
	stale := make(map[string]int)
	for _, e := range cat.Entries {
		if !configured[e.ProviderID] {
			stale[e.ProviderID]++
		}
	}
	if len(stale) > 0 {
		t.Errorf("catalog.json has models of providers missing in config.example.yaml: %v", stale)
	}
}
