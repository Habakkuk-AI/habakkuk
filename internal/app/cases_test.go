package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/habakkuk-ai/habakkuk/internal/agent"
	"github.com/habakkuk-ai/habakkuk/internal/agent/cases"
	"github.com/habakkuk-ai/habakkuk/internal/core/jobs"
	"github.com/habakkuk-ai/habakkuk/internal/knowledge/retro"
	"github.com/habakkuk-ai/habakkuk/internal/llm"
	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

// caseModel answers a replay: the recorded calls, then a reply.
type caseModel struct {
	mu sync.Mutex
	n  int
}

func (m *caseModel) Send(_ context.Context, _ []llm.Target, req llm.Request, _ func(llm.Event)) (*llm.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.n++
	if m.n == 1 {
		return &llm.Response{StopReason: llm.StopToolUse, Message: llm.Message{Role: llm.Assistant, Blocks: []llm.Block{
			{Type: llm.ToolUse, ToolUseID: "a", ToolName: "memory_save", Input: json.RawMessage(`{"title":"Boat","content":"Heron"}`)},
			{Type: llm.ToolUse, ToolUseID: "b", ToolName: "exec", Input: json.RawMessage(`{"command":"touch made-by-test"}`)},
		}}}, nil
	}
	return &llm.Response{StopReason: llm.StopEnd, Message: llm.Message{Role: llm.Assistant, Blocks: []llm.Block{{Type: llm.Text, Text: "Noted."}}}}, nil
}

// caseSession writes a chat turn that saved a memory and ran a command a
// person approved, with its job as the gateway queues it.
func caseSession(t *testing.T, a *App) string {
	t.Helper()
	ctx := context.Background()
	sess, err := a.Runner.NewSession(ctx, "habakkuk")
	if err != nil {
		t.Fatal(err)
	}
	origin := json.RawMessage(`{"account":"tg","conversation":"555123","trust":"owner"}`)
	if _, err := a.Queue.Enqueue(ctx, jobs.NewJob{ID: "turn_boat", Kind: agent.KindTurn, Agent: "habakkuk", SerialKey: sess.ID,
		Payload: agent.TurnPayload{Session: sess.ID, Text: "remember my boat is Heron", Origin: origin, Typed: true}}); err != nil {
		t.Fatal(err)
	}
	msgs := []llm.Message{
		llm.UserText("[Mon 2026-12-07 09:05 UTC]\nremember my boat is Heron"),
		{Role: llm.Assistant, Blocks: []llm.Block{
			{Type: llm.ToolUse, ToolUseID: "a", ToolName: "memory_save", Input: json.RawMessage(`{"content":"Heron","title":"Boat"}`)},
			{Type: llm.ToolUse, ToolUseID: "b", ToolName: "exec", Input: json.RawMessage(`{"command":"touch made-by-test"}`)},
		}},
		{Role: llm.User, Blocks: []llm.Block{
			{Type: llm.ToolResult, ToolUseID: "a", Text: "saved boat"},
			{Type: llm.ToolResult, ToolUseID: "b", Text: "\n\n" + tools.ApprovedNote},
		}},
		{Role: llm.Assistant, Blocks: []llm.Block{{Type: llm.Text, Text: "Noted."}}},
	}
	for i, m := range msgs {
		if err := a.Sessions.Append(ctx, sess.ID, "turn_boat", i, m, "anthropic/claude-opus-5-5", nil); err != nil {
			t.Fatal(err)
		}
	}
	return sess.ID
}

