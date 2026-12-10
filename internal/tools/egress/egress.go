// Package egress limits where an agent's commands may connect. Each agent
// with an egress allowlist gets its own HTTP proxy, run inside Habakkuk,
// that connects only to the hosts on the list and refuses private,
// loopback, link-local, carrier-NAT and cloud metadata addresses after
// DNS resolution (unless the agent allows private addresses). How firmly
// commands are kept to that proxy depends on where they run:
//
//   - Linux, sandbox none: a user, network and mount namespace per command
//     (no root needed). The command's only network is loopback, where a
//     relay forwards to the proxy's Unix socket.
//   - macOS, sandbox none: a sandbox profile (sandbox-exec) that closes the
//     network except the proxy's loopback port.
//   - sandbox docker: a container with no network but the same relay.
//   - mode proxy, anywhere: only the proxy variables (HTTP_PROXY and the
//     rest). Advisory: a program that ignores them connects directly.
//
// The habakkuk binary runs the jail, the relay and the doctor's check
// itself, as hidden actions (Main).
package egress

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/core/platform"
	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

// HelperArg is the hidden first argument that makes the habakkuk binary
// run an egress helper action (Main) instead of a command.
const HelperArg = "__egress"

// Modes.
const (
	ModeEnforce = "enforce" // keep commands to the proxy, or refuse to run them
	ModeProxy   = "proxy"   // only set the proxy variables (advisory)
	ModeOff     = "off"     // no egress limit (an agent opting out of a default)
)

// Mechanism is how an agent's commands are kept to its proxy.
type Mechanism string

const (
	Namespace     Mechanism = "namespace"    // Linux user and network namespace
	Seatbelt      Mechanism = "seatbelt"     // macOS sandbox profile
	DockerIsolate Mechanism = "docker"       // container with no network but the relay
	DockerProxy   Mechanism = "docker-proxy" // container keeps its network; proxy variables
	ProxyOnly     Mechanism = "proxy"        // proxy variables only
	Unsupported   Mechanism = "unsupported"  // enforce asked for where nothing enforces
)

// Plan picks the mechanism for commands that run in sandbox (none or
// docker) with mode, on goos.
func Plan(sandbox, mode, goos string) Mechanism {
	switch {
	case sandbox == "docker" && mode == ModeProxy:
		return DockerProxy
	case sandbox == "docker":
		return DockerIsolate
	case mode == ModeProxy:
		return ProxyOnly
	case goos == "linux":
		return Namespace
	case goos == "darwin":
		return Seatbelt
	}
	return Unsupported
}

// Enforced reports whether the mechanism stops a program that ignores the
// proxy variables.
func (m Mechanism) Enforced() bool {
	return m == Namespace || m == Seatbelt || m == DockerIsolate
}

// Describe says in a few words what the mechanism does.
func (m Mechanism) Describe() string {
	switch m {
	case Namespace:
		return "enforced: each command gets its own Linux network namespace whose only way out is the proxy"
	case Seatbelt:
		return "enforced: each command runs under a macOS sandbox profile that allows only the proxy"
	case DockerIsolate:
		return "enforced: the container has no network; a relay inside it reaches the proxy"
	case DockerProxy:
		return "advisory: the container keeps its network and gets proxy variables; programs that ignore them connect directly"
	case ProxyOnly:
		return "advisory: commands get proxy variables; programs that ignore them connect directly"
	}
	return "unavailable: nothing here can enforce it, so commands are refused"
}

// Guard is one agent's egress: its proxy, the listeners commands reach it
// on, and how commands are kept to it. Several Habakkuk processes on one
// home share an agent's socket and token, so a command reaches whichever
// process is serving.
type Guard struct {
	Agent   string
	Policy  Policy
	Mode    string // enforce or proxy
	Sandbox string // none or docker
	// Dir holds the proxy's Unix socket and the agent's proxy token (see
	// SocketDir).
	Dir string
	// Self is this binary, which runs the Linux jail.
	Self string
	// Hide lists sockets and folders the Linux jail hides (DefaultHidden),
	// and Others the folders of other agents' guards, which the jail hides
	// and the macOS profile closes, so a command cannot borrow another
	// agent's token and allowlist.
	Hide, Others []string
	Log          *slog.Logger
	OnRefuse     func(Refusal)
	// Lookup replaces DNS for the proxy (tests).
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)

	mu       sync.Mutex
	proxy    *Proxy
	unixL    net.Listener
	unixFile os.FileInfo
	tcpL     net.Listener
	probes   map[Mechanism]probe
}

type probe struct {
	err  error
	when time.Time
}

// Mechanism is how the agent's own commands are confined.
func (g *Guard) Mechanism() Mechanism { return Plan(g.Sandbox, g.Mode, runtime.GOOS) }

