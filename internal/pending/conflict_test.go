package pending

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/audit"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/memory"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/vaultcrypt"
)

func TestDetectStaleTable(t *testing.T) {
	ts := time.Date(2026, 12, 30, 14, 2, 0, 0, time.UTC).Format(time.RFC3339)
	entry := func(agent, diff string) audit.Entry {
		return audit.Entry{AgentID: agent, Action: "write", Diff: diff, Timestamp: ts}
	}

	var bulkDiff strings.Builder
	for i := 0; i < 21; i++ {
		bulkDiff.WriteString("+ - unrelated bulk fact number ")
		bulkDiff.WriteByte('a' + byte(i))
		bulkDiff.WriteByte('\n')
	}

	tests := []struct {
		name         string
		current      string
		diff         string
		newer        []audit.Entry
		wantConflict bool
		wantFirst    string
	}{
		{
			name:         "rule (a) replaced line",
			current:      "- Deploy day is Monday\n",
			diff:         "- - Deploy day is Sunday\n+ - Deploy day is Thursday\n",
			newer:        []audit.Entry{entry("codex-mcp", "- - Deploy day is Sunday\n+ - Deploy day is Monday\n")},
			wantConflict: true,
			wantFirst:    "- Deploy day is Monday",
		},
		{
			name:         "rule (a) newer added line no longer in current",
			current:      "- Deploy day is Friday\n",
			diff:         "- - Deploy day is Sunday\n+ - Deploy day is Thursday\n",
			newer:        []audit.Entry{entry("codex-mcp", "- - Deploy day is Sunday\n+ - Deploy day is Monday\n")},
			wantConflict: false,
		},
		{
			name:         "rule (b) similar addition",
			current:      "- Production deploy happens on Monday\n",
			diff:         "+ - Production deploy happens on Thursday\n",
			newer:        []audit.Entry{entry("codex-mcp", "+ - Production deploy happens on Monday\n")},
			wantConflict: true,
			wantFirst:    "- Production deploy happens on Monday",
		},
		{
			name:         "rule (b) matching deletion present in current means agent saw it",
			current:      "- Production deploy happens on Monday\n",
			diff:         "- - Production deploy happens on Monday\n+ - Production deploy happens on Thursday\n",
			newer:        []audit.Entry{entry("codex-mcp", "+ - Production deploy happens on Monday\n")},
			wantConflict: false,
		},
		{
			name:         "same edit twice",
			current:      "- Production deploy happens on Monday\n",
			diff:         "+ - Production deploy happens on Monday\n",
			newer:        []audit.Entry{entry("codex-mcp", "+ - Production deploy happens on Monday\n")},
			wantConflict: false,
		},
		{
			name:         "deletion of already deleted line without additions",
			current:      "- Something else\n",
			diff:         "- - Deploy day is Sunday\n",
			newer:        []audit.Entry{entry("codex-mcp", "- - Deploy day is Sunday\n+ - Deploy day is Monday\n")},
			wantConflict: false,
		},
		{
			name:         "unrelated additions",
			current:      "- Database engine is Postgres\n",
			diff:         "+ - Frontend framework uses React\n",
			newer:        []audit.Entry{entry("codex-mcp", "+ - Database engine is Postgres\n")},
			wantConflict: false,
		},
		{
			name:         "numbers differing with 3+ words",
			current:      "- API server uses port 8080\n",
			diff:         "+ - API server uses port 9090\n",
			newer:        []audit.Entry{entry("codex-mcp", "+ - API server uses port 8080\n")},
			wantConflict: true,
			wantFirst:    "- API server uses port 8080",
		},
		{
			name:         "numbers differing under 3 words skipped by rule (b)",
			current:      "- port 8080\n",
			diff:         "+ - port 9090\n",
			newer:        []audit.Entry{entry("codex-mcp", "+ - port 8080\n")},
			wantConflict: false,
		},
		{
			name:         "arabic similar text",
			current:      "- يوم النشر هو الاثنين كل أسبوع\n",
			diff:         "+ - يوم النشر هو الخميس كل أسبوع\n",
			newer:        []audit.Entry{entry("codex-mcp", "+ - يوم النشر هو الاثنين كل أسبوع\n")},
			wantConflict: true,
			wantFirst:    "- يوم النشر هو الاثنين كل أسبوع",
		},
		{
			name:         "date stamps and updated note ignored (identical fact)",
			current:      "- [2026-12-30] Deploy day is Monday (updated 2026-12-30; was: Sunday)\n",
			diff:         "+ * [2026-12-31] Deploy day is Monday\n",
			newer:        []audit.Entry{entry("codex-mcp", "+ - [2026-12-30] Deploy day is Monday (updated 2026-12-30; was: Sunday)\n")},
			wantConflict: false,
		},
		{
			name:         "date stamps and updated note ignored (conflicting fact)",
			current:      "- [2026-12-30] Production deploys happen Monday (updated 2026-12-30; was: old ignored words alpha beta gamma)\n",
			diff:         "+ - [2026-12-31] Production deploys happen Thursday\n",
			newer:        []audit.Entry{entry("codex-mcp", "+ - [2026-12-30] Production deploys happen Monday (updated 2026-12-30; was: old ignored words alpha beta gamma)\n")},
			wantConflict: true,
		},
		{
			name:         "similar line older than mark (filtered out)",
			current:      "- Production deploy happens on Monday\n",
			diff:         "+ - Production deploy happens on Thursday\n",
			newer:        nil,
			wantConflict: false,
		},
		{
			name:         "bulk diff with >20 additions skips rule (b)",
			current:      "- Production deploy happens on Monday\n",
			diff:         bulkDiff.String() + "+ - Production deploy happens on Thursday\n",
			newer:        []audit.Entry{entry("codex-mcp", "+ - Production deploy happens on Monday\n")},
			wantConflict: false,
		},
		{
			name:         "rule (b) ignores background capture agent",
			current:      "- Production deploy happens on Monday\n",
			diff:         "+ - Production deploy happens on Thursday\n",
			newer:        []audit.Entry{entry("capture", "+ - Production deploy happens on Monday\n")},
			wantConflict: false,
		},
		{
			name:         "rule (b) ignores attributed capture:<provider> agent",
			current:      "- Production deploy happens on Monday\n",
			diff:         "+ - Production deploy happens on Thursday\n",
			newer:        []audit.Entry{entry("capture:claude", "+ - Production deploy happens on Monday\n")},
			wantConflict: false,
		},
		{
			name:         "bulk diff with >20 additions still checks rule (a)",
			current:      "- Deploy day is Monday\n",
			diff:         bulkDiff.String() + "- - Deploy day is Sunday\n+ - Deploy day is Thursday\n",
			newer:        []audit.Entry{entry("codex-mcp", "- - Deploy day is Sunday\n+ - Deploy day is Monday\n")},
			wantConflict: true,
			wantFirst:    "- Deploy day is Monday",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := DetectStale(tc.current, tc.diff, tc.newer)
			if tc.wantConflict && got == nil {
				t.Fatalf("expected conflict, got nil")
			}
			if !tc.wantConflict && got != nil {
				t.Fatalf("expected nil, got conflict: %+v", got)
			}
			if tc.wantFirst != "" && (len(got.First) == 0 || got.First[0] != tc.wantFirst) {
				t.Fatalf("First = %v, want [%q]", got.First, tc.wantFirst)
			}
		})
	}
}

