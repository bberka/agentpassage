package selfupdate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bberka/agentpassage/internal/procutil"
)

// ProcessInfo describes a running apx process that is still using an older binary.
type ProcessInfo struct {
	PID     int
	Kind    string // "serve", "acp", "mcp", "tui", "other"
	Command string
}

// ClassifyCommand infers the apx role from a process command line.
func ClassifyCommand(cmdLine string) string {
	args := splitCommandLine(cmdLine)
	if len(args) <= 1 {
		return "tui"
	}
	skipNext := false
	for _, arg := range args[1:] {
		if skipNext {
			skipNext = false
			continue
		}
		if strings.HasPrefix(arg, "-") {
			switch arg {
			case "--port", "-port", "--bind", "-bind":
				skipNext = true
			case "--no-tui", "-no-tui":
				return "serve"
			}
			continue
		}
		switch arg {
		case "serve":
			return "serve"
		case "acp":
			return "acp"
		case "mcp":
			return "mcp"
		case "update":
			return "update"
		default:
			return arg
		}
	}
	return "tui"
}

// FindOldProcesses returns other apx processes that appear to be running the
// binary that existed before replacedAt.
func FindOldProcesses(targetPath string, replacedAt time.Time, selfPID int) ([]ProcessInfo, error) {
	if resolved, err := filepath.EvalSymlinks(targetPath); err == nil {
		targetPath = resolved
	}
	switch runtime.GOOS {
	case "linux":
		return findOldProcessesLinux(targetPath, selfPID)
	case "darwin":
		return findOldProcessesDarwin(targetPath, replacedAt, selfPID)
	case "windows":
		return findOldProcessesWindows(targetPath, replacedAt, selfPID)
	default:
		return nil, nil
	}
}

// TerminateProcess asks pid to stop (SIGTERM on Unix, TerminateProcess on Windows).
func TerminateProcess(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return p.Kill()
	}
	return p.Signal(syscall.SIGTERM)
}

