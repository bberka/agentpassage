package backend

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash"
	"sync"
)

// lastAnswered maps a session key to the account that last answered it. It is
// shared by all backends because one conversation can be routed across them.
// Bounded to maxLastAnsweredEntries so long-lived gateways cannot leak memory.
const maxLastAnsweredEntries = 4096

// turnCursor records the exact transcript boundary an account acknowledged for
// a conversation, plus bare-message continuations that did not carry the full
// transcript. It lets a session that missed another account's turns take only
// the missed messages instead of replaying the whole conversation.
// Bounded to maxTurnCursors so long-lived gateways cannot leak memory.
const maxTurnCursors = maxLastAnsweredEntries

type turnCursorKey struct {
	sessionKey string
	accountID  string
}

type turnCursor struct {
	// msgCount is the number of transcript messages covered by msgHash.
	msgCount int
	// msgHash chains every relevant field of messages[0:msgCount], including
	// system/assistant/tool messages and attachments.
	msgHash string
	// userSum is the user-turn chain ContinueSession uses for session reuse.
	userSum string
	// bareCount and bareSum track bare single-user-message continuations after
	// the exact boundary. Their intervening messages were not sent.
	bareCount int
	bareSum   string
}

// turnMu guards both lastAnswered and turnCursors so a completion updates the
// answering account and its cursor atomically for concurrent readers.
var turnMu sync.RWMutex

var (
	lastAnswered      = make(map[string]string)
	lastAnsweredOrder []string

	turnCursors     = make(map[turnCursorKey]turnCursor)
	turnCursorOrder []turnCursorKey
)

func recordLastAnsweredLocked(sessionKey, accountID string) {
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
}

// RecordAnswer notes that accountID answered a turn of the conversation.
func RecordAnswer(sessionKey, accountID string) {
	if sessionKey == "" {
		return
	}
	turnMu.Lock()
	recordLastAnsweredLocked(sessionKey, accountID)
	turnMu.Unlock()
}

// RecordAnswerFor notes that accountID answered a turn of the conversation and
// records the transcript boundary it acknowledged, so a later switch back can
// send only the missed messages. It keeps RecordAnswer's last-answered tracking
// unchanged.
func RecordAnswerFor(sessionKey, accountID string, req ChatRequest) {
	if sessionKey == "" {
		return
	}
	bare := len(req.Messages) == 1 && req.Messages[0].Role == "user" && !req.SharedSession

	turnMu.Lock()
	defer turnMu.Unlock()

	prevLast, hadPrev := lastAnswered[sessionKey]
	recordLastAnsweredLocked(sessionKey, accountID)
	if accountID == "" || req.SharedSession {
		// A SharedSession names an end user, not a conversation: identical
		// opening prompts across users make delta reuse ambiguous.
		return
	}
	if len(req.Messages) == 0 {
		return
	}

	key := turnCursorKey{sessionKey: sessionKey, accountID: accountID}
	if bare {
		m := req.Messages[0]
		if cursor, exists := turnCursors[key]; exists && cursor.msgCount > 0 && (!hadPrev || prevLast == accountID) {
			cursor.bareCount++
			cursor.bareSum = addTurn(cursor.bareSum, messageKey(m))
			cursor.userSum = addTurn(cursor.userSum, m.Content)
			storeTurnCursorLocked(key, cursor)
			return
		}
		storeTurnCursorLocked(key, turnCursor{
			msgCount: 1,
			msgHash:  addMessage("", m),
			userSum:  HistorySum(req.Messages),
		})
		return
	}

	storeTurnCursorLocked(key, turnCursor{
		msgCount: len(req.Messages),
		msgHash:  prefixHash(req.Messages, len(req.Messages)),
		userSum:  HistorySum(req.Messages),
	})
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
	turnMu.RLock()
	last, ok := lastAnswered[sessionKey]
	turnMu.RUnlock()
	return ok && last != accountID
}

// SwitchDelta is the prompt for an account whose session missed turns while
// another account answered the conversation. Seen is the user-turn history sum
// the account's upstream session had when it last answered.
type SwitchDelta struct {
	Prompt   string
	Messages []Message
	Seen     string
}

