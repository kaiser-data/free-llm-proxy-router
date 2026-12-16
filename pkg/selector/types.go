package selector

import "github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"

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

// Strategy ranks the candidate models for one request. An agent of the
// selector engine is a Strategy; the proxy's fallback chain only sees this
// interface.
type Strategy interface {
	// Name returns the agent (or preset) name.
	Name() string
	// Rank returns an ordered list of model candidates for the given request
	// (index 0 = most preferred). The entries slice is read-only.
	Rank(req Request, entries []catalog.CatalogEntry) []RankedEntry
}
