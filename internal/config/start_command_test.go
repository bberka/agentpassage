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

func TestStopCommandNeedsALocalServerItCanStop(t *testing.T) {
	local := AccountConfig{Backend: "llamacpp", Name: "local", Kind: KindAPIKey, BaseURL: "http://127.0.0.1:8080/v1",
		StartCommand: []string{"systemctl", "--user", "start", "x.service"}, StopCommand: []string{"systemctl", "--user", "stop", "x.service"}, StopAfterIdleSeconds: 90}
	for _, tc := range []struct {
		name, baseURL, refusal string
		kind                   string
	}{
		{name: "loopback", baseURL: "http://127.0.0.1:8080/v1"},
		{name: "localhost", baseURL: "http://localhost:11434/v1"},
		{name: "public address", baseURL: "https://8.8.8.8/v1", refusal: "8.8.8.8 is not a local server"},
		{name: "no base URL", refusal: "no base URL"},
		{name: "agent account", kind: KindACP, baseURL: "http://127.0.0.1:1/v1", refusal: "only an HTTP account"},
	} {
		acct := local
		acct.Kind, acct.BaseURL = tc.kind, tc.baseURL
		err := acct.CheckStopCommand()
		if tc.refusal == "" {
			if err != nil || !acct.StopsWhenIdle() {
				t.Errorf("%s: refused: %v", tc.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.refusal) || !strings.Contains(err.Error(), "llamacpp/local") || acct.StopsWhenIdle() {
			t.Errorf("%s: got %v, want a refusal with %q", tc.name, err, tc.refusal)
		}
	}

	// apx stops only a server it started, and only once it has been idle.
	noStart := local
	noStart.StartCommand = nil
	if err := noStart.CheckStopCommand(); err == nil || !strings.Contains(err.Error(), "no start command") {
		t.Errorf("stop without start: %v", err)
	}
	noIdle := local
	noIdle.StopAfterIdleSeconds = 0
	if err := noIdle.CheckStopCommand(); err == nil || !strings.Contains(err.Error(), "stop_after_idle_seconds is missing") {
		t.Errorf("stop without an idle time: %v", err)
	}
	if err := (AccountConfig{BaseURL: "https://api.deepseek.com/v1"}).CheckStopCommand(); err != nil {
		t.Error("an account without a stop command was refused")
	}
	if (AccountConfig{BaseURL: "http://127.0.0.1:8080/v1", StopAfterIdleSeconds: 90}).StopsWhenIdle() {
		t.Error("an idle time alone makes a server stoppable")
	}
}

func TestStopAfterIdleIsNeverNegative(t *testing.T) {
	for seconds, want := range map[int]time.Duration{0: 0, -5: 0, 90: 90 * time.Second} {
		if got := (AccountConfig{StopAfterIdleSeconds: seconds}).StopAfterIdle(); got != want {
			t.Errorf("stop_after_idle_seconds = %d gives %s, want %s", seconds, got, want)
		}
	}
}

func TestStartTimeoutDefaultAndCap(t *testing.T) {
	for seconds, want := range map[int]time.Duration{0: time.Minute, -5: time.Minute, 90: 90 * time.Second, 100000: 10 * time.Minute} {
		if got := (AccountConfig{StartTimeoutSeconds: seconds}).StartTimeout(); got != want {
			t.Errorf("start_timeout_seconds = %d waits %s, want %s", seconds, got, want)
		}
	}
}

// A second process's save must not drop the start and stop settings, and
// setting them must not drop what that process saved.
func TestStartAndStopCommandsSurviveSaveMergeAndUpdate(t *testing.T) {
	dir := t.TempDir()
	command := []string{"systemctl", "--user", "start", "inkling.service"}
	stop := []string{"systemctl", "--user", "stop", "inkling.service"}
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
		c.Accounts[0].StopCommand, c.Accounts[0].StopAfterIdleSeconds = stop, 600
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	disk, _, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := disk.Accounts[0]
	if !reflect.DeepEqual(got.StartCommand, command) || got.StartTimeoutSeconds != 90 ||
		!reflect.DeepEqual(got.StopCommand, stop) || got.StopAfterIdleSeconds != 600 {
		t.Fatalf("after Update and reload: %v, %d, %v, %d", got.StartCommand, got.StartTimeoutSeconds, got.StopCommand, got.StopAfterIdleSeconds)
	}

	// The long-running process still holds the config from before the Update
	// and changes something else.
	next := Clone(base)
	next.Accounts[0].MaxConcurrency = 3
	merged := Merge(base, next, disk).Accounts[0]
	if !reflect.DeepEqual(merged.StartCommand, command) || merged.StartTimeoutSeconds != 90 ||
		!reflect.DeepEqual(merged.StopCommand, stop) || merged.StopAfterIdleSeconds != 600 || merged.MaxConcurrency != 3 {
		t.Fatalf("after Merge: %v, %d, %v, %d, concurrency %d", merged.StartCommand, merged.StartTimeoutSeconds, merged.StopCommand, merged.StopAfterIdleSeconds, merged.MaxConcurrency)
	}

	// And the other way round: this process clears them, disk changed another field.
	next = Clone(disk)
	next.Accounts[0].StartCommand, next.Accounts[0].StartTimeoutSeconds = nil, 0
	next.Accounts[0].StopCommand, next.Accounts[0].StopAfterIdleSeconds = nil, 0
	other := Clone(disk)
	other.Accounts[0].DailyLimit = 7
	merged = Merge(disk, next, other).Accounts[0]
	if merged.StartCommand != nil || merged.StartTimeoutSeconds != 0 ||
		merged.StopCommand != nil || merged.StopAfterIdleSeconds != 0 || merged.DailyLimit != 7 {
		t.Fatalf("after clearing: %v, %d, %v, %d, daily limit %d", merged.StartCommand, merged.StartTimeoutSeconds, merged.StopCommand, merged.StopAfterIdleSeconds, merged.DailyLimit)
	}
}
