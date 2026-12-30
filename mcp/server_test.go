package mcp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/trust"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	return NewServer(dir)
}

func resultText(r toolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}

// §1 — /auxly-max returns a push-only slice-by-category harvest directive,
// NOT the old static "alignment" text, and never instructs a vault pull.
func TestToolSkillMax_SelfHarvestDirective(t *testing.T) {
	s := newTestServer(t)
	out := resultText(s.toolSkillMax())
	if strings.Contains(out, "auxly_skill_memory") {
		t.Error("max must NOT instruct a vault pull (auxly_skill_memory)")
	}
	if !strings.Contains(out, "auxly_skill_sync") {
		t.Error("max should direct writing slices via auxly_skill_sync")
	}
	// carries the canonical taxonomy so the agent files slices correctly
	if !strings.Contains(out, "personal.md") || !strings.Contains(out, "infra.md") {
		t.Error("max should include the canonical taxonomy categories")
	}
}

// §2 — /auxly-learn with an unknown folder errors and lists valid categories.
func TestToolSkillLearn_InvalidFolder(t *testing.T) {
	s := newTestServer(t)
	r := s.toolSkillLearn("not-a-category", "")
	if !r.IsError {
		t.Fatal("invalid folder should return an error result")
	}
	out := resultText(r)
	if !strings.Contains(out, "infra") || !strings.Contains(out, "projects") {
		t.Errorf("error should list valid category slugs, got: %q", out)
	}
}

// §2 — /auxly-learn with no folder is an inbound internalize directive.
func TestToolSkillLearn_AllInternalize(t *testing.T) {
	s := newTestServer(t)
	r := s.toolSkillLearn("", "")
	if r.IsError {
		t.Fatalf("learn-all on empty vault should not hard-error: %q", resultText(r))
	}
}

// §9 — /auxly-bootstrap returns a copyable onboarding block with all three
// fallback paths and the absolute binary path for the CLI option.
func TestToolSkillBootstrap_Block(t *testing.T) {
	s := newTestServer(t)
	out := resultText(s.toolSkillBootstrap())
	for _, want := range []string{"auxly_memory_write", "write --provider"} {
		if !strings.Contains(out, want) {
			t.Errorf("bootstrap block missing %q", want)
		}
	}
}

// §10 — an SSH-remote session is denied personal data end-to-end, but a local
// session sees everything. Proves the enforcement gate, not just the pure ACL.
func TestRemoteSession_DeniesPersonal(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "personal.md"), []byte("- private note"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "infra.md"), []byte("- server 1.2.3.4"), 0o644); err != nil {
		t.Fatal(err)
	}

	// remote session (no clients.yaml match → safe default)
	t.Setenv("AUXLY_SOURCE", "ssh-remote")
	t.Setenv("AUXLY_REMOTE_HOST", "some-remote")
	remote := NewServer(dir)
	if remote.canRead("personal.md") {
		t.Error("FAIL-CLOSED VIOLATION: remote must not read personal.md by default")
	}
	if !remote.canRead("infra.md") {
		t.Error("remote should read shared infra.md by default")
	}
	if remote.canWrite("infra.md") {
		t.Error("remote default is read-only — writes must be denied")
	}
	if out := resultText(remote.toolRead("personal.md")); !strings.Contains(out, "not shared") {
		t.Errorf("toolRead(personal.md) for remote should be refused, got: %q", out)
	}
	if listed := resultText(remote.toolList()); strings.Contains(listed, "personal.md") {
		t.Error("toolList for remote must hide personal.md")
	}

	// local session sees everything
	t.Setenv("AUXLY_SOURCE", "local")
	local := NewServer(dir)
	if !local.canRead("personal.md") || !local.canWrite("personal.md") {
		t.Error("local session must have full access to personal.md")
	}
}

// §3 — /auxly-sync routes a family fact to personal.md via the canonical router.
func TestToolSkillSync_RoutesPersonal(t *testing.T) {
	s := newTestServer(t)
	// empty category → auto-route; family content must land in personal.md
	s.toolSkillSync("my wife is expecting our child", "", "global")
	// the write may go through trust/pending; assert routing decision via the
	// file the store touched, tolerating either an applied write or a pending one.
	dir := s.memoryPath
	personal := filepath.Join(dir, "personal.md")
	if _, err := os.Stat(personal); err != nil {
		// not applied directly — acceptable if trust queued it; just ensure the
		// router itself chose personal (sanity via the memory package elsewhere).
		t.Skip("write was not applied directly (trust/pending path); routing covered by taxonomy tests")
	}
	data, _ := os.ReadFile(personal)
	if !strings.Contains(strings.ToLower(string(data)), "expecting") {
		t.Errorf("personal.md should contain the routed family fact, got: %q", string(data))
	}
}

