// Package ratelimit implements provider-specific rate limit extraction and tracking.
package ratelimit

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// RateLimitInfo is the unified rate limit state extracted from a provider response.
type RateLimitInfo struct {
	// RetryAfterMs is how many milliseconds to wait before retrying.
	RetryAfterMs int64
	// ResetTimestamp is a Unix timestamp (seconds) when the limit resets (Gemini, Cerebras).
	ResetTimestamp int64
	// RemainingRequests is the count of remaining allowed requests in the current window.
	RemainingRequests int
	// RemainingTokens is the count of remaining tokens in the current window.
	RemainingTokens int
	// CerebrasTokResetMs is the fractional-seconds token-bucket reset time (Cerebras only).
	CerebrasTokResetMs int64
	// GeminiErrorType is "RESOURCE_EXHAUSTED" when Gemini signals a quota error.
	GeminiErrorType string
	// IsRPDExhausted is true when a daily quota is exhausted (requires midnight-PT wait).
	IsRPDExhausted bool
	// IsDailyLimitExhausted is true when an account-level daily quota is used
	// up (e.g. OpenRouter free tier) and the reset timestamp applies to every
	// model of the provider, not just the one that got the 429.
	IsDailyLimitExhausted bool
	// GroqResetRequests is the parsed Go-duration form of x-ratelimit-reset-requests.
	GroqResetRequests time.Duration
	// GroqResetTokens is the parsed Go-duration form of x-ratelimit-reset-tokens.
	GroqResetTokens time.Duration
}

// ExtractRateLimitInfo reads all known rate-limit headers from a response and
// returns a unified RateLimitInfo. Provider-specific logic is centralised here.
//
// Provider: OpenRouter
// Docs: https://openrouter.ai/docs/faq
// Last verified: 2026-11-20
// Free tier: 50 req/day (1000 with $10+ balance)
// Auth: Authorization: Bearer (standard)
// Special headers: HTTP-Referer, X-Title required
// On 429: NO Retry-After; x-ratelimit-reset is a MILLISECOND epoch of the
// reset (e.g. 1795219200000 = next 00:00 UTC for the daily free-tier quota),
// and the body says "free-models-per-day" with
// metadata.limit_source=openrouter_free_tier_daily when the daily quota is
// spent — the cooldown then applies to every model of the account.
//
// Provider: Groq
// Docs: https://console.groq.com/docs/rate-limits
// Last verified: 2026-12-27
// Free tier: all models, per-model RPM/TPM/TPD limits
// Auth: Authorization: Bearer (standard)
// Special headers: x-ratelimit-{remaining,reset}-requests (always per day) and
// -tokens (always per minute) on every response, resets as Go duration
// strings; Retry-After (seconds) on 429 only
//
// Provider: Gemini
// Docs: https://ai.google.dev/gemini-api/docs/rate-limits
// Last verified: 2026-02-28
// Free tier: RPM/TPM/RPD/IPM per model; limits cut Dec 2025
// Auth: x-goog-api-key header (NO Bearer prefix)
// Special headers: X-RateLimit-Reset (unix ts), Retry-After; body has RESOURCE_EXHAUSTED
//
// Provider: Cerebras
// Docs: https://inference-docs.cerebras.ai/support/rate-limits
// Last verified: 2026-02-28
// Free tier: RPS-limited (not RPM); headers on every response
// Auth: Authorization: Bearer (standard)
// Special headers: x-ratelimit-reset-tokens (fractional float seconds), all others int
//
// Provider: Mistral
// Docs: https://docs.mistral.ai/api/
// Last verified: 2026-02-28
// Free tier: none for the API since about Nov 2026; workspace-level limits
// Auth: Authorization: Bearer (standard)
// Special headers: Retry-After on 429
//
// Provider: Cohere
// Docs: https://docs.cohere.com/reference/rate-limits
// Last verified: 2026-02-28
// Free tier: 1000 req/month (Trial key), monthly reset
// Auth: Authorization: Bearer (standard)
// Special headers: Retry-After; required Cohere-Version header on all requests
//
// Provider: Together AI
// Docs: https://docs.together.ai/docs/rate-limits
// Last verified: 2026-02-28
// Free tier: $25 credit (credit-based, not traditional free tier)
// Auth: Authorization: Bearer (standard)
// Special headers: Retry-After on 429
//
// Provider: DeepSeek
// Docs: https://platform.deepseek.com/docs
// Last verified: 2026-02-28
// Free tier: ~$5 credit (credit-based)
// Auth: Authorization: Bearer (standard)
// Special headers: Retry-After on 429; reasoning_content field in response
//
// Provider: NVIDIA NIM
// Docs: https://docs.api.nvidia.com/nim/reference/limits
// Last verified: 2026-02-28
// Free tier: ~1000 credits on signup; 40 RPM hard limit
// Auth: Authorization: Bearer (standard)
// Special headers: Retry-After on 429
//
// Provider: HuggingFace
// Docs: https://huggingface.co/docs/api-inference/quicktour
// Last verified: 2026-02-28
// Free tier: 300 calls/hour/token; 503+loading = cold start (retry, don't skip)
// Auth: Authorization: Bearer (standard)
// Special headers: none; 503+body "loading" signals cold start
func ExtractRateLimitInfo(providerID string, headers http.Header, body []byte) RateLimitInfo {
	info := RateLimitInfo{
		RemainingRequests: -1,
		RemainingTokens:   -1,
	}

	// Universal: Retry-After (present in most providers on 429)
	if ra := headers.Get("Retry-After"); ra != "" {
		if secs, err := strconv.ParseInt(strings.TrimSpace(ra), 10, 64); err == nil {
			info.RetryAfterMs = secs * 1000
		}
	}

	// Universal: remaining counts when present
	if rem := headers.Get("X-RateLimit-Remaining"); rem != "" {
		if n, err := strconv.Atoi(rem); err == nil {
			info.RemainingRequests = n
		}
	}

	switch strings.ToLower(providerID) {
	case "gemini":
		extractGeminiHeaders(&info, headers, body)
	case "cerebras":
		extractCerebrasHeaders(&info, headers)
	case "groq":
		extractGroqHeaders(&info, headers)
	case "openrouter":
		extractOpenRouterHeaders(&info, headers, body)
	}

	return info
}

