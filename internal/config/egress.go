package config

import (
	"fmt"

	"github.com/habakkuk-ai/habakkuk/internal/tools/egress"
)

// Egress limits where an agent's commands (exec, background processes and
// script schedules) may connect. Set on an agent, or as tools.egress for
// every agent whose commands run on this machine or in docker; an agent's
// own section replaces the default. Without either, commands connect
// anywhere, as before.
type Egress struct {
	// Allow lists the hosts commands may reach: "api.github.com",
	// "*.npmjs.org" (names under it), "pypi.org:443" (one port), "*" (any
	// public host). Empty allows nothing.
	Allow []string `yaml:"allow"`
	// Private lets commands reach loopback, private, link-local,
	// carrier-NAT and cloud metadata addresses. Off by default: they are
	// refused after DNS resolution, even for an allowed name.
	Private bool `yaml:"private"`
	// Mode is enforce (default: commands can reach only the proxy, or do
	// not run where that cannot be enforced), proxy (only the proxy
	// variables; advisory) or off (no limit; for an agent opting out of
	// tools.egress).
	Mode string `yaml:"mode"`
	// RelayBinary is a Linux build of habakkuk for the Docker engine's
	// architecture, run inside a docker sandbox as the relay to the proxy.
	// Default: this binary when Habakkuk runs on Linux.
	RelayBinary string `yaml:"relay_binary"`
}

// EffectiveMode is Mode with its default.
func (e *Egress) EffectiveMode() string {
	if e == nil {
		return egress.ModeOff
	}
	if e.Mode == "" {
		return egress.ModeEnforce
	}
	return e.Mode
}

// EgressOf is the egress limit for an agent's commands: its own egress
// section, or else tools.egress when its commands run here or in docker.
// Nil means no limit (none set, or mode off).
func (c *Config) EgressOf(name string) *Egress {
	a := c.Agents[name]
	if a == nil {
		return nil
	}
	e := a.Egress
	if e == nil && a.Sandbox != "ssh" {
		e = c.Tools.Egress
	}
	if e == nil || e.EffectiveMode() == egress.ModeOff {
		return nil
	}
	return e
}

func (e *Egress) validate(where string) []error {
	var errs []error
	switch e.Mode {
	case "", egress.ModeEnforce, egress.ModeProxy, egress.ModeOff:
	default:
		errs = append(errs, fmt.Errorf("%s: egress mode %q must be enforce, proxy or off", where, e.Mode))
	}
	if _, err := egress.ParseRules(e.Allow); err != nil {
		errs = append(errs, fmt.Errorf("%s: %w", where, err))
	}
	return errs
}

func validateEgress(name string, a *Agent) []error {
	e := a.Egress
	if e == nil {
		return nil
	}
	errs := e.validate("agent " + name)
	if e.EffectiveMode() == egress.ModeOff {
		return errs
	}
	switch {
	case a.Sandbox == "ssh":
		errs = append(errs, fmt.Errorf("agent %s: egress applies only to sandbox none and docker; an ssh sandbox's commands run on the remote host, where Habakkuk cannot limit them (set mode: off, or remove egress)", name))
	case a.Docker != nil && a.Docker.Network != nil && !*a.Docker.Network:
		errs = append(errs, fmt.Errorf("agent %s: docker network: false already cuts the container off; remove it to let egress allow the listed hosts, or remove egress", name))
	}
	return errs
}
