package sandbox

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBlockedAddr(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "127.8.8.8", "::1", "0.0.0.0", "::", "0.1.2.3",
		"10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.1",
		"169.254.169.254", "fe80::1", "fc00::1", "fd12:3456::1", "fec0::1",
		"100.64.0.1", "100.100.100.100", "198.18.0.1", "192.0.0.8",
		"224.0.0.251", "ff02::1", "255.255.255.255", "240.0.0.1",
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", // IPv4 written as IPv6
		"64:ff9b::7f00:1", "64:ff9b::a00:1", // NAT64 to 127.0.0.1 and 10.0.0.1
		"2002:7f00:1::1", "2002:c0a8:101::1", // 6to4 to 127.0.0.1 and 192.168.1.1
	}
	for _, a := range blocked {
		if !blockedAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s is allowed, want it blocked", a)
		}
	}
	allowed := []string{
		"1.1.1.1", "8.8.8.8", "93.184.216.34", "172.32.0.1", "100.128.0.1", "192.169.0.1",
		"2606:4700:4700::1111", "::ffff:8.8.8.8", "64:ff9b::808:808", "2002:808:808::1",
	}
	for _, a := range allowed {
		if blockedAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s is blocked, want it allowed", a)
		}
	}
	if !blockedAddr(netip.Addr{}) {
		t.Error("an address that did not parse is allowed")
	}
}

// proxyClient returns a client that sends everything through the proxy, and
// the proxy's address.
func proxyClient(t *testing.T, blocked func(netip.Addr) bool) (*http.Client, string) {
	t.Helper()
	proxy := httptest.NewServer(newEgressProxy(blocked))
	t.Cleanup(proxy.Close)
	u, _ := url.Parse(proxy.URL)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u)}}
	t.Cleanup(client.CloseIdleConnections)
	return client, proxy.Listener.Addr().String()
}

func get(t *testing.T, client *http.Client, target string) (int, string) {
	t.Helper()
	resp, err := client.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(body))
}

// The proxy with its real rules refuses a service on this machine, by
// address and by a name that resolves to it, for plain HTTP and for tunnels.
func TestEgressProxyRefusesLocalTargets(t *testing.T) {
	var hits atomic.Int32
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, "local-service-secret")
	}))
	defer local.Close()
	port := local.Listener.Addr().(*net.TCPAddr).Port
	client, proxyAddr := proxyClient(t, blockedAddr)

	for _, host := range []string{"127.0.0.1", "localhost"} {
		status, body := get(t, client, fmt.Sprintf("http://%s:%d/", host, port))
		if status != http.StatusForbidden || strings.Contains(body, "secret") {
			t.Errorf("GET through the proxy to %s: %d %q, want 403", host, status, body)
		}
		conn, err := net.Dial("tcp", proxyAddr)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(conn, "CONNECT %s:%d HTTP/1.1\r\nHost: %s:%d\r\n\r\n", host, port, host, port)
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("CONNECT to %s: %d, want 403", host, resp.StatusCode)
		}
		conn.Close()
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the local service was reached %d times", n)
	}
}

// What the rules allow is carried: plain HTTP is forwarded, and a tunnel
// passes bytes both ways. The local servers stand in for public ones.
func TestEgressProxyCarriesAllowedTargets(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "hello from ", r.Host, r.URL.Path)
	}))
	defer target.Close()
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "hello over tls")
	}))
	defer secure.Close()
	client, proxyAddr := proxyClient(t, func(netip.Addr) bool { return false })

	if status, body := get(t, client, target.URL+"/path"); status != 200 || body != "hello from "+target.Listener.Addr().String()+"/path" {
		t.Errorf("forwarded GET: %d %q", status, body)
	}
	client.Transport.(*http.Transport).TLSClientConfig = secure.Client().Transport.(*http.Transport).TLSClientConfig
	if status, body := get(t, client, secure.URL); status != 200 || body != "hello over tls" {
		t.Errorf("GET through a tunnel: %d %q", status, body)
	}

	// Not a proxy request: the proxy serves nothing itself.
	resp, err := http.Get("http://" + proxyAddr + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a direct request to the proxy: %d, want 400", resp.StatusCode)
	}
}
