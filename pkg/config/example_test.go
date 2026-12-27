package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

// Every key in the bundled example config must exist in Config: a key the
// program does not know looks like a setting and does nothing.
func TestExampleConfigHasNoUnknownKeys(t *testing.T) {
	v := viper.New()
	v.SetConfigFile("../../configs/config.example.yaml")
	if err := v.ReadInConfig(); err != nil {
		t.Fatal(err)
	}
	var cfg Config
	if err := v.UnmarshalExact(&cfg); err != nil {
		t.Error(err)
	}
}

// Settings removed in v0.1.24 never had an effect. A config that still has
// them must load, with everything else in it intact.
func TestLoad_IgnoresRemovedSettings(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "config.yaml")
	old := `
proxy:
  strategy: speed
  strategy_overrides:
    parallel: { fan_out: 3 }
catalog:
  enriched_path: "~/enriched.json"
  auto_scan_on_start: true
  max_age_hours: 7
fallback:
  retry_on_429: false
  retry_on_5xx: false
  max_attempts: 2
refresh:
  model: "groq/x"
  provider: "groq"
providers:
  - id: openrouter
    priority: 1
    timeout: "9s"
    discovery:
      free_markers: [":free"]
      all_free: true
      probe_for_free: true
      skip_models_endpoint: true
    native_features:
      enabled: true
      free_router_model: "openrouter/free"
      service_tier: "auto"
`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Proxy.Strategy != "speed" || cfg.Catalog.MaxAgeHours != 7 || cfg.Fallback.MaxAttempts != 2 || len(cfg.Providers) != 1 {
		t.Fatalf("settings around the removed ones were lost: %+v", cfg)
	}
	p := cfg.Providers[0]
	if p.Timeout != "9s" || len(p.Discovery.FreeMarkers) != 1 || p.NativeFeatures.ServiceTier != "auto" {
		t.Errorf("provider settings around the removed ones were lost: %+v", p)
	}
}
