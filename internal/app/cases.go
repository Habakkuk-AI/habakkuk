package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/habakkuk-ai/habakkuk/internal/agent"
	"github.com/habakkuk-ai/habakkuk/internal/agent/cases"
	"github.com/habakkuk-ai/habakkuk/internal/channel"
	"github.com/habakkuk-ai/habakkuk/internal/llm"
	"github.com/habakkuk-ai/habakkuk/internal/llm/usage"
	"github.com/habakkuk-ai/habakkuk/internal/ops/logs"
)

// SaveCaseOptions says which turn to save as a test case, and how.
type SaveCaseOptions struct {
	Session string
	Turn    int    // 1 is the first turn; 0 the latest
	Name    string // default: from the message, made unique
	Agent   string // default: the session's agent
	// LeaveOut replaces parts that still look like secrets after
	// redaction with a note instead of refusing the case.
	LeaveOut bool
	Replace  bool // overwrite a case of the same name
}

// SaveCase saves one turn of a session as a test case in the agent's
// cases folder and returns it with its path.
func (a *App) SaveCase(ctx context.Context, o SaveCaseOptions) (*cases.Case, string, error) {
	sess, err := a.Sessions.Get(ctx, o.Session)
	if err != nil {
		return nil, "", err
	}
	name := o.Agent
	if name == "" {
		name = sess.Agent
	}
	if _, ok := a.Runner.Agents[name]; !ok {
		return nil, "", fmt.Errorf("agent %q is not configured", name)
	}
	if o.Name != "" {
		if err := cases.ValidName(o.Name); err != nil {
			return nil, "", err
		}
	}
	recs, err := a.Sessions.Messages(ctx, sess.ID)
	if err != nil {
		return nil, "", err
	}
	red := logs.NewRedactor(io.Discard)
	red.Add(a.SecretValues()...)
	c, err := cases.From(sess, recs, cases.Options{
		Name: o.Name, Agent: name, Turn: o.Turn, Redact: red.Redact, LeaveOut: o.LeaveOut,
		Meta: func(jobID string) (cases.TurnMeta, bool) { return a.turnMeta(ctx, jobID) },
	})
	if err != nil {
		return nil, "", err
	}
	dir := a.Cfg.AgentDir(name)
	if o.Name == "" {
		c.Name = cases.FreeName(dir, c.Name)
	}
	path, err := cases.Write(dir, c, o.Replace)
	if err != nil {
		return nil, "", err
	}
	return c, path, nil
}

// turnMeta reads how a turn started from its job, while retention keeps
// the job.
func (a *App) turnMeta(ctx context.Context, jobID string) (cases.TurnMeta, bool) {
	j, err := a.Queue.Get(ctx, jobID)
	if err != nil || j == nil {
		return cases.TurnMeta{}, false
	}
	var p agent.TurnPayload
	if j.Decode(&p) != nil {
		return cases.TurnMeta{}, false
	}
	m := cases.TurnMeta{Tainted: p.Tainted || p.Source == agent.SourceA2A, Local: p.Local, Typed: p.Typed}
	if len(p.Origin) > 0 {
		var addr channel.Address
		if json.Unmarshal(p.Origin, &addr) == nil {
			m.Channel, m.Trust = addr.Account, addr.Trust
		} else {
			m.Channel, m.Trust = "unknown", channel.TrustGuest
		}
	}
	return m, true
}

// RunCasesOptions says which cases to run, and on which model.
type RunCasesOptions struct {
	Agent string
	Names []string // default: every case of the agent
	Model string   // "<provider>/<model>" in place of the agent's chain
}

// ErrNoCases means the agent has no saved cases.
var ErrNoCases = errors.New("no test cases")

// RunCases replays an agent's cases against it as it is now. A spending
// limit stops the run: the cases after it are not run.
func (a *App) RunCases(ctx context.Context, o RunCasesOptions) ([]*cases.Result, error) {
	spec, ok := a.Runner.Agents[o.Agent]
	if !ok {
		return nil, fmt.Errorf("agent %q is not configured", o.Agent)
	}
	dir := a.Cfg.AgentDir(o.Agent)
	names := o.Names
	if len(names) == 0 {
		var err error
		if names, err = cases.Names(dir); err != nil {
			return nil, err
		}
		if len(names) == 0 {
			return nil, fmt.Errorf("%w for %s: save one with hk cases save SESSION, or /case save in a chat", ErrNoCases, o.Agent)
		}
	}
	list := make([]*cases.Case, 0, len(names))
	for _, n := range names {
		c, err := cases.Load(dir, n)
		if err != nil {
			return nil, err
		}
		c.Agent = o.Agent
		list = append(list, c)
	}
	rt, err := a.caseRuntime(spec, o.Model)
	if err != nil {
		return nil, err
	}
	if a.Budget != nil {
		if be := a.Budget.Blocked(o.Agent); be != nil {
			return nil, be
		}
	}
	var out []*cases.Result
	for _, c := range list {
		res := rt.Run(ctx, c)
		out = append(out, res)
		if res.Budget || ctx.Err() != nil {
			break
		}
	}
	return out, nil
}

