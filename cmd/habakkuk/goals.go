package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/habakkuk-ai/habakkuk/internal/app"
	"github.com/habakkuk-ai/habakkuk/internal/config"
	"github.com/habakkuk-ai/habakkuk/internal/work/goals"
)

// goalsCmd shows and changes agents' goals. Check-ins run in `hk serve`;
// a goal added or resumed here gets its first check-in there within a
// minute.
func goalsCmd(ctx context.Context, home string, args []string, w io.Writer) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	a, closeApp, err := open(ctx, home)
	if err != nil {
		return err
	}
	defer closeApp()
	a.SyncGoals(ctx, a.Cfg) // so config goals show before serve restarts
	st := a.Goals.Store
	switch sub {
	case "list", "ls":
		fs := flag.NewFlagSet("goals", flag.ExitOnError)
		agentName := fs.String("agent", "", "only this agent's goals")
		all := fs.Bool("all", false, "include done, missed and dropped goals")
		fs.Parse(args)
		list, err := st.List(ctx, goals.Filter{Agent: *agentName, All: *all})
		if err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Fprintln(w, "no goals")
			return nil
		}
		fmt.Fprintln(w, goals.FormatList(ctx, st, list, true))
	case "show":
		g, err := goalArg(ctx, st, flag.NewFlagSet("goals show", flag.ExitOnError), args)
		if err != nil {
			return err
		}
		fmt.Fprintln(w, goals.FormatGoal(ctx, st, g, a.Goals.Target(g)))
	case "add":
		return goalsAdd(ctx, a, args, w)
	case "edit":
		return goalsEdit(ctx, a, args, w)
	case "checkin":
		g, err := goalArg(ctx, st, flag.NewFlagSet("goals checkin", flag.ExitOnError), args)
		if err != nil {
			return err
		}
		if _, err := a.Goals.Kickoff(ctx, g); err != nil {
			return err
		}
		fmt.Fprintf(w, "check-in of %s queued; `hk serve` runs it within seconds\n", g.ID)
	case "pause", "resume", "done", "drop", "reopen", "approve":
		fs := flag.NewFlagSet("goals "+sub, flag.ExitOnError)
		note := fs.String("note", "", "why, kept in the goal's history")
		g, err := goalArg(ctx, st, fs, args)
		if err != nil {
			return err
		}
		to := map[string]goals.Status{"pause": goals.Paused, "resume": goals.Active, "done": goals.Done,
			"drop": goals.Dropped, "reopen": goals.Active, "approve": goals.Active}[sub]
		if sub == "approve" && g.Status != goals.Proposed {
			return fmt.Errorf("goal %s is %s, not proposed", g.ID, g.Status)
		}
		was := g.Status
		if g, err = st.SetStatus(ctx, g.ID, to, goals.User, *note); err != nil {
			return err
		}
		fmt.Fprintf(w, "%s is now %s\n", g.ID, g.Status)
		if g.Status.Open() && was == goals.Proposed {
			if _, err := a.Goals.Kickoff(ctx, g); err == nil {
				fmt.Fprintln(w, "its first check-in runs in `hk serve` within a minute")
			}
		}
	case "export":
		fs := flag.NewFlagSet("goals export", flag.ExitOnError)
		agentName := fs.String("agent", "", "only this agent's goals")
		fs.Parse(args)
		return goalsExport(ctx, st, *agentName, w)
	default:
		return fmt.Errorf("unknown goals command %q", sub)
	}
	return nil
}

// goalArg takes the goal from args, accepting flags before or after it.
func goalArg(ctx context.Context, st *goals.Store, fs *flag.FlagSet, args []string) (*goals.Goal, error) {
	var ref string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		ref = args[0]
		fs.Parse(args[1:])
	} else {
		fs.Parse(args)
		ref = fs.Arg(0)
	}
	if ref == "" {
		return nil, fmt.Errorf("usage: hk %s ID (an id, a prefix of 4 or more, or AGENT/KEY)", fs.Name())
	}
	return st.Resolve(ctx, ref)
}

