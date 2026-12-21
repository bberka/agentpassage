package httpbackend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/filelock"
	"github.com/bberka/agentpassage/internal/procutil"
)

// startOutputLimit caps how much of a start command's output reaches the log.
const startOutputLimit = 4 << 10

// starter runs account start and stop commands for local servers. Requests
// that find the same server down share one start, and a command still running
// is never run again. A lock file in stateDir spreads that to other apx
// processes, and the use and started files there let any apx process stop a
// server that has been idle since apx started it.
type starter struct {
	mu    sync.Mutex
	runs  map[string]*startRun  // account ID -> start in progress
	procs map[string]*startProc // account ID -> start command that has not exited
	// stoppable holds, by account ID, the accounts whose stop command apx
	// may run once their server has been idle; inflight counts the requests
	// each such account is serving in this process, so the idle check can
	// tell an in-use server from an idle one.
	stoppable map[string]config.AccountConfig
	inflight  map[string]int
	// stateDir holds the per-account lock, use and started files. Empty
	// means this client shares nothing with other apx processes.
	stateDir string
	// idleStop ends the idle loop; nil while there is nothing to watch.
	idleStop chan struct{}
	poll     time.Duration
	// idlePoll is how often the idle loop runs; tests shorten it.
	idlePoll time.Duration
	log      func(acct config.AccountConfig, message string, err error)
}

type startRun struct {
	done chan struct{}
	err  error
}

// startProc is a start command that was run. err and the whole output are
// set once done is closed.
type startProc struct {
	cmd    *exec.Cmd
	output cappedOutput
	done   chan struct{}
	err    error
}

// SetServerLog sets where account server commands report their result and
// output.
func (c *Client) SetServerLog(fn func(acct config.AccountConfig, message string, err error)) {
	c.start.mu.Lock()
	c.start.log = fn
	c.start.mu.Unlock()
}

// Close stops start commands that are still running and ends the idle
// check. A command that already returned, such as systemctl, has nothing
// left to stop: its server stays up.
func (c *Client) Close() {
	c.stopIdleCompacts()
	c.start.mu.Lock()
	defer c.start.mu.Unlock()
	if c.start.idleStop != nil {
		close(c.start.idleStop)
		c.start.idleStop = nil
	}
	for _, p := range c.start.procs {
		terminate(p.cmd)
	}
}

