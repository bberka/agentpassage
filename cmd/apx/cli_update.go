package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/selfupdate"
	"github.com/bberka/agentpassage/internal/service"
)

type updateDeps struct {
	stdout           io.Writer
	stdin            io.Reader
	currentVersion   string
	currentCommit    string
	selfPID          int
	resolveExe       func() (string, error)
	checkLatest      func(ctx context.Context, repo, branch string) (selfupdate.CommitInfo, error)
	fetchSource      func(ctx context.Context, repo, branch, destDir string) (string, error)
	buildBinary      func(ctx context.Context, srcDir, outPath, commit string) error
	verifyBinary     func(ctx context.Context, binPath string) (string, error)
	replaceBinary    func(newBinPath, targetPath string) error
	serviceStatus    func() service.StatusInfo
	serviceRestart   func() error
	waitServiceReady func(ctx context.Context, commit string) bool
	findOldProcesses func(targetPath string, replacedAt time.Time, selfPID int) ([]selfupdate.ProcessInfo, error)
	terminateProcess func(pid int) error
	discoverTools    func(includeRegistry bool) ([]selfupdate.ToolTarget, error)
	runToolUpdate    func(ctx context.Context, target selfupdate.ToolTarget, logFn func(string)) error
	now              func() time.Time
}

func defaultUpdateDeps() updateDeps {
	return updateDeps{
		stdout:         os.Stdout,
		stdin:          os.Stdin,
		currentVersion: gateway.BuildVersion(),
		currentCommit:  gateway.Commit,
		selfPID:        os.Getpid(),
		resolveExe: func() (string, error) {
			exe, err := os.Executable()
			if err != nil {
				return "", err
			}
			if resolved, err := filepath.EvalSymlinks(exe); err == nil {
				return resolved, nil
			}
			return exe, nil
		},
		checkLatest: func(ctx context.Context, repo, branch string) (selfupdate.CommitInfo, error) {
			return selfupdate.CheckLatest(ctx, nil, "", repo, branch)
		},
		fetchSource: func(ctx context.Context, repo, branch, destDir string) (string, error) {
			return selfupdate.FetchSource(ctx, nil, repo, branch, destDir)
		},
		buildBinary:      selfupdate.BuildBinary,
		verifyBinary:     selfupdate.VerifyBinary,
		replaceBinary:    selfupdate.ReplaceBinary,
		serviceStatus:    service.Status,
		serviceRestart:   service.Restart,
		waitServiceReady: waitLocalGatewayCommit,
		findOldProcesses: selfupdate.FindOldProcesses,
		terminateProcess: selfupdate.TerminateProcess,
		discoverTools: func(includeRegistry bool) ([]selfupdate.ToolTarget, error) {
			dataDir, err := config.DataDir()
			if err != nil {
				return nil, err
			}
			reg, _ := descriptors.LoadRegistry(dataDir)
			return selfupdate.DiscoverToolTargets(reg, selfupdate.DiscoverOptions{
				IncludeRegistry: includeRegistry,
			}), nil
		},
		runToolUpdate: func(ctx context.Context, target selfupdate.ToolTarget, logFn func(string)) error {
			dataDir, err := config.DataDir()
			if err != nil {
				return err
			}
			return selfupdate.RunToolUpdate(ctx, dataDir, target, logFn)
		},
		now: time.Now,
	}
}

func cmdUpdate(args []string) error {
	return runUpdate(args, defaultUpdateDeps())
}

