package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/habakkuk-ai/habakkuk/internal/agent"
	"github.com/habakkuk-ai/habakkuk/internal/channel"
	"github.com/habakkuk-ai/habakkuk/internal/config"
	"github.com/habakkuk-ai/habakkuk/internal/work/goals"
)

// openGoals sets up agents' goals: the store, the runner that turns a
// goal's schedule slots into check-ins, and the goals tools. It runs after
// the schedules and the board are open.
func (a *App) openGoals() {
	st := goals.NewStore(a.Control, a.Schedules, a.Runner.Location)
	st.MaxActive, st.Checkin = a.Cfg.GoalMaxActive(), a.Cfg.GoalCheckin()
	st.Known = func(name string) bool { _, ok := a.Cfg.Agents[name]; return ok }
	st.DeliverTo = a.goalAddress
	a.Goals = &goals.Runner{Store: st, Sched: a.Scheduler, Queue: a.Queue, Board: a.Board, Log: a.Log,
		Home: func(name string) string {
			if ac := a.Cfg.Agents[name]; ac != nil {
				return ac.Home
			}
			return ""
		}}
	t := &goals.Tools{Runner: a.Goals, Here: a.here}
	if a.Gateway != nil {
		a.Goals.Deliver = a.retroDeliver
		t.Post = a.Gateway.Deliver
	}
	a.Scheduler.Goal = a.Goals.Handle
	goals.RegisterTools(a.Tools, t)
}

// goalAddress is the reply address of a goal's report chat (report_to,
// else the agent's home), where its check-ins ask for approvals.
func (a *App) goalAddress(agentName, reportTo string) json.RawMessage {
	target := reportTo
	if target == "" {
		if ac := a.Cfg.Agents[agentName]; ac != nil {
			target = ac.Home
		}
	}
	if target == "" {
		return nil
	}
	addr, err := channel.ParseTarget(target)
	if err != nil {
		return nil
	}
	out, _ := json.Marshal(addr)
	return out
}

// SyncGoals makes the stored goals match cfg's and queues the kickoff of
// each new one. Errors are logged: one bad goal doesn't stop the rest.
func (a *App) SyncGoals(ctx context.Context, cfg *config.Config) {
	created, errs := a.Goals.Store.Sync(ctx, cfg)
	for _, err := range errs {
		a.Log.Warn("config goal not synced", "err", err)
	}
	for _, g := range created {
		if _, err := a.Goals.Kickoff(ctx, g); err != nil {
			a.Log.Warn("goal kickoff not queued", "goal", g.ID, "err", err)
		} else {
			a.Log.Info("goal from config.yaml started", "goal", g.ID, "agent", g.Agent, "key", g.ConfigKey)
		}
	}
}

// goalsCommand is /goals in a chat: this agent's goals, one goal, or a
// change the owner makes.
func (a *App) goalsCommand(ctx context.Context, session, arg string) string {
	sess, err := a.Sessions.Get(ctx, session)
	if err != nil {
		return "Couldn't find this conversation: " + err.Error()
	}
	out, err := a.GoalCommand(ctx, sess.Agent, strings.Fields(arg))
	if err != nil {
		return err.Error()
	}
	return out
}

