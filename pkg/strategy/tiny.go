package strategy

import (
	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/models"
)

// StrategyTiny selects models under 3B effective parameters.
// Ideal for tasks where latency and quota preservation matter more than quality.
type StrategyTiny struct{}

func (s *StrategyTiny) Name() string { return "tiny" }

func (s *StrategyTiny) Rank(req Request, entries []catalog.CatalogEntry, enriched *models.EnrichedCatalog) []RankedEntry {
	ranked := make([]RankedEntry, 0, len(entries))
	for i := range entries {
		e := &entries[i]
		if !e.IsFree {
			continue
		}
		params := e.ParamScale()
		effective := params.Effective
		if effective == 0 {
			effective = params.Billions
		}

		var score float64
		if effective > 0 && effective < 3 {
			score = effective // within tiny: smaller = better
		} else if effective == 0 {
			score = 2.0 // unknown size — place with tiny
		} else {
			score = effective + 10 // not tiny — deprioritise
		}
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
