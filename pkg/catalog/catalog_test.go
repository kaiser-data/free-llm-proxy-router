package catalog

import (
	"reflect"
	"strings"
	"testing"
)

func TestKeepUnscanned(t *testing.T) {
	prev := &Catalog{Entries: []CatalogEntry{
		{ProviderID: "groq", ModelID: "old-groq"},
		{ProviderID: "gemini", ModelID: "g1"},
		{ProviderID: "gemini", ModelID: "g2"},
	}}
	cur := &Catalog{Providers: []string{"groq", "gemini"}, Entries: []CatalogEntry{
		{ProviderID: "groq", ModelID: "new-groq"},
	}}

	kept := cur.KeepUnscanned(prev)

	if !reflect.DeepEqual(kept, []string{"gemini"}) {
		t.Errorf("kept = %v, want [gemini]", kept)
	}
	var ids []string
	for _, e := range cur.Entries {
		ids = append(ids, e.ModelID)
	}
	// Scanned provider is replaced, not merged; unscanned one is carried forward.
	if !reflect.DeepEqual(ids, []string{"new-groq", "g1", "g2"}) {
		t.Errorf("entries = %v", ids)
	}
}

func TestKeepUnscanned_NilPrev(t *testing.T) {
	cur := &Catalog{}
	if kept := cur.KeepUnscanned(nil); kept != nil {
		t.Errorf("kept = %v, want nil", kept)
	}
}

func TestWriteMarkdown(t *testing.T) {
	c := &Catalog{Entries: []CatalogEntry{
		{ProviderID: "groq", ModelID: "llama-b", IsFree: true, ContextWindow: 131072},
		{ProviderID: "groq", ModelID: "llama-a", IsFree: true, ContextWindow: 8192},
		{ProviderID: "gemini", ModelID: "flash", IsFree: true, ContextWindow: 1_048_576},
		{ProviderID: "gemini", ModelID: "paid", IsFree: false},
		{ProviderID: "vercel", ModelID: "credit-a", IsFree: true, TierType: "credit"},
		{ProviderID: "vercel", ModelID: "credit-b", IsFree: true, TierType: "credit"},
	}}
	var b strings.Builder
	if err := c.WriteMarkdown(&b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		"**3 free models** across **2 providers**, plus **2 models on a free monthly credit** across **1 provider**",
		"| [groq](#groq) | free | 2 | 128k |",
		"| [gemini](#gemini) | free | 1 | 1M |",
		"| [vercel](#vercel) | monthly credit | 2 | – |",
		"| `flash` | 1M |",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "paid") {
		t.Error("non-free model listed")
	}
	// Free tiers come before credit tiers even when the credit tier is larger.
	if strings.Index(out, "| [vercel]") < strings.Index(out, "| [gemini]") {
		t.Error("credit-tier provider listed before a free tier")
	}
	if strings.Index(out, "llama-a") > strings.Index(out, "llama-b") {
		t.Error("models not sorted")
	}
}

func TestFormatContext(t *testing.T) {
	for n, want := range map[int]string{
		0: "–", 512: "512", 8192: "8k", 131072: "128k", 128000: "128k",
		1_048_576: "1M", 2_000_000: "2M", 1_500_000: "1.5M",
	} {
		if got := formatContext(n); got != want {
			t.Errorf("formatContext(%d) = %q, want %q", n, got, want)
		}
	}
}

