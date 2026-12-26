package models

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestManagedFeatureProjection(t *testing.T) {
	rules := ManagedFeatures()
	if err := ValidateManagedFeatures(rules); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../deploy/templates/managed-features.json")
	if err != nil {
		t.Fatal(err)
	}
	expected, err := json.MarshalIndent(rules, "", "  ")
	if err != nil || !bytes.Equal(bytes.TrimSpace(raw), expected) {
		t.Fatal("deployment projection drift")
	}
	for _, tc := range []struct {
		key    string
		change func([]ManagedFeature) []ManagedFeature
	}{
		{"unknown", func(v []ManagedFeature) []ManagedFeature { v[2].Requires = []string{"unknown"}; return v }},
		{"online_slot_moves -> shared_tasks -> online_slot_moves", func(v []ManagedFeature) []ManagedFeature {
			v[0].Requires = []string{v[2].Name}
			v[2].Requires = []string{v[0].Name}
			return v
		}},
		{"duplicate", func(v []ManagedFeature) []ManagedFeature { return append(v, v[1]) }},
		{"unreviewed", func(v []ManagedFeature) []ManagedFeature { v[0].Stage = "stable"; return v }},
		{"default drift", func(v []ManagedFeature) []ManagedFeature { v[2].Default = "true"; return v }},
		{"failover_mode", func(v []ManagedFeature) []ManagedFeature { return v[:3] }},
	} {
		if err := ValidateManagedFeatures(tc.change(ManagedFeatures())); err == nil || !strings.Contains(err.Error(), tc.key) {
			t.Errorf("unreported change %s: %v", tc.key, err)
		}
	}
}
