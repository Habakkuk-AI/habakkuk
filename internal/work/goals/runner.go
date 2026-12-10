package goals

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/agent"
	"github.com/habakkuk-ai/habakkuk/internal/core/jobs"
	"github.com/habakkuk-ai/habakkuk/internal/work/board"
	"github.com/habakkuk-ai/habakkuk/internal/work/schedule"
)

// Runner runs check-ins through the schedule machinery and reports them.
type Runner struct {
	Store *Store
	Sched *schedule.Scheduler
	Queue *jobs.Queue
	Board *board.Store // nil: plans can't name cards
	// Deliver queues text to a `hk send` target; id makes it idempotent.
	// Nil keeps reports in the store only.
	Deliver func(ctx context.Context, id, target, text string) error
	// Home returns an agent's home chat target, or "".
	Home func(agentName string) string
	Log  *slog.Logger
	// Every is the settle loop's poll interval; default 15s.
	Every time.Duration
}

// Handle is the schedule.Scheduler's hook for a goal's schedule: it starts
// the check-in as a fresh session's turn and returns that turn's id, so
// the schedule records how it ended. handled is false for a schedule that
// no goal owns (one a user named "goal:..." by hand), which then runs as a
// plain schedule.
func (r *Runner) Handle(ctx context.Context, j *jobs.Job, sc *schedule.Schedule, slot time.Time) (string, bool, error) {
	g, err := r.Store.BySchedule(ctx, sc.ID)
	if err != nil {
		return "", true, err
	}
	if g == nil || ScheduleName(g.ID) != sc.Name {
		return "", false, nil
	}
	if !g.Status.Open() {
		return "skipped: goal is " + string(g.Status), true, nil
	}
	c, err := r.Store.begin(ctx, g.ID, j.ID, slot)
	if err != nil {
		return "", true, err
	}
	if c.Outcome != Running {
		return c.Outcome, true, nil // finished before a crash
	}
	if r.Sched.Runner != nil {
		if be := r.Sched.Runner.BudgetBlocked(g.Agent); be != nil {
			if _, err := r.Store.finish(ctx, g.ID, c.N, Skipped, be.Message); err != nil {
				return "", true, err
			}
			r.Log.Info("goal check-in skipped by a spending limit", "goal", g.ID, "agent", g.Agent, "limit", be.Key)
			return "skipped: " + be.Message, true, nil
		}
	}
	ev, err := r.evidence(ctx, g, c.N)
	if err != nil {
		return "", true, err
	}
	text := Prompt(g, c.N, ev, r.Store.now(), r.Store.loc)
	task := fmt.Sprintf("goal check-in %d: %s", c.N, cut(g.Title, 80))
	turnID, session, err := r.Sched.Submit(ctx, j, sc, schedule.Run{Text: text, Tainted: g.Tainted || ev.Untrusted,
		Source: agent.SourceGoal, Task: task})
	if err != nil {
		return "", true, err
	}
	if session != "" {
		if err := r.Store.setSession(ctx, g.ID, c.N, session); err != nil {
			return "", true, err
		}
	}
	return turnID, true, nil
}

// Kickoff queues a goal's first check-in now, as an extra run of its
// schedule; the serving process runs it within seconds.
func (r *Runner) Kickoff(ctx context.Context, g *Goal) (string, error) {
	if !g.Status.Open() || g.Schedule == "" {
		return "", fmt.Errorf("goal %s is %s; it has no check-ins to run", g.ID, g.Status)
	}
	return r.Sched.RunNow(ctx, g.Schedule)
}

