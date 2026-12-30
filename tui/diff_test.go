package tui

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/audit"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/pending"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// TestTTLBadgeMath locks the "archives in Nd" countdown: hidden when TTL is
// disabled or Created is unknown, rounded UP, and clamped to 0 (never
// negative) once past due.
func TestTTLBadgeMath(t *testing.T) {
	if got := ttlBadge(time.Now(), 0); got != "" {
		t.Fatalf("TTL=0 should hide the badge, got %q", got)
	}
	if got := ttlBadge(time.Time{}, 30*24*time.Hour); got != "" {
		t.Fatalf("zero Created should hide the badge, got %q", got)
	}
	if got := stripANSI(ttlBadge(time.Now(), 30*24*time.Hour)); !strings.Contains(got, "archives in 30d") {
		t.Fatalf("fresh entry: got %q, want it to contain 'archives in 30d'", got)
	}
	if got := stripANSI(ttlBadge(time.Now().Add(-25*24*time.Hour), 30*24*time.Hour)); !strings.Contains(got, "archives in 5d") {
		t.Fatalf("25d elapsed of 30d TTL: got %q, want 'archives in 5d'", got)
	}
	if got := stripANSI(ttlBadge(time.Now().Add(-40*24*time.Hour), 30*24*time.Hour)); !strings.Contains(got, "archives in 0d") {
		t.Fatalf("expired entry: got %q, want 'archives in 0d' (clamped, not negative)", got)
	}
}

// TestNamesForAgentMatchesCaptureAlias locks 'A' batch-key selection: matches
// the exact agent id plus its "capture:"-prefixed alias, and legacy
// no-attribution entries ("") group together under their own batch.
func TestNamesForAgentMatchesCaptureAlias(t *testing.T) {
	infos := []pending.Info{
		{Name: "a", Agent: "claude-code"},
		{Name: "b", Agent: "capture:claude-code"},
		{Name: "c", Agent: "cursor"},
		{Name: "d", Agent: ""},
	}
	if got := namesForAgent(infos, "claude-code"); !equalStrings(got, []string{"a", "b"}) {
		t.Fatalf("claude-code selection: got %v, want [a b]", got)
	}
	if got := namesForAgent(infos, "cursor"); !equalStrings(got, []string{"c"}) {
		t.Fatalf("cursor selection: got %v, want [c]", got)
	}
	if got := namesForAgent(infos, ""); !equalStrings(got, []string{"d"}) {
		t.Fatalf("legacy no-agent selection: got %v, want [d]", got)
	}
}

// TestNamesForFileNormalizesPath locks 'F' batch-key selection: targets are
// path-normalized the same way cmd/approve.go's selectPending compares them,
// so "identity.md" and "./identity.md" are the same file.
func TestNamesForFileNormalizesPath(t *testing.T) {
	infos := []pending.Info{
		{Name: "a", Target: "identity.md"},
		{Name: "b", Target: "./identity.md"},
		{Name: "c", Target: "projects.md"},
	}
	if got := namesForFile(infos, "identity.md"); !equalStrings(got, []string{"a", "b"}) {
		t.Fatalf("got %v, want [a b]", got)
	}
	if got := namesForFile(infos, "projects.md"); !equalStrings(got, []string{"c"}) {
		t.Fatalf("got %v, want [c]", got)
	}
}

// TestFormatApprovalDiffPreservesContent locks the colorizer's content
// contract: every line's TEXT is preserved verbatim regardless of which
// color bucket ('+', '-', '#', or plain) it falls into — only styling is
// added, never content mutated. Color rendering itself is a lipgloss/TTY
// concern outside this pure function's contract.
func TestFormatApprovalDiffPreservesContent(t *testing.T) {
	diff := "+added line\n-removed line\n# organize-contradictions: note\nunchanged line"
	if got := stripANSI(formatApprovalDiff(diff)); got != diff {
		t.Fatalf("formatApprovalDiff must preserve line content/order:\ngot  %q\nwant %q", got, diff)
	}
}

// TestBatchConfirmRequiresYToApprove locks the y/n gate around 'A'/'F': only
// "y" fires the batch approve; "n"/"esc" cancel without touching the queue.
func TestBatchConfirmRequiresYToApprove(t *testing.T) {
	m := diffModel{
		batchKind:  "agent",
		batchLabel: "codex",
		batchNames: []string{"p1", "p2"},
		status:     "approve 2 pending from codex? y/n",
	}
	nm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	if cmd != nil {
		t.Fatalf("'n' must not return a command")
	}
	if nm.batchKind != "" || nm.batchNames != nil || nm.status != "" {
		t.Fatalf("'n' must clear the pending batch, got %+v", nm)
	}

	ym, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	if cmd == nil {
		t.Fatalf("'y' must dispatch the batch-approve command")
	}
	if ym.batchKind != "" || ym.batchNames != nil {
		t.Fatalf("'y' must clear the pending batch state before dispatch, got %+v", ym)
	}
}

