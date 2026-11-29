package httpbackend

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
)

// Each free-tier preset, with its base URL pointed at a fake upstream, must post chat to <base>/chat/completions.
// Cloudflare's base URL carries the account ID in its path, so the test fills that in too.
func TestFreeTierPresetsBuildChatURL(t *testing.T) {
	const accountID = "acc123"
	for _, p := range descriptors.BuiltInPresets() {
		if p.FreeTier == nil {
			continue
		}
		var gotPath, gotAuth string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
			_, _ = io.Copy(io.Discard, r.Body)
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
		}))
		base := strings.Replace(p.BaseURL, descriptors.AccountIDPlaceholder, accountID, 1)
		// Keep the preset's path, but send it to the fake upstream instead of the real host.
		path := base[strings.Index(base, "://")+3:]
		path = path[strings.Index(path, "/"):]
		acct := config.AccountConfig{BaseURL: srv.URL + path, AuthStyle: p.AuthStyle}
		if _, err := New().Complete(context.Background(), acct, "sk-test", backend.ChatRequest{Model: "m"}); err != nil {
			t.Fatalf("%s: %v", p.ID, err)
		}
		wantPath := path + "/chat/completions"
		if gotPath != wantPath {
			t.Errorf("%s: chat path = %q, want %q", p.ID, gotPath, wantPath)
		}
		if gotAuth != "Bearer sk-test" {
			t.Errorf("%s: Authorization = %q", p.ID, gotAuth)
		}
		srv.Close()
	}
}
