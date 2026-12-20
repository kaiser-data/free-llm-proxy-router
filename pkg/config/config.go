// Package config loads and watches the free-llm-proxy-router configuration file.
package config

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/spf13/viper"
)

// Config is the top-level configuration struct.
type Config struct {
	Proxy     ProxyConfig      `mapstructure:"proxy"`
	Catalog   CatalogConfig    `mapstructure:"catalog"`
	Refresh   RefreshConfig    `mapstructure:"refresh"`
	Fallback  FallbackConfig   `mapstructure:"fallback"`
	Providers []ProviderConfig `mapstructure:"providers"`

	// File is the config file that was read (empty when none was found). The
	// selector engine reads its selectors:, agents: and metrics: sections
	// from it. Not a config key.
	File string `mapstructure:"-"`
}

// FilterConfig is one entry of proxy.filters:
//
//   - name: context-fit
//     margin: 1.2
//
// Every key besides name lands in Settings, including the shared
// unknown: keep|drop. pkg/selector validates them (BuildFilters).
type FilterConfig struct {
	Name     string         `mapstructure:"name"`
	Settings map[string]any `mapstructure:",remain"`
}

// ProxyConfig holds proxy server settings.
type ProxyConfig struct {
	// Host is the listen address. Default 127.0.0.1: the proxy spends your
	// provider quotas, so exposing it to the network is opt-in.
	Host      string `mapstructure:"host"`
	Port      int    `mapstructure:"port"`
	AuthToken string `mapstructure:"auth_token"`
	// AllowNoAuth lets the proxy listen on a non-loopback host without
	// auth_token. Off by default: an exposed, tokenless proxy lets anyone who
	// can reach the port spend your provider quotas. The Docker image sets it
	// via --allow-no-auth because 0.0.0.0 there is the container's own
	// interface; exposure is decided by how the port is published.
	AllowNoAuth bool   `mapstructure:"allow_no_auth"`
	CacheTTL    int    `mapstructure:"cache_ttl"`
	LogLevel    string `mapstructure:"log_level"`
	Strategy    string `mapstructure:"strategy"`

	// StrategyOverrides allows per-strategy config tweaks.
	StrategyOverrides map[string]map[string]any `mapstructure:"strategy_overrides"`

	// Similar holds model_family for the "similar" strategy.
	Similar map[string]string `mapstructure:"similar"`

	// Filters narrow the candidate list before strategies rank it.
	Filters []FilterConfig `mapstructure:"filters"`

	// ErrorLog is a file path. When set, every failed upstream call is
	// appended to it as one JSON line (provider, model, status, reason,
	// message). Empty turns it off.
	ErrorLog string `mapstructure:"error_log"`

	// Agents maps profile names to per-agent routing configuration.
	// An agent sets model: "<profile-name>" and the proxy resolves it here.
	Agents map[string]AgentProfile `mapstructure:"agents"`
}

// AgentProfile defines routing behaviour for a named agent.
// Agents identify themselves by sending model: "<profile-name>" in their request.
//
//	strategy   — which routing strategy to use (adaptive, speed, coding, …)
//	model      — pin to a specific model (e.g. "groq/llama-3.3-70b-versatile");
//	             takes precedence over strategy when set
//	defaults   — parameter defaults applied when the client did not set them
//	             (temperature, max_tokens, top_p, stop, …)
//	overrides  — parameters always applied, overriding whatever the client sent
type AgentProfile struct {
	Strategy  string         `mapstructure:"strategy"`
	Model     string         `mapstructure:"model"`
	Defaults  map[string]any `mapstructure:"defaults"`
	Overrides map[string]any `mapstructure:"overrides"`
}

// CatalogConfig holds paths and staleness settings for the local model catalog.
type CatalogConfig struct {
	Path            string        `mapstructure:"path"`
	EnrichedPath    string        `mapstructure:"enriched_path"`
	MaxAgeHours     int           `mapstructure:"max_age_hours"`
	AutoScanOnStart bool          `mapstructure:"auto_scan_on_start"`
	GitSync         GitSyncConfig `mapstructure:"git_sync"`
}

// GitSyncConfig controls catalog synchronisation via git or a raw remote URL.
// See pkg/catalog/gitsync.go for full documentation.
type GitSyncConfig struct {
	Enabled bool `mapstructure:"enabled"`
	// Scanner role (one machine only):
	RepoPath      string `mapstructure:"repo_path"`
	CatalogInRepo string `mapstructure:"catalog_in_repo"`
	AutoPush      bool   `mapstructure:"auto_push"`
	ScanInterval  string `mapstructure:"scan_interval"`
	// Replica role (all other machines):
	RemoteURL    string `mapstructure:"remote_url"`
	PullInterval string `mapstructure:"pull_interval"`
}

// RefreshConfig holds the LLM-powered refresh settings.
type RefreshConfig struct {
	Model       string `mapstructure:"model"`
	Provider    string `mapstructure:"provider"`
	Schedule    string `mapstructure:"schedule"`
	PromptFile  string `mapstructure:"prompt_file"`
	WebSearch   bool   `mapstructure:"web_search"`
	OutputMerge string `mapstructure:"output_merge"`
}

