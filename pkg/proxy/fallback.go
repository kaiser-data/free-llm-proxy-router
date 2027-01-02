package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/ratelimit"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/reliability"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/strategy"
)

// FallbackChain manages the ordered provider fallback logic.
//
// Fallback order:
//  1. OpenRouter with models[] array (native intra-provider fallback)
//  2. Groq (service_tier only if configured; free orgs reject "auto")
//  3. Gemini (4-dimensional rate limit check)
//  4. Remaining providers (sorted by strategy)
//  5. OpenRouter with model: "openrouter/free" (ultimate fallback)
//
// Special cases:
//   - HuggingFace 503+loading: wait estimated_time, retry SAME provider
//   - Cerebras: pre-emptive slowdown if remaining-requests < 2
type FallbackChain struct {
	Cfg      *config.Config
	Strategy strategy.Strategy
	Catalog  *catalog.Catalog
	// Free is Catalog.FreeEntries() computed once per catalog load and shared
	// by every request; it must not be modified. Nil computes it per call.
	Free               []catalog.CatalogEntry
	RateLimiter        *ratelimit.GlobalTracker
	GeminiTracker      *ratelimit.GeminiTracker
	ReliabilityTracker *reliability.Tracker
	HTTPClient         *http.Client
	// Filters drop candidates that cannot serve the request (proxy.filters),
	// built once per config load. Nil filters nothing.
	Filters strategy.Filters
	// Stream asks providers for SSE. A provider's stream is committed to the
	// client at its first content chunk; everything before that still falls
	// back. Gemini is always buffered (its thoughts are stripped from the
	// full body).
	Stream bool
	// Signatures caches Gemini thought signatures across requests; see
	// gemini_signatures.go. Shared from the Server, never per-request.
	Signatures *thoughtSignatureCache
	// ErrorLog records failed upstream calls (proxy.error_log). Nil is off.
	ErrorLog *errorLog
	// Stats counts upstream calls for /stats. Shared from the Server; nil
	// counts nothing.
	Stats *stats
}

// Request is the parsed incoming chat-completions request.
type Request struct {
	Model     string           `json:"model"`
	Messages  []map[string]any `json:"messages"`
	Stream    bool             `json:"stream,omitempty"`
	MaxTokens int              `json:"max_tokens,omitempty"`
	// Raw holds the original request body for passthrough.
	Raw map[string]any `json:"-"`
	// direct holds the calls to a pinned model that got no answer before the
	// chain took over; nil otherwise.
	direct *silentCalls
	// directCalls is how many calls the direct route made before the chain
	// took over. They count for X-Fallback-Attempts, not for max_attempts.
	directCalls int
}

// Response wraps an upstream HTTP response.
type Response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
	// UsedModel is the model that actually served the request (from response body).
	UsedModel string
	// Attempts is the number of upstream calls the chain made for this
	// request, the answering one included (see X-Fallback-Attempts).
	Attempts int

	// stream is set when the provider answered with SSE and content is
	// flowing; Body is then unused and the caller must write or Close it.
	stream *upstreamStream

	// The bools sit together so they share one 8-byte word: the struct
	// stays at 80 bytes, one allocation size class, with Attempts added.

	// Truncated marks an empty finish_reason=length reply returned only because
	// nothing better answered; it must not be cached.
	Truncated bool
	// emptyStream: the provider's stream ended without any content.
	emptyStream bool
	// bodyChecked/emptyBody: callProvider already parsed a buffered 200
	// body (once, for both UsedModel and emptiness).
	bodyChecked, emptyBody bool
}

// isEmpty reports whether a 200 carries no usable completion.
func (r *Response) isEmpty() bool {
	switch {
	case r.emptyStream:
		return true
	case r.stream != nil:
		return false
	case r.bodyChecked:
		return r.emptyBody
	}
	return isEmptyCompletion(r.Body)
}

// Close releases a committed upstream stream, if any.
func (r *Response) Close() {
	if r != nil && r.stream != nil {
		r.stream.Close()
	}
}

// withRequestTimeout applies fallback.request_timeout to ctx.
func (fc *FallbackChain) withRequestTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if d := fc.Cfg.Fallback.RequestTimeout; d > 0 {
		return context.WithTimeout(ctx, d)
	}
	return context.WithCancel(ctx)
}

// Execute runs the fallback chain for the given request.
// Returns the first successful response or an error if all providers fail.
func (fc *FallbackChain) Execute(ctx context.Context, req Request) (*Response, error) {
	ctx, cancel := fc.withRequestTimeout(ctx)
	resp, err := fc.execute(ctx, req)
	if resp != nil && resp.stream != nil {
		// The request deadline keeps bounding the stream; it ends with it.
		resp.stream.onClose(cancel)
	} else {
		cancel()
	}
	return resp, err
}