// StartIfDown runs the account's start command when sendErr says its server
// is not listening, and waits for the server to answer. retry is true when the
// request should be sent again. An account without a start command, or any
// other kind of error, returns false and nil. The health probe never calls
// this, so a stopped server stays stopped until a request needs it.
func (c *Client) StartIfDown(ctx context.Context, acct config.AccountConfig, apiKey string, sendErr error) (retry bool, err error) {
	if len(acct.StartCommand) == 0 || Unreachable(acct, sendErr) == nil {
		return false, nil
	}
	if err := acct.CheckStartCommand(); err != nil {
		return false, &backend.BackendError{Kind: backend.ErrKindTransient, Message: err.Error() + ".", Cause: sendErr, Plain: true}
	}

	s := &c.start
	s.mu.Lock()
	run := s.runs[acct.ID]
	if run == nil {
		run = &startRun{done: make(chan struct{})}
		if s.runs == nil {
			s.runs = make(map[string]*startRun)
		}
		s.runs[acct.ID] = run
		// The start belongs to no single request: the one that began it may
		// be cancelled while others still wait.
		go func() {
			run.err = c.startServer(acct, apiKey)
			s.mu.Lock()
			delete(s.runs, acct.ID)
			s.mu.Unlock()
			close(run.done)
		}()
	}
	s.mu.Unlock()

	select {
	case <-run.done:
		return run.err == nil, run.err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func (c *Client) startServer(acct config.AccountConfig, apiKey string) error {
	began := time.Now()
	timeout := acct.StartTimeout()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	// An earlier start may have finished between this request's failed
	// connection and now.
	if c.answers(ctx, acct, apiKey) {
		return nil
	}
	release, err := c.lockServerStart(acct, timeout)
	if err != nil {
		// The reason already names the other process; "file lock busy"
		// adds nothing to it, but a real lock failure is worth keeping.
		cause := err
		if errors.Is(err, filelock.ErrBusy) {
			cause = nil
		}
		return c.startFailed(acct, "another apx process was starting its server and did not finish in time", cause, "")
	}
	defer release()
	// The process that held the lock before us may have brought the server
	// up, in which case this start has nothing left to do.
	if c.answers(ctx, acct, apiKey) {
		return nil
	}
	proc, mine, err := c.runStartCommand(acct)
	if err != nil {
		return c.startFailed(acct, "its start command could not run", err, "")
	}
	exited := proc.done
	poll := c.start.poll
	if poll <= 0 {
		poll = 250 * time.Millisecond
	}
	tick := time.NewTicker(poll)
	defer tick.Stop()
	for {
		select {
		case <-exited:
			exited = nil // returned cleanly, like systemctl: keep waiting for the server
			if mine && proc.err != nil {
				// Its output is already in the log, from when it exited.
				return c.startFailed(acct, "its start command failed", proc.err, "")
			}
			if !mine {
				// That command was for an earlier start. Unless it brought
				// the server up after all, this start runs its own.
				if c.answers(ctx, acct, apiKey) {
					c.noteStarted(acct)
					return nil
				}
				if proc, mine, err = c.runStartCommand(acct); err != nil {
					return c.startFailed(acct, "its start command could not run", err, "")
				}
				exited = proc.done
			}
		case <-tick.C:
			if c.answers(ctx, acct, apiKey) {
				c.logStart(acct, fmt.Sprintf("server started in %s", time.Since(began).Round(100*time.Millisecond)), nil)
				c.noteStarted(acct)
				return nil
			}
		case <-ctx.Done():
			return c.startFailed(acct, fmt.Sprintf("its server gave no answer within %ds", int(timeout.Seconds())), nil, proc.output.String())
		}
	}
}

// lockServerStart takes the account's cross-process lock, so the service and
// the `apx acp` processes share one start: whoever holds it runs the
// command, and the others find the server up once the lock reaches them. The
// lock is dropped when the process exits, even mid-start.
func (c *Client) lockServerStart(acct config.AccountConfig, waitFor time.Duration) (func(), error) {
	c.start.mu.Lock()
	dir := c.start.stateDir
	c.start.mu.Unlock()
	if dir == "" {
		return func() {}, nil
	}
	release, err := filelock.Acquire(filepath.Join(dir, acct.ID+".lock"), waitFor)
	if err != nil {
		return nil, err
	}
	return release, nil
}

// answers runs the probe health uses. A server that replies at all is up,
// except with a 5xx, which a model server gives while it is still loading.
func (c *Client) answers(ctx context.Context, acct config.AccountConfig, apiKey string) bool {
	_, err := c.fetchModelList(ctx, acct, apiKey)
	if err == nil {
		return true
	}
	be, ok := backend.AsBackendError(err)
	return ok && be.StatusCode >= 400 && be.StatusCode < 500
}

// runStartCommand starts the account's command in its own process group and
// returns without waiting for it. A command from an earlier start that is
// still running is returned instead, with mine false, so one account never
// has two start commands running. The command is reaped whenever it exits.
func (c *Client) runStartCommand(acct config.AccountConfig) (proc *startProc, mine bool, err error) {
	s := &c.start
	s.mu.Lock()
	defer s.mu.Unlock()
	if running := s.procs[acct.ID]; running != nil {
		return running, false, nil
	}
	cmd := exec.Command(acct.StartCommand[0], acct.StartCommand[1:]...)
	cmd.Env = backend.SanitizeChildEnv(os.Environ(), nil, acct)
	// A pipe of our own, so that waiting for the command does not wait for a
	// server it left behind holding the same output.
	r, w, err := os.Pipe()
	if err != nil {
		return nil, false, err
	}
	cmd.Stdout, cmd.Stderr = w, w
	ownProcessGroup(cmd)
	procutil.HideWindow(cmd)
	err = cmd.Start()
	w.Close()
	if err != nil {
		r.Close()
		return nil, false, err
	}
	proc = &startProc{cmd: cmd, done: make(chan struct{})}
	if s.procs == nil {
		s.procs = make(map[string]*startProc)
	}
	s.procs[acct.ID] = proc
	copied := make(chan struct{})
	go func() {
		_, _ = io.Copy(&proc.output, r)
		r.Close()
		close(copied)
	}()
	go func() {
		proc.err = cmd.Wait()
		// Its last output, unless a server it left behind keeps the pipe open.
		select {
		case <-copied:
		case <-time.After(time.Second):
		}
		s.mu.Lock()
		delete(s.procs, acct.ID)
		s.mu.Unlock()
		if proc.err != nil {
			c.logStart(acct, "start command exited"+outputNote(proc.output.String()), proc.err)
		}
		close(proc.done)
	}()
	return proc, true, nil
}

// startFailed is the error a request gets when its account's server did not
// come up. It is transient, so the request fails over like any other outage.
func (c *Client) startFailed(acct config.AccountConfig, why string, cause error, output string) error {
	msg := fmt.Sprintf("%s/%s did not start: %s", acct.Backend, acct.Name, why)
	if cause != nil {
		msg += " (" + cause.Error() + ")"
	}
	msg += "."
	logged := cause
	if logged == nil {
		logged = errors.New(why)
	}
	c.logStart(acct, "server did not start"+outputNote(output), logged)
	return &backend.BackendError{Kind: backend.ErrKindTransient, Message: msg, Cause: cause, Plain: true}
}

func (c *Client) logStart(acct config.AccountConfig, message string, err error) {
	c.start.mu.Lock()
	log := c.start.log
	c.start.mu.Unlock()
	if log != nil {
		log(acct, message, err)
	}
}

func outputNote(output string) string {
	if output = strings.TrimSpace(output); output == "" {
		return ""
	}
	return ": " + output
}

// cappedOutput keeps the first startOutputLimit bytes written to it and drops
// the rest, so a long-running launcher can keep writing.
type cappedOutput struct {
	mu  sync.Mutex
	buf []byte
}

func (o *cappedOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if room := startOutputLimit - len(o.buf); room > 0 {
		o.buf = append(o.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (o *cappedOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return string(o.buf)
}
