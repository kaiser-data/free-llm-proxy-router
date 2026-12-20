package models

import (
	"os"
	"strings"

	"go.yaml.in/yaml/v3"
)

var loadedFamilies []ModelFamily

// LoadFamilies reads family definitions from a YAML file.
// Call this once at startup before using DetectFamily.
func LoadFamilies(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var families []ModelFamily
	if err := yaml.Unmarshal(data, &families); err != nil {
		return err
	}
	// Lowercase the names once here, not on every DetectFamily call: the
	// similar strategy detects the family of every free model per request.
	for i := range families {
		for j, name := range families[i].Names {
			families[i].Names[j] = strings.ToLower(name)
		}
	}
	loadedFamilies = families
	return nil
}

// DetectFamily returns the family ID for a model ID, or "" if unknown.
// It reads from the YAML-loaded family table; no hardcoding here.
func DetectFamily(modelID string) string {
	return DetectFamilyLower(strings.ToLower(modelID))
}

// DetectFamilyLower is DetectFamily for a model ID that is already
// lowercase, so a caller that has lowered it once need not do it again.
func DetectFamilyLower(lowerID string) string {
	for _, fam := range loadedFamilies {
		for _, name := range fam.Names {
			if strings.Contains(lowerID, name) {
				return fam.ID
			}
		}
	}
	return ""
}
