package service

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bberka/agentpassage/internal/procutil"
)

const statusCacheTTL = 5 * time.Second

var (
	statusCacheMu   sync.Mutex
	statusCacheVal  StatusInfo
	statusCacheAt   time.Time
	statusCacheHas  bool
	statusCacheGen  uint64
	statusNow       = time.Now
	statusQueryFunc = queryStatus
)

func invalidateStatusCache() {
	statusCacheMu.Lock()
	statusCacheHas = false
	statusCacheGen++
	statusCacheMu.Unlock()
}

const (
	systemdUnitName    = "apx.service"
	launchdLabel       = "com.bberka.agentpassage"
	winTaskName        = "agentpassage-gateway"
	winRestartTaskName = "agentpassage-gateway-restart"
)

type StatusInfo struct {
	Manager   string // "systemd", "launchd", "schtasks"
	Installed bool
	Enabled   bool // auto-start on login/boot enabled
	Running   bool
	UnitPath  string
	Detail    string
}

func binaryPath() (string, error) {
	if p, err := exec.LookPath("apx"); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			return abs, nil
		}
		return p, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

func UnitPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch runtime.GOOS {
	case "linux":
		cfgHome := os.Getenv("XDG_CONFIG_HOME")
		if cfgHome == "" {
			cfgHome = filepath.Join(home, ".config")
		}
		return filepath.Join(cfgHome, "systemd", "user", systemdUnitName), nil
	case "darwin":
		return filepath.Join(home, "Library", "LaunchAgents", launchdLabel+".plist"), nil
	case "windows":
		return winTaskName, nil
	default:
		return "", fmt.Errorf("unsupported OS %s", runtime.GOOS)
	}
}

// RenderSystemdUnit generates the systemd --user unit file content.
func RenderSystemdUnit(binPath, dataDir, pathEnv string) string {
	var envLines []string
	if pathEnv != "" {
		envLines = append(envLines, fmt.Sprintf("Environment=\"PATH=%s\"", pathEnv))
	}
	if dataDir != "" {
		envLines = append(envLines, fmt.Sprintf("Environment=\"APX_HOME=%s\"", dataDir))
	}
	envBlock := ""
	if len(envLines) > 0 {
		envBlock = strings.Join(envLines, "\n") + "\n"
	}
	return fmt.Sprintf(`[Unit]
Description=AgentPassage (apx) local ACP and API-key gateway
After=network.target

[Service]
Type=simple
ExecStart=%s serve
Restart=on-failure
RestartSec=2
%sPassEnvironment=HOME DBUS_SESSION_BUS_ADDRESS XDG_RUNTIME_DIR SSH_AUTH_SOCK

[Install]
WantedBy=default.target
`, binPath, envBlock)
}

// RenderLaunchdPlist generates the macOS LaunchAgent plist content.
func RenderLaunchdPlist(binPath, dataDir, pathEnv string, autoStart bool) string {
	logPath := filepath.Join(dataDir, "logs", "service.log")
	runAtLoad := "<true/>"
	if !autoStart {
		runAtLoad = "<false/>"
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>serve</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key>
    <string>%s</string>
    <key>APX_HOME</key>
    <string>%s</string>
  </dict>
  <key>RunAtLoad</key>
  %s
  <key>KeepAlive</key>
  <true/>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, launchdLabel, binPath, pathEnv, dataDir, runAtLoad, logPath, logPath)
}

func Install(dataDir string, autoStart bool) (string, error) {
	bin, err := binaryPath()
	if err != nil {
		return "", fmt.Errorf("resolve apx binary: %w", err)
	}
	pathEnv := os.Getenv("PATH")

	defer invalidateStatusCache()
	switch runtime.GOOS {
	case "linux":
		unitPath, err := UnitPath()
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
			return "", err
		}
		unit := RenderSystemdUnit(bin, dataDir, pathEnv)
		if err := os.WriteFile(unitPath, []byte(unit), 0o644); err != nil {
			return "", err
		}
		if out, err := procutil.HideWindow(exec.Command("systemctl", "--user", "daemon-reload")).CombinedOutput(); err != nil {
			return unitPath, fmt.Errorf("systemctl daemon-reload failed: %s (%w)", strings.TrimSpace(string(out)), err)
		}
		if autoStart {
			if out, err := procutil.HideWindow(exec.Command("systemctl", "--user", "enable", "--now", systemdUnitName)).CombinedOutput(); err != nil {
				return unitPath, fmt.Errorf("systemctl enable --now failed: %s (%w)", strings.TrimSpace(string(out)), err)
			}
		} else {
			_ = procutil.HideWindow(exec.Command("systemctl", "--user", "disable", systemdUnitName)).Run()
			if out, err := procutil.HideWindow(exec.Command("systemctl", "--user", "start", systemdUnitName)).CombinedOutput(); err != nil {
				return unitPath, fmt.Errorf("systemctl start failed: %s (%w)", strings.TrimSpace(string(out)), err)
			}
		}
		return unitPath, nil

	case "darwin":
		plistPath, err := UnitPath()
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
			return "", err
		}
		_ = os.MkdirAll(filepath.Join(dataDir, "logs"), 0o700)
		plist := RenderLaunchdPlist(bin, dataDir, pathEnv, autoStart)
		if err := os.WriteFile(plistPath, []byte(plist), 0o644); err != nil {
			return "", err
		}
		_ = procutil.HideWindow(exec.Command("launchctl", "unload", plistPath)).Run()
		if out, err := procutil.HideWindow(exec.Command("launchctl", "load", "-w", plistPath)).CombinedOutput(); err != nil {
			return plistPath, fmt.Errorf("launchctl load failed: %s (%w)", strings.TrimSpace(string(out)), err)
		}
		return plistPath, nil

	case "windows":
		taskXML := RenderWindowsTaskXML(bin, autoStart)
		tmp, err := os.CreateTemp("", "apx-task-*.xml")
		if err != nil {
			return winTaskName, fmt.Errorf("create task xml: %w", err)
		}
		tmpName := tmp.Name()
		defer os.Remove(tmpName)
		if _, err := tmp.WriteString(taskXML); err != nil {
			_ = tmp.Close()
			return winTaskName, fmt.Errorf("write task xml: %w", err)
		}
		if err := tmp.Close(); err != nil {
			return winTaskName, fmt.Errorf("close task xml: %w", err)
		}
		if out, err := procutil.HideWindow(exec.Command("schtasks", "/Create", "/F", "/TN", winTaskName, "/XML", tmpName)).CombinedOutput(); err != nil {
			return winTaskName, fmt.Errorf("schtasks create failed: %s (%w)", strings.TrimSpace(string(out)), err)
		}
		_ = procutil.HideWindow(exec.Command("schtasks", "/Run", "/TN", winTaskName)).Run()
		return winTaskName, nil

	default:
		return "", fmt.Errorf("background service not supported on %s", runtime.GOOS)
	}
}

// SetAutoStart enables or disables starting the apx service automatically on login/boot.
func SetAutoStart(dataDir string, enable bool) error {
	st := Status()
	if !st.Installed {
		if enable {
			_, err := Install(dataDir, true)
			return err
		}
		return nil
	}

	defer invalidateStatusCache()
	switch runtime.GOOS {
	case "linux":
		action := "disable"
		if enable {
			action = "enable"
		}
		if out, err := procutil.HideWindow(exec.Command("systemctl", "--user", action, systemdUnitName)).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl %s failed: %s (%w)", action, strings.TrimSpace(string(out)), err)
		}
		return nil

	case "darwin":
		bin, err := binaryPath()
		if err != nil {
			return err
		}
		plistPath, err := UnitPath()
		if err != nil {
			return err
		}
		plist := RenderLaunchdPlist(bin, dataDir, os.Getenv("PATH"), enable)
		if err := os.WriteFile(plistPath, []byte(plist), 0o644); err != nil {
			return err
		}
		_ = procutil.HideWindow(exec.Command("launchctl", "unload", plistPath)).Run()
		if out, err := procutil.HideWindow(exec.Command("launchctl", "load", "-w", plistPath)).CombinedOutput(); err != nil {
			return fmt.Errorf("launchctl reload failed: %s (%w)", strings.TrimSpace(string(out)), err)
		}
		return nil

	case "windows":
		flag := "/DISABLE"
		if enable {
			flag = "/ENABLE"
		}
		if out, err := procutil.HideWindow(exec.Command("schtasks", "/Change", "/TN", winTaskName, flag)).CombinedOutput(); err != nil {
			return fmt.Errorf("schtasks %s failed: %s (%w)", flag, strings.TrimSpace(string(out)), err)
		}
		return nil

	default:
		return fmt.Errorf("unsupported OS %s", runtime.GOOS)
	}
}

