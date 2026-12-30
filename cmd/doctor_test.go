package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/memory"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/vaultcrypt"
)

// Doctor must diagnose an uninitialized vault (not panic, not lie) and flag an
// initialized-but-empty state sensibly.
func TestDoctorReportUninitialized(t *testing.T) {
	out := doctorReport(t.TempDir(), false)
	if !strings.Contains(out, "NOT initialized") {
		t.Fatalf("doctor missed the uninitialized state:\n%s", out)
	}
	if !strings.Contains(out, "auxly init") {
		t.Fatalf("doctor gave no fix hint:\n%s", out)
	}
}

func TestDoctorReportInitializedVault(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, ".initialized"), []byte("1"), 0644)
	os.WriteFile(filepath.Join(dir, "identity.md"), []byte("- name wael\n"), 0644)

	out := doctorReport(dir, false)
	if !strings.Contains(out, "✓ memory initialized") {
		t.Fatalf("doctor missed init marker:\n%s", out)
	}
	// NewStore merges workspace-overlay files when tests run inside the repo, so
	// the count varies — assert the vault line exists for OUR path, not a count.
	if !strings.Contains(out, "✓ vault: "+dir+" — ") {
		t.Fatalf("doctor missed vault contents:\n%s", out)
	}
	if !strings.Contains(out, "no pending approvals") {
		t.Fatalf("doctor missed pending state:\n%s", out)
	}
}

// TestDoctorReport_OrphanHygiene: orphan vault-root files (outside taxonomy,
// templates, and auxly-owned files) get a warning pointing at the sweep; a
// clean root gets the all-clear line. OrphanRootFiles reads the dir directly,
// so workspace overlays cannot skew the result.
func TestDoctorReport_OrphanHygiene(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, ".initialized"), []byte("1"), 0644)
	os.WriteFile(filepath.Join(dir, "identity.md"), []byte("- name wael\n"), 0644)
	os.WriteFile(filepath.Join(dir, "infrastructure.md"), []byte("- stray\n"), 0644)
	os.WriteFile(filepath.Join(dir, "infra.md.bak-1"), []byte("old\n"), 0644)

	out := doctorReport(dir, false)
	if !strings.Contains(out, "orphan file(s) in vault root") || !strings.Contains(out, "infrastructure.md") {
		t.Fatalf("doctor missed the orphan warning:\n%s", out)
	}
	if !strings.Contains(out, "auxly organize --sweep") {
		t.Fatalf("orphan warning lacks the sweep hint:\n%s", out)
	}

	clean := t.TempDir()
	os.WriteFile(filepath.Join(clean, ".initialized"), []byte("1"), 0644)
	os.WriteFile(filepath.Join(clean, "identity.md"), []byte("- name wael\n"), 0644)
	out = doctorReport(clean, false)
	if !strings.Contains(out, "no orphan files in vault root") {
		t.Fatalf("clean root must get the all-clear line:\n%s", out)
	}
}

// TestDoctorReport_HealsInterruptedOrganize simulates a "decrypt temporarily"
// organize run that got killed before its restore() ran: the crash-recovery
// sentinel is present and personal.md is plaintext on disk despite being
// encrypted-at-rest. doctor REPAIRS this on every run (not just reports it).
func TestDoctorReport_HealsInterruptedOrganize(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".initialized"), []byte("1"), 0644); err != nil {
		t.Fatal(err)
	}
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AUXLY_VAULT_KEY", identity.String())

	store := memory.NewStore(dir)
	if err := store.Write("identity.md", "- name wael\n"); err != nil {
		t.Fatal(err)
	}
	if err := store.Write("personal.md", "- secret\n"); err != nil {
		t.Fatal(err)
	}
	if err := store.EncryptFile("personal.md"); err != nil {
		t.Fatal(err)
	}
	// Simulate the crash: file back to plaintext on disk (as
	// TempDecryptForOrganize left it), sentinel present, restore() never ran.
	if err := os.WriteFile(filepath.Join(dir, "personal.md"), []byte("- secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".index"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".index", "reencrypt-pending.json"), []byte(`{"files":["personal.md"]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	out := doctorReport(dir, false)
	if !strings.Contains(out, "healed 1 file(s) left plaintext by an interrupted organize") {
		t.Fatalf("doctor did not report the heal:\n%s", out)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "personal.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !vaultcrypt.IsEncrypted(raw) {
		t.Fatal("personal.md still plaintext after doctorReport")
	}
	if _, err := os.Stat(filepath.Join(dir, ".index", "reencrypt-pending.json")); !os.IsNotExist(err) {
		t.Fatal("sentinel not cleared after doctor heal")
	}

	// A second run has nothing left to heal.
	out2 := doctorReport(dir, false)
	if !strings.Contains(out2, "no interrupted organize to heal") {
		t.Fatalf("second doctor run should report nothing to heal:\n%s", out2)
	}
}

func TestDoctorReport_InvalidTrustLevelsWarn(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, ".initialized"), []byte("1"), 0644)
	os.WriteFile(filepath.Join(dir, "identity.md"), []byte("- name wael\n"), 0644)
	trustYAML := "default: \"bad_default\"\nproviders:\n  claude:\n    trust_level: auto\n  codex:\n    trust_level: auot\n  gemini: {}\n"
	if err := os.WriteFile(filepath.Join(dir, "trust.yaml"), []byte(trustYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	out := doctorReport(dir, false)
	for _, want := range []string{
		`⚠ trust: default level "bad_default" is missing or invalid — treated as require_approval (valid: auto, require_approval, read_only)`,
		`⚠ trust: provider "codex" level "auot" is missing or invalid — treated as require_approval (valid: auto, require_approval, read_only)`,
		`⚠ trust: provider "gemini" level "" is missing or invalid — treated as require_approval (valid: auto, require_approval, read_only)`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor output missing warning %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, `provider "claude"`) {
		t.Fatalf("valid provider claude must not produce a warning:\n%s", out)
	}
}
