package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeDNS maps names to addresses; anything else does not resolve.
func fakeDNS(m map[string][]string) func(context.Context, string) ([]netip.Addr, error) {
	return func(_ context.Context, host string) ([]netip.Addr, error) {
		var out []netip.Addr
		for _, s := range m[host] {
			out = append(out, netip.MustParseAddr(s))
		}
		if len(out) == 0 {
			return nil, errors.New("no such host")
		}
		return out, nil
	}
}

type refusals struct {
	mu   sync.Mutex
	list []Refusal
}

func (r *refusals) add(x Refusal) { r.mu.Lock(); r.list = append(r.list, x); r.mu.Unlock() }
func (r *refusals) all() []Refusal {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Refusal(nil), r.list...)
}

// startProxy serves p on a loopback port and returns its URL with the
// session "s_test" and p's token.
func startProxy(t *testing.T, p *Proxy) *url.URL {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go p.Serve(l)
	t.Cleanup(func() { l.Close(); p.Close() })
	return &url.URL{Scheme: "http", User: url.UserPassword("s_test", p.Token), Host: l.Addr().String()}
}

func client(proxy *url.URL) *http.Client {
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		Proxy:           http.ProxyURL(proxy),
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}
}

// rawConnect sends a CONNECT and returns the proxy's status line, the
// refusal header and the body.
func rawConnect(t *testing.T, proxy *url.URL, target, user, pass string) (int, string, string) {
	t.Helper()
	c, err := net.DialTimeout("tcp", proxy.Host, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if user != "" || pass != "" {
		req += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass)) + "\r\n"
	}
	fmt.Fprint(c, req+"\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return resp.StatusCode, "", ""
	}
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get(RefusedHeader), string(body)
}

func TestProxyAllowsListedHosts(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Error("the proxy passed its credentials on")
		}
		fmt.Fprintf(w, "plain %s %s", r.Host, r.URL.Path)
	}))
	defer plain.Close()
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "tunnelled")
	}))
	defer tlsSrv.Close()
	rules, _ := ParseRules([]string{"*.allowed.test", "exact.test"})
	// The test servers are on loopback, so this agent allows private
	// addresses; the refusal of private addresses is tested below.
	p := &Proxy{Agent: "coder", Policy: Policy{Rules: rules, Private: true}, Token: "tok",
		Lookup: fakeDNS(map[string][]string{"api.allowed.test": {"127.0.0.1"}, "exact.test": {"127.0.0.1"}})}
	u := startProxy(t, p)
	c := client(u)
	_, plainPort, _ := net.SplitHostPort(plain.Listener.Addr().String())
	resp, err := c.Get("http://api.allowed.test:" + plainPort + "/hello")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "plain api.allowed.test:"+plainPort+" /hello" {
		t.Fatalf("plain http: %d %q", resp.StatusCode, body)
	}
	_, tlsPort, _ := net.SplitHostPort(tlsSrv.Listener.Addr().String())
	resp, err = c.Get("https://exact.test:" + tlsPort + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "tunnelled" {
		t.Fatalf("CONNECT: %q", body)
	}
}

func TestProxyRefusesUnlistedHosts(t *testing.T) {
	var seen refusals
	rules, _ := ParseRules([]string{"pypi.org:443", "*.npmjs.org"})
	p := &Proxy{Agent: "coder", Policy: Policy{Rules: rules}, Token: "tok", OnRefuse: seen.add,
		Lookup: fakeDNS(nil)}
	u := startProxy(t, p)
	// Plain HTTP: a 403 with a one-line reason.
	resp, err := client(u).Get("http://evil.example/steal")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 403 || resp.Header.Get(RefusedHeader) != "refused" ||
		!strings.Contains(string(body), "evil.example:80 is refused: not on agent coder's egress allowlist (pypi.org:443, *.npmjs.org)") {
		t.Fatalf("plain refusal: %d %q", resp.StatusCode, body)
	}
	// CONNECT: refused with a 403, and the connection closed.
	for _, target := range []string{"pypi.org:22", "npmjs.org:443", "evil.example:443"} {
		code, hdr, body := rawConnect(t, u, target, "s_test", "tok")
		if code != 403 || hdr != "refused" || !strings.Contains(body, "not on agent coder's egress allowlist") {
			t.Errorf("CONNECT %s: %d %s %q", target, code, hdr, body)
		}
	}
	got := seen.all()
	if len(got) != 4 || got[0].Host != "evil.example" || got[0].Port != 80 || got[0].Session != "s_test" ||
		got[0].Agent != "coder" || got[1].Host != "pypi.org" || got[1].Port != 22 {
		t.Errorf("refusals: %+v", got)
	}
}

