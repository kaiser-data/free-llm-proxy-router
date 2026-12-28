package proxy

import (
	"encoding/json"
	"net/http"
	"sort"
	"sync/atomic"
	"time"
)

// stats counts what the proxy did since it started, for GET /stats. Every
// count is one atomic add, so the request path allocates nothing for it.
type stats struct {
	requests  atomic.Int64 // chat requests with a valid JSON body
	cacheHits atomic.Int64
	attempts  atomic.Int64 // calls sent to providers
	fallbacks atomic.Int64 // requests answered, but not by the first call
	errors    atomic.Int64 // requests that ended in an error status
}

// attempt counts one upstream call. A nil stats counts nothing.
func (st *stats) attempt() {
	if st != nil {
		st.attempts.Add(1)
	}
}

// done counts the end of a request that a provider's response settles.
func (st *stats) done(resp *Response) {
	switch {
	case resp.StatusCode != http.StatusOK:
		st.errors.Add(1)
	case resp.Attempts > 1:
		st.fallbacks.Add(1)
	}
}

type statsReply struct {
	UptimeSeconds int64 `json:"uptime_seconds"`
	Requests      int64 `json:"requests"`
	CacheHits     int64 `json:"cache_hits"`
	Attempts      int64 `json:"attempts"`
	Fallbacks     int64 `json:"fallbacks"`
	Errors        int64 `json:"errors"`
	// Providers lists the ones that can be used: enabled, with a key.
	Providers []providerStats `json:"providers"`
	// Cooldowns maps what is resting now to the end of the rest: a provider,
	// "provider/model", or one key slot of either ("#2", "#key2").
	Cooldowns map[string]time.Time `json:"cooldowns"`
}

type providerStats struct {
	ID string `json:"id"`
	// SuccessRate is the moving average the router itself ranks by; null
	// until the provider has been rated.
	SuccessRate *float64 `json:"success_rate"`
	OnCooldown  bool     `json:"on_cooldown"` // the provider as a whole
}

// handleStats serves the counters since start plus the current provider state
// as plain JSON. All the work is done here, when somebody asks.
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	out := statsReply{
		UptimeSeconds: int64(time.Since(s.started).Seconds()),
		Requests:      s.stats.requests.Load(),
		CacheHits:     s.stats.cacheHits.Load(),
		Attempts:      s.stats.attempts.Load(),
		Fallbacks:     s.stats.fallbacks.Load(),
		Errors:        s.stats.errors.Load(),
		Providers:     []providerStats{},
		Cooldowns:     s.rateLimiter.ActiveCooldowns(),
	}
	rates := map[string]float64{}
	for _, p := range s.reliabilityTracker.All() {
		rates[p.ProviderID] = p.SuccessRate
	}
	cfg := s.config()
	for i := range cfg.Providers {
		id := cfg.Providers[i].ID
		if findProviderCfg(cfg, id) == nil {
			continue
		}
		p := providerStats{ID: id}
		if rate, ok := rates[id]; ok {
			p.SuccessRate = &rate
		}
		_, p.OnCooldown = out.Cooldowns[id]
		out.Providers = append(out.Providers, p)
	}
	sort.Slice(out.Providers, func(i, j int) bool { return out.Providers[i].ID < out.Providers[j].ID })

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(out)
}