// LocalMechanism is how commands that always run on this machine (script
// schedules) are confined.
func (g *Guard) LocalMechanism() Mechanism { return Plan("none", g.Mode, runtime.GOOS) }

// Socket is the proxy's Unix socket.
func (g *Guard) Socket() string { return filepath.Join(g.Dir, "proxy.sock") }

var unsafeName = regexp.MustCompile(`[^a-zA-Z0-9_.-]`)

// SocketDir is where an agent's proxy socket lives: in
// $HABAKKUK_HOME/egress/<agent>, or, when that path is too long for a Unix
// socket, a folder in the temp directory named after a hash of it.
func SocketDir(home, agent string) string {
	dir := filepath.Join(home, "egress", unsafeName.ReplaceAllString(agent, "_"))
	if len(dir) <= 90 {
		return dir
	}
	h := sha256.Sum256([]byte(dir))
	return filepath.Join(os.TempDir(), fmt.Sprintf("habakkuk-egress-%d", os.Getuid()), hex.EncodeToString(h[:6]))
}

// prepare makes the folder (private to this user) and loads or creates the
// agent's token, then builds the proxy. The caller holds g.mu.
func (g *Guard) prepare() error {
	if g.proxy != nil {
		return nil
	}
	if err := privateDir(g.Dir); err != nil {
		return err
	}
	token, err := loadToken(filepath.Join(g.Dir, "token"))
	if err != nil {
		return err
	}
	g.proxy = &Proxy{Agent: g.Agent, Policy: g.Policy, Token: token, Log: g.Log, OnRefuse: g.OnRefuse, Lookup: g.Lookup}
	return nil
}

// privateDir makes dir (and its parent) with mode 0700 and checks that
// both are real folders that belong to this user, tightening their mode if
// needed, so another local user cannot plant a socket or read the token.
func privateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	for _, d := range []string{filepath.Dir(dir), dir} {
		info, err := os.Lstat(d)
		if err != nil {
			return err
		}
		if !info.IsDir() || platform.FileOwner(info) != os.Getuid() {
			return fmt.Errorf("egress folder %s is not a folder of this user's", d)
		}
		if info.Mode().Perm()&0o077 != 0 {
			if err := os.Chmod(d, 0o700); err != nil {
				return fmt.Errorf("egress folder %s is not private: %w", d, err)
			}
		}
	}
	return nil
}

func loadToken(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) >= 32 {
		return strings.TrimSpace(string(b)), nil
	}
	buf := make([]byte, 24)
	_, _ = rand.Read(buf)
	tok := hex.EncodeToString(buf)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		// Another process wrote it a moment ago, or it is damaged.
		if b, rerr := os.ReadFile(path); rerr == nil && len(strings.TrimSpace(string(b))) >= 32 {
			return strings.TrimSpace(string(b)), nil
		}
		if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
			return "", err
		}
		return tok, nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.WriteString(tok + "\n"); err != nil {
		return "", err
	}
	return tok, nil
}

// ServeUnix makes sure someone answers on the agent's socket: this process,
// or another Habakkuk process on the same home. A socket file nobody
// answers on (a process that died) is replaced.
func (g *Guard) ServeUnix() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.prepare(); err != nil {
		return err
	}
	sock := g.Socket()
	if c, err := net.DialTimeout("unix", sock, 2*time.Second); err == nil {
		_ = c.Close()
		return nil
	}
	if g.unixL != nil {
		_ = g.unixL.Close()
		g.unixL = nil
	}
	_ = os.Remove(sock)
	l, err := net.Listen("unix", sock)
	if err != nil {
		return fmt.Errorf("egress proxy for agent %s: %w", g.Agent, err)
	}
	if ul, ok := l.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false) // another process may own the path by then
	}
	_ = os.Chmod(sock, 0o600)
	g.unixL = l
	g.unixFile, _ = os.Stat(sock)
	go func() { _ = g.proxy.Serve(l) }()
	return nil
}

// ServeTCP starts (once) a listener on a loopback port for this process's
// commands and returns the port.
func (g *Guard) ServeTCP() (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.prepare(); err != nil {
		return 0, err
	}
	if g.tcpL == nil {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return 0, fmt.Errorf("egress proxy for agent %s: %w", g.Agent, err)
		}
		g.tcpL = l
		go func() { _ = g.proxy.Serve(l) }()
	}
	return g.tcpL.Addr().(*net.TCPAddr).Port, nil
}

// Close stops this process's listeners. The socket file is removed only
// when it is still the one this process made.
func (g *Guard) Close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.unixL != nil {
		_ = g.unixL.Close()
		if now, err := os.Stat(g.Socket()); err == nil && g.unixFile != nil && os.SameFile(now, g.unixFile) {
			os.Remove(g.Socket())
		}
		g.unixL = nil
	}
	if g.tcpL != nil {
		_ = g.tcpL.Close()
		g.tcpL = nil
	}
	if g.proxy != nil {
		g.proxy.Close()
	}
}

