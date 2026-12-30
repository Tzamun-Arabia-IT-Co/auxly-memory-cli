package memory

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/vaultcrypt"
)

// TestLockVaultSerializesGoroutines: N goroutines doing read-modify-write on one
// file under LockVault must lose no increments.
func TestLockVaultSerializesGoroutines(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "counter.md")
	os.WriteFile(path, []byte("0"), 0644)

	const n = 25
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock, err := LockVault(root)
			if err != nil {
				t.Error(err)
				return
			}
			defer unlock()
			data, _ := os.ReadFile(path)
			v, _ := strconv.Atoi(string(data))
			if err := AtomicWriteFile(path, []byte(strconv.Itoa(v+1)), 0644); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()

	data, _ := os.ReadFile(path)
	if string(data) != strconv.Itoa(n) {
		t.Fatalf("lost increments: got %s, want %d", data, n)
	}
}

// TestLockVaultStaleTakeover: a lock file left by a crashed process (old mtime)
// must not block writers forever.
func TestLockVaultStaleTakeover(t *testing.T) {
	root := t.TempDir()
	lockPath := filepath.Join(root, lockFileName)
	os.WriteFile(lockPath, []byte("99999 crashed\n"), 0600)
	old := time.Now().Add(-2 * lockStaleAfter)
	os.Chtimes(lockPath, old, old)

	start := time.Now()
	unlock, err := LockVault(root)
	if err != nil {
		t.Fatalf("stale lock not taken over: %v", err)
	}
	unlock()
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("takeover too slow: %v", elapsed)
	}
}

// TestLockVaultBlocksOtherProcess: while THIS process holds the vault lock, a
// second process must wait; its write lands only after release. Re-execs the
// test binary as the second process (helper below).
func TestLockVaultBlocksOtherProcess(t *testing.T) {
	if os.Getenv("AUXLY_TEST_LOCK_HELPER") != "" {
		t.Skip()
	}
	root := t.TempDir()
	logPath := filepath.Join(root, "order.log")

	unlock, err := LockVault(root)
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run", "TestLockHelperProcess", "-test.v")
	cmd.Env = append(os.Environ(), "AUXLY_TEST_LOCK_HELPER=1", "AUXLY_TEST_LOCK_ROOT="+root)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	// Give the child time to start contending, then record our marker and release.
	time.Sleep(500 * time.Millisecond)
	f, _ := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	fmt.Fprintln(f, "parent-release")
	f.Close()
	unlock()

	if err := cmd.Wait(); err != nil {
		t.Fatalf("helper process failed: %v", err)
	}

	data, _ := os.ReadFile(logPath)
	want := "parent-release\nchild-acquired\n"
	if string(data) != want {
		t.Fatalf("lock did not serialize processes; log:\n%s", data)
	}
}

