package selector

import (
	"sort"
	"testing"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/models"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/strategy"
)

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

// envForEntry creates an Env from a catalog entry for selector evaluation.
// It mirrors the old strategies' use of ParamScale().Effective (falling back
// to Billions when Effective is zero) so selector expressions see the same
// parameter size the old strategies ranked by.
func envForEntry(e catalog.CatalogEntry) Env {
	params := models.ExtractParams(e.ModelID)
	caps := models.DetectCapabilities(e.ModelID)
	capStrs := make([]string, len(caps))
	for i, c := range caps {
		capStrs[i] = string(c)
	}
	// Old strategies use Effective, falling back to Billions (and 100 for speed).
	// Use the same value so the golden comparison is apples-to-apples.
	size := params.Effective
	if size == 0 {
		size = params.Billions
	}
	return Env{
		Provider:     e.ProviderID,
		ModelID:      e.ModelID,
		Free:         e.IsFree,
		Tier:         e.TierType,
		Context:      e.ContextWindow,
		ParamsB:      size,
		SizeClass:    string(models.ClassifyTier(params)),
		Caps:         capStrs,
		Family:       "",
		SuccessRate:  1.0, // nil tracker → all providers report 1.0
		RateHeadroom: 0.8,
		ToolsSupported: false,
		Meta:         nil,
	}
}

// rankBySelector evaluates a selector expression for each entry and returns
// model IDs ordered by score (lower = better), filtering free-only like old strategies.
func rankBySelector(t *testing.T, engine *SelectorEngine, name string, entries []catalog.CatalogEntry) []string {
	type scored struct {
		modelID string
		score   float64
	}
	var ranked []scored
	for _, e := range entries {
		if !e.IsFree {
			continue
		}
		env := envForEntry(e)
		result := engine.EvaluateSelector(name, env)
		if result.drops {
			continue
		}
		score, ok := result.value.(float64)
		if !ok {
			t.Fatalf("selector %q returned non-numeric value for %s/%s", name, e.ProviderID, e.ModelID)
		}
		ranked = append(ranked, scored{modelID: e.ModelID, score: score})
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score < ranked[j].score
		}
		return ranked[i].modelID < ranked[j].modelID
	})
	ids := make([]string, len(ranked))
	for i, r := range ranked {
		ids[i] = r.modelID
	}
	return ids
}

// TestGoldenEconomical compares the economical preset with the old strategy.
func TestGoldenEconomical(t *testing.T) {
	entries := fixtureCatalog()

	// Old strategy
	reg := strategy.NewRegistry(nil, nil, "", "", 0, 0, strategy.LongContextOptions{})
	oldStrat, err := reg.Get("economical")
	if err != nil {
		t.Fatalf("reg.Get: %v", err)
	}
	oldRanked := oldStrat.Rank(strategy.Request{}, entries, nil)
	// Old strategies sort by score only (unstable). Re-sort by (score, modelID)
	// to match rankBySelector's deterministic tie-breaking for comparison.
	sort.Slice(oldRanked, func(i, j int) bool {
		if oldRanked[i].Score != oldRanked[j].Score {
			return oldRanked[i].Score < oldRanked[j].Score
		}
		return oldRanked[i].ModelID < oldRanked[j].ModelID
	})
	var oldIDs []string
	for _, r := range oldRanked {
		oldIDs = append(oldIDs, r.ModelID)
	}

	// New selector engine
	cfg := &Config{
		Selectors: map[string]SelectorEntry{
			"economical": BuiltinPresets()["economical"],
		},
		Agents: map[string]AgentConfig{
			"default": {Selectors: []SelectorRef{{Name: "economical"}}},
		},
	}
	engine, err := Compile(cfg)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	newIDs := rankBySelector(t, engine, "economical", entries)

	if len(oldIDs) != len(newIDs) {
		t.Errorf("economical: old has %d entries, new has %d", len(oldIDs), len(newIDs))
	}
	for i := 0; i < len(oldIDs) && i < len(newIDs); i++ {
		if oldIDs[i] != newIDs[i] {
			t.Errorf("economical: position %d: old=%q new=%q", i, oldIDs[i], newIDs[i])
		}
	}
	t.Logf("economical: old=%v new=%v", oldIDs, newIDs)
}

