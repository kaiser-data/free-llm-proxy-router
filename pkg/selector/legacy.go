package selector

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/models"
)

// ConfigFor builds the engine config for a loaded proxy config: the selector
// sections of its file, plus the older strategy settings, which keep working
// by changing the preset of that strategy:
//
//   - proxy.similar.model_family
//   - proxy.strategy_overrides.long_context (small_prompt_quality_first,
//     small_prompt_threshold)
//   - providers[gemini].preferred_volume_model
//
// A selector of the same name in the selectors: block still wins.
func ConfigFor(cfg *config.Config) (*Config, error) {
	out, err := BuildConfig(cfg.File, cfg.Proxy.Strategy)
	if err != nil {
		return nil, err
	}
	out.presets = map[string]SelectorEntry{}
	if family := cfg.Proxy.Similar["model_family"]; family != "" {
		out.presets["similar"] = similarPreset(family)
	}
	for _, p := range cfg.Providers {
		if p.ID == "gemini" && p.PreferredVolumeModel != "" {
			out.presets["volume"] = volumePreset(p.PreferredVolumeModel)
		}
	}
	lc := cfg.Proxy.StrategyOverrides["long_context"]
	if on, _ := lc["small_prompt_quality_first"].(bool); on {
		threshold, _ := lc["small_prompt_threshold"].(int)
		if threshold <= 0 {
			threshold = defaultSmallPromptThreshold
		}
		out.presets["long_context"] = longContextPreset(threshold)
	}
	return out, nil
}

// similarPreset ranks models of one family first: the family in the model ID,
// or detected from it.
func similarPreset(family string) SelectorEntry {
	q := strconv.Quote(strings.ToLower(family))
	return SelectorEntry{Expr: fmt.Sprintf(`lower(ModelID) contains %s ? 1.5 : (lower(Family) == %s ? 1.2 : 5.0)`, q, q)}
}

// volumePreset ranks by daily request limits: the preferred Gemini model,
// other Gemini flash models, any Gemini, Groq, OpenRouter, then the rest by
// size.
func volumePreset(gemini string) SelectorEntry {
	return SelectorEntry{Expr: fmt.Sprintf(`Provider == "gemini" ? (lower(ModelID) contains %s ? 1.0 : (lower(ModelID) contains "flash" ? 2.0 : 3.0)) : (Provider == "groq" ? 4.0 : (Provider == "openrouter" ? 5.0 : 6.0 + ParamsB/1000.0))`,
		strconv.Quote(strings.ToLower(gemini)))}
}

// defaultSmallPromptThreshold is the estimated prompt size up to which a
// prompt counts as small when small_prompt_threshold is not set.
const defaultSmallPromptThreshold = 4096

// longContextPreset ranks the largest context window first, and a window too
// small for prompt + max_tokens last. With a threshold above 0, prompts up to
// that size rank the strongest model first instead.
//
// It reads the prompt size, so unlike the other presets it is evaluated for
// every model on every request with another size.
func longContextPreset(threshold int) SelectorEntry {
	return SelectorEntry{Expr: fmt.Sprintf(`LongContextScore(ModelID, Context, ParamsB, Caps, PromptTokens, MaxTokens, %d)`, threshold)}
}

// LongContextScore is the long_context ranking (lower = better).
func LongContextScore(modelID string, context int, paramsB float64, caps []string, prompt, maxTokens, smallPrompt int) float64 {
	tier := ContextTier(context)
	if context == 0 && HasCap(caps, string(models.CapLongContext)) {
		tier = 2.5
	}
	if need := prompt + maxTokens; need > 0 && context > 0 && context < need {
		return tier + 1000 // cannot hold the request: below every model that can
	}
	code, lite, size := HasCap(caps, string(models.CapCode)), isLiteVariant(modelID), ClassifyTier(paramsB)

	if prompt > 0 && prompt <= smallPrompt {
		// Strongest model first, then the smaller window, which saves the
		// large ones for the requests only they can hold.
		rank := 1.0
		if code {
			rank = 0
		}
		switch size {
		case "tiny":
			rank = 4
		case "small":
			rank = 2
		case "performance":
			rank = 0
		}
		if lite {
			rank++
		}
		window := 0.5
		if context > 0 {
			window = float64(context) / 1_000_000
		}
		return rank*10 + window
	}

	// Within a tier, stronger models first. The sum stays below half the
	// smallest gap between tiers, so it never moves a model across one.
	adj := 0.0
	if lite {
		adj += 0.15
	}
	if code {
		adj -= 0.1
	}
	switch size {
	case "tiny":
		adj += 0.15
	case "small":
		adj += 0.05
	case "performance":
		adj -= 0.05
	}
	return tier + min(max(adj, -0.2), 0.2)
}

// isLiteVariant reports whether "lite" is a whole part of the model ID
// ("flash-lite"), not of a longer word ("satellite").
func isLiteVariant(modelID string) bool {
	parts := strings.FieldsFunc(modelID, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
	})
	for _, p := range parts {
		if strings.EqualFold(p, "lite") {
			return true
		}
	}
	return false
}
