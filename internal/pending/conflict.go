package pending

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/audit"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/memory"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/safepath"
)

// Conflict describes a stale-edit clash between an intervening edit (First)
// already in the target file and an incoming edit (Second) made from an older
// view of that file.
type Conflict struct {
	Old         []string
	First       []string
	Second      []string
	FirstAgent  string
	FirstAt     time.Time
	SecondAgent string
}

// Keep chooses which version wins when resolving a conflicted pending entry.
type Keep string

const (
	KeepFirst  Keep = "first"
	KeepSecond Keep = "second"
	KeepBoth   Keep = "both"
)

const (
	similarDiceThreshold = 0.6
	similarMinWords      = 3
	bulkAddLimit         = 20
	ruleADiceThreshold   = 0.5

	// ErrKeepBothDeletionOnlyMsg is returned when KeepBoth is requested for a
	// waiting edit that only deletes lines.
	ErrKeepBothDeletionOnlyMsg = "This edit only deletes lines, so there is nothing to keep both of. Use --keep first or --keep second."
)

// isCaptureAgent reports whether agentID belongs to background capture,
// covering both legacy "capture" and attributed "capture:<provider>" rows.
func isCaptureAgent(agentID string) bool {
	return agentID == "capture" || strings.HasPrefix(agentID, "capture:")
}

// IsDeletionOnly reports whether diff has at least one deletion and no additions.
func IsDeletionOnly(diff string) bool {
	added, deleted := parseDiffLines(diff)
	return len(added) == 0 && len(deleted) > 0
}

// DetectSupersedeConflict checks whether a supersede rewrite introduced
// deletions (absent from origDiff) that match lines added by newer writes from
// other non-capture sessions.
func DetectSupersedeConflict(origDiff, rewrittenDiff string, newer []audit.Entry) *Conflict {
	if len(newer) == 0 || rewrittenDiff == origDiff {
		return nil
	}
	_, origDel := parseDiffLines(origDiff)
	origDelSet := make(map[string]bool, len(origDel))
	for _, d := range origDel {
		origDelSet[d] = true
	}
	_, rewrittenDel := parseDiffLines(rewrittenDiff)
	inventedSet := make(map[string]bool)
	for _, d := range rewrittenDel {
		if !origDelSet[d] {
			inventedSet[d] = true
		}
	}
	if len(inventedSet) == 0 {
		return nil
	}
	origAdd, _ := parseDiffLines(origDiff)
	for _, e := range newer {
		if isCaptureAgent(e.AgentID) {
			continue
		}
		eAdd, _ := parseDiffLines(e.Diff)
		if len(eAdd) == 0 {
			continue
		}
		var first []string
		seen := make(map[string]bool)
		for _, a := range eAdd {
			if inventedSet[a] && !seen[a] {
				seen[a] = true
				first = append(first, a)
			}
		}
		if len(first) > 0 {
			return &Conflict{
				First:      first,
				Second:     origAdd,
				FirstAgent: e.AgentID,
				FirstAt:    parseAuditTime(e.Timestamp),
			}
		}
	}
	return nil
}

var (
	dateStampRe   = regexp.MustCompile(`\[\d{4}-\d{2}-\d{2}\]`)
	updatedNoteRe = regexp.MustCompile(`\(updated \d{4}-\d{2}-\d{2};\s*was:.*\)`)
)

// DetectStale reports whether diff conflicts with newer writes by other
// sessions that landed after the writer last read the target file. newer must
// already be filtered to other sessions' writes after the writer's mark (newest
// first).
func DetectStale(current, diff string, newer []audit.Entry) *Conflict {
	return detectStale(current, diff, newer, true)
}

// DetectStaleReplaceOnly runs only rule (a) (replaced line), for callers
// without a per-session read cursor such as the CLI.
func DetectStaleReplaceOnly(current, diff string, newer []audit.Entry) *Conflict {
	return detectStale(current, diff, newer, false)
}

