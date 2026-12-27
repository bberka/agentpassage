package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/selfupdate"
	"github.com/bberka/agentpassage/internal/service"
)

type updateRowStatus int

const (
	updateRowIdle updateRowStatus = iota
	updateRowRunning
	updateRowDone
	updateRowSkipped
	updateRowFailed
)

type updateRow struct {
	id       string
	name     string
	method   string
	isApx    bool
	target   selfupdate.ToolTarget
	selected bool
	status   updateRowStatus
	detail   string
}

type updateEventMsg struct {
	rowIdx          int
	status          updateRowStatus
	detail          string
	line            string
	registryUpdated bool
	done            bool
	succeeded       int
	failed          int
}

type updateModalState struct {
	rows      []updateRow
	cursor    int
	running   bool
	finished  bool
	succeeded int
	failed    int
	lines     []string
	cancel    context.CancelFunc
	ch        chan updateEventMsg
}

// Package-level hooks for deterministic tests (never touch network or real binaries in tests).
var (
	tuiDiscoverUpdateTools = func(reg *descriptors.Registry) []selfupdate.ToolTarget {
		return selfupdate.DiscoverToolTargets(reg, selfupdate.DiscoverOptions{IncludeRegistry: true})
	}
	tuiRunSelfUpdate = runTUISelfUpdate
	tuiRunToolUpdate = selfupdate.RunToolUpdate
)

func (a *App) openUpdateModal() {
	targets := tuiDiscoverUpdateTools(a.srv.Registry())
	rows := make([]updateRow, 0, len(targets)+1)
	rows = append(rows, updateRow{
		id:       "apx",
		name:     "AgentPassage (apx)",
		method:   "rebuild from source (" + gateway.BuildVersion() + ")",
		isApx:    true,
		selected: true,
	})
	for _, t := range targets {
		rows = append(rows, updateRow{
			id:       t.ID,
			name:     t.Name,
			method:   t.Method,
			target:   t,
			selected: true,
		})
	}
	a.updater = &updateModalState{
		rows: rows,
	}
	a.modal = modalUpdate
}

func (a *App) startGlobalUpdate() tea.Cmd {
	st := a.updater
	if st == nil || st.running {
		return nil
	}
	var queue []int
	for i := range st.rows {
		if st.rows[i].selected {
			st.rows[i].status = updateRowIdle
			st.rows[i].detail = ""
			queue = append(queue, i)
		} else {
			st.rows[i].status = updateRowSkipped
			st.rows[i].detail = "skipped"
		}
	}
	if len(queue) == 0 {
		a.setStatus("Select at least one item to update.", true)
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan updateEventMsg, 256)
	st.running = true
	st.finished = false
	st.succeeded = 0
	st.failed = 0
	st.lines = nil
	st.cancel = cancel
	st.ch = ch

	rowsCopy := append([]updateRow(nil), st.rows...)
	dataDir := a.srv.DataDir()

	go runGlobalUpdateQueue(ctx, dataDir, rowsCopy, queue, ch)
	return waitUpdateEventCmd(ch)
}

func sendUpdateEvent(ctx context.Context, ch chan<- updateEventMsg, ev updateEventMsg) bool {
	select {
	case ch <- ev:
		return true
	case <-ctx.Done():
		return false
	}
}

func runGlobalUpdateQueue(ctx context.Context, dataDir string, rows []updateRow, queue []int, ch chan<- updateEventMsg) {
	defer close(ch)
	succeeded := 0
	failed := 0

	for step, idx := range queue {
		if ctx.Err() != nil {
			break
		}
		row := rows[idx]
		if !sendUpdateEvent(ctx, ch, updateEventMsg{
			rowIdx: idx,
			status: updateRowRunning,
			line:   fmt.Sprintf("→ [%d/%d] Updating %s (%s)...", step+1, len(queue), row.name, row.method),
		}) {
			return
		}

		emit := func(line string) {
			sendUpdateEvent(ctx, ch, updateEventMsg{rowIdx: idx, line: "  " + line})
		}

		var err error
		if row.isApx {
			err = tuiRunSelfUpdate(ctx, emit)
		} else {
			err = tuiRunToolUpdate(ctx, dataDir, row.target, emit)
		}

		if err != nil {
			failed++
			if !sendUpdateEvent(ctx, ch, updateEventMsg{
				rowIdx: idx,
				status: updateRowFailed,
				detail: err.Error(),
				line:   fmt.Sprintf("✗ %s failed: %v", row.name, err),
			}) {
				return
			}
			continue
		}

		succeeded++
		ev := updateEventMsg{
			rowIdx: idx,
			status: updateRowDone,
			detail: "updated",
			line:   fmt.Sprintf("✓ %s updated.", row.name),
		}
		if row.target.IsRegistry {
			ev.registryUpdated = true
			// Refresh remaining ACP tool descriptors from the newly synced registry.
			if reg, _ := descriptors.LoadRegistry(dataDir); reg != nil {
				refreshed := tuiDiscoverUpdateTools(reg)
				byID := make(map[string]selfupdate.ToolTarget, len(refreshed))
				for _, rt := range refreshed {
					byID[rt.ID] = rt
				}
				for _, nextIdx := range queue[step+1:] {
					if updated, ok := byID[rows[nextIdx].id]; ok {
						rows[nextIdx].target = updated
					}
				}
			}
		}
		if !sendUpdateEvent(ctx, ch, ev) {
			return
		}
	}

	sendUpdateEvent(ctx, ch, updateEventMsg{
		done:      true,
		succeeded: succeeded,
		failed:    failed,
	})
}

