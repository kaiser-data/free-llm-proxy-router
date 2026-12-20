package strategy

import (
	"strings"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/models"
)

// StrategyVolume maximises requests-per-day by preferring providers with the
// highest RPD. It prefers Gemini Flash-Lite (highest RPD: 1000/day as of Dec 2025)
// and rotates across Gemini models to avoid hitting per-model RPD limits.
//
// When a model's RPD is exhausted, this strategy automatically rotates to the
// next-highest-RPD model within the same provider before crossing providers.
type StrategyVolume struct {
	// GeminiPreferredModel is the model to prefer for volume (highest RPD).
	// Default: "gemini-2.0-flash-lite"
	GeminiPreferredModel string
}

func (s *StrategyVolume) Name() string { return "volume" }

func (s *StrategyVolume) Rank(req Request, entries []catalog.CatalogEntry, enriched *models.EnrichedCatalog) []RankedEntry {
	preferred := s.GeminiPreferredModel
	if preferred == "" {
		preferred = "gemini-2.0-flash-lite"
	}
	preferred = strings.ToLower(preferred) // once per request, not per entry

	ranked := make([]RankedEntry, 0, len(entries))
	for i := range entries {
		e := &entries[i]
		if !e.IsFree {
			continue
		}
		score := volumeScore(e, preferred)
		ranked = append(ranked, RankedEntry{
			Entry:      &entries[i],
			ProviderID: e.ProviderID,
			ModelID:    e.ModelID,
			Score:      score,
		})
	}
	sortByScore(ranked)
	return ranked
}

// volumeScore assigns a priority for a volume-maximising strategy.
// Lower score = higher priority. geminiPreferred must be lowercase.
func volumeScore(e *catalog.CatalogEntry, geminiPreferred string) float64 {
	provLower := strings.ToLower(e.ProviderID)

	if provLower == "gemini" {
		// Only the Gemini tiers read the model ID, so only they lower it.
		lower := strings.ToLower(e.ModelID)
		// Tier 1: The preferred Gemini model (highest RPD)
		if strings.Contains(lower, geminiPreferred) {
			return 1.0
		}
		// Tier 2: Other Gemini Flash models (high RPD)
		if strings.Contains(lower, "flash") {
			return 2.0
		}
		// Tier 3: Any Gemini model
		return 3.0
	}
	// Tier 4: Groq (fast, good throughput)
	if provLower == "groq" {
		return 4.0
	}
	// Tier 5: OpenRouter (daily limit 50/day free without balance)
	if provLower == "openrouter" {
		return 5.0
	}
	// Tier 6: Everything else
	params := e.ParamScale()
	size := params.Effective
	if size == 0 {
		size = params.Billions
	}
	// Within remaining providers, prefer smaller models (lighter on quotas)
	return 6.0 + size/1000
}
