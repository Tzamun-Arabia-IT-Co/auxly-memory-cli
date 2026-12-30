package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"time"

	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/audit"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/git"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/memory"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/pending"
	"github.com/spf13/cobra"
)

var (
	approveForce bool
	approveKeep  string
	approveAll   bool
	approveAgent string
	approveFile  string
)

var approveCmd = &cobra.Command{
	Use:   "approve [pending_file]",
	Short: "Approve pending changes (one by name, or in bulk with --all/--agent/--file)",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runApprove,
}

func init() {
	approveCmd.Flags().BoolVar(&approveForce, "force", false, "apply even if the target file changed since the pending was created (conflict)")
	approveCmd.Flags().StringVar(&approveKeep, "keep", "", "resolve a conflict: first, second, or both (single entry only)")
	approveCmd.Flags().BoolVar(&approveAll, "all", false, "approve every pending change")
	approveCmd.Flags().StringVar(&approveAgent, "agent", "", "approve all pending changes queued by this agent/provider")
	approveCmd.Flags().StringVar(&approveFile, "file", "", "approve all pending changes targeting this memory file")
	rootCmd.AddCommand(approveCmd)
}

func formatConflictView(name, target string, info pending.Info, c *pending.Conflict) string {
	var b strings.Builder
	displayName := pending.DisplayText(name)
	fmt.Fprintf(&b, "⚠ Two agents changed the same fact in %s\n\n", pending.DisplayText(target))
	if len(c.First) == 0 {
		b.WriteString("1. In the note now   changed outside Auxly or by an unknown edit\n")
	} else {
		firstAgent := c.FirstAgent
		if firstAgent == "" {
			firstAgent = "unknown"
		}
		firstMeta := pending.DisplayText(firstAgent)
		if !c.FirstAt.IsZero() {
			firstMeta += ", " + c.FirstAt.Local().Format("2 Jan 15:04")
		}
		fmt.Fprintf(&b, "1. In the note now   %s\n", firstMeta)
		for _, l := range c.First {
			fmt.Fprintf(&b, "   %s\n", pending.DisplayText(l))
		}
	}

	secondAgent := c.SecondAgent
	if secondAgent == "" {
		secondAgent = info.Agent
	}
	if secondAgent == "" {
		secondAgent = "unknown"
	}
	secondMeta := pending.DisplayText(secondAgent)
	if !info.Created.IsZero() {
		secondMeta += ", " + info.Created.Local().Format("2 Jan 15:04")
	}
	fmt.Fprintf(&b, "2. Waiting           %s\n", secondMeta)
	for _, l := range c.Second {
		fmt.Fprintf(&b, "   %s\n", pending.DisplayText(l))
	}
	for _, l := range c.Old {
		fmt.Fprintf(&b, "   replaces: %s\n", pending.DisplayText(l))
	}

	fmt.Fprintf(&b, "\nKeep one:   auxly approve %s --keep first\n", displayName)
	fmt.Fprintf(&b, "            auxly approve %s --keep second\n", displayName)
	fmt.Fprintf(&b, "Keep both:  auxly approve %s --keep both\n", displayName)
	return b.String()
}

// normTarget canonicalizes a pending target path for filter comparison.
func normTarget(t string) string {
	return path.Clean(strings.ReplaceAll(strings.TrimSpace(t), "\\", "/"))
}

// selectPending resolves the bulk flags to a set of pending names. Used by both
// approve and reject so the filters can never drift apart.
func selectPending(mgr *pending.Manager, all bool, agent, file string) ([]string, error) {
	entries, err := mgr.List()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		info, ierr := mgr.Info(e.Name)
		if ierr != nil {
			continue
		}
		// "--agent claude-code" also matches auto-captured entries from that
		// agent ("capture:claude-code") — one flag covers one agent's queue.
		if agent != "" && info.Agent != agent && info.Agent != "capture:"+agent {
			continue
		}
		// Normalize both sides: writers store the target verbatim, so
		// "identity.md" and "./identity.md" are the same file spelled two ways.
		if file != "" && normTarget(info.Target) != normTarget(file) {
			continue
		}
		_ = all // --all is just "no extra filter"
		names = append(names, e.Name)
	}
	return names, nil
}

func parseKeepFlag(val string) (pending.Keep, error) {
	switch pending.Keep(strings.ToLower(strings.TrimSpace(val))) {
	case pending.KeepFirst:
		return pending.KeepFirst, nil
	case pending.KeepSecond:
		return pending.KeepSecond, nil
	case pending.KeepBoth:
		return pending.KeepBoth, nil
	default:
		return "", fmt.Errorf("invalid --keep value %q: must be first, second, or both", val)
	}
}