func TestWriteConflictApproveAndInfo(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "notes.md")
	if err := os.WriteFile(target, []byte("- Deploy day is Monday\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := NewManager(root)
	at := time.Date(2026, 12, 30, 14, 2, 0, 0, time.UTC)
	name, err := m.WriteConflict("notes.md", "- - Deploy day is Sunday\n+ - Deploy day is Thursday\n", "claude", Conflict{
		Old:         []string{"- Deploy day is Sunday"},
		First:       []string{"- Deploy day is Monday"},
		Second:      []string{"- Deploy day is Thursday"},
		FirstAgent:  "codex-mcp",
		FirstAt:     at,
		SecondAgent: "claude-mcp",
	})
	if err != nil {
		t.Fatalf("WriteConflict: %v", err)
	}

	info, err := m.Info(name)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Conflict {
		t.Fatal("expected Info.Conflict=true")
	}

	// File has NOT changed since queueing, yet Approve must still return ErrConflict.
	if err := m.Approve(name); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for held conflict, got %v", err)
	}

	c, err := m.Conflict(name)
	if err != nil || c == nil {
		t.Fatalf("Conflict: c=%+v err=%v", c, err)
	}
	if c.FirstAgent != "codex-mcp" || !c.FirstAt.Equal(at) || len(c.First) != 1 || c.First[0] != "- Deploy day is Monday" {
		t.Fatalf("unexpected Conflict metadata: %+v", c)
	}
}

