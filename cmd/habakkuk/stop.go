package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/app"
	"github.com/habakkuk-ai/habakkuk/internal/config"
	"github.com/habakkuk-ai/habakkuk/internal/core/jobs"
	"github.com/habakkuk-ai/habakkuk/internal/llm/budget"
)

// hk stop and hk resume: the owner's stop. The hold is written to
// control.db, so these work beside a running hk serve, which notices within
// a second or two; they open only control.db (and read config.yaml if it
// loads), so a broken config never stands in the way of stopping.

const (
	stopUsage   = "usage: hk stop --all | hk stop -agent NAME"
	resumeUsage = "usage: hk resume [-agent NAME]"
)

func stopCmd(ctx context.Context, home string, args []string, w io.Writer) error {
	fs := flag.NewFlagSet("stop", flag.ContinueOnError)
	fs.SetOutput(w)
	all := fs.Bool("all", false, "stop every agent")
	agentName := fs.String("agent", "", "stop one agent")
	fs.Usage = func() { fmt.Fprintln(w, stopUsage); fs.PrintDefaults() }
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return err
	}
	if *all == (*agentName != "") || fs.NArg() > 0 {
		return errors.New(stopUsage)
	}
	target := jobs.AllAgents
	if !*all {
		target = *agentName
		if err := knownAgent(home, target); err != nil {
			return err
		}
	}
	q, done, err := holdQueue(ctx, home)
	if err != nil {
		return err
	}
	defer done()
	h, stopped, err := q.Hold(ctx, target, "cli")
	if err != nil {
		return err
	}
	who := "every agent"
	if !h.All() {
		who = "agent " + h.Agent
	}
	fmt.Fprintf(w, "Stopped %s (held since %s).\n", who, h.Since.Local().Format("2006-01-02 15:04:05"))
	var ended, back []string
	for _, s := range stopped {
		line := fmt.Sprintf("%s %s (%s)", s.Kind, s.ID, s.Agent)
		if s.Resumes {
			back = append(back, line)
		} else {
			ended = append(ended, line)
		}
	}
	if len(ended) == 0 && len(back) == 0 {
		fmt.Fprintln(w, "Nothing was running.")
	}
	if len(ended) > 0 {
		fmt.Fprintf(w, "Ended %d running job(s); they will not run again by themselves:\n  %s\n", len(ended), strings.Join(ended, "\n  "))
	}
	if len(back) > 0 {
		fmt.Fprintf(w, "Paused %d background review(s); they carry on after hk resume:\n  %s\n", len(back), strings.Join(back, "\n  "))
	}
	if state := serveState(home, time.Now()); strings.HasPrefix(state, "running") || strings.HasPrefix(state, "starting") {
		if len(stopped) > 0 {
			fmt.Fprintln(w, "hk serve lets go of them and kills the agents' background processes within a second or two.")
		} else {
			fmt.Fprintln(w, "hk serve kills the agents' background processes within a second or two.")
		}
	} else {
		fmt.Fprintln(w, "hk serve is not running; the hold is saved and applies when it starts.")
	}
	fmt.Fprintln(w, "Until hk resume: nothing new starts, no schedule fires and no board card is handed out. New chat messages are kept and wait.")
	return nil
}

func resumeCmd(ctx context.Context, home string, args []string, w io.Writer) error {
	fs := flag.NewFlagSet("resume", flag.ContinueOnError)
	fs.SetOutput(w)
	agentName := fs.String("agent", "", "resume one agent (default: lift every hold)")
	fs.Usage = func() { fmt.Fprintln(w, resumeUsage); fs.PrintDefaults() }
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New(resumeUsage)
	}
	q, done, err := holdQueue(ctx, home)
	if err != nil {
		return err
	}
	defer done()
	lifted, err := q.Unhold(ctx, *agentName)
	if err != nil {
		return err
	}
	now := time.Now()
	if len(lifted) == 0 {
		fmt.Fprintln(w, "Nothing was stopped.")
	}
	for _, h := range lifted {
		who := "every agent"
		if !h.All() {
			who = "agent " + h.Agent
		}
		fmt.Fprintf(w, "Resumed %s (stopped for %s).\n", who, roundDur(now.Sub(h.Since)))
	}
	if *agentName != "" {
		if h, err := q.HeldFor(ctx, *agentName); err == nil && h != nil {
			fmt.Fprintf(w, "%s is still held by the stop on every agent; hk resume without -agent lifts it.\n", *agentName)
			return nil
		}
	}
	if len(lifted) > 0 {
		if waiting := waitingJobs(ctx, q); waiting > 0 {
			fmt.Fprintf(w, "%d waiting job(s) carry on now.\n", waiting)
		}
		fmt.Fprintln(w, "Schedule slots missed while stopped run now if they are less than an hour late; older ones skip to their next time.")
	}
	return nil
}

// holdQueue opens control.db with the hold policy hk serve uses.
func holdQueue(ctx context.Context, home string) (*jobs.Queue, func(), error) {
	db, err := app.OpenControl(ctx, home)
	if err != nil {
		return nil, nil, err
	}
	q := jobs.NewQueue(db)
	q.Policy = app.HoldPolicy()
	return q, func() { db.Close() }, nil
}

// knownAgent checks name against config.yaml when it loads; a config that
// does not load is no reason to refuse a stop.
func knownAgent(home, name string) error {
	cfg, err := config.Load(home)
	if err != nil {
		return nil
	}
	if _, ok := cfg.Agents[name]; !ok {
		return fmt.Errorf("unknown agent %q (agents: %s)", name, strings.Join(cfg.AgentNames(), ", "))
	}
	return nil
}

// waitingJobs counts the jobs waiting to run, deliveries aside.
func waitingJobs(ctx context.Context, q *jobs.Queue) int {
	depth, err := q.DepthByKind(ctx)
	if err != nil {
		return 0
	}
	n := 0
	for _, d := range depth {
		if !slices.Contains(app.HoldPolicy().Exempt, d.Kind) {
			n += d.Pending
		}
	}
	return n
}

// holdLines describe the holds that are on, for hk status.
func holdLines(holds []jobs.Hold, now time.Time) []string {
	var out []string
	for _, h := range holds {
		who := "every agent"
		if !h.All() {
			who = "agent " + h.Agent
		}
		by := ""
		if h.By != "" {
			by = ", from " + h.By
		}
		out = append(out, fmt.Sprintf("%s, by the owner since %s (%s ago%s); hk resume lifts it",
			who, h.Since.Local().Format("01-02 15:04"), roundDur(now.Sub(h.Since)), by))
	}
	return out
}

// spendingPauses are the spending limits that refuse model calls now, for
// hk status; a different pause from the owner's stop, which lifts itself
// when the period resets.
func spendingPauses(r budget.Report) []string {
	var out []string
	if r.Install.Paused != "" {
		out = append(out, r.Install.Paused)
	}
	for _, s := range r.Agents {
		if s.Paused != "" && s.Paused != r.Install.Paused {
			out = append(out, s.Paused)
		}
	}
	return out
}