// DeltaReplay returns the prompt for the turns accountID missed since it last
// answered sessionKey, when req.Messages extends the exact transcript boundary
// it acknowledged and the delta fits within MaxReplayPromptBytes. Anything
// ambiguous falls back to a full replay.
func DeltaReplay(sessionKey, accountID string, req ChatRequest) (SwitchDelta, bool) {
	if sessionKey == "" || accountID == "" || req.SharedSession || len(req.Messages) == 0 {
		return SwitchDelta{}, false
	}

	turnMu.RLock()
	last, answered := lastAnswered[sessionKey]
	cursor, ok := turnCursors[turnCursorKey{sessionKey: sessionKey, accountID: accountID}]
	turnMu.RUnlock()
	if !ok || !answered || last == accountID {
		return SwitchDelta{}, false
	}
	if cursor.msgCount <= 0 || cursor.msgCount >= len(req.Messages) {
		return SwitchDelta{}, false
	}
	if prefixHash(req.Messages, cursor.msgCount) != cursor.msgHash {
		return SwitchDelta{}, false
	}

	// The account's own assistant reply to its last acknowledged turn was
	// generated inside the upstream session, so it is not part of the delta.
	pos := cursor.msgCount
	if pos < len(req.Messages) && req.Messages[pos].Role == "assistant" {
		pos++
	}

	// Bare single-message continuations carried only the new user message, so
	// match each acknowledged one against the full transcript now.
	if cursor.bareCount > 0 {
		chain := ""
		for range cursor.bareCount {
			if pos >= len(req.Messages) || req.Messages[pos].Role != "user" {
				return SwitchDelta{}, false
			}
			chain = addTurn(chain, messageKey(req.Messages[pos]))
			pos++
			if pos < len(req.Messages) && req.Messages[pos].Role == "assistant" {
				pos++
			}
		}
		if chain != cursor.bareSum {
			return SwitchDelta{}, false
		}
	}
	if pos >= len(req.Messages) {
		return SwitchDelta{}, false
	}
	// A second assistant right after the account's own reply, or a system
	// message inserted past the boundary, has uncertain ownership.
	if req.Messages[pos].Role == "assistant" || req.Messages[pos].Role == "system" {
		return SwitchDelta{}, false
	}
	for _, m := range req.Messages[pos:] {
		if m.Role == "system" {
			return SwitchDelta{}, false
		}
	}
	delta := append([]Message(nil), req.Messages[pos:]...)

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
		Seen:     cursor.userSum,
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

func hashString(h hash.Hash, s string) {
	var n [8]byte
	binary.LittleEndian.PutUint64(n[:], uint64(len(s)))
	h.Write(n[:])
	h.Write([]byte(s))
}

func hashInt(h hash.Hash, v int) {
	var n [8]byte
	binary.LittleEndian.PutUint64(n[:], uint64(v))
	h.Write(n[:])
}

func hashMessage(h hash.Hash, m Message) {
	hashString(h, m.Role)
	hashString(h, m.Content)
	hashString(h, m.ToolCallID)
	hashInt(h, len(m.ToolCalls))
	for _, tc := range m.ToolCalls {
		hashString(h, tc.ID)
		hashString(h, tc.Name)
		hashString(h, tc.Arguments)
	}
	hashInt(h, len(m.Attachments))
	for _, a := range m.Attachments {
		hashString(h, a.Kind)
		hashString(h, a.MimeType)
		hashString(h, a.Name)
		hashString(h, a.Data)
		hashString(h, a.Text)
		hashString(h, a.URI)
	}
}

// addMessage extends a cumulative transcript hash with one message.
func addMessage(sum string, m Message) string {
	h := sha256.New()
	hashString(h, sum)
	hashMessage(h, m)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// messageKey identifies a single message for bare-continuation matching.
func messageKey(m Message) string {
	h := sha256.New()
	hashMessage(h, m)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// prefixHash hashes messages[0:count] cumulatively.
func prefixHash(messages []Message, count int) string {
	sum := ""
	for i := range count {
		sum = addMessage(sum, messages[i])
	}
	return sum
}
