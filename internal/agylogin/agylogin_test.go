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

func TestEvictDuplicatesKeepsTheFreshSignIn(t *testing.T) {
	dir := t.TempDir()
	list := accts("bb", "emre", "zdk")
	signIn(t, dir, "emre", "a@example.com") // stale copy of the host account
	signIn(t, dir, "zdk", "z@example.com")
	signIn(t, dir, "bb", "a@example.com") // fresh sign-in
	got := EvictDuplicates(dir, list, list[0])
	if len(got) != 1 || got[0] != "agy/emre" {
		t.Fatalf("evicted = %v, want [agy/emre]", got)
	}
	bb, _ := config.ProfileDir(dir, "agy", "bb")
	emre, _ := config.ProfileDir(dir, "agy", "emre")
	zdk, _ := config.ProfileDir(dir, "agy", "zdk")
	if Email(bb) != "a@example.com" || Email(emre) != "" || Email(zdk) != "z@example.com" {
		t.Fatalf("bb=%q emre=%q zdk=%q", Email(bb), Email(emre), Email(zdk))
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
