package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRenderSystemdAndLaunchdUnits(t *testing.T) {
	unit := RenderSystemdUnit("/home/user/.local/bin/apx", "/home/user/.config/apx", "/usr/local/bin:/usr/bin")
	for _, want := range []string{
		"ExecStart=/home/user/.local/bin/apx serve",
		"Restart=on-failure",
		`Environment="PATH=/usr/local/bin:/usr/bin"`,
		`Environment="APX_HOME=/home/user/.config/apx"`,
		"PassEnvironment=HOME DBUS_SESSION_BUS_ADDRESS",
	} {
		if !strings.Contains(unit, want) {
			t.Fatalf("systemd unit missing %q:\n%s", want, unit)
		}
	}

	plist := RenderLaunchdPlist("/usr/local/bin/apx", "/Users/u/Library/Application Support/apx", "/usr/local/bin:/usr/bin", true)
	for _, want := range []string{
		"<string>com.bberka.agentpassage</string>",
		"<string>/usr/local/bin/apx</string>",
		"<string>serve</string>",
		"<key>RunAtLoad</key>\n  <true/>",
		"<key>KeepAlive</key>",
	} {
		if !strings.Contains(plist, want) {
			t.Fatalf("launchd plist missing %q:\n%s", want, plist)
		}
	}

	plistOff := RenderLaunchdPlist("/usr/local/bin/apx", "/Users/u/Library/Application Support/apx", "/usr/local/bin:/usr/bin", false)
	if !strings.Contains(plistOff, "<key>RunAtLoad</key>\n  <false/>") {
		t.Fatalf("expected RunAtLoad false when autoStart=false:\n%s", plistOff)
	}
}

// The Windows task must not run the console program directly: that opens a
// console window at every logon. conhost --headless runs it without one.
func TestWindowsTaskCommandRunsGatewayWithoutAWindow(t *testing.T) {
	got := WindowsTaskCommand(`C:\Users\me\go\bin\apx.exe`)
	want := `conhost.exe --headless "C:\Users\me\go\bin\apx.exe" serve`
	if got != want {
		t.Fatalf("task command = %q, want %q", got, want)
	}
}

func TestRenderWindowsTaskXMLKeepsGatewayRunning(t *testing.T) {
	got := RenderWindowsTaskXML(`C:\Users\me\go\bin\apx.exe`, true)
	for _, want := range []string{
		"<DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>",
		"<StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>",
		"<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>",
		"<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>",
		"<Hidden>true</Hidden>",
		"<RestartOnFailure>",
		"<Interval>PT1M</Interval>",
		"<Count>999</Count>",
		"<Command>conhost.exe</Command>",
		`--headless &#34;C:\Users\me\go\bin\apx.exe&#34; serve`,
		"<Enabled>true</Enabled>",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("Windows task XML missing %q:\n%s", want, got)
		}
	}

	disabled := RenderWindowsTaskXML(`C:\Users\me\go\bin\apx.exe`, false)
	if !strings.Contains(disabled, "<Enabled>false</Enabled>") {
		t.Fatalf("expected Enabled false when autoStart=false:\n%s", disabled)
	}
}

func TestWindowsRestartScriptEndsTheTaskBeforeRunningIt(t *testing.T) {
	got := windowsRestartScript()
	end := strings.Index(got, "schtasks /End /TN "+winTaskName)
	run := strings.Index(got, "schtasks /Run /TN "+winTaskName)
	if end < 0 || run < 0 || end > run {
		t.Fatalf("script must end the task, then run it: %q", got)
	}
	if strings.Contains(got, winRestartTaskName) {
		t.Fatalf("the script must not touch its own task: %q", got)
	}
}

func TestStatusCachesWithinTTLAndInvalidates(t *testing.T) {
	origNow := statusNow
	origQuery := statusQueryFunc
	t.Cleanup(func() {
		statusNow = origNow
		statusQueryFunc = origQuery
		invalidateStatusCache()
	})

	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	statusNow = func() time.Time { return now }
	calls := 0
	statusQueryFunc = func() StatusInfo {
		calls++
		return StatusInfo{Installed: true, Running: calls%2 == 1}
	}
	invalidateStatusCache()

	s1 := Status()
	s2 := Status()
	if calls != 1 {
		t.Fatalf("expected 1 underlying query within TTL, got %d", calls)
	}
	if s1 != s2 {
		t.Fatalf("cached status mismatch: %+v vs %+v", s1, s2)
	}

	now = now.Add(statusCacheTTL + time.Second)
	_ = Status()
	if calls != 2 {
		t.Fatalf("expected second query after TTL expiry, got %d", calls)
	}

	invalidateStatusCache()
	_ = Status()
	if calls != 3 {
		t.Fatalf("expected third query after invalidation, got %d", calls)
	}
}

func TestReadTailLinesMultiChunk(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "apx.log")
	var sb strings.Builder
	pad := strings.Repeat("x", 120)
	for i := 1; i <= 1000; i++ {
		fmt.Fprintf(&sb, "line-%04d-%s\n", i, pad)
	}
	if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readTailLines(path, 3)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(got, "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3: %q", len(lines), got)
	}
	if !strings.HasPrefix(lines[0], "line-0998-") || !strings.HasPrefix(lines[2], "line-1000-") {
		t.Fatalf("unexpected tail lines: %q", lines)
	}
}

func TestWindowsGatewayStopScriptMatchesOldBinaries(t *testing.T) {
	ps := windowsGatewayStopScript(`C:\Users\o'brien\bin\apx.exe`)
	for _, want := range []string{
		`$_.Name -ieq 'apx.exe'`,
		`$_.Name -ieq 'apx.exe.old'`,
		`$_.Name -ieq 'apx.old.exe'`,
		`$_.Name -imatch '^apx\.exe\.old\.[0-9]+$'`,
		`C:\Users\o''brien\bin`,
	} {
		if !strings.Contains(ps, want) {
			t.Fatalf("PowerShell stop script missing %q:\n%s", want, ps)
		}
	}
	for _, unwanted := range []string{"-like", "apx*.exe"} {
		if strings.Contains(ps, unwanted) {
			t.Fatalf("PowerShell stop script should not contain %q:\n%s", unwanted, ps)
		}
	}
}

func TestWindowsGatewayStopScriptHandlesRootPath(t *testing.T) {
	ps := windowsGatewayStopScript(`C:\apx.exe`)
	if want := `(Split-Path $_.ExecutablePath) -ieq 'C:\'`; !strings.Contains(ps, want) {
		t.Fatalf("PowerShell stop script missing %q:\n%s", want, ps)
	}
}

func TestWindowsGatewayStopScriptRejectsInvalidPaths(t *testing.T) {
	for _, path := range []string{"", `C:\`, `C:\bin\`, `C:apx.exe`, `C:bin\apx.exe`} {
		ps := windowsGatewayStopScript(path)
		if ps != "# invalid executable path" {
			t.Fatalf("windowsGatewayStopScript(%q) = %q, want no-op script", path, ps)
		}
	}
}