func (fc *FallbackChain) execute(ctx context.Context, req Request) (*Response, error) {
	freeEntries := fc.Free
	if freeEntries == nil {
		freeEntries = fc.Catalog.FreeEntries()
	}
	stratReq := strategy.Request{
		Messages:              req.Messages,
		EstimatedPromptTokens: estimateTokens(req.Messages),
		MaxTokens:             req.MaxTokens,
		Stream:                req.Stream,
		Model:                 req.Model,
		HasTools:              hasTools(req.Raw),
	}
	est := stratReq.EstimatedPromptTokens

	// Filters drop models that cannot serve the request before ranking. If
	// none is left, only the openrouter/free router below can still answer.
	// Filters with fall_through that fit no model are off: active lacks them.
	candidates, active := fc.Filters.Apply(stratReq, freeEntries)
	filteredOut := len(candidates) == 0 && len(freeEntries) > 0
	if filteredOut {
		log.Printf("fallback: filters %v left no candidate model", active.Names())
	}

	ranked := fc.Strategy.Rank(stratReq, candidates, nil)
	maxAttempts := fc.Cfg.Fallback.MaxAttempts
	if maxAttempts < 0 {
		maxAttempts = 5
	}
	// maxAttempts == 0 means infinite (no limit)

	// Try one model per provider in ranked order.
	//
	// Key invariant: once a provider fails at provider level, ALL remaining
	// entries for it are skipped, and model-level failures are capped at
	// fallback.max_models_per_provider (default 3; 0 or negative walks every
	// ranked model). The cap keeps a large provider (NVIDIA NIM, 70+ models)
	// from using up maxAttempts before Groq, Cerebras or Gemini.
	//
	// OpenRouter is called once, with all its ranked models in a models[]
	// array (native fallback), at the position of its best-ranked entry, so a
	// strategy that ranks Groq or Cerebras first gets them first.
	maxPerProvider := fc.Cfg.Fallback.MaxModelsPerProvider
	if maxPerProvider <= 0 {
		maxPerProvider = len(ranked) + 1 // unlimited: walk every ranked model
	}
	attempts := 0
	providersTried := 0 // different providers that failed a call, for min_providers
	openRouterTried := false
	failedProviders := make(map[string]bool)
	providerTries := make(map[string]int)
	var tooLong map[string]int  // provider → context window the prompt did not fit
	var lastTruncated *Response // empty finish_reason=length reply, used only if nothing better answers
	// If every upstream call rejected the request itself (400/413/422), the
	// client gets that rejection, not a retryable 503: retrying cannot help.
	//
	// Only when that is certain: a provider skipped for cooldown or quota
	// might have accepted the request, so then one provider's 400 (its own
	// quirk) stays a 503 unless a second provider rejected the request too.
	var lastRejection *Response
	otherFailures, skipped := false, false
	rejectedBy := map[string]bool{}
	var silent silentCalls
	if req.direct != nil {
		silent = *req.direct
	}
	noteFailure := func(providerID string, res attemptResult) {
		if res.calls == 0 {
			skipped = true // cooldown, local quota, every key rejected
			return
		}
		if isRequestRejection(res.resp) {
			lastRejection = res.resp
			rejectedBy[providerID] = true
		} else {
			otherFailures = true
		}
	}
	for _, r := range ranked {
		if maxAttempts > 0 && attempts >= maxAttempts {
			if providersTried >= fc.Cfg.Fallback.MinProviders {
				break
			}
			if providerTries[r.ProviderID] > 0 {
				continue // had its turn; the extra calls are for new providers
			}
		}
		if failedProviders[r.ProviderID] || req.direct.includes(r.ProviderID, r.ModelID) {
			continue
		}
		if window, ok := tooLong[r.ProviderID]; ok && contextWindow(r) <= window {
			continue // not known to be larger than the model that refused
		}
		modelID := r.ModelID
		body := (map[string]any)(nil)
		if r.ProviderID == "openrouter" {
			if openRouterTried {
				continue
			}
			openRouterTried = true
			orModels := fc.availableModels("openrouter", ranked, req.direct)
			if len(orModels) == 0 {
				continue
			}
			// Provider: OpenRouter
			// The free tier accepts at most 3 items in the models[] array
			// (400 "'models' array must have 3 items or fewer").
			// Last verified: 2026-11-20
			if len(orModels) > openRouterModelsArrayLimit {
				orModels = orModels[:openRouterModelsArrayLimit]
			}
			modelID = orModels[0]
			body = fc.buildBody("openrouter", req.Raw, modelID)
			body["models"] = orModels
		} else {
			body = fc.buildBody(r.ProviderID, req.Raw, modelID)
		}

		res := fc.attempt(ctx, r.ProviderID, modelID, body, est)
		attempts += res.calls
		silent.note(fc, r.ProviderID, modelID, res)
		if res.err != nil {
			silent.settle(fc)
			return nil, res.err // request deadline or client gone
		}
		if res.outcome != outSuccess {
			noteFailure(r.ProviderID, res)
		}
		switch res.outcome {
		case outSuccess:
			res.resp.Attempts = attempts
			return res.resp, nil
		case outSkipModel:
			continue
		case outUnreachable:
			// Costs no quota and little time, so it does not use up an
			// attempt: a network that blocks some providers must still get
			// to the ones it lets through.
			if maxAttempts > 0 {
				maxAttempts++
			}
			failedProviders[r.ProviderID] = true
			continue
		case outSkipProvider, outProviderFail:
			failedProviders[r.ProviderID] = true
			if res.outcome == outProviderFail && providerTries[r.ProviderID] == 0 {
				providersTried++
			}
			continue
		case outEmpty:
			if isEmptyTruncated(res.resp.Body) {
				lastTruncated = res.resp
			}
		}
		if res.resp != nil && res.resp.StatusCode == http.StatusBadRequest && isTooLong400(res.resp.Body) {
			if tooLong == nil {
				tooLong = make(map[string]int)
			}
			tooLong[r.ProviderID] = contextWindow(r)
		}
		// outModelFail / outEmpty / outSilent: try the provider's next model.
		// OpenRouter has had its one models[] call; it does not count as failed,
		// so that openrouter/free below can still answer.
		if providerTries[r.ProviderID] == 0 {
			providersTried++
		}
		providerTries[r.ProviderID]++
		if r.ProviderID != "openrouter" && providerTries[r.ProviderID] >= maxPerProvider {
			failedProviders[r.ProviderID] = true
		}
	}

	// Ultimate fallback: OpenRouter's free router picks any free model. It
	// runs even after maxAttempts, as the one designed last resort.
	//
	// The filters judge it like any model. It has no context window or
	// supported_parameters, so it runs only where the filters keep unknowns.
	if fc.findProvider("openrouter") != nil && !failedProviders["openrouter"] &&
		active.Keeps(stratReq, openRouterFreeEntry) {
		log.Printf("fallback: trying openrouter/free ultimate fallback")
		body := OpenRouterFreeRouterRequest(fc.buildBody("openrouter", req.Raw, "openrouter/free"))
		if stratReq.HasTools && len(fc.Filters) > 0 {
			requireParameters(body)
		}
		res := fc.attempt(ctx, "openrouter", "openrouter/free", body, est)
		attempts += res.calls
		silent.note(fc, "openrouter", "openrouter/free", res)
		if res.err != nil {
			silent.settle(fc)
			return nil, res.err
		}
		if res.outcome == outSuccess {
			res.resp.Attempts = attempts
			return res.resp, nil
		}
		noteFailure("openrouter", res)
	}

	if lastTruncated != nil {
		lastTruncated.Truncated = true
		lastTruncated.Attempts = attempts
		return lastTruncated, nil
	}
	if lastRejection != nil && !otherFailures && (!skipped || len(rejectedBy) >= 2) {
		lastRejection.Attempts = attempts
		return lastRejection, nil
	}
	if silent.settle(fc) {
		return nil, errOffline
	}
	if filteredOut {
		return nil, fmt.Errorf("%w (filters: %v)", strategy.ErrNoCandidates, active.Names())
	}
	if fc.Cfg.Fallback.MaxAttempts == 0 {
		return nil, fmt.Errorf("all providers exhausted (unlimited attempts)")
	}
	return nil, fmt.Errorf("all providers exhausted after %d attempts", attempts)
}

