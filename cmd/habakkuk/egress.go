package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/habakkuk-ai/habakkuk/internal/app"
	"github.com/habakkuk-ai/habakkuk/internal/tools/egress"
)

// egressDoctor checks each agent's egress limit: how it is kept on this
// machine, and, from inside a command's confinement, that the proxy
// answers and (when enforced) that nothing else gets out. It returns the
// number of problems.
func egressDoctor(ctx context.Context, a *app.App, w io.Writer) int {
	problems := 0
	for _, name := range a.EgressAgents() {
		g := a.EgressGuard(name)
		m := g.Mechanism()
		fmt.Fprintf(w, "egress %s (mode %s): %s\n", name, g.Mode, m.Describe())
		if m == egress.Unsupported {
			problems++
			continue
		}
		if err := g.Available(m); err != nil {
			fmt.Fprintf(w, "  FAIL %v\n", err)
			problems++
			continue
		}
		report, err := a.CheckEgress(ctx, name)
		for _, line := range strings.Split(report, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				fmt.Fprintln(w, "  "+line)
				if strings.HasPrefix(line, "FAIL") {
					problems++
				}
			}
		}
		if err != nil && !strings.Contains(report, "FAIL") {
			fmt.Fprintf(w, "  FAIL the check did not run: %v\n", err)
			problems++
		}
		if !m.Enforced() {
			fmt.Fprintln(w, "  note: advisory only; set egress.mode: enforce to keep every program to the allowlist")
		}
		if lm := g.LocalMechanism(); lm != m && a.Cfg.Agents[name].Sandbox == "docker" {
			line := "  script schedules run on this machine: " + lm.Describe()
			if err := g.Available(lm); err != nil {
				line += " (not available here, so scripts with egress are refused)"
			}
			fmt.Fprintln(w, line)
		}
	}
	return problems
}
