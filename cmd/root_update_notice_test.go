package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/creack/pty"
)

// openTestTerminal returns a handle to a REAL terminal (a pty slave). The update
// notice only fires for an interactive stderr, so a genuine terminal is what
// isolates the argv check from the terminal check.
func openTestTerminal(t *testing.T) *os.File {
	t.Helper()
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Skipf("no pty available on this platform: %v", err)
	}
	t.Cleanup(func() {
		_ = ptmx.Close()
		_ = tty.Close()
	})
	return tty
}

// TestUpdateNoticeEligible_StatuslineArgs locks the hot path: the statusline
// renders on EVERY prompt refresh, so it must never pay for the notice's online
// version check (a 2s HTTP GET that blocks wrappers with a 2s budget). The check
// uses a REAL terminal so a false result can only come from the argv match.
func TestUpdateNoticeEligible_StatuslineArgs(t *testing.T) {
	tty := openTestTerminal(t)

	// Sanity: an ordinary command on a real terminal IS eligible — so the false
	// results below are attributable to the argv check alone.
	if !updateNoticeEligibleFor([]string{"ui"}, tty) {
		t.Fatal("a real terminal with ordinary args must be eligible")
	}

	for _, args := range [][]string{
		{"statusline"},
		{"statusline", "--provider", "claude"},
		{"statusline", "--wrap"},
		{"statusline", "--segment"},
		{"statusline", "install"},
		{"statusline", "uninstall", "--agent", "claude"},
	} {
		if updateNoticeEligibleFor(args, tty) {
			t.Errorf("argv %v must not be eligible for the update notice", args)
		}
	}
}

// TestUpdateNoticeEligible_NonTerminalStderr locks the "interactive" test: only a
// real terminal counts. /dev/null and pipes ARE character devices, so the old
// ModeCharDevice check called them interactive — which is exactly what made
// `auxly statusline --provider claude 2>/dev/null` pay the online version check.
func TestUpdateNoticeEligible_NonTerminalStderr(t *testing.T) {
	// A regular file.
	f, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if updateNoticeEligibleFor([]string{"ui"}, f) {
		t.Error("a regular file must not count as an interactive terminal")
	}

	// /dev/null — a character device, but NOT a terminal.
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Skipf("cannot open %s: %v", os.DevNull, err)
	}
	defer devnull.Close()
	if updateNoticeEligibleFor([]string{"ui"}, devnull) {
		t.Errorf("%s must not count as an interactive terminal", os.DevNull)
	}

	// A pipe.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if updateNoticeEligibleFor([]string{"ui"}, w) {
		t.Error("a pipe must not count as an interactive terminal")
	}
}