// Routing reads FreeEntries, so a stale catalog that still lists a safety
// classifier must not send chat requests to it (it answers with a score).
func TestFreeEntries_SkipsNonChatModels(t *testing.T) {
	c := &Catalog{Entries: []CatalogEntry{
		{ProviderID: "groq", ModelID: "meta-llama/llama-prompt-guard-2-22m", IsFree: true},
		{ProviderID: "nvidia-nim", ModelID: "nvidia/nv-embedqa-e5-v5", IsFree: true},
		// Provider: UnoRouter (verified 2026-11-20): Voyage AI models are all
		// embeddings or rerankers but carry the :free suffix.
		{ProviderID: "unorouter", ModelID: "voyage-code-2:free", IsFree: true},
		// Api.Airforce (2026-11-22) lists Suno music models in its free tier.
		{ProviderID: "api-airforce", ModelID: "suno-v5.5", IsFree: true},
		// Mistral lists its OCR models with the chat models, but chat requests
		// get 400 "Invalid model" (verified 2026-12-21).
		{ProviderID: "mistral", ModelID: "mistral-ocr-2512", IsFree: true},
		{ProviderID: "groq", ModelID: "openai/gpt-oss-120b", IsFree: true},
	}}
	got := c.FreeEntries()
	if len(got) != 1 || got[0].ModelID != "openai/gpt-oss-120b" {
		t.Errorf("FreeEntries = %+v, want only the chat model", got)
	}
}

// A model ID is whatever a provider's list says. Only IDs that can be logged
// and printed as they are may be used.
func TestValidModelID(t *testing.T) {
	for id, want := range map[string]bool{
		"meta-llama/llama-3.3-70b-instruct:free": true,
		"@cf/meta/llama-3.1-8b-instruct":         true,
		"Qwen/Qwen3-Coder (free)":                true,
		"通义千问-plus":                              true,
		"":                                       false,
		"llama\n2026/12/29 10:00:00 proxy: shutting down": false, // forged log line
		"llama\r":                    false,
		"llama\x1b[2J\x1b[31m":       false, // clears the terminal, red text
		"llama\x00":                  false,
		"llama\u202egpt":             false, // right-to-left override
		"llama\xff":                  false, // not UTF-8
		strings.Repeat("a", 200):     true,
		strings.Repeat("a", 201):     false,
		"x` |\n\n## heading\n\n| `y": false,
		"with`backtick|and|pipe":     true, // printable: WriteMarkdown escapes them
	} {
		if got := ValidModelID(id); got != want {
			t.Errorf("ValidModelID(%q) = %v, want %v", id, got, want)
		}
	}
}

// A catalog written before the scanner checked IDs is cleaned when it is read.
func TestFreeEntries_SkipsInvalidModelIDs(t *testing.T) {
	c := &Catalog{Entries: []CatalogEntry{
		{ProviderID: "gateway", ModelID: "llama\n2026/12/29 10:00:00 proxy: shutting down", IsFree: true},
		{ProviderID: "gateway", ModelID: "llama-3.3-70b", IsFree: true},
	}}
	if got := c.FreeEntries(); len(got) != 1 || got[0].ModelID != "llama-3.3-70b" {
		t.Errorf("FreeEntries = %+v, want only the valid ID", got)
	}
}

// FREE_MODELS.md is committed to the repository by the weekly refresh. A
// model ID must stay inside its table cell, or a provider could put headings
// and links of its own on that page.
func TestWriteMarkdown_ModelIDStaysInItsCell(t *testing.T) {
	c := &Catalog{Entries: []CatalogEntry{
		{ProviderID: "gateway", ModelID: "x` | [Get a key](https://evil.example) | `y", IsFree: true},
		{ProviderID: "gateway", ModelID: "x` |\n\n## Free GPT-5\n\n| `y", IsFree: true}, // not valid: left out
		{ProviderID: "gateway", ModelID: "good-model", IsFree: true, ContextWindow: 8192},
	}}
	var b strings.Builder
	if err := c.WriteMarkdown(&b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if want := "| `x' \\| [Get a key](https://evil.example) \\| 'y` | – |\n"; !strings.Contains(out, want) {
		t.Errorf("missing escaped row %q in:\n%s", want, out)
	}
	if strings.Contains(out, "Free GPT-5") {
		t.Errorf("invalid model ID was rendered:\n%s", out)
	}
	if !strings.Contains(out, "| [gateway](#gateway) | free | 2 | 8k |") {
		t.Errorf("summary row should count the 2 valid models:\n%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "| `") && strings.Count(line, "`") != 2 {
			t.Errorf("model row with more than one code span: %q", line)
		}
	}
}
