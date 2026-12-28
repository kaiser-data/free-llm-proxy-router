package selector

import (
	"reflect"
	"testing"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/models"
)

// Golden tests pin the order the four main presets produce on a fixed
// catalog. The expectations were derived from the retired pkg/strategy
// implementations (same scores, worked out by hand from the fixture), so a
// change to a preset's ordering fails here.
//
// Intentional differences from the old strategies (all presets):
//   - Ties keep catalog order (the old sort was unstable).
//   - HasExplicitCodeCap is always false: there is no enriched catalog, so
//     "coding" scores name-inferred code models 1.5, never 1.0.
//
// ensureCapabilitiesLoaded is called init-time to load capability patterns
// required by DetectCapabilities (used by envForEntry and selector expressions like HasCap).
func init() {
	if err := models.LoadCapabilities("../../configs/capabilities.yaml"); err != nil {
		// capabilities.yaml not found - this is OK in test environments,
		// but selector expressions using HasCap will not match anything.
		// We log and continue; the golden tests will compare with old strategies
		// that also may have empty capabilities.
		_ = err
	}
}

// fixtureCatalog returns a fixed set of catalog entries for golden tests.
func fixtureCatalog() []catalog.CatalogEntry {
	return []catalog.CatalogEntry{
		{ProviderID: "groq", ModelID: "llama-3.1-8b", IsFree: true, TierType: "free", ContextWindow: 131072},
		{ProviderID: "groq", ModelID: "llama-3.3-70b", IsFree: true, TierType: "free", ContextWindow: 131072},
		{ProviderID: "cerebras", ModelID: "llama-3.1-8b", IsFree: true, TierType: "free", ContextWindow: 131072},
		{ProviderID: "gemini", ModelID: "gemini-1.5-flash", IsFree: true, TierType: "free", ContextWindow: 1048576},
		{ProviderID: "gemini", ModelID: "gemini-1.5-pro", IsFree: true, TierType: "credit", ContextWindow: 1048576},
		{ProviderID: "mistral", ModelID: "mistral-7b", IsFree: true, TierType: "free", ContextWindow: 32768},
		{ProviderID: "openrouter", ModelID: "meta-llama/llama-3.1-8b", IsFree: true, TierType: "free", ContextWindow: 131072},
		{ProviderID: "cohere", ModelID: "command-r", IsFree: true, TierType: "free", ContextWindow: 131072},
	}
}

// rankIDs ranks the fixture with a preset and returns "provider/model" keys.
func rankIDs(t *testing.T, preset string) []string {
	t.Helper()
	cfg, err := BuildConfig("", preset)
	if err != nil {
		t.Fatalf("BuildConfig: %v", err)
	}
	engine, err := Compile(cfg)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	var ids []string
	for _, r := range engine.Rank(preset, Request{}, fixtureCatalog()) {
		ids = append(ids, r.ProviderID+"/"+r.ModelID)
	}
	return ids
}

func checkGolden(t *testing.T, preset string, want []string) {
	t.Helper()
	if got := rankIDs(t, preset); !reflect.DeepEqual(got, want) {
		t.Errorf("%s order:\n got %v\nwant %v", preset, got, want)
	}
}

func TestGoldenEconomical(t *testing.T) {
	checkGolden(t, "economical", []string{
		"gemini/gemini-1.5-flash", "cohere/command-r", "mistral/mistral-7b",
		"groq/llama-3.1-8b", "cerebras/llama-3.1-8b", "openrouter/meta-llama/llama-3.1-8b",
		"groq/llama-3.3-70b", "gemini/gemini-1.5-pro", // credit tier last
	})
}

func TestGoldenSpeed(t *testing.T) {
	checkGolden(t, "speed", []string{
		"cerebras/llama-3.1-8b", "groq/llama-3.1-8b", "groq/llama-3.3-70b",
		"gemini/gemini-1.5-flash", "gemini/gemini-1.5-pro",
		"openrouter/meta-llama/llama-3.1-8b", "mistral/mistral-7b", "cohere/command-r",
	})
}

func TestGoldenAdaptive(t *testing.T) {
	checkGolden(t, "adaptive", []string{
		"groq/llama-3.3-70b", "cerebras/llama-3.1-8b", "groq/llama-3.1-8b",
		"gemini/gemini-1.5-flash", "gemini/gemini-1.5-pro",
		"openrouter/meta-llama/llama-3.1-8b", "mistral/mistral-7b", "cohere/command-r",
	})
}

func TestGoldenCoding(t *testing.T) {
	// No fixture model is code-flagged, so the score is 2 + 1000/(size+1).
	checkGolden(t, "coding", []string{
		"groq/llama-3.3-70b",
		"groq/llama-3.1-8b", "cerebras/llama-3.1-8b", "openrouter/meta-llama/llama-3.1-8b",
		"mistral/mistral-7b",
		"gemini/gemini-1.5-flash", "gemini/gemini-1.5-pro", "cohere/command-r",
	})
}

// Unknown sizes: the middle for small, among the tiny ones for tiny, last for parallel.
func TestGoldenSmallTinyParallel(t *testing.T) {
	entries := []catalog.CatalogEntry{
		{ProviderID: "groq", ModelID: "no-size", IsFree: true},
		{ProviderID: "groq", ModelID: "a-70b", IsFree: true},
		{ProviderID: "groq", ModelID: "a-8b", IsFree: true},
		{ProviderID: "mistral", ModelID: "a-1b", IsFree: true},
		{ProviderID: "mistral", ModelID: "a-7b", IsFree: true},
		{ProviderID: "mistral", ModelID: "a-120b", IsFree: true},
	}
	e := MustDefaultEngine()
	for preset, want := range map[string]string{
		"small":    "groq/a-8b,mistral/a-7b,mistral/a-1b,groq/no-size,groq/a-70b,mistral/a-120b",
		"tiny":     "mistral/a-1b,groq/no-size,mistral/a-7b,groq/a-8b,groq/a-70b,mistral/a-120b",
		"parallel": "groq/a-8b,mistral/a-1b",
	} {
		if got := ids(e.Rank(preset, Request{}, entries)); got != want {
			t.Errorf("%s:\n got %s\nwant %s", preset, got, want)
		}
	}
}

// The adaptive preset reads the provider success rate: a failing provider sinks.
func TestAdaptiveUsesSuccessRate(t *testing.T) {
	cfg, _ := BuildConfig("", "adaptive")
	engine, err := Compile(cfg, WithSuccessRate(func(p string) float64 {
		if p == "groq" {
			return 0
		}
		return 1
	}))
	if err != nil {
		t.Fatal(err)
	}
	got := engine.Rank("adaptive", Request{}, fixtureCatalog())
	if got[0].ProviderID != "cerebras" {
		t.Errorf("best = %s/%s, want cerebras first", got[0].ProviderID, got[0].ModelID)
	}
}

var _ = models.ClassifyTier // fixtures rely on pkg/models param parsing