// ProxyURL is the proxy address a command uses, with the session as user
// name (so a refusal can be shown in that session) and the agent's token as
// password.
func (g *Guard) ProxyURL(host string, port int, session string) string {
	g.mu.Lock()
	tok := ""
	if g.proxy != nil {
		tok = g.proxy.Token
	}
	g.mu.Unlock()
	if session == "" {
		session = "hk"
	}
	u := url.URL{Scheme: "http", User: url.UserPassword(session, tok), Host: net.JoinHostPort(host, strconv.Itoa(port))}
	return u.String()
}

// ProxyVars are the variables that point programs at the proxy. NO_PROXY
// is cleared so local names go through the proxy too, where the policy
// decides on them.
var ProxyVars = []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"}

// ProxyEnv is the environment entries for a proxy URL.
func ProxyEnv(proxyURL string) []string {
	out := make([]string, 0, len(ProxyVars)+3)
	for _, k := range ProxyVars {
		out = append(out, k+"="+proxyURL)
	}
	// Node.js reads the proxy variables only with this set (Node 24 on).
	return append(out, "NO_PROXY=", "no_proxy=", "NODE_USE_ENV_PROXY=1")
}

// DockerEnv returns the proxy variables for one command in the agent's
// docker sandbox, whose relay listens on 127.0.0.1:RelayPort inside the
// container.
func (g *Guard) DockerEnv(ctx context.Context) ([]string, error) {
	g.mu.Lock()
	err := g.prepare()
	g.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return ProxyEnv(g.ProxyURL("127.0.0.1", RelayPort, tools.SessionFrom(ctx))), nil
}

// ServeDocker is the host side of a docker sandbox's relay: each
// connection the relay carries goes to this process's proxy.
func (g *Guard) ServeDocker(r io.Reader, w io.Writer, ready func()) error {
	port, err := g.ServeTCP()
	if err != nil {
		return err
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	return ServeRelay(r, w, func() (net.Conn, error) { return net.DialTimeout("tcp", addr, 5*time.Second) }, ready)
}

// Wrap prepares cmd, a command built to run on this machine, to run under
// the agent's egress with the local mechanism. It fails, and the command
// must not run, when that mechanism is not available here.
func (g *Guard) Wrap(ctx context.Context, cmd *exec.Cmd) error {
	m := g.LocalMechanism()
	if err := g.Available(m); err != nil {
		return err
	}
	session := tools.SessionFrom(ctx)
	var env []string
	switch m {
	case Namespace:
		if err := g.ServeUnix(); err != nil {
			return err
		}
		env = ProxyEnv(g.ProxyURL("127.0.0.1", RelayPort, session))
		wrapJail(cmd, g.Self, g.Socket(), g.hidden(cmd.Dir))
	case Seatbelt, ProxyOnly:
		port, err := g.ServeTCP()
		if err != nil {
			return err
		}
		env = ProxyEnv(g.ProxyURL("127.0.0.1", port, session))
		if m == Seatbelt {
			var deny []string
			for _, o := range g.others() {
				if real, err := filepath.EvalSymlinks(o); err == nil {
					o = real // the profile compares real paths (/private/var, not /var)
				}
				deny = append(deny, o)
			}
			wrapSeatbelt(cmd, port, g.Policy.Private, deny)
		}
	default:
		return g.unavailable(m, nil)
	}
	base := cmd.Env
	if base == nil {
		base = os.Environ()
	}
	cmd.Env = append(dropVars(base), env...)
	return nil
}

// dropVars removes proxy settings the command would otherwise inherit.
func dropVars(env []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "NODE_USE_ENV_PROXY":
			continue
		}
		out = append(out, kv)
	}
	return out
}

// others is Others without this guard's own folder.
func (g *Guard) others() []string {
	var out []string
	for _, o := range g.Others {
		if filepath.Clean(o) != filepath.Clean(g.Dir) {
			out = append(out, o)
		}
	}
	return out
}

// hidden is the jail's hide list without any folder that holds the proxy
// socket or the command's working folder.
func (g *Guard) hidden(dir string) []string {
	var out []string
	for _, h := range append(append([]string{}, g.Hide...), g.others()...) {
		h = filepath.Clean(h)
		if within(g.Dir, h) || dir != "" && within(dir, h) {
			continue
		}
		out = append(out, h)
	}
	return out
}