func TestCasesSaveAndRun(t *testing.T) {
	ctx := context.Background()
	a, home, _ := openTestApp(t, "")
	sid := caseSession(t, a)

	c, path, err := a.SaveCase(ctx, SaveCaseOptions{Session: sid})
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(home, "agents", "habakkuk", "cases", "remember-my-boat-is-heron.yaml") {
		t.Fatalf("path %s", path)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "555123") {
		t.Fatal("the chat id was stored")
	}
	if c.Source.Channel != "tg" || c.Source.Trust != "owner" || !c.Source.Typed || len(c.Calls) != 2 ||
		c.Calls[1].Approval == nil || c.Calls[1].Approval.By != cases.ByUser {
		t.Fatalf("case %+v", c)
	}
	// The same turn again gets a new name.
	if again, _, err := a.SaveCase(ctx, SaveCaseOptions{Session: sid}); err != nil || again.Name != "remember-my-boat-is-heron-2" {
		t.Fatalf("second save: %v", err)
	}
	if a.CaseCount("habakkuk") != 2 {
		t.Fatal("count")
	}

	sessions, _ := a.Sessions.List(ctx, "", 100)
	jobsBefore, _ := a.Queue.Active(ctx, agent.KindTurn)
	memDir := filepath.Join(home, "agents", "habakkuk", "memory")
	notesBefore, _ := os.ReadDir(memDir)
	a.Runner.Models = &caseModel{}
	results, err := a.RunCases(ctx, RunCasesOptions{Agent: "habakkuk", Names: []string{c.Name}})
	if err != nil {
		t.Fatal(err)
	}
	r := results[0]
	if !r.Pass || r.Deviations() != 0 || len(r.Calls) != 2 || r.Calls[1].Answer != cases.AnsweredRecorded || !r.Priced {
		t.Fatalf("result %+v", r)
	}
	// Nothing real was written: no session, no turn job, no memory note,
	// no file from the command.
	after, _ := a.Sessions.List(ctx, "", 100)
	if len(after) != len(sessions) {
		t.Fatalf("%d sessions, was %d", len(after), len(sessions))
	}
	if active, _ := a.Queue.Active(ctx, agent.KindTurn); len(active) != len(jobsBefore) {
		t.Fatalf("%d turn jobs, was %d", len(active), len(jobsBefore))
	}
	if notes, _ := os.ReadDir(memDir); len(notes) != len(notesBefore) {
		t.Fatal("a memory note was written")
	}
	if _, err := os.Stat(filepath.Join(home, "ws", "made-by-test")); err == nil {
		t.Fatal("the command ran")
	}

	// An unknown model is refused before anything runs.
	if _, err := a.RunCases(ctx, RunCasesOptions{Agent: "habakkuk", Model: "nowhere/x"}); err == nil {
		t.Fatal("unknown model accepted")
	}

	// /case save in a chat.
	reply := a.ChatCommands()["/case"].Run(ctx, sid, "save boat")
	if !strings.Contains(reply, "Saved test case boat") || !strings.Contains(reply, "agents/habakkuk/cases/boat.yaml") {
		t.Fatalf("reply %q", reply)
	}
	if reply := a.ChatCommands()["/case"].Run(ctx, sid, "save boat"); !strings.Contains(reply, "exists already") {
		t.Fatalf("reply %q", reply)
	}
	if reply := a.ChatCommands()["/case"].Run(ctx, sid, ""); !strings.HasPrefix(reply, "Usage") {
		t.Fatalf("reply %q", reply)
	}
	if !a.ChatCommands()["/case"].OwnerOnly {
		t.Fatal("/case must be owner-only")
	}

	// Retros point to the cases when they propose a SOUL.md or skill change.
	ret := &retro.Retro{Agent: "habakkuk", Cases: a.CaseCount("habakkuk"),
		Actions: []retro.ActionState{{N: 1, Action: retro.Action{Kind: retro.KindSoul, Target: "SOUL.md"}, Status: retro.Proposed}}}
	if note := retro.CasesNote(ret); !strings.Contains(note, "hk cases run -agent habakkuk") || !strings.Contains(note, "3 saved test cases") {
		t.Fatalf("note %q", note)
	}
	ret.Plan.Summary, ret.Plan.Actions = "One change to the persona.", []retro.Action{ret.Actions[0].Action}
	if !strings.Contains(retro.Markdown(ret, nil), retro.CasesNote(ret)) || !strings.Contains(retro.ChatSummary(ret), retro.CasesNote(ret)) {
		t.Fatal("the report or the chat summary lacks the note")
	}
	ret.Actions[0].Kind = retro.KindConfig
	if retro.CasesNote(ret) != "" {
		t.Fatal("a config change got the note")
	}
	if note := a.CasesAfterApply("habakkuk", []retro.Outcome{{Kind: retro.KindSkill, Status: retro.Applied}}); !strings.Contains(note, "hk cases run") {
		t.Fatalf("note %q", note)
	}
	if note := a.CasesAfterApply("habakkuk", []retro.Outcome{{Kind: retro.KindConfig, Status: retro.Approved}}); note != "" {
		t.Fatalf("note %q", note)
	}
}
