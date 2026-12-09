package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/habakkuk-ai/habakkuk/internal/agent"
	"github.com/habakkuk-ai/habakkuk/internal/app"
	"github.com/habakkuk-ai/habakkuk/internal/llm"
)

type cliCaseModel struct{ reply string }

func (m cliCaseModel) Send(_ context.Context, _ []llm.Target, req llm.Request, _ func(llm.Event)) (*llm.Response, error) {
	if req.System == "" {
		return nil, os.ErrInvalid
	}
	last := req.Messages[len(req.Messages)-1]
	if len(last.Blocks) > 0 && last.Blocks[0].Type == llm.ToolResult {
		return &llm.Response{StopReason: llm.StopEnd, Message: llm.Message{Role: llm.Assistant, Blocks: []llm.Block{{Type: llm.Text, Text: m.reply}}}}, nil
	}
	return &llm.Response{StopReason: llm.StopToolUse, Message: llm.Message{Role: llm.Assistant, Blocks: []llm.Block{
		{Type: llm.ToolUse, ToolUseID: "x", ToolName: "read_file", Input: json.RawMessage(`{"path":"todo.md"}`)}}}}, nil
}

func TestCasesCLI(t *testing.T) {
	ctx := context.Background()
	home := writeHome(t, "")
	a, err := app.Open(ctx, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := a.Runner.NewSession(ctx, "habakkuk")
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range []llm.Message{
		llm.UserText("what is on my list?"),
		{Role: llm.Assistant, Blocks: []llm.Block{{Type: llm.ToolUse, ToolUseID: "x", ToolName: "read_file", Input: json.RawMessage(`{"path":"todo.md"}`)}}},
		{Role: llm.User, Blocks: []llm.Block{{Type: llm.ToolResult, ToolUseID: "x", Text: "1. call the plumber"}}},
		{Role: llm.Assistant, Blocks: []llm.Block{{Type: llm.Text, Text: "Call the plumber."}}},
	} {
		if err := a.Sessions.Append(ctx, sess.ID, "", i, m, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	a.Close()

	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := casesCmd(ctx, home, args, &out)
		return out.String(), err
	}
	if out, err := run(); err != nil || !strings.Contains(out, "has no test cases") {
		t.Fatalf("%v %s", err, out)
	}
	out, err := run("save", "-name", "list", sess.ID)
	if err != nil || !strings.Contains(out, "Saved case list for habakkuk: turn 1") {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := run("list"); err != nil || !strings.Contains(out, "list") || !strings.Contains(out, "what is on my list?") {
		t.Fatalf("%v %s", err, out)
	}

	casesModels = func(*app.App) agent.Sender { return cliCaseModel{reply: "Call the plumber."} }
	t.Cleanup(func() { casesModels = nil })
	out, err = run("run")
	if err != nil || !strings.Contains(out, "list") || !strings.Contains(out, "pass") || !strings.Contains(out, "1 passed, 0 failed") {
		t.Fatalf("%v\n%s", err, out)
	}

	// A failing case: the CLI says so and fails; -json is machine output.
	path := home + "/agents/habakkuk/cases/list.yaml"
	data, _ := os.ReadFile(path)
	os.WriteFile(path, []byte(strings.Replace(string(data), "must_not_call: []", "must_not_call: [read_file]", 1)), 0o600)
	out, err = run("run", "-json", "list")
	if err == nil || !strings.Contains(err.Error(), "1 of 1 cases failed") {
		t.Fatalf("err %v", err)
	}
	var doc struct {
		Failed  int `json:"failed"`
		Results []struct {
			Case    string   `json:"case"`
			Pass    bool     `json:"pass"`
			Reasons []string `json:"reasons"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || doc.Failed != 1 || doc.Results[0].Pass ||
		!strings.Contains(doc.Results[0].Reasons[0], "called read_file") {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := run("run", "nope"); err == nil || !strings.Contains(err.Error(), "no case named nope") {
		t.Fatalf("err %v", err)
	}
	if _, err := run("frobnicate"); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("err %v", err)
	}
}
