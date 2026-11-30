package config

import (
	"os"
	"path/filepath"
)

// FindDataFile locates a bundled data file (families.yaml, capabilities.yaml,
// refresh-prompt.txt, …) so the binaries work when run from any directory.
//
// Search order, first existing file wins:
//  1. ./configs/<name>              (running from a source checkout)
//  2. <configPath dir>/<name>       (next to an explicit --config file)
<<<<<<< HEAD
//  3. $XDG_CONFIG_HOME/free-llm-proxy-router/<name> (or platform equivalent)
//  4. ~/.free-llm-proxy-router/<name> (legacy)
//  5. <executable dir>/configs/<name> (release archive layout)
=======
//  3. $XDG_CONFIG_HOME/free-llm-proxy-router/<name> (or ~/.config/free-llm-proxy-router/<name>)
//  4. <executable dir>/configs/<name> (release archive layout)
>>>>>>> 2c51c4e (refactor(config): add XDG config directory with legacy fallback)
//
// The legacy ~/.free-llm-proxy-router/<name> is intentionally NOT searched
// here: CatalogReadPath handles legacy catalog fallback explicitly, so a
// custom catalog path never silently resolves to the legacy file.
//
// If nothing is found, "configs/<name>" is returned so callers report the
// conventional path in their error message.
func FindDataFile(name, configPath string) string {
	candidates := []string{filepath.Join("configs", name)}
	if configPath != "" {
		candidates = append(candidates, filepath.Join(filepath.Dir(configPath), name))
	}
	candidates = append(candidates, filepath.Join(NewConfigDir(), name))
<<<<<<< HEAD
	candidates = append(candidates, filepath.Join(OldConfigDir(), name))
=======
>>>>>>> 2c51c4e (refactor(config): add XDG config directory with legacy fallback)
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "configs", name))
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c
		}
	}
	return filepath.Join("configs", name)
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// defaultCatalogPath returns the default catalog path (new config dir).
func defaultCatalogPath() string {
	return filepath.Join(NewConfigDir(), "catalog.json")
}

// CatalogReadPath returns the catalog file to load at startup: the configured
// path if it exists, otherwise the catalog.json bundled with the release
// (so a fresh install has models before the first 'free-llm-scan update').
// Writers and watchers must keep using the configured path.
// Legacy fallback (~/.free-llm-proxy-router/catalog.json) applies only when
// the configured path is the default one, and only on the read side.
func CatalogReadPath(path, configPath string) string {
	expanded := expandHome(path)
	if fileExists(expanded) {
		return path
	}
	// Legacy fallback: only if the configured path is the default one.
	legacyPath := expandHome("~/.free-llm-proxy-router/catalog.json")
	if expanded == defaultCatalogPath() || expanded == legacyPath {
		legacy := filepath.Join(OldConfigDir(), "catalog.json")
		if fileExists(legacy) {
			return legacy
		}
	}
	if bundled := FindDataFile("catalog.json", configPath); fileExists(bundled) {
		return bundled
	}
	return path
}