// A name on the list that resolves to a private address is refused after
// resolution, in every spelling of the address.
func TestProxyRefusesPrivateAfterResolution(t *testing.T) {
	dns := map[string][]string{
		"loop.test":      {"127.0.0.1"},
		"mapped.test":    {"::ffff:127.0.0.1"},
		"lan.test":       {"10.1.2.3"},
		"meta.test":      {"169.254.169.254"},
		"meta6.test":     {"fd00:ec2::254"},
		"nat64.test":     {"64:ff9b::a9fe:a9fe"}, // 169.254.169.254 in NAT64
		"sixto4.test":    {"2002:c0a8:101::1"},   // 192.168.1.1 in 6to4
		"cgnat.test":     {"100.64.0.1"},
		"linklocal.test": {"fe80::1"},
	}
	kinds := map[string]string{"loop.test": "loopback", "mapped.test": "loopback", "lan.test": "private",
		"meta.test": "cloud metadata", "meta6.test": "cloud metadata", "nat64.test": "cloud metadata",
		"sixto4.test": "private", "cgnat.test": "private", "linklocal.test": "link-local"}
	rules, _ := ParseRules([]string{"*.test", "*"})
	p := &Proxy{Agent: "coder", Policy: Policy{Rules: rules}, Token: "tok", Lookup: fakeDNS(dns)}
	u := startProxy(t, p)
	for host, kind := range kinds {
		code, hdr, body := rawConnect(t, u, host+":443", "", "tok")
		if code != 403 || hdr != "refused" || !strings.Contains(body, "a "+kind+" address") || !strings.Contains(body, "egress.private") {
			t.Errorf("%s: %d %s %q", host, code, hdr, body)
		}
	}
	// Names and literals that mean this machine or a metadata service are
	// refused before any lookup.
	for target, kind := range map[string]string{"localhost:80": "loopback", "app.localhost:80": "loopback",
		"metadata.google.internal:80": "cloud metadata", "127.0.0.1:22": "loopback", "[::1]:22": "loopback",
		"169.254.169.254:80": "cloud metadata", "[::ffff:10.0.0.1]:80": "private", "[64:ff9b::7f00:1]:80": "loopback"} {
		code, _, body := rawConnect(t, u, target, "", "tok")
		if code != 403 || !strings.Contains(body, "a "+kind+" address") {
			t.Errorf("%s: %d %q", target, code, body)
		}
	}
	// With private: true the same name gets through to the dial (which
	// fails here: nothing listens on port 1).
	p2 := &Proxy{Agent: "coder", Policy: Policy{Rules: rules, Private: true}, Token: "tok", Lookup: fakeDNS(dns),
		DialTimeout: 2 * time.Second}
	u2 := startProxy(t, p2)
	if code, hdr, _ := rawConnect(t, u2, "loop.test:1", "", "tok"); code != 502 || hdr != "error" {
		t.Errorf("private allowed: %d %s", code, hdr)
	}
}

func TestProxyNeedsToken(t *testing.T) {
	p := &Proxy{Agent: "coder", Policy: Policy{Rules: []Rule{{Any: true}}}, Token: "right"}
	u := startProxy(t, p)
	for _, pass := range []string{"", "wrong"} {
		code, hdr, _ := rawConnect(t, u, "example.com:443", "s", pass)
		if code != http.StatusProxyAuthRequired || hdr != "auth" {
			t.Errorf("password %q: %d %s", pass, code, hdr)
		}
	}
	empty := &Proxy{Agent: "coder", Policy: Policy{Rules: []Rule{{Any: true}}}}
	if code, _, _ := rawConnect(t, startProxy(t, empty), "example.com:443", "s", ""); code != http.StatusProxyAuthRequired {
		t.Errorf("a proxy with no token must refuse everyone: %d", code)
	}
}

func TestRelayReachesUnixSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "hkeg")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "p.sock")
	ul, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix sockets: %v", err)
	}
	p := &Proxy{Agent: "coder", Token: "tok"}
	go p.Serve(ul)
	defer ul.Close()
	tl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go Relay(tl, sock)
	defer tl.Close()
	u := &url.URL{Scheme: "http", User: url.UserPassword("s", "tok"), Host: tl.Addr().String()}
	if code, hdr, _ := rawConnect(t, u, "evil.example:443", "s", "tok"); code != 403 || hdr != "refused" {
		t.Errorf("through the relay: %d %s", code, hdr)
	}
	// With nobody on the socket, the relay says so.
	ul.Close()
	os.Remove(sock)
	c, err := net.Dial("tcp", tl.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	line, _ := bufio.NewReader(c).ReadString('\n')
	if !strings.Contains(line, "502") {
		t.Errorf("dead socket: %q", line)
	}
}