// TestLockHelperProcess is the re-exec target for the cross-process test — not a
// real test when run in the normal suite.
func TestLockHelperProcess(t *testing.T) {
	if os.Getenv("AUXLY_TEST_LOCK_HELPER") == "" {
		t.Skip("helper: only runs re-exec'd from TestLockVaultBlocksOtherProcess")
	}
	root := os.Getenv("AUXLY_TEST_LOCK_ROOT")
	unlock, err := LockVault(root)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	f, _ := os.OpenFile(filepath.Join(root, "order.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	fmt.Fprintln(f, "child-acquired")
	f.Close()
}

func TestStoreUpdateConcurrentTwoStores(t *testing.T) {
	root := t.TempDir()
	s1 := &Store{Root: root}
	s2 := &Store{Root: root}

	const perStore = 25
	var wg sync.WaitGroup
	for _, pair := range []struct {
		store *Store
		tag   string
	}{{s1, "s1"}, {s2, "s2"}} {
		for i := 0; i < perStore; i++ {
			wg.Add(1)
			line := fmt.Sprintf("- %s-%02d", pair.tag, i)
			st := pair.store
			go func() {
				defer wg.Done()
				err := st.Update("notes.md", "global", func(current string) (string, error) {
					return current + line + "\n", nil
				})
				if err != nil {
					t.Errorf("Update(%s): %v", line, err)
				}
			}()
		}
	}
	wg.Wait()

	data, err := os.ReadFile(filepath.Join(root, "notes.md"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, tag := range []string{"s1", "s2"} {
		for i := 0; i < perStore; i++ {
			want := fmt.Sprintf("- %s-%02d\n", tag, i)
			if !strings.Contains(got, want) {
				t.Fatalf("missing line %q in notes.md (%d bytes)", want, len(got))
			}
		}
	}
}

func TestStoreUpdateGlobalIgnoresWorkspaceOverride(t *testing.T) {
	root := t.TempDir()
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "prefs.md"), []byte("- global one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "prefs.md"), []byte("- workspace only\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := &Store{Root: root, WorkspaceRoot: ws}
	if err := s.Update("prefs.md", "global", func(current string) (string, error) {
		if current != "- global one\n" {
			return "", fmt.Errorf("expected global content, got %q", current)
		}
		return current + "- global two\n", nil
	}); err != nil {
		t.Fatal(err)
	}

	globalData, _ := os.ReadFile(filepath.Join(root, "prefs.md"))
	if string(globalData) != "- global one\n- global two\n" {
		t.Fatalf("global file = %q, want both global lines and no workspace leak", globalData)
	}
	wsData, _ := os.ReadFile(filepath.Join(ws, "prefs.md"))
	if string(wsData) != "- workspace only\n" {
		t.Fatalf("workspace file modified: %q", wsData)
	}
}

func TestStoreUpdateFnErrorWritesNothing(t *testing.T) {
	root := t.TempDir()
	s := &Store{Root: root}
	sentinel := errors.New("abort edit")

	target := filepath.Join(root, "existing.md")
	if err := os.WriteFile(target, []byte("- keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.Update("existing.md", "global", func(current string) (string, error) {
		return "- wiped\n", sentinel
	}); !errors.Is(err, sentinel) {
		t.Fatalf("want sentinel error, got %v", err)
	}
	if data, _ := os.ReadFile(target); string(data) != "- keep\n" {
		t.Fatalf("existing file changed despite fn error: %q", data)
	}

	if err := s.Update("missing.md", "global", func(current string) (string, error) {
		return "- new\n", sentinel
	}); !errors.Is(err, sentinel) {
		t.Fatalf("want sentinel error on missing file, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "missing.md")); !os.IsNotExist(err) {
		t.Fatalf("missing.md should not be created when fn returns an error")
	}
}

func TestStoreUpdateEncryptedKeyUnreachableWritesNothing(t *testing.T) {
	root := t.TempDir()
	seedID, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := vaultcrypt.Encrypt([]byte("- secret fact\n"), seedID.Recipient())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "secret.md")
	if err := os.WriteFile(target, ciphertext, 0o644); err != nil {
		t.Fatal(err)
	}

	wrongID, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AUXLY_VAULT_KEY", wrongID.String())

	s := &Store{Root: root}
	fnCalled := false
	err = s.Update("secret.md", "global", func(current string) (string, error) {
		fnCalled = true
		return current + "- new\n", nil
	})
	if err == nil {
		t.Fatal("expected error reading encrypted file with wrong key")
	}
	if fnCalled {
		t.Fatal("fn must not be called when read fails")
	}
	after, _ := os.ReadFile(target)
	if !bytes.Equal(after, ciphertext) {
		t.Fatal("encrypted file bytes changed despite read error")
	}
}

func TestStoreUpdateThenCallsSavedWhenUnchanged(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "prefs.md")
	orig := "- same fact\n"
	if err := os.WriteFile(target, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	// Backdate mtime so we can detect whether the file was rewritten.
	oldTime := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(target, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	s := &Store{Root: root}
	savedCalls := 0
	err := s.UpdateThen("prefs.md", "global", func(current string) (string, error) {
		return current, nil
	}, func() {
		savedCalls++
	})
	if err != nil {
		t.Fatalf("UpdateThen: %v", err)
	}
	if savedCalls != 1 {
		t.Fatalf("saved callback called %d times, want 1", savedCalls)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(oldTime) {
		t.Fatalf("file was rewritten even though content was unchanged: mtime %v != %v", info.ModTime(), oldTime)
	}
}
