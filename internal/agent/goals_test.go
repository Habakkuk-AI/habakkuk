package agent

import (
	"slices"
	"strings"
	"testing"
)

// A goal's check-in can always record its result, even for an agent whose
// toolsets leave the goals tools out; other turns keep the agent's list.
func TestCheckinTurnsGetTheGoalsTools(t *testing.T) {
	spec := &Spec{Toolsets: []string{"core"}}
	checkin := &turn{spec: spec, info: TurnInfo{Source: SourceGoal}}
	if got := checkin.toolsets(); !slices.Equal(got, []string{"core", GoalsToolset}) {
		t.Fatalf("check-in toolsets = %v", got)
	}
	if !slices.Equal(spec.Toolsets, []string{"core"}) {
		t.Fatalf("the agent's own list changed: %v", spec.Toolsets)
	}
	chat := &turn{spec: spec}
	if got := chat.toolsets(); !slices.Equal(got, []string{"core"}) {
		t.Fatalf("chat toolsets = %v", got)
	}
}

func TestMissionInThePrompt(t *testing.T) {
	dir := t.TempDir()
	without := BuildSystemPrompt("sales", dir, dir, Snapshot{})
	if strings.Contains(without, "# Your mission") {
		t.Fatal("a prompt without a mission has the section")
	}
	with := BuildSystemPrompt("sales", dir, dir, Snapshot{Mission: "Win cleaning contracts.",
		Goals: []string{"gol_1: Reach $20,000 in monthly revenue"}})
	for _, want := range []string{"# Your mission", "Win cleaning contracts.", "- gol_1: Reach $20,000", "goal_create"} {
		if !strings.Contains(with, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
}
