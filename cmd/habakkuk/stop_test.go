package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/core/jobs"
)

func TestStopAndResumeCommands(t *testing.T) {
	home := writeHome(t, "")
	ctx := context.Background()
	var b strings.Builder
	if err := stopCmd(ctx, home, nil, &b); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("hk stop with no target = %v", err)
	}
	if err := stopCmd(ctx, home, []string{"-agent", "nobody"}, &b); err == nil || !strings.Contains(err.Error(), "unknown agent") {
		t.Fatalf("hk stop -agent nobody = %v", err)
	}

	// A job is running when the stop comes.
	q, done, err := holdQueue(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	q.Enqueue(ctx, jobs.NewJob{ID: "turn_x", Kind: "turn", Agent: "habakkuk"})
	q.Enqueue(ctx, jobs.NewJob{ID: "turn_y", Kind: "turn", Agent: "habakkuk"})
	if j, _ := q.Claim(ctx, "w", time.Minute, "turn"); j == nil {
		t.Fatal("nothing to claim")
	}

	b.Reset()
	if err := stopCmd(ctx, home, []string{"--all"}, &b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"Stopped every agent", "Ended 1 running job", "turn turn_x (habakkuk)", "hk serve is not running", "Until hk resume"} {
		if !strings.Contains(out, want) {
			t.Errorf("hk stop output lacks %q:\n%s", want, out)
		}
	}

	b.Reset()
	if err := statusCmd(ctx, home, &b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "stopped:  every agent, by the owner since") {
		t.Errorf("status does not show the hold:\n%s", b.String())
	}

	b.Reset()
	if err := resumeCmd(ctx, home, []string{"-agent", "habakkuk"}, &b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "Nothing was stopped.") || !strings.Contains(b.String(), "still held by the stop on every agent") {
		t.Errorf("resume -agent under a hold on every agent:\n%s", b.String())
	}
	b.Reset()
	if err := resumeCmd(ctx, home, nil, &b); err != nil {
		t.Fatal(err)
	}
	out = b.String()
	for _, want := range []string{"Resumed every agent", "1 waiting job(s) carry on now", "less than an hour late"} {
		if !strings.Contains(out, want) {
			t.Errorf("hk resume output lacks %q:\n%s", want, out)
		}
	}
	b.Reset()
	statusCmd(ctx, home, &b)
	if strings.Contains(b.String(), "stopped:") {
		t.Errorf("status still shows a hold:\n%s", b.String())
	}
}
