package cmd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/audit"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/detect"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/memory"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/pending"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/trust"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/update"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/vaultcrypt"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/tui"
	"github.com/spf13/cobra"
)

var doctorCmd = &cobra.Command{
	Use:   "doctor",
	Short: "One-screen health check of your Auxly install",
	// Diagnostic: always exits 0 — problems are named in the output, and a
	// broken setup shouldn't ALSO fail the very command that explains it.
	RunE: func(cmd *cobra.Command, args []string) error {
		fmt.Print(doctorReport(getMemoryPath(), true))
		return nil
	},
}

func init() {
	rootCmd.AddCommand(doctorCmd)
}

// doctorReport builds the full health report for the given memory root.
// probeLinks additionally runs the live memory-link selftest per remote profile
// (real SSH, 10s cap each) — callers that must stay offline (tests) pass false.
func doctorReport(memPath string, probeLinks bool) string {
	var b strings.Builder
	line := func(mark, text, hint string) {
		b.WriteString("   " + mark + " " + text + "\n")
		if hint != "" {
			b.WriteString("       ↳ " + hint + "\n")
		}
	}

	b.WriteString("🩺 Auxly doctor\n")

	// 1. Initialization
	initialized := tui.IsInitialized(memPath)
	if initialized {
		line("✓", "memory initialized", "")
	} else {
		line("✗", "memory NOT initialized", "run `auxly init` — creates the vault and wires your agents")
	}

	// 2. Vault
	store := memory.NewStore(memPath)
	files, err := store.List()
	if err != nil || len(files) == 0 {
		line("✗", fmt.Sprintf("vault empty or unreadable at %s", memPath), "run `auxly init` (or check --path)")
	} else {
		var total int64
		var newest time.Time
		for _, f := range files {
			total += f.Size
			if f.ModTime.After(newest) {
				newest = f.ModTime
			}
		}
		line("✓", fmt.Sprintf("vault: %s — %d files, %.1f KB, last write %s",
			memPath, len(files), float64(total)/1024, newest.Format("2006-01-02 15:04")), "")

		// 3. Pending approvals
		if pendings, perr := pending.NewManager(memPath).List(); perr != nil {
			line("✗", fmt.Sprintf("pending queue unreadable: %v", perr), "check permissions on "+filepath.Join(memPath, ".pending"))
		} else if n := len(pendings); n > 0 {
			line("⚠", fmt.Sprintf("%d pending approval(s) waiting", n), "review with `auxly pending`, then `auxly approve <name>` (or --all)")
		} else {
			line("✓", "no pending approvals", "")
		}

		// 4. Semantic index freshness. The DB runs in WAL mode, so recent writes
		// live in the -wal sidecar until a checkpoint — freshness must consider
		// the newest of db/-wal/-shm, not just the main file.
		idxBase := filepath.Join(memPath, ".index", "embeddings.db")
		var idxNewest time.Time
		idxExists := false
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if st, ierr := os.Stat(idxBase + suffix); ierr == nil {
				idxExists = true
				if st.ModTime().After(idxNewest) {
					idxNewest = st.ModTime()
				}
			}
		}
		switch {
		case !idxExists:
			line("⚠", "semantic index not built — recall falls back to substring search", "run any recall once (agents build it), or `auxly index rebuild`")
		case newest.After(idxNewest):
			line("⚠", "semantic index stale (vault changed since last index)", "next recall refreshes it automatically")
		default:
			line("✓", "semantic index fresh", "")
		}

		// 4b. Vault encryption-at-rest: how many files are encrypted, and
		// whether the key needed to read them is reachable right now.
		if encFiles, eerr := encryptedFileNames(store); eerr == nil {
			_, keyErr := vaultcrypt.NewKeystore(filepath.Dir(memPath)).Source()
			switch {
			case len(encFiles) == 0:
				line("✓", "vault encryption: no encrypted files", "")
			case keyErr == nil:
				line("✓", fmt.Sprintf("vault encryption: %d file(s) encrypted, key reachable", len(encFiles)), "")
			case errors.Is(keyErr, vaultcrypt.ErrKeychainUnavailable):
				line("✗", fmt.Sprintf("vault encryption: %d file(s) encrypted, keychain unavailable (locked?)", len(encFiles)), "unlock the keychain, or set AUXLY_VAULT_KEY")
			default:
				line("✗", fmt.Sprintf("vault encryption: %d file(s) encrypted, NO KEY reachable", len(encFiles)), "run `auxly encrypt status`")
			}
		}

		// 4c. MINOR 13: a workspace shadow copy is ALWAYS plaintext (v1 limit —
		// see cryptio.go), so a workspace override of a global file that is
		// encrypted at rest is a silent plaintext bypass: Store.List/View
		// serve the workspace copy transparently, and an agent working in
		// that repo never touches the key at all.
		if shadows := encryptedWorkspaceShadows(store); len(shadows) > 0 {
			line("⚠", fmt.Sprintf("workspace override(s) shadow %d encrypted file(s) in plaintext: %s", len(shadows), strings.Join(shadows, ", ")), "an agent in this workspace reads/writes plaintext, bypassing encryption — remove the workspace copy or encrypt it too")
		}

		// 4d. Crash-recovery heal: organize's "decrypt temporarily" CLI-agent
		// path (Store.TempDecryptForOrganize) writes a sentinel before
		// decrypting anything, so a kill -9 mid-run can't leave a vault file
		// silently plaintext forever. doctor REPAIRS on every run rather than
		// just reporting — the sentinel exists precisely so healing doesn't
		// depend on the user remembering it does.
		// MINOR 6: ReencryptPending serializes its sentinel bookkeeping under
		// LockVault, so this can't race/clobber a LIVE TempDecryptForOrganize
		// or its restore() running concurrently — see the doc comment on
		// Store.ReencryptPending.
		if healed, herr := store.ReencryptPending(); herr != nil {
			line("✗", fmt.Sprintf("interrupted organize re-encrypt failed: %v", herr), "run `auxly encrypt file <name>` on the affected file(s) manually")
		} else if len(healed) > 0 {
			line("⚠", fmt.Sprintf("healed %d file(s) left plaintext by an interrupted organize: %s", len(healed), strings.Join(healed, ", ")), "")
		} else {
			line("✓", "no interrupted organize to heal", "")
		}

		// 4e. Vault hygiene: root files outside every governed surface — not
		// taxonomy, not projects/, not seeded setup files. Consolidate can
		// never see them, so they linger (and duplicate facts) forever. Pure
		// detection: the sweep command owns any action.
		if mdOrphans, otherOrphans, oerr := store.OrphanRootFiles(); oerr == nil && len(mdOrphans)+len(otherOrphans) > 0 {
			names := append(append([]string(nil), mdOrphans...), otherOrphans...)
			line("⚠", fmt.Sprintf("%d orphan file(s) in vault root invisible to organize: %s", len(names), strings.Join(names, ", ")), "re-file them with `auxly organize --sweep` (reviewed as pending changes); non-memory files, remove manually")
		} else if oerr == nil {
			line("✓", "no orphan files in vault root", "")
		}
	}

	// 4f. Last capture failure: hooks discard stderr, so a failed extraction
	// leaves only this breadcrumb. Point at the model knobs — the usual cause
	// is a resolved default model that isn't installed on the server.
	if data, rerr := os.ReadFile(captureErrorPath(memPath)); rerr == nil {
		line("⚠", "last capture failed: "+strings.TrimSpace(string(data)), "check the capture model: set AUXLY_LLM_MODEL or OLLAMA_HOST")
	}

	// 5. Agents + MCP wiring
	home, _ := os.UserHomeDir()
	agents := detect.InstalledAgents()
	if len(agents) == 0 {
		line("⚠", "no AI agents detected", "install Claude Code / Cursor / Codex / Gemini CLI, then `auxly setup`")
	} else {
		wired := mcpWiredProviders(home)
		for _, a := range agents {
			switch {
			// Shell-only first: no MCP config of its own — a sibling agent sharing
			// the provider must never make it read as "wired".
			case a.Connection == "Shell":
				line("✓", fmt.Sprintf("%s — shell integration (no MCP config)", a.Name), "")
			case a.Provider == "perplexity":
				line("⚠", fmt.Sprintf("%s — manual wiring (Connectors UI)", a.Name), "`auxly setup` prints the exact connector command")
			case providerWired(wired, a.Provider):
				line("✓", fmt.Sprintf("%s — MCP wired", a.Name), "")
			default:
				line("✗", fmt.Sprintf("%s — NOT wired to Auxly", a.Name), "run `auxly setup`")
			}
		}
	}

	// 6. Trust levels
	if cfg, terr := trust.Load(memPath); terr != nil {
		line("✗", fmt.Sprintf("trust config unreadable: %v", terr), "check "+filepath.Join(memPath, "trust.yaml"))
	} else {
		if len(cfg.Providers) == 0 {
			line("✓", fmt.Sprintf("trust: default %q for all agents", cfg.Default), "")
		} else {
			parts := make([]string, 0, len(cfg.Providers))
			for p, pc := range cfg.Providers {
				parts = append(parts, p+"="+pc.TrustLevel)
			}
			sort.Strings(parts) // map order is random — keep the report deterministic
			line("✓", fmt.Sprintf("trust: default %q · %s", cfg.Default, strings.Join(parts, " · ")), "")
		}
		if _, ok := trust.ValidLevel(cfg.Default); !ok {
			line("⚠", fmt.Sprintf("trust: default level %q is missing or invalid — treated as require_approval (valid: auto, require_approval, read_only)", cfg.Default), "")
		}
		provNames := make([]string, 0, len(cfg.Providers))
		for p := range cfg.Providers {
			provNames = append(provNames, p)
		}
		sort.Strings(provNames)
		for _, p := range provNames {
			raw := cfg.Providers[p].TrustLevel
			if _, ok := trust.ValidLevel(raw); !ok {
				line("⚠", fmt.Sprintf("trust: provider %q level %q is missing or invalid — treated as require_approval (valid: auto, require_approval, read_only)", p, raw), "")
			}
		}
	}

	// 6b. Trust tuning suggestions — SUGGESTIONS ONLY, never applied here or
	// anywhere automatically (trust is a security boundary; a human judges the
	// evidence via `auxly trust suggest`). Offline-safe: ApprovalStats on an
	// empty/missing audit.db just returns no rows, and a nil logger is skipped.
	if cfg, terr := trust.Load(memPath); terr == nil {
		if logger, lerr := audit.NewLogger(memPath); lerr == nil {
			stats, _ := logger.ApprovalStats(90)
			logger.Close()
			if suggestions := trust.SuggestChanges(cfg, stats); len(suggestions) > 0 {
				s := suggestions[0]
				verb := "demote"
				if s.Suggested == trust.LevelAuto {
					verb = "promote"
				}
				line("⚠", fmt.Sprintf("trust: %d tuning suggestion(s) — e.g. %s %s to %s (%s)",
					len(suggestions), verb, s.Provider, s.Suggested, s.Evidence), "see `auxly trust suggest`")
			}
		}
	}

	// 7. Remote memory links — only when this box reads another machine's
	// vault. The selftest execs the exact launcher the agents use and does a
	// real read (10s cap each), so a green line here means the link truly works.
	if remotes, rerr := loadRemotes(); probeLinks && rerr == nil && len(remotes.Remotes) > 0 {
		exe, eerr := os.Executable()
		for _, r := range remotes.Remotes {
			if eerr != nil {
				break
			}
			out, serr := exec.Command(exe, "connect-mcp", r.Name, "--selftest").Output()
			verdict := strings.TrimSpace(firstLine(string(out)))
			switch {
			case serr == nil && strings.HasPrefix(verdict, "OK"):
				line("✓", fmt.Sprintf("memory link %q: %s", r.Name, verdict), "")
			case serr == nil && strings.HasPrefix(verdict, "SLOW"):
				line("⚠", fmt.Sprintf("memory link %q: %s", r.Name, verdict), "link works but is slow — check the tunnel/relay latency")
			default:
				if verdict == "" {
					verdict = "probe failed"
				}
				line("✗", fmt.Sprintf("memory link %q: %s", r.Name, verdict), "re-wire from the host (`auxly host reconnect`) or here via `auxly connect auto`")
			}
		}
	}

	// 8. Host keep-alive — only when this machine serves its memory to remote
	// boxes. An unloaded service means every remote tunnel is down (the July
	// 2026 incident); selfHealKeepAlive repairs it on the next long-lived launch.
	if relays, ok, herr := loadHostConfigs(); herr == nil && ok && len(relays) > 0 {
		if loaded, detail := keepAliveStatus(); loaded {
			line("✓", fmt.Sprintf("host keep-alive: %s · %d relay(s)", detail, len(relays)), "")
		} else {
			line("⚠", "host keep-alive service NOT loaded — remote boxes cannot reach this memory", "run `auxly host up` (any auxly TUI/MCP start also self-heals it)")
		}
		// Topology hygiene (config analysis only — no network). Auto-repair owns
		// wiring; topology stays human-owned, so these are prompts, not actions.
		for _, w := range hostTopologyWarnings(relays) {
			line("⚠", w, "review with `auxly host clients` / `auxly host forget <name>`")
		}
	}

	// 8. Version. Cached() is network-free and returns ("", false) when no
	// check has ever run — that's "unknown", not "up to date".
	latest, newer := update.Cached()
	switch {
	case newer:
		line("⚠", fmt.Sprintf("auxly %s — %s is available", update.Current, latest), "run `auxly update`")
	case latest == "":
		line("⚠", "auxly "+update.Current+" — update status unknown (no check has run yet)", "run `auxly update` to check")
	default:
		line("✓", "auxly "+update.Current+" — up to date", "")
	}

	return b.String()
}

// encryptedWorkspaceShadows returns the names of GLOBAL vault files that are
// encrypted at rest but currently shadowed by a plaintext workspace override
// (MINOR 13). Reads the global root directly (not store.List(), which merges
// workspace-over-global and would report the workspace's plaintext copy).
func encryptedWorkspaceShadows(store *memory.Store) []string {
	if store.WorkspaceRoot == "" {
		return nil
	}
	entries, err := os.ReadDir(store.Root)
	if err != nil {
		return nil
	}
	var shadowed []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join(store.Root, e.Name()))
		if rerr != nil || !vaultcrypt.IsEncrypted(raw) {
			continue
		}
		if _, serr := os.Stat(filepath.Join(store.WorkspaceRoot, e.Name())); serr == nil {
			shadowed = append(shadowed, e.Name())
		}
	}
	return shadowed
}
