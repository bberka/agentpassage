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

// Unlock must pass exactly the arguments the OS call takes; a stray extra one
// shifts the overlapped pointer out of place and crashes Windows with 0xc0000005.
func TestReleaseThenReacquireInSequence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seq.lock")
	for i := 0; i < 3; i++ {
		release, err := Acquire(path, time.Second)
		if err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
		release()
	}
}