// optFloat is a flag for a number that may be left out.
type optFloat struct{ v *float64 }

func (o *optFloat) String() string {
	if o.v == nil {
		return ""
	}
	return strconv.FormatFloat(*o.v, 'f', -1, 64)
}

func (o *optFloat) Set(s string) error {
	f, err := strconv.ParseFloat(strings.NewReplacer(",", "", "$", "").Replace(s), 64)
	if err != nil {
		return errors.New("want a number")
	}
	o.v = &f
	return nil
}

func goalsAdd(ctx context.Context, a *app.App, args []string, w io.Writer) error {
	fs := flag.NewFlagSet("goals add", flag.ExitOnError)
	agentName := fs.String("agent", "", "the agent that keeps the goal")
	title := fs.String("title", "", "the goal in one line")
	detail := fs.String("detail", "", "why it matters, limits")
	measure := fs.String("measure", "", "how progress is measured")
	var target, baseline optFloat
	fs.Var(&target, "target", "the number to reach (leave out for a judged goal)")
	fs.Var(&baseline, "baseline", "the value today")
	unit := fs.String("unit", "", "e.g. USD/month")
	due := fs.String("due", "", "YYYY-MM-DD")
	checkin := fs.String("checkin", "", "daily, weekly (default), \"mon 09:00\" or cron")
	to := fs.String("to", "", "report chat CHANNEL:CHAT (default the agent's home)")
	ask := fs.String("ask", "", "who answers when blocked: owner (default) or an agent")
	report := fs.String("report", "", "every (default) or changes")
	parent := fs.String("parent", "", "the goal this one serves")
	fs.Parse(args)
	if *agentName == "" || *title == "" {
		return errors.New("usage: hk goals add -agent NAME -title T [-target N -unit U -due YYYY-MM-DD ...]")
	}
	if *to != "" {
		if account, ok := config.HomeChannel(*to); !ok || a.Cfg.Channels[account] == nil {
			return fmt.Errorf("-to %q: want CHANNEL:CHAT with a configured channel", *to)
		}
	}
	st := a.Goals.Store
	d, err := goals.ParseDue(*due, st.Location())
	if err != nil {
		return err
	}
	g := goals.Goal{Agent: *agentName, Title: *title, Detail: *detail, Measure: *measure, Target: target.v,
		Unit: *unit, Baseline: baseline.v, Current: baseline.v, Due: d, Checkin: *checkin, ReportTo: *to, Ask: *ask,
		Report: *report, Source: goals.SourceCLI, CreatedBy: goals.User}
	if *parent != "" {
		p, err := st.Resolve(ctx, *parent)
		if err != nil {
			return err
		}
		g.Parent = p.ID
	}
	created, err := st.Create(ctx, g, goals.User)
	if err != nil {
		return err
	}
	if _, err := a.Goals.Kickoff(ctx, created); err != nil {
		fmt.Fprintln(w, "kickoff not queued:", err)
	}
	fmt.Fprintln(w, goals.Saved(created, st.NextCheckin(ctx, created), a.Goals.Target(created), st.Location()))
	fmt.Fprintln(w, "The first check-in runs in `hk serve` within a minute.")
	if ac := a.Cfg.Agents[created.Agent]; ac != nil && !slices.Contains(ac.Toolsets, goals.Toolset) {
		fmt.Fprintf(w, "Note: %s's toolsets don't list goals, so it can't use goal_list in chats; check-ins still work.\n", created.Agent)
	}
	return nil
}

