package strategy

import (
	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/models"
)

// StrategyPerformance prefers the largest available models (highest Effective params).
type StrategyPerformance struct{}

func (s *StrategyPerformance) Name() string { return "performance" }

func (s *StrategyPerformance) Rank(req Request, entries []catalog.CatalogEntry, enriched *models.EnrichedCatalog) []RankedEntry {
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
		ranked = append(ranked, RankedEntry{
			Entry:      &entries[i],
			ProviderID: e.ProviderID,
			ModelID:    e.ModelID,
			// Lower score = higher priority; invert effective params
			Score: -effective,
		})
	}
	sortByScore(ranked)
	return ranked
}
