package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/statusline"
)

// shQuote single-quotes s for a POSIX shell (the original statusline command is
// run through `sh -c`).
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// runWrapStatusline drives the real `statusline --wrap` code path with a controlled
// stdin and returns everything it printed.
func runWrapStatusline(t *testing.T, provider string) string {
	t.Helper()

	// The agent pipes its session JSON on stdin; an empty payload is valid.
	stdinPath := filepath.Join(t.TempDir(), "session.json")
	if err := os.WriteFile(stdinPath, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(stdinPath)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	oldStdin := os.Stdin
	os.Stdin = in
	defer func() { os.Stdin = oldStdin }()

	oldProvider, oldWrap, oldRefresh := statuslineProvider, statuslineWrap, statuslineRefreshUsage
	statuslineProvider, statuslineWrap, statuslineRefreshUsage = provider, true, false
	defer func() {
		statuslineProvider, statuslineWrap, statuslineRefreshUsage = oldProvider, oldWrap, oldRefresh
	}()

	return captureStdout(t, func() {
		if err := runStatusline(nil, nil); err != nil {
			t.Errorf("runStatusline: %v", err)
		}
	})
}

// writeOriginal backs up an original statusline command for the claude agent —
// the file `auxly statusline --wrap` reads and runs.
func writeOriginal(t *testing.T, home, cmd string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, ".auxly"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".auxly", "cc-statusline-original.txt")
	if err := os.WriteFile(path, []byte(cmd+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestStatuslineWrap_NoDuplicateSegment: an original that ALREADY renders the
// Auxly segment (a user script or another wrapper that calls `auxly statusline`)
// must not have the segment appended again — the Auxly lines would otherwise
// appear twice.
func TestStatuslineWrap_NoDuplicateSegment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	// The segment only renders when ~/.auxly exists.
	if err := os.MkdirAll(filepath.Join(home, ".auxly"), 0o755); err != nil {
		t.Fatal(err)
	}

	provider := statusline.ProviderClaude
	segment := statusline.Render(statusline.Input{}, false, provider)
	if !strings.Contains(segment, statusline.SegmentMarker) {
		t.Fatalf("test setup: the rendered segment carries no marker: %q", segment)
	}

	// The original reproduces EXACTLY the segment an original that already renders
	// Auxly would print.
	script := filepath.Join(home, "orig.sh")
	body := "#!/bin/sh\ncat <<'AUXLY_SEGMENT_EOF'\n" + segment + "\nAUXLY_SEGMENT_EOF\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	writeOriginal(t, home, "sh "+shQuote(script))

	out := runWrapStatusline(t, provider)
	if n := strings.Count(out, statusline.SegmentMarker); n != 1 {
		t.Errorf("Auxly segment printed %d times, want 1:\n%q", n, out)
	}
}

// TestStatuslineWrap_AppendsSegmentWhenAbsent: an original that does NOT render
// the Auxly segment still gets it appended — the current, unchanged behaviour.
func TestStatuslineWrap_AppendsSegmentWhenAbsent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	provider := statusline.ProviderClaude
	script := filepath.Join(home, "orig.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf 'my own statusline\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeOriginal(t, home, "sh "+shQuote(script))

	out := runWrapStatusline(t, provider)
	if !strings.Contains(out, "my own statusline") {
		t.Errorf("the original's output must be preserved:\n%q", out)
	}
	if n := strings.Count(out, statusline.SegmentMarker); n != 1 {
		t.Errorf("Auxly segment printed %d times, want 1:\n%q", n, out)
	}
}
