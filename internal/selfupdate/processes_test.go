package selfupdate

import (
	"strings"
	"testing"
	"time"
)

func TestWindowsOldProcessesScriptMatchesOldBinaries(t *testing.T) {
	ps := windowsOldProcessesScript(`C:\Users\o'brien\bin\apx.exe`)
	for _, want := range []string{
		`$_.Name -ieq 'apx.exe'`,
		`$_.Name -ieq 'apx.exe.old'`,
		`$_.Name -ieq 'apx.old.exe'`,
		`$_.Name -imatch '^apx\.exe\.old\.[0-9]+$'`,
		`C:\Users\o''brien\bin`,
	} {
		if !strings.Contains(ps, want) {
			t.Fatalf("PowerShell old process script missing %q:\n%s", want, ps)
		}
	}
	for _, unwanted := range []string{"-like", "apx*.exe"} {
		if strings.Contains(ps, unwanted) {
			t.Fatalf("PowerShell old process script should not contain %q:\n%s", unwanted, ps)
		}
	}
}

func TestWindowsOldProcessesScriptHandlesRootPath(t *testing.T) {
	ps := windowsOldProcessesScript(`C:\apx.exe`)
	if want := `(Split-Path $_.ExecutablePath) -ieq 'C:\'`; !strings.Contains(ps, want) {
		t.Fatalf("PowerShell old process script missing %q:\n%s", want, ps)
	}
}

func TestWindowsOldProcessesScriptRejectsInvalidPaths(t *testing.T) {
	for _, path := range []string{"", `C:\`, `C:\bin\`, `C:apx.exe`, `C:bin\apx.exe`} {
		if ps := windowsOldProcessesScript(path); ps != "'[]'" {
			t.Fatalf("windowsOldProcessesScript(%q) = %q, want empty result script", path, ps)
		}
	}
}

func TestSplitWindowsPath(t *testing.T) {
	cases := []struct {
		in   string
		dir  string
		base string
	}{
		{`C:\Users\o'brien\bin\apx.exe`, `C:\Users\o'brien\bin`, `apx.exe`},
		{`C:\apx.exe`, `C:\`, `apx.exe`},
		{`C:/apx.exe`, `C:\`, `apx.exe`},
		{`apx.exe`, `.`, `apx.exe`},
		{``, ``, ``},
		{`C:\`, ``, ``},
		{`C:\bin\`, ``, ``},
		{`C:apx.exe`, ``, ``},
		{`C:bin\apx.exe`, ``, ``},
	}
	for _, tc := range cases {
		dir, base := splitWindowsPath(tc.in)
		if dir != tc.dir || base != tc.base {
			t.Errorf("splitWindowsPath(%q) = (%q, %q), want (%q, %q)", tc.in, dir, base, tc.dir, tc.base)
		}
	}
}

func TestParseWindowsProcessesIncludesOldSuffix(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	raw := []byte(`[
		{"ProcessId": 100, "ExecutablePath": "C:\\bin\\apx-helper.exe.old", "CommandLine": "apx-helper serve", "CreationDate": "2026-12-27T12:05:00Z"},
		{"ProcessId": 101, "ExecutablePath": "C:\\bin\\apx.exe.old", "CommandLine": "apx serve", "CreationDate": "2026-12-27T12:05:00Z"},
		{"ProcessId": 102, "ExecutablePath": "C:\\bin\\apx.exe.old.99", "CommandLine": "apx acp", "CreationDate": "2026-12-27T12:05:00Z"},
		{"ProcessId": 103, "ExecutablePath": "C:\\bin\\apx.exe", "CommandLine": "apx serve", "CreationDate": "2026-12-27T12:05:00Z"},
		{"ProcessId": 104, "ExecutablePath": "C:\\bin\\apx.old.exe", "CommandLine": "apx serve", "CreationDate": "2026-12-27T12:05:00Z"},
		{"ProcessId": 105, "ExecutablePath": "C:\\bin\\apx.exe.old.1234", "CommandLine": "apx acp", "CreationDate": "2026-12-27T12:05:00Z"}
	]`)
	got, err := parseWindowsProcesses(raw, `C:\bin\apx.exe`, now, 999)
	if err != nil {
		t.Fatalf("parseWindowsProcesses failed: %v", err)
	}
	if len(got) != 4 || got[0].PID != 101 || got[1].PID != 102 || got[2].PID != 104 || got[3].PID != 105 {
		t.Fatalf("unexpected old processes: %+v", got)
	}
}