func detectStale(current, diff string, newer []audit.Entry, allowSimilar bool) *Conflict {
	if len(newer) == 0 {
		return nil
	}
	added, deleted := parseDiffLines(diff)
	if len(added) == 0 {
		return nil
	}

	currentSet := lineSet(current)
	var newAdditions []string
	for _, a := range added {
		if !currentSet[a] {
			newAdditions = append(newAdditions, a)
		}
	}
	if len(newAdditions) == 0 {
		return nil
	}

	// Rule (a): replaced line — a deleted line is no longer in current, and a
	// newer entry deleted that same line and added something still in current.
	var missingDel []string
	for _, d := range deleted {
		if !currentSet[d] {
			missingDel = append(missingDel, d)
		}
	}
	if len(missingDel) > 0 {
		for _, e := range newer {
			eAdd, eDel := parseDiffLines(e.Diff)
			if len(eAdd) == 0 || len(eDel) == 0 {
				continue
			}
			eDelSet := make(map[string]bool, len(eDel))
			for _, d := range eDel {
				eDelSet[d] = true
			}
			var matchedDel []string
			for _, d := range missingDel {
				if eDelSet[d] {
					matchedDel = append(matchedDel, d)
				}
			}
			if len(matchedDel) == 0 {
				continue
			}
			var candidates []string
			for _, a := range eAdd {
				if currentSet[a] {
					candidates = append(candidates, a)
				}
			}
			if len(candidates) == 0 {
				continue
			}
			return &Conflict{
				Old:        deleted,
				First:      narrowRuleAFirst(candidates, matchedDel, added),
				Second:     added,
				FirstAgent: e.AgentID,
				FirstAt:    parseAuditTime(e.Timestamp),
			}
		}
	}

	// Rule (b): similar addition — skipped for bulk diffs (> 20 added lines).
	if !allowSimilar || len(added) > bulkAddLimit {
		return nil
	}

	var presentDel []string
	for _, d := range deleted {
		if currentSet[d] {
			presentDel = append(presentDel, d)
		}
	}

	for _, e := range newer {
		// Background capture re-stores the same facts in different wording,
		// which is not a disagreement between agents.
		if isCaptureAgent(e.AgentID) {
			continue
		}
		eAdd, _ := parseDiffLines(e.Diff)
		if len(eAdd) == 0 {
			continue
		}
		var first []string
		seenFirst := make(map[string]bool)
		for _, a := range newAdditions {
			// If this diff also deletes a matching line that IS in current, the
			// agent clearly read the present text and is replacing it intentionally.
			if hasMatchingDeletion(a, presentDel) {
				continue
			}
			for _, na := range eAdd {
				if !currentSet[na] {
					continue
				}
				if linesSimilarNotSame(a, na) && !seenFirst[na] {
					seenFirst[na] = true
					first = append(first, na)
				}
			}
		}
		if len(first) > 0 {
			return &Conflict{
				Old:        deleted,
				First:      first,
				Second:     added,
				FirstAgent: e.AgentID,
				FirstAt:    parseAuditTime(e.Timestamp),
			}
		}
	}
	return nil
}

// narrowRuleAFirst keeps only the candidate lines from the first edit that
// actually clash with a matched deleted line or any second-edit addition
// (WordDice >= 0.5 after stripForCompare). If none reaches the threshold, it
// keeps only the single best-scoring candidate so unrelated additions in the
// same edit survive KeepSecond.
func narrowRuleAFirst(candidates, matchedDel, second []string) []string {
	refs := make([]map[string]bool, 0, len(matchedDel)+len(second))
	for _, r := range matchedDel {
		refs = append(refs, WordSet(stripForCompare(r)))
	}
	for _, r := range second {
		refs = append(refs, WordSet(stripForCompare(r)))
	}

	var first []string
	seen := make(map[string]bool, len(candidates))
	bestIdx := 0
	bestScore := -1.0
	for i, c := range candidates {
		wc := WordSet(stripForCompare(c))
		score := 0.0
		for _, ref := range refs {
			if d := WordDice(wc, ref); d > score {
				score = d
			}
		}
		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
		if score >= ruleADiceThreshold && !seen[c] {
			seen[c] = true
			first = append(first, c)
		}
	}
	if len(first) == 0 {
		return []string{candidates[bestIdx]}
	}
	return first
}

func hasMatchingDeletion(addition string, presentDeletions []string) bool {
	for _, d := range presentDeletions {
		if linesSimilarNotSame(addition, d) {
			return true
		}
	}
	return false
}

// linesSimilarNotSame reports whether a and b represent different phrasings or
// values of the same fact (WordDice >= 0.6, both sides >= 3 words) after
// ignoring date stamps, "(updated ...; was: ...)" notes, and list markers.
func linesSimilarNotSame(a, b string) bool {
	if strings.TrimSpace(a) == strings.TrimSpace(b) {
		return false
	}
	sa := stripForCompare(a)
	sb := stripForCompare(b)
	if sa == "" || sb == "" || sa == sb {
		return false
	}
	wa := WordSet(sa)
	wb := WordSet(sb)
	if len(wa) < similarMinWords || len(wb) < similarMinWords {
		return false
	}
	return WordDice(wa, wb) >= similarDiceThreshold
}