// contextWindow is a ranked model's context window, 0 if unknown.
func contextWindow(r strategy.RankedEntry) int {
	if r.Entry == nil {
		return 0
	}
	return r.Entry.ContextWindow
}

// openRouterFreeEntry stands for the openrouter/free router when the filters
// judge it: it picks the model itself, so nothing about it is known.
var openRouterFreeEntry = catalog.CatalogEntry{ProviderID: "openrouter", ModelID: "openrouter/free", IsFree: true}

// requireParameters asks OpenRouter to route only to providers that support
// every request parameter, so a tool request is not silently answered by a
// provider that ignores the tools.
func requireParameters(body map[string]any) {
	prov, _ := body["provider"].(map[string]any)
	prov = copyMap(prov) // the client's own provider object stays untouched
	prov["require_parameters"] = true
	body["provider"] = prov
}

// availableModels returns a provider's ranked models that are not on cooldown,
// without those the direct route just asked in vain (tried, may be nil).
func (fc *FallbackChain) availableModels(providerID string, ranked []strategy.RankedEntry, tried *silentCalls) []string {
	var out []string
	for _, m := range fc.collectProviderModels(providerID, ranked) {
		if !fc.RateLimiter.IsOnCooldown(providerID+"/"+m) && !tried.includes(providerID, m) {
			out = append(out, m)
		}
	}
	return out
}

// outcome says what one attempt on a provider/model means for the chain.
type outcome int

const (
	outSkipModel    outcome = iota // not called: this model is unavailable (cooldown, local quota)
	outSkipProvider                // not called: the whole provider is unavailable
	outSuccess                     // a usable completion
	outEmpty                       // 200 without content: try another model
	outModelFail                   // this model failed; the provider's other models may answer
	outProviderFail                // the provider rejects this request or is unusable: skip it
	outSilent                      // no HTTP response: who is to blame is settled later (silentCalls)
	outUnreachable                 // like outSilent, but the provider was never reached: skip it
)

type attemptResult struct {
	resp    *Response
	outcome outcome
	calls   int   // upstream calls made (counted against max_attempts)
	err     error // set only when ctx ended; the chain must stop
}

// cooldownKey is the rate-limit cooldown key for one model on one key slot.
// With a single key it is "provider/model", so a model-wide cooldown (404)
// and a 429 share the key.
func cooldownKey(providerID, modelID string, slot, numKeys int) string {
	if numKeys <= 1 {
		return providerID + "/" + modelID
	}
	return fmt.Sprintf("%s/%s#%d", providerID, modelID, slot+1)
}

