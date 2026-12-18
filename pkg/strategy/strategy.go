// Package strategy implements the 13 model-selection strategies.
package strategy

import (
	"sort"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/models"
)

// Request holds the information needed to rank models.
type Request struct {
	// Messages is the list of messages in the chat request.
	Messages []map[string]any
	// EstimatedPromptTokens is the approximate token count of the input.
	EstimatedPromptTokens int
	// MaxTokens is the requested output token limit.
	MaxTokens int
	// Stream indicates a streaming request.
	Stream bool
	// Model is the requested model (or "auto").
	Model string
	// HasTools indicates whether the request carries tool definitions.
	HasTools bool
}

// RankedEntry pairs a catalog entry with a priority score (lower = higher priority).
type RankedEntry struct {
	// Entry points into the slice passed to Rank (read-only, shared across
	// requests): copying a CatalogEntry per ranked model cost ~150 bytes ×
	// catalog size on every request.
	Entry      *catalog.CatalogEntry
	Score      float64
	ProviderID string
	ModelID    string
}

// byScore orders ranked entries best first (lowest score). sort.Sort runs
// the same pdqsort as sort.Slice, so ties land where they always did, but
// with no reflection-based swapper and no entry copies per comparison
// (slices.SortFunc passes both entries by value, slower on ARM).
type byScore []RankedEntry

func (r byScore) Len() int           { return len(r) }
func (r byScore) Less(i, j int) bool { return r[i].Score < r[j].Score }
func (r byScore) Swap(i, j int)      { r[i], r[j] = r[j], r[i] }

func sortByScore(ranked []RankedEntry) { sort.Sort(byScore(ranked)) }

// Strategy is the interface implemented by all 13 strategies.
type Strategy interface {
	// Name returns the strategy identifier used in config.
	Name() string
	// Rank returns an ordered list of model candidates for the given request.
	// Input: free entries from the catalog + enriched metadata.
	// Output: ordered RankedEntry slice (index 0 = most preferred).
	Rank(req Request, entries []catalog.CatalogEntry, enriched *models.EnrichedCatalog) []RankedEntry
}