// within reports whether p is root or inside it.
func within(p, root string) bool {
	rel, err := filepath.Rel(root, filepath.Clean(p))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// DefaultHidden are the sockets and folders the Linux jail hides: local
// services that could make connections for a command (container engines,
// D-Bus and systemd, which can start a program outside the namespace, the
// name service cache, the user's runtime folder, tmux and X11), plus
// extra.
func DefaultHidden(extra ...string) []string {
	uid := strconv.Itoa(os.Getuid())
	out := []string{"/run/docker.sock", "/var/run/docker.sock", "/run/podman", "/run/containerd",
		"/run/dbus", "/var/run/dbus", "/run/systemd", "/run/nscd", "/var/run/nscd",
		"/run/user/" + uid, "/tmp/tmux-" + uid, "/tmp/.X11-unix"}
	if x := os.Getenv("XDG_RUNTIME_DIR"); x != "" {
		out = append(out, x)
	}
	if h, err := os.UserHomeDir(); err == nil {
		out = append(out, filepath.Join(h, ".docker", "run"))
	}
	return append(out, extra...)
}

// Available reports whether mechanism m works here. The answer is kept: a
// success for good, a failure for a minute.
func (g *Guard) Available(m Mechanism) error {
	g.mu.Lock()
	if p, ok := g.probes[m]; ok && (p.err == nil || time.Since(p.when) < time.Minute) {
		g.mu.Unlock()
		return p.err
	}
	g.mu.Unlock()
	var err error
	switch m {
	case Namespace:
		err = probeJail(g.Self, g.hidden(""))
	case Seatbelt:
		err = probeSeatbelt()
	case ProxyOnly, DockerIsolate, DockerProxy:
	default:
		err = g.unavailable(m, nil)
	}
	if err != nil && m != Unsupported {
		err = g.unavailable(m, err)
	}
	g.mu.Lock()
	if g.probes == nil {
		g.probes = map[Mechanism]probe{}
	}
	g.probes[m] = probe{err: err, when: time.Now()}
	g.mu.Unlock()
	return err
}

// ErrUnavailable is returned for a command whose egress cannot be enforced
// here.
var ErrUnavailable = errors.New("egress cannot be enforced here")

func (g *Guard) unavailable(m Mechanism, why error) error {
	switch m {
	case Namespace:
		return fmt.Errorf("%w: agent %s has egress mode enforce, which on Linux runs each command in its own user and network namespace, and that failed (%v). Allow unprivileged user namespaces (see Outbound limits in the Files and shell docs), use sandbox: docker, or set egress.mode: proxy (advisory). The command did not run", ErrUnavailable, g.Agent, why)
	case Seatbelt:
		return fmt.Errorf("%w: agent %s has egress mode enforce, which on macOS runs each command under sandbox-exec, and that failed (%v). Use sandbox: docker, or set egress.mode: proxy (advisory). The command did not run", ErrUnavailable, g.Agent, why)
	}
	return fmt.Errorf("%w: agent %s has egress mode enforce, and on %s nothing can keep a local command to the proxy. Use sandbox: docker, or set egress.mode: proxy (advisory). The command did not run", ErrUnavailable, g.Agent, runtime.GOOS)
}

func probeSeatbelt() error {
	if runtime.GOOS != "darwin" {
		return errors.New("sandbox-exec exists only on macOS")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, sandboxExec, "-p", SeatbeltProfile(1, false), "/usr/bin/true").CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func probeJail(self string, hide []string) error {
	if !jailSupported {
		return errors.New("network namespaces exist only on Linux")
	}
	if self == "" {
		return errors.New("the habakkuk binary's path is unknown")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, HelperArg, "noop")
	wrapJail(cmd, self, "", hide)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "habakkuk egress: "))
		if msg == "" {
			msg = err.Error()
		}
		return errors.New(msg)
	}
	return nil
}

// Local runs an agent's commands on this machine under its egress guard.
type Local struct {
	Inner tools.Backend
	Guard *Guard
}

func (l Local) Remote() bool { return false }
func (l Local) Describe() string {
	return l.Inner.Describe() + " (outbound connections limited to the egress allowlist)"
}

func (l Local) Command(ctx context.Context, script, dir string, stdin bool) (*exec.Cmd, func(), error) {
	cmd, kill, err := l.Inner.Command(ctx, script, dir, stdin)
	if err != nil {
		return nil, nil, err
	}
	if err := l.Guard.Wrap(ctx, cmd); err != nil {
		return nil, nil, err
	}
	return cmd, kill, nil
}

// CheckLocal runs the check action under the local mechanism, the way a
// script schedule or (with sandbox none) any command of the agent runs,
// and returns its report. Under an enforcing mechanism it also confirms
// that direct connections and DNS fail.
func (g *Guard) CheckLocal(ctx context.Context) (string, error) {
	if g.Self == "" {
		return "", errors.New("the habakkuk binary's path is unknown")
	}
	m := g.LocalMechanism()
	args := []string{HelperArg, "check"}
	if m.Enforced() {
		args = append(args, "-isolated")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, g.Self, args...)
	if err := g.Wrap(tools.WithSession(ctx, ""), cmd); err != nil {
		return "", err
	}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}