// attempt is the single path every upstream chat call goes through — the
// strategy chain, OpenRouter's models[] call and the direct-model route:
// admit (cooldowns, local quotas, spacing) → reserve → call → record outcome.
//
// A 429 cools down only the key slot that hit it, so the same model is tried
// again right away on the next free key slot.
func (fc *FallbackChain) attempt(ctx context.Context, providerID, modelID string, body map[string]any, estTokens int) attemptResult {
	providerCfg := fc.findProvider(providerID)
	if providerCfg == nil {
		return attemptResult{outcome: outSkipProvider}
	}
	// A skip for a cooldown is not logged: the start of the cooldown was, and
	// it would repeat on every request until the end.
	if fc.RateLimiter.IsOnCooldown(providerID) {
		return attemptResult{outcome: outSkipProvider}
	}
	if fc.RateLimiter.IsOnCooldown(providerID + "/" + modelID) {
		return attemptResult{outcome: outSkipModel}
	}

	keys := providerCfg.AllKeys()
	numSlots := len(keys)
	if numSlots == 0 {
		numSlots = 1 // keyless provider (local Ollama) or no key configured
	}
	calls := 0
	var last attemptResult
	triedSlot := false
	for i := 0; i < numSlots; i++ {
		slot := i // fill keys in order; a slot on cooldown is skipped without a call
		if fc.RateLimiter.IsOnCooldown(cooldownKey(providerID, modelID, slot, len(keys))) ||
			fc.RateLimiter.IsOnCooldown(authCooldownKey(providerID, slot, len(keys))) {
			continue
		}
		triedSlot = true
		callCfg := *providerCfg
		if len(keys) > 0 {
			// Always send the chosen key, so a config with only KEY_2 set works.
			callCfg.APIKey = keys[slot]
			callCfg.APIKeyEnv = ""
		}
		res := fc.callOnce(ctx, callCfg, providerID, modelID, body, estTokens)
		calls += res.calls
		res.calls = calls
		if isKeyRejection(res.resp) {
			// A rejected key says nothing about the provider's other keys:
			// cool down this key for every model and try the next one.
			fc.RateLimiter.SetCooldown(authCooldownKey(providerID, slot, len(keys)), time.Now().Add(authCooldown))
			log.Printf("fallback: %s auth error %d on key slot %d — key cooldown %s", providerID, res.resp.StatusCode, slot+1, authCooldown)
			last = res
			continue
		}
		if isUnpaidAccount(res.resp) {
			// Same for a key whose account cannot pay, but with a longer rest:
			// only the account's owner can change that.
			fc.RateLimiter.SetCooldown(authCooldownKey(providerID, slot, len(keys)), time.Now().Add(paymentCooldown))
			log.Printf("fallback: %s account on key slot %d has no paid access — key cooldown %s", providerID, slot+1, paymentCooldown)
			last = res
			continue
		}
		if res.outcome != outModelFail || res.resp == nil || res.resp.StatusCode != http.StatusTooManyRequests {
			return res
		}
		// 429: cool down this key slot only and try the next one.
		fc.cooldown429(providerID, modelID, slot, len(keys), res.resp)
		if len(keys) > 1 {
			log.Printf("fallback: %s/%s rate limited on key slot %d — trying next key", providerID, modelID, slot+1)
		}
		last = res
	}
	if !triedSlot {
		if fc.allKeysRejected(providerID, numSlots, len(keys)) {
			return attemptResult{outcome: outSkipProvider}
		}
		return attemptResult{outcome: outSkipModel}
	}
	return last
}

// allKeysRejected reports whether every key slot of a provider is cooling down
// after a 401/403 or an unpaid account's 402, so the provider can be skipped without walking its models.
func (fc *FallbackChain) allKeysRejected(providerID string, numSlots, numKeys int) bool {
	for slot := 0; slot < numSlots; slot++ {
		if !fc.RateLimiter.IsOnCooldown(authCooldownKey(providerID, slot, numKeys)) {
			return false
		}
	}
	return true
}

// authCooldownKey is the cooldown key for a key slot whose key was rejected
// (401/403) or whose account cannot pay (402). It spans all models. With a single key it is the provider itself,
// so a provider whose only key is bad sits out entirely.
func authCooldownKey(providerID string, slot, numKeys int) string {
	if numKeys <= 1 {
		return providerID
	}
	return fmt.Sprintf("%s#key%d", providerID, slot+1)
}

// cooldown429 puts a model's key slot on cooldown after a 429, or a wider
// scope when the provider's quirks say the quota is wider (see
// rateLimitScope).
func (fc *FallbackChain) cooldown429(providerID, modelID string, slot, numKeys int, resp *Response) {
	waitDur, scope := quirksFor(providerID).rateLimitCooldown(providerID, resp)
	until := time.Now().Add(waitDur)
	switch scope {
	case scopeProvider:
		fc.RateLimiter.SetCooldown(providerID, until)
		log.Printf("fallback: %s rate limited on every key — provider cooldown %s", providerID, waitDur.Round(time.Second))
	case scopeKeySlotAllModels:
		fc.RateLimiter.SetCooldown(cooldownKey(providerID, modelID, slot, numKeys), until)
		n := 1
		if fc.Catalog != nil {
			for _, e := range fc.Catalog.ByProvider(providerID) {
				if e.ModelID != modelID {
					fc.RateLimiter.SetCooldown(cooldownKey(providerID, e.ModelID, slot, numKeys), until)
					n++
				}
			}
		}
		log.Printf("fallback: %s quota spent on key slot %d — cooling %d models for %s", providerID, slot+1, n, waitDur.Round(time.Second))
	default:
		key := cooldownKey(providerID, modelID, slot, numKeys)
		fc.RateLimiter.SetCooldown(key, until)
		log.Printf("fallback: %s rate limited — cooldown %s", key, waitDur.Round(time.Second))
	}
}

