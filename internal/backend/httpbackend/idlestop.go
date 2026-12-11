package httpbackend

import (
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/filelock"
	"github.com/bberka/agentpassage/internal/procutil"
)

// SetStateDir tells the client where to keep the per-account state it shares
// with other apx processes: a lock file that serializes starts and stops,
// and use and started files that track a server apx started. Without it, a
// start in this process is not shared with other apx processes and a started
// server is never stopped for idleness.
func (c *Client) SetStateDir(dataDir string) error {
	dir := filepath.Join(dataDir, "servers")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	c.start.mu.Lock()
	c.start.stateDir = dir
	c.start.mu.Unlock()
	return nil
}

// SetIdleAccounts names the accounts whose servers apx may stop once they
// have been idle, and starts the background check when there is one. Call it
// again whenever the config changes; it replaces the whole list.
func (c *Client) SetIdleAccounts(accts []config.AccountConfig) {
	s := &c.start
	var stoppable map[string]config.AccountConfig
	for _, a := range accts {
		if !a.StopsWhenIdle() {
			continue
		}
		if stoppable == nil {
			stoppable = make(map[string]config.AccountConfig)
		}
		stoppable[a.ID] = a
	}
	s.mu.Lock()
	s.stoppable = stoppable
	if stoppable == nil || s.idleStop != nil {
		s.mu.Unlock()
		return
	}
	stop := make(chan struct{})
	s.idleStop = stop
	s.mu.Unlock()
	go c.followIdleStops(stop)
}

// followIdleStops refreshes the use time of the requests this process is
// serving, and stops servers apx started once nobody has requested them. It
// runs in every apx process; the per-account lock file keeps a stop from
// racing a start or another stop, and it ends when Close is called.
func (c *Client) followIdleStops(stop chan struct{}) {
	for {
		s := &c.start
		s.mu.Lock()
		accts := make([]config.AccountConfig, 0, len(s.stoppable))
		for _, a := range s.stoppable {
			accts = append(accts, a)
		}
		sort.Slice(accts, func(i, j int) bool { return accts[i].ID < accts[j].ID })
		inflight := make(map[string]int, len(s.inflight))
		maps.Copy(inflight, s.inflight)
		tick := s.idleTick()
		s.mu.Unlock()

		for _, a := range accts {
			if inflight[a.ID] > 0 {
				// A request this process is serving keeps the server in
				// use, so the time it was last used has to keep moving.
				c.touchUse(a)
				continue
			}
			c.stopIfIdle(a)
		}
		select {
		case <-stop:
			return
		case <-time.After(tick):
		}
	}
}

// idleTick is how often the idle loop runs: a quarter of the shortest idle
// time it watches, so a request in flight is refreshed before its server can
// look idle to another apx process. With nothing to watch it slows to 30s,
// until the config names a stoppable account or Close ends it. Tests set
// idlePoll directly.
func (s *starter) idleTick() time.Duration {
	if s.idlePoll > 0 {
		return s.idlePoll
	}
	var tick time.Duration
	for _, a := range s.stoppable {
		if idle := a.StopAfterIdle(); tick == 0 || idle/4 < tick {
			tick = idle / 4
		}
	}
	if tick == 0 || tick > 30*time.Second {
		return 30 * time.Second
	}
	if tick < time.Second {
		return time.Second
	}
	return tick
}

// stopIfIdle runs the account's stop command when a server apx started has
// had no requests for the account's idle time. The started file records that
// apx started the server, and the use file when any apx process last
// requested it. Without the started file the server may belong to someone
// else, and apx leaves it alone.
func (c *Client) stopIfIdle(acct config.AccountConfig) {
	dir := c.stateDir()
	if dir == "" {
		return
	}
	started, ok := readTimestamp(filepath.Join(dir, acct.ID+".started"))
	if !ok {
		return
	}
	used, ok := readTimestamp(filepath.Join(dir, acct.ID+".use"))
	if !ok {
		used = started // no request since the start
	}
	if time.Since(used) < acct.StopAfterIdle() {
		return
	}
	// One moment, one process: whoever holds the lock is starting or
	// stopping the server. A busy lock is skipped, not waited for; the next
	// check tries again.
	release, err := filelock.Acquire(filepath.Join(dir, acct.ID+".lock"), 0)
	if err != nil {
		return
	}
	defer release()
	// A request may have arrived since the idle check above. Requests hold
	// no lock, so read the time again now that starts and stops exclude us.
	// A use file that is momentarily unreadable is one being written by a
	// request right now; stopping waits for the next check.
	used, fresh := readTimestamp(filepath.Join(dir, acct.ID+".use"))
	if !fresh || time.Since(used) < acct.StopAfterIdle() {
		return
	}
	if err := c.runStopCommand(acct); err != nil {
		// The started file stays, so a later check tries again.
		c.logStart(acct, "stop command failed", err)
		return
	}
	_ = os.Remove(filepath.Join(dir, acct.ID+".started"))
	c.logStart(acct, fmt.Sprintf("server stopped after %s idle", acct.StopAfterIdle()), nil)
}

