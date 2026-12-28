package backend

import (
	"fmt"
	"strings"
	"sync"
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
	turnMu.Lock()
	clear(lastAnswered)
	lastAnsweredOrder = nil
	clear(turnCursors)
	turnCursorOrder = nil
	turnMu.Unlock()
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

func TestDeltaReplayFingerprintsCompleteHistory(t *testing.T) {
	resetTurnTracking()
	defer resetTurnTracking()

	u := func(s string) Message { return Message{Role: "user", Content: s} }
	a := func(s string) Message { return Message{Role: "assistant", Content: s} }
	sys := func(s string) Message { return Message{Role: "system", Content: s} }
	key := t.Name()
	req := func(msgs ...Message) ChatRequest {
		return ChatRequest{SessionKey: key, Messages: msgs}
	}

	// A changed system prompt invalidates the acknowledged prefix.
	RecordAnswerFor(key, "A", req(sys("sys one"), u("one")))
	RecordAnswerFor(key, "B", req(sys("sys one"), u("one"), a("ok"), u("two")))
	if _, ok := DeltaReplay(key, "A", req(sys("sys one"), u("one"), a("ok"), u("two"), a("ok"), u("three"))); !ok {
		t.Fatal("expected delta when the acknowledged prefix is unchanged")
	}
	if _, ok := DeltaReplay(key, "A", req(sys("sys two"), u("one"), a("ok"), u("two"), a("ok"), u("three"))); ok {
		t.Fatal("changed system prompt must fall back to full replay")
	}

	// A changed assistant branch invalidates the acknowledged prefix.
	resetTurnTracking()
	RecordAnswerFor(key, "A", req(u("one"), a("old branch"), u("two")))
	RecordAnswerFor(key, "B", req(u("one"), a("old branch"), u("two"), a("b"), u("three")))
	if _, ok := DeltaReplay(key, "A", req(u("one"), a("new branch"), u("two"), a("b"), u("three"), a("c"), u("four"))); ok {
		t.Fatal("changed assistant branch must fall back to full replay")
	}

	// Changed or removed image attachments invalidate the acknowledged prefix.
	resetTurnTracking()
	withImage := func(data string) Message {
		return Message{
			Role:    "user",
			Content: "look",
			Attachments: []Attachment{{
				Kind:     AttachImage,
				MimeType: "image/png",
				Name:     "pic.png",
				Data:     data,
			}},
		}
	}
	RecordAnswerFor(key, "A", req(withImage("AAAA")))
	RecordAnswerFor(key, "B", req(withImage("AAAA"), a("ok"), u("next")))
	if _, ok := DeltaReplay(key, "A", req(withImage("AAAA"), a("ok"), u("next"), a("ok"), u("after"))); !ok {
		t.Fatal("expected delta when the image is unchanged")
	}
	if _, ok := DeltaReplay(key, "A", req(withImage("BBBB"), a("ok"), u("next"), a("ok"), u("after"))); ok {
		t.Fatal("changed image attachment must fall back to full replay")
	}
	if _, ok := DeltaReplay(key, "A", req(u("look"), a("ok"), u("next"), a("ok"), u("after"))); ok {
		t.Fatal("removed image attachment must fall back to full replay")
	}

	// Tool calls and tool results in the acknowledged prefix are fingerprinted.
	resetTurnTracking()
	call := Message{Role: "assistant", Content: "running", ToolCalls: []ToolCall{{ID: "call-1", Name: "read", Arguments: `{"path":"a"}`}}}
	result := Message{Role: "tool", Content: "contents", ToolCallID: "call-1"}
	RecordAnswerFor(key, "A", req(u("one"), call, result, u("two")))
	RecordAnswerFor(key, "B", req(u("one"), call, result, u("two"), a("b"), u("three")))
	changedResult := Message{Role: "tool", Content: "other contents", ToolCallID: "call-1"}
	if _, ok := DeltaReplay(key, "A", req(u("one"), call, changedResult, u("two"), a("b"), u("three"), a("c"), u("four"))); ok {
		t.Fatal("changed tool result must fall back to full replay")
	}
	changedCall := Message{Role: "assistant", Content: "running", ToolCalls: []ToolCall{{ID: "call-1", Name: "read", Arguments: `{"path":"b"}`}}}
	if _, ok := DeltaReplay(key, "A", req(u("one"), changedCall, result, u("two"), a("b"), u("three"), a("c"), u("four"))); ok {
		t.Fatal("changed tool call must fall back to full replay")
	}
}

func TestDeltaReplayIncludesMissedToolWorkAfterLastUser(t *testing.T) {
	resetTurnTracking()
	defer resetTurnTracking()

	u := func(s string) Message { return Message{Role: "user", Content: s} }
	key := t.Name()
	req := func(msgs ...Message) ChatRequest {
		return ChatRequest{SessionKey: key, Messages: msgs}
	}

	// A answered "one" alone. Its own assistant reply may be skipped, but tool
	// results and another account's work before the next user turn must not be.
	ownReply := Message{
		Role:       "assistant",
		Content:    "calling tool",
		ToolCalls:  []ToolCall{{ID: "call-1", Name: "bash", Arguments: "{}"}},
		ToolCallID: "",
	}
	toolResult := Message{Role: "tool", Content: "tool output", ToolCallID: "call-1"}
	otherWork := Message{Role: "assistant", Content: "other account work"}

	RecordAnswerFor(key, "A", req(u("one")))
	RecordAnswerFor(key, "B", req(u("one"), ownReply, toolResult))
	back := req(u("one"), ownReply, toolResult, otherWork, u("two"), Message{Role: "assistant", Content: "ok"}, u("three"))
	delta, ok := DeltaReplay(key, "A", back)
	if !ok {
		t.Fatal("expected delta including the missed tool work")
	}
	var sawTool, sawOther bool
	for _, m := range delta.Messages {
		if m.Role == "tool" && m.Content == "tool output" && m.ToolCallID == "call-1" {
			sawTool = true
		}
		if m.Role == "assistant" && m.Content == "other account work" {
			sawOther = true
		}
	}
	if !sawTool || !sawOther {
		t.Fatalf("delta dropped missed non-user work: %+v", delta.Messages)
	}

	// Two assistant messages directly after the account's own reply make
	// ownership uncertain, so replay falls back to the full transcript.
	resetTurnTracking()
	RecordAnswerFor(key, "A", req(u("one")))
	RecordAnswerFor(key, "B", req(u("one"), Message{Role: "assistant", Content: "first"}, Message{Role: "assistant", Content: "second"}))
	ambiguous := req(u("one"), Message{Role: "assistant", Content: "first"}, Message{Role: "assistant", Content: "second"}, u("two"))
	if _, ok := DeltaReplay(key, "A", ambiguous); ok {
		t.Fatal("ambiguous assistant ownership must fall back to full replay")
	}

	// A system message inserted past the boundary is also ambiguous.
	resetTurnTracking()
	RecordAnswerFor(key, "A", req(u("one")))
	RecordAnswerFor(key, "B", req(u("one"), Message{Role: "assistant", Content: "ok"}, Message{Role: "system", Content: "new rules"}, u("two")))
	inserted := req(u("one"), Message{Role: "assistant", Content: "ok"}, Message{Role: "system", Content: "new rules"}, u("two"))
	if _, ok := DeltaReplay(key, "A", inserted); ok {
		t.Fatal("system message after the boundary must fall back to full replay")
	}
}

func TestDeltaReplayRejectsSharedSession(t *testing.T) {
	resetTurnTracking()
	defer resetTurnTracking()

	u := func(s string) Message { return Message{Role: "user", Content: s} }
	a := Message{Role: "assistant", Content: "ok"}
	key := t.Name()

	// SharedSession keys name an end user, not a conversation, so records from
	// them must never be reused as deltas.
	RecordAnswerFor(key, "A", ChatRequest{SessionKey: key, SharedSession: true, Messages: []Message{u("one")}})
	RecordAnswerFor(key, "B", ChatRequest{SessionKey: key, SharedSession: true, Messages: []Message{u("one"), a, u("two")}})
	back := ChatRequest{SessionKey: key, Messages: []Message{u("one"), a, u("two"), a, u("three")}}
	if _, ok := DeltaReplay(key, "A", back); ok {
		t.Fatal("SharedSession records must not produce a delta")
	}

	// A SharedSession request also cannot reuse a cursor stored for one user's
	// conversation, since identical opening prompts are ambiguous.
	resetTurnTracking()
	RecordAnswerFor(key, "A", ChatRequest{SessionKey: key, Messages: []Message{u("one")}})
	RecordAnswerFor(key, "B", ChatRequest{SessionKey: key, Messages: []Message{u("one"), a, u("two")}})
	sharedBack := ChatRequest{SessionKey: key, SharedSession: true, Messages: []Message{u("one"), a, u("two"), a, u("three")}}
	if _, ok := DeltaReplay(key, "A", sharedBack); ok {
		t.Fatal("SharedSession request must not reuse another conversation's delta")
	}
}

func TestTurnTrackingConcurrentSafety(t *testing.T) {
	resetTurnTracking()
	defer resetTurnTracking()

	key := t.Name()
	u := func(s string) Message { return Message{Role: "user", Content: s} }
	a := Message{Role: "assistant", Content: "ok"}

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(4)
		go func(i int) {
			defer wg.Done()
			for j := range 50 {
				msgs := []Message{u(fmt.Sprintf("u-%d-%d", i, j)), a, u(fmt.Sprintf("next-%d-%d", i, j))}
				RecordAnswerFor(key, fmt.Sprintf("acct-%d", (i+j)%3), ChatRequest{SessionKey: key, Messages: msgs})
			}
		}(i)
		go func(i int) {
			defer wg.Done()
			for j := range 50 {
				DeltaReplay(key, fmt.Sprintf("acct-%d", (i+j)%3), ChatRequest{
					SessionKey: key,
					Messages:   []Message{u("one"), a, u("two"), a, u("three")},
				})
			}
		}(i)
		go func(i int) {
			defer wg.Done()
			for j := range 50 {
				RecordAnswer(key, fmt.Sprintf("acct-%d", (i+j)%3))
				AnsweredElsewhere(key, fmt.Sprintf("acct-%d", i%3))
			}
		}(i)
		go func(i int) {
			defer wg.Done()
			for j := range 25 {
				// Exercise bare continuation cursor updates alongside completions.
				RecordAnswerFor(key, fmt.Sprintf("acct-%d", i%3), ChatRequest{
					SessionKey: key,
					Messages:   []Message{u(fmt.Sprintf("bare-%d-%d", i, j))},
				})
			}
		}(i)
	}
	wg.Wait()
}
