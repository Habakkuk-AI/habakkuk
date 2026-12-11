package goals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/llm"
	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

// Toolset is the name of the goals toolset.
const Toolset = "goals"

// Here returns the reply address of the chat a session belongs to, or nil.
type Here func(ctx context.Context, sessionID string) json.RawMessage

// Tools are the goals tools' shared parts.
type Tools struct {
	Runner *Runner
	Here   Here
	// Post queues text to a chat address; id makes it idempotent. It
	// sends the saved fields of a goal made in a chat. Nil sends nothing.
	Post func(ctx context.Context, id string, to json.RawMessage, text string) error
}

// RegisterTools adds the "goals" toolset. A goal grants no new power: its
// check-ins run under the agent's own rules, like a scheduled run. Only a
// clean turn the owner typed (the test schedule_create uses) makes an
// active goal; any other turn proposes one, for the owner to approve, and
// a guest's turn can propose only where the channel lets guests ask the
// owner.
func RegisterTools(r *tools.Registry, t *Tools) {
	r.Register(Toolset, createTool{t})
	r.Register(Toolset, checkinTool{t})
	r.Register(Toolset, listTool{t})
	r.Register(Toolset, showTool{t})
}

func decode[T any](input json.RawMessage) (T, error) {
	var v T
	if err := json.Unmarshal(input, &v); err != nil {
		return v, fmt.Errorf("invalid input: %w", err)
	}
	return v, nil
}

// notOwnersOwn reports whether a turn isn't a clean one the owner typed:
// it read outside content, or approval rules are off for its kind.
func notOwnersOwn(env *tools.Env) bool { return env.Untrusted() || env.RulesOff }

func guest(env *tools.Env) (isGuest, mayAsk bool) {
	if env.Policy == nil {
		return false, false
	}
	return env.Policy.Guest, env.Policy.GuestAsk
}

type createTool struct{ t *Tools }

func (createTool) Risk() tools.Risk { return tools.RiskNetwork }
func (createTool) Spec() llm.ToolSpec {
	return llm.ToolSpec{
		Name:        "goal_create",
		Description: `Save a goal the owner gives you: an objective that lasts weeks, with a date, that you will check in on regularly (for example "get the business to $20,000 monthly revenue by March"). Use it only when the owner asks for an ongoing goal, not for a one-off task. Habakkuk then runs your check-ins on the cadence and sends the owner a short report after each. Read numbers and dates from what the owner said; if the due date or target is unclear, ask before saving. "due" is a date (YYYY-MM-DD) and means the end of that day; "checkin" is daily, weekly (Monday 09:00, the default), a day and time ("fri 16:00") or a cron expression, at most every 6 hours.`,
		Schema: json.RawMessage(`{"type":"object","properties":{
			"title":{"type":"string","description":"the goal in one line"},
			"detail":{"type":"string","description":"why it matters, limits, the owner's own words"},
			"measure":{"type":"string","description":"how progress is measured, in plain words"},
			"target":{"type":"number","description":"the number to reach; leave out for a goal that can only be judged"},
			"unit":{"type":"string","description":"e.g. USD/month, contracts"},
			"baseline":{"type":"number","description":"the value today, if known"},
			"due":{"type":"string","description":"YYYY-MM-DD; leave out for an ongoing goal"},
			"checkin":{"type":"string"},
			"parent":{"type":"string","description":"the id of one of your goals this one serves"}
		},"required":["title"]}`),
	}
}