// runStopCommand runs the account's stop command and waits for it. One that
// does not finish within the account's start timeout is asked to stop and
// given a short grace, and its process group is left alone after that: a
// stop is not worth more of apx's time than a start.
func (c *Client) runStopCommand(acct config.AccountConfig) error {
	cmd := exec.Command(acct.StopCommand[0], acct.StopCommand[1:]...)
	cmd.Env = backend.SanitizeChildEnv(os.Environ(), nil, acct)
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	// A pipe of our own, so waiting for the command does not wait for a
	// server it left behind holding the same output.
	cmd.Stdout, cmd.Stderr = w, w
	ownProcessGroup(cmd)
	procutil.HideWindow(cmd)
	err = cmd.Start()
	w.Close()
	if err != nil {
		r.Close()
		return err
	}
	var output cappedOutput
	copied := make(chan struct{})
	go func() {
		_, _ = io.Copy(&output, r)
		r.Close()
		close(copied)
	}()
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case err := <-waited:
		select {
		case <-copied:
		case <-time.After(time.Second):
		}
		if err != nil {
			return fmt.Errorf("%w%s", err, outputNote(output.String()))
		}
		return nil
	case <-time.After(acct.StartTimeout()):
		terminate(cmd)
		select {
		case <-waited:
			return fmt.Errorf("did not finish within %s%s", acct.StartTimeout(), outputNote(output.String()))
		case <-time.After(5 * time.Second):
			return fmt.Errorf("ignored a stop after %s%s", acct.StartTimeout(), outputNote(output.String()))
		}
	}
}

// noteUse marks that a request is using the account's server and returns
// what marks its end. Only requests that carry a conversation count: the
// health probe and a start's own checks never come through here, so a
// stopped server stays stopped and a started one can go idle.
func (c *Client) noteUse(acct config.AccountConfig) (end func()) {
	if !acct.StopsWhenIdle() {
		return func() {}
	}
	s := &c.start
	s.mu.Lock()
	if s.stateDir == "" {
		s.mu.Unlock()
		return func() {}
	}
	if s.inflight == nil {
		s.inflight = make(map[string]int)
	}
	s.inflight[acct.ID]++
	s.mu.Unlock()
	c.touchUse(acct)
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			if s.inflight[acct.ID] > 0 {
				s.inflight[acct.ID]--
			}
			s.mu.Unlock()
			c.touchUse(acct)
		})
	}
}

// touchUse records the time of a request to a server apx may stop when idle.
// The write covers the old value in place instead of truncating, so a
// reader in another process always sees a whole timestamp.
func (c *Client) touchUse(acct config.AccountConfig) {
	dir := c.stateDir()
	if dir == "" {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, acct.ID+".use"), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return // requests work without it; a stop is skipped, never forced
	}
	_, _ = f.WriteAt(fmt.Appendf(nil, "%14d\n", time.Now().UnixMilli()), 0)
	_ = f.Close()
}

// noteStarted records that apx started the account's server, so the idle
// check in any apx process may stop it once nobody has used it. The start
// itself counts as use, so the idle time starts here.
func (c *Client) noteStarted(acct config.AccountConfig) {
	if !acct.StopsWhenIdle() {
		return
	}
	dir := c.stateDir()
	if dir == "" {
		return
	}
	_ = os.WriteFile(filepath.Join(dir, acct.ID+".started"), fmt.Appendf(nil, "%14d\n", time.Now().UnixMilli()), 0o600)
	c.touchUse(acct)
}

func (c *Client) stateDir() string {
	c.start.mu.Lock()
	defer c.start.mu.Unlock()
	return c.start.stateDir
}

// readTimestamp reads a milliseconds timestamp written by touchUse or
// noteStarted. ok is false when the file is missing or holds no number yet,
// such as a use file in the moment it is being created.
func readTimestamp(path string) (time.Time, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}, false
	}
	millis, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil || millis <= 0 {
		return time.Time{}, false
	}
	return time.UnixMilli(millis), true
}

// useEndBody ends a request's use of an account's server when its body is
// closed: a streamed answer is in use until its last chunk.
type useEndBody struct {
	io.ReadCloser
	end func()
}

func (b *useEndBody) Close() error {
	err := b.ReadCloser.Close()
	b.end()
	return err
}
