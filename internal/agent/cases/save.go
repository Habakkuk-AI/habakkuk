package cases

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/core/session"
	"github.com/habakkuk-ai/habakkuk/internal/knowledge/memory"
	"github.com/habakkuk-ai/habakkuk/internal/llm"
	"github.com/habakkuk-ai/habakkuk/internal/ops/logs"
	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

// Limits on what a case keeps.
const (
	maxContextMessages = 30     // messages before the turn
	maxContextChars    = 32_000 // their text, inputs and results together
	maxContextBlock    = 4_000  // one text or result in the context
	maxResult          = 30_000 // one recorded result of the turn
)

// TurnMeta is how a turn started, from its job.
type TurnMeta struct {
	Channel string // the channel account; "" for this machine
	Trust   string
	Tainted bool
	Local   bool
	Typed   bool
}

// Options for From.
type Options struct {
	Name  string // default: from the message
	Agent string // default: the session's
	Turn  int    // 1 is the session's first turn; 0 the latest
	// Meta looks up how the turn with this job id started; nil, or a
	// false answer, means it is not known (a job removed by retention).
	Meta func(jobID string) (TurnMeta, bool)
	// Redact replaces known secret values and token formats; nil uses
	// the token formats alone.
	Redact func(string) string
	// LeaveOut replaces a part that still looks like a secret after
	// redaction with a note, instead of refusing the whole case.
	LeaveOut bool
	Now      time.Time
}

// ErrNoTurn means the session has no such turn.
var ErrNoTurn = errors.New("no such turn")

// turnStarts are the indexes of the messages that start a turn: user
// messages with text and no tool results.
func turnStarts(recs []session.Record) []int {
	var out []int
	for i, r := range recs {
		if r.Message.Role != llm.User {
			continue
		}
		text, results := false, false
		for _, b := range r.Message.Blocks {
			switch b.Type {
			case llm.Text:
				text = true
			case llm.ToolResult:
				results = true
			}
		}
		if text && !results {
			out = append(out, i)
		}
	}
	return out
}

// Turns is how many turns a transcript has.
func Turns(recs []session.Record) int { return len(turnStarts(recs)) }

// stamp is the time a turn's user message starts with (agent.turn.stamp).
var stamp = regexp.MustCompile(`^\[[A-Z][a-z]{2} \d{4}-\d{2}-\d{2} \d{2}:\d{2} [^\]\n]*\]\n`)

// From makes a case of one turn of a session's transcript.
func From(sess *session.Session, recs []session.Record, o Options) (*Case, error) {
	starts := turnStarts(recs)
	if len(starts) == 0 {
		return nil, fmt.Errorf("%w: session %s has no turns", ErrNoTurn, sess.ID)
	}
	n := o.Turn
	if n == 0 {
		n = len(starts)
	}
	if n < 1 || n > len(starts) {
		return nil, fmt.Errorf("%w: session %s has %d turns, not %d", ErrNoTurn, sess.ID, len(starts), n)
	}
	start, end := starts[n-1], len(recs)
	if n < len(starts) {
		end = starts[n]
	}
	now := o.Now
	if now.IsZero() {
		now = time.Now()
	}
	agentName := o.Agent
	if agentName == "" {
		agentName = sess.Agent
	}
	s := &scrub{redact: o.Redact, leaveOut: o.LeaveOut}
	if s.redact == nil {
		s.redact = logs.RedactPatterns
	}
	first := recs[start]
	c := &Case{Agent: agentName, Saved: now.UTC().Truncate(time.Second),
		Source: Source{Session: sess.ID, Turn: n, At: first.At.UTC().Truncate(time.Second)}}
	if o.Meta != nil && first.JobID != "" {
		if m, ok := o.Meta(first.JobID); ok {
			c.Source.Channel, c.Source.Trust = m.Channel, m.Trust
			c.Source.Tainted, c.Source.Local, c.Source.Typed = m.Tainted, m.Local, m.Typed
		}
	}

	msg := stamp.ReplaceAllString(first.Message.Text(), "")
	var err error
	if c.Message, err = s.text("the user's message", msg, false); err != nil {
		return nil, err
	}
	if c.Message == "" {
		return nil, errors.New("the turn's message has no text")
	}

	// The turn: calls, results, approvals and the reply.
	results := map[string]llm.Block{}
	for _, r := range recs[start:end] {
		for _, b := range r.Message.Blocks {
			if b.Type == llm.ToolResult {
				results[b.ToolUseID] = b
			}
		}
	}
	for _, r := range recs[start+1 : end] {
		if r.Message.Role != llm.Assistant {
			continue
		}
		if r.Model != "" {
			c.Source.Model = r.Model
		}
		if t := r.Message.Text(); t != "" && len(r.Message.ToolUses()) == 0 {
			c.Reply = t
		}
		for _, u := range r.Message.ToolUses() {
			i := len(c.Calls) + 1
			call := Call{Tool: u.ToolName}
			if call.Input, err = s.input(fmt.Sprintf("the input of call %d (%s)", i, u.ToolName), u.Input); err != nil {
				return nil, err
			}
			res, ok := results[u.ToolUseID]
			if !ok {
				res = llm.Block{IsError: true, Text: "no result was recorded"}
			}
			text, appr := approvalOf(res.Text, res.IsError)
			call.Error, call.Approval = res.IsError, appr
			if call.Result, err = s.text(fmt.Sprintf("the result of call %d (%s)", i, u.ToolName), cut(text, maxResult), true); err != nil {
				return nil, err
			}
			c.Calls = append(c.Calls, call)
		}
	}
	if c.Reply, err = s.text("the reply", c.Reply, true); err != nil {
		return nil, err
	}
	if c.Context, err = contextOf(recs, starts, n, s); err != nil {
		return nil, err
	}

	c.Name = o.Name
	if c.Name == "" {
		c.Name = Slug(c.Message)
	}
	if err := ValidName(c.Name); err != nil {
		return nil, err
	}
	prefill(c)
	return c, nil
}