// extractOpenRouterHeaders processes OpenRouter-specific 429 indicators.
// The daily free-tier 429 carries no Retry-After; x-ratelimit-reset is the
// reset time as a millisecond epoch (next 00:00 UTC for the daily quota).
func extractOpenRouterHeaders(info *RateLimitInfo, headers http.Header, body []byte) {
	if reset := headers.Get("x-ratelimit-reset"); reset != "" {
		if ms, err := strconv.ParseInt(strings.TrimSpace(reset), 10, 64); err == nil {
			info.ResetTimestamp = ms / 1000
			diff := ms - time.Now().UnixMilli()
			if diff > info.RetryAfterMs {
				info.RetryAfterMs = diff
			}
		}
	}

	// Same rule as Gemini: a reset more than an hour out means a daily quota,
	// which is account-wide — every model of the provider must sit out.
	if info.RetryAfterMs > 60*60*1000 || strings.Contains(string(body), "free-models-per-day") {
		info.IsDailyLimitExhausted = true
		if info.RetryAfterMs <= 0 {
			// Body-only daily 429 (no x-ratelimit-reset header): the free
			// tier resets at the next 00:00 UTC — wait for the reset, not
			// the short default backoff.
			now := time.Now().UTC()
			next := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)
			info.ResetTimestamp = next.Unix()
			info.RetryAfterMs = next.Sub(now).Milliseconds()
		}
	}
}

