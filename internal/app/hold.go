package app

import (
	"context"
	"fmt"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/channel"
	"github.com/habakkuk-ai/habakkuk/internal/core/jobs"
	"github.com/habakkuk-ai/habakkuk/internal/knowledge/memory/consolidate"
	"github.com/habakkuk-ai/habakkuk/internal/knowledge/retro"
)

// The owner's stop: hk stop, /stop all and hk resume. The hold itself lives
// in control.db (jobs.Queue.Hold), so any process can set or lift it and
// every process that claims jobs honours it at once. What only the process
// running the work can do (end its background processes) WatchHolds does,
// once a second, in every process that runs workers.

// HoldPolicy is how a hold treats each job kind:
//
//   - deliveries are let through: they send replies that are already
//     written, and the hold's own notices travel that way;
//   - memory reviews and retros are handed back, as on shutdown: they only
//     read and write Habakkuk's own notes, so they carry on after the hold
//     without using an attempt;
//   - everything else (turns, sub-agent tasks, board cards, scheduled runs,
//     meetings, editor turns) is canceled, as /stop does. A canceled run is
//     never retried, so nothing the owner stopped acts again by itself.
func HoldPolicy() jobs.HoldPolicy {
	return jobs.HoldPolicy{
		Exempt: []string{channel.KindDeliver},
		Resume: []string{consolidate.KindReview, consolidate.KindNightly, retro.Kind},
	}
}

// HoldCheck is how often WatchHolds looks at the holds.
const HoldCheck = time.Second

// StopReport says what a stop did.
type StopReport struct {
	Hold    jobs.Hold
	Stopped []jobs.Stopped // running jobs it ended or handed back
	// Processes is how many background processes this process killed; the
	// serving process kills its own within HoldCheck.
	Processes int
}

// Stop holds agentName's work (jobs.AllAgents for every agent): running
// jobs end, nothing new is claimed, schedules fire no slots and the board
// dispatches no cards until Resume. The background processes this process
// runs for the held agents are killed now. by says who asked ("cli",
// "chat", "dashboard").
func (a *App) Stop(ctx context.Context, agentName, by string) (StopReport, error) {
	if agentName != jobs.AllAgents {
		if _, ok := a.Cfg.Agents[agentName]; !ok {
			return StopReport{}, fmt.Errorf("unknown agent %q", agentName)
		}
	}
	h, stopped, err := a.Queue.Hold(ctx, agentName, by)
	if err != nil {
		return StopReport{}, err
	}
	rep := StopReport{Hold: h, Stopped: stopped}
	if a.Work != nil {
		rep.Processes = a.Work.Procs.StopAgent(agentName)
	}
	a.Log.Info("stopped by the owner", "agents", agentName, "by", by, "jobs", len(stopped), "processes", rep.Processes)
	return rep, nil
}

// Resume lifts the hold on agentName, or every hold when it is empty, and
// returns the holds it lifted. Waiting work is claimed at once; a schedule
// slot missed meanwhile runs if it is less than an hour late and is
// skipped otherwise (schedule.Scheduler.Grace).
func (a *App) Resume(ctx context.Context, agentName string) ([]jobs.Hold, error) {
	lifted, err := a.Queue.Unhold(ctx, agentName)
	if err != nil {
		return nil, err
	}
	if len(lifted) > 0 {
		a.Log.Info("resumed by the owner", "holds", len(lifted))
		if a.Runner.Wake != nil {
			a.Runner.Wake()
		}
	}
	return lifted, nil
}

// WatchHolds enforces holds in this process until ctx ends: once a second
// it kills the background processes of every held agent, so a hold set by
// another process (hk stop while hk serve runs) reaches them within about
// a second. Jobs need nothing here: a worker whose job a hold ended sees
// it on its own (jobs.Pool.Check).
func (a *App) WatchHolds(ctx context.Context) {
	t := time.NewTicker(HoldCheck)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.enforceHolds(ctx)
		}
	}
}

// enforceHolds kills the background processes of held agents and returns
// how many it killed.
func (a *App) enforceHolds(ctx context.Context) int {
	if a.Work == nil {
		return 0
	}
	holds, err := a.Queue.Holds(ctx)
	if err != nil {
		if ctx.Err() == nil {
			a.Log.Warn("read holds failed", "err", err)
		}
		return 0
	}
	n := 0
	for _, h := range holds {
		n += a.Work.Procs.StopAgent(h.Agent)
	}
	if n > 0 {
		a.Log.Info("background processes stopped by the owner's hold", "count", n)
	}
	return n
}
