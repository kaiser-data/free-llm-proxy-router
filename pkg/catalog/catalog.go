// Package catalog manages the local free-model catalog.
package catalog

import (
	"strings"
	"time"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/models"
)

// CatalogEntry is a single model entry discovered at runtime.
type CatalogEntry struct {
	ProviderID    string    `json:"provider_id"`
	ModelID       string    `json:"model_id"`
	IsFree        bool      `json:"is_free"`
	TierType      string    `json:"tier_type"` // "free" | "credit"
	ContextWindow int       `json:"context_window,omitempty"`
	DiscoveredAt  time.Time `json:"discovered_at"`
	// NeedsReverification is set when a 429 is received on a model marked free.
	NeedsReverification bool `json:"needs_reverification,omitempty"`
	// LastVerifiedAt is the last time this entry was confirmed free.
	LastVerifiedAt time.Time `json:"last_verified_at,omitempty"`
	// Metadata holds provider-specific fields (e.g. pricing, max_tokens).
	Metadata map[string]any `json:"metadata,omitempty"`

	// params, caps, lowerID and family cache models.ExtractParams(ModelID),
	// models.DetectCapabilities(ModelID), the lowercased ID and
	// models.DetectFamily(ModelID) once PrecomputeParams ran.
	params    models.ParamScale
	caps      []models.Capability
	lowerID   string
	family    string
	hasParams bool
}

// ParamScale returns the model's parameter size: precomputed by
// PrecomputeParams, otherwise parsed from the ID on each call. Strategies
// rank every free entry on every request, and parsing (regexes) used to be
// most of a request's CPU time.
func (e *CatalogEntry) ParamScale() models.ParamScale {
	if e.hasParams {
		return e.params
	}
	return models.ExtractParams(e.ModelID)
}

// Capabilities returns the capabilities inferred from the model ID:
// precomputed by PrecomputeParams, otherwise detected on each call.
func (e *CatalogEntry) Capabilities() []models.Capability {
	if e.hasParams {
		return e.caps
	}
	return models.DetectCapabilities(e.ModelID)
}

// LowerModelID returns ModelID lowercased: precomputed by PrecomputeParams,
// otherwise lowered on each call.
func (e *CatalogEntry) LowerModelID() string {
	if e.hasParams {
		return e.lowerID
	}
	return strings.ToLower(e.ModelID)
}

// Family returns the family detected from the model ID, or "": precomputed
// by PrecomputeParams, otherwise detected on each call. The similar strategy
// needs it for every free entry on every request.
func (e *CatalogEntry) Family() string {
	if e.hasParams {
		return e.family
	}
	return models.DetectFamily(e.ModelID)
}

// PrecomputeParams parses every entry's parameter size, capabilities and
// family once, so the accessors above are field reads. Call it after
// models.LoadFamilies and on a slice before sharing it between goroutines.
func PrecomputeParams(entries []CatalogEntry) {
	for i := range entries {
		e := &entries[i]
		e.params = models.ExtractParams(e.ModelID)
		e.caps = models.DetectCapabilities(e.ModelID)
		e.lowerID = strings.ToLower(e.ModelID)
		e.family = models.DetectFamilyLower(e.lowerID)
		e.hasParams = true
	}
}

// Catalog holds all discovered free-model entries.
type Catalog struct {
	Version   int            `json:"version"`
	UpdatedAt time.Time      `json:"updated_at"`
	Entries   []CatalogEntry `json:"entries"`
	// Blocklist contains "provider_id/model_id" pairs that are permanently excluded.
	// Models on this list are removed after every scan (non-existent, chat-incompatible, etc).
	Blocklist []string `json:"blocklist,omitempty"`
	// NoFreeModels lists the providers that marked every model as not free in
	// this scan. KeepUnscanned does not bring their old entries back.
	NoFreeModels []string `json:"-"`
}

// FilterBlocklisted removes any entry whose "provider_id/model_id" appears in Blocklist.
func (c *Catalog) FilterBlocklisted() {
	if len(c.Blocklist) == 0 {
		return
	}
	blocked := make(map[string]struct{}, len(c.Blocklist))
	for _, b := range c.Blocklist {
		blocked[b] = struct{}{}
	}
	var kept []CatalogEntry
	for _, e := range c.Entries {
		if _, bad := blocked[e.ProviderID+"/"+e.ModelID]; !bad {
			kept = append(kept, e)
		}
	}
	c.Entries = kept
}

