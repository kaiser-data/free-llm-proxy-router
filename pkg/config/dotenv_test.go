package config

import (
	"os"
	"path/filepath"
	"testing"
)

func writeEnvFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("writing %s: %v", name, err)
	}
	return path
}

func TestLoadDotenv_EmptyValueDoesNotShadowLaterFile(t *testing.T) {
	t.Cleanup(func() { loadDotenv() })
	dir := t.TempDir()
	first := writeEnvFile(t, dir, "first.env", "GROQ_API_KEY=\nEMPTY_QUOTED=\"\"\n")
	second := writeEnvFile(t, dir, "second.env", "GROQ_API_KEY=gsk_real\nEMPTY_QUOTED=set\n")

	loadDotenv(first, second)

	if got := dotenvLookup("GROQ_API_KEY"); got != "gsk_real" {
		t.Errorf("GROQ_API_KEY = %q, want %q", got, "gsk_real")
	}
	if got := dotenvLookup("EMPTY_QUOTED"); got != "set" {
		t.Errorf("EMPTY_QUOTED = %q, want %q", got, "set")
	}
}

func TestLoadDotenv_FirstNonEmptyFileWins(t *testing.T) {
	t.Cleanup(func() { loadDotenv() })
	dir := t.TempDir()
	first := writeEnvFile(t, dir, "first.env", "# comment\nKEY=one # inline\n")
	second := writeEnvFile(t, dir, "second.env", "KEY=two\n")

	loadDotenv(first, second)

	if got := dotenvLookup("KEY"); got != "one" {
		t.Errorf("KEY = %q, want %q", got, "one")
	}
}
