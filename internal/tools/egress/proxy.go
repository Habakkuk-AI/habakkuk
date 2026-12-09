package egress

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

// RefusedHeader marks a response the egress proxy wrote itself, so a
// command (and the doctor's check) can tell a refusal from the far end's
// own 403.
const RefusedHeader = "X-Habakkuk-Egress"

// Refusal is one connection the proxy turned down.
type Refusal struct {
	Agent   string
	Session string // from the proxy URL's user name; may be empty or wrong
	Host    string
	Port    int
	Reason  string
}

// Proxy is one agent's egress proxy: an HTTP proxy that answers CONNECT
// (for HTTPS and any other TCP protocol a client tunnels) and plain HTTP
// requests, and connects only where the agent's policy allows. Every
// request must carry the agent's token as the proxy password.
type Proxy struct {
	Agent  string
	Policy Policy
	Token  string
	Log    *slog.Logger
	// OnRefuse hears about every refused connection; nil ignores them.
	OnRefuse func(Refusal)
	// Lookup resolves a host name; nil uses the system resolver. Tests
	// set it to return private addresses for public-looking names.
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// DialTimeout bounds one connection attempt (default 15s).
	DialTimeout time.Duration

	once      sync.Once
	transport *http.Transport
}

func (p *Proxy) log() *slog.Logger {
	if p.Log != nil {
		return p.Log
	}
	return slog.New(slog.DiscardHandler)
}

// Serve answers proxy requests on l until it is closed.
func (p *Proxy) Serve(l net.Listener) error {
	srv := &http.Server{Handler: p, ReadHeaderTimeout: 30 * time.Second,
		ErrorLog: log.New(io.Discard, "", 0)}
	err := srv.Serve(l)
	if errors.Is(err, net.ErrClosed) || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// refusedError is a connection the policy does not allow.
type refusedError struct{ reason string }

func (e *refusedError) Error() string { return e.reason }

func (p *Proxy) refuse(host string, port int, format string, args ...any) error {
	return &refusedError{reason: fmt.Sprintf("%s is refused: ", net.JoinHostPort(host, strconv.Itoa(port))) + fmt.Sprintf(format, args...)}
}

// Check decides on a connection before any DNS lookup: the allowlist, and
// names that always mean this machine or a metadata service.
func (p *Proxy) Check(host string, port int) error {
	if !p.Policy.Allowed(host, port) {
		return p.refuse(host, port, "not on agent %s's egress allowlist (%s)", p.Agent, p.Policy.Describe())
	}
	if !p.Policy.Private {
		if k := tools.PrivateHostKind(host); k != "" {
			return p.refuse(host, port, "a %s address; set egress.private to reach it", k)
		}
	}
	return nil
}

// Dial connects to host:port after Check, resolving the name itself and
// connecting only to addresses the policy allows, so a name that resolves
// to a private address is refused however it is spelled (IPv4-mapped,
// NAT64, 6to4 included).
func (p *Proxy) Dial(ctx context.Context, host string, port int) (net.Conn, error) {
	if err := p.Check(host, port); err != nil {
		return nil, err
	}
	timeout := p.DialTimeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	name := strings.Trim(host, "[]")
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(name); err == nil {
		addrs = []netip.Addr{a.WithZone("")}
	} else {
		lookup := p.Lookup
		if lookup == nil {
			lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
				return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			}
		}
		if addrs, err = lookup(ctx, name); err != nil {
			return nil, fmt.Errorf("resolve %s: %w", name, err)
		}
	}
	var ok []netip.Addr
	var kind string
	var first netip.Addr
	for _, a := range addrs {
		if k := tools.PrivateKind(a); k != "" && !p.Policy.Private {
			if kind == "" {
				kind, first = k, a
			}
			continue
		}
		ok = append(ok, a)
	}
	if len(ok) == 0 {
		if kind != "" {
			return nil, p.refuse(host, port, "it resolves to %s, a %s address; set egress.private to reach it", first, kind)
		}
		return nil, fmt.Errorf("resolve %s: no addresses", name)
	}
	d := &net.Dialer{Control: p.control}
	var lastErr error
	for _, a := range ok {
		c, err := d.DialContext(ctx, "tcp", netip.AddrPortFrom(a, uint16(port)).String())
		if err == nil {
			return c, nil
		}
		lastErr = err
		var re *refusedError
		if errors.As(err, &re) || ctx.Err() != nil {
			break
		}
	}
	return nil, lastErr
}

// control checks the address of every connection once more, as the
// socket is made.
func (p *Proxy) control(_, address string, _ syscall.RawConn) error {
	if p.Policy.Private {
		return nil
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return &refusedError{reason: "unresolved address " + address}
	}
	if k := tools.PrivateKind(ap.Addr()); k != "" {
		return &refusedError{reason: fmt.Sprintf("%s is a %s address", ap.Addr(), k)}
	}
	return nil
}

