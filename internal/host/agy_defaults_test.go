package host

import (
	"slices"
	"testing"
)

func TestAgySettingsDefaultModel(t *testing.T) {
	for _, tc := range []struct {
		settings     M
		name, effort string
	}{
		{M{"model": "Gemini 4 Argon (Medium)"}, "Gemini 4 Argon", "medium"},
		{M{"model": "gemini-4-argon-high", "effort": "low"}, "gemini-4-argon", "low"},
		{M{"model": "Orchestrator (Carbon)"}, "Orchestrator (Carbon)", ""},
		{M{"model": "default"}, "", ""},
		{M{}, "", ""},
	} {
		got := agySettingsDefaults(tc.settings)
		if S(got, "model") != tc.name || S(got, "effort") != tc.effort {
			t.Errorf("settings %v yielded %v", tc.settings, got)
		}
	}
}

func TestAgyModelRowsPreserveGroupedVariants(t *testing.T) {
	rows := agyModelRows("malformed\r\nargon-high\tOld Argon (High)\r\ncarbon-low\tCarbon (Low)\r\nargon\tGemini Argon\r\nargon-low\tGemini Argon (Low)\r\nargon-high\tGemini Argon (High)")
	if len(rows) != 2 || S(rows[0], "id") != "argon" || S(rows[0], "label") != "Gemini Argon" || S(rows[1], "id") != "carbon-low" {
		t.Fatalf("unexpected model groups: %v", rows)
	}
	if efforts := rows[0]["efforts"].([]string); !slices.Equal(efforts, []string{"low", "high", "high"}) || len(rows[1]["efforts"].([]string)) != 0 {
		t.Fatalf("unexpected effort variants: %v", rows)
	}
}
