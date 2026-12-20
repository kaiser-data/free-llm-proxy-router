package models

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDetectFamily_MixedCaseNames checks that family names written in any
// case in families.yaml still match: LoadFamilies lowercases them once, and
// DetectFamily lowercases the model ID.
func TestDetectFamily_MixedCaseNames(t *testing.T) {
	saved := loadedFamilies
	t.Cleanup(func() { loadedFamilies = saved })

	path := filepath.Join(t.TempDir(), "families.yaml")
	yml := "- id: llama-3.1\n  names: [\"Llama-3.1\", \"llama3.1\"]\n- id: qwen\n  names: [\"QWEN\"]\n"
	if err := os.WriteFile(path, []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := LoadFamilies(path); err != nil {
		t.Fatalf("LoadFamilies: %v", err)
	}

	cases := map[string]string{
		"meta-llama/Llama-3.1-8B-Instruct": "llama-3.1",
		"llama3.1-8b":                      "llama-3.1",
		"Qwen/Qwen2.5-72B":                 "qwen",
		"mistral-large":                    "",
	}
	for id, want := range cases {
		if got := DetectFamily(id); got != want {
			t.Errorf("DetectFamily(%q) = %q, want %q", id, got, want)
		}
	}
	if got := DetectFamilyLower("qwen-3-32b"); got != "qwen" {
		t.Errorf("DetectFamilyLower(qwen-3-32b) = %q, want qwen", got)
	}
}
