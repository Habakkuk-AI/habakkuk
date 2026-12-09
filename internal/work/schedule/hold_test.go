package schedule

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/core/jobs"
)

// While the owner's stop holds an agent, its slots are not queued. When the
// hold is lifted, a slot that is still within the grace runs, and one that
// is more than an hour late is skipped as missed, as after downtime.
func TestHeldAgentQueuesNoSlots(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	soon, _ := r.st.Create(ctx, Schedule{Agent: "habakkuk", Name: "brief", Spec: "0 9 * * *", Prompt: "p"})
	if _, _, err := r.q.Hold(ctx, jobs.AllAgents, "cli"); err != nil {
		t.Fatal(err)
	}
	r.now = r.now.Add(10 * time.Minute) // 09:09, the slot is due
	if n, err := r.sch.Tick(ctx); err != nil || n != 0 {
		t.Fatalf("held: started %d, %v", n, err)
	}
	got, _ := r.st.Get(ctx, soon.ID)
	if got.NextRun.Hour() != 9 || got.NextRun.Day() != 9 || got.LastStatus != "" {
		t.Fatalf("the slot moved while held: next %v, status %q", got.NextRun, got.LastStatus)
	}

	// Lifted within the hour: the slot runs, late.
	r.q.Unhold(ctx, "")
	if n, err := r.sch.Tick(ctx); err != nil || n != 1 {
		t.Fatalf("after the hold: started %d, %v", n, err)
	}

	// Held past the grace: the slot is skipped as missed.
	r.q.Hold(ctx, "habakkuk", "cli")
	r.now = r.now.Add(24*time.Hour + 2*time.Hour) // the next 09:00 slot is now two hours late
	r.sch.Tick(ctx)
	r.q.Unhold(ctx, "habakkuk")
	if n, err := r.sch.Tick(ctx); err != nil || n != 0 {
		t.Fatalf("late slot after the hold: started %d, %v", n, err)
	}
	got, _ = r.st.Get(ctx, soon.ID)
	if !strings.HasPrefix(got.LastStatus, "missed") || !got.NextRun.After(r.now) {
		t.Fatalf("late slot not skipped: next %v, status %q", got.NextRun, got.LastStatus)
	}
}

// A hold on another agent leaves this one's schedules alone.
func TestHoldOnAnotherAgentLeavesSchedulesAlone(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.st.Create(ctx, Schedule{Agent: "habakkuk", Name: "brief", Spec: "0 9 * * *", Prompt: "p"})
	r.q.Hold(ctx, "other", "cli")
	r.now = r.now.Add(2 * time.Minute)
	if n, err := r.sch.Tick(ctx); err != nil || n != 1 {
		t.Fatalf("started %d, %v", n, err)
	}
}
