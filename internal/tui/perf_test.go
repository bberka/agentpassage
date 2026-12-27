package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/service"
)

func TestAppCloseCancelsUpdater(t *testing.T) {
	app := newMenuApp(t, "7", 0)
	t.Cleanup(func() { _ = app.srv.Stop(context.Background()) })

	ctx, cancel := context.WithCancel(context.Background())
	app.updater = &updateModalState{cancel: cancel}
	app.Close()

	select {
	case <-ctx.Done():
	default:
		t.Fatal("expected App.Close to cancel updater context")
	}
}

func TestSettingsRowsUsesCachedServiceStatus(t *testing.T) {
	app := newMenuApp(t, "7", 0)
	t.Cleanup(func() { _ = app.srv.Stop(context.Background()) })

	app.svcStatus = service.StatusInfo{
		Manager:   "testmgr",
		Detail:    "active (cached)",
		Installed: true,
		Running:   true,
		Enabled:   true,
	}
	rows := app.settingsRows()
	var svcVal, autoVal string
	for _, r := range rows {
		switch r.label {
		case "Background Service":
			svcVal = r.value
		case "Auto-Start on Login":
			autoVal = r.value
		}
	}
	if !strings.Contains(svcVal, "testmgr: active (cached)") {
		t.Fatalf("Background Service = %q, want cached svcStatus", svcVal)
	}
	if autoVal != "enabled" {
		t.Fatalf("Auto-Start on Login = %q, want enabled", autoVal)
	}
}

func TestRunInstallQueueReturnsOnCanceledContextWithFullChannel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Unbuffered channel with no reader: must not block when ctx is cancelled.
	ch := make(chan installEventMsg)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runInstallQueue(ctx, t.TempDir(), []descriptors.ACPDescriptor{{ID: "test", Name: "Test"}}, ch)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("runInstallQueue blocked on full channel after context cancel")
	}
}

func TestRunGlobalUpdateQueueReturnsOnCanceledContextWithFullChannel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Unbuffered channel with no reader: must not block when ctx is cancelled.
	ch := make(chan updateEventMsg)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runGlobalUpdateQueue(ctx, t.TempDir(), []updateRow{{id: "apx", name: "apx", isApx: true}}, []int{0}, ch)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("runGlobalUpdateQueue blocked on full channel after context cancel")
	}
}
