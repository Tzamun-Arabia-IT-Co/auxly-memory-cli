package audit

import (
	"testing"
)

func TestWritesAfterFilteringOrderingAndCleanNames(t *testing.T) {
	dir := t.TempDir()
	logger, err := NewLogger(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer logger.Close()

	// Verify index exists.
	var idxName string
	if err := logger.db.QueryRow(`SELECT name FROM sqlite_master WHERE type='index' AND name='idx_audit_file_id'`).Scan(&idxName); err != nil || idxName != "idx_audit_file_id" {
		t.Fatalf("expected idx_audit_file_id index, got name=%q err=%v", idxName, err)
	}

	// Nil logger and nil db return nothing without error.
	var nilLogger *Logger
	if got, err := nilLogger.WritesAfter("notes.md", 0, 10); err != nil || len(got) != 0 {
		t.Fatalf("nil logger: got=%v err=%v", got, err)
	}
	if got, err := (&Logger{}).WritesAfter("notes.md", 0, 10); err != nil || len(got) != 0 {
		t.Fatalf("nil db: got=%v err=%v", got, err)
	}

	// Seed rows: before mark, empty diff, non-write, other file, cleaned name matches.
	if _, err := logger.Log("a1", "p1", "write", "notes.md", "+old", "r", "auto"); err != nil {
		t.Fatal(err)
	}
	mark, err := logger.LatestEventID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := logger.Log("a1", "p1", "read", "notes.md", "+not-a-write", "r", "auto"); err != nil {
		t.Fatal(err)
	}
	if _, err := logger.Log("a1", "p1", "write", "notes.md", "", "empty diff", "auto"); err != nil {
		t.Fatal(err)
	}
	if _, err := logger.Log("a1", "p1", "write", "other.md", "+other", "r", "auto"); err != nil {
		t.Fatal(err)
	}
	if _, err := logger.Log("a1", "p1", "write", "./notes.md", "+first", "r", "auto"); err != nil {
		t.Fatal(err)
	}
	if _, err := logger.Log("a2", "p2", "write", "notes.md", "+second", "r", "auto"); err != nil {
		t.Fatal(err)
	}

	got, err := logger.WritesAfter("notes.md", mark, 200)
	if err != nil {
		t.Fatalf("WritesAfter: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 entries, got %d: %+v", len(got), got)
	}
	if got[0].Diff != "+second" || got[1].Diff != "+first" {
		t.Fatalf("expected newest first [+second, +first], got [%q, %q]", got[0].Diff, got[1].Diff)
	}

	// Limit respected.
	limited, err := logger.WritesAfter("./notes.md", mark, 1)
	if err != nil {
		t.Fatalf("WritesAfter limit=1: %v", err)
	}
	if len(limited) != 1 || limited[0].Diff != "+second" {
		t.Fatalf("expected [+second], got %+v", limited)
	}

	// Subdir slash vs backslash cleaned match.
	if _, err := logger.Log("a1", "p1", "write", `projects\app.md`, "+slash-test", "r", "auto"); err != nil {
		t.Fatal(err)
	}
	sub, err := logger.WritesAfter("projects/app.md", mark, 10)
	if err != nil || len(sub) != 1 || sub[0].Diff != "+slash-test" {
		t.Fatalf("expected slash/backslash match, got %+v err=%v", sub, err)
	}

	// Windows PowerShell completion forms: .\name and .\dir\name.
	if _, err := logger.Log("a1", "p1", "write", `.\prefs.md`, "+win-root", "r", "auto"); err != nil {
		t.Fatal(err)
	}
	winRoot, err := logger.WritesAfter("prefs.md", mark, 10)
	if err != nil || len(winRoot) != 1 || winRoot[0].Diff != "+win-root" {
		t.Fatalf("expected .\\prefs.md match, got %+v err=%v", winRoot, err)
	}
	if _, err := logger.Log("a1", "p1", "write", `.\dir\prefs.md`, "+win-sub", "r", "auto"); err != nil {
		t.Fatal(err)
	}
	winSub, err := logger.WritesAfter("dir/prefs.md", mark, 10)
	if err != nil || len(winSub) != 1 || winSub[0].Diff != "+win-sub" {
		t.Fatalf("expected .\\dir\\prefs.md match, got %+v err=%v", winSub, err)
	}

	// Unapplied require_approval writes, empty-diff pending_approve, and
	// pending_reject rows are excluded; non-empty pending_approve is included.
	if _, err := logger.Log("a1", "p1", "write", "approval.md", "+queued", "r", "require_approval"); err != nil {
		t.Fatal(err)
	}
	if _, err := logger.Log("a1", "p1", "pending_approve", "approval.md", "", "human approved", "pending"); err != nil {
		t.Fatal(err)
	}
	if _, err := logger.Log("a1", "p1", "pending_reject", "approval.md", "+rejected", "human rejected", "pending"); err != nil {
		t.Fatal(err)
	}
	if _, err := logger.Log("a2", "p2", "pending_approve", "approval.md", "+approved", "human approved", "pending"); err != nil {
		t.Fatal(err)
	}
	appr, err := logger.WritesAfter("approval.md", mark, 10)
	if err != nil {
		t.Fatalf("WritesAfter approval.md: %v", err)
	}
	if len(appr) != 1 || appr[0].Action != "pending_approve" || appr[0].Diff != "+approved" {
		t.Fatalf("expected only non-empty pending_approve [+approved], got %+v", appr)
	}
}
