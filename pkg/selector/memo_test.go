package selector

import (
	"fmt"
	"math/rand"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
)

func randomCatalog(r *rand.Rand, n int) []catalog.CatalogEntry {
	providers := []string{"groq", "cerebras", "gemini", "openrouter", "mistral"}
	out := make([]catalog.CatalogEntry, n)
	for i := range out {
		out[i] = catalog.CatalogEntry{
			ProviderID:    providers[r.Intn(len(providers))],
			ModelID:       fmt.Sprintf("model-%d-%db", i, []int{1, 8, 32, 70, 120}[r.Intn(5)]),
			IsFree:        r.Intn(10) > 0,
			TierType:      "free",
			ContextWindow: []int{0, 8192, 131072, 1 << 20}[r.Intn(4)],
		}
	}
	return out
}

// An engine that knows the catalog must rank exactly like one that evaluates
// everything, whatever changed since the last request.
func TestRank_KeptRankingMatchesFreshOne(t *testing.T) {
	rates := map[string]float64{}
	rate := WithSuccessRate(func(p string) float64 {
		if v, ok := rates[p]; ok {
			return v
		}
		return 1
	})
	r := rand.New(rand.NewSource(1))
	entries := randomCatalog(r, 200)
	keeping, fresh := MustDefaultEngine(rate), MustDefaultEngine(rate)
	keeping.SetCatalog(entries)

	names := keeping.AgentNames()
	for i := 0; i < 400; i++ {
		switch r.Intn(20) {
		case 0:
			entries = randomCatalog(r, 200)
			keeping.SetCatalog(entries)
		case 1, 2, 3:
			rates[[]string{"groq", "gemini", "mistral"}[r.Intn(3)]] = r.Float64()
		}
		list := entries
		switch r.Intn(4) {
		case 0: // what the filters make: the catalog without some entries
			list = nil
			for _, e := range entries {
				if r.Intn(3) > 0 {
					list = append(list, e)
				}
			}
		case 1: // a list the engine does not know
			list = randomCatalog(r, 20)
		}
		req := Request{EstimatedPromptTokens: []int{10, 9000}[r.Intn(2)], MaxTokens: r.Intn(2) * 500, HasTools: r.Intn(2) == 0}
		name := names[r.Intn(len(names))]
		got, want := keeping.Rank(name, req, list), fresh.Rank(name, req, list)
		if len(got) != len(want) {
			t.Fatalf("step %d, %s: %d models, want %d", i, name, len(got), len(want))
		}
		for j := range want {
			if got[j].Score != want[j].Score || got[j].ProviderID != want[j].ProviderID || got[j].ModelID != want[j].ModelID {
				t.Fatalf("step %d, %s, rank %d: got %+v, want %+v", i, name, j, got[j], want[j])
			}
		}
	}
}

// With nothing changed, ranking the catalog costs no allocation at all.
func TestRank_UnchangedCatalogIsFree(t *testing.T) {
	e := MustDefaultEngine()
	entries := randomCatalog(rand.New(rand.NewSource(1)), 200)
	e.SetCatalog(entries)
	if n := testing.AllocsPerRun(100, func() { e.Rank("default", Request{EstimatedPromptTokens: 5}, entries) }); n != 0 {
		t.Errorf("%v allocations per request, want 0", n)
	}
}

// Settings of single strategies from before the selector engine keep working.
func TestConfigFor_OlderSettings(t *testing.T) {
	cfg := &config.Config{}
	cfg.Proxy.Similar = map[string]string{"model_family": "Llama-3.1-70B"}
	cfg.Proxy.StrategyOverrides = map[string]map[string]any{
		"long_context": {"small_prompt_quality_first": true, "small_prompt_threshold": 100},
	}
	cfg.Providers = []config.ProviderConfig{{ID: "gemini", PreferredVolumeModel: "Gemini-9-Pro"}}
	entries := []catalog.CatalogEntry{
		{ProviderID: "gemini", ModelID: "gemini-9-flash-lite", IsFree: true, ContextWindow: 1 << 20},
		{ProviderID: "gemini", ModelID: "gemini-9-pro", IsFree: true, ContextWindow: 1 << 20},
		{ProviderID: "groq", ModelID: "llama-3.1-70b-versatile", IsFree: true, ContextWindow: 8192},
	}
	scfg, err := ConfigFor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	e, err := Compile(scfg)
	if err != nil {
		t.Fatal(err)
	}
	best := func(e *Engine, agent string, req Request) string { return e.Rank(agent, req, entries)[0].ModelID }

	for _, c := range []struct {
		agent, want string
		req         Request
	}{
		{"similar", "llama-3.1-70b-versatile", Request{}},
		{"volume", "gemini-9-pro", Request{}},
		{"long_context", "llama-3.1-70b-versatile", Request{EstimatedPromptTokens: 100}},
		{"long_context", "gemini-9-pro", Request{EstimatedPromptTokens: 101}}, // not small, and not the lite one
	} {
		if got := best(e, c.agent, c.req); got != c.want {
			t.Errorf("%s %+v: best is %s, want %s", c.agent, c.req, got, c.want)
		}
	}
	if w := e.Warnings(); len(w) != 0 {
		t.Errorf("warnings about settings that are not selectors: %v", w)
	}

	// The user's own selector of that name wins.
	scfg.Selectors = map[string]SelectorEntry{"similar": {Expr: `Provider == "gemini" ? 1 : 2`}}
	if e, err = Compile(scfg); err != nil {
		t.Fatal(err)
	}
	if got := best(e, "similar", Request{}); got != "gemini-9-flash-lite" {
		t.Errorf("own selector: best is %s", got)
	}
}

// A model whose window cannot hold prompt and reply goes last.
func TestLongContext_TooSmallWindowLast(t *testing.T) {
	e := MustDefaultEngine()
	entries := []catalog.CatalogEntry{
		{ProviderID: "a", ModelID: "big-window", IsFree: true, ContextWindow: 131072},
		{ProviderID: "b", ModelID: "unknown-window", IsFree: true},
	}
	var got []string
	for _, r := range e.Rank("long_context", Request{EstimatedPromptTokens: 130000, MaxTokens: 4000}, entries) {
		got = append(got, r.ModelID)
	}
	if want := []string{"unknown-window", "big-window"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// The reference must name every field, function and context there is.
func TestDocs_ListEveryField(t *testing.T) {
	data, err := os.ReadFile("../../docs/selectors.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(data)
	env := reflect.TypeOf(Env{})
	for i := 0; i < env.NumField(); i++ {
		name := env.Field(i).Name
		row := ""
		for _, line := range strings.Split(doc, "\n") {
			if strings.HasPrefix(line, "| `"+name+"` |") {
				row = line
			}
		}
		cells := strings.Split(row, "|")
		if len(cells) < 7 {
			t.Errorf("docs/selectors.md has no row for %s", name)
			continue
		}
		for j, ctx := range []string{ctxSelect, ctxRecord, ctxScrape} {
			valid := false
			for _, f := range contextFields(ctx) {
				valid = valid || f == name
			}
			if listed := strings.TrimSpace(cells[3+j]) != ""; listed != valid {
				t.Errorf("docs/selectors.md: %s in the %s context = %v, want %v", name, ctx, listed, valid)
			}
		}
	}
}