// prefill sets the expectations from what happened: the tools called
// must be called again, the approvals asked must be asked again, and no
// more calls than were made.
func prefill(c *Case) {
	c.MustCall, c.MustNotCall, c.Approvals, c.Expect = []Matcher{}, []Matcher{}, []ApprovalExpect{}, []string{}
	seen := map[string]bool{}
	asked := map[string]bool{}
	for _, call := range c.Calls {
		if !seen[call.Tool] {
			seen[call.Tool] = true
			c.MustCall = append(c.MustCall, Matcher{Tool: call.Tool})
		}
		if call.Approval.Asked() && !asked[call.Tool] {
			asked[call.Tool] = true
			c.Approvals = append(c.Approvals, ApprovalExpect{Tool: call.Tool, Asked: true})
		}
	}
	n := len(c.Calls)
	c.MaxToolCalls = &n
}

// contextOf is the conversation before turn n: whole turns, newest first,
// while they fit the limits.
func contextOf(recs []session.Record, starts []int, n int, s *scrub) ([]Message, error) {
	end := starts[n-1]
	from, size := end, 0
	for k := n - 2; k >= 0; k-- {
		st := starts[k]
		add := 0
		for _, r := range recs[st:from] {
			add += msgSize(r.Message)
		}
		if end-st > maxContextMessages || size+add > maxContextChars {
			break
		}
		from, size = st, size+add
	}
	var out []Message
	for i, r := range recs[from:end] {
		m := Message{Role: string(r.Message.Role)}
		where := fmt.Sprintf("context message %d", i+1)
		for _, b := range r.Message.Blocks {
			var err error
			switch b.Type {
			case llm.Text:
				t, e := s.text(where, cut(b.Text, maxContextBlock), true)
				err = e
				if t != "" {
					if m.Text != "" {
						m.Text += "\n\n"
					}
					m.Text += t
				}
			case llm.ToolUse:
				in, e := s.input(where, b.Input)
				err = e
				m.Calls = append(m.Calls, ContextUse{ID: b.ToolUseID, Tool: b.ToolName, Input: in})
			case llm.ToolResult:
				t, e := s.text(where, cut(b.Text, maxContextBlock), true)
				err = e
				m.Results = append(m.Results, ContextRes{ID: b.ToolUseID, Result: t, Error: b.IsError})
			case llm.Image, llm.Document:
				m.Text = strings.TrimSpace(m.Text + "\n[" + string(b.Type) + " left out of the case]")
			}
			// Thinking and provider blocks are left out: they replay only to
			// the model that wrote them.
			if err != nil {
				return nil, err
			}
		}
		if m.Text == "" && len(m.Calls) == 0 && len(m.Results) == 0 {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

func msgSize(m llm.Message) int {
	n := 0
	for _, b := range m.Blocks {
		n += min(len(b.Text), maxContextBlock) + len(b.Input)
	}
	return n
}

// Messages turns a case's context back into model messages.
func (c *Case) Messages() []llm.Message {
	var out []llm.Message
	for _, m := range c.Context {
		msg := llm.Message{Role: llm.Role(m.Role)}
		for _, r := range m.Results {
			msg.Blocks = append(msg.Blocks, llm.Block{Type: llm.ToolResult, ToolUseID: r.ID, Text: r.Result, IsError: r.Error})
		}
		if m.Text != "" {
			msg.Blocks = append(msg.Blocks, llm.Block{Type: llm.Text, Text: m.Text})
		}
		for _, u := range m.Calls {
			msg.Blocks = append(msg.Blocks, llm.Block{Type: llm.ToolUse, ToolUseID: u.ID, ToolName: u.Tool, Input: json.RawMessage(u.Input)})
		}
		out = append(out, msg)
	}
	return out
}

// Notes Habakkuk appends to a tool's result when approval was asked or a
// rule answered (internal/tools).
var allowNotes = []struct{ prefix, by string }{
	{"[approved by the reviewer:", ByReviewer},
	{tools.ApprovedNote, ByUser},
	{"[approved, and saved an always-allow rule", ByUser},
	{"[approved once; saving the always-allow rule failed", ByUser},
	{"[allowed by a saved approval rule", ByRule},
}

// approvalOf reads an approval from a call's result and returns the
// result without the note.
func approvalOf(text string, isErr bool) (string, *Approval) {
	if isErr {
		if !strings.Contains(text, tools.ErrDenied.Error()) {
			return text, nil
		}
		switch {
		case strings.Contains(text, "the reviewer denied"), strings.Contains(text, "the reviewer would not approve"):
			return text, &Approval{By: ByReviewer, Answer: Denied}
		case strings.Contains(text, "the user declined"), strings.Contains(text, "the owner declined"):
			return text, &Approval{By: ByUser, Answer: Denied}
		case strings.Contains(text, "no one is attending this run"), strings.Contains(text, "the owner could not be asked"):
			return text, &Approval{By: ByNobody, Answer: Denied}
		}
		return text, nil // the mode or the policy refused it: nobody was asked
	}
	i := strings.LastIndex(text, "[")
	if i < 0 || !strings.HasSuffix(text, "]") {
		return text, nil
	}
	note := text[i:]
	for _, n := range allowNotes {
		if strings.HasPrefix(note, n.prefix) {
			return strings.TrimRight(text[:i], "\n"), &Approval{By: n.by, Answer: Allowed}
		}
	}
	return text, nil
}

// scrub keeps secrets out of a case: known values and token formats are
// redacted, and what still looks like a secret is refused or left out.
type scrub struct {
	redact   func(string) string
	leaveOut bool
}

func (s *scrub) text(where, t string, mayLeaveOut bool) (string, error) {
	t = s.redact(t)
	if err := memory.CheckSecrets(t); err != nil {
		if !s.leaveOut || !mayLeaveOut {
			return "", s.refusal(where, err, mayLeaveOut)
		}
		return "[left out of the case: " + what(err) + "]", nil
	}
	return t, nil
}

func (s *scrub) input(where string, raw json.RawMessage) (string, error) {
	in := canonicalOr(raw)
	red := s.redact(in)
	if !json.Valid([]byte(red)) {
		red = `{"left_out":"the input could not be redacted"}`
	}
	if err := memory.CheckSecrets(red); err != nil {
		if !s.leaveOut {
			return "", s.refusal(where, err, true)
		}
		red = `{"left_out":` + quoteJSON(what(err)) + `}`
	}
	return red, nil
}

func (s *scrub) refusal(where string, err error, mayLeaveOut bool) error {
	msg := fmt.Sprintf("not saved: %s %s; cases never store credentials", where, what(err))
	if mayLeaveOut {
		msg += " (save with -redact to leave such parts out)"
	}
	return errors.New(msg)
}

// what turns a CheckSecrets error into "looks like it contains ...".
func what(err error) string {
	s := err.Error()
	if i := strings.Index(s, "looks like"); i >= 0 {
		s = s[i:]
	}
	if i := strings.Index(s, ";"); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// cut keeps the first n bytes of s, on a rune boundary, and says so.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := n
	for i > 0 && !utf8Start(s[i]) {
		i--
	}
	return s[:i] + "\n[... cut for the case]"
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }
