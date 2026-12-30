package trust

import "testing"

func TestGetTrustLevel_FailSafeAndValid(t *testing.T) {
	cfg := &Config{
		Default: LevelAuto,
		Providers: map[string]ProviderConfig{
			"ok_auto":     {TrustLevel: "auto"},
			"ok_trimmed":  {TrustLevel: " read_only "},
			"ok_approval": {TrustLevel: " require_approval\n"},
			"missing":     {},
			"misspelled":  {TrustLevel: "auot"},
			"spaces_only": {TrustLevel: "   "},
		},
	}

	cases := []struct {
		provider string
		want     string
	}{
		{"ok_auto", LevelAuto},
		{"ok_trimmed", LevelReadOnly},
		{"ok_approval", LevelRequireApproval},
		{"missing", LevelRequireApproval},
		{"misspelled", LevelRequireApproval},
		{"spaces_only", LevelRequireApproval},
		{"unlisted", LevelAuto},
	}
	for _, tc := range cases {
		if got := cfg.GetTrustLevel(tc.provider); got != tc.want {
			t.Errorf("GetTrustLevel(%q) = %q, want %q", tc.provider, got, tc.want)
		}
	}

	emptyDefault := &Config{Default: "", Providers: map[string]ProviderConfig{}}
	if got := emptyDefault.GetTrustLevel("unlisted"); got != LevelRequireApproval {
		t.Errorf("empty default: got %q, want %q", got, LevelRequireApproval)
	}

	invalidDefault := &Config{Default: "admin", Providers: map[string]ProviderConfig{}}
	if got := invalidDefault.GetTrustLevel("unlisted"); got != LevelRequireApproval {
		t.Errorf("invalid default: got %q, want %q", got, LevelRequireApproval)
	}
}
