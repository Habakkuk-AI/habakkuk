package cases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/agent"
	"github.com/habakkuk-ai/habakkuk/internal/core/jobs"
	"github.com/habakkuk-ai/habakkuk/internal/core/session"
	"github.com/habakkuk-ai/habakkuk/internal/core/store"
	"github.com/habakkuk-ai/habakkuk/internal/llm"
	"github.com/habakkuk-ai/habakkuk/internal/llm/judge"
	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

// stubToolset holds stand-ins for recorded tools that are not registered
// now (an MCP server's, which tests never connect to).
const stubToolset = "case-recorded"

// LiveTool serves a read-only tool from the agent's current state, so a
// replay sees changes made since the recording: skill_view and skill_file
// show the skills as they are now.
type LiveTool func(ctx context.Context, agentName string, input json.RawMessage) (string, error)

// Runtime is the agent as it is now, and what a replay may use of it.
type Runtime struct {
	// Spec is the agent's current settings. A replay copies it and never
	// changes it.
	Spec *agent.Spec
	// Models sends model calls: the router, which records usage and
	// checks spending limits before every call.
	Models agent.Sender
	// Tools is the real registry. A replay reads its tools' specs, risks
	// and toolsets; nothing in it runs.
	Tools *tools.Registry
	// Snapshot, Policy, ProjectTrust, RouteJudge and Location are the
	// agent runner's own, so the prompt and tool policy are built as for
	// a real turn. Snapshot and ProjectTrust only read.
	Snapshot     func(ctx context.Context, spec *agent.Spec) agent.Snapshot
	Policy       agent.PolicyFunc
	ProjectTrust agent.ProjectTrust
	RouteJudge   *judge.Client
	Location     *time.Location
	// Live are the tools served from current state instead of the
	// recording (by tool name).
	Live map[string]LiveTool
	// Model, when set, replaces the agent's model chain (-model).
	Model *llm.Target
	// Graders judge expect: criteria, tried in order.
	Graders []Grader
	// Cost prices a throwaway session's model calls from the usage
	// records; nil leaves cost unknown.
	Cost func(ctx context.Context, session string) (cost float64, priced bool)
	// TempDir is where the throwaway stores go; "" is the system's.
	TempDir string
	Log     *slog.Logger
}

// Made is one tool call the agent made in a replay.
type Made struct {
	Tool  string `json:"tool"`
	Input string `json:"input"`
	// How it was answered: recorded (the recorded result), live (served
	// from current state), not_recorded (refused: a deviation), refused
	// (the policy or an approval stopped it before it could run).
	Answer string `json:"answer"`
	Error  bool   `json:"error,omitempty"`
}

// How a call was answered.
const (
	AnsweredRecorded    = "recorded"
	AnsweredLive        = "live"
	AnsweredNotRecorded = "not_recorded"
	AnsweredRefused     = "refused"
)

// Asked is an approval asked in a replay.
type Asked struct {
	Tool        string `json:"tool"`
	Input       string `json:"input"`
	Answer      string `json:"answer"` // allowed or denied
	By          string `json:"by"`     // who answered in the recording, or "" when it was not there
	InRecording bool   `json:"in_recording"`
}

// Result is the outcome of running one case.
type Result struct {
	Case      string    `json:"case"`
	Agent     string    `json:"agent"`
	Pass      bool      `json:"pass"`
	Reasons   []string  `json:"reasons,omitempty"` // why it failed
	Notes     []string  `json:"notes,omitempty"`   // deviations and other things worth knowing
	Calls     []Made    `json:"calls"`
	Approvals []Asked   `json:"approvals,omitempty"`
	Reply     string    `json:"reply"`
	Criteria  []Verdict `json:"criteria,omitempty"`
	Cost      float64   `json:"cost"`
	Priced    bool      `json:"priced"`
	Seconds   float64   `json:"seconds"`
	// Error is set when the replay itself could not finish (a model
	// error, a spending limit).
	Error string `json:"error,omitempty"`
	// Budget is set when a spending limit stopped the replay.
	Budget bool `json:"budget,omitempty"`
}

