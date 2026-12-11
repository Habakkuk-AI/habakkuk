package web

import (
	"testing"

	"github.com/habakkuk-ai/habakkuk/internal/agent"
	"github.com/habakkuk-ai/habakkuk/internal/channel"
)

// The dashboard shows the names the user gave the agents (IDENTITY.md), and
// keeps the config name for agents that have none.
func TestDisplayNamesComeFromIdentity(t *testing.T) {
	named, plain, same := t.TempDir(), t.TempDir(), t.TempDir()
	if err := agent.WriteIdentity(named, agent.Identity{Name: "Nova"}); err != nil {
		t.Fatal(err)
	}
	if err := agent.WriteIdentity(same, agent.Identity{Name: "helper"}); err != nil {
		t.Fatal(err)
	}
	s := &Server{Log: quiet, Gateway: &channel.Gateway{Runner: &agent.Runner{Agents: map[string]*agent.Spec{
		"growth": {Name: "growth", Dir: named},
		"ops":    {Name: "ops", Dir: plain},
		"helper": {Name: "helper", Dir: same},
	}}}}
	got := s.displayNames()
	if len(got) != 1 || got["growth"] != "Nova" {
		t.Fatalf("display names %v, want only growth: Nova", got)
	}
}