// TestDiffApproveAndRejectLogPendingAuditRows is finding 1's regression: TUI
// approvals/rejections via the single 'a'/'r' keys must write the same
// pending_approve/pending_reject audit rows cmd/approve.go and cmd/reject.go
// write, so TUI-heavy users accumulate the trust evidence ApprovalStats reads.
func TestDiffApproveAndRejectLogPendingAuditRows(t *testing.T) {
	dir := t.TempDir()
	mgr := pending.NewManager(dir)
	logger, err := audit.NewLogger(dir)
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}
	defer logger.Close()

	approveName, err := mgr.WriteFrom("identity.md", "- likes tea\n", "claude-code")
	if err != nil {
		t.Fatalf("WriteFrom (approve target): %v", err)
	}
	rejectName, err := mgr.WriteFrom("projects.md", "- new project\n", "capture:cursor")
	if err != nil {
		t.Fatalf("WriteFrom (reject target): %v", err)
	}

	m := newDiffModel(mgr, logger)
	m.files = []pending.PendingFile{{Name: approveName}, {Name: rejectName}}
	m.infos = []pending.Info{
		{Name: approveName, Agent: "claude-code", Target: "identity.md"},
		{Name: rejectName, Agent: "capture:cursor", Target: "projects.md"},
	}

	m.cursor = 0
	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")}); cmd == nil {
		t.Fatal("'a' must return a refresh command")
	}
	m.cursor = 1
	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")}); cmd == nil {
		t.Fatal("'r' must return a refresh command")
	}

	stats, err := logger.Stats()
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if stats.ByAction["pending_approve"] != 1 {
		t.Errorf("pending_approve rows = %d, want 1 (ByAction=%v)", stats.ByAction["pending_approve"], stats.ByAction)
	}
	if stats.ByAction["pending_reject"] != 1 {
		t.Errorf("pending_reject rows = %d, want 1 (ByAction=%v)", stats.ByAction["pending_reject"], stats.ByAction)
	}
	tail, _ := logger.Tail(5)
	for _, e := range tail {
		if e.Action == "pending_approve" && e.Diff != "- likes tea\n" {
			t.Errorf("pending_approve diff = %q, want %q", e.Diff, "- likes tea\n")
		}
		if e.Action == "pending_reject" && e.Diff != "" {
			t.Errorf("pending_reject diff = %q, want empty", e.Diff)
		}
	}

	batchName, err := mgr.WriteFrom("identity.md", "+ - batch fact\n", "claude-code")
	if err != nil {
		t.Fatalf("WriteFrom (batch target): %v", err)
	}
	batchApproveCmd(mgr, logger, []string{batchName})()
	tail, _ = logger.Tail(5)
	foundBatch := false
	for _, e := range tail {
		if e.Action == "pending_approve" && e.Diff == "+ - batch fact\n" {
			foundBatch = true
		}
	}
	if !foundBatch {
		t.Errorf("expected batch pending_approve with diff, got: %+v", tail)
	}
}

// TestBatchApproveCountsFailedForConcurrentRemoval is finding 2's regression:
// an error other than ErrConflict (here, the pending file vanishing mid-batch,
// as a concurrent CLI approve/reject would cause) must be counted as failed,
// never silently dropped — the three counters always reconcile against the
// batch size.
func TestBatchApproveCountsFailedForConcurrentRemoval(t *testing.T) {
	dir := t.TempDir()
	mgr := pending.NewManager(dir)
	ok, err := mgr.WriteFrom("identity.md", "- a\n", "claude-code")
	if err != nil {
		t.Fatalf("WriteFrom: %v", err)
	}
	deleted, err := mgr.WriteFrom("projects.md", "- b\n", "claude-code")
	if err != nil {
		t.Fatalf("WriteFrom: %v", err)
	}
	// Simulate the pending being removed concurrently (another approve/reject/
	// TTL sweep) before this batch reaches it.
	if err := os.Remove(filepath.Join(dir, ".pending", deleted)); err != nil {
		t.Fatalf("os.Remove: %v", err)
	}

	msg := batchApproveCmd(mgr, nil, []string{ok, deleted})()
	res, isBatch := msg.(diffBatchMsg)
	if !isBatch {
		t.Fatalf("expected diffBatchMsg, got %T", msg)
	}
	if res.applied != 1 {
		t.Errorf("applied = %d, want 1", res.applied)
	}
	if res.failed != 1 {
		t.Errorf("failed = %d, want 1 — the concurrent removal must be counted, not swallowed", res.failed)
	}
	if res.conflicted != 0 {
		t.Errorf("conflicted = %d, want 0", res.conflicted)
	}
}