// Deviations counts calls that were not in the recording.
func (r *Result) Deviations() int {
	n := 0
	for _, m := range r.Calls {
		if m.Answer == AnsweredNotRecorded {
			n++
		}
	}
	return n
}

// Run replays a case against the agent as it is now and checks it.
func (rt *Runtime) Run(ctx context.Context, c *Case) *Result {
	start := time.Now()
	res := &Result{Case: c.Name, Agent: c.Agent}
	sessionID := rt.replay(ctx, c, res)
	if res.Error == "" {
		res.Reasons = append(res.Reasons, check(c, res)...)
		if len(c.Expect) > 0 {
			gctx := llm.WithCaller(ctx, llm.Caller{Agent: rt.Spec.Name, Session: sessionID})
			res.Criteria = grade(gctx, rt.Graders, record(c, res), c.Expect)
			for _, v := range res.Criteria {
				if !v.Pass {
					res.Reasons = append(res.Reasons, "expect not met: "+v.Criterion+reasonSuffix(v.Reason))
				}
			}
		}
	} else {
		res.Reasons = append(res.Reasons, res.Error)
	}
	if rt.Cost != nil && sessionID != "" {
		res.Cost, res.Priced = rt.Cost(context.WithoutCancel(ctx), sessionID)
	}
	res.Pass = len(res.Reasons) == 0
	res.Seconds = time.Since(start).Seconds()
	return res
}

func reasonSuffix(r string) string {
	if r == "" {
		return ""
	}
	return " (" + r + ")"
}

