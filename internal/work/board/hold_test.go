package board

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/core/jobs"
)

// The owner's stop: a held agent gets no new cards, a card it was working
// on is blocked with the reason (never rerun by itself), and once the hold
// is lifted waiting cards are handed out again.
func TestHeldAgentGetsNoCardsAndARunningCardIsBlocked(t *testing.T) {
	r := newRig(t, t.TempDir(), nil)
	ctx := context.Background()
	running, _ := r.st.Create(ctx, Card{Title: "running", Assignee: "worker"})
	r.d.Tick(ctx)
	if j, _ := r.q.Claim(ctx, "w", time.Minute, KindCard); j == nil {
		t.Fatal("card job not claimable")
	}

	if _, stopped, err := r.q.Hold(ctx, "worker", "cli"); err != nil || len(stopped) != 1 {
		t.Fatalf("hold stopped %+v, %v", stopped, err)
	}
	waiting, _ := r.st.Create(ctx, Card{Title: "waiting", Assignee: "worker"})
	if n, err := r.d.Tick(ctx); err != nil || n != 0 {
		t.Fatalf("dispatched %d to a held agent, %v", n, err)
	}
	if c, _ := r.st.Get(ctx, waiting.ID); c.Status != Todo {
		t.Fatalf("waiting card is %s while held; want todo", c.Status)
	}
	c, _ := r.st.Get(ctx, running.ID)
	if c.Status != Blocked {
		t.Fatalf("running card is %s after the hold; want blocked", c.Status)
	}
	if last := c.Comments[len(c.Comments)-1]; !strings.Contains(last.Text, jobs.OwnerStopped) {
		t.Fatalf("block reason %q does not say the owner stopped it", last.Text)
	}

	r.q.Unhold(ctx, "worker")
	if n, err := r.d.Tick(ctx); err != nil || n != 1 {
		t.Fatalf("after the hold: dispatched %d, %v", n, err)
	}
	if c, _ := r.st.Get(ctx, running.ID); c.Status != Blocked {
		t.Fatalf("the stopped card ran again by itself: %s", c.Status)
	}
}
