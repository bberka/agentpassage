package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

func TestAccountsStartCommandSetsAndClearsThroughUpdate(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{ID: "llamacpp-local", Name: "local", Backend: "llamacpp", Kind: config.KindAPIKey, BaseURL: "http://127.0.0.1:8080/v1", Enabled: true},
		{ID: "deepseek-main", Name: "main", Backend: "deepseek", Kind: config.KindAPIKey, BaseURL: "https://api.deepseek.com/v1", Enabled: true},
	}
	if err := config.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (config.AccountConfig, error) {
		t.Helper()
		target, change, err := parseStartCommandArgs(args)
		if err != nil {
			return config.AccountConfig{}, err
		}
		if !change.hasChanges {
			t.Fatalf("%q changes nothing", args)
		}
		saved, err := config.Update(dir, func(c *config.Config) error { return change.apply(c.FindAccount(target)) })
		if err != nil {
			return config.AccountConfig{}, err
		}
		return *saved.FindAccount(target), nil
	}

	acct, err := run("llamacpp/local", "--timeout", "90", "--", "systemctl", "--user", "start", "inkling.service")
	if err != nil || !slices.Equal(acct.StartCommand, []string{"systemctl", "--user", "start", "inkling.service"}) || acct.StartTimeoutSeconds != 90 {
		t.Fatalf("set: %+v, %v", acct.StartCommand, err)
	}
	if acct, err = run("llamacpp/local", "--timeout", "120"); err != nil || acct.StartTimeoutSeconds != 120 || len(acct.StartCommand) != 4 {
		t.Fatalf("timeout alone: %+v, %v", acct, err)
	}
	// Flags after "--" belong to the start command.
	if acct, err = run("llamacpp/local", "--", "launch.sh", "--clear", "--timeout", "5"); err != nil || len(acct.StartCommand) != 4 || acct.StartTimeoutSeconds != 120 {
		t.Fatalf("flags after --: %+v, %v", acct, err)
	}
	if acct, err = run("llamacpp/local", "--clear"); err != nil || acct.StartCommand != nil || acct.StartTimeoutSeconds != 0 {
		t.Fatalf("clear: %+v, %v", acct, err)
	}

	if _, err = run("deepseek/main", "--", "systemctl", "start", "x"); err == nil || !strings.Contains(err.Error(), "api.deepseek.com is not a local server") {
		t.Fatalf("remote account: %v", err)
	}
	if saved, _, _ := config.Load(dir); saved.FindAccount("deepseek/main").StartCommand != nil {
		t.Fatal("a refused start command was saved")
	}
	if _, err = run("llamacpp/local", "--timeout", "30"); err == nil {
		t.Fatal("timeout without a command was accepted")
	}
	for _, bad := range [][]string{nil, {"--clear"}, {"llamacpp/local", "--"}, {"llamacpp/local", "--timeout", "x"}, {"llamacpp/local", "--clear", "--timeout", "5"}, {"llamacpp/local", "systemctl"}} {
		if _, _, err := parseStartCommandArgs(bad); err == nil {
			t.Errorf("%q: want a usage error", bad)
		}
	}
}