func runUpdate(args []string, deps updateDeps) error {
	defaultRepo := os.Getenv("APX_REPO")
	if defaultRepo == "" {
		defaultRepo = selfupdate.DefaultRepo
	}
	defaultBranch := os.Getenv("APX_BRANCH")
	if defaultBranch == "" {
		defaultBranch = selfupdate.DefaultBranch
	}

	// Support ergonomic subcommands before flags: `apx update all ...` / `apx update tools ...`.
	subAll := false
	subTools := false
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch strings.ToLower(args[0]) {
		case "all":
			subAll = true
			args = args[1:]
		case "tools", "clis", "cli":
			subTools = true
			args = args[1:]
		}
	}

	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(deps.stdout)
	checkOnly := fs.Bool("check", false, "only check if updates are available")
	yes := fs.Bool("yes", false, "install and restart service without prompting (keeps other old processes unless --close-old)")
	yesShort := fs.Bool("y", false, "alias for --yes")
	force := fs.Bool("force", false, "reinstall apx even if already on the latest commit")
	updateAll := fs.Bool("all", false, "update apx, sync the ACP registry, and update all installed CLIs and ACP adapters")
	toolsOnly := fs.Bool("tools", false, "sync the ACP registry and update installed CLIs and ACP adapters (skip apx self-update)")
	noRegistry := fs.Bool("no-registry", false, "skip syncing the official ACP registry when updating tools")
	doRestart := fs.Bool("restart", false, "restart the background service after updating without prompting")
	noRestart := fs.Bool("no-restart", false, "do not restart the background service after updating")
	closeOld := fs.Bool("close-old", false, "close all old apx processes after updating without prompting")
	keepOld := fs.Bool("keep-old", false, "keep old apx processes running without prompting")
	repo := fs.String("repo", defaultRepo, "GitHub repository (owner/name)")
	branch := fs.String("branch", defaultBranch, "Git branch to update from")
	dest := fs.String("dest", "", "binary path to replace (default: current apx executable)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	wantAll := *updateAll || subAll
	wantTools := *toolsOnly || subTools
	if wantAll && wantTools {
		return fmt.Errorf("cannot combine --all and --tools")
	}

	assumeYes := *yes || *yesShort
	if *doRestart && *noRestart {
		return fmt.Errorf("cannot combine --restart and --no-restart")
	}
	if *closeOld && *keepOld {
		return fmt.Errorf("cannot combine --close-old and --keep-old")
	}

	reader := bufio.NewReader(deps.stdin)
	var selfErr error
	if !wantTools {
		selfErr = runSelfUpdate(deps, reader, selfUpdateOpts{
			checkOnly: *checkOnly,
			assumeYes: assumeYes,
			force:     *force,
			doRestart: *doRestart,
			noRestart: *noRestart,
			closeOld:  *closeOld,
			keepOld:   *keepOld,
			repo:      *repo,
			branch:    *branch,
			dest:      strings.TrimSpace(*dest),
		})
		if !wantAll {
			return selfErr
		}
		if selfErr != nil {
			fmt.Fprintf(deps.stdout, "Warning: apx self-update failed: %v\n", selfErr)
		}
		fmt.Fprintln(deps.stdout)
	}

	toolsErr := runToolsUpdate(deps, reader, toolsUpdateOpts{
		checkOnly:       *checkOnly,
		assumeYes:       assumeYes,
		includeRegistry: !*noRegistry,
		filterIDs:       fs.Args(),
	})
	if selfErr != nil && toolsErr != nil {
		return fmt.Errorf("apx self-update failed (%v) and %w", selfErr, toolsErr)
	}
	if selfErr != nil {
		return selfErr
	}
	return toolsErr
}

type selfUpdateOpts struct {
	checkOnly bool
	assumeYes bool
	force     bool
	doRestart bool
	noRestart bool
	closeOld  bool
	keepOld   bool
	repo      string
	branch    string
	dest      string
}