func TestResolveNearIdenticalPair(t *testing.T) {
	firstLine := "- Production deploys happen every Sunday at nine in the morning"
	secondLine := "- Production deploys happen every Monday at nine in the morning"

	for _, tc := range []struct {
		keep    Keep
		wantSun bool
		wantMon bool
	}{
		{KeepFirst, true, false},
		{KeepSecond, false, true},
		{KeepBoth, true, true},
	} {
		t.Run(string(tc.keep), func(t *testing.T) {
			root := t.TempDir()
			target := filepath.Join(root, "ops.md")
			if err := os.WriteFile(target, []byte(firstLine+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			m := NewManager(root)
			name, err := m.WriteConflict("ops.md", "+"+secondLine+"\n", "claude", Conflict{
				First:      []string{firstLine},
				Second:     []string{secondLine},
				FirstAgent: "codex-mcp",
				FirstAt:    time.Now().UTC(),
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := m.Resolve(name, tc.keep); err != nil {
				t.Fatalf("Resolve(%s): %v", tc.keep, err)
			}
			data, _ := os.ReadFile(target)
			got := string(data)
			if strings.Contains(got, firstLine) != tc.wantSun {
				t.Fatalf("keep=%s: Sunday line present=%v, want %v; file=%q", tc.keep, strings.Contains(got, firstLine), tc.wantSun, got)
			}
			if strings.Contains(got, secondLine) != tc.wantMon {
				t.Fatalf("keep=%s: Monday line present=%v, want %v; file=%q", tc.keep, strings.Contains(got, secondLine), tc.wantMon, got)
			}
			if list, _ := m.List(); len(list) != 0 {
				t.Fatalf("pending entry was not removed after Resolve: %+v", list)
			}
		})
	}
}

func TestResolveEncryptedTargetStaysEncrypted(t *testing.T) {
	for _, keep := range []Keep{KeepSecond, KeepBoth} {
		t.Run(string(keep), func(t *testing.T) {
			root := t.TempDir()
			id, err := age.GenerateX25519Identity()
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("AUXLY_VAULT_KEY", id.String())

			first := "- Production deploys happen every Sunday at nine in the morning"
			second := "- Production deploys happen every Monday at nine in the morning"
			ct, err := vaultcrypt.Encrypt([]byte(first+"\n"), id.Recipient())
			if err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(root, "business.md")
			if err := os.WriteFile(target, ct, 0o644); err != nil {
				t.Fatal(err)
			}

			m := NewManager(root)
			name, err := m.WriteConflict("business.md", "+"+second+"\n", "claude", Conflict{
				First:      []string{first},
				Second:     []string{second},
				FirstAgent: "codex-mcp",
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := m.Resolve(name, keep); err != nil {
				t.Fatalf("Resolve(%s): %v", keep, err)
			}

			raw, _ := os.ReadFile(target)
			if !vaultcrypt.IsEncrypted(raw) {
				t.Fatalf("file lost encryption after Resolve(%s)", keep)
			}
			if strings.Contains(string(raw), "Monday") || strings.Contains(string(raw), "Sunday") {
				t.Fatal("plaintext leaked into encrypted file")
			}

			plain, enc, err := (&memory.Store{Root: root}).ReadVaultFile(target)
			if err != nil || !enc {
				t.Fatalf("ReadVaultFile: enc=%v err=%v", enc, err)
			}
			if !strings.Contains(string(plain), second) {
				t.Fatalf("second line missing: %q", plain)
			}
			if keep == KeepBoth && !strings.Contains(string(plain), first) {
				t.Fatalf("first line lost on KeepBoth: %q", plain)
			}
			if keep == KeepSecond && strings.Contains(string(plain), first) {
				t.Fatalf("first line survived on KeepSecond: %q", plain)
			}
		})
	}
}

func TestConflictFallbackFromAudit(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "infra.md")
	os.WriteFile(target, []byte("- server IP is 10.0.0.1\n"), 0o644)

	m := NewManager(root)
	name, err := m.WriteFrom("infra.md", "- - server IP is 10.0.0.1\n+ - server IP is 10.0.0.3\n", "claude")
	if err != nil {
		t.Fatal(err)
	}

	logger, err := audit.NewLogger(root)
	if err != nil {
		t.Fatal(err)
	}
	defer logger.Close()
	if _, err := logger.Log("codex-mcp", "codex", "write", "infra.md", "- - server IP is 10.0.0.1\n+ - server IP is 10.0.0.2\n", "change", "auto"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(target, []byte("- server IP is 10.0.0.2\n"), 0o644)

	c, err := m.Conflict(name)
	if err != nil || c == nil {
		t.Fatalf("expected conflict via audit fallback, got c=%+v err=%v", c, err)
	}
	if c.FirstAgent != "codex-mcp" || len(c.First) != 1 || c.First[0] != "- server IP is 10.0.0.2" {
		t.Fatalf("unexpected fallback conflict: %+v", c)
	}
}

func TestWriteConflictBlocksFrontmatterInjection(t *testing.T) {
	m := NewManager(t.TempDir())
	if _, err := m.WriteConflict("notes.md", "+x\n", "claude\nbasehash: ", Conflict{First: []string{"a"}}); err == nil {
		t.Fatal("control char in agent accepted")
	}
	if _, err := m.WriteConflict("notes.md", "+x\n", "claude", Conflict{FirstAgent: "codex\ntarget: trust.yaml", First: []string{"a"}}); err == nil {
		t.Fatal("control char in FirstAgent accepted")
	}

	// Newlines inside First values must be JSON-escaped on a single line.
	name, err := m.WriteConflict("notes.md", "+x\n", "claude", Conflict{
		FirstAgent: "codex",
		First:      []string{"line1\ntarget: trust.yaml\nconflict_with: spoof"},
	})
	if err != nil {
		t.Fatalf("WriteConflict with newline in First failed: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(m.pendingDir, name))
	if err != nil {
		t.Fatal(err)
	}
	if got := extractField(string(raw), "target"); got != "notes.md" {
		t.Fatalf("target frontmatter injected: %q", got)
	}
	if got := extractField(string(raw), "conflict_with"); got != "codex" {
		t.Fatalf("conflict_with frontmatter injected: %q", got)
	}
	c, err := m.Conflict(name)
	if err != nil || c == nil || len(c.First) != 1 || c.First[0] != "line1\ntarget: trust.yaml\nconflict_with: spoof" {
		t.Fatalf("round-trip escaped First failed: %+v err=%v", c, err)
	}
}

func TestRuleAKeepSecondPreservesUnrelatedAddition(t *testing.T) {
	ts := time.Date(2026, 12, 30, 14, 2, 0, 0, time.UTC).Format(time.RFC3339)
	current := "- Deploy day is Monday\n- Frontend framework uses SvelteKit\n"
	firstDiff := "- - Deploy day is Sunday\n+ - Deploy day is Monday\n+ - Frontend framework uses SvelteKit\n"
	secondDiff := "- - Deploy day is Sunday\n+ - Deploy day is Thursday\n"

	c := DetectStale(current, secondDiff, []audit.Entry{
		{AgentID: "codex-mcp", Action: "write", Diff: firstDiff, Timestamp: ts},
	})
	if c == nil {
		t.Fatal("expected conflict, got nil")
	}
	if len(c.First) != 1 || c.First[0] != "- Deploy day is Monday" {
		t.Fatalf("First = %v, want only [- Deploy day is Monday]", c.First)
	}

	root := t.TempDir()
	target := filepath.Join(root, "ops.md")
	if err := os.WriteFile(target, []byte(current), 0o644); err != nil {
		t.Fatal(err)
	}
	m := NewManager(root)
	name, err := m.WriteConflict("ops.md", secondDiff, "claude", *c)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Resolve(name, KeepSecond); err != nil {
		t.Fatalf("Resolve(KeepSecond): %v", err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if strings.Contains(got, "Deploy day is Monday") {
		t.Fatalf("Monday should be replaced: %q", got)
	}
	if !strings.Contains(got, "Deploy day is Thursday") {
		t.Fatalf("Thursday missing: %q", got)
	}
	if !strings.Contains(got, "Frontend framework uses SvelteKit") {
		t.Fatalf("unrelated addition was destroyed: %q", got)
	}
}

func TestConflictFallbackIgnoresUnappliedRequireApprovalRow(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "infra.md")
	os.WriteFile(target, []byte("- server IP is 10.0.0.1\n"), 0o644)

	m := NewManager(root)
	name, err := m.WriteFrom("infra.md", "- - server IP is 10.0.0.1\n+ - server IP is 10.0.0.3\n", "claude")
	if err != nil {
		t.Fatal(err)
	}

	logger, err := audit.NewLogger(root)
	if err != nil {
		t.Fatal(err)
	}
	defer logger.Close()
	// Simulate an unapplied require_approval edit whose diff mentions the line
	// currently in the file (e.g. queued/held/rejected).
	if _, err := logger.Log("ghost-agent", "ghost", "write", "infra.md", "- - server IP is 10.0.0.1\n+ - server IP is 10.0.0.2\n", "queued", "require_approval"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(target, []byte("- server IP is 10.0.0.2\n"), 0o644)

	c, err := m.Conflict(name)
	if err != nil || c == nil {
		t.Fatalf("expected conflict object (unknown first), got c=%+v err=%v", c, err)
	}
	if c.FirstAgent == "ghost-agent" || len(c.First) != 0 {
		t.Fatalf("unapplied require_approval row must never be blamed as First/FirstAgent, got %+v", c)
	}

	if err := m.Resolve(name, KeepSecond); err != nil {
		t.Fatalf("Resolve(KeepSecond): %v", err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if !strings.Contains(got, "- server IP is 10.0.0.2") || !strings.Contains(got, "- server IP is 10.0.0.3") {
		t.Fatalf("KeepSecond must leave 10.0.0.2 alone and add 10.0.0.3, got %q", got)
	}
}

func TestDetectSupersedeConflictTable(t *testing.T) {
	ts := time.Date(2026, 12, 30, 14, 2, 0, 0, time.UTC)
	tsStr := ts.Format(time.RFC3339)
	olderTs := ts.Add(-time.Minute).Format(time.RFC3339)
	entry := func(agent, diff, stamp string) audit.Entry {
		return audit.Entry{AgentID: agent, Action: "write", Diff: diff, Timestamp: stamp}
	}

	orig := "+ - Editor: Emacs\n"
	rewritten := "- - Editor: Neovim\n+ - Editor: Emacs (updated 2026-12-30; was: Editor: Neovim)\n"

	tests := []struct {
		name         string
		origDiff     string
		rewritten    string
		newer        []audit.Entry
		wantConflict bool
		wantFirst    []string
		wantSecond   []string
		wantAgent    string
		wantAt       time.Time
	}{
		{
			name:         "invented deletion matches newer non-capture addition",
			origDiff:     orig,
			rewritten:    rewritten,
			newer:        []audit.Entry{entry("codex-mcp", "+ - Editor: Neovim\n", tsStr)},
			wantConflict: true,
			wantFirst:    []string{"- Editor: Neovim"},
			wantSecond:   []string{"- Editor: Emacs"},
			wantAgent:    "codex-mcp",
			wantAt:       ts,
		},
		{
			name:         "invented deletion from capture is ignored",
			origDiff:     orig,
			rewritten:    rewritten,
			newer:        []audit.Entry{entry("capture", "+ - Editor: Neovim\n", tsStr)},
			wantConflict: false,
		},
		{
			name:         "invented deletion from capture:<provider> is ignored",
			origDiff:     orig,
			rewritten:    rewritten,
			newer:        []audit.Entry{entry("capture:claude", "+ - Editor: Neovim\n", tsStr)},
			wantConflict: false,
		},
		{
			name:         "unchanged diff never conflicts",
			origDiff:     orig,
			rewritten:    orig,
			newer:        []audit.Entry{entry("codex-mcp", "+ - Editor: Neovim\n", tsStr)},
			wantConflict: false,
		},
		{
			name:         "deletion already in origDiff is not invented",
			origDiff:     "- - Editor: Neovim\n+ - Editor: Emacs\n",
			rewritten:    "- - Editor: Neovim\n+ - Editor: Emacs (updated 2026-12-30; was: Editor: Neovim)\n",
			newer:        []audit.Entry{entry("codex-mcp", "+ - Editor: Neovim\n", tsStr)},
			wantConflict: false,
		},
		{
			name:         "newer addition of unrelated line does not conflict",
			origDiff:     orig,
			rewritten:    rewritten,
			newer:        []audit.Entry{entry("codex-mcp", "+ - Shell: Zsh\n", tsStr)},
			wantConflict: false,
		},
		{
			name:      "picks newest matching non-capture entry",
			origDiff:  orig,
			rewritten: rewritten,
			newer: []audit.Entry{
				entry("capture:claude", "+ - Editor: Neovim\n", tsStr),
				entry("gemini-mcp", "+ - Editor: Neovim\n", olderTs),
			},
			wantConflict: true,
			wantFirst:    []string{"- Editor: Neovim"},
			wantSecond:   []string{"- Editor: Emacs"},
			wantAgent:    "gemini-mcp",
			wantAt:       ts.Add(-time.Minute),
		},
		{
			name:         "empty newer returns nil",
			origDiff:     orig,
			rewritten:    rewritten,
			newer:        nil,
			wantConflict: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := DetectSupersedeConflict(tc.origDiff, tc.rewritten, tc.newer)
			if tc.wantConflict && got == nil {
				t.Fatalf("expected conflict, got nil")
			}
			if !tc.wantConflict && got != nil {
				t.Fatalf("expected nil, got conflict: %+v", got)
			}
			if !tc.wantConflict {
				return
			}
			if len(got.Old) != 0 {
				t.Fatalf("Old = %v, want empty", got.Old)
			}
			if strings.Join(got.First, "\n") != strings.Join(tc.wantFirst, "\n") {
				t.Fatalf("First = %v, want %v", got.First, tc.wantFirst)
			}
			if strings.Join(got.Second, "\n") != strings.Join(tc.wantSecond, "\n") {
				t.Fatalf("Second = %v, want %v", got.Second, tc.wantSecond)
			}
			if got.FirstAgent != tc.wantAgent {
				t.Fatalf("FirstAgent = %q, want %q", got.FirstAgent, tc.wantAgent)
			}
			if !got.FirstAt.Equal(tc.wantAt) {
				t.Fatalf("FirstAt = %v, want %v", got.FirstAt, tc.wantAt)
			}
		})
	}
}

func TestApproveThenAndResolveThenHoldLockAndLogAppliedDiff(t *testing.T) {
	cases := []struct {
		name         string
		mode         string // "approve", "keep_second", "keep_both", "keep_first"
		wantDiff     string
		wantContains string
		noMinus      bool
	}{
		{
			name:     "approve",
			mode:     "approve",
			wantDiff: "- - Deploy day is Sunday\n+ - Deploy day is Thursday\n",
		},
		{
			name:         "keep_second",
			mode:         "keep_second",
			wantDiff:     "- - Deploy day is Monday\n- - Deploy day is Sunday\n+ - Deploy day is Thursday\n",
			wantContains: "- - Deploy day is Monday",
		},
		{
			name:     "keep_both",
			mode:     "keep_both",
			wantDiff: "+ - Deploy day is Thursday\n",
			noMinus:  true,
		},
		{
			name:     "keep_first",
			mode:     "keep_first",
			wantDiff: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			target := filepath.Join(root, "ops.md")
			initial := "- Deploy day is Monday\n"
			if tc.mode == "approve" {
				initial = "- Deploy day is Sunday\n"
			}
			if err := os.WriteFile(target, []byte(initial), 0o644); err != nil {
				t.Fatal(err)
			}

			logger, err := audit.NewLogger(root)
			if err != nil {
				t.Fatal(err)
			}
			defer logger.Close()

			m := NewManager(root)
			waitingDiff := "- - Deploy day is Sunday\n+ - Deploy day is Thursday\n"
			var pname string
			if tc.mode == "approve" {
				pname, err = m.WriteFrom("ops.md", waitingDiff, "claude")
			} else {
				pname, err = m.WriteConflict("ops.md", waitingDiff, "claude", Conflict{
					Old:        []string{"- Deploy day is Sunday"},
					First:      []string{"- Deploy day is Monday"},
					Second:     []string{"- Deploy day is Thursday"},
					FirstAgent: "codex-mcp",
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			info, err := m.Info(pname)
			if err != nil {
				t.Fatal(err)
			}

			writerStarted := make(chan struct{})
			writerDone := make(chan error, 1)
			var seenWrites []audit.Entry
			var gotApplied string
			var lockHeld bool

			saved := func(appliedDiff string) {
				gotApplied = appliedDiff
				if _, serr := os.Stat(filepath.Join(root, ".lock")); serr == nil {
					lockHeld = true
				}
				// Start a second store writer while the vault lock is held.
				store2 := memory.NewStore(root)
				go func() {
					close(writerStarted)
					writerDone <- store2.Update("ops.md", "global", func(current string) (string, error) {
						var werr error
						seenWrites, werr = logger.WritesAfter("ops.md", 0, 50)
						return current, werr
					})
				}()
				<-writerStarted
				if tc.mode == "keep_first" {
					LogDecision(logger, info, "pending_reject", "human rejected")
				} else {
					info.Diff = appliedDiff
					LogDecision(logger, info, "pending_approve", "human approved")
				}
			}

			switch tc.mode {
			case "approve":
				err = m.ApproveThen(pname, saved)
			case "keep_second":
				err = m.ResolveThen(pname, KeepSecond, saved)
			case "keep_both":
				err = m.ResolveThen(pname, KeepBoth, saved)
			case "keep_first":
				err = m.ResolveThen(pname, KeepFirst, saved)
			}
			if err != nil {
				t.Fatalf("%s failed: %v", tc.mode, err)
			}
			if werr := <-writerDone; werr != nil {
				t.Fatalf("second writer failed: %v", werr)
			}

			if !lockHeld {
				t.Fatal("expected vault .lock file to exist during saved callback")
			}
			if gotApplied != tc.wantDiff {
				t.Fatalf("appliedDiff = %q, want %q", gotApplied, tc.wantDiff)
			}
			if tc.wantContains != "" && !strings.Contains(gotApplied, tc.wantContains) {
				t.Fatalf("appliedDiff %q missing %q", gotApplied, tc.wantContains)
			}
			if tc.noMinus {
				for _, line := range strings.Split(gotApplied, "\n") {
					if strings.HasPrefix(line, "-") {
						t.Fatalf("KeepBoth appliedDiff must contain no '-' line, got %q", gotApplied)
					}
				}
			}

			if tc.mode == "keep_first" {
				if len(seenWrites) != 0 {
					t.Fatalf("keep_first should leave WritesAfter empty, got %+v", seenWrites)
				}
				return
			}
			found := false
			for _, w := range seenWrites {
				if w.Action == "pending_approve" && w.Diff == tc.wantDiff {
					found = true
				}
			}
			if !found {
				t.Fatalf("blocked writer did not see pending_approve diff %q in WritesAfter: %+v", tc.wantDiff, seenWrites)
			}
		})
	}
}

func TestResolveKeepBothDeletionOnly(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "ops.md")
	initial := "- Deploy day is Monday\n- Old fact\n"
	if err := os.WriteFile(target, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}
	m := NewManager(root)
	name, err := m.WriteConflict("ops.md", "- - Old fact\n", "claude", Conflict{
		Old:        []string{"- Old fact"},
		First:      []string{"- Deploy day is Monday"},
		FirstAgent: "codex-mcp",
	})
	if err != nil {
		t.Fatal(err)
	}
	called := false
	err = m.ResolveThen(name, KeepBoth, func(string) { called = true })
	if err == nil || err.Error() != ErrKeepBothDeletionOnlyMsg {
		t.Fatalf("ResolveThen(KeepBoth) err = %v, want %q", err, ErrKeepBothDeletionOnlyMsg)
	}
	if called {
		t.Fatal("callback must not run when KeepBoth is refused for deletion-only edit")
	}
	if data, _ := os.ReadFile(target); string(data) != initial {
		t.Fatalf("target changed: got %q, want %q", data, initial)
	}
	if list, _ := m.List(); len(list) != 1 {
		t.Fatalf("pending entry was not kept waiting: %+v", list)
	}
}
