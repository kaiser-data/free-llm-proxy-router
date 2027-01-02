package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

// A model listed as "model" and "model:auto" would count twice in the
// "N free models" headline.
func TestBundledCatalogHasNoAutoDoubles(t *testing.T) {
	cat, err := catalog.Load("../../configs/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range cat.Entries {
		if base, ok := strings.CutSuffix(e.ModelID, ":auto"); ok && cat.Find(e.ProviderID, base) != nil {
			t.Errorf("%s lists %s twice", e.ProviderID, base)
		}
	}
}

// A provider dropped from the config stays in the bundled list, and in the
// "N free models" headline, until the next weekly refresh.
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

// A provider moved to "credit" in the config must not stay in the free count
// of the bundled catalog, as Cerebras did after its free tier had ended.
func TestBundledCatalogTiersMatchConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg, err := config.Load("../../configs/config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Load("../../configs/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	credit := make(map[string]bool)
	for _, p := range cfg.Providers {
		credit[p.ID] = p.TierType == "credit"
	}
	wrong := make(map[string]int)
	for _, e := range cat.Entries {
		if credit[e.ProviderID] != (e.TierType == "credit") {
			wrong[e.ProviderID]++
		}
	}
	if len(wrong) > 0 {
		t.Errorf("catalog.json and config.example.yaml disagree on the tier of: %v", wrong)
	}
}

// runUpdate runs `free-llm-scan update` with one provider, alpha, whose model
// API is handled by h. own and bundled are the catalogs on disk before (nil:
// no such file). It returns the catalog the command wrote.
func runUpdate(t *testing.T, h http.HandlerFunc, own, bundled []catalog.CatalogEntry, args ...string) []catalog.CatalogEntry {
	t.Helper()
	srv := httptest.NewServer(h)
	defer srv.Close()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "own", "catalog.json")
	for p, entries := range map[string][]catalog.CatalogEntry{path: own, filepath.Join(dir, "catalog.json"): bundled} {
		if entries == nil {
			continue
		}
		if err := catalog.Save(&catalog.Catalog{Version: 1, Entries: entries}, p); err != nil {
			t.Fatal(err)
		}
	}
	origCfg, origPath := cfgFile, catalogPath
	t.Cleanup(func() { cfgFile, catalogPath = origCfg, origPath })
	cfgFile, catalogPath = filepath.Join(dir, "config.yaml"), ""
	yaml := "catalog:\n  path: " + path + "\nproviders:\n  - id: alpha\n    base_url: " + srv.URL + "\n    enabled: true\n"
	if err := os.WriteFile(cfgFile, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := updateCmd()
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return cat.Entries
}

func modelIDs(entries []catalog.CatalogEntry) string {
	var ids []string
	for _, e := range entries {
		ids = append(ids, e.ProviderID+"/"+e.ModelID)
	}
	return strings.Join(ids, ",")
}

// A plain `free-llm-scan update`, as the README shows it, must not delete the
// models of a provider that is down.
func TestUpdate_ProviderDownKeepsItsModels(t *testing.T) {
	down := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }
	up := func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"data":[{"id":"new"}]}`)) }
	list := []catalog.CatalogEntry{
		{ProviderID: "alpha", ModelID: "old-1", IsFree: true},
		{ProviderID: "alpha", ModelID: "old-2", IsFree: true},
	}
	// beta is not in the config: removed by the user, or never set up.
	withBeta := append(list[:2:2], catalog.CatalogEntry{ProviderID: "beta", ModelID: "gone", IsFree: true})
	cases := []struct {
		name         string
		api          http.HandlerFunc
		own, bundled []catalog.CatalogEntry
		args         []string
		want         string
	}{
		{"provider down", down, list, nil, nil, "alpha/old-1,alpha/old-2"},
		{"provider down, old flag still accepted", down, list, nil, []string{"--keep-unscanned"}, "alpha/old-1,alpha/old-2"},
		{"provider down on the first update: bundled list", down, nil, list, nil, "alpha/old-1,alpha/old-2"},
		{"own list wins over the bundled one", down, list[:1], list, nil, "alpha/old-1"},
		{"provider up replaces its models", up, list, nil, nil, "alpha/new"},
		{"provider no longer in the config loses its models", up, withBeta, nil, nil, "alpha/new"},
		{"bundled list: only providers in the config", down, nil, withBeta, nil, "alpha/old-1,alpha/old-2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := runUpdate(t, c.api, c.own, c.bundled, append(c.args, "--no-enrich")...)
			if ids := modelIDs(got); ids != c.want {
				t.Errorf("catalog after update = %q, want %q", ids, c.want)
			}
		})
	}
}

// When models.dev is not asked or does not answer, the details it filled in
// before stay. When it answers, only its current data counts, so a wrong old
// window does not live on.
func TestUpdate_KeepsDetailsWithoutModelsDev(t *testing.T) {
	up := func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"data":[{"id":"m"}]}`)) }
	list := []catalog.CatalogEntry{{ProviderID: "alpha", ModelID: "m", IsFree: true, ContextWindow: 8192, Metadata: map[string]any{scan.MetaToolCall: false}}}
	orig := enrichFn
	t.Cleanup(func() { enrichFn = orig })
	cases := []struct {
		name   string
		err    error
		args   []string
		window int
	}{
		{"models.dev down", errors.New("offline"), nil, 8192},
		{"--no-enrich", nil, []string{"--no-enrich"}, 8192},
		{"models.dev answers and no longer lists the model", nil, nil, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			enrichFn = func(context.Context, *http.Client, []catalog.CatalogEntry) (scan.EnrichResult, error) {
				return scan.EnrichResult{}, c.err
			}
			got := runUpdate(t, up, list, nil, c.args...)
			if len(got) != 1 || got[0].ContextWindow != c.window {
				t.Fatalf("catalog = %+v, want one entry with window %d", got, c.window)
			}
			if _, has := got[0].Metadata[scan.MetaToolCall]; has != (c.window > 0) {
				t.Errorf("tool_call kept = %v, want %v", has, c.window > 0)
			}
		})
	}
}
