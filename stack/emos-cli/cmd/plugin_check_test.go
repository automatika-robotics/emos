package cmd

import "testing"

func TestCheckModuleIsTheTopLevelPackagesCheck(t *testing.T) {
	for entry, want := range map[string]string{
		"m20_plugin:M20Plugin":        "m20_plugin.check",
		"m20_plugin.plugin:M20Plugin": "m20_plugin.check",
		"":                            "",
		":Class":                      "",
	} {
		if got := checkModule(entry); got != want {
			t.Errorf("checkModule(%q) = %q, want %q", entry, got, want)
		}
	}
}