// Block adds a "provider_id/model_id" key to the blocklist if not already present.
func (c *Catalog) Block(providerID, modelID string) {
	key := providerID + "/" + modelID
	for _, b := range c.Blocklist {
		if b == key {
			return
		}
	}
	c.Blocklist = append(c.Blocklist, key)
}

// ByProvider returns all entries for the given provider.
func (c *Catalog) ByProvider(providerID string) []CatalogEntry {
	var out []CatalogEntry
	for _, e := range c.Entries {
		if e.ProviderID == providerID {
			out = append(out, e)
		}
	}
	return out
}

// Find returns the entry for a given provider+model pair, or nil.
func (c *Catalog) Find(providerID, modelID string) *CatalogEntry {
	for i := range c.Entries {
		e := &c.Entries[i]
		if e.ProviderID == providerID && e.ModelID == modelID {
			return e
		}
	}
	return nil
}

// MarkNeedsReverification flags a model for reverification (e.g. after a 429).
func (c *Catalog) MarkNeedsReverification(providerID, modelID string) {
	for i := range c.Entries {
		if c.Entries[i].ProviderID == providerID && c.Entries[i].ModelID == modelID {
			c.Entries[i].NeedsReverification = true
			return
		}
	}
}

// FreeEntries returns the free entries that can answer a chat request.
// Non-chat models are skipped here too, so a catalog written before a filter
// existed never routes a chat request to an embedder or a safety classifier.
func (c *Catalog) FreeEntries() []CatalogEntry {
	var out []CatalogEntry
	for _, e := range c.Entries {
		if e.IsFree && IsChatModel(e.ModelID) {
			out = append(out, e)
		}
	}
	return out
}

// KeepUnscanned copies entries from prev for every provider that has no
// entries in c (scan failed, key missing, provider down). It returns the IDs
// of the providers that were carried forward. Used by scheduled scans that may
// not have keys for every provider, so a partial scan never wipes models.
// Providers in c.NoFreeModels are not carried forward: their scan worked.
func (c *Catalog) KeepUnscanned(prev *Catalog) []string {
	if prev == nil {
		return nil
	}
	scanned := make(map[string]bool)
	for _, e := range c.Entries {
		scanned[e.ProviderID] = true
	}
	for _, id := range c.NoFreeModels {
		scanned[id] = true
	}
	var kept []string
	seen := make(map[string]bool)
	for _, e := range prev.Entries {
		if scanned[e.ProviderID] {
			continue
		}
		if !seen[e.ProviderID] {
			seen[e.ProviderID] = true
			kept = append(kept, e.ProviderID)
		}
		c.Entries = append(c.Entries, e)
	}
	return kept
}

// nonChatPatterns match model IDs that cannot answer a chat request: embeddings,
// rerankers, speech, image generation and safety classifiers (which return a score).
var nonChatPatterns = []string{
	"embed", "rerank", "image", "vision-only",
	"tts", "stt", "whisper", "orpheus", "transcribe",
	// Voyage AI models are all embeddings or rerankers (voyage-3,
	// voyage-code-2, …) — UnoRouter lists them with a :free suffix.
	"voyage",
	// BGE (BAAI General Embedding) models, likewise :free on UnoRouter.
	"bge",
	"guard",
	// Gemini media and agent models listed alongside chat models
	"nano-banana", "lyria", "robotics", "computer-use", "deep-research",
	"antigravity", // Interactions API only, no chat completions
	// Music generation (Suno), listed as free models by Api.Airforce
	"suno",
	// OCR models need Mistral's OCR endpoint; chat answers 400 "Invalid model"
	"ocr",
}

// IsChatModel reports whether a model ID looks like it answers chat requests.
func IsChatModel(modelID string) bool {
	lower := strings.ToLower(modelID)
	for _, p := range nonChatPatterns {
		if strings.Contains(lower, p) {
			return false
		}
	}
	return true
}
