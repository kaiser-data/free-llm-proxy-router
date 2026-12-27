package strategy

import (
	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/models"
)

// StrategyEconomical minimises credit/quota consumption by preferring
// true free-tier providers over credit-based ones, and smaller models within
// each tier.
type StrategyEconomical struct{}

func (s *StrategyEconomical) Name() string { return "economical" }

func (s *StrategyEconomical) Rank(req Request, entries []catalog.CatalogEntry, enriched *models.EnrichedCatalog) []RankedEntry {
	ranked := make([]RankedEntry, 0, len(entries))
	for i := range entries {
		e := &entries[i]
		if !e.IsFree {
			continue
		}
		score := economicalScore(e)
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

func economicalScore(e *catalog.CatalogEntry) float64 {
	base := 0.0
	// Credit-based = more expensive in the long run. The penalty is larger
	// than any model size, so every free-tier model comes first.
	if e.TierType == "credit" {
		base += 1e6
	}
	// Within each tier, prefer smaller models (use less quota/tokens)
	params := e.ParamScale()
	size := params.Effective
	if size == 0 {
		size = params.Billions
	}
	return base + size
}
