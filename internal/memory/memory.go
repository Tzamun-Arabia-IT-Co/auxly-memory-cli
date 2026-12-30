package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"filippo.io/age"

	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/safepath"
)

// FileInfo represents metadata about a memory file.
type FileInfo struct {
	Name    string
	Path    string
	Size    int64
	ModTime time.Time
	IsDir   bool
}

// Store manages both global and workspace-level memory folders.
type Store struct {
	Root          string
	WorkspaceRoot string
	// OrganizeProgress, when set, receives per-file progress during a CHUNKED
	// organize (one model call per file can take minutes each — without this a
	// headless `auxly organize` looks hung). Nil-safe: unset means silent.
	OrganizeProgress func(current, total int, file string)

	// RecallObserver, when set, receives one RecallEvent per completed recall
	// (the MCP server forwards these to the audit layer). Nil-safe. Called
	// AFTER ranking, outside recallMu — the observer must be fast and must
	// never call back into Recall.
	RecallObserver func(RecallEvent)

	// Recall fast-path state (long-lived MCP server): the open index handle is
	// reused across recalls and the vault signature at last successful refresh
	// lets an unchanged vault skip the whole re-chunk/re-hash pass.
	recallMu       sync.Mutex
	recallIdx      *Index
	recallIdxMeta  IndexMeta
	recallIdxStat  os.FileInfo // identity of the DB file the handle was opened on
	lastRefreshSig string

	// Vault encryption-at-rest (see cryptio.go). The resolved identity/
	// recipient are cached here after first successful resolution — key
	// resolution can exec `security` on macOS (10s timeout), and repeating
	// that per read/write would be exec-per-call overhead on a long-lived
	// MCP server.
	cryptoMu        sync.Mutex
	cryptoIdentity  age.Identity
	cryptoRecipient age.Recipient
}

// NewStore creates a new memory store, dynamically detecting any local workspace.
func NewStore(root string) *Store {
	workspaceRoot := findWorkspaceRoot()
	return &Store{
		Root:          root,
		WorkspaceRoot: workspaceRoot,
	}
}

