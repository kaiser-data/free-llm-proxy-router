package strategy

import (
	"strings"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/models"
)

// StrategySimilar prefers models from the same family as a target model.
// The target family is specified in the config (proxy.similar.model_family).
type StrategySimilar struct {
	// TargetFamily is the family ID to prefer (e.g. "llama-3.1-70b").
	TargetFamily string
}

func (s *StrategySimilar) Name() string { return "similar" }

func (s *StrategySimilar) Rank(req Request, entries []catalog.CatalogEntry, enriched *models.EnrichedCatalog) []RankedEntry {
	targetLower := strings.ToLower(s.TargetFamily) // once per request, not per entry
	ranked := make([]RankedEntry, 0, len(entries))
	for i := range entries {
		e := &entries[i]
		if !e.IsFree {
			continue
		}
		score := similarScore(e, s.TargetFamily, targetLower, enriched)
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

// similarScore scores e against targetFamily; targetLower is targetFamily
// lowercased, passed in so it is lowered once per request.
func similarScore(e *catalog.CatalogEntry, targetFamily, targetLower string, enriched *models.EnrichedCatalog) float64 {
	if targetFamily == "" {
		return 5.0 // no target — neutral rank
	}

	// Check enriched family
	if enriched != nil {
		for _, em := range enriched.Models {
			if !strings.EqualFold(em.Family, targetFamily) {
				continue
			}
			for _, inst := range em.Instances {
				if inst.ProviderID == e.ProviderID && inst.ModelID == e.ModelID {
					return 1.0 // exact family match
				}
			}
		}
	}

	// Fallback: substring family match in model ID
	modelLower := strings.ToLower(e.ModelID)
	if strings.Contains(modelLower, targetLower) {
		return 1.5
	}

	// Detected family match
	detected := models.DetectFamilyLower(modelLower)
	if strings.EqualFold(detected, targetFamily) {
		return 1.2
	}

	return 5.0 // no match
}