// FallbackConfig controls retry and fallback behaviour.
type FallbackConfig struct {
	RetryOn429  bool `mapstructure:"retry_on_429"`
	RetryOn5xx  bool `mapstructure:"retry_on_5xx"`
	MaxAttempts int  `mapstructure:"max_attempts"`
	// MinProviders is how many different providers a request gets to try
	// before max_attempts can end it. max_attempts counts upstream calls
	// (model retries and key slots too), so without this a provider that
	// fails on several models could use the whole budget and leave no
	// fallback at all. 0 = max_attempts alone decides.
	MinProviders int `mapstructure:"min_providers"`
	// MaxModelsPerProvider bounds how many models of one provider a single
	// request tries after model-level errors, so a large provider (NVIDIA
	// NIM, 70+ models) cannot starve later providers. 0 or negative = walk
	// every ranked model of the provider.
	MaxModelsPerProvider     int `mapstructure:"max_models_per_provider"`
	CerebrasRequestSpacingMs int `mapstructure:"cerebras_request_spacing_ms"`
	// RequestTimeout bounds one client request across every provider it
	// tries. When it passes, the proxy answers 503 + Retry-After. 0 = no limit.
	RequestTimeout time.Duration `mapstructure:"request_timeout"`
	// FirstTokenTimeout bounds how long a streaming call may go without its
	// first content token before the chain moves on. Each reasoning chunk
	// restarts it; the provider timeout still caps the whole wait. Buffered
	// (non-streaming) calls are not affected. 0 = off.
	FirstTokenTimeout time.Duration `mapstructure:"first_token_timeout"`
}

// mu guards the current config pointer for concurrent hot-reload.
var mu sync.RWMutex
var current *Config

// Load reads the configuration from the given file path.
// If path is empty, it searches for config.yaml in the current directory,
// the XDG config directory ($XDG_CONFIG_HOME/free-llm-proxy-router or ~/.config/free-llm-proxy-router),
// and the legacy directory (~/.free-llm-proxy-router/).
//
// Before returning, Load looks for .env and .secrets files in standard
// locations and populates them into the dotenv map so that ResolvedAuth()
// can find API keys without requiring them in the real environment.
func Load(path string) (*Config, error) {
	v := viper.New()

	setDefaults(v)

	configDir := ""
	if path != "" {
		v.SetConfigFile(path)
		configDir = filepath.Dir(path)
	} else {
		v.SetConfigName("config")
		v.SetConfigType("yaml")
		v.AddConfigPath(".")
		v.AddConfigPath(NewConfigDir())
		v.AddConfigPath(OldConfigDir())
		v.AddConfigPath("configs")
	}

	// Load .env / .secrets files before AutomaticEnv so real env vars win.
	loadDotenv(defaultEnvPaths(configDir)...)

	v.AutomaticEnv()

	if err := v.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); !ok {
			return nil, fmt.Errorf("reading config: %w", err)
		}
		// No user config: fall back to the example config bundled next to the
		// binary (release archive, Homebrew, .deb/.rpm, Docker), so a fresh
		// install has its providers defined and only needs an API key.
		if bundled := FindDataFile("config.example.yaml", ""); fileExists(bundled) {
			v.SetConfigFile(bundled)
			if err := v.ReadInConfig(); err != nil {
				return nil, fmt.Errorf("reading bundled config %s: %w", bundled, err)
			}
			log.Printf("config: no config.yaml found — using bundled %s", bundled)
		}
	} else if path == "" {
		// Config was found via search paths. If it came from the legacy dir
		// and the new dir doesn't have a config yet, log a one-line hint.
		used := v.ConfigFileUsed()
		legacyDir := OldConfigDir()
		newDir := NewConfigDir()
		if strings.HasPrefix(used, legacyDir) && !fileExists(filepath.Join(newDir, "config.yaml")) {
			log.Printf("config: found config in legacy location %s — consider moving it to %s", legacyDir, newDir)
		}
	}

	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("unmarshalling config: %w", err)
	}
	cfg.File = v.ConfigFileUsed()

	// PROXY_AUTH_TOKEN overrides proxy.auth_token, so the token can live in
	// the environment or .env instead of a committable config file (docker
	// compose env_file already injects .env into the container as real env
	// vars). Viper's AutomaticEnv cannot reach nested mapstructure keys, so
	// the override is explicit.
	if v := lookupEnv("PROXY_AUTH_TOKEN"); v != "" {
		cfg.Proxy.AuthToken = v
	}

	mu.Lock()
	current = &cfg
	mu.Unlock()

	return &cfg, nil
}

// Get returns the currently-loaded config (safe for concurrent use).
func Get() *Config {
	mu.RLock()
	defer mu.RUnlock()
	return current
}

