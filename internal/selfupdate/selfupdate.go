// Package selfupdate notices when the apx binary on disk is not the one that is
// running, so a long-lived gateway can restart itself after a deploy.
package selfupdate

import (
	"os"
	"time"
)

type fingerprint struct {
	size int64
	mod  time.Time
}

func stat(path string) (fingerprint, bool) {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return fingerprint{}, false
	}
	return fingerprint{size: st.Size(), mod: st.ModTime()}, true
}

// Watcher remembers the binary as it was at startup.
type Watcher struct {
	path       string
	start      fingerprint
	pending    fingerprint
	pendingAt  time.Time
	hasPending bool
	// Stable is how long a changed binary must stay unchanged before it counts,
	// so a file that is still being copied is not picked up half written.
	Stable time.Duration
}

// New watches path, which should be the executable's own path at startup.
func New(path string) (*Watcher, error) {
	fp, ok := stat(path)
	if !ok {
		return nil, os.ErrNotExist
	}
	return &Watcher{path: path, start: fp, Stable: 30 * time.Second}, nil
}

// Changed reports whether the file at the watched path has been replaced and
// has stayed the same for Stable. It is meant to be called on a timer.
func (w *Watcher) Changed(now time.Time) bool {
	fp, ok := stat(w.path)
	if !ok || fp == w.start {
		w.hasPending = false
		return false
	}
	if !w.hasPending || fp != w.pending {
		w.pending, w.pendingAt, w.hasPending = fp, now, true
		return false
	}
	return now.Sub(w.pendingAt) >= w.Stable
}
