package jobs

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/core/store"
)

func claimID(t *testing.T, q *Queue, owner string, kinds ...string) string {
	t.Helper()
	j, err := q.Claim(context.Background(), owner, time.Minute, kinds...)
	if err != nil {
		t.Fatal(err)
	}
	if j == nil {
		return ""
	}
	return j.ID
}

func TestHoldBlocksClaimsUntilLifted(t *testing.T) {
	ctx := context.Background()
	q := newQueue(t)
	q.Policy = HoldPolicy{Exempt: []string{"deliver"}}
	a, _ := q.Enqueue(ctx, NewJob{ID: "a", Kind: "turn", Agent: "alpha"})
	b, _ := q.Enqueue(ctx, NewJob{ID: "b", Kind: "turn", Agent: "beta"})
	d, _ := q.Enqueue(ctx, NewJob{ID: "d", Kind: "deliver", Agent: "alpha", Priority: 20})

	if _, _, err := q.Hold(ctx, "alpha", "cli"); err != nil {
		t.Fatal(err)
	}
	// A reply that is already written still goes out; beta is not held.
	if got := claimID(t, q, "w", "deliver"); got != d {
		t.Fatalf("delivery under a hold: claimed %q, want %q", got, d)
	}
	if got := claimID(t, q, "w", "turn"); got != b {
		t.Fatalf("claimed %q, want beta's job %q", got, b)
	}
	if got := claimID(t, q, "w", "turn"); got != "" {
		t.Fatalf("claimed %q while alpha is held", got)
	}

	lifted, err := q.Unhold(ctx, "alpha")
	if err != nil || len(lifted) != 1 || lifted[0].Agent != "alpha" {
		t.Fatalf("unhold = %+v, %v", lifted, err)
	}
	if got := claimID(t, q, "w", "turn"); got != a {
		t.Fatalf("after the hold: claimed %q, want %q", got, a)
	}
}

func TestHoldOnEveryAgent(t *testing.T) {
	ctx := context.Background()
	q := newQueue(t)
	q.Enqueue(ctx, NewJob{ID: "a", Kind: "turn", Agent: "alpha"})
	q.Enqueue(ctx, NewJob{ID: "b", Kind: "turn", Agent: "beta"})
	first, _, err := q.Hold(ctx, AllAgents, "chat")
	if err != nil || !first.All() {
		t.Fatalf("hold = %+v, %v", first, err)
	}
	if got := claimID(t, q, "w", "turn"); got != "" {
		t.Fatalf("claimed %q under a hold on every agent", got)
	}
	// Holding again keeps the time the hold started.
	q.now = func() time.Time { return time.Now().Add(time.Hour) }
	again, _, err := q.Hold(ctx, AllAgents, "cli")
	if err != nil || !again.Since.Equal(first.Since) || again.By != "chat" {
		t.Fatalf("second hold = %+v, %v; want the first one kept (%v)", again, err, first.Since)
	}
	q.now = time.Now
	h, err := q.HeldFor(ctx, "beta")
	if err != nil || h == nil || !h.All() {
		t.Fatalf("HeldFor(beta) = %+v, %v", h, err)
	}
	// Lifting every hold lets both run.
	if _, err := q.Unhold(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if h, _ := q.HeldFor(ctx, "beta"); h != nil {
		t.Fatalf("still held after unhold: %+v", h)
	}
	for i := 0; i < 2; i++ {
		if claimID(t, q, "w", "turn") == "" {
			t.Fatalf("job %d did not run after the hold was lifted", i+1)
		}
	}
}

// A hold stops what runs: most kinds are canceled (no retry, nothing runs
// again by itself), resumable kinds are handed back without using an
// attempt, exempt kinds and other agents are left alone, and queued work
// stays queued.
func TestHoldStopsRunningJobs(t *testing.T) {
	ctx := context.Background()
	q := newQueue(t)
	q.Policy = HoldPolicy{Exempt: []string{"deliver"}, Resume: []string{"review"}}
	for _, n := range []NewJob{
		{ID: "turn", Kind: "turn", Agent: "alpha", MaxAttempts: 3},
		{ID: "review", Kind: "review", Agent: "alpha", MaxAttempts: 3},
		{ID: "dlv", Kind: "deliver", Agent: "alpha"},
		{ID: "other", Kind: "turn", Agent: "beta"},
	} {
		q.Enqueue(ctx, n)
		if got := claimID(t, q, "w", n.Kind); got != n.ID {
			t.Fatalf("claimed %q, want %q", got, n.ID)
		}
	}
	queued, _ := q.Enqueue(ctx, NewJob{ID: "queued", Kind: "turn", Agent: "alpha"})

	_, stopped, err := q.Hold(ctx, "alpha", "cli")
	if err != nil {
		t.Fatal(err)
	}
	if len(stopped) != 2 {
		t.Fatalf("stopped %+v; want the turn and the review", stopped)
	}
	want := map[string]struct {
		status   Status
		attempts int
	}{
		"turn":   {Canceled, 1},
		"review": {Pending, 0},
		"dlv":    {Running, 1},
		"other":  {Running, 1},
		queued:   {Pending, 0},
	}
	for id, w := range want {
		j, err := q.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if j.Status != w.status || j.Attempts != w.attempts {
			t.Errorf("%s: status %s, attempts %d; want %s, %d", id, j.Status, j.Attempts, w.status, w.attempts)
		}
	}
	if j, _ := q.Get(ctx, "turn"); j.LastError != OwnerStopped {
		t.Errorf("canceled job's error = %q, want %q", j.LastError, OwnerStopped)
	}
	// The worker that ran them has lost them: nothing it does counts.
	if err := q.Complete(ctx, "turn", "w", "late"); err != ErrLeaseLost {
		t.Errorf("complete after the hold = %v, want ErrLeaseLost", err)
	}
	if err := q.Fail(ctx, "review", "w", context.Canceled, true, 0); err != ErrLeaseLost {
		t.Errorf("fail after the hold = %v, want ErrLeaseLost", err)
	}
}

// A hold set by another process (hk stop, with its own connection to the
// database) stops a job a running pool is working on within about a second,
// without counting it as a failure, and the pool claims nothing for the
// agent until the hold is lifted.
func TestHoldFromAnotherProcessStopsARunningPool(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	path := filepath.Join(t.TempDir(), "control.db")
	open := func() *Queue {
		db, err := store.Open(ctx, path, store.FillGaps(Migrations))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return NewQueue(db)
	}
	serve, cli := open(), open()

	var runs atomic.Int32
	started := make(chan string, 4)
	stoppedAt := make(chan time.Time, 4)
	pool := &Pool{Queue: serve, Concurrency: 2, Poll: 10 * time.Millisecond, Lease: 30 * time.Second,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Handlers: map[string]Handler{"turn": func(ctx context.Context, j *Job, _ string) (string, error) {
			runs.Add(1)
			started <- j.ID
			<-ctx.Done()
			stoppedAt <- time.Now()
			return "", ctx.Err()
		}}}
	done := make(chan struct{})
	go func() { pool.Run(ctx); close(done) }()

	serve.Enqueue(ctx, NewJob{ID: "long", Kind: "turn", Agent: "alpha", MaxAttempts: 3})
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the job never started")
	}

	held := time.Now()
	if _, stopped, err := cli.Hold(ctx, AllAgents, "cli"); err != nil || len(stopped) != 1 {
		t.Fatalf("hold = %+v, %v", stopped, err)
	}
	select {
	case at := <-stoppedAt:
		if d := at.Sub(held); d > 3*time.Second {
			t.Errorf("the job stopped %v after the hold; want about a second", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the running job did not stop after the hold")
	}

	// New work waits while held.
	cli.Enqueue(ctx, NewJob{ID: "next", Kind: "turn", Agent: "alpha"})
	pool.Wake()
	time.Sleep(200 * time.Millisecond)
	if n := runs.Load(); n != 1 {
		t.Fatalf("%d runs while held; want only the first", n)
	}
	j, _ := serve.Get(ctx, "long")
	if j.Status != Canceled || j.Attempts != 1 {
		t.Fatalf("stopped job: status %s, attempts %d; want canceled on its first attempt", j.Status, j.Attempts)
	}

	if _, err := cli.Unhold(ctx, ""); err != nil {
		t.Fatal(err)
	}
	pool.Wake()
	select {
	case id := <-started:
		if id != "next" {
			t.Fatalf("ran %q after the hold; want next", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("queued work did not continue after the hold was lifted")
	}
	cancel()
	<-done
}
