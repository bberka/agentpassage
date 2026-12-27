package backend

import (
	"fmt"
	"strings"
	"testing"
)

func TestContinueSession(t *testing.T) {
	u := func(s string) Message { return Message{Role: "user", Content: s} }
	a := Message{Role: "assistant", Content: "ok"}
	first, _ := ContinueSession("", ChatRequest{Messages: []Message{u("one")}})
	for name, tc := range map[string]struct {
		req  ChatRequest
		want bool
	}{
		"next turn with history":    {ChatRequest{Messages: []Message{u("one"), a, u("two")}}, true},
		"newest message only":       {ChatRequest{Messages: []Message{u("two")}}, true},
		"another conversation":      {ChatRequest{Messages: []Message{u("other"), a, u("two")}}, false},
		"edited history":            {ChatRequest{Messages: []Message{u("one"), u("added"), a, u("two")}}, false},
		"new conversation per user": {ChatRequest{Messages: []Message{u("two")}, SharedSession: true}, false},
		"same user, next turn":      {ChatRequest{Messages: []Message{u("one"), a, u("two")}, SharedSession: true}, true},
	} {
		if _, got := ContinueSession(first, tc.req); got != tc.want {
			t.Errorf("%s: continues=%v, want %v", name, got, tc.want)
		}
	}

	// Turns sent one at a time add up to the same history as sending it whole.
	second, _ := ContinueSession(first, ChatRequest{Messages: []Message{u("two")}})
	if _, ok := ContinueSession(second, ChatRequest{Messages: []Message{u("one"), a, u("two"), a, u("three")}}); !ok {
		t.Error("full history should continue a session fed turn by turn")
	}
}

func resetTurnTracking() {
	lastAnsweredMu.Lock()
	clear(lastAnswered)
	lastAnsweredOrder = nil
	lastAnsweredMu.Unlock()
	turnCursorMu.Lock()
	clear(turnCursors)
	turnCursorOrder = nil
	turnCursorMu.Unlock()
}

func TestLastAnsweredEvictsOldestHalf(t *testing.T) {
	resetTurnTracking()
	defer resetTurnTracking()

	for i := range maxLastAnsweredEntries + 1 {
		RecordAnswer(string(rune(i+1)), "a1")
	}
	if AnsweredElsewhere(string(rune(1)), "a2") {
		t.Fatal("expected oldest entry to be evicted")
	}
	if !AnsweredElsewhere(string(rune(maxLastAnsweredEntries+1)), "a2") {
		t.Fatal("expected newest entry to remain tracked")
	}
}

