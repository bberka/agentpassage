package httpbackend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
)

// The test binary doubles as the start command. APX_START_HELPER is set only
// by the tests below, so the copy they run takes this branch and never the
// tests. Each run adds a line to the file it is given, which is how a test
// counts runs.
func TestMain(m *testing.M) {
	if os.Getenv("APX_START_HELPER") == "" {
		os.Exit(m.Run())
	}
	mode, runs := os.Args[1], os.Args[2]
	f, err := os.OpenFile(runs, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, _ = f.WriteString("run\n")
		_ = f.Close()
	}
	switch mode {
	case "fail":
		fmt.Fprintln(os.Stderr, "model file missing")
		os.Exit(3)
	case "serve", "slow": // a launcher that is the server, and runs until stopped
		if mode == "slow" {
			time.Sleep(1500 * time.Millisecond)
		}
		l, err := net.Listen("tcp", os.Args[3])
		if err != nil {
			os.Exit(4)
		}
		time.AfterFunc(30*time.Second, func() { os.Exit(5) }) // never outlive a failed test by much
		_ = http.Serve(l, fakeModelServer())
	}
	os.Exit(0) // "return": like systemctl, hands the server to someone else
}

func fakeModelServer() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = io.WriteString(w, `{"data":[{"id":"m"}]}`)
		case "/v1/chat/completions":
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"hi"}}]}`)
		case "/v1/embeddings":
			_, _ = io.WriteString(w, `{"data":[]}`)
		default:
			http.NotFound(w, r)
		}
	})
}

// stoppedAccount is a local account nothing listens for yet, whose start
// command is this test binary in the given mode.
func stoppedAccount(t *testing.T, mode string) (acct config.AccountConfig, addr, runs string) {
	t.Helper()
	t.Setenv("APX_START_HELPER", "1")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr = l.Addr().String()
	l.Close()
	runs = filepath.Join(t.TempDir(), "runs")
	return config.AccountConfig{
		ID: "ollama-local", Backend: "ollama", Name: "local", Kind: config.KindAPIKey,
		BaseURL: "http://" + addr + "/v1", AuthStyle: config.AuthNone,
		StartCommand: []string{os.Args[0], mode, runs, addr},
	}, addr, runs
}

func startClient(t *testing.T) *Client {
	c := New()
	c.start.poll = 10 * time.Millisecond
	t.Cleanup(c.Close)
	return c
}

func runCount(t *testing.T, runs string) int {
	t.Helper()
	data, err := os.ReadFile(runs)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return strings.Count(string(data), "run\n")
}

// waitForRuns waits until the start command has run want times. It gives up
// after a while, so a start that never happens fails the test, not hangs it.
func waitForRuns(t *testing.T, runs string, want int) bool {
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if runCount(t, runs) >= want {
			return true
		}
	}
	return false
}

func chat(c *Client, acct config.AccountConfig) error {
	_, err := c.Complete(context.Background(), acct, "", backendRequest("m"))
	return err
}

func TestRequestsToAStoppedServerShareOneStart(t *testing.T) {
	acct, addr, runs := stoppedAccount(t, "serve")
	c := startClient(t)

	var wg sync.WaitGroup
	errs := make([]error, 3)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i == 2 {
				_, _, errs[i] = c.Embed(context.Background(), acct, "", "m", []byte(`{"model":"m","input":"a"}`))
				return
			}
			errs[i] = chat(c, acct)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("request %d: %v", i, err)
		}
	}
	if err := chat(c, acct); err != nil {
		t.Errorf("request to the running server: %v", err)
	}
	if n := runCount(t, runs); n != 1 {
		t.Errorf("start command ran %d times, want 1", n)
	}

	// The launcher is still running, so apx stops it when it shuts down.
	c.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			break
		}
		conn.Close()
		if time.Now().After(deadline) {
			t.Fatal("launcher still listening after Close")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// serveAfterRuns stands in for the server a returning start command hands
// off to: it starts listening on addr once the command has run want times and
// delay has passed. The channel gets the server, to stop it.
func serveAfterRuns(t *testing.T, runs string, want int, addr string, delay time.Duration, handler http.Handler) <-chan *http.Server {
	up := make(chan *http.Server, 1)
	go func() {
		if !waitForRuns(t, runs, want) {
			up <- nil
			return
		}
		time.Sleep(delay)
		l, err := net.Listen("tcp", addr)
		if err != nil {
			t.Error(err)
			up <- nil
			return
		}
		srv := &http.Server{Handler: handler}
		go func() { _ = srv.Serve(l) }()
		up <- srv
	}()
	return up
}

func TestStartCommandThatReturnsIsRunAgainAfterTheServerStops(t *testing.T) {
	acct, addr, runs := stoppedAccount(t, "return")
	c := startClient(t)

	for want := 1; want <= 2; want++ {
		up := serveAfterRuns(t, runs, want, addr, 0, fakeModelServer())
		if err := chat(c, acct); err != nil {
			t.Fatalf("start %d: %v", want, err)
		}
		if n := runCount(t, runs); n != want {
			t.Fatalf("start command ran %d times, want %d", n, want)
		}
		if srv := <-up; srv != nil {
			srv.Close()
		}
		c.httpClient.CloseIdleConnections()
	}
}

// The command has returned and the server is still loading when a second
// request arrives. It waits for the same start.
func TestRequestDuringAStartJoinsIt(t *testing.T) {
	acct, addr, runs := stoppedAccount(t, "return")
	c := startClient(t)
	up := serveAfterRuns(t, runs, 1, addr, 400*time.Millisecond, fakeModelServer())

	first := make(chan error, 1)
	go func() { first <- chat(c, acct) }()
	if !waitForRuns(t, runs, 1) {
		t.Fatal("start command did not run")
	}
	time.Sleep(150 * time.Millisecond) // the command has exited by now
	if err := chat(c, acct); err != nil {
		t.Errorf("second request: %v", err)
	}
	if err := <-first; err != nil {
		t.Errorf("first request: %v", err)
	}
	if n := runCount(t, runs); n != 1 {
		t.Errorf("start command ran %d times, want 1", n)
	}
	if srv := <-up; srv != nil {
		srv.Close()
	}
}

// A model server accepts connections before its model is loaded, and answers
// 503 until then. The request is held back until the model list works.
func TestStartWaitsWhileTheServerIsLoading(t *testing.T) {
	acct, addr, runs := stoppedAccount(t, "return")
	c := startClient(t)
	var loaded atomic.Bool
	time.AfterFunc(300*time.Millisecond, func() { loaded.Store(true) })
	up := serveAfterRuns(t, runs, 1, addr, 0, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loaded.Load() {
			http.Error(w, `{"error":{"message":"Loading model"}}`, http.StatusServiceUnavailable)
			return
		}
		fakeModelServer().ServeHTTP(w, r)
	}))
	if err := chat(c, acct); err != nil {
		t.Errorf("request sent while the model was loading: %v", err)
	}
	if srv := <-up; srv != nil {
		srv.Close()
	}
}

// A launcher that is slower than the timeout fails the first request and
// keeps running. The next request waits for it and does not run a second one.
func TestLauncherStillStartingIsNotRunAgain(t *testing.T) {
	acct, _, runs := stoppedAccount(t, "slow")
	acct.StartTimeoutSeconds = 1
	c := startClient(t)

	if err := chat(c, acct); err == nil || !strings.Contains(err.Error(), "gave no answer within 1s") {
		t.Fatalf("first request: %v", err)
	}
	if err := chat(c, acct); err != nil {
		t.Fatalf("second request: %v", err)
	}
	if n := runCount(t, runs); n != 1 {
		t.Errorf("start command ran %d times, want 1", n)
	}
}

func TestServerThatDoesNotStartFailsTheRequest(t *testing.T) {
	for _, tc := range []struct {
		name, mode, want string
		command          []string
	}{
		{name: "command fails", mode: "fail", want: "ollama/local did not start: its start command failed (exit status 3)."},
		{name: "server never answers", mode: "return", want: "ollama/local did not start: its server gave no answer within 1s."},
		{name: "command missing", command: []string{filepath.Join(t.TempDir(), "no-such-launcher")}, want: "ollama/local did not start: its start command could not run ("},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acct, _, runs := stoppedAccount(t, tc.mode)
			acct.StartTimeoutSeconds = 1
			if tc.command != nil {
				acct.StartCommand = tc.command
			}
			c := startClient(t)
			var logged []string
			var mu sync.Mutex
			c.SetStartLog(func(_ config.AccountConfig, message string, err error) {
				mu.Lock()
				logged = append(logged, fmt.Sprint(message, " | ", err))
				mu.Unlock()
			})

			err := chat(c, acct)
			be, ok := backend.AsBackendError(err)
			if !ok || be.Kind != backend.ErrKindTransient || !strings.HasPrefix(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if tc.command == nil && runCount(t, runs) != 1 {
				t.Errorf("start command ran %d times, want 1", runCount(t, runs))
			}
			mu.Lock()
			defer mu.Unlock()
			all := strings.Join(logged, "\n")
			if !strings.Contains(all, "server did not start") {
				t.Errorf("log has no failure line: %q", all)
			}
			if tc.mode == "fail" && !strings.Contains(all, "model file missing") {
				t.Errorf("log lacks the command's output: %q", all)
			}
		})
	}
}

func TestProbeNeverStartsTheServer(t *testing.T) {
	acct, addr, runs := stoppedAccount(t, "serve")
	c := startClient(t)
	_, err := c.DiscoverAccount(context.Background(), acct, "")
	if err == nil || !strings.HasPrefix(err.Error(), "Can't reach ollama/local at "+addr) {
		t.Fatalf("probe: got %v", err)
	}
	if n := runCount(t, runs); n != 0 {
		t.Errorf("probe ran the start command %d times", n)
	}
}

func TestStartCommandIsRefusedForARemoteServer(t *testing.T) {
	acct, _, runs := stoppedAccount(t, "serve")
	acct.BaseURL = "http://models.example.com/v1"
	c := startClient(t)
	// No connection leaves the machine: every dial fails as "nothing listening".
	c.httpClient.Transport = &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	}}
	err := chat(c, acct)
	want := "apx will not run the start command of ollama/local: models.example.com is not a local server."
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %q", err, want)
	}
	if n := runCount(t, runs); n != 0 {
		t.Errorf("start command ran %d times for a remote server", n)
	}
}