func runSelfUpdate(deps updateDeps, reader *bufio.Reader, opts selfUpdateOpts) error {
	targetPath := opts.dest
	if targetPath == "" {
		var err error
		targetPath, err = deps.resolveExe()
		if err != nil {
			return fmt.Errorf("locate current apx binary: %w", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	latest, err := deps.checkLatest(ctx, opts.repo, opts.branch)
	cancel()
	if err != nil {
		return err
	}

	fmt.Fprintf(deps.stdout, "Current: apx %s\n", deps.currentVersion)
	latestLine := latest.ShortSHA
	if latest.Subject != "" {
		latestLine += " — " + latest.Subject
	}
	fmt.Fprintf(deps.stdout, "Latest:  %s (%s@%s)\n", latestLine, opts.repo, opts.branch)

	upToDate := selfupdate.SameCommit(deps.currentCommit, latest.SHA)
	if upToDate && !opts.force {
		fmt.Fprintln(deps.stdout, "apx is already up to date.")
		return nil
	}
	if opts.checkOnly {
		if upToDate {
			fmt.Fprintln(deps.stdout, "apx is already up to date.")
		} else {
			fmt.Fprintln(deps.stdout, "Update available. Run 'apx update' to install.")
		}
		return nil
	}

	if !opts.assumeYes {
		if !promptConfirm(deps.stdout, reader, fmt.Sprintf("Install update to %s?", targetPath)) {
			fmt.Fprintln(deps.stdout, "Update cancelled.")
			return nil
		}
	}

	tmpDir, err := os.MkdirTemp("", "apx-update-*")
	if err != nil {
		return fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	srcDir := filepath.Join(tmpDir, "src")
	fmt.Fprintf(deps.stdout, "Downloading %s@%s...\n", opts.repo, opts.branch)
	fetchCtx, fetchCancel := context.WithTimeout(context.Background(), 3*time.Minute)
	clonedCommit, err := deps.fetchSource(fetchCtx, opts.repo, opts.branch, srcDir)
	fetchCancel()
	if err != nil {
		return err
	}
	buildCommit := clonedCommit
	if buildCommit == "" {
		buildCommit = latest.ShortSHA
	}

	outName := "apx"
	if runtime.GOOS == "windows" {
		outName = "apx.exe"
	}
	builtBin := filepath.Join(tmpDir, outName)
	fmt.Fprintln(deps.stdout, "Building apx from source...")
	buildCtx, buildCancel := context.WithTimeout(context.Background(), 5*time.Minute)
	err = deps.buildBinary(buildCtx, srcDir, builtBin, buildCommit)
	buildCancel()
	if err != nil {
		return err
	}

	verifyCtx, verifyCancel := context.WithTimeout(context.Background(), 30*time.Second)
	newVersion, err := deps.verifyBinary(verifyCtx, builtBin)
	verifyCancel()
	if err != nil {
		return fmt.Errorf("%w; nothing was installed", err)
	}

	if err := deps.replaceBinary(builtBin, targetPath); err != nil {
		return err
	}
	replacedAt := deps.now()

	if newVersion != "" {
		fmt.Fprintf(deps.stdout, "Installed %s at %s\n", newVersion, targetPath)
	} else {
		fmt.Fprintf(deps.stdout, "Installed apx (%s) at %s\n", buildCommit, targetPath)
	}

	// Handle background service restart.
	st := deps.serviceStatus()
	if st.Installed {
		shouldRestart := false
		switch {
		case opts.noRestart:
			fmt.Fprintln(deps.stdout, "Skipped restarting apx service (--no-restart). Run 'apx service restart' when ready.")
		case opts.doRestart || opts.assumeYes:
			shouldRestart = true
		default:
			if promptConfirm(deps.stdout, reader, "Restart the apx background service now?") {
				shouldRestart = true
			} else {
				fmt.Fprintln(deps.stdout, "Service not restarted; it is still running the previous version. Run 'apx service restart' when ready.")
			}
		}

		if shouldRestart {
			if err := deps.serviceRestart(); err != nil {
				fmt.Fprintf(deps.stdout, "Warning: failed to restart apx service: %v\n", err)
			} else {
				waitCtx, waitCancel := context.WithTimeout(context.Background(), 8*time.Second)
				ready := deps.waitServiceReady(waitCtx, buildCommit)
				waitCancel()
				if ready && buildCommit != "" {
					fmt.Fprintf(deps.stdout, "Restarted apx service (serving %s).\n", buildCommit)
				} else {
					fmt.Fprintln(deps.stdout, "Restarted apx service.")
				}
			}
		}
	}

	// Check for remaining processes still running the previous binary.
	oldProcs, err := deps.findOldProcesses(targetPath, replacedAt, deps.selfPID)
	if err != nil || len(oldProcs) == 0 {
		return nil
	}

	fmt.Fprintf(deps.stdout, "\n%d old apx process(es) still running:\n", len(oldProcs))
	hasHostOwned := false
	for _, p := range oldProcs {
		fmt.Fprintf(deps.stdout, "  PID %-6d  %-6s  %s\n", p.PID, p.Kind, p.Command)
		if p.Kind == "acp" || p.Kind == "mcp" {
			hasHostOwned = true
		}
	}
	if hasHostOwned {
		fmt.Fprintln(deps.stdout, "Note: apx acp/mcp processes belong to host apps (e.g. T3 Code); closing them interrupts active sessions.")
	}

	shouldClose := false
	switch {
	case opts.closeOld:
		shouldClose = true
	case opts.keepOld:
		fmt.Fprintln(deps.stdout, "Keeping old apx processes running (--keep-old).")
	case opts.assumeYes:
		fmt.Fprintln(deps.stdout, "Keeping old apx processes running (pass --close-old to terminate them).")
	default:
		shouldClose = promptKeepOrClose(deps.stdout, reader)
		if !shouldClose {
			fmt.Fprintln(deps.stdout, "Keeping old apx processes running.")
		}
	}

	if shouldClose {
		closed := 0
		for _, p := range oldProcs {
			if err := deps.terminateProcess(p.PID); err != nil {
				fmt.Fprintf(deps.stdout, "Warning: could not close PID %d: %v\n", p.PID, err)
				continue
			}
			closed++
		}
		fmt.Fprintf(deps.stdout, "Closed %d/%d old apx process(es).\n", closed, len(oldProcs))
	}

	return nil
}

type toolsUpdateOpts struct {
	checkOnly       bool
	assumeYes       bool
	includeRegistry bool
	filterIDs       []string
}

func runToolsUpdate(deps updateDeps, reader *bufio.Reader, opts toolsUpdateOpts) error {
	if deps.discoverTools == nil || deps.runToolUpdate == nil {
		return fmt.Errorf("tool updater is not configured")
	}

	allTargets, err := deps.discoverTools(opts.includeRegistry)
	if err != nil {
		return fmt.Errorf("discover installed CLIs and tools: %w", err)
	}
	targets, missing := selfupdate.FilterToolTargets(allTargets, opts.filterIDs)
	if len(missing) > 0 {
		return fmt.Errorf("no installed updatable tool matching: %s", strings.Join(missing, ", "))
	}
	if len(targets) == 0 {
		fmt.Fprintln(deps.stdout, "No installed CLIs or ACP adapters found to update.")
		return nil
	}

	fmt.Fprintf(deps.stdout, "Installed CLIs & tools (%d):\n", len(targets))
	for _, t := range targets {
		fmt.Fprintf(deps.stdout, "  %-14s %-24s %s\n", t.ID, t.Name, t.Method)
	}
	if opts.checkOnly {
		fmt.Fprintln(deps.stdout, "Run 'apx update all' or 'apx update tools' to update them.")
		return nil
	}

	if !opts.assumeYes {
		if !promptConfirm(deps.stdout, reader, fmt.Sprintf("Update %d tool(s)?", len(targets))) {
			fmt.Fprintln(deps.stdout, "Tool updates cancelled.")
			return nil
		}
	}

	succeeded := 0
	var failed []string
	for i := 0; i < len(targets); i++ {
		t := targets[i]
		fmt.Fprintf(deps.stdout, "\n[%d/%d] Updating %s (%s)...\n", i+1, len(targets), t.Name, t.Method)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		err := deps.runToolUpdate(ctx, t, func(line string) {
			fmt.Fprintf(deps.stdout, "  %s\n", line)
		})
		cancel()
		if err != nil {
			fmt.Fprintf(deps.stdout, "✗ %s failed: %v\n", t.Name, err)
			failed = append(failed, t.ID)
			continue
		}
		fmt.Fprintf(deps.stdout, "✓ %s updated.\n", t.Name)
		succeeded++

		// After syncing the registry, refresh remaining ACP targets so they pick up newly synced URLs/versions.
		if t.IsRegistry && i+1 < len(targets) {
			if refreshedAll, rErr := deps.discoverTools(opts.includeRegistry); rErr == nil {
				if refreshed, _ := selfupdate.FilterToolTargets(refreshedAll, opts.filterIDs); len(refreshed) > 0 {
					byID := make(map[string]selfupdate.ToolTarget, len(refreshed))
					for _, rt := range refreshed {
						byID[rt.ID] = rt
					}
					for j := i + 1; j < len(targets); j++ {
						if updated, ok := byID[targets[j].ID]; ok {
							targets[j] = updated
						}
					}
				}
			}
		}
	}

	fmt.Fprintf(deps.stdout, "\nUpdated %d/%d tool(s).\n", succeeded, len(targets))
	if len(failed) > 0 {
		return fmt.Errorf("%d tool update(s) failed (%s)", len(failed), strings.Join(failed, ", "))
	}
	return nil
}

func promptConfirm(w io.Writer, reader *bufio.Reader, prompt string) bool {
	fmt.Fprintf(w, "%s [y/N]: ", prompt)
	line, err := reader.ReadString('\n')
	if err != nil && len(strings.TrimSpace(line)) == 0 {
		return false
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes"
}

func promptKeepOrClose(w io.Writer, reader *bufio.Reader) bool {
	fmt.Fprint(w, "Close old apx processes? [k]eep / [c]lose all (default: keep): ")
	line, err := reader.ReadString('\n')
	if err != nil && len(strings.TrimSpace(line)) == 0 {
		return false
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "c" || ans == "close" || ans == "all" || ans == "y" || ans == "yes"
}

func waitLocalGatewayCommit(ctx context.Context, wantCommit string) bool {
	if wantCommit == "" {
		return false
	}
	port := 8787
	bind := "127.0.0.1"
	if dataDir, err := config.DataDir(); err == nil {
		if cfg, _, err := config.Load(dataDir); err == nil {
			if cfg.Server.Port > 0 {
				port = cfg.Server.Port
			}
			if cfg.Server.Bind != "" && cfg.Server.Bind != "0.0.0.0" && cfg.Server.Bind != "::" {
				bind = cfg.Server.Bind
			}
		}
	}
	url := fmt.Sprintf("http://%s:%d/healthz", bind, port)
	client := &http.Client{Timeout: 2 * time.Second}

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		if checkHealthzCommit(ctx, client, url, wantCommit) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

func checkHealthzCommit(ctx context.Context, client *http.Client, url, wantCommit string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var payload struct {
		Commit string `json:"commit"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&payload); err != nil {
		return false
	}
	return selfupdate.SameCommit(payload.Commit, wantCommit)
}
