package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/memory"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/pending"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/sharing"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/trust"
)

func newAutoPair(t *testing.T, initial string) (dir string, s1, s2 *Server) {
	t.Helper()
	dir = t.TempDir()
	cfg := &trust.Config{Default: trust.LevelAuto, Providers: map[string]trust.ProviderConfig{}}
	if err := cfg.Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AUXLY_SUPERSEDE", "off")
	t.Setenv("AUXLY_PROVIDER", "claude")

	s1 = NewServer(dir)
	s1.store.WorkspaceRoot = ""
	s2 = NewServer(dir)
	s2.store.WorkspaceRoot = ""
	return dir, s1, s2
}

func TestTwoServersReplaceReplaceConflictAndReRead(t *testing.T) {
	dir, s1, s2 := newAutoPair(t, "- Deploy day is Sunday\n")

	if r := s1.toolRead("./notes.md"); r.IsError {
		t.Fatal(resultText(r))
	}
	if r := s2.toolRead("notes.md"); r.IsError {
		t.Fatal(resultText(r))
	}

	r1 := s1.toolWriteScoped("notes.md", "- - Deploy day is Sunday\n+ - Deploy day is Monday\n", "move deploy", "claude", "global")
	if r1.IsError || !strings.Contains(resultText(r1), "Synced") {
		t.Fatalf("first write should succeed: %s", resultText(r1))
	}
	afterFirst, _ := os.ReadFile(filepath.Join(dir, "notes.md"))
	if !strings.Contains(string(afterFirst), "Deploy day is Monday") {
		t.Fatalf("expected Monday after first write: %q", afterFirst)
	}

	r2 := s2.toolWriteScoped("notes.md", "- - Deploy day is Sunday\n+ - Deploy day is Thursday\n", "move deploy", "claude", "global")
	txt := resultText(r2)
	if !strings.Contains(txt, "Not saved") || !strings.Contains(txt, "auxly approve") || !strings.Contains(txt, "Deploy day is Monday") {
		t.Fatalf("second write should be held with both versions: %s", txt)
	}

	data, _ := os.ReadFile(filepath.Join(dir, "notes.md"))
	if string(data) != string(afterFirst) {
		t.Fatalf("conflicted write must not modify notes.md: got %q, want %q", data, afterFirst)
	}

	// auxly_pending_list marks held conflicts with (conflict).
	pl := resultText(s2.toolPendingList())
	if !strings.Contains(pl, "(conflict)") {
		t.Fatalf("expected (conflict) marker in pending list, got: %s", pl)
	}

	// After re-reading notes.md, s2 can save directly.
	if r := s2.toolRead("notes.md"); r.IsError {
		t.Fatal(resultText(r))
	}
	r3 := s2.toolWriteScoped("notes.md", "- - Deploy day is Monday\n+ - Deploy day is Friday\n", "updated", "claude", "global")
	if r3.IsError || !strings.Contains(resultText(r3), "Synced") {
		t.Fatalf("write after re-read should succeed: %s", resultText(r3))
	}
	data, _ = os.ReadFile(filepath.Join(dir, "notes.md"))
	if !strings.Contains(string(data), "Deploy day is Friday") {
		t.Fatalf("expected Friday after re-read save: %q", data)
	}
}

func TestTwoServersAppendAppendConflict(t *testing.T) {
	dir, s1, s2 := newAutoPair(t, "# Notes\n")
	s1.toolRead("notes.md")
	s2.toolRead("notes.md")

	if r := s1.toolWriteScoped("notes.md", "+ - API server listens on port 8080\n", "a", "claude", "global"); r.IsError {
		t.Fatal(resultText(r))
	}
	r2 := s2.toolWriteScoped("notes.md", "+ - API server listens on port 9090\n", "b", "claude", "global")
	if !strings.Contains(resultText(r2), "Not saved") {
		t.Fatalf("similar append should be held as conflict: %s", resultText(r2))
	}
	data, _ := os.ReadFile(filepath.Join(dir, "notes.md"))
	if strings.Contains(string(data), "9090") {
		t.Fatalf("held append leaked into notes.md: %q", data)
	}
}

