package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/audit"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/pending"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

func seedConflictQueue(t *testing.T) (dir string, mgr *pending.Manager, logger *audit.Logger, name string, target string, firstLine, secondLine string) {
	t.Helper()
	dir = t.TempDir()
	target = filepath.Join(dir, "ops.md")
	firstLine = "- Deploy day is Monday"
	secondLine = "- Deploy day is Thursday"
	if err := os.WriteFile(target, []byte(firstLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr = pending.NewManager(dir)
	var err error
	logger, err = audit.NewLogger(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logger.Close() })

	name, err = mgr.WriteConflict("ops.md", "- - Deploy day is Sunday\n+ "+secondLine+"\n", "claude", pending.Conflict{
		Old:         []string{"- Deploy day is Sunday"},
		First:       []string{firstLine},
		Second:      []string{secondLine},
		FirstAgent:  "codex-mcp",
		FirstAt:     time.Date(2026, 12, 30, 14, 2, 0, 0, time.UTC),
		SecondAgent: "claude",
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir, mgr, logger, name, target, firstLine, secondLine
}

func TestDiffConflictBadgeAnd80ColFit(t *testing.T) {
	oldProfile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(oldProfile)

	m := newDiffModel(pending.NewManager(t.TempDir()), nil)
	m.width = 80
	now := time.Now()
	m.files = []pending.PendingFile{
		{Name: "1767052800123_ab12_very_long_filename_here.md", ModTime: now},
	}
	m.infos = []pending.Info{
		{Name: m.files[0].Name, Target: "ops.md", Agent: "claude", Created: now, Conflict: true},
	}

	view := m.View()
	wantBadge := StyleBadgeWarning.Render("conflict")
	if !strings.Contains(view, wantBadge) {
		t.Fatalf("expected warning-colored conflict badge in list view, got:\n%s", view)
	}
	clean := stripANSI(view)
	if !strings.Contains(clean, "archives in") || !strings.Contains(clean, "conflict") {
		t.Fatalf("expected both TTL and conflict badges, got:\n%s", clean)
	}
	for i, line := range strings.Split(view, "\n") {
		if w := lipgloss.Width(line); w > 80 {
			t.Errorf("line %d width %d exceeds 80 columns: %q", i, w, stripANSI(line))
		}
	}
}

func TestDiffEnterAndAOpenComparisonWithoutSaving(t *testing.T) {
	for _, key := range []string{"enter", "a"} {
		t.Run(key, func(t *testing.T) {
			_, mgr, logger, name, target, firstLine, secondLine := seedConflictQueue(t)
			m := newDiffModel(mgr, logger)
			m.width = 100
			m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
			info, err := mgr.Info(name)
			if err != nil {
				t.Fatal(err)
			}
			m.files = []pending.PendingFile{{Name: name, ModTime: info.Created}}
			m.infos = []pending.Info{info}
			m.cursor = 0

			var nm diffModel
			var cmd tea.Cmd
			if key == "enter" {
				nm, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
			} else {
				nm, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
			}
			if cmd == nil {
				t.Fatalf("%q on conflict must dispatch loadConflictCmd", key)
			}
			msg := cmd()
			loaded, ok := msg.(diffConflictLoadedMsg)
			if !ok {
				t.Fatalf("expected diffConflictLoadedMsg, got %T", msg)
			}
			nm, _ = nm.Update(loaded)
			if nm.conflict == nil {
				t.Fatalf("expected comparison view to be open after %q", key)
			}

			// File on disk must be completely untouched.
			data, _ := os.ReadFile(target)
			if string(data) != firstLine+"\n" {
				t.Fatalf("%q modified target file: got %q, want %q", key, data, firstLine+"\n")
			}

			clean := stripANSI(nm.View())
			for _, want := range []string{
				"Two agents changed the same fact in ops.md",
				"1  In the note now",
				"2  Waiting",
				firstLine,
				secondLine,
				"Replaces: - Deploy day is Sunday",
			} {
				if !strings.Contains(clean, want) {
					t.Errorf("comparison view missing %q:\n%s", want, clean)
				}
			}
		})
	}
}

func TestDiffConflictResolveKeysAndEsc(t *testing.T) {
	tests := []struct {
		key        string
		wantFirst  bool
		wantSecond bool
		wantStatus string
		wantAction string
	}{
		{"1", true, false, "Kept the first version", "pending_reject"},
		{"2", false, true, "Kept the second version", "pending_approve"},
		{"3", true, true, "Kept both versions", "pending_approve"},
	}

	for _, tc := range tests {
		t.Run("key_"+tc.key, func(t *testing.T) {
			_, mgr, logger, name, target, firstLine, secondLine := seedConflictQueue(t)
			info, _ := mgr.Info(name)
			m := newDiffModel(mgr, logger)
			m.width = 100
			m.files = []pending.PendingFile{{Name: name, ModTime: info.Created}}
			m.infos = []pending.Info{info}

			loaded := loadConflictCmd(mgr, name, info)()
			m, _ = m.Update(loaded)

			m, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(tc.key)})
			if cmd == nil {
				t.Fatalf("key %q must dispatch resolveConflictCmd", tc.key)
			}
			resMsg := cmd()
			m, refreshCmd := m.Update(resMsg)
			if m.conflict != nil {
				t.Fatal("comparison view should close after resolution")
			}
			if m.status != tc.wantStatus {
				t.Fatalf("status = %q, want %q", m.status, tc.wantStatus)
			}
			if refreshCmd == nil {
				t.Fatal("expected Refresh command after resolution")
			}

			data, _ := os.ReadFile(target)
			got := string(data)
			if strings.Contains(got, firstLine) != tc.wantFirst {
				t.Fatalf("key %s: firstLine present=%v, want %v; file=%q", tc.key, strings.Contains(got, firstLine), tc.wantFirst, got)
			}
			if strings.Contains(got, secondLine) != tc.wantSecond {
				t.Fatalf("key %s: secondLine present=%v, want %v; file=%q", tc.key, strings.Contains(got, secondLine), tc.wantSecond, got)
			}
			if list, _ := mgr.List(); len(list) != 0 {
				t.Fatalf("pending entry not removed: %+v", list)
			}

			stats, err := logger.Stats()
			if err != nil {
				t.Fatal(err)
			}
			if stats.ByAction[tc.wantAction] != 1 {
				t.Fatalf("audit %s count = %d, want 1 (ByAction=%v)", tc.wantAction, stats.ByAction[tc.wantAction], stats.ByAction)
			}
			tail, _ := logger.Tail(5)
			foundDiff := false
			wantDiff := "- - Deploy day is Sunday\n+ " + secondLine + "\n"
			switch tc.key {
			case "1":
				wantDiff = ""
			case "2":
				wantDiff = "- " + firstLine + "\n- - Deploy day is Sunday\n+ " + secondLine + "\n"
			case "3":
				wantDiff = "+ " + secondLine + "\n"
			}
			for _, e := range tail {
				if e.Action == tc.wantAction {
					foundDiff = true
					if e.Diff != wantDiff {
						t.Fatalf("key %s: audit %s diff = %q, want %q", tc.key, tc.wantAction, e.Diff, wantDiff)
					}
				}
			}
			if !foundDiff {
				t.Fatalf("key %s: missing %s row in %+v", tc.key, tc.wantAction, tail)
			}
		})
	}

	t.Run("esc_changes_nothing", func(t *testing.T) {
		_, mgr, logger, name, target, firstLine, _ := seedConflictQueue(t)
		info, _ := mgr.Info(name)
		m := newDiffModel(mgr, logger)
		m.files = []pending.PendingFile{{Name: name, ModTime: info.Created}}
		m.infos = []pending.Info{info}
		m, _ = m.Update(loadConflictCmd(mgr, name, info)())

		m, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
		if cmd != nil {
			t.Fatal("esc must not dispatch a command")
		}
		if m.conflict != nil {
			t.Fatal("esc must close comparison view")
		}
		data, _ := os.ReadFile(target)
		if string(data) != firstLine+"\n" {
			t.Fatalf("esc modified file: %q", data)
		}
		if list, _ := mgr.List(); len(list) != 1 {
			t.Fatalf("esc removed pending entry: %+v", list)
		}
	})
}

func TestDiffConflictResolveFailureShowsErrorAndKeepsView(t *testing.T) {
	_, mgr, logger, name, target, firstLine, _ := seedConflictQueue(t)
	info, _ := mgr.Info(name)
	m := newDiffModel(mgr, logger)
	m.files = []pending.PendingFile{{Name: name, ModTime: info.Created}}
	m.infos = []pending.Info{info}
	m, _ = m.Update(loadConflictCmd(mgr, name, info)())

	// Remove the pending file so Resolve fails.
	if err := os.Remove(filepath.Join(mgr.MemoryRoot(), ".pending", name)); err != nil {
		t.Fatal(err)
	}

	m, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("2")})
	resMsg := cmd()
	m, nextCmd := m.Update(resMsg)
	if nextCmd != nil {
		t.Fatal("failed Resolve must not trigger Refresh")
	}
	if m.conflict == nil {
		t.Fatal("failed Resolve must keep comparison view open")
	}
	if m.status == "" {
		t.Fatal("failed Resolve must display error in status")
	}
	if !strings.Contains(stripANSI(m.View()), m.status) {
		t.Fatalf("error status %q not shown in view:\n%s", m.status, stripANSI(m.View()))
	}
	data, _ := os.ReadFile(target)
	if string(data) != firstLine+"\n" {
		t.Fatalf("failed Resolve modified file: %q", data)
	}
}