func (c createTool) Run(ctx context.Context, env *tools.Env, input json.RawMessage) (string, error) {
	in, err := decode[struct {
		Title    string   `json:"title"`
		Detail   string   `json:"detail"`
		Measure  string   `json:"measure"`
		Target   *float64 `json:"target"`
		Unit     string   `json:"unit"`
		Baseline *float64 `json:"baseline"`
		Due      string   `json:"due"`
		Checkin  string   `json:"checkin"`
		Parent   string   `json:"parent"`
	}](input)
	if err != nil {
		return "", err
	}
	st := c.t.Runner.Store
	isGuest, mayAsk := guest(env)
	if isGuest && !mayAsk {
		return "", fmt.Errorf("%w: guests can't set goals; the owner can, from their own chat", tools.ErrDenied)
	}
	due, err := ParseDue(in.Due, st.loc)
	if err != nil {
		return "", err
	}
	g := Goal{Agent: env.Agent, Title: in.Title, Detail: in.Detail, Measure: in.Measure, Target: in.Target,
		Unit: in.Unit, Baseline: in.Baseline, Current: in.Baseline, Due: due, Checkin: in.Checkin, Parent: in.Parent,
		Source: SourceChat, CreatedBy: User, Status: Active}
	clean := !notOwnersOwn(env) && !isGuest
	if !clean {
		g.Status, g.Tainted, g.CreatedBy = Proposed, env.Untrusted() || isGuest, env.Agent
		// An agent breaking down a goal it already holds makes the parts
		// active: same agent, an open parent.
		if in.Parent != "" && !isGuest {
			if p, err := st.Get(ctx, in.Parent); err == nil && p.Agent == env.Agent && p.Status.Open() {
				g.Status, g.Source = Active, SourceAgent
			}
		}
	}
	if in.Parent != "" {
		if p, err := st.Get(ctx, in.Parent); err == nil && p.Agent != env.Agent {
			return "", fmt.Errorf("goal %s belongs to %s: you can only set goals under your own", p.ID, p.Agent)
		}
	}
	created, err := st.Create(ctx, g, actor(env, clean))
	if err != nil {
		return "", err
	}
	if created.Status == Proposed {
		c.askOwner(ctx, created)
		return fmt.Sprintf("Saved goal %s as proposed: it runs nothing until the owner approves it (/goals approve %s). The owner has been asked.",
			created.ID, created.ID), nil
	}
	if _, err := c.t.Runner.Kickoff(ctx, created); err != nil {
		c.t.Runner.Log.Warn("goal kickoff not queued", "goal", created.ID, "err", err)
	}
	saved := Saved(created, st.NextCheckin(ctx, created), c.t.Runner.Target(created), st.loc)
	if clean && c.t.Post != nil && c.t.Here != nil {
		if to := c.t.Here(ctx, env.Session); len(to) > 0 {
			if err := c.t.Post(ctx, "goal_saved_"+created.ID, to, saved); err == nil {
				return fmt.Sprintf("Saved goal %s. Habakkuk posted the saved fields in this chat, so don't repeat them; the first check-in runs within a minute.", created.ID), nil
			}
		}
	}
	return saved + "\nThe first check-in runs within a minute.", nil
}

func actor(env *tools.Env, clean bool) string {
	if clean {
		return User
	}
	return env.Agent
}

// askOwner tells the owner about a proposed goal, in the agent's report
// chat.
func (c createTool) askOwner(ctx context.Context, g *Goal) {
	text := fmt.Sprintf("%s proposes a goal (it runs nothing until you approve):\n%s\nApprove: /goals approve %s\nDrop: /goals drop %s",
		g.Agent, Saved(g, time.Time{}, "", c.t.Runner.Store.loc), g.ID, g.ID)
	c.t.Runner.send(ctx, g, "goal_proposed_"+g.ID, text)
}

// Saved lists a goal's saved fields for the owner to check, with the
// weekday of the due date and the first check-in, so a misread date shows.
func Saved(g *Goal, next time.Time, target string, loc *time.Location) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Goal saved (%s): %s", g.ID, g.Title)
	if g.Target != nil {
		fmt.Fprintf(&b, "\n- Target: %s", amount(*g.Target, g.Unit))
		if g.Baseline != nil {
			fmt.Fprintf(&b, " (from %s)", amount(*g.Baseline, g.Unit))
		}
	}
	if g.Measure != "" {
		fmt.Fprintf(&b, "\n- Measured by: %s", g.Measure)
	}
	if g.Due.IsZero() {
		b.WriteString("\n- Due: no date, ongoing")
	} else {
		fmt.Fprintf(&b, "\n- Due: %s", g.Due.In(loc).Format("Monday, January 2, 2006"))
	}
	fmt.Fprintf(&b, "\n- Check-ins: %s", g.Checkin)
	if !next.IsZero() {
		fmt.Fprintf(&b, ", next %s", next.In(loc).Format("Mon Jan 2 15:04"))
	}
	if target != "" {
		fmt.Fprintf(&b, "\n- Reports go to %s", target)
	} else if g.Status.Open() {
		b.WriteString("\n- Reports: no home chat set, so they stay in hk goals show")
	}
	if g.Status.Open() {
		fmt.Fprintf(&b, "\nWrong? Tell me, or /goals edit %s due YYYY-MM-DD", g.ID)
	}
	return b.String()
}