func Uninstall() error {
	defer invalidateStatusCache()
	switch runtime.GOOS {
	case "linux":
		unitPath, err := UnitPath()
		if err != nil {
			return err
		}
		_ = procutil.HideWindow(exec.Command("systemctl", "--user", "disable", "--now", systemdUnitName)).Run()
		_ = os.Remove(unitPath)
		_ = procutil.HideWindow(exec.Command("systemctl", "--user", "daemon-reload")).Run()
		return nil

	case "darwin":
		plistPath, err := UnitPath()
		if err != nil {
			return err
		}
		_ = procutil.HideWindow(exec.Command("launchctl", "unload", "-w", plistPath)).Run()
		_ = os.Remove(plistPath)
		return nil

	case "windows":
		_ = procutil.HideWindow(exec.Command("schtasks", "/End", "/TN", winTaskName)).Run()
		stopWindowsGateway()
		_ = procutil.HideWindow(exec.Command("schtasks", "/Delete", "/F", "/TN", winRestartTaskName)).Run()
		if out, err := procutil.HideWindow(exec.Command("schtasks", "/Delete", "/F", "/TN", winTaskName)).CombinedOutput(); err != nil {
			return fmt.Errorf("schtasks delete failed: %s (%w)", strings.TrimSpace(string(out)), err)
		}
		return nil

	default:
		return fmt.Errorf("unsupported OS %s", runtime.GOOS)
	}
}

func Start() error {
	defer invalidateStatusCache()
	switch runtime.GOOS {
	case "linux":
		if out, err := procutil.HideWindow(exec.Command("systemctl", "--user", "start", systemdUnitName)).CombinedOutput(); err != nil {
			return fmt.Errorf("%s (%w)", strings.TrimSpace(string(out)), err)
		}
		return nil
	case "darwin":
		p, err := UnitPath()
		if err != nil {
			return err
		}
		if out, err := procutil.HideWindow(exec.Command("launchctl", "load", "-w", p)).CombinedOutput(); err != nil {
			return fmt.Errorf("%s (%w)", strings.TrimSpace(string(out)), err)
		}
		return nil
	case "windows":
		if out, err := procutil.HideWindow(exec.Command("schtasks", "/Run", "/TN", winTaskName)).CombinedOutput(); err != nil {
			return fmt.Errorf("%s (%w)", strings.TrimSpace(string(out)), err)
		}
		return nil
	default:
		return fmt.Errorf("unsupported OS %s", runtime.GOOS)
	}
}

func Stop() error {
	defer invalidateStatusCache()
	switch runtime.GOOS {
	case "linux":
		if out, err := procutil.HideWindow(exec.Command("systemctl", "--user", "stop", systemdUnitName)).CombinedOutput(); err != nil {
			return fmt.Errorf("%s (%w)", strings.TrimSpace(string(out)), err)
		}
		return nil
	case "darwin":
		p, err := UnitPath()
		if err != nil {
			return err
		}
		if out, err := procutil.HideWindow(exec.Command("launchctl", "unload", p)).CombinedOutput(); err != nil {
			return fmt.Errorf("%s (%w)", strings.TrimSpace(string(out)), err)
		}
		return nil
	case "windows":
		// /End stops conhost.exe, not the gateway it started.
		out, err := procutil.HideWindow(exec.Command("schtasks", "/End", "/TN", winTaskName)).CombinedOutput()
		stopWindowsGateway()
		if err != nil {
			return fmt.Errorf("%s (%w)", strings.TrimSpace(string(out)), err)
		}
		return nil
	default:
		return fmt.Errorf("unsupported OS %s", runtime.GOOS)
	}
}

