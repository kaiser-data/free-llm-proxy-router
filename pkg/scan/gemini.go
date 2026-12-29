package scan

// Provider: Google AI Studio (Gemini)
// Docs: https://ai.google.dev/gemini-api/docs/models
//       https://ai.google.dev/gemini-api/docs/rate-limits
// Last verified: 2026-02-28
// Free tier: available per model (RPM/TPM/RPD/IPM per model); limits cut Dec 2025
// Auth: x-goog-api-key header (NOT Authorization: Bearer)
// Discovery: GET /v1beta/models (different base URL from inference)
// Note: supportedGenerationMethods must include "generateContent"
// Note: RPD resets at midnight Pacific Time

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
)

// GeminiScanner discovers chat-capable free models from Google AI Studio.
type GeminiScanner struct {
	Client *http.Client
}

type geminiModelsResponse struct {
	Models        []geminiModel `json:"models"`
	NextPageToken string        `json:"nextPageToken"`
}

type geminiModel struct {
	Name                       string   `json:"name"` // "models/gemini-1.5-flash"
	BaseModelID                string   `json:"baseModelId"`
	Version                    string   `json:"version"`
	DisplayName                string   `json:"displayName"`
	Description                string   `json:"description"`
	InputTokenLimit            int      `json:"inputTokenLimit"`
	OutputTokenLimit           int      `json:"outputTokenLimit"`
	SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
}

// geminiDiscoveryBase is the discovery endpoint (different from inference base URL).
const geminiDiscoveryBase = "https://generativelanguage.googleapis.com"

func (s *GeminiScanner) ScanFreeModels(ctx context.Context, cfg config.ProviderConfig) ([]catalog.CatalogEntry, error) {
	// Use the discovery endpoint from config or the default
	discoveryURL := geminiDiscoveryBase + "/v1beta/models"
	if cfg.Discovery.ModelsEndpoint != "" {
		discoveryURL = cfg.Discovery.ModelsEndpoint
	}

	// The key goes in the x-goog-api-key header, never the URL: Go's
	// *url.Error includes the full URL, and scan errors are logged.
	// Use ResolvedAPIKey so dotenv-loaded values are picked up.
	apiKey := cfg.ResolvedAPIKey()

	var allModels []geminiModel
	pageToken := ""

	for {
		reqURL := discoveryURL
		if pageToken != "" {
			reqURL += "?pageToken=" + url.QueryEscape(pageToken)
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
		if err != nil {
			return nil, fmt.Errorf("building gemini request: %w", err)
		}
		if apiKey != "" {
			req.Header.Set("x-goog-api-key", apiKey)
		}

		resp, err := s.Client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("gemini models request: %w", err)
		}

		body, err := readList(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("reading gemini response: %w", err)
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("gemini models: status %d: %s", resp.StatusCode, errSnippet(body))
		}

		var gr geminiModelsResponse
		if err := json.Unmarshal(body, &gr); err != nil {
			return nil, fmt.Errorf("parsing gemini models: %w", err)
		}

		allModels = append(allModels, gr.Models...)
		if gr.NextPageToken == "" {
			break
		}
		pageToken = gr.NextPageToken
	}

	var entries []catalog.CatalogEntry
	for _, m := range allModels {
		if !supportsGenerateContent(m.SupportedGenerationMethods) {
			continue
		}
		// Normalise the model ID: strip "models/" prefix
		modelID := strings.TrimPrefix(m.Name, "models/")
		if modelID == "" {
			continue
		}
		// Skip paid-only and non-chat models (image, music, speech, robotics…)
		if isGeminiPaidOnly(modelID) || isNonChatModel(modelID) {
			continue
		}

		contextWindow := m.InputTokenLimit
		entries = append(entries, catalog.CatalogEntry{
			ProviderID:     cfg.ID,
			ModelID:        modelID,
			IsFree:         true,
			TierType:       "free",
			ContextWindow:  contextWindow,
			DiscoveredAt:   time.Now(),
			LastVerifiedAt: time.Now(),
		})
	}
	return entries, nil
}

func supportsGenerateContent(methods []string) bool {
	for _, m := range methods {
		if m == "generateContent" {
			return true
		}
	}
	return false
}

// isGeminiPaidOnly returns true for model IDs that require billing.
// This is a conservative heuristic; run free-llm-scan probe to confirm.
func isGeminiPaidOnly(modelID string) bool {
	lower := strings.ToLower(modelID)
	for _, skip := range []string{"ultra", "bison", "gecko"} {
		if strings.Contains(lower, skip) {
			return true
		}
	}
	return false
}
