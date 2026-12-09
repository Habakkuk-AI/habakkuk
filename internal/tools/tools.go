// Package tools holds Habakkuk's tool registry, permission policy and the
// built-in tools. Every tool declares its risk; the registry decides whether a
// call runs, needs approval, or is denied, before the tool sees the input.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/core/store"
	"github.com/habakkuk-ai/habakkuk/internal/llm"
)

type Risk int

const (
	RiskRead    Risk = iota // reads local state
	RiskWrite               // changes files
	RiskNetwork             // reaches the network
	RiskExec                // runs arbitrary programs
)

type Mode string

const (
	ModeReadOnly  Mode = "read-only"
	ModeAsk       Mode = "ask"
	ModeWorkspace Mode = "workspace"
	ModeFull      Mode = "full"
)

type Tool interface {
	Spec() llm.ToolSpec
	Risk() Risk
	// Run executes the call. Errors are returned to the model as error results.
	Run(ctx context.Context, env *Env, input json.RawMessage) (string, error)
}

// PathTool is implemented by tools that act on one path, so the policy can
// allow writes inside the workspace without asking.
type PathTool interface {
	TargetPath(input json.RawMessage) (string, error)
}

// OwnStateTool marks write tools that only change the agent's own state under
// $HABAKKUK_HOME/agents/<agent> (its memory and skills), never the user's
// files, so workspace mode lets them run without asking.
type OwnStateTool interface {
	OwnState()
}

// PathsTool is implemented by tools that act on several paths (apply_patch).
// Workspace mode allows the call without asking only when every path is
// inside the workspace.
type PathsTool interface {
	TargetPaths(input json.RawMessage) ([]string, error)
}

// Mutator is implemented by tools that may change files in the workspace.
// The first such call in a turn snapshots the workspace (Env.Checkpoints).
type Mutator interface {
	Mutates(env *Env, input json.RawMessage) bool
}

// LocalFileTool marks tools that write local files. They are refused when
// the agent's commands run on a remote host, where those files are not.
type LocalFileTool interface {
	WritesLocalFiles()
}

// ConfirmTool is implemented by tools whose calls sometimes need a human's
// approval whatever the mode, full included: computer actions on the apps
// in computer.confirm_apps. Confirm returns the reason, or "" when the call
// follows the mode as usual. A reviewer cannot approve such a call alone.
type ConfirmTool interface {
	Confirm(ctx context.Context, env *Env, input json.RawMessage) string
}

// Checkpointer snapshots an agent's workspace so a turn's changes can be
// rolled back. Failures are its own to log; a call never fails over one.
type Checkpointer interface {
	Checkpoint(ctx context.Context, env *Env)
}

type ApprovalRequest struct {
	Tool    string
	Summary string
	Input   json.RawMessage
	// For reviewers: the session, the task the agent is working on (the
	// turn's user message) and its workspace.
	Session   string
	Task      string
	Workspace string
	// Review is the reviewer's reason when it handed the call to a human.
	Review string
	// Tainted: the turn has read content from outside (a web page, an
	// email). Shortcuts in review are off for such calls.
	Tainted bool
	// Cause says why a human is asked, for approvers that explain it in
	// their own words (a chat prompt); "" is the permission mode.
	Cause Cause
	// Agent is the agent that makes the call.
	Agent string
	// Rule is what "Always allow" would save for this call (allow.go);
	// nil when the call cannot get one, and then only allow once or deny
	// is offered.
	Rule *Rule
}

// Decision is a person's answer to an approval request.
type Decision int

const (
	DecisionDeny   Decision = iota
	DecisionOnce            // allow this call
	DecisionAlways          // allow it, and save req.Rule for the agent
)

// Decider is implemented by approvers that offer "Always allow" as well
// as allow once and deny (chats). Approvers that do not are asked with
// Approve, and a yes allows the call once.
type Decider interface {
	Decide(ctx context.Context, req ApprovalRequest) (Answer, error)
}