func Restart() error {
	defer invalidateStatusCache()
	switch runtime.GOOS {
	case "linux":
		if out, err := procutil.HideWindow(exec.Command("systemctl", "--user", "restart", systemdUnitName)).CombinedOutput(); err != nil {
			return fmt.Errorf("%s (%w)", strings.TrimSpace(string(out)), err)
		}
		return nil
	default:
		_ = Stop()
		return Start()
	}
}

func Status() StatusInfo {
	statusCacheMu.Lock()
	if statusCacheHas && statusNow().Sub(statusCacheAt) < statusCacheTTL {
		v := statusCacheVal
		statusCacheMu.Unlock()
		return v
	}
	gen := statusCacheGen
	statusCacheMu.Unlock()

	info := statusQueryFunc()

	statusCacheMu.Lock()
	if statusCacheGen == gen {
		statusCacheVal = info
		statusCacheAt = statusNow()
		statusCacheHas = true
	}
	statusCacheMu.Unlock()
	return info
}

func queryStatus() StatusInfo {
	unitPath, _ := UnitPath()
	info := StatusInfo{UnitPath: unitPath}

	switch runtime.GOOS {
	case "linux":
		info.Manager = "systemd"
		if _, err := os.Stat(unitPath); err == nil {
			info.Installed = true
		}
		if enOut, err := procutil.HideWindow(exec.Command("systemctl", "--user", "is-enabled", systemdUnitName)).CombinedOutput(); err == nil {
			info.Enabled = strings.TrimSpace(string(enOut)) == "enabled"
		}
		out, err := procutil.HideWindow(exec.Command("systemctl", "--user", "is-active", systemdUnitName)).CombinedOutput()
		state := strings.TrimSpace(string(out))
		if err == nil && state == "active" {
			info.Running = true
			info.Detail = "active (running)"
		} else if !info.Installed {
			info.Detail = "not installed"
		} else if state != "" {
			info.Detail = state
		} else {
			info.Detail = "stopped"
		}
	case "darwin":
		info.Manager = "launchd"
		if raw, err := os.ReadFile(unitPath); err == nil {
			info.Installed = true
			info.Enabled = strings.Contains(string(raw), "<key>RunAtLoad</key>\n  <true/>")
		}
		out, err := procutil.HideWindow(exec.Command("launchctl", "list", launchdLabel)).CombinedOutput()
		if err == nil {
			info.Running = true
			info.Detail = "loaded"
		} else if !info.Installed {
			info.Detail = "not installed"
		} else {
			info.Detail = strings.TrimSpace(string(out))
		}
	case "windows":
		info.Manager = "schtasks"
		out, err := procutil.HideWindow(exec.Command("schtasks", "/Query", "/TN", winTaskName)).CombinedOutput()
		if err == nil {
			info.Installed = true
			s := string(out)
			info.Enabled = !strings.Contains(s, "Disabled")
			info.Running = strings.Contains(s, "Running")
			if info.Running {
				info.Detail = "running"
			} else {
				info.Detail = "scheduled"
			}
		} else {
			info.Detail = "not installed"
		}
	}
	return info
}

func Logs(dataDir string, lines int) (string, error) {
	if lines <= 0 {
		lines = 50
	}
	if runtime.GOOS == "linux" {
		if _, err := exec.LookPath("journalctl"); err == nil {
			out, err := procutil.HideWindow(exec.Command("journalctl", "--user", "-u", systemdUnitName, "-n", strconv.Itoa(lines), "--no-pager")).CombinedOutput()
			if err == nil && len(strings.TrimSpace(string(out))) > 0 {
				return string(out), nil
			}
		}
	}
	logFile := filepath.Join(dataDir, "logs", "apx.log")
	raw, err := readTailLines(logFile, lines)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", logFile, err)
	}
	return raw, nil
}

