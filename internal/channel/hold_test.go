package channel

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/agent"
	"github.com/habakkuk-ai/habakkuk/internal/config"
	"github.com/habakkuk-ai/habakkuk/internal/core/jobs"
)

// holdRig is a rig whose gateway can stop everything, the way the app
// wires /stop all and /resume to the queue's hold.
func holdRig(t *testing.T, ch *config.Channel) *rig {
	t.Helper()
	return openRig(t, t.TempDir(), ch, func(r *rig) {
		r.q.Policy = jobs.HoldPolicy{Exempt: []string{KindDeliver}}
		r.g.StopAll = func(ctx context.Context, by string) (int, int, error) {
			_, stopped, err := r.q.Hold(ctx, jobs.AllAgents, by)
			return len(stopped), 0, err
		}
		r.g.ResumeAll = func(ctx context.Context) (int, error) {
			lifted, err := r.q.Unhold(ctx, "")
			return len(lifted), err
		}
	})
}

func countText(r *recorder, sub string) int {
	n := 0
	for _, s := range r.texts() {
		if strings.Contains(s, sub) {
			n++
		}
	}
	return n
}

// The owner's /stop all ends the turn in progress, later messages wait
// with one notice for the chat, and /resume lets them run.
func TestStopAllHoldsTheChatUntilResume(t *testing.T) {
	r := holdRig(t, &config.Channel{AllowFrom: []string{"7"}})
	r.model.mu.Lock()
	r.model.delay = 5 * time.Second
	r.model.mu.Unlock()
	ctx := context.Background()
	r.g.Handle(ctx, dm("m1", "a long task"))
	waitFor(t, "the turn to start", func() bool {
		run, _ := r.q.Running(ctx, 10)
		return len(run) == 1 && run[0].Kind == agent.KindTurn
	})

	r.g.Handle(ctx, dm("m2", "/stop all"))
	waitFor(t, "stop reply", hasText(r.a, "Stopped everything. Tasks ended: 1."))
	j, err := r.q.Get(ctx, TurnID(dm("m1", "")))
	if err != nil || j.Status != jobs.Canceled {
		t.Fatalf("the running turn = %+v, %v; want canceled", j, err)
	}
	waitFor(t, "the worker to let go", func() bool {
		run, _ := r.q.Running(ctx, 10)
		return len(run) == 0
	})

	r.model.mu.Lock()
	r.model.delay = 0
	r.model.mu.Unlock()
	r.g.Handle(ctx, dm("m3", "first while stopped"))
	r.g.Handle(ctx, dm("m4", "second while stopped"))
	waitFor(t, "hold notice", hasText(r.a, "My owner has stopped me"))
	time.Sleep(300 * time.Millisecond)
	if n := countText(r.a, "My owner has stopped me"); n != 1 {
		t.Fatalf("%d hold notices; want one per hold", n)
	}
	if hasText(r.a, "echo: first while stopped")() {
		t.Fatal("a message ran while stopped")
	}
	// A spending limit's pause reads differently; the hold never says
	// "Paused".
	if hasText(r.a, "Paused")() {
		t.Fatalf("hold text reads like a spending pause: %q", r.a.texts())
	}

	r.g.Handle(ctx, dm("m5", "/resume"))
	waitFor(t, "resume reply", hasText(r.a, "Resumed."))
	waitFor(t, "first queued message", hasText(r.a, "echo: first while stopped"))
	waitFor(t, "second queued message", hasText(r.a, "echo: second while stopped"))
	if hasText(r.a, "echo: a long task")() {
		t.Fatal("the stopped turn ran again after resume")
	}

	// A second /resume has nothing to lift; a new stop tells the chat again.
	r.g.Handle(ctx, dm("m6", "/resume"))
	waitFor(t, "nothing to resume", hasText(r.a, "Nothing was stopped."))
	r.g.Handle(ctx, dm("m7", "/stop all"))
	waitFor(t, "second stop", func() bool { return countText(r.a, "Stopped everything.") == 2 })
	r.g.Handle(ctx, dm("m8", "third"))
	waitFor(t, "a notice for the new hold", func() bool { return countText(r.a, "My owner has stopped me") == 2 })
}

// Guests (let in by allow_from "*") can neither stop everything nor lift
// the owner's stop.
func TestGuestsCannotStopAllOrResume(t *testing.T) {
	r := holdRig(t, &config.Channel{AllowFrom: []string{"7", "*"}})
	ctx := context.Background()
	guest := func(id, text string) Message {
		m := dm(id, text)
		m.Sender, m.SenderName = "9", "Guest"
		return m
	}
	r.g.Handle(ctx, guest("g1", "/stop all"))
	waitFor(t, "refusal", hasText(r.a, "/stop all: only the owner can do that here."))
	if hs, _ := r.q.Holds(ctx); len(hs) != 0 {
		t.Fatalf("a guest set a hold: %+v", hs)
	}

	r.g.Handle(ctx, dm("o1", "/stop all"))
	waitFor(t, "owner stop", hasText(r.a, "Stopped everything."))
	r.g.Handle(ctx, guest("g2", "/resume"))
	waitFor(t, "refusal", hasText(r.a, "/resume: only the owner can do that here."))
	if hs, _ := r.q.Holds(ctx); len(hs) != 1 {
		t.Fatalf("a guest lifted the hold: %+v", hs)
	}
}

// Plain /stop still stops only this chat's turn and sets no hold.
func TestPlainStopSetsNoHold(t *testing.T) {
	r := holdRig(t, &config.Channel{AllowFrom: []string{"7"}})
	ctx := context.Background()
	r.g.Handle(ctx, dm("m1", "/stop"))
	waitFor(t, "idle reply", hasText(r.a, "Nothing is running."))
	if hs, _ := r.q.Holds(ctx); len(hs) != 0 {
		t.Fatalf("/stop set a hold: %+v", hs)
	}
}