func stripForCompare(s string) string {
	s = strings.TrimSpace(s)
	s = updatedNoteRe.ReplaceAllString(s, "")
	s = dateStampRe.ReplaceAllString(s, "")
	s = strings.Join(strings.Fields(s), " ")
	for {
		trimmed := false
		for _, pfx := range []string{"- ", "* ", "• "} {
			if strings.HasPrefix(s, pfx) {
				s = strings.TrimSpace(strings.TrimPrefix(s, pfx))
				trimmed = true
				break
			}
		}
		if !trimmed {
			break
		}
	}
	if s == "-" || s == "*" || s == "•" {
		return ""
	}
	return s
}

func parseDiffLines(diff string) (added, deleted []string) {
	for _, dl := range strings.Split(diff, "\n") {
		if strings.HasPrefix(dl, "---") || strings.HasPrefix(dl, "+++") || strings.HasPrefix(dl, "@@") {
			continue
		}
		if strings.HasPrefix(dl, "+") {
			if t := strings.TrimSpace(strings.TrimPrefix(dl, "+")); t != "" {
				added = append(added, t)
			}
		} else if strings.HasPrefix(dl, "-") {
			if t := strings.TrimSpace(strings.TrimPrefix(dl, "-")); t != "" {
				deleted = append(deleted, t)
			}
		}
	}
	return added, deleted
}

func lineSet(text string) map[string]bool {
	out := make(map[string]bool)
	for _, l := range strings.Split(text, "\n") {
		if t := strings.TrimSpace(l); t != "" {
			out[t] = true
		}
	}
	return out
}

func parseAuditTime(ts string) time.Time {
	if ts == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return time.Time{}
	}
	return t
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// WriteConflict queues a held conflict entry with single-line frontmatter
// recording the intervening edit's agent, timestamp, and lines (as a JSON array).
func (m *Manager) WriteConflict(targetFile, diff, agent string, c Conflict) (string, error) {
	conflictAt := ""
	if !c.FirstAt.IsZero() {
		conflictAt = c.FirstAt.UTC().Format(time.RFC3339)
	}
	if hasControlChar(c.FirstAgent) || hasControlChar(conflictAt) {
		return "", fmt.Errorf("invalid conflict metadata: contains control character")
	}

	first := c.First
	if first == nil {
		first = []string{}
	}
	firstJSON, err := json.Marshal(first)
	if err != nil {
		return "", fmt.Errorf("marshal conflict lines: %w", err)
	}
	// json.Marshal escapes 0x00..0x1f; also escape DEL so the single-line
	// frontmatter field never contains any control character.
	firstStr := strings.ReplaceAll(string(firstJSON), "\x7f", `\u007f`)
	if hasControlChar(firstStr) {
		return "", fmt.Errorf("invalid conflict_first field: contains control character")
	}

	var extra strings.Builder
	if c.FirstAgent != "" {
		fmt.Fprintf(&extra, "conflict_with: %s\n", c.FirstAgent)
	}
	if conflictAt != "" {
		fmt.Fprintf(&extra, "conflict_at: %s\n", conflictAt)
	}
	fmt.Fprintf(&extra, "conflict_first: %s\n", firstStr)

	return m.writePending(targetFile, diff, agent, extra.String())
}