// caseRuntime is the agent as it is now, for replaying cases: its spec,
// models, prompt, policy and skills, with tools that never run.
func (a *App) caseRuntime(spec *agent.Spec, model string) (*cases.Runtime, error) {
	rt := &cases.Runtime{
		Spec: spec, Models: a.Runner.Models, Tools: a.Tools, Snapshot: a.Runner.Snapshot, Policy: a.Runner.Policy,
		ProjectTrust: a.Runner.ProjectTrust, RouteJudge: a.Runner.Judge, Location: a.Runner.Location, Log: a.Log,
		Live: a.liveCaseTools(),
		Cost: a.sessionCost,
	}
	chain := spec.Chain
	if model != "" {
		ref, err := a.Cfg.ResolveModel(model)
		if err != nil {
			return nil, err
		}
		rt.Model = &llm.Target{Endpoint: ref.Provider, Model: ref.Model}
		chain = []llm.Target{*rt.Model}
	}
	if a.Judge != nil {
		rt.Graders = append(rt.Graders, cases.JudgeGrader{Client: a.Judge})
	}
	rt.Graders = append(rt.Graders, cases.ModelGrader{Models: a.Runner.Models, Chain: chain})
	return rt, nil
}

// liveCaseTools serve skill_view and skill_file from the skills as they
// are now, so a skill changed since the recording is what a replay sees.
// Neither marks the skill used.
func (a *App) liveCaseTools() map[string]cases.LiveTool {
	if a.Skills == nil {
		return nil
	}
	type in struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	return map[string]cases.LiveTool{
		"skill_view": func(_ context.Context, agentName string, input json.RawMessage) (string, error) {
			var v in
			if err := json.Unmarshal(input, &v); err != nil {
				return "", fmt.Errorf("invalid input: %w", err)
			}
			_, text, err := a.Skills.ViewText(agentName, v.Name)
			return text, err
		},
		"skill_file": func(_ context.Context, agentName string, input json.RawMessage) (string, error) {
			var v in
			if err := json.Unmarshal(input, &v); err != nil {
				return "", fmt.Errorf("invalid input: %w", err)
			}
			return a.Skills.ReadFile(agentName, v.Name, v.Path)
		},
	}
}

// sessionCost prices a session's recorded model calls.
func (a *App) sessionCost(ctx context.Context, session string) (float64, bool) {
	if a.Usage == nil || a.Pricer == nil {
		return 0, false
	}
	calls, err := a.Usage.Calls(ctx, usage.Filter{Session: session})
	if err != nil {
		return 0, false
	}
	total, priced := 0.0, true
	for _, c := range calls {
		v, ok := a.Pricer.Cost(c)
		total += v
		priced = priced && ok
	}
	return total, priced
}

// CaseCount is how many saved test cases an agent has.
func (a *App) CaseCount(agentName string) int {
	return cases.Count(a.Cfg.AgentDir(agentName))
}

// caseCommand is /case save [name]: save the chat's latest turn.
func (a *App) caseCommand(ctx context.Context, session, arg string) string {
	usageText := "Usage: /case save [name] saves this chat's latest turn as a test case."
	fields := strings.Fields(arg)
	if len(fields) == 0 || len(fields) > 2 || strings.ToLower(fields[0]) != "save" {
		return usageText
	}
	o := SaveCaseOptions{Session: session}
	if len(fields) == 2 {
		o.Name = strings.ToLower(fields[1])
	}
	c, path, err := a.SaveCase(ctx, o)
	if err != nil {
		return "Couldn't save a test case: " + err.Error()
	}
	if rel, err := filepath.Rel(a.Cfg.Home, path); err == nil {
		path = filepath.ToSlash(rel)
	}
	return fmt.Sprintf("Saved test case %s (%d tool calls) to %s. Edit its expectations there, then run: hk cases run -agent %s %s",
		c.Name, len(c.Calls), path, c.Agent, c.Name)
}