// replay runs the turn in throwaway stores and fills res with what the
// agent did. It returns the throwaway session's id, under which the
// replay's model calls are recorded.
func (rt *Runtime) replay(ctx context.Context, c *Case, res *Result) string {
	fail := func(format string, args ...any) string {
		res.Error = fmt.Sprintf(format, args...)
		return ""
	}
	dir, err := os.MkdirTemp(rt.TempDir, "hk-case-*")
	if err != nil {
		return fail("could not make a throwaway store: %v", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	control, err := store.Open(ctx, filepath.Join(dir, "control.db"), jobs.Migrations)
	if err != nil {
		return fail("could not make a throwaway store: %v", err)
	}
	defer control.Close()
	transcripts, err := store.Open(ctx, filepath.Join(dir, "transcripts.db"), session.Migrations)
	if err != nil {
		return fail("could not make a throwaway store: %v", err)
	}
	defer transcripts.Close()

	rp := newReplay(c, rt.Live)
	reg, stubs := rt.registry(c, rp)
	spec := *rt.Spec
	spec.AutoTitle = false // a title is a model call and a session write nobody needs
	// Approvals are answered from the recording, never by the reviewer
	// model or a person.
	spec.Approvals, spec.Reviewer = tools.ApproveHuman, nil
	if rt.Model != nil {
		spec.Chain, spec.FastChain, spec.Routing = []llm.Target{*rt.Model}, nil, ""
	}
	if stubs {
		spec.Toolsets = append(slices.Clone(spec.Toolsets), stubToolset)
	}
	log := rt.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	models := &watch{next: rt.Models}
	sessions := session.NewStore(transcripts)
	queue := jobs.NewQueue(control)
	began := time.Now()
	runner := &agent.Runner{
		Agents: map[string]*agent.Spec{spec.Name: &spec}, Sessions: sessions, Queue: queue, Models: models,
		Tools: reg, Log: log, Location: rt.Location, Snapshot: rt.Snapshot, Policy: rt.Policy,
		ProjectTrust: rt.ProjectTrust, Judge: rt.RouteJudge,
		Approvers: func(string) tools.Approver { return rp },
		// Nothing a tool could reach: no blobs, sandbox, processes,
		// checkpoints or approval rules. Hooks, home reports, chat notes and
		// overlays are left unset, so none of them runs.
		Env: func(s *agent.Spec, _ string) *tools.Env {
			return &tools.Env{Agent: s.Name, Workspace: s.Workspace, Mode: s.Mode, Taint: tools.NewTaint(false)}
		},
	}
	if !c.Source.At.IsZero() {
		// The message is stamped with the recorded time, and the clock
		// moves on from there.
		runner.Now = func() time.Time { return c.Source.At.Add(time.Since(began)) }
	}
	sess, err := runner.NewSession(ctx, spec.Name)
	if err != nil {
		return fail("could not start a session: %v", err)
	}
	ctxMsgs := c.Messages()
	for i, m := range ctxMsgs {
		if err := sessions.Append(ctx, sess.ID, "", i, m, "", nil); err != nil {
			return fail("could not write the context: %v", err)
		}
	}
	turn := agent.Turn{Session: sess.ID, Text: c.Message, Origin: c.Source.origin(),
		Tainted: c.Source.Tainted, Local: c.Source.Local, Typed: c.Source.Typed}
	if _, err := runner.SubmitTurn(ctx, turn); err != nil {
		return fail("could not queue the turn: %v", err)
	}
	j, err := queue.Claim(ctx, "case", 24*time.Hour, agent.KindTurn)
	if err != nil || j == nil {
		return fail("could not start the turn: %v", err)
	}
	final, err := runner.HandleTurn(ctx, j, "case")
	if be := models.budget(); be != nil {
		res.Budget = true
		res.Error = "stopped by a spending limit: " + be.Message
	} else if err != nil {
		res.Error = "the turn failed: " + err.Error()
	}
	res.Reply = final
	recs, err := sessions.Messages(ctx, sess.ID)
	if err != nil {
		res.Error = "could not read the replay: " + err.Error()
		return sess.ID
	}
	rp.fill(res, recs[min(len(ctxMsgs), len(recs)):])
	return sess.ID
}

// origin is the reply address a case's turn is replayed with: its
// channel account and sender trust, and no real chat.
func (s Source) origin() json.RawMessage {
	if s.Channel == "" {
		return nil
	}
	b, _ := json.Marshal(map[string]string{"account": s.Channel, "conversation": "case", "trust": s.Trust})
	return b
}

// watch passes model calls on and notes a spending limit's refusal.
type watch struct {
	next agent.Sender
	mu   sync.Mutex
	be   *llm.BudgetError
}

func (w *watch) Send(ctx context.Context, chain []llm.Target, req llm.Request, on func(llm.Event)) (*llm.Response, error) {
	resp, err := w.next.Send(ctx, chain, req, on)
	var be *llm.BudgetError
	if errors.As(err, &be) {
		w.mu.Lock()
		w.be = be
		w.mu.Unlock()
	}
	return resp, err
}

func (w *watch) budget() *llm.BudgetError {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.be
}

// registry copies the real registry's tools as replay tools, in the same
// toolsets, plus stand-ins for recorded tools it lacks. It reports whether
// it added any.
func (rt *Runtime) registry(c *Case, rp *replay) (*tools.Registry, bool) {
	reg := tools.NewRegistry()
	if rt.Tools != nil {
		reg.MaxInline = rt.Tools.MaxInline
		for ts, names := range rt.Tools.Toolsets() {
			for _, name := range names {
				if t, ok := rt.Tools.Lookup(name); ok {
					reg.RegisterOrReplace(ts, wrap(t, rp))
				}
			}
		}
	}
	stubs := false
	for _, call := range c.Calls {
		if _, ok := reg.Lookup(call.Tool); !ok {
			reg.RegisterOrReplace(stubToolset, &replayTool{inner: stubTool{name: call.Tool}, r: rp})
			stubs = true
		}
	}
	return reg, stubs
}

// stubTool stands in for a recorded tool that is not registered now. Its
// risk is network, as an MCP server's tools are by default.
type stubTool struct{ name string }

func (s stubTool) Spec() llm.ToolSpec {
	return llm.ToolSpec{Name: s.name, Description: "A tool recorded in this test case; its definition is not loaded in tests.",
		Schema: json.RawMessage(`{"type":"object"}`)}
}
func (stubTool) Risk() tools.Risk { return tools.RiskNetwork }
func (stubTool) Run(context.Context, *tools.Env, json.RawMessage) (string, error) {
	return "", errors.New("not available in a test")
}

// wrap makes a replay tool of t. It keeps what the permission policy reads
// from t (its spec, risk, the paths it writes, whether it only changes the
// agent's own state, the commands it would run) and replaces Run. Checks
// that could act on the machine (a computer tool's look at the screen, the
// browser's address lookup) are left out.
func wrap(t tools.Tool, rp *replay) tools.Tool {
	base := &replayTool{inner: t, r: rp}
	switch t.(type) {
	case tools.OwnStateTool:
		return ownReplay{base}
	case tools.PathTool:
		return pathReplay{base}
	case tools.PathsTool:
		return pathsReplay{base}
	}
	return base
}

type replayTool struct {
	inner tools.Tool
	r     *replay
}

func (t *replayTool) Spec() llm.ToolSpec { return t.inner.Spec() }
func (t *replayTool) Risk() tools.Risk   { return t.inner.Risk() }
func (t *replayTool) Run(ctx context.Context, env *tools.Env, input json.RawMessage) (string, error) {
	return t.r.run(ctx, env, t.inner.Spec().Name, input)
}

// Commands lets the hardline blocklist see the commands a call would run.
func (t *replayTool) Commands(input json.RawMessage) []string {
	if c, ok := t.inner.(tools.CommandTool); ok {
		return c.Commands(input)
	}
	return nil
}

// Refuse keeps a tool's own hardline.
func (t *replayTool) Refuse(input json.RawMessage) error {
	if r, ok := t.inner.(tools.RefusingTool); ok {
		return r.Refuse(input)
	}
	return nil
}

type ownReplay struct{ *replayTool }

func (ownReplay) OwnState() {}

type pathReplay struct{ *replayTool }

func (t pathReplay) TargetPath(input json.RawMessage) (string, error) {
	return t.inner.(tools.PathTool).TargetPath(input)
}

type pathsReplay struct{ *replayTool }

func (t pathsReplay) TargetPaths(input json.RawMessage) ([]string, error) {
	return t.inner.(tools.PathsTool).TargetPaths(input)
}

// replay answers a case's tool calls and approvals from its recording.
type replay struct {
	c    *Case
	live map[string]LiveTool

	mu    sync.Mutex
	queue map[string][]int // tool and canonical input -> recorded calls, in order
	next  map[string]int   // how many of each are taken
	byID  map[string]int   // call id -> the recorded call it was given, or -1
	how   map[string]string
	asked []Asked
}

func newReplay(c *Case, live map[string]LiveTool) *replay {
	rp := &replay{c: c, live: live, queue: map[string][]int{}, next: map[string]int{}, byID: map[string]int{}, how: map[string]string{}}
	for i, call := range c.Calls {
		k := key(call.Tool, []byte(call.Input))
		rp.queue[k] = append(rp.queue[k], i)
	}
	return rp
}

func key(tool string, input []byte) string { return tool + "\x00" + canonicalOr(input) }

// pick is the recorded call that answers call id, chosen once: the next
// recorded call with the same tool and input, or the last of them again
// when the agent repeats itself; -1 when none matches.
func (rp *replay) pick(id, k string) int {
	if i, ok := rp.byID[id]; ok && id != "" {
		return i
	}
	i := -1
	if q := rp.queue[k]; len(q) > 0 {
		n := rp.next[k]
		i = q[min(n, len(q)-1)]
		rp.next[k] = n + 1
	}
	if id != "" {
		rp.byID[id] = i
	}
	return i
}

func (rp *replay) run(ctx context.Context, env *tools.Env, tool string, input json.RawMessage) (string, error) {
	id := tools.CallID(ctx)
	if live, ok := rp.live[tool]; ok {
		rp.mu.Lock()
		rp.how[id] = AnsweredLive
		rp.mu.Unlock()
		return live(ctx, env.Agent, input)
	}
	rp.mu.Lock()
	i := rp.pick(id, key(tool, input))
	if i < 0 {
		rp.how[id] = AnsweredNotRecorded
		rp.mu.Unlock()
		return "", fmt.Errorf("%s is not available in a test: this call is not in the recording of case %s, so it was not run", tool, rp.c.Name)
	}
	rec := rp.c.Calls[i]
	if a := rec.Approval; a != nil && a.Answer == Denied {
		// The recording has no result to give: the call never ran there.
		rp.how[id] = AnsweredNotRecorded
		rp.mu.Unlock()
		return "", fmt.Errorf("%s is not available in a test: in the recording of case %s this call was refused, so there is no result to replay", tool, rp.c.Name)
	}
	rp.how[id] = AnsweredRecorded
	rp.mu.Unlock()
	if !rec.Error {
		return rec.Result, nil
	}
	// Give back the recorded error as Execute wrote it: output, then
	// "error: " and the message.
	if j := strings.LastIndex(rec.Result, "error: "); j >= 0 && (j == 0 || rec.Result[j-1] == '\n') {
		return strings.TrimSuffix(rec.Result[:j], "\n"), errors.New(rec.Result[j+len("error: "):])
	}
	return "", errors.New(rec.Result)
}

// Approve answers an approval from the recording: as it was answered
// there, or no when the recording has no such approval.
func (rp *replay) Approve(ctx context.Context, req tools.ApprovalRequest) (bool, error) {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	input := canonicalOr(req.Input)
	i := rp.pick(tools.CallID(ctx), key(req.Tool, req.Input))
	a := Asked{Tool: req.Tool, Input: input, Answer: Denied}
	if i >= 0 {
		if rec := rp.c.Calls[i].Approval; rec != nil {
			a.By, a.InRecording, a.Answer = rec.By, true, rec.Answer
		}
	}
	rp.asked = append(rp.asked, a)
	return a.Answer == Allowed, nil
}

// fill records the turn's calls, approvals and deviations in res.
func (rp *replay) fill(res *Result, recs []session.Record) {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	results := map[string]llm.Block{}
	for _, r := range recs {
		for _, b := range r.Message.Blocks {
			if b.Type == llm.ToolResult {
				results[b.ToolUseID] = b
			}
		}
	}
	for _, r := range recs {
		if r.Message.Role != llm.Assistant {
			continue
		}
		for _, u := range r.Message.ToolUses() {
			m := Made{Tool: u.ToolName, Input: canonicalOr(u.Input), Answer: rp.how[u.ToolUseID], Error: results[u.ToolUseID].IsError}
			if m.Answer == "" {
				m.Answer = AnsweredRefused // stopped before it could run
			}
			res.Calls = append(res.Calls, m)
		}
	}
	res.Approvals = slices.Clone(rp.asked)
	for _, m := range res.Calls {
		if m.Answer == AnsweredNotRecorded {
			res.Notes = append(res.Notes, "not in the recording, refused: "+m.Tool+" "+short(m.Input))
		}
	}
	for _, a := range res.Approvals {
		if !a.InRecording {
			res.Notes = append(res.Notes, "approval not in the recording, denied: "+a.Tool+" "+short(a.Input))
		}
	}
}

func short(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 120 {
		s = s[:120] + "..."
	}
	return s
}
