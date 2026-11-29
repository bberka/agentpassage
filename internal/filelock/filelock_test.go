package filelock

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestSecondAcquireIsBusyUntilReleased(t *testing.T) {
	path := filepath.Join(t.TempDir(), "busy.lock")
	release, err := Acquire(path, 0)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	// Two opens in one process conflict like two processes: the lock belongs
	// to the open file description, not the process.
	if _, err := Acquire(path, 50*time.Millisecond); !errors.Is(err, ErrBusy) {
		t.Errorf("second acquire: %v, want ErrBusy", err)
	}
	release()

	release, err = Acquire(path, time.Second)
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	release()
}