func findOldProcessesLinux(targetPath string, selfPID int) ([]ProcessInfo, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	wantDeleted := targetPath + " (deleted)"
	var out []ProcessInfo
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 || pid == selfPID {
			continue
		}
		exe, err := os.Readlink(filepath.Join("/proc", e.Name(), "exe"))
		if err != nil {
			continue
		}
		if exe != wantDeleted {
			continue
		}
		rawCmd, _ := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		cmdLine := formatProcCmdline(rawCmd)
		if cmdLine == "" {
			cmdLine = filepath.Base(targetPath)
		}
		out = append(out, ProcessInfo{
			PID:     pid,
			Kind:    ClassifyCommand(cmdLine),
			Command: cmdLine,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out, nil
}

func formatProcCmdline(raw []byte) string {
	parts := bytes.Split(raw, []byte{0})
	var nonEmpty []string
	for _, p := range parts {
		if len(p) > 0 {
			nonEmpty = append(nonEmpty, string(p))
		}
	}
	return strings.Join(nonEmpty, " ")
}

func findOldProcessesDarwin(targetPath string, replacedAt time.Time, selfPID int) ([]ProcessInfo, error) {
	cmd := procutil.HideWindow(exec.Command("ps", "-axo", "pid=,lstart=,command="))
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	raw, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return parseDarwinPS(string(raw), targetPath, replacedAt, selfPID), nil
}

func parseDarwinPS(output, targetPath string, replacedAt time.Time, selfPID int) []ProcessInfo {
	base := filepath.Base(targetPath)
	var out []ProcessInfo
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		// Format: PID Day Mon DD HH:MM:SS YYYY command...
		if len(fields) < 7 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil || pid <= 0 || pid == selfPID {
			continue
		}
		startStr := strings.Join(fields[1:6], " ")
		startTime, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", startStr, time.Local)
		if err != nil {
			continue
		}
		if !replacedAt.IsZero() && !startTime.Before(replacedAt) {
			continue
		}
		cmdLine := strings.Join(fields[6:], " ")
		args := splitCommandLine(cmdLine)
		if len(args) == 0 {
			continue
		}
		arg0 := args[0]
		if arg0 != targetPath && filepath.Base(arg0) != base {
			continue
		}
		out = append(out, ProcessInfo{
			PID:     pid,
			Kind:    ClassifyCommand(cmdLine),
			Command: cmdLine,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out
}

type winProcessEntry struct {
	ProcessId      int    `json:"ProcessId"`
	ExecutablePath string `json:"ExecutablePath"`
	CommandLine    string `json:"CommandLine"`
	CreationDate   string `json:"CreationDate"`
}

func windowsOldProcessesScript(targetPath string) string {
	dir, file := splitWindowsPath(targetPath)
	ext := ""
	if dot := strings.LastIndexByte(file, '.'); dot >= 0 {
		ext = file[dot:]
	}
	base := strings.ReplaceAll(strings.TrimSuffix(file, ext), "'", "''")
	dir = strings.ReplaceAll(dir, "'", "''")
	return fmt.Sprintf(
		`$items = @(Get-CimInstance Win32_Process | Where-Object { ($_.Name -like '%s*.exe' -or $_.Name -like '%s*.exe.old' -or $_.Name -like '%s*.exe.old.*') -and $_.ExecutablePath -and ((Split-Path $_.ExecutablePath) -ieq '%s') } | ForEach-Object { [PSCustomObject]@{ ProcessId = $_.ProcessId; ExecutablePath = $_.ExecutablePath; CommandLine = $_.CommandLine; CreationDate = if ($_.CreationDate) { $_.CreationDate.ToUniversalTime().ToString('o') } else { '' } } }); if ($items.Count -eq 0) { '[]' } else { ConvertTo-Json -InputObject $items -Compress }`,
		base, base, base, dir,
	)
}

func splitWindowsPath(p string) (dir, base string) {
	if i := strings.LastIndexAny(p, `\/`); i >= 0 {
		return p[:i], p[i+1:]
	}
	return ".", p
}

func findOldProcessesWindows(targetPath string, replacedAt time.Time, selfPID int) ([]ProcessInfo, error) {
	ps := windowsOldProcessesScript(targetPath)
	raw, err := procutil.HideWindow(exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", ps)).Output()
	if err != nil {
		return nil, err
	}
	return parseWindowsProcesses(raw, targetPath, replacedAt, selfPID)
}

func parseWindowsProcesses(raw []byte, targetPath string, replacedAt time.Time, selfPID int) ([]ProcessInfo, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	var entries []winProcessEntry
	if trimmed[0] == '{' {
		var single winProcessEntry
		if err := json.Unmarshal(trimmed, &single); err != nil {
			return nil, err
		}
		entries = []winProcessEntry{single}
	} else {
		if err := json.Unmarshal(trimmed, &entries); err != nil {
			return nil, err
		}
	}

	var out []ProcessInfo
	for _, e := range entries {
		if e.ProcessId <= 0 || e.ProcessId == selfPID {
			continue
		}
		isOld := strings.Contains(strings.ToLower(filepath.Base(e.ExecutablePath)), ".old")
		if !isOld && !replacedAt.IsZero() && e.CreationDate != "" {
			if created, err := time.Parse(time.RFC3339Nano, e.CreationDate); err == nil {
				isOld = created.Before(replacedAt)
			}
		}
		if !isOld {
			continue
		}
		cmdLine := strings.TrimSpace(e.CommandLine)
		if cmdLine == "" {
			cmdLine = filepath.Base(targetPath)
		}
		out = append(out, ProcessInfo{
			PID:     e.ProcessId,
			Kind:    ClassifyCommand(cmdLine),
			Command: cmdLine,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out, nil
}

// splitCommandLine splits a command line into arguments, respecting double and
// single quotes so paths with spaces (common on Windows/macOS) stay intact.
func splitCommandLine(s string) []string {
	var args []string
	var cur strings.Builder
	var quote byte
	inArg := false

	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
			inArg = true
		case ' ', '\t', '\r', '\n':
			if inArg {
				args = append(args, cur.String())
				cur.Reset()
				inArg = false
			}
		default:
			cur.WriteByte(c)
			inArg = true
		}
	}
	if inArg {
		args = append(args, cur.String())
	}
	return args
}