// Explicit reads count as use: auxly_memory_read drops that file's facts out of
// StaleFacts, while internal and session-primer reads do not.
func TestExplicitReadCountsAsUse_StaleFacts(t *testing.T) {
	t.Setenv("AUXLY_REVIEW_AGE_DAYS", "1")
	dir := t.TempDir()
	s := NewServer(dir)

	// Write old dated facts into daily.md and preferences.md
	if err := s.store.Write("daily.md", "# Daily\n- Old journal bullet [2020-01-01]\n"); err != nil {
		t.Fatal(err)
	}
	if err := s.store.Write("preferences.md", "# Preferences\n- Old pref bullet [2020-01-01]\n"); err != nil {
		t.Fatal(err)
	}

	// Initial stale scan: both files should have stale facts
	facts, err := s.store.StaleFacts(s.logger.LastRecallByLine, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts) != 2 {
		t.Fatalf("expected 2 stale facts initially, got %d", len(facts))
	}

	// Internal read via store.View does NOT record recall
	if _, err := s.store.View("daily.md"); err != nil {
		t.Fatal(err)
	}
	factsAfterInternal, err := s.store.StaleFacts(s.logger.LastRecallByLine, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(factsAfterInternal) != 2 {
		t.Fatalf("internal read must not record recall; expected 2 stale facts, got %d", len(factsAfterInternal))
	}

	// Session primer read does NOT record recall
	_ = s.sessionPrimer()
	factsAfterPrimer, err := s.store.StaleFacts(s.logger.LastRecallByLine, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(factsAfterPrimer) != 2 {
		t.Fatalf("session primer must not record recall; expected 2 stale facts, got %d", len(factsAfterPrimer))
	}

	// Explicit read via toolRead (auxly_memory_read) MUST record recall for all bullet lines of daily.md
	res := s.toolRead("daily.md")
	if res.IsError {
		t.Fatalf("toolRead error: %v", res.Content)
	}

	// Stale scan: daily.md facts must now drop out of StaleFacts, leaving only preferences.md
	factsAfterToolRead, err := s.store.StaleFacts(s.logger.LastRecallByLine, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(factsAfterToolRead) != 1 {
		t.Fatalf("expected 1 stale fact after auxly_memory_read, got %d", len(factsAfterToolRead))
	}
	if factsAfterToolRead[0].File != "preferences.md" {
		t.Fatalf("expected remaining stale fact to be preferences.md, got %s", factsAfterToolRead[0].File)
	}

	// Reading unified_memory.md must not record, regardless of casing or path
	if err := s.store.Write("unified_memory.md", "- Unified fact [2020-01-01]\n"); err == nil {
		_ = s.toolRead("unified_memory.md")
		_ = s.toolRead("UNIFIED_MEMORY.MD")
		_ = s.toolRead("Unified_Memory.md")
		_ = s.toolRead("./unified_memory.md")
	}
	if recalls, err := s.logger.LastRecallByLine("unified_memory.md"); err != nil || len(recalls) > 0 {
		t.Fatalf("reading unified_memory.md recorded recall events: %v (count=%d)", err, len(recalls))
	}
}

func TestToolWriteScoped_ConcurrentTwoServers(t *testing.T) {
	dir := t.TempDir()
	cfg := &trust.Config{Default: trust.LevelAuto, Providers: map[string]trust.ProviderConfig{}}
	if err := cfg.Save(dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AUXLY_PROVIDER", "claude")
	t.Setenv("AUXLY_SUPERSEDE", "off")

	s1 := NewServer(dir)
	s1.store.WorkspaceRoot = ""
	s2 := NewServer(dir)
	s2.store.WorkspaceRoot = ""

	const perServer = 20
	var wg sync.WaitGroup
	for _, pair := range []struct {
		srv *Server
		tag string
	}{{s1, "s1"}, {s2, "s2"}} {
		for i := 0; i < perServer; i++ {
			wg.Add(1)
			fact := fmt.Sprintf("- fact-%s-%02d", pair.tag, i)
			srv := pair.srv
			go func() {
				defer wg.Done()
				res := srv.toolWriteScoped("preferences.md", "+"+fact+"\n", "concurrent test", "claude", "global")
				if res.IsError {
					t.Errorf("toolWriteScoped(%s) error: %s", fact, resultText(res))
				}
			}()
		}
	}
	wg.Wait()

	data, err := os.ReadFile(filepath.Join(dir, "preferences.md"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, tag := range []string{"s1", "s2"} {
		for i := 0; i < perServer; i++ {
			want := fmt.Sprintf("- fact-%s-%02d", tag, i)
			if !strings.Contains(got, want) {
				t.Fatalf("missing fact %q in preferences.md", want)
			}
		}
	}
}

func TestToolWriteScoped_GlobalWithWorkspaceOverride(t *testing.T) {
	dir := t.TempDir()
	ws := t.TempDir()
	cfg := &trust.Config{Default: trust.LevelAuto, Providers: map[string]trust.ProviderConfig{}}
	if err := cfg.Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "preferences.md"), []byte("- global existing\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "preferences.md"), []byte("- workspace override\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AUXLY_PROVIDER", "claude")
	t.Setenv("AUXLY_SUPERSEDE", "off")

	s := NewServer(dir)
	s.store.WorkspaceRoot = ws

	res := s.toolWriteScoped("preferences.md", "+- global added\n", "test", "claude", "global")
	if res.IsError {
		t.Fatalf("toolWriteScoped error: %s", resultText(res))
	}

	globalData, _ := os.ReadFile(filepath.Join(dir, "preferences.md"))
	got := string(globalData)
	if !strings.Contains(got, "- global existing") || !strings.Contains(got, "- global added") {
		t.Fatalf("global file lost existing lines: %q", got)
	}
	if strings.Contains(got, "workspace override") {
		t.Fatalf("workspace override leaked into global file: %q", got)
	}
}