// callOnce makes one upstream call with a fixed key and classifies it.
// Provider-specific steps come from quirksFor; the failure handling from
// classifyFailure.
func (fc *FallbackChain) callOnce(ctx context.Context, callCfg config.ProviderConfig, providerID, modelID string, body map[string]any, estTokens int) attemptResult {
	q := quirksFor(providerID)
	keepReservation := false
	if q.admit != nil {
		release, skip := q.admit(ctx, fc.quirkEnv(), modelID, estTokens)
		if skip != nil {
			return *skip
		}
		if release != nil {
			defer func() {
				if !keepReservation {
					release()
				}
			}()
		}
	}

	resp, err := fc.callProvider(ctx, callCfg, body)
	calls := 1
	if err == nil && q.retryWait != nil {
		if wait := q.retryWait(resp); wait > 0 {
			log.Printf("fallback: %s/%s not ready, retrying in %s", providerID, modelID, wait)
			if serr := sleepCtx(ctx, wait); serr != nil {
				return attemptResult{calls: calls, err: serr}
			}
			resp, err = fc.callProvider(ctx, callCfg, body)
			calls++
		}
	}
	if ctx.Err() != nil {
		// Deadline or client went away; not the provider's fault.
		resp.Close()
		return attemptResult{calls: calls, err: ctx.Err()}
	}

	if err == nil && resp.StatusCode == http.StatusOK {
		keepReservation = true
		// Counted per model per day; this is what usage.json persists.
		fc.RateLimiter.Provider(providerID).RecordRequest(q.usageModelFor(modelID, resp))
		if q.onSuccess != nil {
			q.onSuccess(fc.quirkEnv(), resp)
		}
		if resp.isEmpty() {
			// Reasoning models (gpt-oss) can spend a small max_tokens budget on
			// hidden reasoning, and some free endpoints return 200 with nothing
			// in it. Neither is an answer: try another model.
			log.Printf("fallback: %s/%s returned an empty completion — trying next model", providerID, modelID)
			return attemptResult{resp: resp, outcome: outEmpty, calls: calls}
		}
		fc.ReliabilityTracker.Record(providerID, true)
		return attemptResult{resp: resp, outcome: outSuccess, calls: calls}
	}

	if resp == nil {
		// The caller's silentCalls decides about penalties: this may be the
		// model, its provider or our own network.
		out, reason := outSilent, "no answer — walking on"
		if connectFailed(err) {
			out, reason = outUnreachable, "unreachable — skipping provider"
		}
		fc.ErrorLog.record(providerID, modelID, body, estTokens, nil, err, reason)
		log.Printf("fallback: %s/%s %s%s", providerID, modelID, reason, upstreamErrSnippet(nil, err))
		return attemptResult{outcome: out, calls: calls}
	}

	v := classifyFailure(resp)
	fc.applyPenalty(providerID, modelID, v)
	fc.ErrorLog.record(providerID, modelID, body, estTokens, resp, err, v.reason)
	if resp.StatusCode != http.StatusTooManyRequests {
		// A 429 is logged by cooldown429 once its cooldown is known.
		log.Printf("fallback: %s/%s %s%s", providerID, modelID, v.reason, upstreamErrSnippet(resp, err))
	}
	return attemptResult{resp: resp, outcome: v.outcome, calls: calls}
}

// applyPenalty cools the model down and counts the failure against its
// provider, as the verdict says.
func (fc *FallbackChain) applyPenalty(providerID, modelID string, v failureVerdict) {
	if v.modelCooldown > 0 {
		fc.RateLimiter.SetCooldown(providerID+"/"+modelID, time.Now().Add(v.modelCooldown))
	}
	if v.countFailure {
		fc.ReliabilityTracker.Record(providerID, false)
		if v.coolIfUnreliable && fc.ReliabilityTracker.ShouldCooldown(providerID) {
			fc.RateLimiter.SetCooldown(providerID, time.Now().Add(unreliableProviderCooldown))
			log.Printf("fallback: %s reliability below 50%% — short cooldown", providerID)
		}
	}
}

