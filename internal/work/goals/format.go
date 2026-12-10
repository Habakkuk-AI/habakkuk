package goals

import (
	"context"
	"fmt"
	"strings"
)

// FormatList renders goals one per line: id, agent, status and health,
// title, and the due date and next check-in. withAgent adds the agent.
func FormatList(ctx context.Context, st *Store, list []Goal, withAgent bool) string {
	var b strings.Builder
	for _, g := range list {
		fmt.Fprintf(&b, "%s  ", g.ID)
		if withAgent {
			fmt.Fprintf(&b, "%-10s ", g.Agent)
		}
		state := string(g.Status)
		if g.Status.Open() && g.Health != "" {
			state += ", " + strings.ReplaceAll(g.Health, "_", " ")
		}
		fmt.Fprintf(&b, "%-20s %s", state, oneLine(g.Title, 70))
		var tail []string
		if g.Target != nil && g.Current != nil {
			tail = append(tail, amount(*g.Current, g.Unit)+" of "+amount(*g.Target, g.Unit))
		}
		if !g.Due.IsZero() {
			tail = append(tail, "due "+g.Due.In(st.loc).Format("Jan 2"))
		}
		if next := st.NextCheckin(ctx, &g); !next.IsZero() {
			tail = append(tail, "next check-in "+next.In(st.loc).Format("Mon Jan 2 15:04"))
		}
		if g.ConfigKey != "" {
			tail = append(tail, "config "+g.Agent+"/"+g.ConfigKey)
		}
		if len(tail) > 0 {
			fmt.Fprintf(&b, "  (%s)", strings.Join(tail, "; "))
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

// FormatGoal renders one goal in full: fields, recent check-ins, linked
// work and history.
func FormatGoal(ctx context.Context, st *Store, g *Goal, target string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s\n", g.ID, g.Title)
	fmt.Fprintf(&b, "agent %s, %s", g.Agent, g.Status)
	if g.Health != "" {
		fmt.Fprintf(&b, ", %s", strings.ReplaceAll(g.Health, "_", " "))
	}
	if g.Tainted {
		b.WriteString(", tainted (made by a turn that read outside content)")
	}
	b.WriteString("\n")
	if g.ConfigKey != "" {
		fmt.Fprintf(&b, "set in config.yaml as agents.%s.goals.%s\n", g.Agent, g.ConfigKey)
	} else {
		fmt.Fprintf(&b, "made from %s by %s\n", g.Source, g.CreatedBy)
	}
	line := func(k, v string) {
		if v != "" {
			fmt.Fprintf(&b, "%-10s %s\n", k+":", v)
		}
	}
	line("detail", g.Detail)
	line("measure", g.Measure)
	if g.Target != nil {
		line("target", amount(*g.Target, g.Unit))
	}
	if g.Baseline != nil {
		line("baseline", amount(*g.Baseline, g.Unit))
	}
	if g.Current != nil {
		line("current", amount(*g.Current, g.Unit))
	}
	if !g.Due.IsZero() {
		line("due", g.Due.In(st.loc).Format("Mon 2006-01-02")+" ("+left(g.Due, st.now())+")")
		line("pace", progress(g, st.now()))
	}
	next := ""
	if n := st.NextCheckin(ctx, g); !n.IsZero() {
		next = ", next " + n.In(st.loc).Format("Mon Jan 2 15:04")
	}
	line("check-ins", g.Checkin+next)
	if target == "" {
		target = "nowhere: no report_to and no home chat"
	}
	line("reports", target+" ("+g.Report+")")
	line("ask", g.Ask)
	line("parent", g.Parent)
	if list, err := st.Checkins(ctx, g.ID, 5); err == nil && len(list) > 0 {
		b.WriteString("\nCheck-ins (newest first)\n")
		for _, c := range list {
			fmt.Fprintf(&b, "  %d  %s  %s", c.N, c.At.In(st.loc).Format("Jan 2 15:04"), c.Outcome)
			if c.Health != "" {
				fmt.Fprintf(&b, ", %s", strings.ReplaceAll(c.Health, "_", " "))
			}
			if c.Value != nil {
				fmt.Fprintf(&b, ", %s", amount(*c.Value, g.Unit))
			}
			if c.Summary != "" {
				fmt.Fprintf(&b, ": %s", oneLine(c.Summary, 160))
			} else if c.Reason != "" {
				fmt.Fprintf(&b, ": %s", oneLine(c.Reason, 160))
			}
			b.WriteString("\n")
			if c.Question != "" {
				fmt.Fprintf(&b, "     asked %s: %s\n", c.Ask, oneLine(c.Question, 160))
			}
		}
	}
	if links, err := st.Links(ctx, g.ID, ""); err == nil && len(links) > 0 {
		counts := map[string]int{}
		var cards []string
		for _, l := range links {
			counts[l.Kind]++
			if l.Kind == "card" {
				cards = append(cards, l.Ref)
			}
		}
		fmt.Fprintf(&b, "\nLinked: %d sessions", counts["session"])
		if len(cards) > 0 {
			fmt.Fprintf(&b, ", cards %s", strings.Join(cards, ", "))
		}
		b.WriteString("\n")
	}
	if evs, err := st.Events(ctx, g.ID, 6); err == nil && len(evs) > 0 {
		b.WriteString("\nHistory\n")
		for _, e := range evs {
			fmt.Fprintf(&b, "  %s  %s %s: %s\n", e.At.In(st.loc).Format("Jan 2 15:04"), e.Actor, e.Kind, oneLine(e.Detail, 140))
		}
	}
	return strings.TrimSpace(b.String())
}
