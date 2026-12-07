package selfupdate

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestChangedOnlyAfterTheNewBinaryHasSettled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "apx")
	write := func(content string, mod time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	write("v1", base)
	w, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()

	if w.Changed(now) {
		t.Fatal("unchanged binary reported as changed")
	}

	write("version two", base.Add(time.Hour)) // a deploy
	if w.Changed(now) {
		t.Fatal("reported on first sight, before the file settled")
	}
	if w.Changed(now.Add(10 * time.Second)) {
		t.Fatal("reported before the settle time")
	}
	if !w.Changed(now.Add(40 * time.Second)) {
		t.Fatal("settled new binary was not reported")
	}

	// A file still being written restarts the wait.
	write("version three, bigger", base.Add(2*time.Hour))
	if w.Changed(now.Add(41 * time.Second)) {
		t.Fatal("reported while the file was still changing")
	}

	// Going back to the original means nothing to do.
	write("v1", base)
	if w.Changed(now.Add(200 * time.Second)) {
		t.Fatal("reported after the original binary was restored")
	}
}

func TestNewFailsWhenThePathIsMissing(t *testing.T) {
	if _, err := New(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("want an error for a missing file")
	}
}
