package egress

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Main runs a hidden helper action of the habakkuk binary and returns its
// exit code:
//
//	jail [-socket S] -uid U -gid G [-hide P]... -- PROGRAM ARGS...
//	    (Linux, started in new namespaces) run PROGRAM with only the proxy
//	relay -stdio [-listen ADDR]
//	    (in a docker sandbox) carry connections on ADDR to Habakkuk over
//	    standard input and output; exit code 3 when ADDR is taken
//	check [-isolated]
//	    from inside a command's confinement, check that the proxy in
//	    $HTTPS_PROXY answers and, with -isolated, that direct connections
//	    and DNS fail
//	fetch URL
//	    GET URL through the proxy in the environment and print the status,
//	    whether the proxy refused it, and the start of the body (tests)
//	noop
//	    exit 0 (the jail's probe)
func Main(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "habakkuk egress: no action")
		return 125
	}
	switch args[0] {
	case "jail":
		return runJail(args[1:])
	case "relay":
		return runRelay(args[1:])
	case "check":
		return runCheck(args[1:], os.Stdout)
	case "fetch":
		return runFetch(args[1:], os.Stdout)
	case "noop":
		return 0
	}
	fmt.Fprintf(os.Stderr, "habakkuk egress: unknown action %q\n", args[0])
	return 125
}

func runRelay(args []string) int {
	fs := flag.NewFlagSet("relay", flag.ContinueOnError)
	listen := fs.String("listen", net.JoinHostPort("127.0.0.1", strconv.Itoa(RelayPort)), "address to listen on")
	stdio := fs.Bool("stdio", false, "carry connections over standard input and output")
	if err := fs.Parse(args); err != nil || !*stdio {
		fmt.Fprintln(os.Stderr, "habakkuk egress: relay needs -stdio")
		return 125
	}
	l, err := net.Listen("tcp", *listen)
	if errors.Is(err, syscall.EADDRINUSE) {
		fmt.Fprintln(os.Stderr, "habakkuk egress: another relay already listens on", *listen)
		return 3
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "habakkuk egress: relay: %v\n", err)
		return 1
	}
	if err := relayStdio(l, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "habakkuk egress: relay: %v\n", err)
		return 1
	}
	return 0
}

// CheckHost is the made-up host the check asks the proxy for. It is not
// on any allowlist but "*", and it does not resolve.
const CheckHost = "egress-check.habakkuk.invalid"

// runCheck checks a command's confinement from inside it. Each line it
// prints starts with "ok", "FAIL" or "unsure".
func runCheck(args []string, w io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	isolated := fs.Bool("isolated", false, "expect no direct network")
	if err := fs.Parse(args); err != nil {
		return 125
	}
	failed := false
	raw := os.Getenv("HTTPS_PROXY")
	u, err := url.Parse(raw)
	if raw == "" || err != nil || u.Host == "" {
		fmt.Fprintln(w, "FAIL proxy: HTTPS_PROXY is not set for commands")
		return 1
	}
	if err := askProxy(u); err != nil {
		fmt.Fprintf(w, "FAIL proxy %s: %v\n", u.Host, err)
		failed = true
	} else {
		fmt.Fprintf(w, "ok proxy %s answers and accepts the agent's credentials\n", u.Host)
	}
	if *isolated {
		switch err := directDial(); {
		case err == nil:
			fmt.Fprintln(w, "FAIL direct connections: a connection to a public address got through without the proxy")
			failed = true
		case blocked(err):
			fmt.Fprintf(w, "ok direct connections are blocked (%v)\n", errText(err))
		default:
			fmt.Fprintf(w, "unsure direct connections: %v (no network at all, or a firewall?)\n", errText(err))
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := net.DefaultResolver.LookupHost(ctx, "example.com")
		cancel()
		if err == nil {
			fmt.Fprintln(w, "FAIL DNS: names resolve without the proxy, so lookups can carry data out")
			failed = true
		} else {
			fmt.Fprintln(w, "ok DNS lookups are blocked (the proxy resolves names)")
		}
	}
	if failed {
		return 1
	}
	return 0
}

// askProxy sends a CONNECT for CheckHost and expects the proxy's own
// answer.
func askProxy(u *url.URL) error {
	c, err := net.DialTimeout("tcp", u.Host, 5*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: CheckHost + ":443"},
		Host: CheckHost + ":443", Header: http.Header{}}
	if u.User != nil {
		pass, _ := u.User.Password()
		req.SetBasicAuth(u.User.Username(), pass)
		req.Header.Set("Proxy-Authorization", req.Header.Get("Authorization"))
		req.Header.Del("Authorization")
	}
	if err := req.Write(c); err != nil {
		return err
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	switch resp.Header.Get(RefusedHeader) {
	case "auth":
		return errors.New("the proxy refused the agent's credentials")
	case "":
		return fmt.Errorf("something other than the egress proxy answered (%s)", resp.Status)
	}
	return nil
}

// directDial tries a public documentation address (TEST-NET-1), which a
// confined command must not even get a route to.
func directDial() error {
	c, err := net.DialTimeout("tcp", "192.0.2.1:443", 3*time.Second)
	if err == nil {
		_ = c.Close()
	}
	return err
}

// blocked reports errors that mean the system refused the connection
// outright: no network (a namespace with only loopback), or not permitted
// (a sandbox profile).
func blocked(err error) bool {
	return errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES)
}

func errText(err error) string {
	var se *os.SyscallError
	if errors.As(err, &se) {
		return se.Err.Error()
	}
	return err.Error()
}

// runFetch prints "status N refused=VALUE" and the first line of the body.
func runFetch(args []string, w io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "habakkuk egress: fetch needs a URL")
		return 125
	}
	tr := &http.Transport{Proxy: func(r *http.Request) (*url.URL, error) {
		v := os.Getenv("HTTPS_PROXY")
		if r.URL.Scheme == "http" {
			v = os.Getenv("HTTP_PROXY")
		}
		if v == "" {
			return nil, nil
		}
		return url.Parse(v)
	}}
	c := &http.Client{Transport: tr, Timeout: 30 * time.Second}
	resp, err := c.Get(args[0])
	if err != nil {
		fmt.Fprintf(w, "error %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	line, _, _ := strings.Cut(string(body), "\n")
	fmt.Fprintf(w, "status %d refused=%s\n%s\n", resp.StatusCode, resp.Header.Get(RefusedHeader), line)
	return 0
}
