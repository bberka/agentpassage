package sandbox

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// A network setting that cannot be enforced must stop the start: Command
// gives no command line, and says why.
func TestNetworkSettingFailsClosed(t *testing.T) {
	oldAvailable, oldNetwork := Available, NetworkAvailable
	defer func() { Available, NetworkAvailable = oldAvailable, oldNetwork }()
	Available = func(string) error { return nil }
	NetworkAvailable = func() error { return errors.New("no user namespaces") }

	for _, network := range []string{NetworkNone, NetworkProxy} {
		// Landlock cannot keep a process off the network, whatever the
		// kernel: the account has to use bwrap.
		argv, _, err := Command(ModeLandlock, Policy{Network: network}, []string{"agent"})
		if err == nil || argv != nil || !strings.Contains(err.Error(), "bwrap") || !strings.Contains(err.Error(), "not started") {
			t.Errorf("landlock/%s: argv %v, err %v; want a refusal that names bwrap", network, argv, err)
		}
		// bwrap that cannot make a network of its own.
		argv, _, err = Command(ModeBwrap, Policy{Network: network}, []string{"agent"})
		if err == nil || argv != nil || !strings.Contains(err.Error(), "no user namespaces") || !strings.Contains(err.Error(), "not started") {
			t.Errorf("bwrap/%s: argv %v, err %v; want a refusal with the reason", network, argv, err)
		}
	}
	// The sandbox itself missing, as on macOS and Windows.
	Available = func(string) error { return errors.New("the sandbox works on Linux only") }
	if argv, _, err := Command(ModeBwrap, Policy{Network: NetworkNone}, []string{"agent"}); err == nil || argv != nil {
		t.Errorf("no sandbox: argv %v, err %v; want a refusal", argv, err)
	}
	Available = func(string) error { return nil }
	NetworkAvailable = func() error { return nil }
	if argv, _, err := Command(ModeBwrap, Policy{Network: "lan"}, []string{"agent"}); err == nil || argv != nil || !strings.Contains(err.Error(), "unknown sandbox_network") {
		t.Errorf("unknown setting: argv %v, err %v", argv, err)
	}
}

// Without the setting nothing about the network is added, so sandboxes that
// exist today start as they did.
func TestBwrapCommandUnsharesTheNetworkOnlyWhenAsked(t *testing.T) {
	if argv := bwrapCommand(Policy{}, "", []string{"agent"}); slices.Contains(argv, "--unshare-net") {
		t.Errorf("default policy unshares the network: %v", argv)
	}
	if argv := bwrapCommand(Policy{Network: NetworkNone}, "", []string{"agent"}); !slices.Contains(argv, "--unshare-net") || slices.Contains(argv, bwrapProxySock) {
		t.Errorf("none: %v", argv)
	}
	argv := bwrapCommand(Policy{Network: NetworkProxy}, "/x/proxy.sock", []string{"agent"})
	if !slices.Contains(argv, "--unshare-net") || !slices.Contains(argv, bwrapProxySock) || !slices.Contains(argv, "bridge="+bwrapProxySock) {
		t.Errorf("proxy: %v", argv)
	}
}
