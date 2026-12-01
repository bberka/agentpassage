package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Network settings of a sandboxed account.
const (
	// NetworkHost leaves the agent on the host's network. It is the default.
	NetworkHost = ""
	// NetworkProxy lets the agent out only through apx's proxy, which
	// refuses this machine and private networks.
	NetworkProxy = "proxy"
	// NetworkNone gives the agent no network.
	NetworkNone = "none"
)

// ValidNetwork reports whether network is a value sandbox_network accepts.
func ValidNetwork(network string) bool {
	return network == NetworkHost || network == NetworkProxy || network == NetworkNone
}

// errBlockedAddr is the dial error for an address the proxy refuses.
var errBlockedAddr = errors.New("address is on this machine or a private network")

// blockedPrefixes are the reserved ranges the netip.Addr tests below miss.
var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),     // "this network"; Linux routes it to the machine
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT, also Tailscale
	netip.MustParsePrefix("192.0.0.0/24"),  // protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"), // benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),   // reserved and broadcast
	netip.MustParsePrefix("fec0::/10"),     // old site-local
}

// Prefixes of IPv6 addresses that carry an IPv4 address to connect to.
var (
	nat64Prefix = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour   = netip.MustParsePrefix("2002::/16")
)

// blockedAddr reports whether the proxy refuses to connect to a: loopback,
// private, link-local (which holds the cloud metadata address
// 169.254.169.254), multicast and reserved addresses, in IPv4, IPv6, and
// IPv4 carried inside IPv6.
func blockedAddr(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsLoopback() || a.IsPrivate() || a.IsUnspecified() ||
		a.IsLinkLocalUnicast() || a.IsMulticast() {
		return true
	}
	for _, p := range blockedPrefixes {
		if p.Contains(a) {
			return true
		}
	}
	b := a.As16()
	switch {
	case !a.Is6():
	case nat64Prefix.Contains(a):
		return blockedAddr(netip.AddrFrom4([4]byte(b[12:16])))
	case sixToFour.Contains(a):
		return blockedAddr(netip.AddrFrom4([4]byte(b[2:6])))
	}
	return false
}

// egressProxy is the HTTP proxy sandboxed agents reach the internet through.
// It forwards plain HTTP and opens CONNECT tunnels for everything else.
type egressProxy struct {
	dial    func(ctx context.Context, network, addr string) (net.Conn, error)
	forward *httputil.ReverseProxy
}

// newEgressProxy returns a proxy that refuses the addresses blocked reports.
// The check runs on the address being connected to, after the name was
// looked up, so a public name that points at 127.0.0.1 is refused too.
func newEgressProxy(blocked func(netip.Addr) bool) *egressProxy {
	dialer := &net.Dialer{
		Timeout: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || blocked(ap.Addr()) {
				return errBlockedAddr
			}
			return nil
		},
	}
	p := &egressProxy{dial: dialer.DialContext}
	p.forward = &httputil.ReverseProxy{
		Rewrite: func(*httputil.ProxyRequest) {}, // the request already names its target
		// Proxy is left nil: the host's own proxy variables are not followed.
		Transport: &http.Transport{DialContext: p.dial, IdleConnTimeout: 30 * time.Second},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			refuse(w, err)
		},
	}
	return p
}

// refuse answers a request the proxy could not connect for.
func refuse(w http.ResponseWriter, err error) {
	if errors.Is(err, errBlockedAddr) {
		http.Error(w, "apx sandbox: "+errBlockedAddr.Error()+", which sandbox_network = \"proxy\" does not allow", http.StatusForbidden)
		return
	}
	http.Error(w, "apx sandbox: "+err.Error(), http.StatusBadGateway)
}

func (p *egressProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodConnect:
		p.tunnel(w, r)
	case r.URL.IsAbs() && r.URL.Scheme == "http":
		p.forward.ServeHTTP(w, r)
	default:
		http.Error(w, "apx sandbox: this is a proxy; send an http:// URL or CONNECT", http.StatusBadRequest)
	}
}

