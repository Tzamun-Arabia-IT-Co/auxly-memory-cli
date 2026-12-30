package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/memory"
	tea "github.com/charmbracelet/bubbletea"
)

func TestViewerEditConflictWarnThenSave(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "preferences.md")
	if err := os.WriteFile(target, []byte("- original\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	store := &memory.Store{Root: dir}
	m := newViewerModel(store).load("preferences.md", "- original\n", true)
	m = m.enterEdit()
	m.ta.SetValue("- user edit\n")

	// External edit lands before the user saves.
	if err := os.WriteFile(target, []byte("- external edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// First ctrl+s warns, keeps external text on disk and user's text on screen.
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	if !m.editing {
		t.Fatal("first ctrl+s on conflict must stay in editing mode")
	}
	if !strings.Contains(m.status, "changed while you were editing") {
		t.Fatalf("expected conflict warning, got %q", m.status)
	}
	if !strings.Contains(m.View(), "changed while you were editing") {
		t.Fatalf("editView must render conflict status, got:\n%s", m.View())
	}
	if m.ta.Value() != "- user edit\n" {
		t.Fatalf("user text lost on conflict: got %q", m.ta.Value())
	}
	if disk, _ := os.ReadFile(target); string(disk) != "- external edit\n" {
		t.Fatalf("external edit overwritten on first ctrl+s: got %q", disk)
	}

	// External edit lands a second time: ctrl+s must warn again.
	if err := os.WriteFile(target, []byte("- external edit 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	if !m.editing {
		t.Fatal("ctrl+s after second external change must warn again")
	}
	if disk, _ := os.ReadFile(target); string(disk) != "- external edit 2\n" {
		t.Fatalf("second external edit overwritten before re-confirm: got %q", disk)
	}

	// Next ctrl+s without further external change saves the user's text.
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	if m.editing {
		t.Fatalf("second ctrl+s should save and exit edit mode; status=%q", m.status)
	}
	if disk, _ := os.ReadFile(target); string(disk) != "- user edit\n" {
		t.Fatalf("user edit not saved on confirm ctrl+s: got %q", disk)
	}
}

func TestViewerEnterEditReloadsFreshContent(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "preferences.md")
	if err := os.WriteFile(target, []byte("- original\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	store := &memory.Store{Root: dir}
	m := newViewerModel(store).load("preferences.md", "- original\n", true)

	// External change lands after the viewer opened, before pressing 'e'.
	if err := os.WriteFile(target, []byte("- newer\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	if !m.editing {
		t.Fatalf("expected edit mode; status=%q", m.status)
	}
	if m.content != "- newer\n" || m.ta.Value() != "- newer\n" {
		t.Fatalf("enterEdit must load fresh text; content=%q ta=%q", m.content, m.ta.Value())
	}

	m.ta.SetValue(m.ta.Value() + "- appended\n")
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	if m.editing {
		t.Fatalf("ctrl+s should save cleanly; status=%q", m.status)
	}
	disk, _ := os.ReadFile(target)
	if string(disk) != "- newer\n- appended\n" {
		t.Fatalf("newer text was lost on save: got %q", disk)
	}
}

func TestViewerEnterEditUnreadableStaysOutOfEditMode(t *testing.T) {
	dir := t.TempDir()
	store := &memory.Store{Root: dir}
	m := newViewerModel(store).load("../escape.md", "- stale\n", true)
	m = m.enterEdit()
	if m.editing {
		t.Fatal("enterEdit must not enter edit mode when reading fails")
	}
	if !strings.Contains(m.status, "Cannot read") {
		t.Fatalf("expected unreadable status, got %q", m.status)
	}
}