func TestDeltaReplay(t *testing.T) {
	resetTurnTracking()
	defer resetTurnTracking()

	u := func(s string) Message { return Message{Role: "user", Content: s} }
	a := Message{Role: "assistant", Content: "ok"}
	key := "conv-delta"
	req := func(msgs ...Message) ChatRequest {
		return ChatRequest{SessionKey: key, Messages: msgs}
	}

	// Account A answers turn 1.
	first := req(u("one"))
	RecordAnswerFor(key, "A", first)
	if _, ok := DeltaReplay(key, "A", first); ok {
		t.Fatal("A did not switch; expected no delta")
	}

	// Account B answers turn 2, then A returns on turn 3.
	RecordAnswerFor(key, "B", req(u("one"), a, u("two")))
	back := req(u("one"), a, u("two"), a, u("three"))
	delta, ok := DeltaReplay(key, "A", back)
	if !ok {
		t.Fatal("expected delta on switch back to A")
	}
	want := "[User]\ntwo\n\n[Assistant]\nok\n\n[User]\nthree"
	if delta.Prompt != want {
		t.Fatalf("delta prompt = %q, want %q", delta.Prompt, want)
	}
	if len(delta.Messages) != 3 || delta.Messages[0].Content != "two" || delta.Messages[2].Content != "three" {
		t.Fatalf("delta messages = %+v, want two, ok, three", delta.Messages)
	}

	// A -> B -> C -> A multi-hop: A misses both B's and C's turns.
	RecordAnswerFor(key, "C", req(u("one"), a, u("two"), a, u("three")))
	multi := req(u("one"), a, u("two"), a, u("three"), a, u("four"))
	delta, ok = DeltaReplay(key, "A", multi)
	if !ok {
		t.Fatal("expected multi-hop delta on switch back to A")
	}
	if len(delta.Messages) != 5 || delta.Messages[0].Content != "two" || delta.Messages[2].Content != "three" || delta.Messages[4].Content != "four" {
		t.Fatalf("multi-hop delta messages = %+v, want turns two, three, four", delta.Messages)
	}

	// A answers the multi-hop turn, then its own seen prefix is edited.
	RecordAnswerFor(key, "A", multi)
	RecordAnswerFor(key, "B", req(u("one"), a, u("two"), a, u("three"), a, u("four"), a, u("five")))
	edited := req(u("one edited"), a, u("two"), a, u("three"), a, u("four"), a, u("five"), a, u("six"))
	if _, ok := DeltaReplay(key, "A", edited); ok {
		t.Fatal("expected edited history to fall back to full replay")
	}
	other := req(u("unrelated"), a, u("second"))
	if _, ok := DeltaReplay(key, "A", other); ok {
		t.Fatal("expected unrelated conversation to fall back to full replay")
	}

	// Delta exceeding MaxReplayPromptBytes falls back safely.
	RecordAnswerFor(key, "B", multi)
	huge := req(u("one"), a, u("two"), a, u("three"), a, u("four"), a, u(strings.Repeat("x", MaxReplayPromptBytes+1)))
	if _, ok := DeltaReplay(key, "A", huge); ok {
		t.Fatal("expected oversized delta to fall back to full replay")
	}

	// A -> B -> A delta replay after A answered the multi-hop switch-back.
	resetTurnTracking()
	RecordAnswerFor(key, "A", req(u("one"), a, u("two")))
	RecordAnswerFor(key, "B", req(u("one"), a, u("two"), a, u("three")))
	delta, ok = DeltaReplay(key, "A", req(u("one"), a, u("two"), a, u("three"), a, u("four")))
	if !ok || len(delta.Messages) != 3 || delta.Messages[0].Content != "three" || delta.Messages[2].Content != "four" {
		t.Fatalf("switch-back delta = %+v ok=%v, want three/ok/four", delta.Messages, ok)
	}

	// A bare single-message request continues the stored cursor like a session.
	resetTurnTracking()
	RecordAnswerFor(key, "A", req(u("one")))
	RecordAnswerFor(key, "A", req(u("two")))
	RecordAnswerFor(key, "B", req(u("one"), a, u("two"), a, u("three")))
	delta, ok = DeltaReplay(key, "A", req(u("one"), a, u("two"), a, u("three"), a, u("four")))
	if !ok || len(delta.Messages) != 3 || delta.Messages[0].Content != "three" {
		t.Fatalf("bare cursor extension delta = %+v ok=%v, want three/ok/four", delta.Messages, ok)
	}
}

func TestTurnCursorEvictionKeepsNewestAndFallsBackSafely(t *testing.T) {
	resetTurnTracking()
	defer resetTurnTracking()

	u := func(s string) Message { return Message{Role: "user", Content: s} }
	a := Message{Role: "assistant", Content: "ok"}

	for i := range maxTurnCursors + 1 {
		key := fmt.Sprintf("conv-%d", i)
		// Give each conversation a cursor for account A.
		RecordAnswerFor(key, "A", ChatRequest{SessionKey: key, Messages: []Message{u("one")}})
	}
	newest := fmt.Sprintf("conv-%d", maxTurnCursors)
	RecordAnswerFor(newest, "B", ChatRequest{SessionKey: newest, Messages: []Message{u("one"), a, u("two")}})
	if delta, ok := DeltaReplay(newest, "A", ChatRequest{SessionKey: newest, Messages: []Message{u("one"), a, u("two"), a, u("three")}}); !ok || delta.Messages[0].Content != "two" {
		t.Fatalf("newest conversation cursor lost: delta=%+v ok=%v", delta.Messages, ok)
	}

	// The oldest cursor was evicted, so it must fall back rather than send a
	// wrong delta.
	oldest := "conv-0"
	RecordAnswerFor(oldest, "B", ChatRequest{SessionKey: oldest, Messages: []Message{u("one"), a, u("two")}})
	if _, ok := DeltaReplay(oldest, "A", ChatRequest{SessionKey: oldest, Messages: []Message{u("one"), a, u("two"), a, u("three")}}); ok {
		t.Fatal("evicted cursor should fall back to full replay")
	}
}
