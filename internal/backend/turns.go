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

// AnsweredElsewhere reports whether another account answered the conversation
// last, so an upstream session cached for accountID has missed turns.
func AnsweredElsewhere(sessionKey, accountID string) bool {
	lastAnsweredMu.RLock()
	last, ok := lastAnswered[sessionKey]
	lastAnsweredMu.RUnlock()
	return ok && last != accountID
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