func runTUISelfUpdate(ctx context.Context, emit func(string)) error {
	repo := os.Getenv("APX_REPO")
	if repo == "" {
		repo = selfupdate.DefaultRepo
	}
	branch := os.Getenv("APX_BRANCH")
	if branch == "" {
		branch = selfupdate.DefaultBranch
	}

	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate apx binary: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}

	checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	latest, err := selfupdate.CheckLatest(checkCtx, nil, "", repo, branch)
	cancel()
	if err != nil {
		return err
	}
	if selfupdate.SameCommit(gateway.Commit, latest.SHA) {
		emit("apx is already up to date (" + latest.ShortSHA + ")")
		return nil
	}

	tmpDir, err := os.MkdirTemp("", "apx-tui-update-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	srcDir := filepath.Join(tmpDir, "src")
	emit(fmt.Sprintf("Downloading %s@%s (%s)...", repo, branch, latest.ShortSHA))
	fetchCtx, fetchCancel := context.WithTimeout(ctx, 3*time.Minute)
	clonedCommit, err := selfupdate.FetchSource(fetchCtx, nil, repo, branch, srcDir)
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
	emit("Building apx from source...")
	buildCtx, buildCancel := context.WithTimeout(ctx, 5*time.Minute)
	err = selfupdate.BuildBinary(buildCtx, srcDir, builtBin, buildCommit)
	buildCancel()
	if err != nil {
		return err
	}

	verifyCtx, verifyCancel := context.WithTimeout(ctx, 30*time.Second)
	ver, err := selfupdate.VerifyBinary(verifyCtx, builtBin)
	verifyCancel()
	if err != nil {
		return err
	}

	if err := selfupdate.ReplaceBinary(builtBin, exePath); err != nil {
		return err
	}
	if ver != "" {
		emit("Installed " + ver)
	} else {
		emit("Installed apx (" + buildCommit + ")")
	}

	st := service.Status()
	if st.Installed {
		if err := service.Restart(); err != nil {
			emit("Warning: service restart failed: " + err.Error())
		} else {
			emit("Restarted apx background service")
		}
	}
	return nil
}

func waitUpdateEventCmd(ch <-chan updateEventMsg) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return updateEventMsg{done: true}
		}
		return ev
	}
}

func (a *App) handleUpdateEvent(ev updateEventMsg) (tea.Model, tea.Cmd) {
	st := a.updater
	if st == nil {
		return a, nil
	}
	if ev.line != "" {
		st.lines = append(st.lines, ev.line)
		if len(st.lines) > 200 {
			st.lines = st.lines[len(st.lines)-200:]
		}
	}
	if ev.rowIdx >= 0 && ev.rowIdx < len(st.rows) && ev.status != updateRowIdle {
		st.rows[ev.rowIdx].status = ev.status
		if ev.detail != "" {
			st.rows[ev.rowIdx].detail = ev.detail
		}
	}
	if ev.registryUpdated {
		reg, _ := descriptors.LoadRegistry(a.srv.DataDir())
		a.srv.ACP().SetRegistry(reg)
		a.detected = reg.DetectInstalled()
	}
	if ev.done {
		st.running = false
		st.finished = true
		st.succeeded = ev.succeeded
		st.failed = ev.failed
		a.detected = a.srv.Registry().DetectInstalled()
		if ev.failed > 0 {
			a.setStatus(fmt.Sprintf("Updated %d item(s), %d failed", ev.succeeded, ev.failed), true)
		} else {
			a.setStatus(fmt.Sprintf("Updated %d item(s)", ev.succeeded), false)
		}
		return a, nil
	}
	return a, waitUpdateEventCmd(st.ch)
}

