package agent

import (
	"testing"

	"github.com/habakkuk-ai/habakkuk/internal/llm"
	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

func TestHostedSearchTaintsTheTurn(t *testing.T) {
	env := &tools.Env{Taint: tools.NewTaint(false)}
	markHostedContent(env, llm.Message{Role: llm.Assistant, Blocks: []llm.Block{{Type: llm.Text, Text: "hi"}}})
	if env.Taint.Marked() {
		t.Fatal("plain text tainted the turn")
	}
	markHostedContent(env, llm.Message{Role: llm.Assistant, Blocks: []llm.Block{{Type: llm.Opaque, Raw: []byte(`{}`)}}})
	if !env.Taint.Marked() {
		t.Fatal("hosted search did not taint the turn")
	}
}
