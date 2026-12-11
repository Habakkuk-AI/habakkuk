package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/habakkuk-ai/habakkuk/internal/llm"
	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

type yesNo struct {
	yes  bool
	asks int
	last tools.ApprovalRequest
}

func (a *yesNo) Approve(_ context.Context, req tools.ApprovalRequest) (bool, error) {
	a.asks++
	a.last = req
	return a.yes, nil
}

func TestDelegateCapability(t *testing.T) {
	env := &tools.Env{Agent: "staff"}
	for _, c := range []struct {
		input string
		want  tools.Capability
	}{
		{`{"task":"x"}`, ""},
		{`{"task":"x","agent":"staff"}`, ""},
		{`{"task":"x","agent":"full"}`, tools.CapDelegate},
		{`not json`, tools.CapDelegate},
	} {
		if got := (delegateTool{}).Capability(context.Background(), env, json.RawMessage(c.input)); got != c.want {
			t.Errorf("%s: %q, want %q", c.input, got, c.want)
		}
	}
}

// A guest may not hand work to another agent: refused, or asked of the
// owner with guest_approvals: home. The owner's own request is not held,
// and a copy of the same agent is not a hand-off.
func TestGuestDelegationToAnotherAgent(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, &fakeModel{})
	h.runner.RegisterDelegate(h.runner.Tools)
	staff := h.runner.Agents["habakkuk"]
	staff.Toolsets = []string{"core", "delegate"}
	full := *staff
	full.Name = "full"
	h.runner.Agents["full"] = &full
	parent, err := h.runner.NewSession(ctx, "habakkuk")
	if err != nil {
		t.Fatal(err)
	}
	env := func(p *tools.Policy, ap tools.Approver) *tools.Env {
		return &tools.Env{Agent: "habakkuk", Session: parent.ID, Workspace: staff.Workspace, Mode: tools.ModeFull,
			Policy: p, Approver: ap}
	}
	n := 0
	run := func(e *tools.Env, input string) llm.Block {
		n++
		return h.runner.Tools.Execute(ctx, e, llm.Block{Type: llm.ToolUse, ToolUseID: "c" + string(rune('0'+n)), ToolName: delegateName, Input: json.RawMessage(input)})
	}
	toFull := func(task string) string { return `{"task":"` + task + `","agent":"full","background":true}` }

	ap := &yesNo{yes: true}
	res := run(env(&tools.Policy{Channel: "slack", Guest: true}, ap), toFull("refused"))
	if !res.IsError || !strings.Contains(res.Text, "other than the owner") || ap.asks != 0 {
		t.Fatalf("guest hand-off: %+v (asks %d)", res, ap.asks)
	}

	res = run(env(&tools.Policy{Channel: "slack", Guest: true, GuestAsk: true}, ap), toFull("approved"))
	if res.IsError || !strings.Contains(res.Text, "Started") || ap.asks != 1 || ap.last.Cause != tools.CauseGuest {
		t.Fatalf("approved guest hand-off: %+v (asks %d, cause %q)", res, ap.asks, ap.last.Cause)
	}
	ap.yes = false
	res = run(env(&tools.Policy{Channel: "slack", Guest: true, GuestAsk: true}, ap), toFull("declined"))
	if !res.IsError || !strings.Contains(res.Text, "the owner declined") {
		t.Fatalf("declined guest hand-off: %+v", res)
	}

	// A copy of the same agent gets nothing more: not held.
	asks := ap.asks
	res = run(env(&tools.Policy{Channel: "slack", Guest: true}, ap), `{"task":"self","background":true}`)
	if res.IsError || ap.asks != asks {
		t.Fatalf("guest self-delegation: %+v", res)
	}

	// The owner in the same chat, nothing allowed by channel_allow: not asked.
	res = run(env(&tools.Policy{Channel: "slack"}, ap), toFull("owner"))
	if res.IsError || ap.asks != asks {
		t.Fatalf("owner hand-off: %+v (asks %d)", res, ap.asks)
	}
}

// The sub-turn runs under the delegating chat's origin, so a guest's
// approved hand-off is still a guest's turn in the other agent.
func TestSubturnPolicyUsesParentOrigin(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, &fakeModel{})
	var got json.RawMessage
	h.runner.Policy = func(_ context.Context, _ *Spec, origin json.RawMessage, _ *tools.Env) { got = origin }
	parent, _ := h.runner.NewSession(ctx, "habakkuk")
	child, _ := h.runner.NewSession(ctx, "habakkuk")
	origin := json.RawMessage(`{"account":"slack","conversation":"C1","trust":"guest"}`)
	h.handle(t, Turn{Kind: KindSubturn, Session: child.ID, Text: subturnPreamble + "look",
		Sub: &SubturnSpec{Parent: parent.ID, ParentOrigin: origin, Task: "look"}})
	if string(got) != string(origin) {
		t.Fatalf("sub-turn origin = %s, want %s", got, origin)
	}
}
