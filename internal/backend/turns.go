package backend

import (
	"crypto/sha256"
	"fmt"
	"sync"
)

// lastAnswered maps a session key to the account that last answered it. It is
// shared by all backends because one conversation can be routed across them.
// Bounded to maxLastAnsweredEntries so long-lived gateways cannot leak memory.
const maxLastAnsweredEntries = 4096

var (
	lastAnsweredMu    sync.RWMutex
	lastAnswered      = make(map[string]string)
	lastAnsweredOrder []string
)

// turnCursor records the chain sum and count of user turns an account has seen
// for a conversation. It lets a session that missed another account's turn take
// only the missed messages instead of replaying the whole conversation.
// Bounded to maxTurnCursors so long-lived gateways cannot leak memory.
const maxTurnCursors = maxLastAnsweredEntries

type turnCursorKey struct {
	sessionKey string
	accountID  string
}

type turnCursor struct {
	sum   string
	count int
}

var (
	turnCursorMu    sync.RWMutex
	turnCursors     = make(map[turnCursorKey]turnCursor)
	turnCursorOrder []turnCursorKey
)

// RecordAnswer notes that accountID answered a turn of the conversation.
func RecordAnswer(sessionKey, accountID string) {
	if sessionKey == "" {
		return
	}
	lastAnsweredMu.Lock()
	if _, exists := lastAnswered[sessionKey]; !exists {
		if len(lastAnswered) >= maxLastAnsweredEntries {
			// Evict the oldest half to keep active conversations tracked
			// without doing O(N) work on every store.
			evict := len(lastAnsweredOrder) / 2
			if evict == 0 {
				clear(lastAnswered)
				lastAnsweredOrder = nil
			} else {
				for _, old := range lastAnsweredOrder[:evict] {
					delete(lastAnswered, old)
				}
				lastAnsweredOrder = append([]string(nil), lastAnsweredOrder[evict:]...)
			}
		}
		lastAnsweredOrder = append(lastAnsweredOrder, sessionKey)
	}
	lastAnswered[sessionKey] = accountID
	lastAnsweredMu.Unlock()
}

// RecordAnswerFor notes that accountID answered a turn of the conversation and
// records which user turns it saw, so a later switch back can send only the
// missed turns. It keeps RecordAnswer's last-answered tracking unchanged.
func RecordAnswerFor(sessionKey, accountID string, req ChatRequest) {
	RecordAnswer(sessionKey, accountID)
	if sessionKey == "" || accountID == "" {
		return
	}

	var users []string
	bare := true
	for _, m := range req.Messages {
		switch m.Role {
		case "user":
			users = append(users, m.Content)
		case "assistant":
			bare = false
		}
	}
	if len(users) == 0 {
		return
	}

	key := turnCursorKey{sessionKey: sessionKey, accountID: accountID}

	// A bare single-message request continues the stored session history, so
	// extend its cursor the same way ContinueSession extends its history sum.
	if bare && len(users) == 1 && !req.SharedSession {
		turnCursorMu.Lock()
		cursor, exists := turnCursors[key]
		if exists && cursor.count > 0 {
			cursor = turnCursor{sum: addTurn(cursor.sum, users[0]), count: cursor.count + 1}
		} else {
			cursor = turnCursor{sum: addTurn("", users[0]), count: 1}
		}
		storeTurnCursorLocked(key, cursor)
		turnCursorMu.Unlock()
		return
	}
	if req.SharedSession && bare && len(users) == 1 {
		// SharedSession names an end user, not a conversation: a bare message
		// starts a new conversation and cannot extend a stored cursor.
		return
	}

	cursor := turnCursor{sum: HistorySum(req.Messages), count: len(users)}
	turnCursorMu.Lock()
	storeTurnCursorLocked(key, cursor)
	turnCursorMu.Unlock()
}

func storeTurnCursorLocked(key turnCursorKey, cursor turnCursor) {
	if _, exists := turnCursors[key]; !exists {
		if len(turnCursors) >= maxTurnCursors {
			// Evict the oldest half, mirroring lastAnswered.
			evict := len(turnCursorOrder) / 2
			if evict == 0 {
				clear(turnCursors)
				turnCursorOrder = nil
			} else {
				for _, old := range turnCursorOrder[:evict] {
					delete(turnCursors, old)
				}
				turnCursorOrder = append([]turnCursorKey(nil), turnCursorOrder[evict:]...)
			}
		}
		turnCursorOrder = append(turnCursorOrder, key)
	}
	turnCursors[key] = cursor
}

