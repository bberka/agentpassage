package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/health"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/secrets"
	"github.com/bberka/agentpassage/internal/testaddr"
)

func fakeLocalModels() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/v1/models":
			_, _ = io.WriteString(w, `{"data":[{"id":"m"}]}`)
		case "/v1/chat/completions":
			if bytes.Contains(body, []byte(`"stream":true`)) {
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"from local\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
				return
			}
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"from local"}}]}`)
		case "/v1/embeddings", "/v1/images/generations":
			_, _ = io.WriteString(w, `{"data":[{"note":"from local"}]}`)
		default:
			http.NotFound(w, r)
		}
	})
}

// startGateway is apx with the given accounts, all serving model "m".
func startGateway(t *testing.T, accounts ...config.AccountConfig) (*Server, *logbuf.Buffer, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Server.LocalKey = "apx-test-key"
	cfg.Alerts.Enabled = false
	for i := range accounts {
		accounts[i].Kind, accounts[i].AuthStyle = config.KindAPIKey, config.AuthNone
		accounts[i].Enabled, accounts[i].MaxConcurrency = true, 4
		accounts[i].Models, accounts[i].ExposeMode = []string{"m"}, config.ExposePool
	}
	cfg.Accounts = accounts
	sec := secrets.NewFileOnly(dir)
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(50, dir, sec.KnownSecrets)
	t.Cleanup(func() { _ = logs.Close() })
	srv := New(dir, cfg, sec, reg, logs)
	t.Cleanup(srv.StopStartCommands)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, logs, ts.URL
}

func postJSON(t *testing.T, url, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer apx-test-key")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

// startCommand is a command for an account's start_command: this test binary,
// which TestMain turns into a helper that adds a line to the returned file and
// exits with the given status.
func startCommand(t *testing.T, exit string) (command []string, runs func() int) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "runs")
	t.Setenv(startHelperEnv, file)
	return []string{os.Args[0], exit}, func() int {
		data, _ := os.ReadFile(file)
		return strings.Count(string(data), "run\n")
	}
}

func accountHealth(t *testing.T, srv *Server, id string) (health.Result, health.Report) {
	t.Helper()
	rep, err := srv.CheckHealthNow(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rep.Accounts {
		if r.AccountID == id {
			return r, rep
		}
	}
	t.Fatalf("no health result for %s", id)
	return health.Result{}, rep
}

func TestRequestStartsAStoppedLocalServer(t *testing.T) {
	for _, tc := range []struct {
		name, backend, path, body string
	}{
		{"chat", "ollama", "/v1/chat/completions", `{"model":"ollama/m","messages":[{"role":"user","content":"hi"}]}`},
		{"streamed chat", "ollama", "/v1/chat/completions", `{"model":"ollama/m","stream":true,"messages":[{"role":"user","content":"hi"}]}`},
		{"embeddings", "ollama", "/v1/embeddings", `{"model":"ollama/m","input":"hi"}`},
		{"image", "comfyui", "/v1/images/generations", `{"model":"comfyui/m","prompt":"a lake"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := testaddr.Free(t)
			command, runs := startCommand(t, "0")
			id := tc.backend + "-local"
			srv, _, url := startGateway(t, config.AccountConfig{
				ID: id, Name: "local", Backend: tc.backend, BaseURL: "http://" + addr + "/v1", StartCommand: command,
			})

			// The health probe finds it stopped, twice, and leaves it stopped.
			for range 2 {
				res, rep := accountHealth(t, srv, id)
				if res.Status != health.StatusStopped || rep.UnhealthyCount != 0 {
					t.Fatalf("health of a stopped account: %s, %d unhealthy", res.Status, rep.UnhealthyCount)
				}
			}
			if runs() != 0 {
				t.Fatalf("health probe ran the start command %d times", runs())
			}

			// The server comes up once the start command has run.
			go func() {
				for deadline := time.Now().Add(10 * time.Second); runs() == 0; time.Sleep(5 * time.Millisecond) {
					if time.Now().After(deadline) {
						return // the request fails the test
					}
				}
				l, err := net.Listen("tcp", addr)
				if err != nil {
					t.Error(err)
					return
				}
				upstream := &http.Server{Handler: fakeLocalModels()}
				t.Cleanup(func() { _ = upstream.Close() })
				_ = upstream.Serve(l)
			}()

			status, body := postJSON(t, url+tc.path, tc.body)
			if status != http.StatusOK || !strings.Contains(body, "from local") {
				t.Fatalf("request: HTTP %d %s", status, body)
			}
			if runs() != 1 {
				t.Errorf("start command ran %d times, want 1", runs())
			}
			if res, _ := accountHealth(t, srv, id); res.Status != health.StatusHealthy {
				t.Errorf("health after the start: %s", res.Status)
			}
		})
	}
}