func TestOwnWriteAndUnrelatedFactsSaveDirectly(t *testing.T) {
	dir, s1, s2 := newAutoPair(t, "# Notes\n")
	s1.toolRead("notes.md")
	s2.toolRead("notes.md")

	// s1 writes twice without re-reading — own writes never conflict.
	r1 := s1.toolWriteScoped("notes.md", "+ - API server listens on port 8080\n", "a", "claude", "global")
	r2 := s1.toolWriteScoped("notes.md", "+ - API server listens on port 9090\n", "b", "claude", "global")
	if !strings.Contains(resultText(r1), "Synced") || !strings.Contains(resultText(r2), "Synced") {
		t.Fatalf("own writes must not conflict: r1=%q r2=%q", resultText(r1), resultText(r2))
	}

	// s2 writes an unrelated fact without re-reading — saves directly.
	r3 := s2.toolWriteScoped("notes.md", "+ - Frontend stack uses SvelteKit\n", "c", "claude", "global")
	if !strings.Contains(resultText(r3), "Synced") {
		t.Fatalf("unrelated fact must save directly: %s", resultText(r3))
	}
	data, _ := os.ReadFile(filepath.Join(dir, "notes.md"))
	if !strings.Contains(string(data), "SvelteKit") {
		t.Fatalf("unrelated fact missing from notes.md: %q", data)
	}
}

func TestRemoteConflictHidesUnreadableCurrentVersion(t *testing.T) {
	_, s1, s2 := newAutoPair(t, "- Deploy day is Sunday\n")
	s1.toolRead("notes.md")
	s2.toolRead("notes.md")
	s1.toolWriteScoped("notes.md", "- - Deploy day is Sunday\n+ - Deploy day is Monday\n", "a", "claude", "global")

	// Remote peer granted write-only on notes.md (cannot read it).
	s2.isRemote = true
	s2.share = &sharing.ClientShare{
		SharedFiles: []string{"projects.md"},
		WriteFiles:  []string{"notes.md"},
	}
	if s2.canRead("notes.md") || !s2.canWrite("notes.md") {
		t.Skip("sharing policy does not allow write-only notes.md")
	}
	r := s2.toolWriteScoped("notes.md", "- - Deploy day is Sunday\n+ - Deploy day is Thursday\n", "b", "claude", "global")
	txt := resultText(r)
	if !strings.Contains(txt, "Not saved") {
		t.Fatalf("expected conflict reply, got: %s", txt)
	}
	if strings.Contains(txt, "Deploy day is Monday") {
		t.Fatalf("conflict reply leaked unreadable current version: %s", txt)
	}
}

func TestInventedDeletionsPresentFallback(t *testing.T) {
	orig := "+ - new fact\n"
	rewritten := "- - old fact\n+ - new fact (updated 2026-12-30; was: old fact)\n"
	if inventedDeletionsPresent("- other line\n", orig, rewritten) {
		t.Fatal("expected false when invented deletion is absent from current")
	}
	if !inventedDeletionsPresent("- old fact\n", orig, rewritten) {
		t.Fatal("expected true when invented deletion is present in current")
	}
}

func TestUnifiedMemoryReadAdvancesDefaultMark(t *testing.T) {
	dir, s1, s2 := newAutoPair(t, "- Deploy day is Sunday\n")
	s2.toolRead("notes.md")
	s1.toolWriteScoped("notes.md", "- - Deploy day is Sunday\n+ - Deploy day is Monday\n", "a", "claude", "global")

	// Reading unified_memory.md refreshes defaultSeen for all files.
	if r := s2.toolRead("unified_memory.md"); r.IsError {
		t.Fatalf("read unified_memory.md: %s", resultText(r))
	}
	r := s2.toolWriteScoped("notes.md", "- - Deploy day is Monday\n+ - Deploy day is Tuesday\n", "b", "claude", "global")
	if !strings.Contains(resultText(r), "Synced") {
		t.Fatalf("write after reading unified_memory.md should succeed: %s", resultText(r))
	}
	data, _ := os.ReadFile(filepath.Join(dir, "notes.md"))
	if !strings.Contains(string(data), "Deploy day is Tuesday") {
		t.Fatalf("expected Tuesday: %q", data)
	}
}

