package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/tools"
	"github.com/habakkuk-ai/habakkuk/internal/tools/egress"
	"github.com/habakkuk-ai/habakkuk/internal/tools/sandbox"
)

// EgressAgents lists the agents whose commands have an egress limit.
func (a *App) EgressAgents() []string {
	if a.Work == nil {
		return nil
	}
	var out []string
	for _, name := range a.Cfg.AgentNames() {
		if a.Work.Egress[name] != nil {
			out = append(out, name)
		}
	}
	return out
}

// EgressGuard is an agent's egress guard, or nil.
func (a *App) EgressGuard(name string) *egress.Guard {
	if a.Work == nil {
		return nil
	}
	return a.Work.Egress[name]
}

// CheckEgress runs the egress check inside an agent's command confinement:
// is the mechanism available, does the proxy answer through it with the
// agent's credentials, and (when enforced) are direct connections and DNS
// blocked. It returns the check's report, one finding per line.
func (a *App) CheckEgress(ctx context.Context, name string) (string, error) {
	g := a.EgressGuard(name)
	if g == nil {
		return "", fmt.Errorf("agent %s has no egress limit", name)
	}
	m := g.Mechanism()
	if m != egress.DockerIsolate && m != egress.DockerProxy {
		return g.CheckLocal(ctx)
	}
	script := sandbox.EgressRelayPath + " " + egress.HelperArg + " check"
	if m.Enforced() {
		script += " -isolated"
	}
	b := a.Work.Backends[name]
	if b == nil {
		return "", errors.New("the agent has no docker backend")
	}
	out, code, err := tools.RunCommand(tools.WithSession(ctx, ""), b, script, a.Cfg.WorkspaceDir(name), 5*time.Minute)
	out = strings.TrimSpace(out)
	if err == nil && code != 0 {
		err = fmt.Errorf("exit code %d", code)
	}
	return out, err
}