func TestDiffConflictUnknownFirstText(t *testing.T) {
	m := newDiffModel(pending.NewManager(t.TempDir()), nil)
	m.width = 100
	m.conflictName = "p.md"
	m.conflictInfo = pending.Info{Target: "notes.md", Agent: "claude"}
	m.conflict = &pending.Conflict{
		Old:    []string{"- old line"},
		Second: []string{"- waiting line"},
	}

	clean := stripANSI(m.View())
	var p1 []string
	for _, line := range strings.Split(clean, "\n") {
		if strings.HasPrefix(line, "│") {
			if end := strings.Index(line[len("│"):], "│"); end >= 0 {
				if cell := strings.TrimSpace(line[len("│") : len("│")+end]); cell != "" {
					p1 = append(p1, cell)
				}
			}
		}
	}
	if !strings.Contains(strings.Join(p1, " "), conflictUnknownFirstText) {
		t.Fatalf("expected unknown-first text in panel 1 (got %q):\n%s", strings.Join(p1, " "), clean)
	}
}

func TestDiffConflictLayoutWidthsWithLongLine(t *testing.T) {
	longFirst := "- Production cluster migration window moved to Monday morning with database replica verification and rollback runbook ready"
	longSecond := "- Production cluster migration window moved to Thursday evening after stakeholder signoff and full loadbalancer health checks"
	longOld := "- Production cluster migration window originally scheduled for Sunday afternoon during standard maintenance hours"
	unbrokenToken := "supercalifragilisticexpialidociousTokenWithoutSpaces0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"

	m := newDiffModel(pending.NewManager(t.TempDir()), nil)
	m.conflictName = "p.md"
	m.conflictInfo = pending.Info{
		Target:  "infra.md",
		Agent:   "claude",
		Created: time.Date(2026, 12, 30, 14, 5, 0, 0, time.UTC),
	}
	m.conflict = &pending.Conflict{
		Old:         []string{longOld},
		First:       []string{longFirst, unbrokenToken},
		Second:      []string{longSecond},
		FirstAgent:  "codex-mcp",
		FirstAt:     time.Date(2026, 12, 30, 14, 2, 0, 0, time.UTC),
		SecondAgent: "claude",
	}

	for _, width := range []int{80, 100, 140} {
		t.Run(fmt.Sprintf("w_%d", width), func(t *testing.T) {
			m.width = width
			view := m.View()
			lines := strings.Split(view, "\n")
			for i, line := range lines {
				if w := lipgloss.Width(line); w > width {
					t.Errorf("width %d: line %d has rendered width %d > %d: %q", width, i, w, width, stripANSI(line))
				}
			}

			clean := stripANSI(view)
			// Every word from longFirst, longSecond, and longOld must appear intact.
			for _, src := range []string{longFirst, longSecond, longOld} {
				for _, word := range strings.Fields(src) {
					if !strings.Contains(clean, word) {
						t.Errorf("width %d: word %q missing from rendered view:\n%s", width, word, clean)
					}
				}
			}
			// Even the unbroken token must preserve every character inside panel 1 (no ellipsis truncation).
			var panel1Text strings.Builder
			for _, line := range lines {
				cl := stripANSI(line)
				if strings.HasPrefix(cl, "│") {
					if end := strings.Index(cl[len("│"):], "│"); end >= 0 {
						cell := strings.TrimSpace(cl[len("│") : len("│")+end])
						panel1Text.WriteString(cell)
					}
				}
			}
			if !strings.Contains(panel1Text.String(), unbrokenToken) {
				t.Errorf("width %d: unbroken token was truncated in panel 1 (got %q):\n%s", width, panel1Text.String(), clean)
			}

			// Check stacked (<100) vs side-by-side (>=100).
			panel1Line, panel2Line := -1, -1
			for i, line := range lines {
				cl := stripANSI(line)
				if strings.Contains(cl, "1  In the note now") {
					panel1Line = i
				}
				if strings.Contains(cl, "2  Waiting") {
					panel2Line = i
				}
			}
			if panel1Line < 0 || panel2Line < 0 {
				t.Fatalf("width %d: panel headers not found (p1=%d p2=%d):\n%s", width, panel1Line, panel2Line, clean)
			}
			if width >= 100 && panel1Line != panel2Line {
				t.Errorf("width %d: expected side-by-side panels (same line), got p1=%d p2=%d", width, panel1Line, panel2Line)
			}
			if width < 100 && panel1Line == panel2Line {
				t.Errorf("width %d: expected stacked panels (different lines), got both on line %d", width, panel1Line)
			}
		})
	}
}