// Answer is a person's decision and who gave it ("7 (Sam)").
type Answer struct {
	Decision Decision
	By       string
}

// Cause is why a call needs a human's approval.
type Cause string

const (
	CauseTainted Cause = "tainted" // the turn read outside content, so the risky capabilities need a human
	CauseChannel Cause = "channel" // the turn came from a messaging channel that may not use the capability unasked
	CauseConfirm Cause = "confirm" // the tool always asks for this call (ConfirmTool)
	CauseGuest   Cause = "guest"   // a guest asked for it, so the owner is asked in the agent's home chat
)

// Approver decides calls the mode does not allow outright. Unattended runs
// have no approver, and such calls are denied. An approver that finds no one
// to ask returns ErrNoApprover.
type Approver interface {
	Approve(ctx context.Context, req ApprovalRequest) (bool, error)
}

// ErrNoApprover means there is nobody to ask in this run.
var ErrNoApprover = errors.New("no one is attending this run")

// Approvals says who decides calls that need approval.
type Approvals string

const (
	ApproveHuman             Approvals = "human"               // the attached client or chat (default)
	ApproveReviewer          Approvals = "reviewer"            // a model alone; unsure means deny
	ApproveReviewerThenHuman Approvals = "reviewer_then_human" // a model, then a human when it is unsure
)

// Verdict is a reviewer's decision.
type Verdict string

const (
	VerdictAllow Verdict = "allow"
	VerdictDeny  Verdict = "deny"
	VerdictAsk   Verdict = "ask" // unsure, or its answer was unusable
)

type Review struct {
	Verdict Verdict
	Reason  string
}

// Reviewer judges a call in place of, or before, a human. It never fails:
// anything it cannot decide is VerdictAsk.
type Reviewer interface {
	Review(ctx context.Context, req ApprovalRequest) Review
}

type Env struct {
	Agent     string
	Session   string // the session the call runs in
	Workspace string
	Mode      Mode
	Approver  Approver
	Approvals Approvals // who approves; empty means ApproveHuman
	Reviewer  Reviewer  // used when Approvals names the reviewer
	Task      string    // the user message the turn works on, for the reviewer
	Blobs     *store.Blobs
	BlobDir   string
	// Files, when set, is where read_file, write_file and edit_file read
	// and write text, in place of the local disk: an editor client serves
	// its open buffers, unsaved edits included.
	Files Files

	// Backend runs exec and background processes; nil runs them here.
	Backend Backend
	// Procs tracks background processes; nil disables background exec.
	Procs *Procs
	// Checkpoints snapshots the workspace before a call that may change it.
	// Wrap it with OncePerTurn so a turn takes one snapshot.
	Checkpoints Checkpointer
	// Taint is set once external content enters the turn; nil never is.
	Taint *Taint
	// AllowPrivateURLs lets fetch_url reach loopback, private, link-local
	// and metadata addresses (config tools.allow_private_urls).
	AllowPrivateURLs bool
	// Policy is what this turn may do with the risky capabilities, from
	// where it came from (policy.go); nil is a turn started on this
	// machine.
	Policy *Policy
	// Rules are the agent's approval rules ("always allow", allow.go);
	// nil means none, and "Always allow" is not offered.
	Rules RuleSet
	// RulesOff: approval rules never answer for this kind of turn: it is
	// not a message the owner typed just now, one to one or on this
	// machine, or it is tainted (agent.limitRules).
	RulesOff bool
	// RulesPaused: outside content entered this turn another way than a
	// tool (a chat note from a tainted turn, a paused parent), so rules
	// wait for the owner's next message, and work this turn sets up is
	// marked tainted.
	RulesPaused bool
}

// Untrusted reports whether outside content may be steering this turn: it
// is tainted, or an earlier turn of its session was and nobody has sent a
// fresh message since. Work it sets up for later (a schedule, a board
// card) carries the taint into those runs.
func (e *Env) Untrusted() bool { return e.Taint.Marked() || e.RulesPaused }

