package agylogin

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

func signIn(t *testing.T, dataDir, name, email string) {
	t.Helper()
	dir, err := config.EnsureProfileDir(dataDir, "agy", name)
	if err != nil {
		t.Fatal(err)
	}
	p := tokenPath(dir)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"token":{"access_token":"a","refresh_token":"r"},"id_token_email":"` + email + `"}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func accts(names ...string) []config.AccountConfig {
	var out []config.AccountConfig
	for _, n := range names {
		out = append(out, config.AccountConfig{ID: "agy-" + n, Name: n, Backend: "agy", Kind: config.KindACP, Enabled: true})
	}
	return out
}

func TestProblemsFlagsMissingAndDuplicateLogins(t *testing.T) {
	dir := t.TempDir()
	signIn(t, dir, "bb", "Host@example.com")
	signIn(t, dir, "emre", "host@example.com") // same account, different case
	signIn(t, dir, "zdk", "zdk@example.com")
	if _, err := config.EnsureProfileDir(dir, "agy", "esli"); err != nil { // no login
		t.Fatal(err)
	}
	got := Problems(dir, accts("bb", "emre", "zdk", "esli"))
	if _, bad := got["agy-bb"]; bad {
		t.Errorf("bb owns its account, got %q", got["agy-bb"])
	}
	if _, bad := got["agy-zdk"]; bad {
		t.Errorf("zdk is unique, got %q", got["agy-zdk"])
	}
	if got["agy-emre"] == "" || got["agy-esli"] != "not signed in" {
		t.Errorf("problems = %v, want emre flagged as a duplicate of bb and esli not signed in", got)
	}
}

func TestDuplicateOfSeesAnotherProfilesAccount(t *testing.T) {
	dir := t.TempDir()
	list := accts("bb", "emre")
	signIn(t, dir, "bb", "a@example.com")
	signIn(t, dir, "emre", "b@example.com")
	if got := DuplicateOf(dir, list, list[1]); got != "" {
		t.Fatalf("distinct accounts reported as duplicate of %q", got)
	}
	signIn(t, dir, "emre", "a@example.com")
	if got := DuplicateOf(dir, list, list[1]); got != "agy/bb" {
		t.Fatalf("DuplicateOf = %q, want agy/bb", got)
	}
}

func TestRemoveSignsTheProfileOut(t *testing.T) {
	dir := t.TempDir()
	signIn(t, dir, "bb", "a@example.com")
	p, _ := config.ProfileDir(dir, "agy", "bb")
	if err := Remove(p); err != nil || Email(p) != "" {
		t.Fatalf("after Remove: err=%v email=%q", err, Email(p))
	}
	if err := Remove(p); err != nil {
		t.Fatalf("removing twice: %v", err)
	}
}