func TestAppForwards123ToConflictViewInsteadOfSwitchingTabs(t *testing.T) {
	_, mgr, logger, name, _, _, _ := seedConflictQueue(t)
	info, _ := mgr.Info(name)

	m := populatedDashboard(t)
	m.screen = screenDiff
	m.diff = newDiffModel(mgr, logger)
	m.diff.width = 100
	m.diff.files = []pending.PendingFile{{Name: name, ModTime: info.Created}}
	m.diff.infos = []pending.Info{info}
	m.diff, _ = m.diff.Update(loadConflictCmd(mgr, name, info)())

	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("1")})
	got := updated.(model)
	if got.screen != screenDiff {
		t.Fatalf("pressing '1' in conflict view switched screen to %v instead of resolving", got.screen)
	}
	if cmd == nil {
		t.Fatal("expected resolveConflictCmd to be dispatched")
	}
}

func longConflictSecondText() string {
	const phrase = "The deployment checklist requires verifying canary metrics, checking replica lag, reviewing alerts, and confirming rollback readiness before proceeding. "
	var b strings.Builder
	for b.Len() < 2990 {
		b.WriteString(phrase)
	}
	b.WriteString("LASTWORD")
	return "- " + b.String()
}

func seedLongConflictApp(t *testing.T, extraQueueEntries int) (app model, mgr *pending.Manager, target, firstLine, secondLine string) {
	t.Helper()
	dir := t.TempDir()
	target = filepath.Join(dir, "ops.md")
	firstLine = "- Deploy day is Monday FIRSTWORD"
	secondLine = longConflictSecondText()
	if err := os.WriteFile(target, []byte(firstLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr = pending.NewManager(dir)
	for i := 0; i < extraQueueEntries; i++ {
		if _, err := mgr.Write(fmt.Sprintf("extra_%02d.md", i), fmt.Sprintf("+ extra note %d\n", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := mgr.WriteConflict("ops.md", "- - Deploy day is Sunday\n+ "+secondLine+"\n", "claude", pending.Conflict{
		Old:         []string{"- Deploy day is Sunday"},
		First:       []string{firstLine},
		Second:      []string{secondLine},
		FirstAgent:  "codex-mcp",
		FirstAt:     time.Date(2026, 12, 30, 14, 2, 0, 0, time.UTC),
		SecondAgent: "claude",
	}); err != nil {
		t.Fatal(err)
	}

	appPtr := NewApp(dir)
	if appPtr.logger != nil {
		t.Cleanup(func() { appPtr.logger.Close() })
	}
	app = *appPtr

	updated, _ := app.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	app = updated.(model)

	// Enter the Approvals screen and drain its Refresh command.
	updated, cmd := app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("4")})
	app = updated.(model)
	if cmd != nil {
		updated, _ = app.Update(cmd())
		app = updated.(model)
	}
	if app.screen != screenDiff {
		t.Fatalf("expected screenDiff, got %v", app.screen)
	}
	return app, mgr, target, firstLine, secondLine
}

func openSelectedConflict(t *testing.T, app model) model {
	t.Helper()
	updated, cmd := app.Update(tea.KeyMsg{Type: tea.KeyEnter})
	app = updated.(model)
	if cmd == nil {
		t.Fatal("expected Enter on conflict to dispatch loadConflictCmd")
	}
	updated, _ = app.Update(cmd())
	app = updated.(model)
	if !app.diff.capturesInput() {
		t.Fatal("expected conflict comparison to be open")
	}
	return app
}

func TestAppConflictScrollLongVersion(t *testing.T) {
	app, mgr, target, firstLine, _ := seedLongConflictApp(t, 0)
	app = openSelectedConflict(t, app)

	initial := stripANSI(app.View())
	if !strings.Contains(initial, "FIRSTWORD") {
		t.Fatalf("expected version 1 (FIRSTWORD) in initial view:\n%s", initial)
	}
	if strings.Contains(initial, "LASTWORD") {
		t.Fatalf("expected LASTWORD to be off-screen initially at 80x24:\n%s", initial)
	}
	if !strings.Contains(initial, "1: Keep first") {
		t.Fatalf("expected conflict key hint in footer:\n%s", initial)
	}
	if strings.Contains(initial, "1 keep first") {
		t.Fatalf("expected duplicate conflictHintLine to be removed from body:\n%s", initial)
	}

	// Single-line scrolling keys (down/j/up/k) scroll the viewport by one line.
	updated, _ := app.Update(tea.KeyMsg{Type: tea.KeyDown})
	app = updated.(model)
	if app.contentVP.YOffset != 1 {
		t.Fatalf("expected YOffset=1 after down, got %d", app.contentVP.YOffset)
	}
	updated, _ = app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	app = updated.(model)
	if app.contentVP.YOffset != 2 {
		t.Fatalf("expected YOffset=2 after j, got %d", app.contentVP.YOffset)
	}
	updated, _ = app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("k")})
	app = updated.(model)
	if app.contentVP.YOffset != 1 {
		t.Fatalf("expected YOffset=1 after k, got %d", app.contentVP.YOffset)
	}
	updated, _ = app.Update(tea.KeyMsg{Type: tea.KeyUp})
	app = updated.(model)
	if app.contentVP.YOffset != 0 {
		t.Fatalf("expected YOffset=0 after up, got %d", app.contentVP.YOffset)
	}

	// Scroll with pgdown until LASTWORD appears.
	foundLast := false
	for i := 0; i < 40; i++ {
		updated, _ := app.Update(tea.KeyMsg{Type: tea.KeyPgDown})
		app = updated.(model)
		if strings.Contains(stripANSI(app.View()), "LASTWORD") {
			foundLast = true
			break
		}
	}
	if !foundLast {
		t.Fatalf("LASTWORD never became visible after pgdown scrolling (YOffset=%d):\n%s", app.contentVP.YOffset, stripANSI(app.View()))
	}
	if app.contentVP.YOffset == 0 {
		t.Fatal("expected YOffset > 0 after pgdown")
	}

	// Home returns to version 1.
	updated, _ = app.Update(tea.KeyMsg{Type: tea.KeyHome})
	app = updated.(model)
	backToTop := stripANSI(app.View())
	if app.contentVP.YOffset != 0 {
		t.Fatalf("expected YOffset=0 after home, got %d", app.contentVP.YOffset)
	}
	if !strings.Contains(backToTop, "1  In the note now") || !strings.Contains(backToTop, "FIRSTWORD") {
		t.Fatalf("expected version 1 visible again after home:\n%s", backToTop)
	}

	// Conflict is still open and nothing was saved.
	if app.diff.conflict == nil {
		t.Fatal("expected conflict to remain open after scrolling")
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != firstLine+"\n" {
		t.Fatalf("scrolling modified target file: got %q, want %q", data, firstLine+"\n")
	}
	if list, _ := mgr.List(); len(list) != 1 {
		t.Fatalf("scrolling changed pending queue: %+v", list)
	}
}

func TestAppConflictResolveKeysAfterScrolling(t *testing.T) {
	tests := []struct {
		key        string
		wantFirst  bool
		wantSecond bool
	}{
		{"1", true, false},
		{"2", false, true},
		{"3", true, true},
	}

	for _, tc := range tests {
		t.Run("key_"+tc.key, func(t *testing.T) {
			app, _, target, firstLine, secondLine := seedLongConflictApp(t, 0)
			app = openSelectedConflict(t, app)

			updated, _ := app.Update(tea.KeyMsg{Type: tea.KeyPgDown})
			app = updated.(model)
			if app.contentVP.YOffset == 0 {
				t.Fatal("expected viewport to scroll down before resolving")
			}

			updated, cmd := app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(tc.key)})
			app = updated.(model)
			if app.screen != screenDiff {
				t.Fatalf("pressing %q after scrolling switched screen to %v", tc.key, app.screen)
			}
			if cmd == nil {
				t.Fatalf("pressing %q after scrolling did not dispatch resolveConflictCmd", tc.key)
			}

			updated, _ = app.Update(cmd())
			app = updated.(model)
			if app.screen != screenDiff {
				t.Fatalf("resolving with %q switched screen to %v", tc.key, app.screen)
			}
			if app.diff.conflict != nil {
				t.Fatalf("expected conflict to close after resolving with %q", tc.key)
			}
			if app.contentVP.YOffset != 0 {
				t.Fatalf("expected viewport to reset to top on close, got YOffset=%d", app.contentVP.YOffset)
			}

			data, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			got := string(data)
			if strings.Contains(got, firstLine) != tc.wantFirst {
				t.Fatalf("key %s: firstLine present=%v, want %v", tc.key, strings.Contains(got, firstLine), tc.wantFirst)
			}
			if strings.Contains(got, secondLine) != tc.wantSecond {
				t.Fatalf("key %s: secondLine present=%v, want %v", tc.key, strings.Contains(got, secondLine), tc.wantSecond)
			}
		})
	}
}