// TestBatchKeysNoopWhileViewingDiff is finding 4's regression: 'A'/'F' must
// only arm a batch confirm from the list view. While an individual diff is
// open (m.viewing != ""), the confirm prompt they'd arm renders on a branch
// the viewing pane doesn't show — a blind 'y' would then batch-approve
// entries the user never reviewed.
func TestBatchKeysNoopWhileViewingDiff(t *testing.T) {
	base := diffModel{
		files:   []pending.PendingFile{{Name: "p1"}},
		infos:   []pending.Info{{Name: "p1", Agent: "claude-code", Target: "identity.md"}},
		viewing: "---\ntarget: identity.md\n---\n+ hi\n",
	}

	if nm, cmd := base.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("A")}); cmd != nil || nm.batchKind != "" {
		t.Errorf("'A' while viewing must no-op, got cmd=%v batchKind=%q", cmd, nm.batchKind)
	}
	if nm, cmd := base.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("F")}); cmd != nil || nm.batchKind != "" {
		t.Errorf("'F' while viewing must no-op, got cmd=%v batchKind=%q", cmd, nm.batchKind)
	}
}

// TestFormatApprovalDiffDimsFrontmatter is finding 7's regression: the
// frontmatter block's '---' delimiters start with '-' the same as a removed
// diff line, so without a carve-out they render red (a deletion) — they must
// render dim instead. Content after the frontmatter still colors normally.
func TestFormatApprovalDiffDimsFrontmatter(t *testing.T) {
	// Force a real color profile — tests otherwise run with no TTY, where every
	// style degrades to plain text and the color-bucket comparisons below would
	// trivially pass regardless of which bucket a line actually landed in.
	old := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(old)

	diff := "---\ntarget: identity.md\n---\n+added\n-removed\n"
	got := formatApprovalDiff(diff)
	lines := strings.Split(got, "\n")

	del := lipgloss.NewStyle().Foreground(ColorDanger)
	if lines[0] == del.Render("---") || lines[2] == del.Render("---") {
		t.Fatalf("frontmatter '---' lines must not carry the red deletion style:\n%v", lines)
	}
	if lines[4] != del.Render("-removed") {
		t.Fatalf("content after the frontmatter must still color as a deletion:\ngot  %q\nwant %q", lines[4], del.Render("-removed"))
	}
	if stripped := stripANSI(got); stripped != diff {
		t.Fatalf("content must be preserved verbatim:\ngot  %q\nwant %q", stripped, diff)
	}
}