// extractGeminiHeaders processes Gemini-specific 429 indicators.
func extractGeminiHeaders(info *RateLimitInfo, headers http.Header, body []byte) {
	// Gemini error body: {"error": {"status": "RESOURCE_EXHAUSTED", "details": [...]}}
	if strings.Contains(string(body), "RESOURCE_EXHAUSTED") {
		info.GeminiErrorType = "RESOURCE_EXHAUSTED"
	}

	// Parse retryDelay from details array if present
	// "details": [{"@type": "...RetryInfo", "retryDelay": "30s"}]
	var errWrap struct {
		Error struct {
			Details []struct {
				Type       string `json:"@type"`
				RetryDelay string `json:"retryDelay"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &errWrap) == nil {
		for _, d := range errWrap.Error.Details {
			if strings.Contains(d.Type, "RetryInfo") && d.RetryDelay != "" {
				if dur, err := time.ParseDuration(d.RetryDelay); err == nil {
					ms := dur.Milliseconds()
					if ms > info.RetryAfterMs {
						info.RetryAfterMs = ms
					}
				}
			}
		}
	}

	// X-RateLimit-Reset: unix timestamp
	if reset := headers.Get("X-RateLimit-Reset"); reset != "" {
		if ts, err := strconv.ParseInt(strings.TrimSpace(reset), 10, 64); err == nil {
			info.ResetTimestamp = ts
			nowMs := time.Now().UnixMilli()
			resetMs := ts * 1000
			if resetMs > nowMs {
				diff := resetMs - nowMs
				if diff > info.RetryAfterMs {
					info.RetryAfterMs = diff
				}
			}
		}
	}

	// If the reset is more than 60 minutes away, it's an RPD exhaustion.
	// Wait until midnight Pacific Time, not just 60s.
	if info.RetryAfterMs > 60*60*1000 {
		info.IsRPDExhausted = true
	}

	// Remaining request count
	if rem := headers.Get("X-RateLimit-Remaining"); rem != "" {
		if n, err := strconv.Atoi(rem); err == nil {
			info.RemainingRequests = n
		}
	}
}

// extractCerebrasHeaders processes Cerebras-specific headers.
func extractCerebrasHeaders(info *RateLimitInfo, headers http.Header) {
	// x-ratelimit-reset-tokens is a fractional float (seconds)
	if tokenReset := headers.Get("x-ratelimit-reset-tokens"); tokenReset != "" {
		if secs, err := strconv.ParseFloat(strings.TrimSpace(tokenReset), 64); err == nil {
			info.CerebrasTokResetMs = int64(secs * 1000)
		}
	}
	// Use token reset if larger than standard Retry-After
	if info.CerebrasTokResetMs > info.RetryAfterMs {
		info.RetryAfterMs = info.CerebrasTokResetMs
	}

	// Remaining requests (present on every response, not just 429)
	if rem := headers.Get("x-ratelimit-remaining-requests"); rem != "" {
		if n, err := strconv.Atoi(rem); err == nil {
			info.RemainingRequests = n
		}
	}
	if rem := headers.Get("x-ratelimit-remaining-tokens"); rem != "" {
		if n, err := strconv.Atoi(rem); err == nil {
			info.RemainingTokens = n
		}
	}

	// Reset timestamp
	if ts := headers.Get("x-ratelimit-reset-requests"); ts != "" {
		if secs, err := strconv.ParseFloat(strings.TrimSpace(ts), 64); err == nil {
			info.ResetTimestamp = time.Now().Unix() + int64(secs)
		}
	}
}

// extractGroqHeaders processes Groq-specific headers.
// Groq uses Go duration strings like "1m0s" or "6.566s" for reset values.
//
// Both resets come with every answer, whichever limit was hit: the requests
// reset is about the day, the tokens reset about the minute. Retry-After is
// the wait that counts. Without it, only a limit that is used up says how
// long to wait; taking the larger reset kept a model away for hours after a
// per-minute limit.
func extractGroqHeaders(info *RateLimitInfo, headers http.Header) {
	if rem := headers.Get("x-ratelimit-remaining-requests"); rem != "" {
		if n, err := strconv.Atoi(rem); err == nil {
			info.RemainingRequests = n
		}
	}
	if rem := headers.Get("x-ratelimit-remaining-tokens"); rem != "" {
		if n, err := strconv.Atoi(rem); err == nil {
			info.RemainingTokens = n
		}
	}
	if dur, err := time.ParseDuration(headers.Get("x-ratelimit-reset-requests")); err == nil {
		info.GroqResetRequests = dur
	}
	if dur, err := time.ParseDuration(headers.Get("x-ratelimit-reset-tokens")); err == nil {
		info.GroqResetTokens = dur
	}

	if info.RetryAfterMs > 0 {
		return
	}
	if info.RemainingRequests == 0 {
		info.RetryAfterMs = info.GroqResetRequests.Milliseconds()
	}
	if info.RemainingTokens == 0 {
		info.RetryAfterMs = max(info.RetryAfterMs, info.GroqResetTokens.Milliseconds())
	}
}

// WaitDuration returns how long to wait before retrying a request to this provider.
func (r RateLimitInfo) WaitDuration() time.Duration {
	if r.IsRPDExhausted {
		return timeUntilMidnightPT()
	}
	if r.RetryAfterMs > 0 {
		// Add 10% jitter, capped at 5s: jitter exists to avoid thundering-herd
		// retries, but 10% of a multi-hour daily-reset cooldown would keep
		// recovered models blocked for up to an extra hour past the reset.
		jitterMs := r.RetryAfterMs / 10
		if jitterMs > 5_000 {
			jitterMs = 5_000
		}
		if jitterMs > 0 {
			// Use deterministic jitter derived from current nanoseconds
			jitter := time.Duration(time.Now().UnixNano()%jitterMs) * time.Millisecond
			return time.Duration(r.RetryAfterMs)*time.Millisecond + jitter
		}
		return time.Duration(r.RetryAfterMs) * time.Millisecond
	}
	return defaultBackoff()
}

// timeUntilMidnightPT computes the duration until the next midnight in the
// America/Los_Angeles timezone (Pacific Time, which observes PST/PDT).
func timeUntilMidnightPT() time.Duration {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		// Fallback: UTC-8 (PST) if timezone data unavailable
		loc = time.FixedZone("PST", -8*60*60)
	}
	now := time.Now().In(loc)
	midnight := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, loc)
	return time.Until(midnight)
}

// defaultBackoff returns a conservative 5-second backoff for unknown cases.
func defaultBackoff() time.Duration {
	return 5 * time.Second
}
