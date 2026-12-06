package backend

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

// ErrSilent marks a turn apx gave up on because the agent produced no output
// for its silence limit.
var ErrSilent = errors.New("agent went silent")

// SilenceLimitError names how long an agent stayed silent.
func SilenceLimitError(limit time.Duration) error {
	return fmt.Errorf("%w for %s", ErrSilent, limit)
}

// SilenceWatch cancels an agent turn that goes too long without output. Touch
// it whenever the agent sends a chunk or progress event; Pause it while apx
// waits on a permission prompt. A nil watch and a non-positive limit do
// nothing, so callers need no branch.
type SilenceWatch struct {
	mu       sync.Mutex
	timer    *time.Timer
	limit    time.Duration
	paused   int
	tools    map[string]struct{}
	stopped  bool
	onExpire func()
}

// NewSilenceWatch starts a watch that calls onExpire once the agent stays
// silent for limit. onExpire runs on the timer goroutine and must not call
// back into the watch.
func NewSilenceWatch(limit time.Duration, onExpire func()) *SilenceWatch {
	w := &SilenceWatch{limit: limit, onExpire: onExpire}
	if limit > 0 {
		w.timer = time.AfterFunc(limit, w.fire)
	}
	return w
}

func (w *SilenceWatch) fire() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || w.paused > 0 {
		return
	}
	w.stopped = true
	w.onExpire()
}

// Touch restarts the silence limit after output or progress.
func (w *SilenceWatch) Touch() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer == nil || w.stopped || w.paused > 0 {
		return
	}
	w.timer.Reset(w.limit)
}

// Pause stops the limit while apx waits on a person. Calls nest.
func (w *SilenceWatch) Pause() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.paused++
	if w.paused == 1 && w.timer != nil && !w.stopped {
		w.timer.Stop()
	}
}

// Resume restarts the limit after a pause ends.
func (w *SilenceWatch) Resume() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.paused == 0 {
		return
	}
	w.paused--
	if w.paused == 0 && w.timer != nil && !w.stopped {
		w.timer.Reset(w.limit)
	}
}

// ToolRunning marks a tool call as running or finished. While any tool call
// runs the limit is paused, because a long command is not a hung agent.
func (w *SilenceWatch) ToolRunning(id string, running bool) {
	if w == nil {
		return
	}
	w.mu.Lock()
	_, was := w.tools[id]
	if running == was {
		w.mu.Unlock()
		return
	}
	if running {
		if w.tools == nil {
			w.tools = make(map[string]struct{})
		}
		w.tools[id] = struct{}{}
	} else {
		delete(w.tools, id)
	}
	w.mu.Unlock()
	if running {
		w.Pause()
	} else {
		w.Resume()
	}
}

// Stop ends the watch for good.
func (w *SilenceWatch) Stop() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
	if w.timer != nil {
		w.timer.Stop()
	}
}
