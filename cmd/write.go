package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/audit"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/git"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/memory"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/pending"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/trust"
	"github.com/spf13/cobra"
)

var (
	writeAgent    string
	writeProvider string
	writeFile     string
	writeDiff     string
	writeReason   string
)

var writeCmd = &cobra.Command{
	Use:   "write",
	Short: "Write a change to memory (respects trust levels)",
	Long: `Write a change to memory. Based on the provider's trust level:
  - auto: writes directly to memory/
  - require_approval: writes to memory/.pending/
  - read_only: rejected`,
	RunE: runWrite,
}

func init() {
	writeCmd.Flags().StringVar(&writeAgent, "agent", "", "Agent ID (required)")
	writeCmd.Flags().StringVar(&writeProvider, "provider", "", "Provider name (required)")
	writeCmd.Flags().StringVar(&writeFile, "file", "", "Target file path relative to memory/ (required)")
	writeCmd.Flags().StringVar(&writeDiff, "diff", "", "Unified diff or content snippet (required)")
	writeCmd.Flags().StringVar(&writeReason, "reason", "", "Reason for the change (required)")
	writeCmd.MarkFlagRequired("agent")
	writeCmd.MarkFlagRequired("provider")
	writeCmd.MarkFlagRequired("file")
	writeCmd.MarkFlagRequired("diff")
	writeCmd.MarkFlagRequired("reason")
	rootCmd.AddCommand(writeCmd)
}