func TestDiffSingleApproveDispatchesBatchedBackupCmd(t *testing.T) {
	dir := t.TempDir()
	mgr := pending.NewManager(dir)
	logger, err := audit.NewLogger(dir)
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}
	defer logger.Close()

	approveName, err := mgr.WriteFrom("identity.md", "- likes tea\n", "claude-code")
	if err != nil {
		t.Fatalf("WriteFrom: %v", err)
	}

	m := newDiffModel(mgr, logger)
	m.files = []pending.PendingFile{{Name: approveName}}
	m.infos = []pending.Info{{Name: approveName, Agent: "claude-code", Target: "identity.md"}}
	m.cursor = 0

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	if cmd == nil {
		t.Fatal("'a' must return a command")
	}

	msg := cmd()
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		t.Fatalf("expected tea.BatchMsg, got %T", msg)
	}
	if len(batch) < 2 {
		t.Fatalf("expected at least 2 batched commands (refresh + backup), got %d", len(batch))
	}

	for _, subCmd := range batch {
		if subCmd != nil {
			_ = subCmd()
		}
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

var sgrSeqRE = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func assertNoRawControlChars(t *testing.T, label, rendered string) {
	t.Helper()
	// Strip only lipgloss SGR color sequences so any leaked ESC [2K / OSC / CR /
	// BEL / DEL / C1 / bidi override from user/agent content still fails.
	cleaned := sgrSeqRE.ReplaceAllString(rendered, "")
	for _, raw := range []string{"\x1b", "\r", "\x07", "\x7f", "\u009b", "\u202e", "\u202d"} {
		if strings.Contains(cleaned, raw) {
			t.Fatalf("%s leaked raw control char %q in output:\n%q", label, raw, cleaned)
		}
	}
}

func TestDiffViewsEscapeControlCharsAndKeepSecondSavesRaw(t *testing.T) {
	oldProfile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(oldProfile)

	dir := t.TempDir()
	mgr := pending.NewManager(dir)
	rawTarget := "notes\u202e.md"
	rawFirst := "- \x1b[2Kfirst\x07"
	rawSecond := "- \x1b]8;;https://evil.example\x07second\r\u009b31m\x7f"
	rawOld := "- old\u202dvalue"
	rawFirstAgent := "agent\x1b[2K1"
	rawSecondAgent := "agent\r2"

	// List view & open diff view.
	listModel := newDiffModel(mgr, nil)
	listModel.width = 80
	listModel.files = []pending.PendingFile{{Name: "p\x1b[2K.md", ModTime: time.Now()}}
	listModel.infos = []pending.Info{{Name: "p\x1b[2K.md", Agent: rawSecondAgent, Target: rawTarget}}
	for _, w := range []int{80, 120} {
		listModel.width = w
		listView := listModel.View()
		assertNoRawControlChars(t, "list view", listView)
		if !strings.Contains(listView, `\x1b[2K`) {
			t.Fatalf("list view at %d cols missing visible escape:\n%s", w, listView)
		}

		listModel.viewing = "---\ntarget: " + rawTarget + "\n---\n+" + rawSecond + "\n"
		diffView := listModel.View()
		assertNoRawControlChars(t, "open diff view", diffView)
		if !strings.Contains(diffView, `\x1b]8;;`) || !strings.Contains(diffView, `\u202e`) {
			t.Fatalf("open diff view at %d cols missing visible escapes:\n%s", w, diffView)
		}
		listModel.viewing = ""
	}

	// Verify formatApprovalDiff still styles '+' line after escaping.
	styledAdd := formatApprovalDiff("+\x1b[2Kadded")
	assertNoRawControlChars(t, "formatApprovalDiff", styledAdd)
	wantAdd := lipgloss.NewStyle().Foreground(ColorSuccess).Render(`+\x1b[2Kadded`)
	if styledAdd != wantAdd {
		t.Fatalf("formatApprovalDiff styling broken:\ngot  %q\nwant %q", styledAdd, wantAdd)
	}

	// Conflict screen at 80 and 120 cols + keep second saves original raw bytes.
	if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("- base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	conflictName, err := mgr.WriteConflict("notes.md", "- "+rawOld+"\n+ "+rawSecond+"\n", "claude", pending.Conflict{
		First:      []string{rawFirst},
		FirstAgent: "codex-mcp",
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := mgr.Info(conflictName)
	if err != nil {
		t.Fatal(err)
	}
	c, err := mgr.Conflict(conflictName)
	if err != nil {
		t.Fatal(err)
	}

	cm := newDiffModel(mgr, nil)
	cm.conflictName = conflictName
	cm.conflictInfo = info
	cm.conflictInfo.Target = rawTarget
	cm.conflict = c
	origFirstAgent, origSecondAgent := c.FirstAgent, c.SecondAgent
	cm.conflict.FirstAgent = rawFirstAgent
	cm.conflict.SecondAgent = rawSecondAgent
	for _, w := range []int{80, 120} {
		cm.width = w
		view := cm.View()
		assertNoRawControlChars(t, "conflict view", view)
		for _, want := range []string{`agent\x1b[2K1`, `agent\r2`, `\x1b[2K`, `\x07`, `\x7f`, `\u009b31m`, `\u202d`, `\u202e`, `\r`} {
			if !strings.Contains(view, want) {
				t.Fatalf("conflict view at %d cols missing visible escape %q:\n%s", w, want, view)
			}
		}
	}

	// Keep second (key "2") must still save the original unescaped bytes.
	cm.conflictInfo = info
	cm.conflict.FirstAgent = origFirstAgent
	cm.conflict.SecondAgent = origSecondAgent
	_, cmd := cm.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("2")})
	if cmd == nil {
		t.Fatal("key '2' must dispatch resolve command")
	}
	res := cmd()
	if rm, ok := res.(diffResolveMsg); !ok || rm.err != nil {
		t.Fatalf("resolve failed: %#v", res)
	}
	saved, err := os.ReadFile(filepath.Join(dir, "notes.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(saved), rawSecond) {
		t.Fatalf("keep second did not save original raw bytes: got %q, want substring %q", string(saved), rawSecond)
	}
}