func (fc *FallbackChain) callProvider(ctx context.Context, cfg config.ProviderConfig, body map[string]any) (*Response, error) {
	fc.Stats.attempt()
	// The provider timeout bounds a buffered answer, and a stream only up to
	// its first content chunk: once tokens flow, a long answer from a slow
	// model may take longer, and the request deadline bounds it instead.
	parent := ctx
	ctx, cancelCall := context.WithCancel(ctx)
	stopTimer := func() bool { return true }
	providerTimeout, _ := time.ParseDuration(cfg.Timeout)
	if providerTimeout > 0 {
		stopTimer = time.AfterFunc(providerTimeout, cancelCall).Stop
	}
	// fallback.first_token_timeout: a shorter bound on a stream's wait for
	// its first content chunk, restarted by every reasoning chunk (a model
	// that thinks is not stalled). Only for streams, since a buffered answer
	// has no first token to watch, and only if shorter than the provider
	// timeout, which bounds the same wait. No closure escapes unless it is on.
	var firstToken *time.Timer
	var progress func()
	ft := fc.Cfg.Fallback.FirstTokenTimeout
	if ft > 0 && body["stream"] == true && (providerTimeout <= 0 || ft < providerTimeout) {
		firstToken = time.AfterFunc(ft, cancelCall)
		progress = func() { firstToken.Reset(ft) }
	}
	// firstTokenFired is known once the timer has been stopped (or failed to).
	firstTokenFired := func() bool { return firstToken != nil && !firstToken.Stop() }
	stopTimers := func() bool {
		if firstTokenFired() {
			stopTimer()
			return false
		}
		firstToken = nil // stopped in time; a later stop must not read as fired
		return stopTimer()
	}
	committed := false
	defer func() {
		if !committed {
			stopTimers()
			cancelCall()
		}
	}()
	// A transport error caused by one of our timers says which one fired
	// (the bare error is just "context canceled"). Error path only.
	withCause := func(err error) error {
		if err == nil || ctx.Err() == nil || parent.Err() != nil {
			return err
		}
		if firstTokenFired() {
			return fmt.Errorf("no first token within %s", ft)
		}
		if providerTimeout > 0 {
			return fmt.Errorf("provider timeout %s", providerTimeout)
		}
		return err
	}
	endpoint := strings.TrimRight(cfg.BaseURL, "/") + "/chat/completions"

	data, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encoding request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	h, v := cfg.ResolvedAuth()
	if v != "" && v != "Bearer " {
		req.Header.Set(h, v)
	}
	for k, val := range cfg.ExtraHeaders {
		req.Header.Set(k, val)
	}

	if body["stream"] == true {
		req.Header.Set("Accept", "text/event-stream")
	}

	resp, err := fc.HTTPClient.Do(req)
	if err != nil {
		return nil, withCause(err)
	}
	defer func() {
		if !committed {
			resp.Body.Close()
		}
	}()
	if resp.StatusCode == http.StatusOK && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		out, err := peekStream(resp.StatusCode, resp.Header, resp.Body, progress)
		if err != nil || out.stream == nil {
			return out, withCause(err)
		}
		// Committed: the stream owns the connection; the timeouts end.
		if !stopTimers() {
			// A timeout fired just as the first chunk came in: the call's
			// context is already cancelled.
			return nil, withCause(context.DeadlineExceeded)
		}
		committed = true
		out.stream.onClose(func() { resp.Body.Close() })
		out.stream.onClose(cancelCall)
		return out, nil
	}

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading response: %w", err)
	}
	if int64(len(respBody)) > maxResponseBytes {
		// A chat answer this large is not one the proxy should hold in
		// memory on a 512 MB board; the chain moves on to the next provider.
		return nil, fmt.Errorf("response exceeds %d MB", maxResponseBytes>>20)
	}

	if cfg.ID == "gemini" && resp.StatusCode == http.StatusOK {
		respBody = StripGeminiThoughts(respBody)
		// Remember tool-call thought signatures so later turns of the same
		// session can replay them even if the client strips extra_content.
		if n := captureGeminiThoughtSignatures(respBody, fc.Signatures); n > 0 {
			log.Printf("gemini: captured %d thought signature(s) from response", n)
		}
	}

	out := &Response{
		StatusCode: resp.StatusCode,
		Header:     resp.Header,
		Body:       respBody,
	}
	if resp.StatusCode == http.StatusOK {
		// One parse for the model that answered (OpenRouter fills it in) and
		// for whether there is any output.
		out.UsedModel, out.emptyBody = parseCompletion(respBody)
		out.bodyChecked = true
	}
	return out, nil
}

func (fc *FallbackChain) findProvider(id string) *config.ProviderConfig {
	return findProviderCfg(fc.Cfg, id)
}

func (fc *FallbackChain) collectProviderModels(providerID string, ranked []strategy.RankedEntry) []string {
	var models []string
	for _, r := range ranked {
		if r.ProviderID == providerID {
			models = append(models, r.ModelID)
		}
	}
	return models
}

// anthropicOnlyFields are request fields specific to the Anthropic Messages API
// that are not part of the OpenAI spec and will cause 400 errors on other providers.
var anthropicOnlyFields = []string{
	"promptcachekey",
	"prompt_cache_key",
	"thinking",
	"betas",
}

// groqRejectedAssistantFields are fields that reasoning models on other
// providers return on assistant messages and clients replay, but that Groq
// rejects with a 400 ("property 'reasoning_content' is unsupported",
// verified 2026-12-12). Groq accepts "reasoning", so that one stays.
var groqRejectedAssistantFields = []string{
	"reasoning_content",
	"reasoning_details",
	"annotations",
}

// stripAssistantFields deletes fields from every assistant message in
// place. Callers pass buildBody's private copy of the messages.
func stripAssistantFields(body map[string]any, fields []string) {
	msgs, _ := body["messages"].([]any)
	for _, m := range msgs {
		msg, ok := m.(map[string]any)
		if !ok || msg["role"] != "assistant" {
			continue
		}
		for _, f := range fields {
			delete(msg, f)
		}
	}
}