type checkinTool struct{ t *Tools }

func (checkinTool) Risk() tools.Risk { return tools.RiskRead }
func (checkinTool) Spec() llm.ToolSpec {
	return llm.ToolSpec{
		Name:        "goal_checkin",
		Description: `Record the result of a goal check-in. Call it at the end of every check-in turn; Habakkuk writes the owner's report from it. Calling it again in the same check-in replaces what you recorded. "status" is active, blocked (can't move without an answer) or done (only with evidence that the target is met).`,
		Schema: json.RawMessage(`{"type":"object","properties":{
			"goal":{"type":"string","description":"the goal id from the check-in"},
			"health":{"type":"string","enum":["on_track","at_risk","off_track"]},
			"value":{"type":"number","description":"the measured current value, if you got one"},
			"evidence":{"type":"string","description":"where the value came from"},
			"summary":{"type":"string","description":"two or three sentences on where things stand"},
			"plan":{"type":"array","items":{"type":"object","properties":{
				"step":{"type":"string"},
				"card":{"type":"string","description":"the board card that does it"},
				"task":{"type":"string","description":"a delegated task's id"},
				"now":{"type":"boolean","description":"done in this check-in"}
			},"required":["step"]}},
			"ask":{"type":"object","properties":{
				"who":{"type":"string","description":"owner, or another agent's name"},
				"question":{"type":"string"}
			},"required":["question"]},
			"status":{"type":"string","enum":["active","blocked","done"]}
		},"required":["goal","health","summary"]}`),
	}
}

// Limits on what a check-in records.
var (
	linkRE = regexp.MustCompile(`(?i)\b(?:https?://|www\.)\S+`)
	codeRE = regexp.MustCompile("`+[^`]*`+")
)

// untrustedText cuts text written by a tainted check-in the way
// message_home does: 280 characters, no links, no code.
func untrustedText(s string) string {
	s = codeRE.ReplaceAllString(s, "")
	s = linkRE.ReplaceAllString(s, "[link removed]")
	return oneLine(s, 280)
}