// Files reads and writes text files through a client. Paths are absolute.
type Files interface {
	ReadTextFile(ctx context.Context, path string) (string, error)
	WriteTextFile(ctx context.Context, path, content string) error
}

// checkpoint snapshots the workspace before a call that may change it.
func (e *Env) checkpoint(ctx context.Context, t Tool, input json.RawMessage) {
	if e.Checkpoints == nil {
		return
	}
	if m, ok := t.(Mutator); ok && m.Mutates(e, input) {
		e.Checkpoints.Checkpoint(ctx, e)
	}
}

// OncePerTurn wraps c so it snapshots only on its first call; concurrent
// calls wait for that one. Give each turn's Env a fresh wrapper.
func OncePerTurn(c Checkpointer) Checkpointer { return &oncePerTurn{c: c} }

type oncePerTurn struct {
	c    Checkpointer
	once sync.Once
}

func (o *oncePerTurn) Checkpoint(ctx context.Context, env *Env) {
	o.once.Do(func() { o.c.Checkpoint(ctx, env) })
}

// remote reports whether commands run somewhere the local files are not.
func (e *Env) remote() bool { return e.Backend != nil && e.Backend.Remote() }

// Resolve turns a model-supplied path into an absolute, cleaned path, relative
// to the workspace.
func (e *Env) Resolve(p string) string {
	if p == "" {
		return e.Workspace
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Clean(filepath.Join(homeDir(), p[2:]))
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(e.Workspace, p)
	}
	return filepath.Clean(p)
}

// InWorkspace reports whether abs is the workspace or inside it. The
// separator is the platform's: on Windows a path that leaves the workspace
// is "..\\x", not "../x".
func (e *Env) InWorkspace(abs string) bool {
	rel, err := filepath.Rel(e.Workspace, abs)
	return err == nil && !filepath.IsAbs(rel) && rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

type Registry struct {
	mu       sync.RWMutex
	tools    map[string]Tool
	toolsets map[string][]string
	// MaxInline is the largest result kept in the transcript; larger results
	// are saved as blobs and the model gets the head and tail plus a path.
	MaxInline int
}

func NewRegistry() *Registry {
	return &Registry{tools: map[string]Tool{}, toolsets: map[string][]string{}, MaxInline: 30000}
}

func (r *Registry) Register(toolset string, t Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := t.Spec().Name
	if _, dup := r.tools[name]; dup {
		panic("tools: duplicate tool " + name)
	}
	r.tools[name] = t
	r.toolsets[toolset] = append(r.toolsets[toolset], name)
}

// RegisterOrReplace adds t to the toolset, or swaps in t for the tool of the
// same name. It is for tools discovered at run time (MCP servers), which can
// come up late or reconnect; built-ins use Register.
func (r *Registry) RegisterOrReplace(toolset string, t Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := t.Spec().Name
	r.tools[name] = t
	if !slices.Contains(r.toolsets[toolset], name) {
		r.toolsets[toolset] = append(r.toolsets[toolset], name)
	}
}

// Lookup returns the registered tool of that name.
func (r *Registry) Lookup(name string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[name]
	return t, ok
}

// Toolsets returns a copy of every toolset and the names of its tools, in
// the order they were registered.
func (r *Registry) Toolsets() map[string][]string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string][]string, len(r.toolsets))
	for ts, names := range r.toolsets {
		out[ts] = slices.Clone(names)
	}
	return out
}

// Specs returns the tools in the given toolsets, sorted by name so the
// request prefix (and therefore the prompt cache) is stable.
func (r *Registry) Specs(toolsets []string) []llm.ToolSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	seen := map[string]bool{}
	var names []string
	for _, ts := range toolsets {
		for _, n := range r.toolsets[ts] {
			if !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		}
	}
	sort.Strings(names)
	specs := make([]llm.ToolSpec, 0, len(names))
	for _, n := range names {
		specs = append(specs, r.tools[n].Spec())
	}
	return specs
}

