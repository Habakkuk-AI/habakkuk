package app

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/core/jobs"
	"github.com/habakkuk-ai/habakkuk/internal/testutil"
	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

// hk stop runs as its own process with its own connection to control.db.
// The process running the agents (hk serve) notices the hold within about
// a second and kills the held agents' background processes.
func TestHoldFromAnotherProcessKillsBackgroundProcesses(t *testing.T) {
	testutil.UnixOnly(t, "runs sleep through /bin/sh")
	a, ws := openWith(t, "")
	home := filepath.Dir(ws)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env := a.Runner.Env(a.Runner.Agents["habakkuk"], "s1")
	p, err := a.Work.Procs.Start(ctx, env, tools.Local{}, "sleep 60", ws, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	go a.WatchHolds(ctx)

	db, err := OpenControl(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cli := jobs.NewQueue(db)
	cli.Policy = HoldPolicy()
	held := time.Now()
	if _, _, err := cli.Hold(ctx, jobs.AllAgents, "cli"); err != nil {
		t.Fatal(err)
	}
	if !p.Wait(ctx, 5*time.Second) {
		t.Fatal("the background process outlived the hold")
	}
	if d := time.Since(held); d > 4*time.Second {
		t.Errorf("the process stopped %v after the hold; want a second or two", d)
	}
	// The serving process's own queue sees the hold the CLI set.
	if h, err := a.Queue.HeldFor(ctx, "habakkuk"); err != nil || h == nil || h.By != "cli" {
		t.Fatalf("HeldFor = %+v, %v", h, err)
	}
	lifted, err := a.Resume(ctx, "")
	if err != nil || len(lifted) != 1 {
		t.Fatalf("resume lifted %+v, %v", lifted, err)
	}
}

func TestStopChecksTheAgentAndKillsItsProcesses(t *testing.T) {
	testutil.UnixOnly(t, "runs sleep through /bin/sh")
	a, ws := openWith(t, "")
	ctx := context.Background()
	if _, err := a.Stop(ctx, "nobody", "cli"); err == nil {
		t.Fatal("stopped an agent that does not exist")
	}
	env := a.Runner.Env(a.Runner.Agents["habakkuk"], "s1")
	if _, err := a.Work.Procs.Start(ctx, env, tools.Local{}, "sleep 60", ws, 0, false); err != nil {
		t.Fatal(err)
	}
	rep, err := a.Stop(ctx, "habakkuk", "chat")
	if err != nil || rep.Processes != 1 || rep.Hold.Agent != "habakkuk" {
		t.Fatalf("stop = %+v, %v", rep, err)
	}
	// Deliveries are let through, memory reviews handed back, the rest canceled.
	p := a.Queue.Policy
	if len(p.Exempt) != 1 || p.Exempt[0] != "deliver" || len(p.Resume) == 0 {
		t.Fatalf("policy = %+v", p)
	}
}
