package selector

import (
	"slices"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/models"
)

// Evaluating an expression for every model on every request cost ~7x the
// whole request. But almost nothing an expression reads changes between two
// requests: the model fields only change with the catalog, the success rate
// only for the provider that was just called. So each agent keeps its last
// ranking of the catalog, and a request evaluates again only what changed.

// catalogBase is the list of free entries the rankings are kept for.
type catalogBase struct{ entries []catalog.CatalogEntry }

// SetCatalog tells the engine which free entries requests will rank, and
// ranks them once for the default agent. Call it on every catalog load.
// Entries must not change afterwards. Rank also takes other lists; those it
// does not find in the catalog are evaluated from scratch.
func (e *Engine) SetCatalog(free []catalog.CatalogEntry) {
	e.base.Store(&catalogBase{entries: free})
	e.warm()
}

// warm ranks the catalog for the default agent, so the first request after a
// catalog or config load finds a ranking.
func (e *Engine) warm() {
	if b := e.base.Load(); b != nil {
		e.Rank("default", Request{}, b.entries)
	}
}

// requestKey holds the request fields the agent's selectors read; the others
// stay zero, so they never cause a new evaluation.
type requestKey struct {
	promptTokens, maxTokens int
	stream, hasTools        bool
	model                   string
}

func (a *agent) requestKey(req *Request) requestKey {
	var k requestKey
	if a.reads["PromptTokens"] {
		k.promptTokens = req.EstimatedPromptTokens
	}
	if a.reads["MaxTokens"] {
		k.maxTokens = req.MaxTokens
	}
	if a.reads["Stream"] {
		k.stream = req.Stream
	}
	if a.reads["HasTools"] {
		k.hasTools = req.HasTools
	}
	if a.reads["Model"] {
		k.model = req.Model
	}
	return k
}

// providerInput is what an expression can read about a provider.
type providerInput struct {
	id                string
	success, headroom float64
}

// memo is one agent's ranking of the whole catalog. It is never changed once
// stored, so requests share it without a lock.
type memo struct {
	base      *catalogBase
	key       requestKey
	providers []providerInput
	provider  []int32   // per entry: index into providers
	score     []float64 // per entry
	kept      []bool    // per entry: no selector dropped it
	// ranked are the kept entries, best first; pos holds their catalog index.
	ranked []RankedEntry
	pos    []int32
}

func (e *Engine) providerInput(ag *agent, id string) providerInput {
	p := providerInput{id: id}
	if ag.needSuccess {
		p.success = e.opts.successRate(id)
	}
	if ag.needHeadroom {
		p.headroom = e.opts.rateHeadroom(id)
	}
	return p
}

// memoFor returns the agent's ranking of base for this request, evaluating
// only the entries whose inputs changed since the last one.
func (e *Engine) memoFor(ag *agent, req *Request, base *catalogBase) *memo {
	key := ag.requestKey(req)
	old := ag.memo.Load()
	if old == nil || old.base != base || old.key != key {
		old = nil
	}

	var providers []providerInput
	var changed []bool // per provider; nil means all
	var index []int32
	if old != nil {
		index = old.provider
		for i, p := range old.providers {
			now := e.providerInput(ag, p.id)
			if now == p {
				continue
			}
			if changed == nil {
				providers = slices.Clone(old.providers)
				changed = make([]bool, len(providers))
			}
			providers[i], changed[i] = now, true
		}
		if changed == nil {
			return old
		}
	} else {
		byID := map[string]int32{}
		index = make([]int32, len(base.entries))
		for i := range base.entries {
			id := base.entries[i].ProviderID
			n, ok := byID[id]
			if !ok {
				n = int32(len(providers))
				byID[id] = n
				providers = append(providers, e.providerInput(ag, id))
			}
			index[i] = n
		}
	}

	m := &memo{base: base, key: key, providers: providers, provider: index}
	if old != nil {
		m.score, m.kept = slices.Clone(old.score), slices.Clone(old.kept)
	} else {
		m.score, m.kept = make([]float64, len(base.entries)), make([]bool, len(base.entries))
	}
	env := requestEnv(req)
	nKept := 0
	for i := range base.entries {
		if p := index[i]; changed == nil || changed[p] {
			ent := &base.entries[i]
			m.score[i], m.kept[i] = 0, false
			if ent.IsFree {
				fillEnv(&env, ag, ent, providers[p])
				m.score[i], _, m.kept[i] = evaluateBatch(&env, ag.sels)
			}
		}
		if m.kept[i] {
			nKept++
		}
	}

	m.pos = make([]int32, 0, nKept)
	for i, k := range m.kept {
		if k {
			m.pos = append(m.pos, int32(i))
		}
	}
	slices.SortFunc(m.pos, func(a, b int32) int {
		switch x, y := m.score[a], m.score[b]; {
		case x < y:
			return -1
		case x > y:
			return 1
		}
		return int(a - b) // ties keep catalog order
	})
	m.ranked = make([]RankedEntry, len(m.pos))
	for n, i := range m.pos {
		ent := &base.entries[i]
		m.ranked[n] = RankedEntry{Entry: ent, Score: m.score[i], ProviderID: ent.ProviderID, ModelID: ent.ModelID}
	}
	ag.memo.Store(m)
	return m
}

// members marks which of the catalog's entries are in the list, which must be
// the catalog with some entries left out, as the filters make it. ok is false
// for any other list. all reports that nothing was left out.
func (b *catalogBase) members(list []catalog.CatalogEntry) (in []bool, all, ok bool) {
	if len(list) == len(b.entries) && (len(list) == 0 || &list[0] == &b.entries[0]) {
		return nil, true, true
	}
	if len(list) >= len(b.entries) {
		return nil, false, false
	}
	in = make([]bool, len(b.entries))
	n := 0
	for i := range b.entries {
		if n == len(list) {
			break
		}
		if x, y := &b.entries[i], &list[n]; x.ModelID == y.ModelID && x.ProviderID == y.ProviderID {
			in[i] = true
			n++
		}
	}
	return in, false, n == len(list)
}

func requestEnv(req *Request) Env {
	return Env{
		PromptTokens: req.EstimatedPromptTokens,
		MaxTokens:    req.MaxTokens,
		Stream:       req.Stream,
		HasTools:     req.HasTools,
		Model:        req.Model,
	}
}

// fillEnv sets the candidate fields of env. Those that cost something to
// find out are only set when a selector of the agent reads them.
func fillEnv(env *Env, ag *agent, ent *catalog.CatalogEntry, p providerInput) {
	size := ent.ParamScale()
	env.ParamsB = size.Effective
	if env.ParamsB == 0 {
		env.ParamsB = size.Billions
	}
	env.Provider = ent.ProviderID
	env.ModelID = ent.ModelID
	env.Free = ent.IsFree
	env.Tier = ent.TierType
	env.Context = ent.ContextWindow
	env.SizeClass = string(models.ClassifyTier(size))
	env.Meta = ent.Metadata
	env.SuccessRate = p.success
	env.RateHeadroom = p.headroom
	if ag.needCaps {
		caps := ent.Capabilities()
		env.Caps = make([]string, len(caps))
		for i, c := range caps {
			env.Caps[i] = string(c)
		}
	}
	if ag.needFamily {
		env.Family = models.DetectFamily(ent.ModelID)
	}
	if ag.needTools {
		env.ToolsSupported = toolsSupported(ent)
	}
}