type callIDKey struct{}

// WithCallID returns a context carrying the id of the tool call being run.
func WithCallID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, callIDKey{}, id)
}

type runTimeKey struct{}

// runTime is one call's timing: how long its Run took, less the time it
// spent waiting for an approval or a reviewer inside Run.
type runTime struct {
	ran    *time.Duration
	mu     sync.Mutex
	waited time.Duration
}

// WithRunTime returns a context under which Execute records how long the
// tool itself ran: only its Run, not the approval or hooks before it, nor
// an approval it asks for while it runs (through TimedApprover and
// TimedReviewer).
func WithRunTime(ctx context.Context) (context.Context, *time.Duration) {
	d := new(time.Duration)
	return context.WithValue(ctx, runTimeKey{}, &runTime{ran: d}), d
}

// waiting adds time a call spent waiting on someone to its run's timing.
func waiting(ctx context.Context, d time.Duration) {
	if rt, ok := ctx.Value(runTimeKey{}).(*runTime); ok {
		rt.mu.Lock()
		rt.waited += d
		rt.mu.Unlock()
	}
}

// TimedApprover wraps an approver so time spent waiting for an answer is
// not counted as the tool's own run time. Nil stays nil. The wrapper keeps
// the approver's optional interfaces, Decider ("Always allow") and Asker
// (a terminal's questions), and adds neither when it lacks them, since
// callers look for them with type assertions.
func TimedApprover(a Approver) Approver {
	if a == nil {
		return nil
	}
	if _, ok := a.(interface{ timed() }); ok {
		return a
	}
	t := timedApprover{a}
	d, isD := a.(Decider)
	k, isK := a.(Asker)
	switch {
	case isD && isK:
		return timedDeciderAsker{t, timedDecider{t, d}, timedAsker{t, k}}
	case isD:
		return timedDecider{t, d}
	case isK:
		return timedAsker{t, k}
	}
	return t
}

type timedApprover struct{ Approver }

func (timedApprover) timed() {}

func (t timedApprover) Approve(ctx context.Context, req ApprovalRequest) (bool, error) {
	start := time.Now()
	defer func() { waiting(ctx, time.Since(start)) }()
	return t.Approver.Approve(ctx, req)
}

type timedDecider struct {
	timedApprover
	d Decider
}

func (t timedDecider) Decide(ctx context.Context, req ApprovalRequest) (Answer, error) {
	start := time.Now()
	defer func() { waiting(ctx, time.Since(start)) }()
	return t.d.Decide(ctx, req)
}

type timedAsker struct {
	timedApprover
	k Asker
}

func (t timedAsker) Ask(ctx context.Context, questions []Question) (string, error) {
	start := time.Now()
	defer func() { waiting(ctx, time.Since(start)) }()
	return t.k.Ask(ctx, questions)
}

type timedDeciderAsker struct {
	timedApprover
	dec timedDecider
	ask timedAsker
}

func (t timedDeciderAsker) Decide(ctx context.Context, req ApprovalRequest) (Answer, error) {
	return t.dec.Decide(ctx, req)
}

func (t timedDeciderAsker) Ask(ctx context.Context, questions []Question) (string, error) {
	return t.ask.Ask(ctx, questions)
}

// TimedReviewer does the same for an approval reviewer.
func TimedReviewer(r Reviewer) Reviewer {
	if r == nil {
		return nil
	}
	if _, ok := r.(timedReviewer); ok {
		return r
	}
	return timedReviewer{r}
}

type timedReviewer struct{ Reviewer }

func (t timedReviewer) Review(ctx context.Context, req ApprovalRequest) Review {
	start := time.Now()
	defer func() { waiting(ctx, time.Since(start)) }()
	return t.Reviewer.Review(ctx, req)
}

