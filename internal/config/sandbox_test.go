package config

import (
	"strings"
	"testing"
)

func agentConfig(extra string) string {
	return `version: 1
providers:
  anthropic:
    type: anthropic
    keys_env: [K]
agents:
  habakkuk:
    model: anthropic/m
` + extra
}

func TestSandboxDefaults(t *testing.T) {
	cfg, err := Parse([]byte(agentConfig("")))
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.Agents["habakkuk"]
	if a.Sandbox != "none" || a.Docker != nil || a.SSH != nil || !*a.Checkpoints || a.CheckpointMaxMB != 200 {
		t.Fatalf("defaults: %+v", a)
	}
	cfg, err = Parse([]byte(agentConfig("    sandbox: docker\n")))
	if err != nil {
		t.Fatal(err)
	}
	if d := cfg.Agents["habakkuk"].Docker; d == nil || d.Image != "debian:stable-slim" || !*d.Network {
		t.Fatalf("docker defaults: %+v", d)
	}
}

func TestSandboxSettings(t *testing.T) {
	cfg, err := Parse([]byte(agentConfig(`    sandbox: docker
    docker:
      image: golang:1.27
      network: false
      cpus: "1.5"
      memory: 2g
      user: image
    checkpoints: false
    checkpoint_max_mb: 50
`)))
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.Agents["habakkuk"]
	if d := a.Docker; d.Image != "golang:1.27" || *d.Network || d.CPUs != "1.5" || d.Memory != "2g" || d.User != "image" {
		t.Fatalf("docker: %+v", d)
	}
	if *a.Checkpoints || a.CheckpointMaxMB != 50 {
		t.Fatalf("checkpoints: %v %d", *a.Checkpoints, a.CheckpointMaxMB)
	}
	cfg, err = Parse([]byte(agentConfig(`    sandbox: ssh
    ssh:
      host: build.example
      port: 2222
      user: ci
      key_env: BUILD_KEY
      workdir: /srv/habakkuk
`)))
	if err != nil {
		t.Fatal(err)
	}
	if s := cfg.Agents["habakkuk"].SSH; s.Host != "build.example" || s.Port != 2222 || s.KeyEnv != "BUILD_KEY" || s.Workdir != "/srv/habakkuk" {
		t.Fatalf("ssh: %+v", s)
	}
}

func TestSandboxValidation(t *testing.T) {
	cases := map[string]string{
		"    sandbox: vm\n":  `sandbox "vm" must be none, docker or ssh`,
		"    sandbox: ssh\n": "needs an ssh section",
		"    sandbox: ssh\n    ssh:\n      workdir: /w\n":               "ssh host is required",
		"    sandbox: ssh\n    ssh:\n      host: h\n      workdir: w\n": "workdir must be an absolute path",
		"    docker:\n      image: x\n":                                 "docker settings need sandbox: docker",
		"    ssh:\n      host: h\n      workdir: /w\n":                  "ssh settings need sandbox: ssh",
		"    sandbox: docker\n    docker:\n      memory: lots\n":        "not a size",
		"    sandbox: docker\n    docker:\n      cpus: two\n":           "not a number",
		"    checkpoint_max_mb: -1\n":                                   "must not be negative",
		"    sandbox: docker\n    docker:\n      imag: x\n":             "imag",
	}
	for extra, want := range cases {
		_, err := Parse([]byte(agentConfig(extra)))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", extra, err, want)
		}
	}
}

func TestEgressConfig(t *testing.T) {
	cfg, err := Parse([]byte(agentConfig(`    egress:
      allow: [api.github.com, "*.npmjs.org", "pypi.org:443"]
  builder:
    model: anthropic/m
    sandbox: docker
  remote:
    model: anthropic/m
    sandbox: ssh
    ssh: {host: build.example.com, workdir: /srv}
  free:
    model: anthropic/m
    egress: {mode: "off"}
tools:
  egress: {allow: ["*"], mode: proxy}
`)))
	if err != nil {
		t.Fatal(err)
	}
	e := cfg.EgressOf("habakkuk")
	if e == nil || e.EffectiveMode() != "enforce" || len(e.Allow) != 3 || e.Private {
		t.Fatalf("agent egress: %+v", e)
	}
	if d := cfg.EgressOf("builder"); d == nil || d.EffectiveMode() != "proxy" || d.Allow[0] != "*" {
		t.Errorf("the install-wide default should apply to a docker agent: %+v", d)
	}
	if cfg.EgressOf("remote") != nil {
		t.Error("the default must not apply to an ssh sandbox")
	}
	if cfg.EgressOf("free") != nil {
		t.Error("mode off opts out of the default")
	}
	if cfg.EgressOf("nobody") != nil {
		t.Error("unknown agent")
	}
	plain, _ := Parse([]byte(agentConfig("")))
	if plain.EgressOf("habakkuk") != nil {
		t.Error("no egress setting must mean no limit")
	}
}

func TestEgressValidation(t *testing.T) {
	for _, c := range []struct{ extra, want string }{
		{"    egress: {allow: [\"https://api.github.com\"]}\n", "without a scheme or path"},
		{"    egress: {allow: [\"pypi.org:99999\"]}\n", "from 1 to 65535"},
		{"    egress: {allow: [\"a*.example.com\"]}\n", "wildcard"},
		{"    egress: {mode: strict}\n", `egress mode "strict" must be enforce, proxy or off`},
		{"    sandbox: ssh\n    ssh: {host: h, workdir: /w}\n    egress: {allow: [x.com]}\n", "egress applies only to sandbox none and docker"},
		{"    sandbox: docker\n    docker: {network: false}\n    egress: {allow: [x.com]}\n", "network: false already cuts the container off"},
		{"tools:\n  egress: {allow: [\"bad host\"]}\n", "tools: egress allow"},
	} {
		_, err := Parse([]byte(agentConfig(c.extra)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: got %v, want %q", c.extra, err, c.want)
		}
	}
	// An ssh agent may say mode: off, and network: false is fine without egress.
	for _, ok := range []string{
		"    sandbox: ssh\n    ssh: {host: h, workdir: /w}\n    egress: {mode: \"off\"}\n",
		"    sandbox: docker\n    docker: {network: false}\n",
		"    egress: {allow: []}\n",
	} {
		if _, err := Parse([]byte(agentConfig(ok))); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
}