func TestAppConflictOpensAtTopAfterScrollingQueue(t *testing.T) {
	app, _, _, _, _ := seedLongConflictApp(t, 30)

	// Scroll the queue list down first.
	updated, _ := app.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	app = updated.(model)
	if app.contentVP.YOffset == 0 {
		t.Fatal("expected queue viewport to be scrolled down before opening conflict")
	}

	// Move cursor to the conflict entry (keep viewport scrolled down).
	conflictIdx := -1
	for i, info := range app.diff.infos {
		if info.Conflict {
			conflictIdx = i
			break
		}
	}
	if conflictIdx < 0 {
		t.Fatal("seeded conflict entry not found in diff queue")
	}
	for app.diff.cursor < conflictIdx {
		updated, _ = app.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
		app = updated.(model)
	}
	if app.contentVP.YOffset == 0 {
		t.Fatal("expected queue viewport to remain scrolled down when opening conflict")
	}

	app = openSelectedConflict(t, app)
	if app.contentVP.YOffset != 0 {
		t.Fatalf("expected conflict to open at top (YOffset=0), got %d", app.contentVP.YOffset)
	}
	view := stripANSI(app.View())
	if !strings.Contains(view, "1  In the note now") || !strings.Contains(view, "FIRSTWORD") {
		t.Fatalf("expected top of comparison (version 1) to be visible:\n%s", view)
	}

	// Scrolling inside the conflict and closing with Esc also resets to top.
	updated, _ = app.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	app = updated.(model)
	if app.contentVP.YOffset == 0 {
		t.Fatal("expected conflict viewport to scroll down before closing")
	}
	updated, _ = app.Update(tea.KeyMsg{Type: tea.KeyEsc})
	app = updated.(model)
	if app.diff.conflict != nil {
		t.Fatal("expected Esc to close conflict")
	}
	if app.contentVP.YOffset != 0 {
		t.Fatalf("expected viewport to reset to top on Esc close, got YOffset=%d", app.contentVP.YOffset)
	}
}