// TestGoldenSpeed compares the speed preset with the old strategy.
func TestGoldenSpeed(t *testing.T) {
	entries := fixtureCatalog()

	reg := strategy.NewRegistry(nil, nil, "", "", 0, 0, strategy.LongContextOptions{})
	oldStrat, err := reg.Get("speed")
	if err != nil {
		t.Fatalf("reg.Get: %v", err)
	}
	oldRanked := oldStrat.Rank(strategy.Request{}, entries, nil)
	sort.Slice(oldRanked, func(i, j int) bool {
		if oldRanked[i].Score != oldRanked[j].Score {
			return oldRanked[i].Score < oldRanked[j].Score
		}
		return oldRanked[i].ModelID < oldRanked[j].ModelID
	})
	var oldIDs []string
	for _, r := range oldRanked {
		oldIDs = append(oldIDs, r.ModelID)
	}

	cfg := &Config{
		Selectors: map[string]SelectorEntry{
			"speed": BuiltinPresets()["speed"],
		},
		Agents: map[string]AgentConfig{
			"default": {Selectors: []SelectorRef{{Name: "speed"}}},
		},
	}
	engine, err := Compile(cfg)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	newIDs := rankBySelector(t, engine, "speed", entries)

	if len(oldIDs) != len(newIDs) {
		t.Errorf("speed: old has %d entries, new has %d", len(oldIDs), len(newIDs))
	}
	for i := 0; i < len(oldIDs) && i < len(newIDs); i++ {
		if oldIDs[i] != newIDs[i] {
			t.Errorf("speed: position %d: old=%q new=%q", i, oldIDs[i], newIDs[i])
		}
	}
	t.Logf("speed: old=%v new=%v", oldIDs, newIDs)
}

// TestGoldenAdaptive compares the adaptive preset with the old strategy.
func TestGoldenAdaptive(t *testing.T) {
	entries := fixtureCatalog()

	reg := strategy.NewRegistry(nil, nil, "", "", 0, 0, strategy.LongContextOptions{})
	oldStrat, err := reg.Get("adaptive")
	if err != nil {
		t.Fatalf("reg.Get: %v", err)
	}
	oldRanked := oldStrat.Rank(strategy.Request{}, entries, nil)
	sort.Slice(oldRanked, func(i, j int) bool {
		if oldRanked[i].Score != oldRanked[j].Score {
			return oldRanked[i].Score < oldRanked[j].Score
		}
		return oldRanked[i].ModelID < oldRanked[j].ModelID
	})
	var oldIDs []string
	for _, r := range oldRanked {
		oldIDs = append(oldIDs, r.ModelID)
	}

	cfg := &Config{
		Selectors: map[string]SelectorEntry{
			"adaptive": BuiltinPresets()["adaptive"],
		},
		Agents: map[string]AgentConfig{
			"default": {Selectors: []SelectorRef{{Name: "adaptive"}}},
		},
	}
	engine, err := Compile(cfg)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	newIDs := rankBySelector(t, engine, "adaptive", entries)

	if len(oldIDs) != len(newIDs) {
		t.Errorf("adaptive: old has %d entries, new has %d", len(oldIDs), len(newIDs))
	}
	for i := 0; i < len(oldIDs) && i < len(newIDs); i++ {
		if oldIDs[i] != newIDs[i] {
			t.Errorf("adaptive: position %d: old=%q new=%q", i, oldIDs[i], newIDs[i])
		}
	}
	t.Logf("adaptive: old=%v new=%v", oldIDs, newIDs)
}

// TestGoldenCoding compares the coding preset with the old strategy.
func TestGoldenCoding(t *testing.T) {
	entries := fixtureCatalog()

	reg := strategy.NewRegistry(nil, nil, "", "", 0, 0, strategy.LongContextOptions{})
	oldStrat, err := reg.Get("coding")
	if err != nil {
		t.Fatalf("reg.Get: %v", err)
	}
	oldRanked := oldStrat.Rank(strategy.Request{}, entries, nil)
	sort.Slice(oldRanked, func(i, j int) bool {
		if oldRanked[i].Score != oldRanked[j].Score {
			return oldRanked[i].Score < oldRanked[j].Score
		}
		return oldRanked[i].ModelID < oldRanked[j].ModelID
	})
	var oldIDs []string
	for _, r := range oldRanked {
		oldIDs = append(oldIDs, r.ModelID)
	}

	cfg := &Config{
		Selectors: map[string]SelectorEntry{
			"coding": BuiltinPresets()["coding"],
		},
		Agents: map[string]AgentConfig{
			"default": {Selectors: []SelectorRef{{Name: "coding"}}},
		},
	}
	engine, err := Compile(cfg)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	newIDs := rankBySelector(t, engine, "coding", entries)

	if len(oldIDs) != len(newIDs) {
		t.Errorf("coding: old has %d entries, new has %d", len(oldIDs), len(newIDs))
	}
	for i := 0; i < len(oldIDs) && i < len(newIDs); i++ {
		if oldIDs[i] != newIDs[i] {
			t.Errorf("coding: position %d: old=%q new=%q", i, oldIDs[i], newIDs[i])
		}
	}
	t.Logf("coding: old=%v new=%v", oldIDs, newIDs)
}
