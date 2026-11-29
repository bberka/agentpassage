package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestStartCommandIsOnlyForLocalHTTPAccounts(t *testing.T) {
	for _, tc := range []struct {
		name, kind, baseURL, refusal string
	}{
		{name: "loopback", baseURL: "http://127.0.0.1:8080/v1"},
		{name: "localhost", baseURL: "http://localhost:11434/v1"},
		{name: "IPv6 loopback", baseURL: "http://[::1]:8188/v1"},
		{name: "private address", baseURL: "http://192.168.1.20:8080/v1"},
		{name: "public address", baseURL: "https://8.8.8.8/v1", refusal: "8.8.8.8 is not a local server"},
		{name: "host name", baseURL: "https://api.deepseek.com/v1", refusal: "api.deepseek.com is not a local server"},
		{name: "look-alike host", baseURL: "http://localhost.example.com/v1", refusal: "is not a local server"},
		{name: "no base URL", refusal: "no base URL"},
		{name: "agent account", kind: KindACP, baseURL: "http://127.0.0.1:1/v1", refusal: "only an HTTP account"},
	} {
		acct := AccountConfig{Backend: "llamacpp", Name: "local", Kind: tc.kind, BaseURL: tc.baseURL, StartCommand: []string{"systemctl", "--user", "start", "x.service"}}
		err := acct.CheckStartCommand()
		if tc.refusal == "" {
			if err != nil || !acct.StartsOnRequest() {
				t.Errorf("%s: refused: %v", tc.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.refusal) || !strings.Contains(err.Error(), "llamacpp/local") || acct.StartsOnRequest() {
			t.Errorf("%s: got %v, want a refusal with %q", tc.name, err, tc.refusal)
		}
	}
	if (AccountConfig{BaseURL: "https://api.deepseek.com/v1"}).CheckStartCommand() != nil {
		t.Error("an account without a start command was refused")
	}
}

func TestStartTimeoutDefaultAndCap(t *testing.T) {
	for seconds, want := range map[int]time.Duration{0: time.Minute, -5: time.Minute, 90: 90 * time.Second, 100000: 10 * time.Minute} {
		if got := (AccountConfig{StartTimeoutSeconds: seconds}).StartTimeout(); got != want {
			t.Errorf("start_timeout_seconds = %d waits %s, want %s", seconds, got, want)
		}
	}
}

// A second process's save must not drop the start settings, and setting them
// must not drop what that process saved.
func TestStartCommandSurvivesSaveMergeAndUpdate(t *testing.T) {
	dir := t.TempDir()
	command := []string{"systemctl", "--user", "start", "inkling.service"}
	cfg := Default()
	cfg.Accounts = []AccountConfig{{ID: "llamacpp-local", Name: "local", Backend: "llamacpp", Kind: KindAPIKey, BaseURL: "http://127.0.0.1:8080/v1", Enabled: true}}
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	base, _, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := Update(dir, func(c *Config) error {
		c.Accounts[0].StartCommand, c.Accounts[0].StartTimeoutSeconds = command, 90
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	disk, _, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := disk.Accounts[0]; !reflect.DeepEqual(got.StartCommand, command) || got.StartTimeoutSeconds != 90 {
		t.Fatalf("after Update and reload: %v, %d", got.StartCommand, got.StartTimeoutSeconds)
	}

	// The long-running process still holds the config from before the Update
	// and changes something else.
	next := Clone(base)
	next.Accounts[0].MaxConcurrency = 3
	merged := Merge(base, next, disk).Accounts[0]
	if !reflect.DeepEqual(merged.StartCommand, command) || merged.StartTimeoutSeconds != 90 || merged.MaxConcurrency != 3 {
		t.Fatalf("after Merge: %v, %d, concurrency %d", merged.StartCommand, merged.StartTimeoutSeconds, merged.MaxConcurrency)
	}

	// And the other way round: this process clears them, disk changed another field.
	next = Clone(disk)
	next.Accounts[0].StartCommand, next.Accounts[0].StartTimeoutSeconds = nil, 0
	other := Clone(disk)
	other.Accounts[0].DailyLimit = 7
	merged = Merge(disk, next, other).Accounts[0]
	if merged.StartCommand != nil || merged.StartTimeoutSeconds != 0 || merged.DailyLimit != 7 {
		t.Fatalf("after clearing: %v, %d, daily limit %d", merged.StartCommand, merged.StartTimeoutSeconds, merged.DailyLimit)
	}
}