func TestDiffConflictDeletionOnlyKey3(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "ops.md")
	initial := "- Keep me\n- Delete me\n"
	if err := os.WriteFile(target, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr := pending.NewManager(dir)
	logger, err := audit.NewLogger(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer logger.Close()

	name, err := mgr.WriteConflict("ops.md", "- - Delete me\n", "claude", pending.Conflict{
		Old:        []string{"- Delete me"},
		First:      []string{"- Keep me"},
		FirstAgent: "codex-mcp",
	})
	if err != nil {
		t.Fatal(err)
	}
	info, _ := mgr.Info(name)
	m := newDiffModel(mgr, logger)
	m.width = 100
	m, _ = m.Update(loadConflictCmd(mgr, name, info)())

	m, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("3")})
	if cmd == nil {
		t.Fatal("key 3 must dispatch resolveConflictCmd")
	}
	m, nextCmd := m.Update(cmd())
	if nextCmd != nil {
		t.Fatal("refused KeepBoth must not trigger Refresh")
	}
	if m.conflict == nil {
		t.Fatal("comparison view must stay open when KeepBoth is refused")
	}
	if m.resolving {
		t.Fatal("resolving must clear after error")
	}
	if m.status != pending.ErrKeepBothDeletionOnlyMsg {
		t.Fatalf("status = %q, want %q", m.status, pending.ErrKeepBothDeletionOnlyMsg)
	}
	if data, _ := os.ReadFile(target); string(data) != initial {
		t.Fatalf("target changed: %q", data)
	}
	if list, _ := mgr.List(); len(list) != 1 {
		t.Fatalf("pending entry was not kept waiting: %+v", list)
	}
}