// CallID is the id of the tool call being run, or "". Tools with side
// effects derive idempotency keys from it.
func CallID(ctx context.Context) string {
	id, _ := ctx.Value(callIDKey{}).(string)
	return id
}

// Execute runs one tool call and always returns a tool_result block; failures
// become error results the model can read and react to.
func (r *Registry) Execute(ctx context.Context, env *Env, call llm.Block) llm.Block {
	ctx = WithCallID(ctx, call.ToolUseID)
	res := llm.Block{Type: llm.ToolResult, ToolUseID: call.ToolUseID}
	r.mu.RLock()
	t, ok := r.tools[call.ToolName]
	r.mu.RUnlock()
	if !ok {
		res.IsError, res.Text = true, fmt.Sprintf("unknown tool %q", call.ToolName)
		return res
	}
	if len(call.Input) == 0 || !json.Valid(call.Input) {
		res.IsError, res.Text = true, "tool input was not valid JSON (possibly truncated); send the call again"
		return res
	}
	if err := hardlineCheck(t, call.Input); err != nil {
		res.IsError, res.Text = true, err.Error()
		return res
	}
	if _, ok := t.(LocalFileTool); ok && env.remote() {
		res.IsError, res.Text = true, fmt.Sprintf("%s is not available: this agent's commands run on %s, so local file writes would not reach them; change files there with exec", call.ToolName, env.Backend.Describe())
		return res
	}
	note, err := r.authorize(ctx, env, t, call)
	if err != nil {
		res.IsError, res.Text = true, err.Error()
		return res
	}
	env.checkpoint(ctx, t, call.Input)
	before := env.Taint.Marked()
	if rt, ok := ctx.Value(runTimeKey{}).(*runTime); ok {
		rt.mu.Lock()
		rt.waited = 0 // approvals before Run are outside its time already
		rt.mu.Unlock()
	}
	start := time.Now()
	out, err := t.Run(ctx, env, call.Input)
	if rt, ok := ctx.Value(runTimeKey{}).(*runTime); ok {
		rt.mu.Lock()
		*rt.ran = max(time.Since(start)-rt.waited, 0)
		rt.mu.Unlock()
	}
	if taints(t) {
		env.Taint.Mark()
	}
	// A tool that marked the turn itself (session_search reading imported
	// history) is recorded on its result, for restoreTaint.
	res.Tainted = taints(t) || !before && env.Taint.Marked()
	if err != nil {
		res.IsError = true
		if out != "" {
			out += "\n"
		}
		out += "error: " + err.Error()
	}
	res.Text = r.budget(env, out)
	if note != "" {
		res.Text += "\n\n" + note
	}
	return res
}

var ErrDenied = errors.New("denied by permission policy")