func (fc *FallbackChain) buildBody(providerID string, raw map[string]any, modelID string) map[string]any {
	body := copyMap(raw)
	// copyMap is shallow: body["messages"] would still alias the client's
	// parsed request, and every provider attempt builds from the same raw.
	// Without a private copy, a transform that writes into a message (a
	// tool-call rewrite for one provider's quirk, say) leaks into the next
	// provider's attempt and mutates the caller's request in place.
	if msgs, ok := body["messages"].([]any); ok {
		body["messages"] = deepCopySlice(msgs)
	}
	body["model"] = modelID
	if fc.Stream && providerID != "gemini" {
		body["stream"] = true
	} else {
		// Buffered: the chain parses the JSON answer. stream_options is only
		// valid with stream:true and strict backends reject it otherwise.
		delete(body, "stream")
		delete(body, "stream_options")
	}

	// Strip Anthropic-specific fields that other providers reject with 400.
	for _, f := range anthropicOnlyFields {
		delete(body, f)
	}

	normalizeMaxTokens(body)

	// Apply max_tokens_cap from strategy_overrides if the strategy has one configured
	// and the client hasn't already requested fewer tokens.
	if fc.Strategy != nil {
		if overrides, ok := fc.Cfg.Proxy.StrategyOverrides[fc.Strategy.Name()]; ok {
			if capRaw, ok := overrides["max_tokens_cap"]; ok {
				cap, _ := toInt(capRaw)
				if cap > 0 {
					current, _ := toInt(body["max_tokens"])
					if current == 0 || current > cap {
						body["max_tokens"] = cap
					}
				}
			}
		}
	}

	// Provider-native service tier (e.g. Groq), only when explicitly configured:
	// Groq rejects service_tier "auto" for free-tier orgs with a 400.
	if pc := fc.findProvider(providerID); pc != nil && pc.NativeFeatures.ServiceTier != "" {
		body["service_tier"] = pc.NativeFeatures.ServiceTier
	}

	if providerID == "groq" {
		stripAssistantFields(body, groqRejectedAssistantFields)
	}

	// Gemini 3.x rejects replayed tool-call history that lacks thought
	// signatures (opencode and other OpenAI clients strip them). Re-inject
	// what earlier Gemini responses carried; see gemini_signatures.go.
	if providerID == "gemini" {
		fromCache, sentinel := injectGeminiThoughtSignatures(body, fc.Signatures)
		if fromCache+sentinel > 0 {
			log.Printf("gemini thought signatures: %d from cache, %d sentinel", fromCache, sentinel)
		}
	}
	return body
}

// maxResponseBytes caps a buffered upstream body (an answer or an error),
// like maxRequestBodyBytes caps the client's. A var so tests can lower it.
var maxResponseBytes int64 = 16 << 20

const (
	// openRouterModelsArrayLimit caps the native-fallback models[] array:
	// the OpenRouter free tier rejects more with 400 ("'models' array must
	// have 3 items or fewer"). Verified 2026-11-20.
	openRouterModelsArrayLimit = 3
	// transportModelCooldown cools a model that was asked but never answered
	// (timeout, connection lost), so one hung model costs its timeout once
	// per window instead of stalling every walk. Not applied when the network
	// itself looks down (see silentCalls).
	transportModelCooldown = 5 * time.Minute
	// unreachableCooldown applies to a provider that cannot be reached while
	// another one answers. It is short because asking again costs at most
	// connectTimeout.
	unreachableCooldown = 30 * time.Second
	// min429Cooldown floors the 429 cooldown when the provider sent no
	// retry hint (no Retry-After, no reset header) and the chain had to
	// guess. The guess is 5s, so a model that had just spent its per-minute
	// window was retried within the same minute and burned more attempts.
	// 30s matches the RPM-window semantics. An explicit provider hint is
	// always honored as-is, so a per-second tier still waits only 1-2s.
	min429Cooldown = 30 * time.Second
	// zeroQuotaCooldown applies when a 429 reports a quota "limit: 0": the
	// model is listed but not on the free tier, so retrying soon is pointless.
	zeroQuotaCooldown = 24 * time.Hour
	// missingModelCooldown applies when a provider returns 404 for a model.
	missingModelCooldown = time.Hour
	// badRequestCooldown applies to a model whose 400 names the model itself
	// (see isModelSpecific400).
	badRequestCooldown = time.Hour
	// authCooldown applies to a key slot (or a single-key provider) after 401/403.
	authCooldown = 10 * time.Minute
	// paymentCooldown applies after a 402: to the key slot when the account
	// cannot pay at all, otherwise to the model. Only the account's owner can
	// change that, so retrying sooner is pointless.
	paymentCooldown = time.Hour
	// consentCooldown applies to a model whose upstream provider awaits the
	// account's consent (Provider: UnoRouter, 403 consent_required). Consent
	// is given by a human on the provider's site, so retrying sooner than an
	// hour cannot succeed; the model stays cataloged for after consenting.
	consentCooldown = time.Hour
	// serverErrorCooldown applies to a model after a 5xx.
	serverErrorCooldown = 30 * time.Second
)

