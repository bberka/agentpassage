package acpbackend

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/config"
)

const (
	agyLogPoll   = 200 * time.Millisecond
	agyLogWait   = 15 * time.Second
	agyLogBuffer = 32 * 1024
)

var (
	agyAttemptRe = regexp.MustCompile(`(?i)\battempt \d+ failed\b.*\bretrying in\b`)
	agyQuotaRe   = regexp.MustCompile(`(?i)\b429\b|resource.?exhausted|rate.?limit|quota`)
)

// agyQuotaRetryLine matches the line agy writes before it sleeps between
// attempts. agy keeps quota 429s off stderr, so its own ACP log is the only
// place a retry is visible while the turn is still running.
func agyQuotaRetryLine(line string) bool {
	// Skip the glog header ("I1210 18:34:01.068822 429 file.go:597] "): its
	// thread ID could read as a 429 on a network retry.
	if i := strings.Index(line, "] "); i >= 0 {
		line = line[i+2:]
	}
	return agyAttemptRe.MatchString(line) && agyQuotaRe.MatchString(line)
}

// agyQuotaRetryError carries the log line so ClassifyAgentError sees the 429
// and its reset time.
type agyQuotaRetryError struct {
	line string
}

func (e *agyQuotaRetryError) Error() string {
	return "agy quota retry: " + e.line
}

// agyLogDir is where agy writes its ACP server log for this account.
func agyLogDir(acct config.AccountConfig, profileDir string) string {
	if acct.Backend != "agy" {
		return ""
	}
	if profileDir != "" {
		return filepath.Join(profileDir, ".gemini", "antigravity-cli", "log")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli", "log")
}

// watchAgyLog follows the ACP log of this worker's process. A quota retry
// cancels the running turn, which makes apx fail over at once instead of
// waiting for agy's backoff to finish.
func (w *worker) watchAgyLog(dir string, pid int, since time.Time) {
	if dir == "" || pid <= 0 {
		return
	}
	deadline := time.Now().Add(agyLogWait)
	var (
		f       *os.File
		offset  int64
		partial []byte
	)
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()
	buf := make([]byte, agyLogBuffer)
	for {
		if f == nil {
			path := agyLogPath(dir, pid, since)
			if path == "" {
				if time.Now().After(deadline) || !waitOrClosed(w.doneCh, agyLogPoll) {
					return
				}
				continue
			}
			opened, err := os.Open(path)
			if err != nil {
				if time.Now().After(deadline) || !waitOrClosed(w.doneCh, agyLogPoll) {
					return
				}
				continue
			}
			if st, err := opened.Stat(); err == nil && st.Size() >= offset {
				if offset > 0 {
					if _, err := opened.Seek(offset, io.SeekStart); err != nil {
						_ = opened.Close()
						continue
					}
				}
			} else {
				offset = 0
				partial = nil
			}
			f = opened
		}
		for {
			n, err := f.Read(buf)
			if n > 0 {
				offset += int64(n)
				partial = append(partial, buf[:n]...)
				for {
					i := bytes.IndexByte(partial, '\n')
					if i < 0 {
						break
					}
					line := string(partial[:i])
					partial = partial[i+1:]
					if !agyQuotaRetryLine(line) {
						continue
					}
					if w.cancelQuotaTurns(line) && w.mgr != nil && w.mgr.logs != nil {
						w.mgr.logs.Warn("acp", "agy is retrying a quota error; cancelled the turn so another account can serve it")
					}
				}
				// A single line never gets this long; drop anything that does
				// so a malformed file cannot grow the buffer without bound.
				if len(partial) > 1<<20 {
					partial = nil
				}
			}
			if err != nil {
				if err != io.EOF {
					_ = f.Close()
					f = nil
					partial = nil
				}
				break
			}
			if n == 0 {
				break
			}
		}
		if f != nil {
			if st, err := f.Stat(); err != nil || st.Size() < offset {
				_ = f.Close()
				f = nil
				partial = nil
			}
		}
		interval := agyLogPoll
		if !w.hasTurn() {
			interval = time.Second
		}
		if !waitOrClosed(w.doneCh, interval) {
			return
		}
	}
}

// agyLogPath finds the log for pid. The file name ends in the OS process ID,
// so an old worker's log cannot be mistaken for this one.
func agyLogPath(dir string, pid int, since time.Time) string {
	suffix := fmt.Sprintf("-%d.log", pid)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().Before(since.Add(-2*time.Second)) {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, "acp-server-") && strings.HasSuffix(name, suffix) {
			return filepath.Join(dir, name)
		}
	}
	return ""
}

func waitOrClosed(done <-chan struct{}, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-done:
		return false
	case <-timer.C:
		return true
	}
}

func (w *worker) hasTurn() bool {
	w.turnMu.Lock()
	defer w.turnMu.Unlock()
	return len(w.turns) > 0
}

func (w *worker) beginTurn(sessionID string, ctx context.Context, cancel context.CancelCauseFunc) {
	w.turnMu.Lock()
	w.turns[sessionID] = cancel
	if w.turnCtxs == nil {
		w.turnCtxs = make(map[string]context.Context)
	}
	w.turnCtxs[sessionID] = ctx
	delete(w.quotaDone, sessionID)
	w.turnMu.Unlock()
}

func (w *worker) endTurn(sessionID string) {
	w.turnMu.Lock()
	delete(w.turns, sessionID)
	delete(w.turnCtxs, sessionID)
	delete(w.quotaDone, sessionID)
	w.turnMu.Unlock()
}

// permissionContext returns a timeout context derived from the session's active
// turn (or worker shutdown) so a cancelled turn or closed worker unblocks a
// waiting permission handler promptly.
func (w *worker) permissionContext(sessionID string) (context.Context, context.CancelFunc) {
	w.turnMu.Lock()
	parent := w.turnCtxs[sessionID]
	w.turnMu.Unlock()
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	if w.doneCh == nil {
		return ctx, cancel
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-w.doneCh:
			cancel()
		case <-done:
		}
	}()
	return ctx, func() {
		close(done)
		cancel()
	}
}

// cancelQuotaTurns cancels each running turn once. It reports whether it
// cancelled a turn so the caller logs one warning, not one per retry attempt.
func (w *worker) cancelQuotaTurns(line string) bool {
	cause := &agyQuotaRetryError{line: strings.TrimSpace(line)}
	w.turnMu.Lock()
	defer w.turnMu.Unlock()
	cancelled := false
	for id, cancel := range w.turns {
		if w.quotaDone[id] {
			continue
		}
		w.quotaDone[id] = true
		cancel(cause)
		cancelled = true
	}
	return cancelled
}