// authorize returns nil when the call may run. A call the reviewer allowed
// also gets a note for its result, so the transcript records why it ran.
func (r *Registry) authorize(ctx context.Context, env *Env, t Tool, call llm.Block) (string, error) {
	risk := t.Risk()
	if risk == RiskWrite {
		if err := lockedWrite(env, t, call); err != nil {
			return "", err
		}
		if err := instructionWrite(env, t, call); err != nil {
			return "", err
		}
	}
	var confirm string
	if ct, ok := t.(ConfirmTool); ok {
		confirm = ct.Confirm(ctx, env, call.Input)
	}
	if confirm == "" {
		// The agent's instruction files and saved rules: a person decides,
		// in every mode (allow.go).
		confirm = guardedWrite(env, t, call)
	}
	if cp := r.capability(ctx, env, t, call); cp != "" {
		// A note written to one of the agent's trusted folders is not held
		// for approval because the turn came from a chat or read outside
		// content (trusted.go); the mode still decides.
		trusted := false
		if cp == CapWrite && confirm == "" {
			var err error
			if trusted, err = trustedWrite(env, t, call); err != nil {
				return "", err
			}
		}
		if trusted {
			switch env.Mode {
			case ModeWorkspace, ModeFull:
				return "", nil
			}
		} else if note, handled, err := gate(ctx, env, t, cp, risk, call, confirm); handled {
			return note, err
		}
	}
	if confirm == "" && (risk == RiskRead || env.Mode == ModeFull) {
		return "", nil
	}
	if env.Mode == ModeReadOnly {
		return "", fmt.Errorf("%w: %s is not allowed in read-only mode", ErrDenied, call.ToolName)
	}
	if confirm != "" {
		return confirmByHuman(ctx, env, call, confirm, CauseConfirm)
	}
	if env.Mode == ModeWorkspace {
		switch risk {
		case RiskNetwork:
			return "", nil
		case RiskWrite:
			if _, ok := t.(OwnStateTool); ok {
				return "", nil
			}
			if pt, ok := t.(PathTool); ok {
				if p, err := pt.TargetPath(call.Input); err == nil && env.InWorkspace(env.Resolve(p)) {
					return "", nil
				}
			}
			if pt, ok := t.(PathsTool); ok {
				ps, err := pt.TargetPaths(call.Input)
				if err != nil {
					return "", err // malformed input: nothing to approve
				}
				if len(ps) > 0 && allIn(env, ps) {
					return "", nil
				}
			}
		}
	}
	if rule, ok := coveredByRule(env, t, call); ok {
		return rule.Note(), nil
	}
	return Ask(ctx, env, ApprovalRequest{Tool: call.ToolName, Summary: summarize(call.Input), Input: call.Input,
		Rule: ProposeRule(env, t, call)})
}

// Ask puts a call to whoever approves this run's calls: the reviewer model
// and then a human, as env.Approvals says. It returns nil when the call
// may go ahead, with a note for the result when the reviewer allowed it.
// Tools that gate their own actions (node_invoke) use it directly.
func Ask(ctx context.Context, env *Env, req ApprovalRequest) (string, error) {
	req.Session, req.Task, req.Workspace, req.Agent = env.Session, env.Task, env.Workspace, env.Agent
	req.Tainted = env.Taint.Marked()
	if !rulesApply(env) {
		req.Rule = nil
	}
	unattended := fmt.Errorf("%w: %s needs approval and no one is attending this run; a yes typed in another chat cannot reach this call, "+
		"so work inside the workspace, or tell the owner that giving this agent (or the one that handed it the work) a home chat lets it ask there", ErrDenied, req.Tool)
	if (env.Approvals == ApproveReviewer || env.Approvals == ApproveReviewerThenHuman) && env.Reviewer != nil {
		rv := env.Reviewer.Review(ctx, req)
		switch rv.Verdict {
		case VerdictAllow:
			return "[approved by the reviewer: " + rv.Reason + "]", nil
		case VerdictDeny:
			return "", fmt.Errorf("%w: the reviewer denied %s: %s (find a safer way, or ask the user)", ErrDenied, req.Tool, rv.Reason)
		}
		if env.Approvals == ApproveReviewer {
			return "", fmt.Errorf("%w: the reviewer would not approve %s on its own (%s) and no human reviews this agent's calls (approvals: reviewer); "+
				"a yes typed in a chat cannot reach this call, so work inside the workspace, or tell the owner that approvals: reviewer_then_human lets it ask them", ErrDenied, req.Tool, rv.Reason)
		}
		req.Review = rv.Reason
	}
	if env.Approver == nil {
		return "", unattended
	}
	a, err := decide(ctx, env.Approver, req)
	if errors.Is(err, ErrNoApprover) {
		return "", unattended
	}
	if err != nil {
		return "", err
	}
	switch a.Decision {
	case DecisionDeny:
		return "", fmt.Errorf("%w: the user declined %s", ErrDenied, req.Tool)
	case DecisionAlways:
		return saveRule(env, req, a.By), nil
	}
	return ApprovedNote, nil
}

// ApprovedNote ends the result of a call a person allowed once, so the
// transcript records that approval was asked and given (test cases replay
// it; see internal/agent/cases).
const ApprovedNote = "[approved by the user]"