// Conflict returns the conflict metadata for pendingName, or nil when there is
// no conflict. Held conflicts read directly from frontmatter; otherwise, when
// Approve would fail with ErrConflict today, it searches the last 500 writes to
// the target file in the audit log using rule (a).
func (m *Manager) Conflict(pendingName string) (*Conflict, error) {
	pendingPath, err := m.pendingPath(pendingName)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(pendingPath)
	if err != nil {
		return nil, fmt.Errorf("pending file not found: %s", pendingName)
	}
	content := string(data)
	target := extractTarget(content)
	agent := extractField(content, "agent")
	diffContent := extractContent(content)
	second, old := parseDiffLines(diffContent)

	if rawFirst := extractField(content, "conflict_first"); rawFirst != "" {
		var first []string
		if err := json.Unmarshal([]byte(rawFirst), &first); err != nil {
			return nil, fmt.Errorf("invalid conflict_first in %s: %w", pendingName, err)
		}
		return &Conflict{
			Old:         old,
			First:       first,
			Second:      second,
			FirstAgent:  extractField(content, "conflict_with"),
			FirstAt:     parseAuditTime(extractField(content, "conflict_at")),
			SecondAgent: agent,
		}, nil
	}

	if target == "" {
		return nil, nil
	}
	if err := ValidTargetFile(target); err != nil {
		return nil, nil
	}
	targetPath, err := safepath.ResolveSafe(m.memoryRoot, target)
	if err != nil {
		return nil, nil
	}

	store := &memory.Store{Root: m.memoryRoot}
	var existing string
	if fileData, _, rerr := store.ReadVaultFile(targetPath); rerr == nil {
		existing = string(fileData)
	} else if !os.IsNotExist(rerr) {
		return nil, fmt.Errorf("read %s: %w", target, rerr)
	}

	baseHash := extractField(content, "basehash")
	if baseHash == "" {
		return nil, nil
	}
	sum := sha256.Sum256([]byte(existing))
	if hex.EncodeToString(sum[:]) == baseHash || !diffOverlaps(existing, diffContent) {
		return nil, nil
	}

	if c := m.lookupConflictFromAudit(target, existing, diffContent); c != nil {
		c.SecondAgent = agent
		return c, nil
	}
	return &Conflict{
		Old:         old,
		Second:      second,
		SecondAgent: agent,
	}, nil
}

func (m *Manager) lookupConflictFromAudit(target, existing, diffContent string) *Conflict {
	if _, err := os.Stat(filepath.Join(m.memoryRoot, "audit.db")); err != nil {
		return nil
	}
	logger, err := audit.NewLogger(m.memoryRoot)
	if err != nil {
		return nil
	}
	defer logger.Close()
	writes, err := logger.WritesAfter(target, 0, 500)
	if err != nil || len(writes) == 0 {
		return nil
	}
	return detectStale(existing, diffContent, writes, false)
}

// Resolve applies the user's conflict resolution choice (first, second, or both)
// under one vault lock with the same encryption handling as Approve. Because
// the user explicitly chose, near-duplicate filtering is skipped and only exact
// line matches are deduplicated.
func (m *Manager) Resolve(pendingName string, keep Keep) error {
	return m.ResolveThen(pendingName, keep, nil)
}

// ResolveThen is Resolve with an optional callback invoked after the file is
// written (or the pending entry removed for KeepFirst) while the vault lock is
// still held, receiving the diff that was really applied (empty for KeepFirst).
func (m *Manager) ResolveThen(pendingName string, keep Keep, saved func(appliedDiff string)) error {
	if keep != KeepFirst && keep != KeepSecond && keep != KeepBoth {
		return fmt.Errorf("invalid keep choice %q: must be first, second, or both", keep)
	}
	pendingPath, err := m.pendingPath(pendingName)
	if err != nil {
		return err
	}

	store := &memory.Store{Root: m.memoryRoot}
	store.PrewarmCrypto()

	unlock, err := memory.LockVault(m.memoryRoot)
	if err != nil {
		return err
	}
	defer unlock()

	data, err := os.ReadFile(pendingPath)
	if err != nil {
		return fmt.Errorf("pending file not found: %s", pendingName)
	}
	if keep == KeepFirst {
		if err := os.Remove(pendingPath); err != nil {
			return err
		}
		if saved != nil {
			saved("")
		}
		return nil
	}

	content := string(data)
	diffContent := extractContent(content)
	if keep == KeepBoth && IsDeletionOnly(diffContent) {
		return errors.New(ErrKeepBothDeletionOnlyMsg)
	}

	target := extractTarget(content)
	if target == "" {
		return fmt.Errorf("cannot determine target file from pending entry")
	}
	if err := ValidTargetFile(target); err != nil {
		return fmt.Errorf("invalid pending target %q: %w", target, err)
	}
	targetPath, err := safepath.ResolveSafe(m.memoryRoot, target)
	if err != nil {
		return fmt.Errorf("invalid pending target %q: %w", target, err)
	}

	var existingContent string
	var targetEncrypted bool
	if fileData, encrypted, rerr := store.ReadVaultFile(targetPath); rerr == nil {
		existingContent = string(fileData)
		targetEncrypted = encrypted
	} else if !os.IsNotExist(rerr) {
		return fmt.Errorf("read %s: %w", target, rerr)
	}

	trimmedDiff := strings.TrimLeft(diffContent, "\r\n")
	var nextContent, appliedDiff string
	switch keep {
	case KeepSecond:
		var first []string
		if rawFirst := extractField(content, "conflict_first"); rawFirst != "" {
			if err := json.Unmarshal([]byte(rawFirst), &first); err != nil {
				return fmt.Errorf("invalid conflict_first in %s: %w", pendingName, err)
			}
		} else if c := m.lookupConflictFromAudit(target, existingContent, diffContent); c != nil {
			first = c.First
		}
		trimmed, removed := removeLinesExact(existingContent, first)
		nextContent = applyDiffExact(trimmed, diffContent)
		var sb strings.Builder
		for _, r := range removed {
			sb.WriteString("- ")
			sb.WriteString(r)
			sb.WriteByte('\n')
		}
		sb.WriteString(trimmedDiff)
		appliedDiff = sb.String()
	case KeepBoth:
		nextContent = addLinesExact(existingContent, diffContent)
		appliedDiff = onlyAddDiff(trimmedDiff)
	}

	perm := memory.FileWritePerm(targetPath, target, false)
	if err := store.WriteVaultFile(targetPath, []byte(nextContent), perm, targetEncrypted); err != nil {
		return fmt.Errorf("failed to write to %s: %w", target, err)
	}
	if saved != nil {
		saved(appliedDiff)
	}
	return os.Remove(pendingPath)
}