// Watch starts watching the config file for changes and calls onChange whenever
// the file changes.  The returned stop function cancels the watcher.
func Watch(path string, onChange func(*Config)) (stop func(), err error) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("creating fsnotify watcher: %w", err)
	}

	target := path
	if target == "" {
		target = "config.yaml"
	}
	if err := watcher.Add(filepath.Dir(target)); err != nil {
		watcher.Close()
		return nil, fmt.Errorf("watching %s: %w", target, err)
	}

	go func() {
		debounce := time.NewTimer(0)
		<-debounce.C // drain initial tick

		for {
			select {
			case event, ok := <-watcher.Events:
				if !ok {
					return
				}
				if event.Name != target && filepath.Base(event.Name) != filepath.Base(target) {
					continue
				}
				if event.Has(fsnotify.Write) || event.Has(fsnotify.Create) {
					debounce.Reset(200 * time.Millisecond)
				}
			case err, ok := <-watcher.Errors:
				if !ok {
					return
				}
				log.Printf("config watcher error: %v", err)
			case <-debounce.C:
				cfg, err := Load(path)
				if err != nil {
					log.Printf("config reload error: %v", err)
					continue
				}
				log.Printf("config reloaded from %s", path)
				onChange(cfg)
			}
		}
	}()

	return func() { watcher.Close() }, nil
}

// setDefaults installs sensible defaults into a viper instance.
func setDefaults(v *viper.Viper) {
	v.SetDefault("proxy.host", "127.0.0.1")
	v.SetDefault("proxy.port", 8080)
	v.SetDefault("proxy.cache_ttl", 300)
	v.SetDefault("proxy.log_level", "info")
	v.SetDefault("proxy.strategy", "adaptive")
	v.SetDefault("catalog.path", filepath.Join(NewConfigDir(), "catalog.json"))
	v.SetDefault("catalog.enriched_path", filepath.Join(NewConfigDir(), "enriched.json"))
	v.SetDefault("catalog.max_age_hours", 24)
	v.SetDefault("fallback.retry_on_429", true)
	v.SetDefault("fallback.retry_on_5xx", true)
	v.SetDefault("fallback.max_attempts", 5)
	v.SetDefault("fallback.min_providers", 3)
	v.SetDefault("fallback.max_models_per_provider", 3)
	v.SetDefault("fallback.cerebras_request_spacing_ms", 100)
	v.SetDefault("fallback.request_timeout", "90s")
	v.SetDefault("refresh.schedule", "weekly")
	v.SetDefault("refresh.output_merge", "conservative")
}

// expandHome replaces a leading ~ with the user's home directory.
func expandHome(path string) string {
	if len(path) >= 2 && path[:2] == "~/" {
		home, err := os.UserHomeDir()
		if err != nil {
			return path
		}
		return filepath.Join(home, path[2:])
	}
	return path
}

// ExpandHome is the public version of expandHome for use by other packages.
func ExpandHome(path string) string {
	return expandHome(path)
}

// FileExists reports whether the given path exists and is not a directory.
func FileExists(path string) bool {
	return fileExists(path)
}

// OldConfigDir returns the legacy config directory (~/.free-llm-proxy-router).
func OldConfigDir() string {
	return expandHome("~/.free-llm-proxy-router")
}

// NewConfigDir returns the current config directory, respecting XDG_CONFIG_HOME.
// On all platforms: $XDG_CONFIG_HOME/free-llm-proxy-router if set, otherwise ~/.config/free-llm-proxy-router.
// This matches the setup.sh and cron-refresh.sh scripts.
func NewConfigDir() string {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "free-llm-proxy-router")
	}
	return expandHome("~/.config/free-llm-proxy-router")
}

// StateFilePath returns the path to a state file (usage.json, reliability.json, etc.)
// in the new config directory. It does NOT fall back to the legacy location;
// writers always write to the new location.
func StateFilePath(filename string) string {
	return filepath.Join(NewConfigDir(), filename)
}

// StateReadPath returns the path to a state file for reading, with legacy fallback.
// It checks the new location first, then the legacy location, and falls back to
// the new location if neither exists (so writers create the file in the new dir).
func StateReadPath(filename string) string {
	newPath := StateFilePath(filename)
	if fileExists(newPath) {
		return newPath
	}
	legacyPath := filepath.Join(OldConfigDir(), filename)
	if fileExists(legacyPath) {
		return legacyPath
	}
	return newPath
}

// DefaultCatalogPath returns the default catalog path used by setDefaults.
// This is useful for checking whether a configured path is the default one.
func DefaultCatalogPath() string {
	return filepath.Join(NewConfigDir(), "catalog.json")
}

// DefaultEnrichedPath returns the default enriched catalog path used by setDefaults.
func DefaultEnrichedPath() string {
	return filepath.Join(NewConfigDir(), "enriched.json")
}

// lookupEnv returns the value for key, checking real env vars first,
// then falling back to any value loaded from .env / .secrets files.
func lookupEnv(key string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return dotenvLookup(key)
}
