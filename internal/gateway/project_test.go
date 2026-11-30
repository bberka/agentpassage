package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
)

func TestProjectFromCwd(t *testing.T) {
	root := t.TempDir()

	repo := filepath.Join(root, "agentpassage")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(repo, "internal", "gateway")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}

	wt := filepath.Join(root, "worktrees", "agentpassage", "t3-abcf4ca2")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	gitdir := filepath.Join(repo, ".git", "worktrees", "t3-abcf4ca2")
	if err := os.MkdirAll(gitdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wtSub := filepath.Join(wt, "internal")
	if err := os.MkdirAll(wtSub, 0o755); err != nil {
		t.Fatal(err)
	}

	plain := filepath.Join(root, "scratch")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		cwd  string
		want string
	}{
		{"regular repo", repo, "agentpassage"},
		{"repo subdirectory", nested, "agentpassage"},
		{"git worktree", wt, "agentpassage"},
		{"worktree subdirectory", wtSub, "agentpassage"},
		{"plain directory", plain, "scratch"},
		{"empty cwd", "", ""},
		{"root", "/", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := projectFromCwd(tc.cwd); got != tc.want {
				t.Errorf("projectFromCwd(%q) = %q, want %q", tc.cwd, got, tc.want)
			}
		})
	}
}

func TestProjectFromRequestPrecedence(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "agentpassage")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	newReq := func(project, cwd string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		if project != "" {
			r.Header.Set("X-Apx-Project", project)
		}
		if cwd != "" {
			r.Header.Set("X-Apx-Cwd", cwd)
		}
		return r
	}

	if got := projectFromRequest(newReq("", repo)); got != "agentpassage" {
		t.Errorf("cwd fallback = %q, want agentpassage", got)
	}
	if got := projectFromRequest(newReq("explicit", repo)); got != "explicit" {
		t.Errorf("X-Apx-Project = %q, want explicit", got)
	}

	legacy := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	legacy.Header.Set("X-Acpx-Project", "legacy")
	legacy.Header.Set("X-Apx-Cwd", repo)
	if got := projectFromRequest(legacy); got != "legacy" {
		t.Errorf("X-Acpx-Project = %q, want legacy", got)
	}

	keyed := newReq("explicit", repo)
	keyed = keyed.WithContext(context.WithValue(keyed.Context(), authCtxKey{}, &authPrincipal{
		KeyName: "client",
		Client:  &config.ClientKey{Project: "pinned"},
	}))
	if got := projectFromRequest(keyed); got != "pinned" {
		t.Errorf("client key project = %q, want pinned", got)
	}
}

func TestStreamDirectRecordsProjectFromCwd(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Server.LocalKey = "apx-test-key"
	cfg.Accounts = []config.AccountConfig{{
		ID: "deepseek-main", Name: "main", Kind: config.KindAPIKey, Backend: "deepseek",
		BaseURL: upstream.URL + "/v1", Enabled: true, MaxConcurrency: 4, Models: []string{"deepseek-chat"},
	}}
	sec := secrets.NewFileOnly(dir)
	if err := sec.Set("deepseek-main", "sk-upstream-test"); err != nil {
		t.Fatal(err)
	}
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(20, dir, sec.KnownSecrets)
	defer logs.Close()
	srv := New(dir, cfg, sec, reg, logs)

	repo := filepath.Join(dir, "agentpassage")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	req := backend.ChatRequest{
		Model:    "deepseek/deepseek-chat",
		Cwd:      repo,
		Messages: []backend.Message{{Role: "user", Content: "hi"}},
	}
	if _, err := srv.StreamDirect(context.Background(), req, func(backend.StreamChunk) error { return nil }); err != nil {
		t.Fatalf("StreamDirect: %v", err)
	}
	sum := srv.Usage().Summary()
	found := false
	for _, p := range sum.ByProject {
		if p.Project == "agentpassage" && p.Requests > 0 {
			found = true
		}
	}
	if !found {
		t.Fatalf("usage projects = %+v, want agentpassage", sum.ByProject)
	}
}
