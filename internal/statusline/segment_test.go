package statusline

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestContainsSegment: the marker Render emits must be findable in styled output,
// so wrap mode can tell "the original already rendered Auxly" from "it did not".
func TestContainsSegment(t *testing.T) {
	if !ContainsSegment("some noise\n" + SegmentMarker + " v1.2.3 · 🟢 local") {
		t.Error("plain segment output must be detected")
	}
	// ANSI SGR escapes around the marker must not hide it.
	styled := "\x1b[38;2;110;110;110m" + SegmentMarker + "\x1b[0m v1.2.3"
	if !ContainsSegment(styled) {
		t.Errorf("styled segment output must be detected: %q", styled)
	}
	if ContainsSegment("my own statusline") {
		t.Error("output without the segment must not be detected")
	}
	if ContainsSegment("") {
		t.Error("empty output must not be detected")
	}
}

// TestRenderCarriesSegmentMarker: Render must actually emit the marker it is
// detected by — the two cannot drift.
func TestRenderCarriesSegmentMarker(t *testing.T) {
	// The memory line needs ~/.auxly to exist; point HOME at a temp dir with it.
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".auxly"), 0o755); err != nil {
		t.Fatal(err)
	}
	seg := Render(Input{}, false, ProviderClaude)
	if !strings.Contains(seg, SegmentMarker) {
		t.Fatalf("the rendered segment must carry the marker: %q", seg)
	}
	if !ContainsSegment(seg) {
		t.Fatalf("the rendered segment must be detected by ContainsSegment: %q", seg)
	}
}