// readTailLines reads only the tail of path sufficient to return the last
// `lines` non-empty trailing lines without loading a multi-megabyte log file.
func readTailLines(path string, lines int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	size := info.Size()
	if size == 0 {
		return "", nil
	}
	const (
		minChunk = 64 << 10
		maxRead  = 4 << 20
	)
	chunk := int64(minChunk)
	var data []byte
	for {
		if chunk > maxRead {
			chunk = maxRead
		}
		if chunk > size {
			chunk = size
		}
		offset := size - chunk
		buf := make([]byte, chunk)
		n, err := f.ReadAt(buf, offset)
		if err != nil && !errors.Is(err, io.EOF) && n == 0 {
			return "", err
		}
		data = buf[:n]
		if offset == 0 || chunk == maxRead || bytes.Count(data, []byte{'\n'}) > lines+1 {
			break
		}
		chunk *= 2
	}
	if size > int64(len(data)) {
		// Drop the potentially partial first line when starting mid-file.
		if idx := bytes.IndexByte(data, '\n'); idx >= 0 {
			data = data[idx+1:]
		}
	}
	all := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return strings.Join(all, "\n"), nil
}

// WindowsTaskCommand is what the Windows task runs. apx.exe is a console
// program, so a task that ran it directly would open a console window at every
// logon. conhost.exe --headless runs it with no window.
func WindowsTaskCommand(bin string) string {
	return fmt.Sprintf(`conhost.exe --headless "%s" serve`, bin)
}

