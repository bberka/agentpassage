package logbuf

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Adding entries while subscribers come and go must neither race nor send on a
// channel Unsubscribe has just closed.
func TestAddWhileSubscribersLeave(t *testing.T) {
	b := New(100, "", nil)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				b.Info("test", "message")
			}
		}
	}()
	for range 500 {
		id, ch := b.Subscribe()
		select {
		case <-ch:
		default:
		}
		b.Unsubscribe(id)
	}
	close(stop)
	wg.Wait()
}

func TestLogRotationCapsFileSizeAndBackups(t *testing.T) {
	dir := t.TempDir()
	b := NewWithRotation(100, dir, nil, 300, 2)
	defer b.Close()

	payload := strings.Repeat("x", 80)
	for i := range 25 {
		b.Info("test", fmt.Sprintf("msg-%02d-%s", i, payload))
	}
	if err := b.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	logDir := filepath.Join(dir, "logs")
	for _, name := range []string{"apx.log", "apx.log.1", "apx.log.2"} {
		info, err := os.Stat(filepath.Join(logDir, name))
		if err != nil {
			t.Fatalf("expected %s to exist: %v", name, err)
		}
		if info.Size() == 0 {
			t.Errorf("%s is empty", name)
		}
		if info.Size() > 300 {
			t.Errorf("%s size = %d, want <= 300", name, info.Size())
		}
	}
	if _, err := os.Stat(filepath.Join(logDir, "apx.log.3")); !os.IsNotExist(err) {
		t.Errorf("expected apx.log.3 to be pruned, got err=%v", err)
	}
}

func TestLogRotationRotatesOversizedFileOnStartup(t *testing.T) {
	dir := t.TempDir()
	logDir := filepath.Join(dir, "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(logDir, "apx.log")
	oversized := strings.Repeat("a", 500) + "\n"
	if err := os.WriteFile(logPath, []byte(oversized), 0o600); err != nil {
		t.Fatal(err)
	}

	b := NewWithRotation(100, dir, nil, 256, 2)
	b.Info("startup", "fresh entry")
	if err := b.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	cur, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cur), "fresh entry") || strings.Contains(string(cur), oversized) {
		t.Errorf("unexpected current apx.log content: %q", string(cur))
	}
	bak, err := os.ReadFile(logPath + ".1")
	if err != nil {
		t.Fatalf("expected rotated apx.log.1: %v", err)
	}
	if string(bak) != oversized {
		t.Errorf("apx.log.1 len = %d, want %d", len(bak), len(oversized))
	}
}

func TestRingBufferPreservesChronologicalOrder(t *testing.T) {
	b := New(3, "", nil)
	for i := 1; i <= 5; i++ {
		b.Info("test", fmt.Sprintf("e%d", i))
	}
	got := b.Entries()
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3", len(got))
	}
	for i, want := range []string{"e3", "e4", "e5"} {
		if got[i].Message != want {
			t.Fatalf("entry[%d] = %q, want %q", i, got[i].Message, want)
		}
	}
}
