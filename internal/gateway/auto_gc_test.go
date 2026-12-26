package gateway

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/gc"
)

func TestAutoGCLoopOptionalAndHotReload(t *testing.T) {
	prevDelay := autoGCInitialDelay
	prevRunner := autoGCRunner
	t.Cleanup(func() {
		autoGCInitialDelay = prevDelay
		autoGCRunner = prevRunner
	})

	autoGCInitialDelay = 15 * time.Millisecond
	var runs atomic.Int32
	var gotOrphan, gotBackups atomic.Int32
	ran := make(chan struct{}, 4)
	autoGCRunner = func(dataDir string, orphanAgeHours, keepBackups int, now time.Time) (gc.Report, bool) {
		runs.Add(1)
		gotOrphan.Store(int32(orphanAgeHours))
		gotBackups.Store(int32(keepBackups))
		select {
		case ran <- struct{}{}:
		default:
		}
		return gc.Report{Removed: 1, Reclaimed: 1024}, true
	}

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Server.Port = 0
	cfg.GC.Enabled = false
	srv := New(dir, cfg, nil, nil, nil)
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Stop(context.Background()) })

	// Off by default: must not run.
	time.Sleep(45 * time.Millisecond)
	if runs.Load() != 0 {
		t.Fatalf("expected 0 auto-gc runs when disabled, got %d", runs.Load())
	}

	// Enabling via ReloadConfig starts the loop and runs with configured values.
	cfg2 := srv.Config()
	cfg2.GC.Enabled = true
	cfg2.GC.IntervalHours = 12
	cfg2.GC.OrphanAgeHours = 48
	cfg2.GC.KeepBackups = 3
	if err := srv.ReloadConfig(cfg2); err != nil {
		t.Fatalf("ReloadConfig enable: %v", err)
	}
	select {
	case <-ran:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for auto-gc run after enable")
	}
	if gotOrphan.Load() != 48 || gotBackups.Load() != 3 {
		t.Fatalf("auto-gc args = (orphan=%d, backups=%d), want (48, 3)", gotOrphan.Load(), gotBackups.Load())
	}

	// Disabling stops the loop cleanly.
	cfg3 := srv.Config()
	cfg3.GC.Enabled = false
	if err := srv.ReloadConfig(cfg3); err != nil {
		t.Fatalf("ReloadConfig disable: %v", err)
	}
	srv.mu.RLock()
	stopped := srv.gcStop == nil
	srv.mu.RUnlock()
	if !stopped {
		t.Fatal("expected auto-gc goroutine stopped after disable")
	}
}
