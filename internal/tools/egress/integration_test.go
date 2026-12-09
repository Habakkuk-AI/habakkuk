package egress

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/tools"
	"github.com/habakkuk-ai/habakkuk/internal/tools/sandbox"
)

// The test binary stands in for habakkuk: the jail, the relay and the
// check run as it.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == HelperArg {
		os.Exit(Main(os.Args[2:]))
	}
	os.Exit(m.Run())
}

// upstream is a server on this machine's loopback that the tests allow
// through the proxy as "upstream.test" (with private: true, since it is on
// loopback).
func upstream(t *testing.T) (port string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "hello from upstream\n")
	}))
	t.Cleanup(srv.Close)
	_, port, _ = net.SplitHostPort(srv.Listener.Addr().String())
	return port
}

func testGuard(t *testing.T, mode, sb string, seen *refusals) *Guard {
	t.Helper()
	// A short folder: Unix socket paths are limited to about 100 bytes.
	dir, err := os.MkdirTemp("", "hkeg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	rules, _ := ParseRules([]string{"upstream.test"})
	g := &Guard{Agent: "itest", Policy: Policy{Rules: rules, Private: true}, Mode: mode, Sandbox: sb,
		Dir: dir + "/a", Self: self, Hide: DefaultHidden(), OnRefuse: seen.add,
		Lookup: fakeDNS(map[string][]string{"upstream.test": {"127.0.0.1"}})}
	t.Cleanup(g.Close)
	return g
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// script asks for the allowed upstream, then a host not on the list, then
// runs the check.
func script(bin, port string, isolated bool) string {
	check := bin + " " + HelperArg + " check"
	if isolated {
		check += " -isolated"
	}
	return bin + " " + HelperArg + " fetch http://upstream.test:" + port + "/; " +
		bin + " " + HelperArg + " fetch http://denied.test/; " + check
}

func expectConfined(t *testing.T, out string, isolated bool, seen *refusals) {
	t.Helper()
	t.Logf("command output:\n%s", out)
	want := []string{"status 200 refused=\nhello from upstream", "status 403 refused=refused", "ok proxy"}
	if isolated {
		want = append(want, "ok direct connections are blocked", "ok DNS lookups are blocked")
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, "FAIL") {
		t.Errorf("the check failed:\n%s", out)
	}
	got := seen.all()
	found := false
	for _, r := range got {
		if r.Host == "denied.test" && r.Session == "s_int" && r.Agent == "itest" {
			found = true
		}
	}
	if !found {
		t.Errorf("the refusal was not reported with its session: %+v", got)
	}
}

// TestEnforcedLocal runs a real command under the enforcing mechanism of
// this OS: a network namespace on Linux, a sandbox profile on macOS.
func TestEnforcedLocal(t *testing.T) {
	var seen refusals
	g := testGuard(t, ModeEnforce, "none", &seen)
	m := g.LocalMechanism()
	if m == Unsupported {
		t.Skipf("nothing enforces egress for local commands on %s", runtime.GOOS)
	}
	if err := g.Available(m); err != nil {
		t.Skipf("the %s mechanism is not available on this machine: %v", m, err)
	}
	port := upstream(t)
	ctx := tools.WithSession(context.Background(), "s_int")
	out, code, err := tools.RunCommand(ctx, Local{Inner: tools.Local{}, Guard: g}, script(shq(g.Self), port, true), t.TempDir(), time.Minute)
	if err != nil || code != 0 {
		t.Fatalf("exit %d, %v:\n%s", code, err, out)
	}
	expectConfined(t, out, true, &seen)

	// The command's own uid is the real one, not root of the namespace.
	if runtime.GOOS == "linux" {
		out, _, _ := tools.RunCommand(ctx, Local{Inner: tools.Local{}, Guard: g}, "id -u", t.TempDir(), time.Minute)
		if strings.TrimSpace(strings.TrimSuffix(out, "\n")) != fmt.Sprint(os.Getuid()) {
			t.Errorf("uid inside the jail: %q, want %d", out, os.Getuid())
		}
	}
	// The doctor's check, as script schedules run.
	report, err := g.CheckLocal(context.Background())
	if err != nil || !strings.Contains(report, "ok direct connections are blocked") {
		t.Errorf("CheckLocal: %v\n%s", err, report)
	}
}

// TestProxyModeEverywhere: mode proxy only sets the variables, which works
// on every OS; a program that honours them is still refused.
func TestProxyModeEverywhere(t *testing.T) {
	var seen refusals
	g := testGuard(t, ModeProxy, "none", &seen)
	port := upstream(t)
	ctx := tools.WithSession(context.Background(), "s_int")
	for _, u := range []string{"http://upstream.test:" + port + "/", "http://denied.test/"} {
		cmd := exec.Command(g.Self, HelperArg, "fetch", u)
		if err := g.Wrap(ctx, cmd); err != nil {
			t.Fatal(err)
		}
		if cmd.Path != g.Self {
			t.Fatal("proxy mode must not wrap the program")
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if strings.Contains(u, "denied") != strings.Contains(string(out), "status 403 refused=refused") {
			t.Errorf("%s: %s", u, out)
		}
	}
	if len(seen.all()) != 1 {
		t.Errorf("refusals: %+v", seen.all())
	}
}

// TestUnavailableRefusesCommands: where enforce cannot be kept, the command
// does not run at all.
func TestUnavailableRefusesCommands(t *testing.T) {
	g := testGuard(t, ModeEnforce, "none", &refusals{})
	g.Self = "/nonexistent/habakkuk"
	m := g.LocalMechanism()
	if m == Seatbelt {
		t.Skip("the macOS profile does not depend on the binary's path")
	}
	_, _, err := Local{Inner: tools.Local{}, Guard: g}.Command(context.Background(), "echo hi", t.TempDir(), false)
	if err == nil || !strings.Contains(err.Error(), "The command did not run") {
		t.Fatalf("got %v", err)
	}
}

// TestDockerEnforced runs a command in a docker sandbox with no network
// but the relay. It needs Docker and a Linux build of this test binary for
// the engine (this one on Linux; elsewhere set HABAKKUK_TEST_RELAY to a
// Linux habakkuk binary).
func TestDockerEnforced(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a container")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is not installed")
	}
	vctx, vcancel := context.WithTimeout(context.Background(), 20*time.Second)
	err := exec.CommandContext(vctx, "docker", "version").Run()
	vcancel()
	if err != nil {
		t.Skipf("the Docker engine is not answering: %v", err)
	}
	relay := os.Getenv("HABAKKUK_TEST_RELAY")
	if relay == "" {
		if runtime.GOOS != "linux" {
			t.Skip("needs a Linux relay binary: set HABAKKUK_TEST_RELAY")
		}
		relay, _ = os.Executable()
	}
	image := os.Getenv("HABAKKUK_TEST_IMAGE")
	if image == "" {
		image = sandbox.DefaultImage
	}
	var seen refusals
	g := testGuard(t, ModeEnforce, "docker", &seen)
	ws, err := os.MkdirTemp("", "hkws")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(ws) })
	d := &sandbox.Docker{Agent: fmt.Sprintf("egress-test-%d", time.Now().UnixNano()), Workspace: ws, Image: image,
		Network: true, User: fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		Egress: &sandbox.DockerEgress{Relay: relay, Port: RelayPort, Isolate: true, Env: g.DockerEnv, Serve: g.ServeDocker}}
	t.Cleanup(func() { d.Close(); _ = d.Remove(context.Background()) })
	port := upstream(t)
	ctx := tools.WithSession(context.Background(), "s_int")
	out, code, err := tools.RunCommand(ctx, d, script(sandbox.EgressRelayPath, port, true), ws, 5*time.Minute)
	if err != nil && strings.Contains(err.Error(), "pull") {
		t.Skipf("cannot get the image: %v", err)
	}
	if err != nil || code != 0 {
		t.Fatalf("exit %d, %v:\n%s", code, err, out)
	}
	expectConfined(t, out, true, &seen)
}