// findWorkspaceRoot walks up the current working directory to find a .git or .auxly marker.
func findWorkspaceRoot() string {
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	dir := cwd
	for {
		// Look for active .auxly/memory directory
		target := filepath.Join(dir, ".auxly", "memory")
		if info, err := os.Stat(target); err == nil && info.IsDir() {
			return target
		}
		// Look for .git repo as a workspace candidate
		gitTarget := filepath.Join(dir, ".git")
		if info, err := os.Stat(gitTarget); err == nil && info.IsDir() {
			return filepath.Join(dir, ".auxly", "memory")
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

// List returns all .md files in the global memory folder, merged dynamically with workspace overrides.
func (s *Store) List() ([]FileInfo, error) {
	filesMap := make(map[string]FileInfo)

	// collect reads one root's memory files into filesMap (later roots override
	// earlier ones — workspace over global). Top-level .md files plus ONE
	// directory level for the directory-backed `projects` category, whose
	// entries list under their slash name ("projects/<slug>.md") so every
	// consumer (recall index, unified compile, organize, ACL) sees them.
	collect := func(root string) {
		entries, err := os.ReadDir(root)
		if err != nil {
			return
		}
		for _, entry := range entries {
			if entry.IsDir() {
				if entry.Name() != "projects" {
					continue
				}
				sub, serr := os.ReadDir(filepath.Join(root, "projects"))
				if serr != nil {
					continue
				}
				for _, se := range sub {
					if se.IsDir() || !strings.HasSuffix(se.Name(), ".md") {
						continue
					}
					info, ierr := se.Info()
					if ierr != nil {
						continue
					}
					name := "projects/" + se.Name()
					filesMap[name] = FileInfo{
						Name:    name,
						Path:    filepath.Join(root, "projects", se.Name()),
						Size:    info.Size(),
						ModTime: info.ModTime(),
					}
				}
				continue
			}
			if !strings.HasSuffix(entry.Name(), ".md") {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				continue
			}
			filesMap[entry.Name()] = FileInfo{
				Name:    entry.Name(),
				Path:    filepath.Join(root, entry.Name()),
				Size:    info.Size(),
				ModTime: info.ModTime(),
			}
		}
	}

	// 1. Global root, then 2. workspace overrides (same coordinates win).
	collect(s.Root)
	if s.WorkspaceRoot != "" {
		if _, err := os.Stat(s.WorkspaceRoot); err == nil {
			collect(s.WorkspaceRoot)
		}
	}

	var files []FileInfo
	for _, f := range filesMap {
		files = append(files, f)
	}
	// Deterministic order — map iteration is random, which made the file list
	// (and the compiled aggregate) reshuffle on every render. Sort by name so the
	// order is stable; the browser applies its own taxonomy-first grouping on top.
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	return files, nil
}

// View reads and returns the contents of a memory file, prioritizing local workspace overrides.
func (s *Store) View(filename string) (string, error) {
	// The unified rollup is compiled lazily: writes no longer regenerate it
	// (that was O(vault) I/O on EVERY fact write) — the first read after any
	// source change does, via an mtime check.
	if filename == "unified_memory.md" {
		s.ensureUnifiedFresh()
	}
	if s.WorkspaceRoot != "" {
		if localPath, perr := safepath.ResolveSafe(s.WorkspaceRoot, filename); perr == nil {
			if _, err := os.Stat(localPath); err == nil {
				// Workspace overrides are never encrypted — encryption-at-rest
				// is a global-vault feature in v1 (see cryptio.go).
				data, err := os.ReadFile(localPath)
				if err == nil {
					return string(data), nil
				}
			}
		}
	}

	path, err := s.resolvePath(filename)
	if err != nil {
		return "", err
	}
	data, _, err := s.readVaultFile(path)
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %w", filename, err)
	}
	return string(data), nil
}

// Write writes content globally.
func (s *Store) Write(filename string, content string) error {
	return s.WriteScoped(filename, content, "global")
}

// WriteScoped writes content to either "workspace" or "global" memory directories.
func (s *Store) WriteScoped(filename string, content string, scope string) error {
	// Serialize with every other writer (other MCP server processes, CLI, TUI)
	// — concurrent approves/writes must never corrupt or truncate a memory file.
	unlock, err := LockVault(s.Root)
	if err != nil {
		return err
	}
	defer unlock()

	return s.writeScopedNoLock(filename, content, scope)
}

// ErrReadFailed marks an Update failure caused by reading the existing file
// (for example, an encrypted file whose key is unreachable).
var ErrReadFailed = errors.New("cannot read")

// ErrEncryptedNote marks a workspace Update refused because falling back to
// an encrypted global note would write a plaintext project copy.
var ErrEncryptedNote = errors.New("is encrypted, and a project copy would be saved unencrypted. Save it with scope \"global\" instead.")

// Update runs a read-modify-write on filename under a single vault lock so
// concurrent writers cannot overwrite each other's edits. scope matches
// WriteScoped: "global" reads and writes the global root (ignoring any
// workspace override); "workspace" (with WorkspaceRoot set) reads and writes
// the workspace file, starting from the global file's text when the workspace
// file does not exist yet.
func (s *Store) Update(filename, scope string, fn func(current string) (string, error)) error {
	return s.UpdateThen(filename, scope, fn, nil)
}

// UpdateThen is Update with an optional callback invoked after a successful
// save while the vault lock is still held.
func (s *Store) UpdateThen(filename, scope string, fn func(current string) (string, error), saved func()) error {
	// MAJOR 7: resolve/cache the vault identity/recipient BEFORE the lock —
	// see Store.PrewarmCrypto's doc comment for why this must never happen
	// while holding LockVault.
	s.PrewarmCrypto()

	unlock, err := LockVault(s.Root)
	if err != nil {
		return err
	}
	defer unlock()

	isWorkspace := scope == "workspace" && s.WorkspaceRoot != ""
	var writePath string
	if isWorkspace {
		writePath, err = safepath.ResolveSafe(s.WorkspaceRoot, filename)
	} else {
		writePath, err = s.resolvePath(filename)
	}
	if err != nil {
		return err
	}

	var (
		readData     []byte
		encrypted    bool
		rerr         error
		fallbackPerm os.FileMode
	)
	if isWorkspace {
		// Workspace copies are never encrypted (v1 limit — see cryptio.go).
		readData, rerr = os.ReadFile(writePath)
		if errors.Is(rerr, os.ErrNotExist) {
			globalPath, gerr := s.resolvePath(filename)
			if gerr != nil {
				return gerr
			}
			var globalEncrypted bool
			readData, globalEncrypted, rerr = s.readVaultFile(globalPath)
			if globalEncrypted {
				return fmt.Errorf("%s %w", filename, ErrEncryptedNote)
			}
			if rerr == nil {
				if info, serr := os.Stat(globalPath); serr == nil {
					fallbackPerm = info.Mode().Perm()
				}
			}
		}
	} else {
		readData, encrypted, rerr = s.readVaultFile(writePath)
	}

	var current string
	if rerr != nil {
		if !errors.Is(rerr, os.ErrNotExist) {
			return fmt.Errorf("%w %s: %w", ErrReadFailed, filename, rerr)
		}
		encrypted = false
	} else {
		current = string(readData)
	}

	next, err := fn(current)
	if err != nil {
		return err
	}
	if next == current {
		if saved != nil {
			saved()
		}
		return nil
	}

	if isWorkspace {
		if err := os.MkdirAll(s.WorkspaceRoot, 0755); err != nil {
			return fmt.Errorf("cannot create workspace memory directory: %w", err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(writePath), 0755); err != nil {
		return fmt.Errorf("cannot create directory: %w", err)
	}

	perm := fallbackPerm
	if perm == 0 {
		perm = FileWritePerm(writePath, filename, isWorkspace)
	}
	if err := s.writeVaultFile(writePath, []byte(next), perm, !isWorkspace && encrypted); err != nil {
		return err
	}
	if saved != nil {
		saved()
	}
	return nil
}

// FileWritePerm returns the file permissions to use when writing filename at
// path: an existing file keeps its current mode; inbox.md and TasksFile default
// to 0600 when created (outside workspace scope); other new files default to
// 0644.
func FileWritePerm(path, filename string, isWorkspace bool) os.FileMode {
	if info, err := os.Stat(path); err == nil {
		return info.Mode().Perm()
	}
	clean := filepath.Clean(filename)
	if !isWorkspace && (clean == TasksFile || clean == "inbox.md") {
		return 0o600
	}
	return 0o644
}

// ensureUnifiedFresh recompiles unified_memory.md iff any source file is newer
// than the current rollup (or the rollup is missing). Cheap on the steady
// state: one stat per file, no writes.
func (s *Store) ensureUnifiedFresh() {
	files, err := s.List()
	if err != nil {
		return
	}
	unifiedStat, statErr := os.Stat(filepath.Join(s.Root, "unified_memory.md"))
	stale := statErr != nil
	if !stale {
		for _, f := range files {
			// !Before (i.e. >=), not After: on coarse-mtime filesystems (FAT/exFAT
			// ~2s, some network mounts) a write landing in the same tick as the
			// last compile must still count as newer — an extra compile is cheap,
			// a stale rollup is wrong.
			if f.Name != "unified_memory.md" && !f.ModTime.Before(unifiedStat.ModTime()) {
				stale = true
				break
			}
		}
	}
	if stale {
		_ = s.CompileUnified()
	}
}

// EnsureUnified refreshes the unified rollup if any source file changed —
// for callers that hand the vault DIRECTORY to something that bypasses
// Store.View (git auto-commit, external sync).
func (s *Store) EnsureUnified() {
	s.ensureUnifiedFresh()
}

// writeScopedNoLock is WriteScoped's body without lock acquisition or the
// unified recompile — for batch callers (ApplyOrganizeChanges) that hold the
// vault lock across many files and compile once at the end.
func (s *Store) writeScopedNoLock(filename string, content string, scope string) error {
	var path string
	var err error
	isWorkspace := scope == "workspace" && s.WorkspaceRoot != ""

	if isWorkspace {
		if err := os.MkdirAll(s.WorkspaceRoot, 0755); err != nil {
			return fmt.Errorf("cannot create workspace memory directory: %w", err)
		}
		path, err = safepath.ResolveSafe(s.WorkspaceRoot, filename)
		if err != nil {
			return err
		}
		// Directory-backed names (projects/<slug>.md) need their parent too.
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return fmt.Errorf("cannot create directory: %w", err)
		}
	} else {
		path, err = s.resolvePath(filename)
		if err != nil {
			return err
		}
		dir := filepath.Dir(path)
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("cannot create directory: %w", err)
		}
	}

	// Workspace copies are never encrypted (encryption-at-rest is a
	// global-vault feature in v1); the global root preserves whatever the
	// file already is on disk (state lives in the file, not config).
	encrypt := !isWorkspace && s.shouldStayEncrypted(path)
	return s.writeVaultFile(path, []byte(content), 0644, encrypt)
}

// CompileUnified compiles all memory files into a single unified_memory.md file.
func (s *Store) CompileUnified() error {
	files, err := s.List()
	if err != nil {
		return err
	}

	var b strings.Builder
	b.WriteString("# 🧠 Auxly Unified Memory Vault\n\n")
	b.WriteString("> This file is automatically compiled and managed by auxly-cli. Do not edit directly.\n")
	b.WriteString(fmt.Sprintf("> Last Synced: %s\n\n", time.Now().Format("02/01/2006 15:04:05")))

	for _, f := range files {
		if f.Name == "unified_memory.md" {
			continue
		}
		b.WriteString(fmt.Sprintf("## 📄 File: %s\n\n", f.Name))
		if s.fileIsEncrypted(f.Name) {
			// advisory: the unified rollup is a plaintext aggregate — an
			// encrypted source must never be decrypted into it.
			b.WriteString(fmt.Sprintf("(%s: encrypted — not compiled)\n\n---\n\n", f.Name))
			continue
		}
		content, err := s.View(f.Name)
		if err != nil {
			continue
		}
		b.WriteString(content)
		b.WriteString("\n\n---\n\n")
	}

	// Write directly without resolvePath recursion checks. Atomic write, but NO
	// vault lock here: some callers already hold it and re-acquiring would
	// deadlock; unified_memory.md is a derived rollup, so a standalone call
	// racing a writer is at worst one compile stale.
	path := filepath.Join(s.Root, "unified_memory.md")
	return AtomicWriteFile(path, []byte(b.String()), 0644)
}

// Search performs a case-insensitive substring search across all .md files.
func (s *Store) Search(query string) (map[string][]string, error) {
	results := make(map[string][]string)
	query = strings.ToLower(query)

	files, err := s.List()
	if err != nil {
		return nil, err
	}

	for _, f := range files {
		content, err := s.View(f.Name)
		if err != nil {
			continue
		}
		lines := strings.Split(content, "\n")
		for _, line := range lines {
			if strings.Contains(strings.ToLower(line), query) {
				results[f.Name] = append(results[f.Name], line)
			}
		}
	}
	return results, nil
}

// Exists checks if a memory file exists either globally or locally.
func (s *Store) Exists(filename string) bool {
	if s.WorkspaceRoot != "" {
		if localPath, perr := safepath.ResolveSafe(s.WorkspaceRoot, filename); perr == nil {
			if _, err := os.Stat(localPath); err == nil {
				return true
			}
		}
	}
	path, err := s.resolvePath(filename)
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
}

// PendingDir returns the path to the .pending/ subdirectory.
func (s *Store) PendingDir() string {
	return filepath.Join(s.Root, ".pending")
}

// MigratePersonal moves a `## Family` section out of identity.md into
// personal.md, seeding the private bucket (see the memory-rework plan §3).
//
// This is a manual, opt-in helper: it is NOT wired into any automatic flow and
// must be invoked explicitly. It is non-destructive in spirit — the Family
// section is RELOCATED (removed from identity.md, appended to personal.md), never
// dropped. If identity.md has no `## Family` section, it returns nil (no-op).
//
// The `path` argument selects which root to operate on; pass the store Root (or a
// workspace memory dir). Both files are read/written within that directory.
func (s *Store) MigratePersonal(path string) error {
	// MAJOR 7: resolve/cache the vault identity/recipient BEFORE the lock —
	// see Store.PrewarmCrypto's doc comment for why this must never happen
	// while holding LockVault.
	s.PrewarmCrypto()

	unlock, lockErr := LockVault(s.Root)
	if lockErr != nil {
		return lockErr
	}
	defer unlock()

	identityPath := filepath.Join(path, "identity.md")
	identityRaw, identityEncrypted, err := s.readVaultFile(identityPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // nothing to migrate
		}
		return fmt.Errorf("read identity.md: %w", err)
	}

	section, remaining, found := extractSection(string(identityRaw), "## Family")
	if !found {
		return nil // no Family section — no-op
	}

	personalPath := filepath.Join(path, "personal.md")
	personalEncrypted := s.shouldStayEncrypted(personalPath)
	var personalBuf strings.Builder
	if existing, _, err := s.readVaultFile(personalPath); err == nil {
		personalBuf.Write(existing)
		if !strings.HasSuffix(personalBuf.String(), "\n") {
			personalBuf.WriteString("\n")
		}
		personalBuf.WriteString("\n")
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("read personal.md: %w", err)
	}
	personalBuf.WriteString(strings.TrimRight(section, "\n"))
	personalBuf.WriteString("\n")

	if err := s.writeVaultFile(personalPath, []byte(personalBuf.String()), 0644, personalEncrypted); err != nil {
		return fmt.Errorf("write personal.md: %w", err)
	}
	if err := s.writeVaultFile(identityPath, []byte(remaining), 0644, identityEncrypted); err != nil {
		return fmt.Errorf("write identity.md: %w", err)
	}
	return nil
}

// extractSection splits a markdown document at the given `##`-level heading,
// returning the heading's block (heading + body up to the next `## ` heading or
// EOF), the document with that block removed, and whether the heading was found.
func extractSection(doc, heading string) (section, remaining string, found bool) {
	lines := strings.Split(doc, "\n")
	start := -1
	for i, l := range lines {
		if strings.TrimSpace(l) == heading {
			start = i
			break
		}
	}
	if start == -1 {
		return "", doc, false
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "## ") {
			end = i
			break
		}
	}
	section = strings.Join(lines[start:end], "\n")
	kept := append([]string{}, lines[:start]...)
	kept = append(kept, lines[end:]...)
	remaining = strings.TrimRight(strings.Join(kept, "\n"), "\n") + "\n"
	return section, remaining, true
}

// resolvePath validates a filename stays within the global vault root, allowing
// relative subpaths but rejecting absolute paths, ".." escapes, and symlink
// escapes. Delegates to safepath so the boundary logic is shared with the
// workspace branches and the pending package.
func (s *Store) resolvePath(filename string) (string, error) {
	return safepath.ResolveSafe(s.Root, filename)
}