// AnsweredElsewhere reports whether another account answered the conversation
// last, so an upstream session cached for accountID has missed turns.
func AnsweredElsewhere(sessionKey, accountID string) bool {
	lastAnsweredMu.RLock()
	last, ok := lastAnswered[sessionKey]
	lastAnsweredMu.RUnlock()
	return ok && last != accountID
}

// SwitchDelta is the prompt for an account whose session missed turns while
// another account answered the conversation. Seen is the user-turn chain sum
// the account already had when it last answered.
type SwitchDelta struct {
	Prompt   string
	Messages []Message
	Seen     string
}

// DeltaReplay returns the prompt for the turns accountID missed since it last
// answered sessionKey, when req.Messages extends the exact prefix of user turns
// it saw and the delta fits within MaxReplayPromptBytes.
func DeltaReplay(sessionKey, accountID string, req ChatRequest) (SwitchDelta, bool) {
	if sessionKey == "" || accountID == "" || !AnsweredElsewhere(sessionKey, accountID) {
		return SwitchDelta{}, false
	}
	turnCursorMu.RLock()
	cursor, ok := turnCursors[turnCursorKey{sessionKey: sessionKey, accountID: accountID}]
	turnCursorMu.RUnlock()
	if !ok || cursor.count <= 0 {
		return SwitchDelta{}, false
	}

	type userPos struct {
		idx     int
		content string
	}
	users := make([]userPos, 0, len(req.Messages))
	for i, m := range req.Messages {
		if m.Role == "user" {
			users = append(users, userPos{idx: i, content: m.Content})
		}
	}
	if len(users) <= cursor.count {
		return SwitchDelta{}, false
	}

	sum := ""
	for i := range cursor.count {
		sum = addTurn(sum, users[i].content)
	}
	if sum != cursor.sum {
		return SwitchDelta{}, false
	}

	// Everything from the next user turn on is new to the account's session.
	// Skip the assistant/tool messages the account itself produced for its
	// last-seen turn; the upstream session already holds them.
	start := users[cursor.count-1].idx + 1
	for start < len(req.Messages) && req.Messages[start].Role != "user" {
		start++
	}
	if start >= len(req.Messages) {
		return SwitchDelta{}, false
	}
	delta := append([]Message(nil), req.Messages[start:]...)

	total := 0
	for _, m := range delta {
		total += len(formatMessageBlock(m))
		if total > MaxReplayPromptBytes {
			return SwitchDelta{}, false
		}
	}
	return SwitchDelta{
		Prompt:   FormatPrompt(delta, false),
		Messages: delta,
		Seen:     cursor.sum,
	}, true
}

// ContinueSession reports whether an upstream session that has been sent the
// turns summed up by stored may answer req with only its newest user message,
// and returns the sum to store once it has.
//
// The earlier user messages in req must be the ones the session saw. A request
// carrying the newest message alone also continues a conversation its caller
// named, but not one named only after the user (SharedSession).
func ContinueSession(stored string, req ChatRequest) (next string, ok bool) {
	var users []string
	bare := true
	for _, m := range req.Messages {
		switch m.Role {
		case "user":
			users = append(users, m.Content)
		case "assistant":
			bare = false
		}
	}
	if len(users) == 0 {
		return stored, !req.SharedSession
	}
	earlier := ""
	for _, u := range users[:len(users)-1] {
		earlier = addTurn(earlier, u)
	}
	newest := users[len(users)-1]
	if bare && len(users) == 1 && !req.SharedSession {
		return addTurn(stored, newest), true
	}
	return addTurn(earlier, newest), stored == earlier
}

// HistorySum is the sum ContinueSession stores for a session that has seen
// every user message in messages.
func HistorySum(messages []Message) string {
	sum := ""
	for _, m := range messages {
		if m.Role == "user" {
			sum = addTurn(sum, m.Content)
		}
	}
	return sum
}

func addTurn(sum, message string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(sum+"\x00"+message)))
}
