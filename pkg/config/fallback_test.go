package config

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoad_FallsBackToBundledExample(t *testing.T) {
	chdir(t, t.TempDir())
	t.Setenv("HOME", t.TempDir())
	writeFile(t, filepath.Join("configs", "config.example.yaml"),
		"proxy:\n  port: 9191\nproviders:\n  - id: groq\n    enabled: true\n")

	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Proxy.Port != 9191 {
		t.Errorf("port = %d, want 9191 from bundled example", cfg.Proxy.Port)
	}
	if len(cfg.Providers) != 1 || cfg.Providers[0].ID != "groq" {
		t.Errorf("providers = %+v, want [groq] from bundled example", cfg.Providers)
	}
}

func TestLoad_UserConfigBeatsBundledExample(t *testing.T) {
	chdir(t, t.TempDir())
	t.Setenv("HOME", t.TempDir())
	writeFile(t, filepath.Join("configs", "config.example.yaml"), "proxy:\n  port: 9191\n")
	writeFile(t, "config.yaml", "proxy:\n  port: 7070\n")

	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Proxy.Port != 7070 {
		t.Errorf("port = %d, want 7070 from user config.yaml", cfg.Proxy.Port)
	}
}

func TestCatalogReadPath(t *testing.T) {
	chdir(t, t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	// Use XDG_CONFIG_HOME to control the config directory in tests
	xdgConfig := filepath.Join(home, ".config")
	t.Setenv("XDG_CONFIG_HOME", xdgConfig)
	userPath := filepath.Join(xdgConfig, "free-llm-proxy-router", "catalog.json")

	// Neither exists: configured path is returned unchanged.
	if got := CatalogReadPath(userPath, ""); got != userPath {
		t.Errorf("no catalogs: got %q, want %q", got, userPath)
	}

	// Only the bundled catalog exists: use it.
	bundled := filepath.Join("configs", "catalog.json")
	writeFile(t, bundled, "{}")
	if got := CatalogReadPath(userPath, ""); got != bundled {
		t.Errorf("bundled only: got %q, want %q", got, bundled)
	}

	// User catalog exists (after a scan): it wins over the bundled one.
	writeFile(t, filepath.Join(xdgConfig, "free-llm-proxy-router", "catalog.json"), "{}")
	if got := CatalogReadPath(userPath, ""); got != userPath {
		t.Errorf("user catalog present: got %q, want %q", got, userPath)
	}
}

func TestConfigDirFallback(t *testing.T) {
	// Test that config loading respects XDG_CONFIG_HOME and falls back to legacy.
	chdir(t, t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)

	// Test 1: Only legacy config exists -> it is loaded
	legacyDir := filepath.Join(home, ".free-llm-proxy-router")
	writeFile(t, filepath.Join(legacyDir, "config.yaml"),
		"proxy:\n  port: 7070\nproviders:\n  - id: groq\n    enabled: true\n")

	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Proxy.Port != 7070 {
		t.Errorf("legacy only: port = %d, want 7070", cfg.Proxy.Port)
	}

	// Test 2: Both legacy and new config exist -> new one wins
	xdgConfig := filepath.Join(home, ".config")
	t.Setenv("XDG_CONFIG_HOME", xdgConfig)
	newDir := filepath.Join(xdgConfig, "free-llm-proxy-router")
	writeFile(t, filepath.Join(newDir, "config.yaml"),
		"proxy:\n  port: 8080\nproviders:\n  - id: groq\n    enabled: true\n")

	cfg, err = Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Proxy.Port != 8080 {
		t.Errorf("both exist: port = %d, want 8080 (new wins)", cfg.Proxy.Port)
	}

	// Test 3: XDG_CONFIG_HOME set to custom location -> it is used
	customXDG := filepath.Join(home, "custom-xdg")
	t.Setenv("XDG_CONFIG_HOME", customXDG)
	customDir := filepath.Join(customXDG, "free-llm-proxy-router")
	writeFile(t, filepath.Join(customDir, "config.yaml"),
		"proxy:\n  port: 9090\nproviders:\n  - id: groq\n    enabled: true\n")

	cfg, err = Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Proxy.Port != 9090 {
		t.Errorf("custom XDG: port = %d, want 9090", cfg.Proxy.Port)
	}
}