func TestDiffConflictResolvingIgnoresDoublePressAndClearsOnError(t *testing.T) {
	_, mgr, logger, name, _, _, _ := seedConflictQueue(t)
	info, _ := mgr.Info(name)
	m := newDiffModel(mgr, logger)
	m.width = 100
	m, _ = m.Update(loadConflictCmd(mgr, name, info)())

	// First key starts resolve and sets resolving=true.
	m, cmd1 := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("2")})
	if cmd1 == nil {
		t.Fatal("first key '2' must dispatch resolveConflictCmd")
	}
	if !m.resolving {
		t.Fatal("expected m.resolving=true while resolving")
	}

	// Second quick presses of 1, 2, 3, and esc must all be ignored.
	for _, k := range []tea.KeyMsg{
		{Type: tea.KeyRunes, Runes: []rune("1")},
		{Type: tea.KeyRunes, Runes: []rune("2")},
		{Type: tea.KeyRunes, Runes: []rune("3")},
		{Type: tea.KeyEsc},
	} {
		var ignored tea.Cmd
		m, ignored = m.Update(k)
		if ignored != nil {
			t.Fatalf("key %q must be ignored while resolving", k.String())
		}
		if m.conflict == nil {
			t.Fatalf("key %q must not close conflict view while resolving", k.String())
		}
	}

	// When an error result arrives, resolving clears and keys work again.
	m, _ = m.Update(diffResolveMsg{name: name, info: info, keep: pending.KeepSecond, err: os.ErrNotExist})
	if m.resolving {
		t.Fatal("expected m.resolving=false after error result")
	}
	if m.conflict == nil {
		t.Fatal("expected conflict view to stay open after error")
	}

	// Keys work again: pressing '2' dispatches resolveConflictCmd and runs once.
	m, cmd2 := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("2")})
	if cmd2 == nil {
		t.Fatal("expected key '2' to work again after error")
	}
	m, _ = m.Update(cmd2())
	if m.resolving {
		t.Fatal("expected m.resolving=false after success result")
	}
	if m.conflict != nil {
		t.Fatal("expected conflict view to close after success")
	}
}
