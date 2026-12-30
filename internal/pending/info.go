package pending

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/audit"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/memory"
)

// Info is the parsed metadata of one pending entry, for list/bulk UX.
type Info struct {
	Name      string
	Target    string
	Agent     string // "" for legacy entries written before attribution
	Created   time.Time
	Additions int
	Deletions int
	Conflict  bool
	Diff      string
}

// LogDecision best-effort records a human approve/reject queue decision in the
// audit log. Approved decisions include info.Diff so WritesAfter sees the
// applied edit; rejected decisions keep an empty diff. The raw agent id
// (capture:/organize- prefix intact, "unknown" only when truly unattributed)
// is logged as both agentID and provider with trust level "pending".
func LogDecision(logger *audit.Logger, info Info, action, reason string) {
	if logger == nil {
		return
	}
	agent := info.Agent
	if agent == "" {
		agent = "unknown"
	}
	diff := ""
	if action == "pending_approve" {
		diff = info.Diff
	}
	logger.Log(agent, agent, action, info.Target, diff, reason, "pending")
}

// Info parses one pending entry's frontmatter + a ±line summary of its diff.
func (m *Manager) Info(pendingName string) (Info, error) {
	pendingPath, err := m.pendingPath(pendingName)
	if err != nil {
		return Info{}, err
	}
	data, err := os.ReadFile(pendingPath)
	if err != nil {
		return Info{}, err
	}
	content := string(data)
	body := extractContent(content)
	info := Info{
		Name:     pendingName,
		Target:   extractTarget(content),
		Agent:    extractField(content, "agent"),
		Conflict: extractField(content, "conflict_first") != "",
		Diff:     strings.TrimLeft(body, "\r\n"),
	}
	if ts, terr := time.Parse(time.RFC3339, extractField(content, "created")); terr == nil {
		info.Created = ts
	}
	for _, l := range strings.Split(body, "\n") {
		switch {
		case strings.HasPrefix(l, "+++") || strings.HasPrefix(l, "---"):
		case strings.HasPrefix(l, "+"):
			info.Additions++
		case strings.HasPrefix(l, "-") && strings.TrimSpace(l) != "-":
			info.Deletions++
		}
	}
	return info, nil
}

// pendingTTL is how long an unreviewed pending entry lives before it is swept
// into .pending/archive/ (default 30 days, override AUXLY_PENDING_TTL_DAYS;
// 0 disables the sweep).
func pendingTTL() time.Duration {
	if v := os.Getenv("AUXLY_PENDING_TTL_DAYS"); v != "" {
		if d, err := strconv.Atoi(v); err == nil && d >= 0 {
			return time.Duration(d) * 24 * time.Hour
		}
	}
	return 30 * 24 * time.Hour
}

// PendingTTL exposes the sweep TTL window so callers outside this package
// (the TUI's "archives in Nd" badge) can share the exact same window
// SweepExpired archives against, instead of re-parsing AUXLY_PENDING_TTL_DAYS.
func PendingTTL() time.Duration {
	return pendingTTL()
}

// SweepExpired moves pending entries older than the TTL into .pending/archive/
// (nothing is deleted — stale queue noise disappears from the review list but
// every queued change stays recoverable). Age comes from the frontmatter
// `created` field, falling back to file mtime for damaged entries. Returns the
// archived names.
//
// It takes the vault lock, serializing against Approve/Reject: without it a
// sweep could rename an entry in the window between Approve's read and its
// final remove — the change would apply but be reported as failed AND survive
// as a ghost in the archive. Callers are the explicit surfaces (`auxly
// pending`, doctor) — never the TUI's per-second List poll.
func (m *Manager) SweepExpired() ([]string, error) {
	ttl := pendingTTL()
	if ttl == 0 {
		return nil, nil
	}
	unlock, err := memory.LockVault(m.memoryRoot)
	if err != nil {
		return nil, err
	}
	defer unlock()
	entries, err := os.ReadDir(m.pendingDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	cutoff := time.Now().Add(-ttl)
	var archived []string
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		created := time.Time{}
		if info, ierr := m.Info(e.Name()); ierr == nil {
			created = info.Created
		}
		if created.IsZero() {
			if fi, ferr := e.Info(); ferr == nil {
				created = fi.ModTime()
			} else {
				continue
			}
		}
		if !created.Before(cutoff) {
			continue
		}
		archiveDir := filepath.Join(m.pendingDir, "archive")
		if err := os.MkdirAll(archiveDir, 0700); err != nil {
			return archived, err
		}
		// A concurrent approve/reject may have removed the entry — a failed
		// rename is that race resolving, not an error worth failing the sweep.
		if err := os.Rename(filepath.Join(m.pendingDir, e.Name()), filepath.Join(archiveDir, e.Name())); err == nil {
			archived = append(archived, e.Name())
		}
	}
	return archived, nil
}