func xmlEscape(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

// RenderWindowsTaskXML builds a Task Scheduler 1.2 XML definition that runs
// apx serve headlessly at logon, never stops on battery or after 72 hours,
// ignores duplicate starts, and restarts automatically on failure.
func RenderWindowsTaskXML(bin string, autoStart bool) string {
	enabled := "true"
	if !autoStart {
		enabled = "false"
	}
	args := fmt.Sprintf(`--headless "%s" serve`, bin)
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>AgentPassage (apx) local ACP and API-key gateway</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>%s</Enabled>
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>%s</Enabled>
    <Hidden>true</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <WakeToRun>false</WakeToRun>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>7</Priority>
    <RestartOnFailure>
      <Interval>PT1M</Interval>
      <Count>999</Count>
    </RestartOnFailure>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>conhost.exe</Command>
      <Arguments>%s</Arguments>
    </Exec>
  </Actions>
</Task>
`, enabled, enabled, xmlEscape(args))
}

// stopWindowsGateway ends the gateway the task started. Ending the task stops
// only conhost.exe, so the gateway would otherwise keep the port. It matches on
// this binary's path and the serve command, so agents the host app started
// with the same binary are left alone.
func windowsGatewayStopScript(bin string) string {
	// selfupdate may rename a running exe to apx.exe.old, apx.exe.old.<pid>,
	// or apx.old.exe, so match all of those in the same folder.
	dir, file := splitWindowsPath(bin)
	stem := windowsExecutableStem(file)
	if dir == "" || stem == "" {
		return "# invalid executable path"
	}
	cond := windowsBinaryNameCondition(stem)
	dir = strings.ReplaceAll(dir, "'", "''")
	return fmt.Sprintf(`Get-CimInstance Win32_Process | Where-Object { %s -and $_.ExecutablePath -and (Split-Path $_.ExecutablePath) -ieq '%s' -and $_.CommandLine -match '\sserve(\s|$)' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force }`,
		cond, dir)
}

// splitWindowsPath splits a Windows executable path cross-platform, matching
// PowerShell's Split-Path semantics: separators are normalized to backslashes
// and drive roots keep their trailing backslash. Invalid paths, empty file
// names, and drive-relative paths return empty strings.
func splitWindowsPath(p string) (dir, base string) {
	p = strings.ReplaceAll(p, "/", `\`)
	if p == "" || strings.HasSuffix(p, `\`) {
		return "", ""
	}
	if len(p) >= 2 && p[1] == ':' && (len(p) == 2 || p[2] != '\\') {
		return "", ""
	}
	i := strings.LastIndexByte(p, '\\')
	if i < 0 {
		return ".", p
	}
	dir, base = p[:i], p[i+1:]
	if base == "" {
		return "", ""
	}
	if i == 0 {
		dir = `\`
	} else if len(dir) == 2 && dir[1] == ':' {
		dir += "\\"
	} else if len(dir) >= 2 && dir[1] == ':' && dir[2] != '\\' {
		return "", ""
	}
	return dir, base
}

func windowsExecutableStem(file string) string {
	if len(file) >= 4 && strings.EqualFold(file[len(file)-4:], ".exe") {
		return file[:len(file)-4]
	}
	return file
}

func windowsBinaryNameCondition(stem string) string {
	exe := stem + ".exe"
	quote := func(s string) string { return strings.ReplaceAll(s, "'", "''") }
	return fmt.Sprintf(
		`($_.Name -ieq '%s' -or $_.Name -ieq '%s' -or $_.Name -ieq '%s' -or $_.Name -imatch '^%s\.old\.[0-9]+$')`,
		quote(exe), quote(exe+".old"), quote(stem+".old.exe"), quote(regexp.QuoteMeta(exe)),
	)
}

func stopWindowsGateway() {
	if runtime.GOOS != "windows" {
		return
	}
	bin, err := binaryPath()
	if err != nil {
		return
	}
	ps := windowsGatewayStopScript(bin)
	_ = procutil.HideWindow(exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", ps)).Run()
}

// RestartExitCode is the exit status of a gateway that stops so the service
// manager can start the new binary. It is non-zero because systemd's
// Restart=on-failure only restarts a failed exit.
const RestartExitCode = 75

// SelfRestartable reports whether this process was started by the installed
// service, so that stopping it makes the service bring up the new binary. A
// gateway started by hand must keep running instead.
func SelfRestartable() bool {
	st := Status()
	return st.Installed && st.Running
}

// ScheduleRestart arranges for the service to start again once this process has
// exited. On Linux and macOS the service manager restarts the process after
// RestartExitCode, so there is nothing to do. On Windows the scheduled task has
// no restart policy, and Task Scheduler kills everything the task started when
// its instance ends, so a helper started here would die with it. Instead this
// asks Task Scheduler to run a separate one-off task that ends and re-runs the
// gateway task.
func ScheduleRestart(dataDir string) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	script := filepath.Join(dataDir, "restart-gateway.cmd")
	if err := os.WriteFile(script, []byte(windowsRestartScript()), 0o644); err != nil {
		return err
	}
	tr := fmt.Sprintf(`conhost.exe --headless cmd /c "%s"`, script)
	if out, err := procutil.HideWindow(exec.Command("schtasks", "/Create", "/F", "/SC", "ONCE", "/ST", "23:59", "/TN", winRestartTaskName, "/TR", tr)).CombinedOutput(); err != nil {
		return fmt.Errorf("schtasks create failed: %s (%w)", strings.TrimSpace(string(out)), err)
	}
	if out, err := procutil.HideWindow(exec.Command("schtasks", "/Run", "/TN", winRestartTaskName)).CombinedOutput(); err != nil {
		return fmt.Errorf("schtasks run failed: %s (%w)", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// windowsRestartScript ends the gateway task and runs it again. The task's
// conhost.exe stays alive after the gateway exits, so Windows still counts the
// task as running and would ignore a plain /Run.
func windowsRestartScript() string {
	lines := []string{
		"@echo off",
		"ping -n 4 127.0.0.1 >nul",
		"schtasks /End /TN " + winTaskName,
		"ping -n 3 127.0.0.1 >nul",
		"schtasks /Run /TN " + winTaskName,
		"",
	}
	return strings.Join(lines, "\r\n")
}