func TestFailedStartFailsOverToTheNextAccount(t *testing.T) {
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"from second"}}]}`)
	}))
	t.Cleanup(second.Close)
	const chat = `{"model":"ollama/m","messages":[{"role":"user","content":"hi"}]}`

	for _, tc := range []struct {
		name, exit, want string
	}{
		{"command fails", "3", "ollama/first did not start: its start command failed (exit status 3)."},
		{"server never answers", "0", "ollama/first did not start: its server gave no answer within 1s."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command, runs := startCommand(t, tc.exit)
			first := config.AccountConfig{
				ID: "ollama-first", Name: "first", Backend: "ollama", BaseURL: "http://" + testaddr.Free(t) + "/v1",
				StartCommand: command, StartTimeoutSeconds: 1,
			}
			_, logs, url := startGateway(t, first, config.AccountConfig{ID: "ollama-second", Name: "second", Backend: "ollama", BaseURL: second.URL + "/v1"})

			status, body := postJSON(t, url+"/v1/chat/completions", chat)
			if status != http.StatusOK || !strings.Contains(body, "from second") {
				t.Fatalf("request: HTTP %d %s", status, body)
			}
			if runs() != 1 {
				t.Errorf("start command ran %d times, want 1", runs())
			}
			var logged []string
			for _, e := range logs.Entries() {
				logged = append(logged, e.Account+" "+e.Message+" "+e.Error)
			}
			if all := strings.Join(logged, "\n"); !strings.Contains(all, "ollama/first server did not start") {
				t.Errorf("log does not say the server did not start:\n%s", all)
			}

			// With no other account, the client gets the reason.
			_, _, alone := startGateway(t, first)
			status, body = postJSON(t, alone+"/v1/chat/completions", chat)
			var reply struct {
				Error struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			_ = json.Unmarshal([]byte(body), &reply)
			if status < 500 || !strings.Contains(reply.Error.Message, tc.want) {
				t.Errorf("alone: HTTP %d %q, want %q", status, reply.Error.Message, tc.want)
			}
		})
	}
}

// Without a start command nothing changes: the request fails as unreachable,
// and health counts the account as failing.
func TestStoppedServerWithoutStartCommandIsUnchanged(t *testing.T) {
	addr := testaddr.Free(t)
	srv, _, url := startGateway(t, config.AccountConfig{ID: "ollama-local", Name: "local", Backend: "ollama", BaseURL: "http://" + addr + "/v1"})
	status, body := postJSON(t, url+"/v1/chat/completions", `{"model":"ollama/m","messages":[{"role":"user","content":"hi"}]}`)
	if status < 500 || !strings.Contains(body, "Can't reach ollama/local at "+addr) {
		t.Errorf("request: HTTP %d %s", status, body)
	}
	if res, rep := accountHealth(t, srv, "ollama-local"); res.Status != health.StatusDegraded || rep.UnhealthyCount != 1 {
		t.Errorf("health: %s, %d unhealthy", res.Status, rep.UnhealthyCount)
	}
}

// A server the gateway starts is stopped by its stop command once nobody has
// requested it for the idle time. The stop helper's run is the second one,
// after the start's.
func TestIdleStartedServerIsStoppedByTheGateway(t *testing.T) {
	addr := testaddr.Free(t)
	command, runs := startCommand(t, "0")
	acct := config.AccountConfig{
		ID: "ollama-local", Name: "local", Backend: "ollama", BaseURL: "http://" + addr + "/v1",
		StartCommand: command, StopCommand: command, StopAfterIdleSeconds: 1,
	}
	_, logs, url := startGateway(t, acct)

	// The server comes up once the start command has run.
	go func() {
		for deadline := time.Now().Add(10 * time.Second); runs() == 0; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				return // the request fails the test
			}
		}
		l, err := net.Listen("tcp", addr)
		if err != nil {
			t.Error(err)
			return
		}
		upstream := &http.Server{Handler: fakeLocalModels()}
		t.Cleanup(func() { _ = upstream.Close() })
		_ = upstream.Serve(l)
	}()

	status, body := postJSON(t, url+"/v1/chat/completions", `{"model":"ollama/m","messages":[{"role":"user","content":"hi"}]}`)
	if status != http.StatusOK || !strings.Contains(body, "from local") {
		t.Fatalf("request: HTTP %d %s", status, body)
	}
	if runs() != 1 {
		t.Fatalf("start command ran %d times, want 1", runs())
	}

	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if runs() < 2 {
			continue
		}
		var all strings.Builder
		for _, e := range logs.Entries() {
			all.WriteString(e.Message + "\n")
		}
		if strings.Contains(all.String(), "server stopped after") {
			// The stop is logged once the command has been waited for.
			if runs() != 2 {
				t.Fatalf("command runs: %d, want 2", runs())
			}
			return
		}
	}
	var all strings.Builder
	for _, e := range logs.Entries() {
		all.WriteString(e.Message + "\n")
	}
	t.Fatalf("idle server was not stopped: %d command runs, log:\n%s", runs(), all.String())
}
