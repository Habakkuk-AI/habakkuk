package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/habakkuk-ai/habakkuk/internal/llm"
)

// A call a person allows once says so on its result, so the transcript
// records that approval was asked (test cases read it); a declined one
// says it was declined.
func TestApprovedNote(t *testing.T) {
	r := NewRegistry()
	RegisterBuiltins(r)
	ws := t.TempDir()
	in, _ := json.Marshal(map[string]string{"path": "a.txt", "content": "hi"})
	call := llm.Block{Type: llm.ToolUse, ToolUseID: "c1", ToolName: "write_file", Input: in}

	env := &Env{Workspace: ws, Mode: ModeAsk, Approver: approverFunc(func() bool { return true })}
	res := r.Execute(context.Background(), env, call)
	if res.IsError || !strings.HasSuffix(res.Text, "\n\n"+ApprovedNote) {
		t.Fatalf("allowed once: %+v", res)
	}

	env.Approver = approverFunc(func() bool { return false })
	if res := r.Execute(context.Background(), env, call); !res.IsError || !strings.Contains(res.Text, "the user declined write_file") {
		t.Fatalf("declined: %+v", res)
	}

	// A call that must have a person (a tainted turn's command) is noted too.
	env = &Env{Workspace: ws, Mode: ModeFull, Taint: NewTaint(true), Approver: approverFunc(func() bool { return true })}
	cmd, _ := json.Marshal(map[string]string{"command": "echo ok"})
	res = r.Execute(context.Background(), env, llm.Block{Type: llm.ToolUse, ToolUseID: "c2", ToolName: "exec", Input: cmd})
	if res.IsError || !strings.Contains(res.Text, "ok") || !strings.HasSuffix(res.Text, ApprovedNote) {
		t.Fatalf("tainted exec: %+v", res)
	}
}