func onlyAddDiff(diff string) string {
	var out []string
	for _, dl := range strings.Split(diff, "\n") {
		if strings.HasPrefix(dl, "+") && !strings.HasPrefix(dl, "+++") {
			out = append(out, dl)
		}
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\n") + "\n"
}

func removeLinesExact(existing string, targets []string) (string, []string) {
	if len(targets) == 0 || existing == "" {
		return existing, nil
	}
	drop := make(map[string]bool, len(targets))
	for _, t := range targets {
		if tr := strings.TrimSpace(t); tr != "" {
			drop[tr] = true
		}
	}
	var kept, removed []string
	seenRemoved := make(map[string]bool)
	for _, el := range strings.Split(existing, "\n") {
		tr := strings.TrimSpace(el)
		if drop[tr] {
			if !seenRemoved[tr] {
				seenRemoved[tr] = true
				removed = append(removed, tr)
			}
			continue
		}
		kept = append(kept, el)
	}
	return strings.Join(kept, "\n"), removed
}

func applyDiffExact(existing, diff string) string {
	if existing == "" {
		return ApplyDiff(existing, diff)
	}
	lines := strings.Split(existing, "\n")
	for _, dl := range strings.Split(diff, "\n") {
		if strings.HasPrefix(dl, "---") || strings.HasPrefix(dl, "+++") || strings.HasPrefix(dl, "@@") {
			continue
		}
		if strings.HasPrefix(dl, "+") {
			addition := strings.TrimPrefix(dl, "+")
			trimmed := strings.TrimSpace(addition)
			exists := false
			for _, el := range lines {
				if strings.TrimSpace(el) == trimmed {
					exists = true
					break
				}
			}
			if !exists {
				lines = append(lines, addition)
			}
		} else if strings.HasPrefix(dl, "-") {
			deletion := strings.TrimPrefix(dl, "-")
			if strings.TrimSpace(deletion) == "" {
				continue
			}
			trimmed := strings.TrimSpace(deletion)
			var newLines []string
			for _, el := range lines {
				if strings.TrimSpace(el) != trimmed {
					newLines = append(newLines, el)
				}
			}
			lines = newLines
		}
	}
	return strings.Join(lines, "\n")
}

func addLinesExact(existing, diff string) string {
	var lines []string
	if existing != "" {
		lines = strings.Split(existing, "\n")
	}
	for _, dl := range strings.Split(diff, "\n") {
		if strings.HasPrefix(dl, "---") || strings.HasPrefix(dl, "+++") || strings.HasPrefix(dl, "@@") {
			continue
		}
		if !strings.HasPrefix(dl, "+") {
			continue
		}
		addition := strings.TrimPrefix(dl, "+")
		trimmed := strings.TrimSpace(addition)
		if trimmed == "" {
			continue
		}
		exists := false
		for _, el := range lines {
			if strings.TrimSpace(el) == trimmed {
				exists = true
				break
			}
		}
		if !exists {
			lines = append(lines, addition)
		}
	}
	return strings.Join(lines, "\n")
}
