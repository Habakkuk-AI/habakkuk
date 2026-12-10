package goals

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Outcomes of a check-in.
const (
	Running  = "running"  // its turn is going
	Recorded = "recorded" // the agent called goal_checkin
	Skipped  = "skipped"  // not run: a spending limit, a closed goal
	Failed   = "failed"   // the turn ended without goal_checkin
)

// PlanStep is one next step of a check-in's plan.
type PlanStep struct {
	Step string `json:"step"`
	Card string `json:"card,omitempty"` // the board card that does it
	Task string `json:"task,omitempty"` // a delegated task
	Now  bool   `json:"now,omitempty"`  // done in the check-in itself
}

// Checkin is one check-in of a goal. N counts from 1, the kickoff.
type Checkin struct {
	Goal     string
	N        int
	Slot     time.Time
	Job      string
	Session  string
	Outcome  string
	Health   string
	Status   string // the status the agent set: active, blocked or done
	Value    *float64
	Evidence string
	Summary  string
	Plan     []PlanStep
	Question string // what the agent needs answered
	Ask      string // who it asks: owner or an agent
	Reason   string // why it was skipped or failed
	Recorded int    // how many times goal_checkin was called
	Reported int    // how many of those were reported
	At       time.Time
}

const checkinColumns = `goal, n, slot, job, session, outcome, health, status, value, evidence, summary, plan,
	question, ask, reason, recorded, reported, at`

func scanCheckin(r interface{ Scan(...any) error }) (*Checkin, error) {
	var c Checkin
	var value sql.NullFloat64
	var slot, at int64
	var plan string
	if err := r.Scan(&c.Goal, &c.N, &slot, &c.Job, &c.Session, &c.Outcome, &c.Health, &c.Status, &value,
		&c.Evidence, &c.Summary, &plan, &c.Question, &c.Ask, &c.Reason, &c.Recorded, &c.Reported, &at); err != nil {
		return nil, err
	}
	c.Value = nullable(value)
	c.Slot, c.At = time.UnixMilli(slot), time.UnixMilli(at)
	_ = json.Unmarshal([]byte(plan), &c.Plan) // written by record; a bad row shows no plan
	return &c, nil
}

func (s *Store) checkins(ctx context.Context, query string, args ...any) ([]Checkin, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+checkinColumns+` FROM goal_checkins `+query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Checkin
	for rows.Next() {
		c, err := scanCheckin(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// Checkins returns a goal's last n check-ins, newest first.
func (s *Store) Checkins(ctx context.Context, goal string, n int) ([]Checkin, error) {
	return s.checkins(ctx, `WHERE goal = ? ORDER BY n DESC LIMIT ?`, goal, n)
}

// CheckinByJob returns the check-in a job started, or nil.
func (s *Store) CheckinByJob(ctx context.Context, job string) (*Checkin, error) {
	c, err := scanCheckin(s.db.QueryRowContext(ctx, `SELECT `+checkinColumns+` FROM goal_checkins WHERE job = ?`, job))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

// CheckinBySession returns the latest check-in that runs in a session, or
// nil when the session is not a check-in's.
func (s *Store) CheckinBySession(ctx context.Context, session string) (*Checkin, error) {
	if session == "" {
		return nil, nil
	}
	c, err := scanCheckin(s.db.QueryRowContext(ctx, `SELECT `+checkinColumns+` FROM goal_checkins
		WHERE session = ? ORDER BY at DESC LIMIT 1`, session))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

// begin records a check-in starting for a job, or returns the one the job
// already started (a rerun after a crash).
func (s *Store) begin(ctx context.Context, goal, job string, slot time.Time) (*Checkin, error) {
	if c, err := s.CheckinByJob(ctx, job); err != nil || c != nil {
		return c, err
	}
	for range 5 {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT coalesce(max(n), 0) + 1 FROM goal_checkins WHERE goal = ?`, goal).Scan(&n); err != nil {
			return nil, err
		}
		_, err := s.db.ExecContext(ctx, `INSERT INTO goal_checkins (goal, n, slot, job, outcome, at) VALUES (?, ?, ?, ?, ?, ?)`,
			goal, n, slot.UnixMilli(), job, Running, s.now().UnixMilli())
		if err == nil {
			return s.CheckinByJob(ctx, job)
		}
		if c, _ := s.CheckinByJob(ctx, job); c != nil {
			return c, nil // another process began it
		}
		// Another check-in of the same goal took this number: try the next.
	}
	return nil, errors.New("could not number the check-in")
}

// setSession records the session a check-in runs in and links it to the
// goal, so its spend and the work it started count for the goal.
func (s *Store) setSession(ctx context.Context, goal string, n int, session string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE goal_checkins SET session = ? WHERE goal = ? AND n = ?`, session, goal, n); err != nil {
		return err
	}
	return s.Link(ctx, goal, "session", session)
}

// finish ends a running check-in as skipped or failed, once.
func (s *Store) finish(ctx context.Context, goal string, n int, outcome, reason string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE goal_checkins SET outcome = ?, reason = ? WHERE goal = ? AND n = ?
		AND outcome = ?`, outcome, cut(reason, 500), goal, n, Running)
	if err != nil {
		return false, err
	}
	k, _ := res.RowsAffected()
	return k == 1, nil
}

// record stores what the agent reported with goal_checkin. A second call
// replaces the first; each bumps recorded, so the report waits for the
// last.
func (s *Store) record(ctx context.Context, c *Checkin) error {
	plan, _ := json.Marshal(c.Plan)
	if c.Plan == nil {
		plan = []byte("[]")
	}
	_, err := s.db.ExecContext(ctx, `UPDATE goal_checkins SET outcome = ?, health = ?, status = ?, value = ?,
		evidence = ?, summary = ?, plan = ?, question = ?, ask = ?, reason = '', recorded = recorded + 1
		WHERE goal = ? AND n = ?`, Recorded, c.Health, c.Status, dbFloat(c.Value), c.Evidence, c.Summary,
		string(plan), c.Question, c.Ask, c.Goal, c.N)
	return err
}

// markReported records that the report for a given recording was sent.
func (s *Store) markReported(ctx context.Context, goal string, n, upto int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE goal_checkins SET reported = ? WHERE goal = ? AND n = ? AND reported < ?`,
		upto, goal, n, upto)
	return err
}

// setProgress updates the goal from a recorded check-in.
func (s *Store) setProgress(ctx context.Context, id, health string, value *float64) error {
	q := `UPDATE goals SET health = ?, updated_at = ?, rev = rev + 1`
	args := []any{health, s.now().UnixMilli()}
	if value != nil {
		q += `, current = ?`
		args = append(args, *value)
	}
	_, err := s.db.ExecContext(ctx, q+` WHERE id = ?`, append(args, id)...)
	return err
}

// pending lists check-ins that need the settle loop: running ones whose
// turn may have ended, and recorded or failed ones not yet reported.
func (s *Store) pending(ctx context.Context) ([]Checkin, error) {
	return s.checkins(ctx, `WHERE (outcome = 'running' AND session <> '')
		OR (outcome = 'recorded' AND recorded > reported) ORDER BY at`)
}
