package catalog

import (
	"strings"
	"testing"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/models"
)

// Precomputed sizes equal parsing on demand, and copies keep them.
func TestPrecomputeParams_MatchesExtractParams(t *testing.T) {
	entries := []CatalogEntry{
		{ModelID: "mixtral-8x7b"}, {ModelID: "llama-3.1-8b"}, {ModelID: "gemini-2.0-flash"},
		{ModelID: "phi-3-mini"}, {ModelID: "GPT-oss-120B"},
	}
	for i := range entries {
		if got, want := entries[i].ParamScale(), models.ExtractParams(entries[i].ModelID); got != want {
			t.Errorf("%s on demand: %+v, want %+v", entries[i].ModelID, got, want)
		}
		if got, want := entries[i].Capabilities(), models.DetectCapabilities(entries[i].ModelID); !sameCapabilities(got, want) {
			t.Errorf("%s on demand: %v, want %v", entries[i].ModelID, got, want)
		}
	}
	PrecomputeParams(entries)
	for _, e := range entries { // e is a copy
		if !e.hasParams {
			t.Fatalf("%s: precomputed size lost in copy", e.ModelID)
		}
		if got, want := e.ParamScale(), models.ExtractParams(e.ModelID); got != want {
			t.Errorf("%s precomputed: %+v, want %+v", e.ModelID, got, want)
		}
		if got, want := e.Capabilities(), models.DetectCapabilities(e.ModelID); !sameCapabilities(got, want) {
			t.Errorf("%s precomputed: %v, want %v", e.ModelID, got, want)
		}
	}
}

// sameCapabilities compares two capability slices ignoring order.
func sameCapabilities(a, b []models.Capability) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[models.Capability]int, len(a))
	for _, c := range a {
		seen[c]++
	}
	for _, c := range b {
		seen[c]--
		if seen[c] < 0 {
			return false
		}
	}
	return true
}

// Precomputed lowercased IDs and families equal detecting them on demand.
func TestPrecomputeParams_FamilyAndLowerID(t *testing.T) {
	if err := models.LoadFamilies("../../configs/families.yaml"); err != nil {
		t.Fatalf("LoadFamilies: %v", err)
	}
	entries := []CatalogEntry{
		{ModelID: "meta-llama/Llama-3.1-8B-Instruct"}, {ModelID: "mixtral-8x7b"},
		{ModelID: "gemini-2.0-flash"}, {ModelID: "no-known-family-xyz"},
	}
	PrecomputeParams(entries)
	sawFamily := false
	for _, e := range entries { // e is a copy
		if got, want := e.LowerModelID(), strings.ToLower(e.ModelID); got != want {
			t.Errorf("%s: LowerModelID %q, want %q", e.ModelID, got, want)
		}
		if got, want := e.Family(), models.DetectFamily(e.ModelID); got != want {
			t.Errorf("%s: Family %q, want %q", e.ModelID, got, want)
		}
		if e.Family() != "" {
			sawFamily = true
		}
	}
	if !sawFamily {
		t.Fatal("no entry got a family: families.yaml did not load or the IDs match nothing")
	}
}
