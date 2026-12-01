//go:build linux

package sandbox

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// probeProxyGet fetches target through the proxy the environment names and
// prints the status and body. The proxy is set by hand: Go's own reading of
// the environment never sends a loopback target to a proxy.
func probeProxyGet(target string) {
	proxy, err := url.Parse(os.Getenv("HTTP_PROXY"))
	if err != nil || proxy.Host == "" {
		fmt.Println("no HTTP_PROXY in the sandbox")
		return
	}
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy)}, Timeout: 10 * time.Second}
	resp, err := client.Get(target)
	if err != nil {
		fmt.Println("get:", err)
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	fmt.Println(resp.StatusCode, strings.TrimSpace(string(body)))
}

// requireNetwork skips the test when bwrap cannot limit the network here.
func requireNetwork(t *testing.T) {
	t.Helper()
	if err := Available(ModeBwrap); err != nil {
		t.Skipf("bwrap cannot run here: %v", err)
	}
	if err := NetworkAvailable(); err != nil {
		t.Skipf("bwrap cannot limit the network here: %v", err)
	}
}

// runNetProbe runs the probe under mode with the network setting, or
// outside any sandbox when mode is "".
func runNetProbe(t *testing.T, mode, network, kind, arg string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	argv, env := []string{self, probeArg, kind, arg}, []string(nil)
	if mode != "" {
		pol := Policy{ReadOnly: []string{self}, ReadWrite: []string{t.TempDir()}, Network: network}
		if argv, env, err = Command(mode, pol, argv); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(append(os.Environ(), env...), "GORACE=atexit_sleep_ms=0")
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("probe %s in %q/%q failed: %v\n%s", kind, mode, network, err, raw)
	}
	return strings.TrimSpace(string(raw))
}

// localService is a service on this machine's loopback, like a database or a
// dev server the agent has no business with.
func localService(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "local-service-secret")
	}))
	t.Cleanup(srv.Close)
	return srv
}

// testEgress gives the test its own proxy, with its socket in a temporary
// folder, and stops it afterwards. allow lists addresses the proxy lets
// through although they are local.
func testEgress(t *testing.T, allow ...string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "apxt") // t.TempDir is too long for a socket path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv("XDG_RUNTIME_DIR", dir)
	egress.close()
	t.Cleanup(egress.close)
	if len(allow) == 0 {
		return
	}
	egress.proxy = newEgressProxy(func(a netip.Addr) bool {
		for _, ok := range allow {
			if netip.MustParseAddrPort(ok).Addr() == a.Unmap() {
				return false
			}
		}
		return blockedAddr(a)
	})
}

// The point of sandbox_network: under either setting a sandboxed process
// cannot connect to a service on 127.0.0.1, which it can without it.
func TestRestrictedNetworkCannotReachLocalhost(t *testing.T) {
	srv := localService(t)
	addr := srv.Listener.Addr().String()
	if got := runNetProbe(t, "", "", "tcp", addr); got != "connect: OK" {
		t.Fatalf("without a sandbox the service answered %q; the checks below would prove nothing", got)
	}
	for _, mode := range []string{ModeLandlock, ModeBwrap} {
		t.Run(mode+"/unset", func(t *testing.T) {
			if err := Available(mode); err != nil {
				t.Skipf("%s cannot run here: %v", mode, err)
			}
			// The default is unchanged: the file sandbox alone leaves the
			// network open.
			if got := runNetProbe(t, mode, NetworkHost, "tcp", addr); got != "connect: OK" {
				t.Errorf("sandbox without sandbox_network: %q, want the service reachable as before", got)
			}
		})
	}
	for _, network := range []string{NetworkNone, NetworkProxy} {
		t.Run("bwrap/"+network, func(t *testing.T) {
			requireNetwork(t)
			testEgress(t)
			// The sandbox's own loopback has no such service.
			if got := runNetProbe(t, ModeBwrap, network, "tcp", addr); got != "connect: ECONNREFUSED" {
				t.Errorf("connecting to %s: %q, want ECONNREFUSED", addr, got)
			}
			// A Multipath TCP socket is what walks around Landlock's rules.
			if got := runNetProbe(t, ModeBwrap, network, "mptcp", addr); got == "connect: OK" {
				t.Errorf("connecting to %s over Multipath TCP worked", addr)
			}
		})
	}
}

// The network is a separate one, so UDP does not get out either, and the
// agent may still listen on its own loopback.
func TestRestrictedNetworkIsItsOwn(t *testing.T) {
	requireNetwork(t)
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	arrived := make(chan struct{}, 1)
	go func() {
		if _, _, err := udp.ReadFrom(make([]byte, 8)); err == nil {
			arrived <- struct{}{}
		}
	}()
	runNetProbe(t, ModeBwrap, NetworkNone, "udp", udp.LocalAddr().String())
	select {
	case <-arrived:
		t.Error("a UDP packet from the sandbox reached a socket on the host's loopback")
	case <-time.After(200 * time.Millisecond):
	}
	if got := runNetProbe(t, ModeBwrap, NetworkNone, "udp", "192.0.2.1:53"); got != "send: ENETUNREACH" {
		t.Errorf("sending UDP off the machine: %q, want ENETUNREACH", got)
	}
	if got := runNetProbe(t, ModeBwrap, NetworkNone, "listen", "127.0.0.1:0"); got != "listen: OK" {
		t.Errorf("listening on the sandbox's own loopback: %q", got)
	}
}