func runApprove(cmd *cobra.Command, args []string) error {
	memPath := getMemoryPath()
	mgr := pending.NewManager(memPath)

	bulk := approveAll || approveAgent != "" || approveFile != ""
	if bulk == (len(args) == 1) {
		return fmt.Errorf("pass exactly one of: a pending name, or --all/--agent/--file")
	}
	// A conflicted entry means newer edits would be silently dropped — that
	// always needs eyes on the specific diff. Force and --keep are single-entry only.
	if bulk && approveForce {
		return fmt.Errorf("--force cannot be combined with bulk flags — review the conflicted entry and `auxly approve --force <name>` it individually")
	}
	if bulk && approveKeep != "" {
		return fmt.Errorf("--keep cannot be combined with bulk flags — review the conflicted entry and `auxly approve <name> --keep first|second|both` individually")
	}
	var keepChoice pending.Keep
	if approveKeep != "" {
		var err error
		if keepChoice, err = parseKeepFlag(approveKeep); err != nil {
			return err
		}
		if approveForce {
			return fmt.Errorf("--force cannot be combined with --keep")
		}
	}

	var names []string
	if bulk {
		var err error
		if names, err = selectPending(mgr, approveAll, approveAgent, approveFile); err != nil {
			return err
		}
		if len(names) == 0 {
			fmt.Println("Nothing pending matches.")
			return nil
		}
	} else {
		names = args[:1]
	}

	logger, lerr := audit.NewLogger(memPath)
	if lerr == nil {
		defer logger.Close()
	}

	if !bulk {
		name := names[0]
		info, infoErr := mgr.Info(name)
		conflict, cErr := mgr.Conflict(name)
		if cErr != nil {
			return cErr
		}
		if keepChoice != "" && conflict == nil {
			return fmt.Errorf("%s has no conflict — --keep only applies to conflicted entries", name)
		}
		if conflict != nil {
			if keepChoice == "" && approveForce {
				if infoErr == nil && pending.IsDeletionOnly(info.Diff) {
					if err := mgr.ForceApproveThen(name, func(appliedDiff string) {
						if lerr == nil {
							logger.Log("human", "user", "approve", name, "", "Approved pending change", "auto")
							info.Diff = appliedDiff
							pending.LogDecision(logger, info, "pending_approve", "human approved")
						}
					}); err != nil {
						return err
					}
					fmt.Printf("✅ Approved and applied: %s\n", pending.DisplayText(name))
					afterApproveGit(memPath, 1)
					return nil
				}
				keepChoice = pending.KeepBoth
			}
			if keepChoice == "" {
				fmt.Print(formatConflictView(name, info.Target, info, conflict))
				return fmt.Errorf("conflict waiting for your choice")
			}
			if err := mgr.ResolveThen(name, keepChoice, func(appliedDiff string) {
				if lerr != nil {
					return
				}
				if keepChoice == pending.KeepFirst {
					logger.Log("human", "user", "reject", name, "", "Resolved conflict: kept first", "auto")
					if infoErr == nil {
						pending.LogDecision(logger, info, "pending_reject", "human rejected")
					}
					return
				}
				logger.Log("human", "user", "approve", name, "", "Resolved conflict: kept "+string(keepChoice), "auto")
				if infoErr == nil {
					info.Diff = appliedDiff
					pending.LogDecision(logger, info, "pending_approve", "human approved")
				}
			}); err != nil {
				return err
			}
			if keepChoice == pending.KeepFirst {
				fmt.Printf("✓ Kept first version; dropped %s\n", pending.DisplayText(name))
				return nil
			}
			fmt.Printf("✅ Resolved (%s) and applied: %s\n", keepChoice, pending.DisplayText(name))
			afterApproveGit(memPath, 1)
			return nil
		}

		// Non-conflicted single entry: show diff before applying.
		if content, err := mgr.ViewDiff(name); err == nil {
			fmt.Printf("📄 Approving: %s\n\n%s\n\n", pending.DisplayText(name), pending.DisplayText(content))
		} else {
			return err
		}
	}

	applied, conflicted := 0, 0
	var firstErr error
	for _, name := range names {
		info, infoErr := mgr.Info(name)
		logApproved := func(appliedDiff string) {
			if lerr == nil {
				logger.Log("human", "user", "approve", name, "", "Approved pending change", "auto")
				if infoErr == nil {
					info.Diff = appliedDiff
					pending.LogDecision(logger, info, "pending_approve", "human approved")
				}
			}
		}
		applyErr := mgr.ApproveThen(name, logApproved)
		if approveForce && errors.Is(applyErr, pending.ErrConflict) {
			applyErr = mgr.ForceApproveThen(name, logApproved)
		}
		switch {
		case errors.Is(applyErr, pending.ErrConflict):
			// Bulk never force-applies conflicts implicitly — a conflicted entry
			// needs eyes, so it is skipped and named.
			conflicted++
			fmt.Printf("⚠ skipped (conflict): %s — review it alone with `auxly approve %s`\n", pending.DisplayText(name), pending.DisplayText(name))
		case applyErr != nil:
			if firstErr == nil {
				firstErr = applyErr
			}
			fmt.Printf("❌ %s: %v\n", pending.DisplayText(name), pending.DisplayText(applyErr.Error()))
		default:
			applied++
			fmt.Printf("✅ Approved and applied: %s\n", pending.DisplayText(name))
		}
	}

	if applied > 0 {
		afterApproveGit(memPath, applied)
	}
	if bulk {
		fmt.Printf("\n%d applied · %d conflict(s) skipped\n", applied, conflicted)
	}
	return firstErr
}

func afterApproveGit(memPath string, applied int) {
	// Auto-commit / auto-backup if configured
	gitCfg, _ := git.LoadConfig(memPath)
	if gitCfg != nil && (gitCfg.AutoCommit || gitCfg.AutoPush) {
		// git stages the whole vault dir — refresh the lazily-compiled rollup
		// first so the commit never snapshots a stale unified_memory.md.
		memory.NewStore(memPath).EnsureUnified()
	}
	if gitCfg != nil && gitCfg.AutoCommit {
		if err := git.AutoCommit(memPath, fmt.Sprintf("%d pending change(s)", applied), "Approved pending changes"); err != nil && !strings.Contains(err.Error(), "temporary decrypt") {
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
}
