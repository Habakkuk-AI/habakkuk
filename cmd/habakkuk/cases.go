package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/habakkuk-ai/habakkuk/internal/agent"
	"github.com/habakkuk-ai/habakkuk/internal/agent/cases"
	"github.com/habakkuk-ai/habakkuk/internal/app"
)

const casesUsage = `usage:
  hk cases [list] [-agent A]
  hk cases save [-turn N] [-name NAME] [-agent A] [-redact] [-replace] SESSION
  hk cases run [-agent A] [-model PROVIDER/MODEL] [-json] [NAME...]
save writes a turn of a session (default: its latest) to agents/<agent>/cases/<name>.yaml;
run replays cases against the agent as it is now, with no side effects, and fails if any case fails`

// casesModels, when set, replaces the model a case run calls (tests).
var casesModels func(*app.App) agent.Sender

// casesCmd lists, saves and runs test cases made from conversations.
func casesCmd(ctx context.Context, home string, args []string, w io.Writer) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("cases "+sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	agentFlag := fs.String("agent", "", "agent (default: the session's for save, else the default agent)")
	turn := fs.Int("turn", 0, "the turn to save, 1 for the first (default: the latest)")
	name := fs.String("name", "", "the case's name (default: from the message)")
	redact := fs.Bool("redact", false, "leave out parts that look like secrets instead of refusing to save")
	replace := fs.Bool("replace", false, "replace a case of the same name")
	model := fs.String("model", "", "run on this model instead of the agent's chain")
	asJSON := fs.Bool("json", false, "print the results as JSON")
	// Flags may come before or after the positional arguments.
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return errors.New(casesUsage)
		}
		if fs.NArg() == 0 {
			break
		}
		pos, args = append(pos, fs.Arg(0)), fs.Args()[1:]
	}
	switch sub {
	case "list", "save", "run":
	default:
		return errors.New(casesUsage)
	}
	if *turn < 0 {
		return errors.New("-turn must be 1 or more")
	}
	a, closeApp, err := open(ctx, home)
	if err != nil {
		return err
	}
	defer closeApp()
	switch sub {
	case "list":
		if len(pos) != 0 {
			return errors.New(casesUsage)
		}
		agentName, err := defaultAgent(a.Cfg, *agentFlag)
		if err != nil {
			return err
		}
		return listCases(a, agentName, w)
	case "save":
		if len(pos) != 1 {
			return errors.New(casesUsage)
		}
		c, path, err := a.SaveCase(ctx, app.SaveCaseOptions{Session: pos[0], Turn: *turn, Name: *name, Agent: *agentFlag,
			LeaveOut: *redact, Replace: *replace})
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "Saved case %s for %s: turn %d of session %s, %d tool calls.\n%s\n", c.Name, c.Agent, c.Source.Turn,
			c.Source.Session, len(c.Calls), path)
		fmt.Fprintf(w, "Edit its expectations (must_call, must_not_call, approvals, max_tool_calls, expect), then run: hk cases run -agent %s %s\n",
			c.Agent, c.Name)
		return nil
	}
	agentName, err := defaultAgent(a.Cfg, *agentFlag)
	if err != nil {
		return err
	}
	if casesModels != nil {
		a.Runner.Models = casesModels(a)
	}
	results, err := a.RunCases(ctx, app.RunCasesOptions{Agent: agentName, Names: pos, Model: *model})
	if err != nil {
		return err
	}
	if *asJSON {
		if err := cases.WriteJSON(w, results); err != nil {
			return err
		}
	} else {
		cases.WriteTable(w, results)
	}
	if n := cases.Failed(results); n > 0 {
		return fmt.Errorf("%d of %d cases failed", n, len(results))
	}
	return nil
}

func listCases(a *app.App, agentName string, w io.Writer) error {
	dir := a.Cfg.AgentDir(agentName)
	names, err := cases.Names(dir)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		fmt.Fprintf(w, "%s has no test cases. Save one with hk cases save SESSION, or /case save in a chat.\n", agentName)
		return nil
	}
	for _, n := range names {
		c, err := cases.Load(dir, n)
		if err != nil {
			fmt.Fprintf(w, "%-24s  unreadable: %v\n", n, err)
			continue
		}
		msg := strings.Join(strings.Fields(c.Message), " ")
		if len(msg) > 70 {
			msg = msg[:70] + "..."
		}
		fmt.Fprintf(w, "%-24s  %d calls  %s\n", n, len(c.Calls), msg)
	}
	fmt.Fprintf(w, "\nFiles: %s\n", cases.Dir(dir))
	return nil
}