// A private network alone closes the host's abstract unix sockets (X11, the
// session bus), on kernels too old for the Landlock scope as well. The
// bwrap command is run without the helper, so only its own network setting
// is at work.
func TestRestrictedNetworkHidesAbstractSockets(t *testing.T) {
	requireNetwork(t)
	name := fmt.Sprintf("apx-sandbox-net-test-%d-%d", os.Getpid(), time.Now().UnixNano())
	ln, err := net.Listen("unix", "@"+name)
	if err != nil {
		t.Skipf("cannot listen on an abstract socket here: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	probe := func(network string) string {
		pol := Policy{ReadOnly: []string{self}, ReadWrite: []string{t.TempDir()}, Network: network}
		argv := bwrapCommand(pol, "", []string{self, probeArg, "abstract", name})
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Env = append(os.Environ(), "GORACE=atexit_sleep_ms=0")
		raw, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("probe failed: %v\n%s", err, raw)
		}
		return strings.TrimSpace(string(raw))
	}
	if got := probe(NetworkHost); got != "connect: OK" {
		t.Fatalf("on the host's network the socket answered %q; the check below would prove nothing", got)
	}
	if got := probe(NetworkNone); got != "connect: ECONNREFUSED" {
		t.Errorf("abstract socket from a private network: %q, want ECONNREFUSED", got)
	}
}

// With "proxy" the sandbox's only way out is apx's proxy, and the proxy
// refuses this machine. Asked for the local service it answers 403 itself.
func TestProxyNetworkRefusesLocalTargets(t *testing.T) {
	requireNetwork(t)
	srv := localService(t)
	testEgress(t)
	got := runNetProbe(t, ModeBwrap, NetworkProxy, "proxyget", srv.URL)
	if !strings.HasPrefix(got, "403 ") || !strings.Contains(got, "private network") || strings.Contains(got, "local-service-secret") {
		t.Errorf("fetching %s through the proxy: %q, want the proxy's 403", srv.URL, got)
	}
}

// The way out works: a target the proxy allows is fetched from inside the
// sandbox, through the helper's loopback port and the mounted socket, while
// connecting to that same target directly still fails. The test's proxy
// allows the local server, standing in for a public one.
func TestProxyNetworkCarriesAllowedRequests(t *testing.T) {
	requireNetwork(t)
	srv := localService(t)
	addr := srv.Listener.Addr().String()
	testEgress(t, addr)
	if got := runNetProbe(t, ModeBwrap, NetworkProxy, "proxyget", srv.URL); got != "200 local-service-secret" {
		t.Errorf("fetching an allowed target through the proxy: %q", got)
	}
	if got := runNetProbe(t, ModeBwrap, NetworkProxy, "tcp", addr); got != "connect: ECONNREFUSED" {
		t.Errorf("connecting to the target without the proxy: %q, want ECONNREFUSED", got)
	}
}

// The sandboxed command's exit code and output come back through the helper
// that carries its connections.
func TestBridgeHelperReportsTheCommandsExit(t *testing.T) {
	requireNetwork(t)
	testEgress(t)
	argv, env, err := Command(ModeBwrap, Policy{ReadWrite: []string{t.TempDir()}, Network: NetworkProxy}, []string{"sh", "-c", "echo $HTTPS_PROXY; exit 7"})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("err = %v, want exit code 7", err)
	}
	if got := strings.TrimSpace(string(out)); got != fmt.Sprintf("http://127.0.0.1:%d", bridgePort) {
		t.Errorf("HTTPS_PROXY inside the sandbox: %q", got)
	}
}

// A helper told to carry connections that cannot do so exits without
// running the command.
func TestBridgeHelperNeverRunsTheCommandWithoutItsRules(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	for _, rules := range [][]string{{"bridge="}, {"bridge=/x.sock", "scope"}, {"bridge=/x.sock", "rw=" + t.TempDir()}, {"self", "ro=/usr"}} {
		args := append(append([]string{HelperArg}, rules...), "--", "sh", "-c", "touch "+marker)
		out, err := exec.Command(os.Args[0], args...).CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 126 {
			t.Errorf("helper with %q: err=%v out=%s, want exit 126", rules, err, out)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the command ran although its rules were bad")
	}
}

// dialMPTCP connects to addr with a Multipath TCP socket.
func dialMPTCP(addr string) error {
	d := net.Dialer{Timeout: 5 * time.Second}
	d.SetMultipathTCP(true)
	conn, err := d.Dial("tcp", addr)
	if err == nil {
		conn.Close()
	}
	return err
}