func runWrite(cmd *cobra.Command, args []string) error {
	memPath := getMemoryPath()

	// Load trust config
	trustCfg, err := trust.Load(memPath)
	if err != nil {
		return fmt.Errorf("failed to load trust config: %w", err)
	}

	level := trustCfg.GetTrustLevel(writeProvider)

	// Check if read-only
	if level == trust.LevelReadOnly {
		fmt.Printf("❌ Provider '%s' is read_only. Write rejected.\n", writeProvider)
		return nil
	}

	if err := pending.ValidTargetFile(writeFile); err != nil {
		return err
	}

	// Initialize audit logger
	logger, err := audit.NewLogger(memPath)
	if err != nil {
		return fmt.Errorf("failed to init audit: %w", err)
	}
	defer logger.Close()

	if level == trust.LevelRequireApproval {
		// Write to .pending/
		mgr := pending.NewManager(memPath)
		pendingName, err := mgr.WriteFrom(writeFile, writeDiff, writeProvider)
		if err != nil {
			return fmt.Errorf("failed to write pending: %w", err)
		}

		// Log audit entry
		logger.Log(writeAgent, writeProvider, "write", writeFile, writeDiff, writeReason, level)

		fmt.Printf("⏳ Change queued for approval: .pending/%s\n", pending.DisplayText(pendingName))
		fmt.Println("   Run 'auxly approve' to accept or 'auxly reject' to discard.")
		return nil
	}

	// Auto trust: write directly
	cleanedRel := filepath.Clean(writeFile)
	if filepath.IsAbs(cleanedRel) || strings.HasPrefix(cleanedRel, "..") {
		return fmt.Errorf("access denied: path traversal attempt for '%s'", writeFile)
	}
	targetPath := filepath.Join(memPath, cleanedRel)

	// Double check boundaries
	relBoundary, err := filepath.Rel(memPath, targetPath)
	if err != nil || strings.HasPrefix(relBoundary, "..") {
		return fmt.Errorf("access denied: path escapes memory boundary")
	}

	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create directory: %w", err)
	}

	// MAJOR 7: resolve/cache the vault identity/recipient BEFORE the lock —
	// resolution can exec `security` on macOS (10s), and doing that while
	// holding the vault lock would starve every other writer. No-op if the
	// vault has nothing encrypted.
	store := memory.NewStore(memPath)
	store.PrewarmCrypto()

	// Read→merge→write under the vault lock (concurrent auto-trust agents must
	// serialize) with an atomic write — same guarantees as the approve path.
	unlock, err := memory.LockVault(memPath)
	if err != nil {
		return err
	}
	// Vault-aware read/write: an encrypted target must be decrypted before
	// ApplyDiff (its ciphertext can't be diffed as text) and re-encrypted on
	// write. Any read error other than "doesn't exist yet" fails closed.
	var existing string
	var targetEncrypted bool
	if data, encrypted, rerr := store.ReadVaultFile(targetPath); rerr == nil {
		existing = string(data)
		targetEncrypted = encrypted
	} else if !os.IsNotExist(rerr) {
		unlock()
		return fmt.Errorf("read %s: %w", writeFile, rerr)
	}

	// No session cursor on the CLI: check rule (a) against writes to this file
	// in the last 24 hours by a different agent id.
	if writes, werr := logger.WritesAfter(writeFile, 0, 200); werr == nil && len(writes) > 0 {
		cutoff := time.Now().UTC().Add(-24 * time.Hour)
		var newer []audit.Entry
		for _, e := range writes {
			if e.AgentID == writeAgent {
				continue
			}
			ts, terr := time.Parse(time.RFC3339, e.Timestamp)
			if terr == nil && ts.After(cutoff) {
				newer = append(newer, e)
			}
		}
		if conflict := pending.DetectStaleReplaceOnly(existing, writeDiff, newer); conflict != nil {
			unlock()
			conflict.SecondAgent = writeAgent
			mgr := pending.NewManager(memPath)
			pendingName, qerr := mgr.WriteConflict(writeFile, writeDiff, writeProvider, *conflict)
			if qerr != nil {
				return fmt.Errorf("failed to queue conflict: %w", qerr)
			}
			logger.Log(writeAgent, writeProvider, "write", writeFile, writeDiff, writeReason, trust.LevelRequireApproval)
			firstAgent := conflict.FirstAgent
			if firstAgent == "" {
				firstAgent = "another agent"
			}
			fmt.Printf("⚠ Not saved: %s changed the same fact in %s after you last read it.\n", pending.DisplayText(firstAgent), pending.DisplayText(writeFile))
			if len(conflict.First) > 0 {
				fmt.Println("Current version:")
				for _, l := range conflict.First {
					fmt.Printf("  %s\n", pending.DisplayText(l))
				}
			}
			fmt.Printf("Both versions are waiting for the user: auxly approve %s. Do not send this edit again; read %s again before other changes to it.\n", pending.DisplayText(pendingName), pending.DisplayText(writeFile))
			return nil
		}
	}

	content := pending.ApplyDiff(existing, writeDiff)

	// Update "Last Updated" field
	content = updateLastUpdated(content)

	if err := store.WriteVaultFile(targetPath, []byte(content), 0644, targetEncrypted); err != nil {
		unlock()
		return fmt.Errorf("failed to write file: %w", err)
	}
	// Log BEFORE releasing the lock so the next writer sees this edit.
	logger.Log(writeAgent, writeProvider, "write", writeFile, writeDiff, writeReason, level)
	unlock()

	// Auto-commit / auto-backup if configured
	gitCfg, _ := git.LoadConfig(memPath)
	if gitCfg != nil && (gitCfg.AutoCommit || gitCfg.AutoPush) {
		// git stages the whole vault dir — refresh the lazily-compiled rollup
		// first so the commit never snapshots a stale unified_memory.md.
		memory.NewStore(memPath).EnsureUnified()
	}
	if gitCfg != nil && gitCfg.AutoCommit {
		if err := git.AutoCommit(memPath, writeFile, writeReason); err != nil && !strings.Contains(err.Error(), "temporary decrypt") {
			fmt.Fprintf(os.Stderr, "⚠ auxly: auto-commit failed: %s\n", oneLineGitErr(err))
		}
	}
	if gitCfg != nil && gitCfg.AutoPush {
		bctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		if _, berr := git.BackupNow(bctx, memPath); berr != nil {
			fmt.Fprintf(os.Stderr, "⚠ auxly: auto-backup failed: %s\n", oneLineGitErr(berr))
		}
		cancel()
	}

	fmt.Printf("✅ Written to %s\n", writeFile)
	return nil
}

func updateLastUpdated(content string) string {
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "(Autofilled by auxly-cli)") || strings.HasPrefix(line, "## Last Updated") {
			if strings.HasPrefix(line, "## Last Updated") && i+1 < len(lines) {
				lines[i+1] = time.Now().UTC().Format(time.RFC3339)
			}
		}
	}
	return strings.Join(lines, "\n")
}
