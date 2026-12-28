package acpbackend

import (
	"context"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
)

func TestPermissionOption(t *testing.T) {
	type opt = backend.PermissionOption
	for name, tc := range map[string]struct {
		opts          []opt
		approve, deny string
	}{
		"one-time beats standing": {
			[]opt{{ID: "a", Kind: "allow_always"}, {ID: "b", Kind: "allow_once"}, {ID: "c", Kind: "reject_once"}}, "b", "c",
		},
		"only standing": {
			[]opt{{ID: "a", Kind: "allow_always"}, {ID: "c", Kind: "reject_always"}}, "a", "c",
		},
		"disallow is not allow": {
			[]opt{{ID: "disallow", Name: "Disallow"}, {ID: "x", Name: "Allow this time"}}, "x", "disallow",
		},
		"always by name only": {
			[]opt{{ID: "allow_all", Name: "Always allow"}, {ID: "ok", Name: "Yes, proceed"}, {ID: "n", Name: "No"}}, "ok", "n",
		},
		"nothing recognised": {
			[]opt{{ID: "1", Name: "Edit the command"}, {ID: "2", Name: "Don't allow"}}, "", "2",
		},
		"no way to refuse": {
			[]opt{{ID: "a", Kind: "allow_once"}}, "a", "",
		},
	} {
		if got := permissionOption(tc.opts, true); got != tc.approve {
			t.Errorf("%s: approve picked %q, want %q", name, got, tc.approve)
		}
		if got := permissionOption(tc.opts, false); got != tc.deny {
			t.Errorf("%s: deny picked %q, want %q", name, got, tc.deny)
		}
	}
}

func TestPermissionContextCancelsOnTurnAndWorkerClose(t *testing.T) {
	w := &worker{
		turns:     make(map[string]context.CancelCauseFunc),
		turnCtxs:  make(map[string]context.Context),
		quotaDone: make(map[string]bool),
		doneCh:    make(chan struct{}),
	}

	// Cancelling the turn context cancels the permission context.
	turnCtx, turnCancel := context.WithCancelCause(context.Background())
	w.beginTurn("s1", turnCtx, turnCancel)
	pctx, pcancel := w.permissionContext("s1")
	defer pcancel()
	turnCancel(context.Canceled)
	select {
	case <-pctx.Done():
	case <-time.After(time.Second):
		t.Fatal("permission context did not cancel when turn context was cancelled")
	}
	w.endTurn("s1")

	// Closing the worker doneCh cancels the permission context even without a turn.
	pctx2, pcancel2 := w.permissionContext("s2")
	defer pcancel2()
	close(w.doneCh)
	select {
	case <-pctx2.Done():
	case <-time.After(time.Second):
		t.Fatal("permission context did not cancel when worker closed")
	}
}