// Run settles check-ins until ctx ends.
func (r *Runner) Run(ctx context.Context) {
	every := r.Every
	if every == 0 {
		every = 15 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := r.Settle(ctx); err != nil && ctx.Err() == nil {
			r.Log.Error("goal settle failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Settle records check-ins whose turn ended without goal_checkin as
// failed, and sends the reports of recorded ones once their turn is over.
func (r *Runner) Settle(ctx context.Context) error {
	list, err := r.Store.pending(ctx)
	if err != nil {
		return err
	}
	for _, c := range list {
		done, reply, err := r.turnOver(ctx, c.Job)
		if err != nil || !done {
			continue
		}
		g, err := r.Store.Get(ctx, c.Goal)
		if err != nil {
			continue
		}
		switch c.Outcome {
		case Running:
			reason := "the check-in ended without calling goal_checkin"
			if reply != "" {
				reason += "; its last reply: " + oneLine(reply, 300)
			}
			won, err := r.Store.finish(ctx, c.Goal, c.N, Failed, reason)
			if err != nil {
				return err
			}
			if won {
				r.Store.event(ctx, g.ID, "system", "checkin", fmt.Sprintf("check-in %d failed: %s", c.N, reason))
				r.failureNotice(ctx, g, c.N)
			}
		case Recorded:
			r.report(ctx, g, &c)
		}
	}
	return nil
}

// turnOver says whether a check-in's turn has ended, with its final reply.
func (r *Runner) turnOver(ctx context.Context, job string) (bool, string, error) {
	j, err := r.Queue.Get(ctx, "turn_"+job)
	if errors.Is(err, sql.ErrNoRows) {
		// No turn: the slot's own job failed before queueing one, or it
		// was pruned long ago.
		sj, err := r.Queue.Get(ctx, job)
		if errors.Is(err, sql.ErrNoRows) {
			return true, "", nil
		}
		if err != nil {
			return false, "", err
		}
		return sj.Status == jobs.Failed || sj.Status == jobs.Canceled || sj.Status == jobs.Done, sj.LastError, nil
	}
	if err != nil {
		return false, "", err
	}
	switch j.Status {
	case jobs.Pending, jobs.Running:
		return false, "", nil
	case jobs.Failed:
		return true, j.LastError, nil
	}
	return true, j.Result, nil
}

// failureNotice tells the owner once when two check-ins in a row failed.
func (r *Runner) failureNotice(ctx context.Context, g *Goal, n int) {
	last, err := r.Store.Checkins(ctx, g.ID, 3)
	if err != nil || len(last) < 2 || last[0].N != n || last[0].Outcome != Failed || last[1].Outcome != Failed {
		return
	}
	if len(last) > 2 && last[2].Outcome == Failed {
		return // already told at the second failure
	}
	text := fmt.Sprintf("Goal %q (%s): the last two check-ins ended without a result. The agent may be failing or out of tools; see hk goals show %s.",
		g.Title, g.ID, g.ID)
	r.send(ctx, g, fmt.Sprintf("goal_%s_fail_%d", g.ID, n), text)
}

// report applies a recorded check-in to the goal and sends its report.
func (r *Runner) report(ctx context.Context, g *Goal, c *Checkin) {
	prev := r.previous(ctx, g.ID, c.N)
	// The goal's own status follows the agent's last word, once the turn
	// is over.
	r.applyStatus(ctx, g, c)
	g, err := r.Store.Get(ctx, g.ID)
	if err != nil {
		return
	}
	if r.worthReporting(g, c, prev) {
		text := Report(g, c, prev, r.Store.now(), r.Store.loc)
		if !r.send(ctx, g, fmt.Sprintf("goal_%s_%d_%d", g.ID, c.N, c.Recorded), text) {
			return // retried on the next settle
		}
	}
	if err := r.Store.markReported(ctx, g.ID, c.N, c.Recorded); err != nil {
		r.Log.Warn("goal report not marked sent; it may be sent again", "goal", g.ID, "err", err)
	}
}

func (r *Runner) applyStatus(ctx context.Context, g *Goal, c *Checkin) {
	want := Status(c.Status)
	if want == "" || want == g.Status || !g.Status.Open() {
		return
	}
	note := cut(c.Summary, 200)
	if want == Done {
		note = "evidence: " + cut(c.Evidence, 200)
	}
	if _, err := r.Store.SetStatus(ctx, g.ID, want, g.Agent, note); err != nil {
		r.Log.Warn("goal status from a check-in not applied", "goal", g.ID, "to", want, "err", err)
	}
}

// worthReporting applies a goal's report mode: every check-in, or with
// report: changes only the kickoff, a change of health or status, a
// question, or the end of the goal.
func (r *Runner) worthReporting(g *Goal, c *Checkin, prev *Checkin) bool {
	if g.Report != ReportChanges || c.N == 1 || prev == nil {
		return true
	}
	return c.Health != prev.Health || c.Status != prev.Status || c.Question != "" || g.Status != Active
}

func (r *Runner) previous(ctx context.Context, goal string, n int) *Checkin {
	list, err := r.Store.checkins(ctx, `WHERE goal = ? AND n < ? AND outcome = 'recorded' ORDER BY n DESC LIMIT 1`, goal, n)
	if err != nil || len(list) == 0 {
		return nil
	}
	return &list[0]
}

// send delivers text to the goal's report chat: report_to, else the
// agent's home. With neither, the report stays in the store. It returns
// false when a delivery should be tried again.
func (r *Runner) send(ctx context.Context, g *Goal, id, text string) bool {
	target := r.Target(g)
	if target == "" || r.Deliver == nil {
		return true
	}
	if err := r.Deliver(ctx, id, target, text); err != nil {
		r.Log.Warn("goal report not delivered", "goal", g.ID, "to", target, "err", err)
		return false
	}
	return true
}

// Target is where a goal reports: report_to, else the agent's home chat.
func (r *Runner) Target(g *Goal) string {
	if g.ReportTo != "" {
		return g.ReportTo
	}
	if r.Home != nil {
		return r.Home(g.Agent)
	}
	return ""
}
