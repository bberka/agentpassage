package quota

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

// asWindows reports the system as Windows for one test, since the isolation
// check only applies there.
func asWindows(t *testing.T) {
	t.Helper()
	old := agyLoginOS
	agyLoginOS = "windows"
	t.Cleanup(func() { agyLoginOS = old })
}

// writeAgyLogin puts a token file where agy keeps a profile's own sign-in.
func writeAgyLogin(t *testing.T, profileDir string) {
	t.Helper()
	path := filepath.Join(profileDir, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"token":{"access_token":"a","refresh_token":"r"},"id_token_email":"a@example.com"}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// agy.exe reads the host's shared Credential Manager entry when a profile has
// no token file of its own, which would report the host session's quota for
// every account. Such a profile has to be reported as needing a sign-in.
func TestAgyUsageReportsAProfileWithoutItsOwnLoginOnWindows(t *testing.T) {
	asWindows(t)
	dataDir := t.TempDir()
	pdir, err := config.EnsureProfileDir(dataDir, "agy", "bb")
	if err != nil {
		t.Fatal(err)
	}
	acct := config.AccountConfig{Backend: "agy", Name: "bb", Kind: config.KindACP}
	// The binary is missing on purpose: the poll must stop before starting agy.
	missing := filepath.Join(t.TempDir(), "agy-not-here")
	if _, _, err := runAgyUsage(context.Background(), missing, acct, dataDir); err == nil || !strings.Contains(err.Error(), "no login") {
		t.Fatalf("runAgyUsage error = %v, want a sign-in report", err)
	}

	// A token file without a usable token is no login either: agy.exe would
	// still fall back to the host's Credential Manager entry.
	broken := filepath.Join(pdir, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	if err := os.MkdirAll(filepath.Dir(broken), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(broken, []byte(`{"token":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runAgyUsage(context.Background(), missing, acct, dataDir); err == nil || !strings.Contains(err.Error(), "no login") {
		t.Fatalf("runAgyUsage error = %v with an empty token file, want a sign-in report", err)
	}

	writeAgyLogin(t, pdir)
	if _, _, err := runAgyUsage(context.Background(), missing, acct, dataDir); err == nil || strings.Contains(err.Error(), "no login") {
		t.Fatalf("runAgyUsage error = %v, want the poll to reach agy once the profile holds its own login", err)
	}
}

// A host-profile account has no profile of its own, so the check must not stop it.
func TestAgyUsageChecksOnlyIsolatedProfilesForAWindowsLogin(t *testing.T) {
	asWindows(t)
	dataDir := t.TempDir()
	acct := config.AccountConfig{Backend: "agy", Name: "host", UseHostProfile: true}
	missing := filepath.Join(t.TempDir(), "agy-not-here")
	if _, _, err := runAgyUsage(context.Background(), missing, acct, dataDir); err == nil || strings.Contains(err.Error(), "no login") {
		t.Fatalf("runAgyUsage error = %v, want the poll to reach agy for the host profile", err)
	}
}
