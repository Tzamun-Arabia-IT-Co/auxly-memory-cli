package cmd

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/audit"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/pending"
)

func resetApproveFlags() {
	approveForce = false
	approveKeep = ""
	approveAll = false
	approveAgent = ""
	approveFile = ""
}

func captureApproveStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	fn()
	w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	io.Copy(&buf, r)
	r.Close()
	return buf.String()
}

func TestApproveConflictShowAndKeepValidation(t *testing.T) {
	home := t.TempDir()
	memDir := filepath.Join(home, ".auxly", "memory")
	if err := os.MkdirAll(memDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	os.WriteFile(filepath.Join(memDir, "notes.md"), []byte("- Deploy day is Monday\n"), 0o644)

	mgr := pending.NewManager(memDir)
	conflictName, err := mgr.WriteConflict("notes.md", "- - Deploy day is Sunday\n+ - Deploy day is Thursday\n", "claude", pending.Conflict{
		Old:        []string{"- Deploy day is Sunday"},
		First:      []string{"- Deploy day is Monday"},
		Second:     []string{"- Deploy day is Thursday"},
		FirstAgent: "codex-mcp",
		FirstAt:    time.Date(2026, 12, 30, 14, 2, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	normalName, err := mgr.WriteFrom("notes.md", "+ - Unrelated note\n", "claude")
	if err != nil {
		t.Fatal(err)
	}

	// Bulk approve skips the held conflict and applies the normal pending.
	resetApproveFlags()
	approveAll = true
	out := captureApproveStdout(t, func() {
		if err := runApprove(nil, nil); err != nil {
			t.Fatalf("bulk approve error: %v", err)
		}
	})
	if !strings.Contains(out, "skipped (conflict)") || !strings.Contains(out, conflictName) {
		t.Fatalf("bulk approve did not skip conflict: %s", out)
	}
	data, _ := os.ReadFile(filepath.Join(memDir, "notes.md"))
	if !strings.Contains(string(data), "Unrelated note") || strings.Contains(string(data), "Thursday") {
		t.Fatalf("unexpected notes.md after bulk approve: %q", data)
	}

	// --keep validation errors.
	resetApproveFlags()
	approveAll = true
	approveKeep = "first"
	if err := runApprove(nil, nil); err == nil {
		t.Fatal("expected error combining --keep with bulk flags")
	}

	resetApproveFlags()
	approveKeep = "invalid"
	if err := runApprove(nil, []string{conflictName}); err == nil {
		t.Fatal("expected error for invalid --keep value")
	}

	freshNormal, _ := mgr.WriteFrom("notes.md", "+ - Second unrelated\n", "claude")
	resetApproveFlags()
	approveKeep = "first"
	if err := runApprove(nil, []string{freshNormal}); err == nil {
		t.Fatal("expected error using --keep on non-conflict entry")
	}
	_ = normalName

	// Single approve on conflict prints both versions and returns non-nil error.
	resetApproveFlags()
	var runErr error
	out = captureApproveStdout(t, func() {
		runErr = runApprove(nil, []string{conflictName})
	})
	if runErr == nil {
		t.Fatal("expected non-zero error for unresolved conflict")
	}
	for _, want := range []string{"Two agents changed the same fact in notes.md", "codex-mcp", "- Deploy day is Monday", "- Deploy day is Thursday", "replaces: - Deploy day is Sunday", "--keep first", "--keep second", "--keep both"} {
		if !strings.Contains(out, want) {
			t.Fatalf("conflict view missing %q:\n%s", want, out)
		}
	}

	// --keep first logs pending_reject and keeps Monday.
	resetApproveFlags()
	approveKeep = "first"
	captureApproveStdout(t, func() {
		if err := runApprove(nil, []string{conflictName}); err != nil {
			t.Fatalf("--keep first error: %v", err)
		}
	})
	data, _ = os.ReadFile(filepath.Join(memDir, "notes.md"))
	if !strings.Contains(string(data), "Monday") || strings.Contains(string(data), "Thursday") {
		t.Fatalf("expected Monday kept: %q", data)
	}
	logger, err := audit.NewLogger(memDir)
	if err != nil {
		t.Fatal(err)
	}
	defer logger.Close()
	tail, _ := logger.Tail(5)
	foundReject := false
	for _, e := range tail {
		if e.Action == "pending_reject" && e.File == "notes.md" {
			foundReject = true
			if e.Diff != "" {
				t.Fatalf("expected empty diff on pending_reject, got %q", e.Diff)
			}
		}
	}
	if !foundReject {
		t.Fatalf("expected pending_reject audit row, got: %+v", tail)
	}
	// Bulk approve logs pending_approve with the pending entry's diff.
	bulkDiff := "+ - Bulk approved fact\n"
	if _, err := mgr.WriteFrom("notes.md", bulkDiff, "claude"); err != nil {
		t.Fatal(err)
	}
	resetApproveFlags()
	approveAll = true
	captureApproveStdout(t, func() {
		if err := runApprove(nil, nil); err != nil {
			t.Fatalf("bulk approve error: %v", err)
		}
	})
	tail, _ = logger.Tail(5)
	foundBulkApprove := false
	for _, e := range tail {
		if e.Action == "pending_approve" && e.File == "notes.md" && e.Diff == bulkDiff {
			foundBulkApprove = true
		}
	}
	if !foundBulkApprove {
		t.Fatalf("expected pending_approve with diff %q from bulk approve, got: %+v", bulkDiff, tail)
	}
}

func TestApproveConflictUnknownFirstAndForceMeansBoth(t *testing.T) {
	home := t.TempDir()
	memDir := filepath.Join(home, ".auxly", "memory")
	if err := os.MkdirAll(memDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	os.WriteFile(filepath.Join(memDir, "notes.md"), []byte("- Deploy day is Monday\n"), 0o644)

	mgr := pending.NewManager(memDir)
	unknownName, err := mgr.WriteConflict("notes.md", "+ - Deploy day is Thursday\n", "claude", pending.Conflict{
		First:  []string{},
		Second: []string{"- Deploy day is Thursday"},
	})
	if err != nil {
		t.Fatal(err)
	}

	resetApproveFlags()
	var runErr error
	out := captureApproveStdout(t, func() {
		runErr = runApprove(nil, []string{unknownName})
	})
	if runErr == nil {
		t.Fatal("expected error for unresolved conflict")
	}
	if !strings.Contains(out, "changed outside Auxly or by an unknown edit") {
		t.Fatalf("expected unknown-edit wording, got:\n%s", out)
	}

	// --force means the same as --keep both.
	resetApproveFlags()
	approveForce = true
	captureApproveStdout(t, func() {
		if err := runApprove(nil, []string{unknownName}); err != nil {
			t.Fatalf("--force error: %v", err)
		}
	})
	data, _ := os.ReadFile(filepath.Join(memDir, "notes.md"))
	if !strings.Contains(string(data), "Monday") || !strings.Contains(string(data), "Thursday") {
		t.Fatalf("expected both lines after --force: %q", data)
	}

	logger, _ := audit.NewLogger(memDir)
	defer logger.Close()
	tail, _ := logger.Tail(5)
	foundApprove := false
	for _, e := range tail {
		if e.Action == "pending_approve" && e.File == "notes.md" {
			foundApprove = true
			if e.Diff != "+ - Deploy day is Thursday\n" {
				t.Fatalf("expected pending_approve diff %q, got %q", "+ - Deploy day is Thursday\n", e.Diff)
			}
		}
	}
	if !foundApprove {
		t.Fatalf("expected pending_approve audit row, got: %+v", tail)
	}
}

func TestApproveDeletionOnlyForceAndKeepBoth(t *testing.T) {
	home := t.TempDir()
	memDir := filepath.Join(home, ".auxly", "memory")
	if err := os.MkdirAll(memDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	target := filepath.Join(memDir, "notes.md")
	initial := "- Keep me\n- Delete me\n"
	if err := os.WriteFile(target, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := pending.NewManager(memDir)
	delDiff := "- - Delete me\n"
	name, err := mgr.WriteConflict("notes.md", delDiff, "claude", pending.Conflict{
		Old:        []string{"- Delete me"},
		First:      []string{"- Keep me"},
		FirstAgent: "codex-mcp",
	})
	if err != nil {
		t.Fatal(err)
	}

	// --keep both refuses deletion-only edit and leaves everything intact.
	resetApproveFlags()
	approveKeep = "both"
	var runErr error
	captureApproveStdout(t, func() {
		runErr = runApprove(nil, []string{name})
	})
	if runErr == nil || !strings.Contains(runErr.Error(), pending.ErrKeepBothDeletionOnlyMsg) {
		t.Fatalf("--keep both err = %v, want %q", runErr, pending.ErrKeepBothDeletionOnlyMsg)
	}
	if data, _ := os.ReadFile(target); string(data) != initial {
		t.Fatalf("--keep both changed target: %q", data)
	}
	if list, _ := mgr.List(); len(list) != 1 {
		t.Fatalf("--keep both removed pending entry: %+v", list)
	}

	// --force applies the deletion-only diff directly (as in v1.6.1).
	resetApproveFlags()
	approveForce = true
	captureApproveStdout(t, func() {
		if err := runApprove(nil, []string{name}); err != nil {
			t.Fatalf("--force error: %v", err)
		}
	})
	data, _ := os.ReadFile(target)
	if strings.Contains(string(data), "Delete me") || !strings.Contains(string(data), "Keep me") {
		t.Fatalf("--force did not apply deletion-only diff: %q", data)
	}
	if list, _ := mgr.List(); len(list) != 0 {
		t.Fatalf("--force left pending entry queued: %+v", list)
	}

	logger, err := audit.NewLogger(memDir)
	if err != nil {
		t.Fatal(err)
	}
	defer logger.Close()
	tail, _ := logger.Tail(5)
	found := false
	for _, e := range tail {
		if e.Action == "pending_approve" && e.File == "notes.md" && e.Diff == delDiff {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected pending_approve with diff %q, got: %+v", delDiff, tail)
	}
}

func TestFormatConflictViewEscapesControlChars(t *testing.T) {
	info := pending.Info{
		Name:   "p\x1b[2K.md",
		Target: "notes\u202e.md",
		Agent:  "agent\r\x07two",
	}
	c := &pending.Conflict{
		First:      []string{"- \x1b[2Kfirst\x7f"},
		Second:     []string{"- \u009b31msecond\r"},
		Old:        []string{"- old\u202eval"},
		FirstAgent: "agent\x1b]8;;https://evil\x07one",
		FirstAt:    time.Date(2026, 12, 30, 14, 2, 0, 0, time.UTC),
	}

	got := formatConflictView(info.Name, info.Target, info, c)
	for _, raw := range []string{"\x1b", "\r", "\x07", "\x7f", "\u009b", "\u202e", "\u202d"} {
		if strings.Contains(got, raw) {
			t.Fatalf("formatConflictView leaked raw control char %q:\n%q", raw, got)
		}
	}
	for _, want := range []string{`\x1b[2K`, `\x07`, `\x7f`, `\u009b31m`, `\u202e`, `\r`} {
		if !strings.Contains(got, want) {
			t.Fatalf("formatConflictView missing visible escape %q:\n%s", want, got)
		}
	}
}