func goalsEdit(ctx context.Context, a *app.App, args []string, w io.Writer) error {
	fs := flag.NewFlagSet("goals edit", flag.ExitOnError)
	fields := map[string]*string{}
	for _, f := range []string{"title", "detail", "measure", "target", "unit", "baseline", "due", "checkin", "to", "ask", "report", "parent"} {
		fields[f] = fs.String(f, "\x00", "new "+f)
	}
	st := a.Goals.Store
	g, err := goalArg(ctx, st, fs, args)
	if err != nil {
		return err
	}
	var c goals.Changes
	n := 0
	for name, v := range fields {
		if *v == "\x00" {
			continue
		}
		one, err := goals.ParseChange(name, *v, st.Location())
		if err != nil {
			return err
		}
		mergeChanges(&c, one)
		n++
	}
	if n == 0 {
		return errors.New("nothing to change: give -title, -target, -due, -checkin or another field")
	}
	if g, err = st.Edit(ctx, g.ID, c, goals.User); err != nil {
		return err
	}
	fmt.Fprintln(w, goals.Saved(g, st.NextCheckin(ctx, g), a.Goals.Target(g), st.Location()))
	return nil
}

func mergeChanges(dst *goals.Changes, c goals.Changes) {
	for _, p := range []struct{ d, s **string }{{&dst.Title, &c.Title}, {&dst.Detail, &c.Detail},
		{&dst.Measure, &c.Measure}, {&dst.Unit, &c.Unit}, {&dst.Checkin, &c.Checkin}, {&dst.ReportTo, &c.ReportTo},
		{&dst.Ask, &c.Ask}, {&dst.Report, &c.Report}, {&dst.Parent, &c.Parent}} {
		if *p.s != nil {
			*p.d = *p.s
		}
	}
	if c.Target != nil {
		dst.Target = c.Target
	}
	if c.Baseline != nil {
		dst.Baseline = c.Baseline
	}
	if c.Due != nil {
		dst.Due = c.Due
	}
	dst.ClearTarget = dst.ClearTarget || c.ClearTarget
}

// goalsExport prints store goals as YAML for config.yaml.
func goalsExport(ctx context.Context, st *goals.Store, agentName string, w io.Writer) error {
	list, err := st.List(ctx, goals.Filter{Agent: agentName})
	if err != nil {
		return err
	}
	out := map[string]map[string]map[string]*config.Goal{}
	keys := map[string]string{}
	for _, g := range list {
		if g.ConfigKey != "" || g.Status == goals.Proposed {
			continue
		}
		key := slug(g.Title)
		keys[g.ID] = key
		cg := &config.Goal{Title: g.Title, Detail: g.Detail, Measure: g.Measure, Target: g.Target, Unit: g.Unit,
			Baseline: g.Baseline, Checkin: g.Checkin, ReportTo: g.ReportTo}
		if g.Ask != "owner" {
			cg.Ask = g.Ask
		}
		if g.Report != goals.ReportEvery {
			cg.Report = g.Report
		}
		if !g.Due.IsZero() {
			cg.Due = g.Due.In(st.Location()).Format("2006-01-02")
		}
		if out[g.Agent] == nil {
			out[g.Agent] = map[string]map[string]*config.Goal{"goals": {}}
		}
		out[g.Agent]["goals"][key] = cg
	}
	for _, g := range list {
		if k := keys[g.ID]; k != "" && g.Parent != "" {
			if pk := keys[g.Parent]; pk != "" {
				out[g.Agent]["goals"][k].Parent = pk
			}
		}
	}
	if len(out) == 0 {
		fmt.Fprintln(w, "# no goals outside config.yaml")
		return nil
	}
	data, err := yaml.Marshal(map[string]any{"agents": out})
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "# Paste under agents: in config.yaml. Then drop the store copies with hk goals drop ID,")
	fmt.Fprintln(w, "# or they'll run twice.")
	_, err = w.Write(data)
	return err
}

func slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if b.Len() >= 30 {
			break
		}
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if b.Len() >= 30 {
		if i := strings.LastIndex(out, "-"); i > 10 {
			out = out[:i] // end on a whole word
		}
	}
	return out
}
