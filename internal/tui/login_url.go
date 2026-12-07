package tui

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"strings"
)

// loginURLWriter passes agent output through unchanged and opens the first
// sign-in link it sees in the browser. agy prints its Google link as one very
// long line; a terminal wraps it, and clicking or copying the first row drops
// everything after the cut (Google then says response_type is missing).
type loginURLWriter struct {
	out  io.Writer
	open func(string) error
	buf  bytes.Buffer
	done bool
}

func (w *loginURLWriter) Write(p []byte) (int, error) {
	n, err := w.out.Write(p)
	if w.done {
		return n, err
	}
	w.buf.Write(p)
	for {
		line, _, ok := bytes.Cut(w.buf.Bytes(), []byte("\n"))
		if !ok {
			break
		}
		text := strings.TrimSpace(string(line))
		w.buf.Next(len(line) + 1)
		if strings.HasPrefix(text, "https://accounts.google.com/") && strings.Contains(text, "response_type=") {
			w.done = true
			if w.open != nil {
				_ = w.open(text)
			}
			break
		}
	}
	return n, err
}

// openLoginLink makes the command open its sign-in link in the browser.
func openLoginLink(cmd *exec.Cmd) {
	if cmd.Stdout == nil {
		cmd.Stdout = &loginURLWriter{out: os.Stdout, open: openBrowser}
	}
}