func (c checkinTool) Run(ctx context.Context, env *tools.Env, input json.RawMessage) (string, error) {
	in, err := decode[struct {
		Goal     string     `json:"goal"`
		Health   string     `json:"health"`
		Value    *float64   `json:"value"`
		Evidence string     `json:"evidence"`
		Summary  string     `json:"summary"`
		Plan     []PlanStep `json:"plan"`
		Ask      *struct {
			Who      string `json:"who"`
			Question string `json:"question"`
		} `json:"ask"`
		Status string `json:"status"`
	}](input)
	if err != nil {
		return "", err
	}
	st := c.t.Runner.Store
	ci, err := st.CheckinBySession(ctx, env.Session)
	if err != nil {
		return "", err
	}
	if ci == nil {
		return "", errors.New("goal_checkin records a goal's check-in, and this conversation isn't one. Habakkuk starts check-ins on the goal's cadence; the owner can start one now with /goals checkin ID")
	}
	g, err := st.Get(ctx, ci.Goal)
	if err != nil {
		return "", err
	}
	if in.Goal != "" && in.Goal != g.ID && !strings.HasPrefix(g.ID, in.Goal) {
		return "", fmt.Errorf("this is a check-in of goal %s, not %s", g.ID, in.Goal)
	}
	if g.Agent != env.Agent {
		return "", fmt.Errorf("goal %s belongs to %s", g.ID, g.Agent)
	}
	switch in.Health {
	case OnTrack, AtRisk, OffTrack:
	default:
		return "", errors.New(`health must be on_track, at_risk or off_track`)
	}
	switch in.Status {
	case "":
		in.Status = string(Active)
		if g.Status == Blocked {
			in.Status = string(Blocked)
		}
	case string(Active), string(Blocked):
	case string(Done):
		if strings.TrimSpace(in.Evidence) == "" {
			return "", errors.New(`status "done" needs evidence that the target is met`)
		}
	default:
		return "", errors.New(`status must be active, blocked or done; missed and dropped are the owner's to set`)
	}
	if strings.TrimSpace(in.Summary) == "" {
		return "", errors.New("give a short summary of where things stand")
	}
	for i, p := range in.Plan {
		if strings.TrimSpace(p.Step) == "" {
			return "", fmt.Errorf("plan step %d is empty", i+1)
		}
		if p.Card == "" {
			continue
		}
		if c.t.Runner.Board == nil {
			return "", errors.New("there is no board here to name cards from")
		}
		card, err := c.t.Runner.Board.Get(ctx, p.Card)
		if err != nil {
			return "", fmt.Errorf("plan step %d: %w", i+1, err)
		}
		if card.CreatorSession != env.Session {
			linked, err := st.Links(ctx, g.ID, "card")
			if err != nil {
				return "", err
			}
			found := false
			for _, l := range linked {
				found = found || l.Ref == card.ID
			}
			if !found {
				return "", fmt.Errorf("plan step %d: card %s wasn't made in this check-in and isn't linked to the goal", i+1, card.ID)
			}
		}
	}
	rec := Checkin{Goal: g.ID, N: ci.N, Health: in.Health, Status: in.Status, Value: in.Value,
		Evidence: oneLine(in.Evidence, 300), Summary: cut(strings.TrimSpace(in.Summary), maxSummaryChars), Plan: in.Plan}
	if in.Ask != nil && strings.TrimSpace(in.Ask.Question) != "" {
		rec.Question, rec.Ask = strings.TrimSpace(in.Ask.Question), strings.TrimSpace(in.Ask.Who)
		if rec.Ask == "" {
			rec.Ask = g.Ask
		}
	}
	if env.Untrusted() {
		rec.Summary, rec.Question, rec.Evidence = untrustedText(rec.Summary), untrustedText(rec.Question), untrustedText(rec.Evidence)
		for i := range rec.Plan {
			rec.Plan[i].Step = untrustedText(rec.Plan[i].Step)
		}
	}
	for i := range rec.Plan {
		rec.Plan[i].Step = oneLine(rec.Plan[i].Step, 200)
		if rec.Plan[i].Card != "" {
			if err := st.Link(ctx, g.ID, "card", rec.Plan[i].Card); err != nil {
				return "", err
			}
		}
	}
	if err := st.record(ctx, &rec); err != nil {
		return "", err
	}
	if err := st.setProgress(ctx, g.ID, rec.Health, rec.Value); err != nil {
		return "", err
	}
	return fmt.Sprintf("Recorded check-in %d of goal %s. Habakkuk sends the report when this turn ends; reply with exactly [SILENT].", ci.N, g.ID), nil
}

type listTool struct{ t *Tools }

func (listTool) Risk() tools.Risk { return tools.RiskRead }
func (listTool) Spec() llm.ToolSpec {
	return llm.ToolSpec{
		Name:        "goal_list",
		Description: "List your goals with their status, health and next check-in.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"all":{"type":"boolean","description":"include done, missed and dropped goals"}}}`),
	}
}

func (l listTool) Run(ctx context.Context, env *tools.Env, input json.RawMessage) (string, error) {
	in, _ := decode[struct {
		All bool `json:"all"`
	}](input)
	st := l.t.Runner.Store
	list, err := st.List(ctx, Filter{Agent: env.Agent, All: in.All})
	if err != nil {
		return "", err
	}
	if len(list) == 0 {
		return "You have no goals.", nil
	}
	return FormatList(ctx, st, list, false), nil
}

type showTool struct{ t *Tools }

func (showTool) Risk() tools.Risk { return tools.RiskRead }
func (showTool) Spec() llm.ToolSpec {
	return llm.ToolSpec{
		Name:        "goal_show",
		Description: "Show one of your goals in full: its fields, last check-ins and linked work.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`),
	}
}

func (s showTool) Run(ctx context.Context, env *tools.Env, input json.RawMessage) (string, error) {
	in, err := decode[struct {
		ID string `json:"id"`
	}](input)
	if err != nil {
		return "", err
	}
	st := s.t.Runner.Store
	g, err := st.Resolve(ctx, in.ID)
	if err != nil {
		return "", err
	}
	if g.Agent != env.Agent {
		return "", fmt.Errorf("goal %s belongs to %s", g.ID, g.Agent)
	}
	return FormatGoal(ctx, st, g, s.t.Runner.Target(g)), nil
}
