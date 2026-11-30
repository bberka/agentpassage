package acpbackend

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/plugins"
	"github.com/bberka/agentpassage/internal/sharing"
)

func TestSharePluginsRespectsApprovalAndIsolation(t *testing.T) {
	home := t.TempDir()
	dataDir := t.TempDir()
	t.Setenv("HOME", home)

	plugDir := filepath.Join(home, ".claude", "plugins", "my-plug")
	if err := os.MkdirAll(filepath.Join(plugDir, ".claude-plugin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, ".claude-plugin", "plugin.json"), []byte(`{"version":"1.0.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	found, err := plugins.Discover(home, "claude")
	if err != nil || len(found) != 1 {
		t.Fatalf("Discover: %v, %+v", err, found)
	}

	m := &Manager{dataDir: dataDir}
	isolated := config.AccountConfig{Kind: config.KindACP, Backend: "claude", Name: "iso"}
	profileDir := t.TempDir()

	// Unapproved plugin is not shared.
	m.sharePlugins(isolated, profileDir)
	if _, err := os.Lstat(filepath.Join(profileDir, "plugins", "my-plug")); !os.IsNotExist(err) {
		t.Fatalf("unapproved plugin should not be shared, err=%v", err)
	}

	// Approve plugin.
	c := sharing.Choices{}
	c.Set(sharing.Item{Kind: sharing.KindPlugin, Name: found[0].Name, Fingerprint: found[0].Fingerprint}, true)
	if err := sharing.Save(dataDir, c); err != nil {
		t.Fatal(err)
	}

	// Sandboxed account must NOT receive plugins.
	sandboxed := config.AccountConfig{Kind: config.KindACP, Backend: "claude", Name: "sbx", Sandbox: "bwrap"}
	sbxProfile := t.TempDir()
	m.sharePlugins(sandboxed, sbxProfile)
	if _, err := os.Lstat(filepath.Join(sbxProfile, "plugins", "my-plug")); !os.IsNotExist(err) {
		t.Fatalf("sandboxed account should not receive plugins, err=%v", err)
	}

	// Host-profile account must NOT be modified.
	hostAcct := config.AccountConfig{Kind: config.KindACP, Backend: "claude", Name: "host", UseHostProfile: true}
	hostProfile := t.TempDir()
	m.sharePlugins(hostAcct, hostProfile)
	if _, err := os.Lstat(filepath.Join(hostProfile, "plugins", "my-plug")); !os.IsNotExist(err) {
		t.Fatalf("host-profile account should not receive plugins, err=%v", err)
	}

	// Isolated non-sandboxed account receives the approved plugin.
	m.sharePlugins(isolated, profileDir)
	target, err := os.Readlink(filepath.Join(profileDir, "plugins", "my-plug"))
	if err != nil || target != plugDir {
		t.Fatalf("isolated profile link = %q, %v; want %q", target, err, plugDir)
	}
}
