package egress

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestParseRule(t *testing.T) {
	for _, c := range []struct {
		in   string
		want Rule
	}{
		{"api.github.com", Rule{Host: "api.github.com"}},
		{"API.GitHub.com.", Rule{Host: "api.github.com"}},
		{"*.npmjs.org", Rule{Host: "npmjs.org", Wildcard: true}},
		{"pypi.org:443", Rule{Host: "pypi.org", Port: 443}},
		{"*.example.com:8443", Rule{Host: "example.com", Wildcard: true, Port: 8443}},
		{"*", Rule{Any: true}},
		{"*:443", Rule{Any: true, Port: 443}},
		{"203.0.113.7", Rule{Host: "203.0.113.7"}},
		{"203.0.113.7:22", Rule{Host: "203.0.113.7", Port: 22}},
		{"2001:db8::1", Rule{Host: "2001:db8::1"}},
		{"[2001:db8::1]", Rule{Host: "2001:db8::1"}},
		{"[2001:db8::1]:443", Rule{Host: "2001:db8::1", Port: 443}},
		{"::ffff:203.0.113.7", Rule{Host: "203.0.113.7"}},
		{"my_host.internal", Rule{Host: "my_host.internal"}},
	} {
		got, err := ParseRule(c.in)
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("%q: got %+v, want %+v", c.in, got, c.want)
		}
	}
	for _, bad := range []string{"", " ", "https://api.github.com", "api.github.com/path", "pypi.org:0", "pypi.org:70000",
		"pypi.org:https", "a*.example.com", "*example.com", "*.*.example.com", "*.10.0.0.1", "exa mple.com",
		"user@host", "a..b", "[2001:db8::1", "fe80::1%eth0", "ex!ample.com"} {
		if _, err := ParseRule(bad); err == nil {
			t.Errorf("%q: accepted", bad)
		}
	}
	if _, err := ParseRules([]string{"ok.com", "bad/path", "also bad"}); err == nil || !strings.Contains(err.Error(), "bad/path") || !strings.Contains(err.Error(), "also bad") {
		t.Errorf("ParseRules should name every bad entry: %v", err)
	}
}

func TestPolicyAllowed(t *testing.T) {
	rules, err := ParseRules([]string{"api.github.com", "*.npmjs.org", "pypi.org:443", "203.0.113.7", "[2001:db8::1]:443"})
	if err != nil {
		t.Fatal(err)
	}
	p := Policy{Rules: rules}
	for _, c := range []struct {
		host string
		port int
		want bool
	}{
		{"api.github.com", 443, true},
		{"api.github.com", 22, true}, // no port: any port
		{"API.GITHUB.COM.", 443, true},
		{"github.com", 443, false},
		{"evil-api.github.com", 443, false},
		{"api.github.com.evil.com", 443, false},
		{"registry.npmjs.org", 443, true},
		{"a.b.npmjs.org", 80, true},
		{"npmjs.org", 443, false}, // a wildcard is for names under the domain
		{"evilnpmjs.org", 443, false},
		{"pypi.org", 443, true},
		{"pypi.org", 80, false},
		{"files.pypi.org", 443, false},
		{"203.0.113.7", 8080, true},
		{"[::ffff:203.0.113.7]", 8080, true},
		{"203.0.113.8", 8080, false},
		{"[2001:db8::1]", 443, true},
		{"2001:db8::1", 80, false},
	} {
		if got := p.Allowed(c.host, c.port); got != c.want {
			t.Errorf("%s:%d: got %v, want %v", c.host, c.port, got, c.want)
		}
	}
	any, _ := ParseRules([]string{"*:443"})
	if !(Policy{Rules: any}).Allowed("anything.example", 443) || (Policy{Rules: any}).Allowed("anything.example", 80) {
		t.Error("*:443")
	}
	if (Policy{}).Allowed("example.com", 443) {
		t.Error("an empty list allows nothing")
	}
	if got := p.Describe(); got != "api.github.com, *.npmjs.org, pypi.org:443, 203.0.113.7, [2001:db8::1]:443" {
		t.Errorf("Describe: %s", got)
	}
}

func TestPlan(t *testing.T) {
	for _, c := range []struct {
		sandbox, mode, goos string
		want                Mechanism
		enforced            bool
	}{
		{"none", ModeEnforce, "linux", Namespace, true},
		{"none", ModeEnforce, "darwin", Seatbelt, true},
		{"none", ModeEnforce, "windows", Unsupported, false},
		{"none", ModeProxy, "linux", ProxyOnly, false},
		{"none", ModeProxy, "windows", ProxyOnly, false},
		{"docker", ModeEnforce, "darwin", DockerIsolate, true},
		{"docker", ModeEnforce, "windows", DockerIsolate, true},
		{"docker", ModeProxy, "linux", DockerProxy, false},
	} {
		got := Plan(c.sandbox, c.mode, c.goos)
		if got != c.want || got.Enforced() != c.enforced {
			t.Errorf("%s/%s/%s: got %s (enforced %v)", c.sandbox, c.mode, c.goos, got, got.Enforced())
		}
		if d := got.Describe(); strings.HasPrefix(d, "enforced") != c.enforced {
			t.Errorf("%s: description %q", got, d)
		}
	}
}

func TestSeatbeltProfile(t *testing.T) {
	p := SeatbeltProfile(4321, false, `/tmp/other "agent"`)
	for _, want := range []string{"(deny network*)", `(remote ip "localhost:4321")`, `(local ip "localhost:*")`,
		`(deny file-read* file-write* (subpath "/tmp/other \"agent\""))`} {
		if !strings.Contains(p, want) {
			t.Errorf("profile lacks %s:\n%s", want, p)
		}
	}
	if strings.Contains(p, `(remote ip "localhost:*")`) {
		t.Error("loopback is open without private")
	}
	if !strings.Contains(SeatbeltProfile(1, true), `(remote ip "localhost:*")`) {
		t.Error("private should open loopback")
	}
}

func TestProxyEnvAndHidden(t *testing.T) {
	env := strings.Join(ProxyEnv("http://u:p@127.0.0.1:1"), "\n")
	for _, k := range []string{"HTTP_PROXY=", "HTTPS_PROXY=", "ALL_PROXY=", "http_proxy=", "https_proxy=", "all_proxy=", "NO_PROXY=\n"} {
		if !strings.Contains(env+"\n", k) {
			t.Errorf("missing %s", k)
		}
	}
	got := dropVars([]string{"PATH=/bin", "https_proxy=x", "No_Proxy=y", "HOME=/h"})
	if strings.Join(got, ",") != "PATH=/bin,HOME=/h" {
		t.Errorf("dropVars: %v", got)
	}
	p := filepath.FromSlash // the jail is Linux only, but the list logic is the same everywhere
	g := &Guard{Dir: p("/run/user/1/egress/a"), Hide: []string{p("/run/user/1"), p("/run/dbus"), p("/srv/work"), p("/tmp/x")},
		Others: []string{p("/run/user/1/egress/a"), p("/h/egress/b")}}
	h := strings.Join(g.hidden(p("/srv/work/project")), ",")
	if h != strings.Join([]string{p("/run/dbus"), p("/tmp/x"), p("/h/egress/b")}, ",") {
		t.Errorf("hidden should skip folders holding the socket or the workdir, and the agent's own folder: %s", h)
	}
}