func (a *App) updateUpdateModal(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	st := a.updater
	if st == nil {
		a.modal = modalNone
		return a, nil
	}
	switch msg.String() {
	case "esc", "q":
		if st.running && st.cancel != nil {
			st.cancel()
			st.running = false
			st.finished = true
			st.lines = append(st.lines, "✗ Cancelled by user.")
			a.setStatus("Global update cancelled", true)
			return a, nil
		}
		a.updater = nil
		a.modal = modalNone
		return a, nil
	case "up", "k":
		if st.cursor > 0 {
			st.cursor--
		}
	case "down", "j":
		if st.cursor < len(st.rows)-1 {
			st.cursor++
		}
	case " ":
		if !st.running && len(st.rows) > 0 {
			st.rows[st.cursor].selected = !st.rows[st.cursor].selected
		}
	case "a":
		if !st.running && len(st.rows) > 0 {
			allSelected := true
			for _, r := range st.rows {
				if !r.selected {
					allSelected = false
					break
				}
			}
			for i := range st.rows {
				st.rows[i].selected = !allSelected
			}
		}
	case "r":
		if !st.running {
			a.openUpdateModal()
		}
	case "enter":
		if !st.running {
			return a, a.startGlobalUpdate()
		}
	}
	return a, nil
}

func (a *App) viewUpdateModal() string {
	st := a.updater
	if st == nil {
		return ""
	}
	cardW := clamp(a.width-10, 58, 92)
	innerW := cardW - 6

	spinFrames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	statusBadge := a.styles.Muted.Render(fmt.Sprintf("%d item(s)", len(st.rows)))
	if st.running {
		frame := spinFrames[a.spinTick%len(spinFrames)]
		statusBadge = a.styles.StateBusy.Render(frame + " Updating...")
	} else if st.finished {
		if st.failed > 0 {
			statusBadge = a.styles.StateErr.Render(fmt.Sprintf("✗ %d ok, %d failed", st.succeeded, st.failed))
		} else {
			statusBadge = a.styles.StateReady.Render(fmt.Sprintf("✓ %d updated", st.succeeded))
		}
	}

	var lines []string
	lines = append(lines, a.styles.Title.Render("Global Update (apx + CLIs)")+"   "+statusBadge)
	lines = append(lines, a.styles.Divider.Render(strings.Repeat("─", innerW)))

	maxRows := clamp(a.height-18, 4, 10)
	if !st.running && len(st.lines) == 0 {
		maxRows = clamp(a.height-12, 5, 16)
	}
	start := 0
	if len(st.rows) > maxRows {
		start = clamp(st.cursor-maxRows/2, 0, len(st.rows)-maxRows)
	}
	end := min(start+maxRows, len(st.rows))

	nameW := clamp(innerW/3, 18, 28)
	for i := start; i < end; i++ {
		r := st.rows[i]
		mark := "[ ]"
		if r.selected {
			mark = "[x]"
		}
		prefix := "  "
		if i == st.cursor {
			prefix = "> "
		}
		var stateStr string
		switch r.status {
		case updateRowRunning:
			frame := spinFrames[a.spinTick%len(spinFrames)]
			stateStr = a.styles.StateBusy.Render(frame + " updating")
		case updateRowDone:
			stateStr = a.styles.StateReady.Render("✓ done")
		case updateRowFailed:
			stateStr = a.styles.StateErr.Render("✗ failed")
		case updateRowSkipped:
			stateStr = a.styles.Muted.Render("skipped")
		default:
			stateStr = a.styles.Muted.Render(truncate(r.method, max(innerW-nameW-10, 12)))
		}
		left := fmt.Sprintf("%s%s %-*s", prefix, mark, nameW, truncate(r.name, nameW))
		if i == st.cursor {
			lines = append(lines, a.styles.Selected.Render(left)+"  "+stateStr)
		} else {
			lines = append(lines, left+"  "+stateStr)
		}
	}

	if st.running || len(st.lines) > 0 {
		lines = append(lines, a.styles.Divider.Render(strings.Repeat("─", innerW)))
		maxLog := clamp(a.height-len(lines)-10, 4, 8)
		logStart := max(len(st.lines)-maxLog, 0)
		for _, l := range st.lines[logStart:] {
			style := a.styles.Muted
			if strings.HasPrefix(l, "✓") {
				style = a.styles.StateReady
			} else if strings.HasPrefix(l, "✗") {
				style = a.styles.StateErr
			} else if strings.HasPrefix(l, "→") {
				style = a.styles.Highlight
			}
			lines = append(lines, style.Render(truncate(l, innerW)))
		}
	}

	return a.styles.Modal.Width(cardW).Render(strings.Join(lines, "\n"))
}