// decide asks an approver, with "Always allow" when it offers it.
func decide(ctx context.Context, a Approver, req ApprovalRequest) (Answer, error) {
	if d, ok := a.(Decider); ok && req.Rule != nil {
		return d.Decide(ctx, req)
	}
	req.Rule = nil
	ok, err := a.Approve(ctx, req)
	if ok {
		return Answer{Decision: DecisionOnce}, err
	}
	return Answer{Decision: DecisionDeny}, err
}

// saveRule keeps the rule a person chose "Always allow" for, and returns
// the note for the call's result. The rule is checked again here: a
// tainted or guest turn never saves one, whatever the approver said. It
// applies where it was saved: in this chat, or on this machine.
func saveRule(env *Env, req ApprovalRequest, by string) string {
	if req.Rule == nil || !rulesApply(env) || (req.Rule.Tool == "exec" && !execRulesAllowed(env)) {
		return ""
	}
	r := *req.Rule
	r.Place, r.SavedBy, r.Source = turnPlace(env), by, "chat"
	if r.Place == PlaceLocal {
		r.Source = "local"
	}
	saved, err := env.Rules.Save(r)
	if err != nil {
		return "[approved once; saving the always-allow rule failed: " + err.Error() + "]"
	}
	return "[approved, and saved an always-allow rule (" + saved.ID + "): " + saved.String() + "]"
}

// confirmByHuman asks the attached human about a call a ConfirmTool marked;
// no mode, and no reviewer, allows it alone. A yes returns ApprovedNote.
func confirmByHuman(ctx context.Context, env *Env, call llm.Block, why string, cause Cause) (string, error) {
	unattended := fmt.Errorf("%w: %s needs a human's approval (%s) and no one is attending this run", ErrDenied, call.ToolName, why)
	declined := fmt.Errorf("%w: the user declined %s", ErrDenied, call.ToolName)
	if cause == CauseGuest {
		unattended = fmt.Errorf("%w: %s needs the owner's approval (%s) and the owner could not be asked; tell the user the owner has to do this", ErrDenied, call.ToolName, why)
		declined = fmt.Errorf("%w: the owner declined %s or did not answer in time; tell the user", ErrDenied, call.ToolName)
	}
	if env.Approver == nil {
		return "", unattended
	}
	// No rule is offered: these calls need a person every time.
	ok, err := env.Approver.Approve(ctx, ApprovalRequest{Tool: call.ToolName, Summary: "[" + why + "] " + summarize(call.Input),
		Input: call.Input, Session: env.Session, Task: env.Task, Workspace: env.Workspace, Review: why, Cause: cause,
		Tainted: env.Taint.Marked(), Agent: env.Agent})
	switch {
	case errors.Is(err, ErrNoApprover):
		return "", unattended
	case err != nil:
		return "", err
	case !ok:
		return "", declined
	}
	return ApprovedNote, nil
}

func (r *Registry) budget(env *Env, out string) string {
	if len(out) <= r.MaxInline || env.Blobs == nil {
		return out
	}
	ref, err := env.Blobs.Put([]byte(out))
	if err != nil {
		return out[:r.MaxInline] + "\n[output truncated]"
	}
	id := strings.TrimPrefix(ref, "sha256:")
	path := filepath.Join(env.BlobDir, id[:2], id)
	half := r.MaxInline / 2
	return fmt.Sprintf("%s\n\n[... %d characters omitted; full output saved at %s, read it with read_file using offset/limit ...]\n\n%s",
		out[:half], len(out)-2*half, path, out[len(out)-half:])
}

func allIn(env *Env, paths []string) bool {
	for _, p := range paths {
		if !env.InWorkspace(env.Resolve(p)) {
			return false
		}
	}
	return true
}

func summarize(input json.RawMessage) string {
	s := string(input)
	if len(s) > 400 {
		s = s[:400] + "..."
	}
	return s
}