func TestWorkspaceScopeSkipsStaleCheck(t *testing.T) {
	dir, s1, s2 := newAutoPair(t, "- Deploy day is Sunday\n")
	wsRoot := t.TempDir()
	s1.store.WorkspaceRoot = wsRoot
	s2.store.WorkspaceRoot = wsRoot

	// Seed the workspace copy and have both servers read it.
	if err := os.WriteFile(filepath.Join(wsRoot, "notes.md"), []byte("- Deploy day is Sunday\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s1.toolRead("notes.md")
	s2.toolRead("notes.md")

	r1 := s1.toolWriteScoped("notes.md", "- - Deploy day is Sunday\n+ - Deploy day is Monday\n", "first", "claude", "workspace")
	if r1.IsError || !strings.Contains(resultText(r1), "Synced") {
		t.Fatalf("first workspace write failed: %s", resultText(r1))
	}

	// Without re-reading, s2 writes to workspace scope — must save directly, never queue.
	r2 := s2.toolWriteScoped("notes.md", "- - Deploy day is Sunday\n+ - Deploy day is Thursday\n", "second", "claude", "workspace")
	if r2.IsError || !strings.Contains(resultText(r2), "Synced") {
		t.Fatalf("workspace write should skip stale check and save directly: %s", resultText(r2))
	}
	wsData, _ := os.ReadFile(filepath.Join(wsRoot, "notes.md"))
	if !strings.Contains(string(wsData), "Deploy day is Thursday") {
		t.Fatalf("expected Thursday in workspace file: %q", wsData)
	}
	globalData, _ := os.ReadFile(filepath.Join(dir, "notes.md"))
	if string(globalData) != "- Deploy day is Sunday\n" {
		t.Fatalf("global file should be untouched: %q", globalData)
	}
	if list, _ := s2.pendingMgr.List(); len(list) != 0 {
		t.Fatalf("workspace write must not queue into global pending: %+v", list)
	}
}

func TestSkillLearnAdvancesSeenMark(t *testing.T) {
	dir, s1, s2 := newAutoPair(t, "- Deploy day is Sunday\n")
	if err := os.WriteFile(filepath.Join(dir, "projects.md"), []byte("- Deploy day is Sunday\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// s2 reads both via toolSkillLearn (whole vault) AFTER s1 edits projects.md.
	r1 := s1.toolWriteScoped("projects.md", "- - Deploy day is Sunday\n+ - Deploy day is Monday\n", "first", "claude", "global")
	if r1.IsError || !strings.Contains(resultText(r1), "Synced") {
		t.Fatalf("first write failed: %s", resultText(r1))
	}
	if r := s2.toolSkillLearn("", ""); r.IsError {
		t.Fatalf("whole-vault learn failed: %s", resultText(r))
	}
	// Because whole-vault learn set the seen mark for projects.md, s2 can edit it directly.
	r2 := s2.toolWriteScoped("projects.md", "- - Deploy day is Monday\n+ - Deploy day is Tuesday\n", "after learn", "claude", "global")
	if r2.IsError || !strings.Contains(resultText(r2), "Synced") {
		t.Fatalf("write after whole-vault learn should succeed: %s", resultText(r2))
	}

	// Same check for single-category learn.
	r3 := s1.toolWriteScoped("projects.md", "- - Deploy day is Tuesday\n+ - Deploy day is Wednesday\n", "third", "claude", "global")
	if r3.IsError || !strings.Contains(resultText(r3), "Synced") {
		t.Fatalf("third write failed: %s", resultText(r3))
	}
	if r := s2.toolSkillLearn("projects", ""); r.IsError {
		t.Fatalf("scoped learn failed: %s", resultText(r))
	}
	r4 := s2.toolWriteScoped("projects.md", "- - Deploy day is Wednesday\n+ - Deploy day is Friday\n", "after scoped learn", "claude", "global")
	if r4.IsError || !strings.Contains(resultText(r4), "Synced") {
		t.Fatalf("write after scoped learn should succeed: %s", resultText(r4))
	}
}

func TestThreeServersHumanKeepSecondAndRequireApprovalAreDetectedAsNewer(t *testing.T) {
	t.Run("keep_second", func(t *testing.T) {
		dir, sA, sB := newAutoPair(t, "- Deploy day is Sunday\n")
		sC := NewServer(dir)
		sC.store.WorkspaceRoot = ""

		if r := sA.toolRead("notes.md"); r.IsError {
			t.Fatal(resultText(r))
		}
		if r := sB.toolRead("notes.md"); r.IsError {
			t.Fatal(resultText(r))
		}
		// A replaces Sunday -> Monday.
		rA := sA.toolWriteScoped("notes.md", "- - Deploy day is Sunday\n+ - Deploy day is Monday\n", "a", "claude", "global")
		if rA.IsError || !strings.Contains(resultText(rA), "Synced") {
			t.Fatalf("A write failed: %s", resultText(rA))
		}
		// B replaces Sunday -> Thursday (held as conflict).
		rB := sB.toolWriteScoped("notes.md", "- - Deploy day is Sunday\n+ - Deploy day is Thursday\n", "b", "claude", "global")
		if !strings.Contains(resultText(rB), "Not saved") {
			t.Fatalf("B write should be held: %s", resultText(rB))
		}
		// C reads between queueing and resolution.
		if r := sC.toolRead("notes.md"); r.IsError {
			t.Fatal(resultText(r))
		}

		entries, err := sB.pendingMgr.List()
		if err != nil || len(entries) != 1 {
			t.Fatalf("expected 1 pending entry, got %+v err=%v", entries, err)
		}
		info, err := sB.pendingMgr.Info(entries[0].Name)
		if err != nil {
			t.Fatal(err)
		}
		if err := sB.pendingMgr.Resolve(entries[0].Name, pending.KeepSecond); err != nil {
			t.Fatalf("Resolve(KeepSecond): %v", err)
		}
		pending.LogDecision(sB.logger, info, "pending_approve", "human approved")

		// C replaces the ORIGINAL line: must be held, not saved.
		rC := sC.toolWriteScoped("notes.md", "- - Deploy day is Sunday\n+ - Deploy day is Friday\n", "c", "claude", "global")
		txt := resultText(rC)
		if !strings.Contains(txt, "Not saved") || strings.Contains(txt, "Synced") {
			t.Fatalf("C stale write after KeepSecond should be held, got: %s", txt)
		}
		data, _ := os.ReadFile(filepath.Join(dir, "notes.md"))
		if !strings.Contains(string(data), "Deploy day is Thursday") || strings.Contains(string(data), "Deploy day is Friday") {
			t.Fatalf("notes.md should keep Thursday and not apply Friday: %q", data)
		}
	})

	t.Run("require_approval_approved", func(t *testing.T) {
		dir, sA, sC := newAutoPair(t, "- Deploy day is Sunday\n")
		// Make provider "codex" require_approval while "claude" stays auto.
		cfg, err := trust.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Providers["codex"] = trust.ProviderConfig{TrustLevel: trust.LevelRequireApproval}
		if err := cfg.Save(dir); err != nil {
			t.Fatal(err)
		}
		t.Setenv("AUXLY_PROVIDER", "codex")
		rA := sA.toolWriteScoped("notes.md", "- - Deploy day is Sunday\n+ - Deploy day is Thursday\n", "codex edit", "codex", "global")
		if !strings.Contains(resultText(rA), "queued for approval") {
			t.Fatalf("expected require_approval write to be queued: %s", resultText(rA))
		}
		// C reads while codex's edit is queued.
		t.Setenv("AUXLY_PROVIDER", "claude")
		if r := sC.toolRead("notes.md"); r.IsError {
			t.Fatal(resultText(r))
		}

		entries, err := sA.pendingMgr.List()
		if err != nil || len(entries) != 1 {
			t.Fatalf("expected 1 pending entry, got %+v err=%v", entries, err)
		}
		info, err := sA.pendingMgr.Info(entries[0].Name)
		if err != nil {
			t.Fatal(err)
		}
		if err := sA.pendingMgr.Approve(entries[0].Name); err != nil {
			t.Fatalf("Approve: %v", err)
		}
		pending.LogDecision(sA.logger, info, "pending_approve", "human approved")

		// C replaces the ORIGINAL line: must be held, not saved.
		rC := sC.toolWriteScoped("notes.md", "- - Deploy day is Sunday\n+ - Deploy day is Friday\n", "c", "claude", "global")
		txt := resultText(rC)
		if !strings.Contains(txt, "Not saved") || strings.Contains(txt, "Synced") {
			t.Fatalf("C stale write after approved require_approval edit should be held, got: %s", txt)
		}
		data, _ := os.ReadFile(filepath.Join(dir, "notes.md"))
		if !strings.Contains(string(data), "Deploy day is Thursday") || strings.Contains(string(data), "Deploy day is Friday") {
			t.Fatalf("notes.md should keep Thursday and not apply Friday: %q", data)
		}
	})
}

func TestSupersedeConflictHoldCaptureAndSelf(t *testing.T) {
	editorEmb := func() memory.Embedder {
		return mapEmbedder{enabled: true, vecs: map[string][]float32{
			"- Editor: Neovim": {1, 0, 0, 0},
			"- Editor: Emacs":  {1, 0, 0.05, 0},
		}}
	}

	t.Run("other_agent_held", func(t *testing.T) {
		dir, sA, sB := newAutoPair(t, "# Notes\n")
		t.Setenv("AUXLY_SUPERSEDE", "on")
		sA.newEmbedder = editorEmb
		sB.newEmbedder = editorEmb

		if r := sA.toolRead("notes.md"); r.IsError {
			t.Fatal(resultText(r))
		}
		if r := sB.toolRead("notes.md"); r.IsError {
			t.Fatal(resultText(r))
		}
		rA := sA.toolWriteScoped("notes.md", "+- Editor: Neovim\n", "a", "claude", "global")
		if rA.IsError || !strings.Contains(resultText(rA), "Synced") {
			t.Fatalf("A write failed: %s", resultText(rA))
		}
		rB := sB.toolWriteScoped("notes.md", "+- Editor: Emacs\n", "b", "claude", "global")
		txt := resultText(rB)
		if !strings.Contains(txt, "Not saved") || !strings.Contains(txt, "auxly approve") {
			t.Fatalf("B write should be held by supersede conflict check: %s", txt)
		}
		data, _ := os.ReadFile(filepath.Join(dir, "notes.md"))
		if !strings.Contains(string(data), "- Editor: Neovim") {
			t.Fatalf("Neovim must remain in notes.md: %q", data)
		}
		if strings.Contains(string(data), "Emacs") {
			t.Fatalf("Emacs must not be written when held: %q", data)
		}
	})

	t.Run("capture_replaced", func(t *testing.T) {
		dir, _, sB := newAutoPair(t, "# Notes\n")
		t.Setenv("AUXLY_SUPERSEDE", "on")
		sB.newEmbedder = editorEmb

		if r := sB.toolRead("notes.md"); r.IsError {
			t.Fatal(resultText(r))
		}
		if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("# Notes\n- Editor: Neovim\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := sB.logger.Log("capture", "claude", "write", "notes.md", "+- Editor: Neovim\n", "auto-captured", trust.LevelAuto); err != nil {
			t.Fatal(err)
		}
		rB := sB.toolWriteScoped("notes.md", "+- Editor: Emacs\n", "b", "claude", "global")
		txt := resultText(rB)
		if rB.IsError || !strings.Contains(txt, "Synced") {
			t.Fatalf("capture line should be replaced as today: %s", txt)
		}
		data, _ := os.ReadFile(filepath.Join(dir, "notes.md"))
		if !strings.Contains(string(data), "Editor: Emacs (updated ") || !strings.Contains(string(data), "was: Editor: Neovim") {
			t.Fatalf("expected Neovim to be replaced with Emacs + was trace: %q", data)
		}
	})

	t.Run("same_agent_self_replace", func(t *testing.T) {
		dir, sA, _ := newAutoPair(t, "# Notes\n")
		t.Setenv("AUXLY_SUPERSEDE", "on")
		sA.newEmbedder = editorEmb

		if r := sA.toolRead("notes.md"); r.IsError {
			t.Fatal(resultText(r))
		}
		r1 := sA.toolWriteScoped("notes.md", "+- Editor: Neovim\n", "a1", "claude", "global")
		if r1.IsError || !strings.Contains(resultText(r1), "Synced") {
			t.Fatalf("first write failed: %s", resultText(r1))
		}
		r2 := sA.toolWriteScoped("notes.md", "+- Editor: Emacs\n", "a2", "claude", "global")
		txt := resultText(r2)
		if r2.IsError || !strings.Contains(txt, "Synced") {
			t.Fatalf("same agent replacing its own line should succeed: %s", txt)
		}
		data, _ := os.ReadFile(filepath.Join(dir, "notes.md"))
		if !strings.Contains(string(data), "Editor: Emacs (updated ") || !strings.Contains(string(data), "was: Editor: Neovim") {
			t.Fatalf("expected self-replace with was trace: %q", data)
		}
	})
}
