package selfupdate

import (
	"strings"
	"testing"
	"time"
)

func TestWindowsOldProcessesScriptMatchesOldBinaries(t *testing.T) {
	ps := windowsOldProcessesScript(`C:\Users\o'brien\bin\apx.exe`)
	for _, want := range []string{
		`$_.Name -like 'apx*.exe'`,
		`$_.Name -like 'apx*.exe.old'`,
		`$_.Name -like 'apx*.exe.old.*'`,
		`C:\Users\o''brien\bin`,
	} {
		if !strings.Contains(ps, want) {
			t.Fatalf("PowerShell old process script missing %q:\n%s", want, ps)
		}
	}
}

func TestParseWindowsProcessesIncludesOldSuffix(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	raw := []byte(`[
		{"ProcessId": 101, "ExecutablePath": "C:\\bin\\apx.exe.old", "CommandLine": "apx serve", "CreationDate": "2026-12-27T12:05:00Z"},
		{"ProcessId": 102, "ExecutablePath": "C:\\bin\\apx.exe.old.99", "CommandLine": "apx acp", "CreationDate": "2026-12-27T12:05:00Z"},
		{"ProcessId": 103, "ExecutablePath": "C:\\bin\\apx.exe", "CommandLine": "apx serve", "CreationDate": "2026-12-27T12:05:00Z"}
	]`)
	got, err := parseWindowsProcesses(raw, `C:\bin\apx.exe`, now, 999)
	if err != nil {
		t.Fatalf("parseWindowsProcesses failed: %v", err)
	}
	if len(got) != 2 || got[0].PID != 101 || got[1].PID != 102 {
		t.Fatalf("unexpected old processes: %+v", got)
	}
}