// upstreamErrSnippet returns a short " (...)" suffix describing why an upstream
// call failed, for the normal log. The text of a rejected request is left out,
// because providers quote the request in it; proxy.error_log has it.
func upstreamErrSnippet(resp *Response, err error) string {
	if err != nil {
		return printable(fmt.Sprintf(" (%v)", err))
	}
	if resp == nil || len(resp.Body) == 0 {
		return ""
	}
	if resp.StatusCode == http.StatusBadRequest || isRequestRejection(resp) {
		return " (see proxy.error_log for the text)"
	}
	msg := strings.Join(strings.Fields(string(resp.Body)), " ")
	if len(msg) > 200 {
		msg = msg[:200] + "…"
	}
	return " (" + printable(msg) + ")"
}

// printable replaces every character that is not printable, and every byte
// that is not UTF-8, with "?". The text comes from a provider: escape codes
// in it would drive the terminal that shows the log (clear it, retitle it,
// recolour what follows).
func printable(s string) string {
	s = strings.ToValidUTF8(s, "?") // also mends a character cut in half above
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return strings.Map(func(r rune) rune {
				if unicode.IsPrint(r) {
					return r
				}
				return '?'
			}, s)
		}
	}
	return s // the usual case: nothing to replace, nothing allocated
}

// estimateTokens gives a rough token count for a message list (4 chars ≈ 1 token).
// It counts text only, in both forms of content: a string or a list of parts.
func estimateTokens(msgs []map[string]any) int {
	total := 0
	for _, m := range msgs {
		switch content := m["content"].(type) {
		case string:
			total += len(content) / 4
		case []any:
			n := 0
			for _, p := range content {
				part, _ := p.(map[string]any)
				text, _ := part["text"].(string)
				n += len(text)
			}
			total += n / 4
		}
	}
	return total
}

// normalizeMaxTokens collapses the two OpenAI max-token spellings into
// "max_tokens". Clients on newer OpenAI SDKs send "max_completion_tokens",
// sometimes alongside "max_tokens"; Gemini's OpenAI-compatible endpoint
// rejects a body carrying both with a 400. When both are set, max_tokens wins.
func normalizeMaxTokens(m map[string]any) {
	v, has := m["max_completion_tokens"]
	if !has {
		return
	}
	if _, hasTokens := m["max_tokens"]; !hasTokens {
		m["max_tokens"] = v
	}
	delete(m, "max_completion_tokens")
}

// hasTools reports whether the request carries tool definitions.
func hasTools(raw map[string]any) bool {
	if raw == nil {
		return false
	}
	tools, ok := raw["tools"]
	if !ok {
		return false
	}
	switch t := tools.(type) {
	case []any:
		return len(t) > 0
	case []map[string]any:
		return len(t) > 0
	}
	return false
}

// toInt converts a JSON (float64) or YAML (int) number to int. Request bodies
// mix both once agent-profile defaults/overrides from the config are applied.
func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	}
	return 0, false
}

// isEmptyTruncated reports whether a chat completion has no usable output
// because it hit max_tokens: empty content, no tool calls, finish_reason "length".
func isEmptyTruncated(body []byte) bool {
	var parsed struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content   *string `json:"content"`
				ToolCalls []any   `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(body, &parsed) != nil || len(parsed.Choices) == 0 {
		return false
	}
	c := parsed.Choices[0]
	empty := c.Message.Content == nil || strings.TrimSpace(*c.Message.Content) == ""
	return c.FinishReason == "length" && empty && len(c.Message.ToolCalls) == 0
}

// sleepCtx waits for d or until ctx ends, whichever comes first.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// isEmptyCompletion reports whether a 200 body is not a usable chat
// completion: unparseable, without choices, or where no choice carries text
// content, tool calls or a function call. Reasoning-only output does not count.
// Adapted from PR #16 by BenediktChlopik.
func isEmptyCompletion(body []byte) bool {
	_, empty := parseCompletion(body)
	return empty
}

// parseCompletion reads, in one pass over a buffered 200 body, the model
// that answered and whether the body is empty (see isEmptyCompletion).
func parseCompletion(body []byte) (model string, empty bool) {
	var c struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content      any   `json:"content"`
				ToolCalls    []any `json:"tool_calls"`
				FunctionCall any   `json:"function_call"`
			} `json:"message"`
			Text string `json:"text"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &c); err != nil {
		return "", true
	}
	for _, ch := range c.Choices {
		m := ch.Message
		if len(m.ToolCalls) > 0 || m.FunctionCall != nil {
			return c.Model, false
		}
		if strings.TrimSpace(ch.Text) != "" || hasContent(m.Content) {
			return c.Model, false
		}
	}
	return c.Model, true
}

// hasContent reports whether a message "content" value (a string or an array
// of parts) holds anything beyond whitespace.
func hasContent(v any) bool {
	switch c := v.(type) {
	case string:
		return strings.TrimSpace(c) != ""
	case []any:
		for _, part := range c {
			m, ok := part.(map[string]any)
			if !ok {
				continue
			}
			if t, isText := m["text"].(string); isText {
				if strings.TrimSpace(t) != "" {
					return true
				}
			} else if len(m) > 0 {
				return true // non-text part (image, audio, ...)
			}
		}
	}
	return false
}