// authorized checks the Proxy-Authorization header against the token and
// returns the user name, which names the session that ran the command.
func (p *Proxy) authorized(r *http.Request) (string, bool) {
	scheme, cred, ok := strings.Cut(r.Header.Get("Proxy-Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "basic") {
		return "", false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(cred))
	if err != nil {
		return "", false
	}
	user, pass, _ := strings.Cut(string(raw), ":")
	if p.Token == "" || subtle.ConstantTimeCompare([]byte(pass), []byte(p.Token)) != 1 {
		return "", false
	}
	return user, true
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	session, ok := p.authorized(r)
	if !ok {
		w.Header().Set("Proxy-Authenticate", `Basic realm="habakkuk-egress"`)
		w.Header().Set(RefusedHeader, "auth")
		http.Error(w, "habakkuk egress: this proxy needs the agent's proxy credentials (use the HTTP_PROXY you were given)", http.StatusProxyAuthRequired)
		return
	}
	if session == "hk" {
		session = ""
	}
	var host string
	var port int
	switch {
	case r.Method == http.MethodConnect:
		h, ps, err := net.SplitHostPort(r.Host)
		if err != nil {
			http.Error(w, "habakkuk egress: CONNECT needs host:port", http.StatusBadRequest)
			return
		}
		if port, err = strconv.Atoi(ps); err != nil || port < 1 || port > 65535 {
			http.Error(w, "habakkuk egress: bad port", http.StatusBadRequest)
			return
		}
		host = h
	case r.URL.IsAbs() && r.URL.Scheme == "http":
		host = r.URL.Hostname()
		port = 80
		if ps := r.URL.Port(); ps != "" {
			n, err := strconv.Atoi(ps)
			if err != nil || n < 1 || n > 65535 {
				http.Error(w, "habakkuk egress: bad port", http.StatusBadRequest)
				return
			}
			port = n
		}
	default:
		http.Error(w, "habakkuk egress: send http:// requests with their full URL, and use CONNECT for anything else", http.StatusBadRequest)
		return
	}
	if host == "" {
		http.Error(w, "habakkuk egress: no host", http.StatusBadRequest)
		return
	}
	if r.Method == http.MethodConnect {
		p.tunnel(w, r, session, host, port)
		return
	}
	p.forward(w, r, session, host, port)
}

// refused writes the one-line reason a connection was turned down, logs
// it and tells OnRefuse.
func (p *Proxy) refused(w http.ResponseWriter, session, host string, port int, err error) {
	reason := err.Error()
	p.log().Warn("egress refused", "agent", p.Agent, "session", session, "host", host, "port", port, "reason", reason)
	if p.OnRefuse != nil {
		p.OnRefuse(Refusal{Agent: p.Agent, Session: session, Host: host, Port: port, Reason: reason})
	}
	w.Header().Set(RefusedHeader, "refused")
	w.Header().Set("Connection", "close")
	http.Error(w, "habakkuk egress: "+reason, http.StatusForbidden)
}

func (p *Proxy) dialFailed(w http.ResponseWriter, session, host string, port int, err error) {
	var re *refusedError
	if errors.As(err, &re) {
		p.refused(w, session, host, port, re)
		return
	}
	w.Header().Set(RefusedHeader, "error")
	w.Header().Set("Connection", "close")
	http.Error(w, "habakkuk egress: "+err.Error(), http.StatusBadGateway)
}

func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request, session, host string, port int) {
	up, err := p.Dial(r.Context(), host, port)
	if err != nil {
		p.dialFailed(w, session, host, port, err)
		return
	}
	defer func() { _ = up.Close() }()
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "habakkuk egress: cannot tunnel", http.StatusInternalServerError)
		return
	}
	client, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer func() { _ = client.Close() }()
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	pipe(client, rw.Reader, up)
}

// pipe copies both ways between a client (whose buffered bytes are read
// first) and the far end until both directions are done.
func pipe(client net.Conn, buffered *bufio.Reader, up net.Conn) {
	var src io.Reader = client
	if buffered != nil && buffered.Buffered() > 0 {
		src = io.MultiReader(io.LimitReader(buffered, int64(buffered.Buffered())), client)
	}
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(up, src)
		closeWrite(up)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, up)
		closeWrite(client)
		done <- struct{}{}
	}()
	<-done
	<-done
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}

// hopHeaders are dropped when forwarding a plain HTTP request.
var hopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
	"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

func (p *Proxy) forward(w http.ResponseWriter, r *http.Request, session, host string, port int) {
	if err := p.Check(host, port); err != nil {
		p.refused(w, session, host, port, err)
		return
	}
	p.once.Do(func() {
		p.transport = &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				h, ps, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				n, _ := strconv.Atoi(ps)
				return p.Dial(ctx, h, n)
			},
			MaxIdleConns: 20, IdleConnTimeout: 90 * time.Second,
			ResponseHeaderTimeout: 5 * time.Minute,
		}
	})
	out := r.Clone(r.Context())
	out.RequestURI = ""
	for _, h := range hopHeaders {
		out.Header.Del(h)
	}
	if c := r.Header.Get("Connection"); c != "" {
		for _, f := range strings.Split(c, ",") {
			out.Header.Del(strings.TrimSpace(f))
		}
	}
	resp, err := p.transport.RoundTrip(out)
	if err != nil {
		p.dialFailed(w, session, host, port, err)
		return
	}
	defer resp.Body.Close()
	for _, h := range hopHeaders {
		resp.Header.Del(h)
	}
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// Close releases idle upstream connections.
func (p *Proxy) Close() {
	if p.transport != nil {
		p.transport.CloseIdleConnections()
	}
}