// GoalCommand runs one /goals command for an agent's chat; args are the
// words after /goals.
func (a *App) GoalCommand(ctx context.Context, agentName string, args []string) (string, error) {
	st := a.Goals.Store
	if len(args) == 0 {
		list, err := st.List(ctx, goals.Filter{Agent: agentName})
		if err != nil {
			return "", err
		}
		if len(list) == 0 {
			return "No goals yet. Tell me one in plain words, with a date, and I'll keep it.", nil
		}
		return goals.FormatList(ctx, st, list, false), nil
	}
	verb, rest := args[0], args[1:]
	statuses := map[string]goals.Status{"pause": goals.Paused, "resume": goals.Active, "done": goals.Done,
		"drop": goals.Dropped, "reopen": goals.Active, "approve": goals.Active}
	if to, ok := statuses[verb]; ok || verb == "checkin" || verb == "edit" {
		if len(rest) == 0 {
			return "", fmt.Errorf("usage: /goals %s ID", verb)
		}
		g, err := a.ownGoal(ctx, agentName, rest[0])
		if err != nil {
			return "", err
		}
		switch verb {
		case "checkin":
			if _, err := a.Goals.Kickoff(ctx, g); err != nil {
				return "", err
			}
			return fmt.Sprintf("Check-in of %s queued; the report comes here when it's done.", g.ID), nil
		case "edit":
			return a.goalEdit(ctx, g, rest[1:])
		}
		note := strings.Join(rest[1:], " ")
		was := g.Status
		if g, err = st.SetStatus(ctx, g.ID, to, goals.User, note); err != nil {
			return "", err
		}
		msg := fmt.Sprintf("%s is now %s.", g.ID, g.Status)
		if g.Status.Open() && !was.Open() && (verb == "approve" || was == goals.Proposed) {
			if _, err := a.Goals.Kickoff(ctx, g); err == nil {
				msg += " The first check-in runs within a minute."
			}
		}
		return msg, nil
	}
	g, err := a.ownGoal(ctx, agentName, verb)
	if err != nil {
		return "", fmt.Errorf("%v\n\n/goals [ID] | /goals checkin|pause|resume|done|drop|reopen|approve ID | /goals edit ID due YYYY-MM-DD | target N | checkin SPEC", err)
	}
	return goals.FormatGoal(ctx, st, g, a.Goals.Target(g)), nil
}

func (a *App) ownGoal(ctx context.Context, agentName, ref string) (*goals.Goal, error) {
	g, err := a.Goals.Store.Resolve(ctx, ref)
	if err != nil {
		return nil, err
	}
	if g.Agent != agentName {
		return nil, fmt.Errorf("goal %s belongs to %s; use /goals in %s's chat or hk goals", g.ID, g.Agent, g.Agent)
	}
	return g, nil
}

// goalEdit applies "/goals edit ID FIELD VALUE".
func (a *App) goalEdit(ctx context.Context, g *goals.Goal, args []string) (string, error) {
	if len(args) < 2 {
		return "", fmt.Errorf("usage: /goals edit %s due YYYY-MM-DD | target N | checkin SPEC | title TEXT | report every|changes", g.ID)
	}
	field, value := args[0], strings.Trim(strings.Join(args[1:], " "), `"`)
	c, err := goals.ParseChange(field, value, a.Goals.Store.Location())
	if err != nil {
		return "", err
	}
	if g, err = a.Goals.Store.Edit(ctx, g.ID, c, goals.User); err != nil {
		return "", err
	}
	return goals.Saved(g, a.Goals.Store.NextCheckin(ctx, g), a.Goals.Target(g), a.Goals.Store.Location()), nil
}

// goalSnapshot adds the agent's mission and open goals to a new session's
// prompt. An agent with neither gets no section, so its prompt is as
// before.
func (a *App) goalSnapshot(ctx context.Context, spec *agent.Spec, snap *agent.Snapshot) {
	if ac := a.Cfg.Agents[spec.Name]; ac != nil {
		snap.Mission = ac.Mission
	}
	if a.Goals == nil {
		return
	}
	list, err := a.Goals.Store.List(ctx, goals.Filter{Agent: spec.Name})
	if err != nil {
		a.Log.Warn("goals snapshot failed", "agent", spec.Name, "err", err)
		return
	}
	for _, g := range list {
		if g.Status == goals.Proposed || len(snap.Goals) >= 10 {
			continue
		}
		line := g.ID + ": " + g.Title
		if g.Status != goals.Active {
			line += " (" + string(g.Status) + ")"
		}
		snap.Goals = append(snap.Goals, line)
	}
}

// goalConfig is the part of a config the goal sync reads.
func goalConfig(c *config.Config) map[string]map[string]config.Goal {
	out := map[string]map[string]config.Goal{}
	for name, ac := range c.Agents {
		if ac == nil || len(ac.Goals) == 0 {
			continue
		}
		m := map[string]config.Goal{}
		for k, g := range ac.Goals {
			if g != nil {
				m[k] = *g
			}
		}
		out[name] = m
	}
	return out
}