func (p *egressProxy) tunnel(w http.ResponseWriter, r *http.Request) {
	up, err := p.dial(r.Context(), "tcp", r.Host)
	if err != nil {
		refuse(w, err)
		return
	}
	defer up.Close()
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "apx sandbox: tunnels are not supported here", http.StatusInternalServerError)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	defer client.Close()
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
		return
	}
	pipe(client, buf.Reader, up)
}

// pipe copies both ways between a and b until both directions end. fromA is
// what remains to be read from a.
func pipe(a net.Conn, fromA io.Reader, b net.Conn) {
	done := make(chan struct{})
	go func() {
		io.Copy(b, fromA)
		closeWrite(b)
		close(done)
	}()
	io.Copy(a, b)
	closeWrite(a)
	<-done
}

func closeWrite(c net.Conn) {
	if hc, ok := c.(interface{ CloseWrite() error }); ok {
		hc.CloseWrite()
		return
	}
	c.Close()
}

// egress is the one proxy of this apx process. It starts listening when the
// first sandboxed agent needs it and lasts as long as the process.
var egress = &egressListener{}

type egressListener struct {
	mu      sync.Mutex
	proxy   *egressProxy // tests set it; nil means the real rules
	sock    string
	closers []io.Closer
}

// socket returns the path of the proxy's unix socket, which bwrap mounts
// into a sandbox that has no network of its own.
func (e *egressListener) socket() (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sock != "" {
		return e.sock, nil
	}
	dir, err := egressDir()
	if err != nil {
		return "", err
	}
	sock := filepath.Join(dir, "proxy.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	if e.proxy == nil {
		e.proxy = newEgressProxy(blockedAddr)
	}
	srv := &http.Server{Handler: e.proxy, ReadHeaderTimeout: 30 * time.Second}
	e.closers = append(e.closers, srv, removeAll(dir))
	go srv.Serve(l)
	e.sock = sock
	return sock, nil
}

// close stops the proxy and removes its socket. Tests call it.
func (e *egressListener) close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, c := range e.closers {
		c.Close()
	}
	e.closers, e.sock, e.proxy = nil, "", nil
}

type removeAll string

func (dir removeAll) Close() error { return os.RemoveAll(string(dir)) }

// egressDir makes the private folder that holds the proxy socket, in the
// user's runtime folder or a temporary one. Folders left by apx processes
// that are gone are removed first.
func egressDir() (string, error) {
	const prefix = "apx-net-"
	base := "/tmp"
	for _, dir := range []string{os.Getenv("XDG_RUNTIME_DIR"), os.TempDir()} {
		// A socket's path is limited to about a hundred bytes.
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() && filepath.IsAbs(dir) && len(dir) < 60 {
			base = dir
			break
		}
	}
	old, _ := filepath.Glob(filepath.Join(base, prefix+"*"))
	for _, dir := range old {
		pid, _, _ := strings.Cut(strings.TrimPrefix(filepath.Base(dir), prefix), "-")
		if n, err := strconv.Atoi(pid); err == nil && n > 0 && processGone(n) {
			os.RemoveAll(dir)
		}
	}
	return os.MkdirTemp(base, prefix+strconv.Itoa(os.Getpid())+"-")
}

// proxyEnv points the programs in a sandbox at the proxy on its loopback
// port. NODE_USE_ENV_PROXY makes Node's own fetch follow the variables.
func proxyEnv(port int) []string {
	url := "http://127.0.0.1:" + strconv.Itoa(port)
	return []string{
		"HTTP_PROXY=" + url, "HTTPS_PROXY=" + url, "ALL_PROXY=" + url,
		"http_proxy=" + url, "https_proxy=" + url, "all_proxy=" + url,
		"NO_PROXY=", "no_proxy=", "NODE_USE_ENV_PROXY=1",
	}
}

// bridge accepts connections on l and carries each to the unix socket at
// sock. It runs inside a sandbox with no network, where l is that sandbox's
// own loopback and sock is the proxy apx mounted in.
func bridge(l net.Listener, sock string) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			up, err := net.Dial("unix", sock)
			if err != nil {
				fmt.Fprintf(os.Stderr, "apx sandbox: reach the proxy: %v\n", err)
				return
			}
			defer up.Close()
			pipe(c, bufio.NewReader(c), up)
		}()
	}
}
