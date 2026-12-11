package jobs

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// A hold is the owner's stop button (hk stop, /stop all). While one is on,
// no worker in any process claims a job of the agents it covers, except the
// kinds the queue's HoldPolicy lets through. The hold is a row in the jobs
// database, so a CLI process can set it while hk serve runs, and Claim
// checks it in the same statement that takes a job: nothing slips through
// between the check and the claim.

// AllAgents, as a hold's agent, holds every agent.
const AllAgents = "*"

// OwnerStopped is the last error of a job a hold canceled, and the reason
// given wherever a hold ends work.
const OwnerStopped = "stopped by the owner"

// Hold is one hold on the queue.
type Hold struct {
	Agent string // an agent's name, or AllAgents
	Since time.Time
	By    string // who set it: "cli", "chat", "dashboard"
}

// All reports whether the hold covers every agent.
func (h Hold) All() bool { return h.Agent == AllAgents }

// HoldPolicy says how holds treat each job kind.
type HoldPolicy struct {
	// Exempt kinds are never held or stopped: deliveries of replies that
	// are already written.
	Exempt []string
	// Resume kinds are handed back when a hold stops them, as on shutdown
	// (Release): pending again at their place in line, with the run that was
	// cut short not counted, so they carry on after the hold is lifted.
	// Every other kind is canceled, as /stop does, so nothing the owner
	// stopped runs again by itself.
	Resume []string
}

// Stopped is a running job that a hold stopped.
type Stopped struct {
	ID, Kind, Agent string
	Resumes         bool // handed back to run after the hold (HoldPolicy.Resume)
}

// Hold puts a hold on agent (AllAgents for every agent) and stops its
// running jobs, in one transaction, so no job can be claimed between the
// two. Pending jobs stay where they are and run once the hold is lifted.
// A hold that is already on keeps the time it started. It returns the hold
// as stored and the jobs it stopped. A worker running a stopped job loses
// its lease and stops within a second (Pool.Check).
func (q *Queue) Hold(ctx context.Context, agent, by string) (Hold, []Stopped, error) {
	agent = strings.TrimSpace(agent)
	if agent == "" {
		return Hold{}, nil, errors.New("hold: no agent")
	}
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return Hold{}, nil, err
	}
	defer tx.Rollback()
	now := q.now().UnixMilli()
	if _, err := tx.ExecContext(ctx, `INSERT INTO holds (agent, since, by) VALUES (?, ?, ?)
		ON CONFLICT (agent) DO NOTHING`, agent, now, by); err != nil {
		return Hold{}, nil, err
	}
	var h Hold
	var since int64
	if err := tx.QueryRowContext(ctx, `SELECT agent, since, by FROM holds WHERE agent = ?`, agent).
		Scan(&h.Agent, &since, &h.By); err != nil {
		return Hold{}, nil, err
	}
	h.Since = time.UnixMilli(since)

	match, args := q.heldRunning(agent)
	var stopped []Stopped
	collect := func(rows *sql.Rows, resumes bool) error {
		defer rows.Close()
		for rows.Next() {
			s := Stopped{Resumes: resumes}
			if err := rows.Scan(&s.ID, &s.Kind, &s.Agent); err != nil {
				return err
			}
			stopped = append(stopped, s)
		}
		return rows.Err()
	}
	if len(q.Policy.Resume) > 0 {
		in, kinds := placeholders(q.Policy.Resume)
		rows, err := tx.QueryContext(ctx, `UPDATE jobs SET status = 'pending', lease_owner = '', lease_until = 0,
			attempts = MAX(attempts - 1, 0), updated_at = ?
			WHERE `+match+` AND kind IN (`+in+`) RETURNING id, kind, agent`,
			append(append([]any{now}, args...), kinds...)...)
		if err != nil {
			return Hold{}, nil, err
		}
		if err := collect(rows, true); err != nil {
			return Hold{}, nil, err
		}
	}
	cancelWhere, cancelArgs := match, args
	if len(q.Policy.Resume) > 0 {
		in, kinds := placeholders(q.Policy.Resume)
		cancelWhere += ` AND kind NOT IN (` + in + `)`
		cancelArgs = append(append([]any{}, args...), kinds...)
	}
	rows, err := tx.QueryContext(ctx, `UPDATE jobs SET status = 'canceled', lease_owner = '', lease_until = 0,
		last_error = ?, updated_at = ? WHERE `+cancelWhere+` RETURNING id, kind, agent`,
		append([]any{OwnerStopped, now}, cancelArgs...)...)
	if err != nil {
		return Hold{}, nil, err
	}
	if err := collect(rows, false); err != nil {
		return Hold{}, nil, err
	}
	return h, stopped, tx.Commit()
}

// heldRunning is the condition for the running jobs a hold on agent stops:
// its own (or everyone's) and not of an exempt kind.
func (q *Queue) heldRunning(agent string) (string, []any) {
	where := `status = 'running'`
	var args []any
	if agent != AllAgents {
		where += ` AND agent = ?`
		args = append(args, agent)
	}
	if len(q.Policy.Exempt) > 0 {
		in, kinds := placeholders(q.Policy.Exempt)
		where += ` AND kind NOT IN (` + in + `)`
		args = append(args, kinds...)
	}
	return where, args
}

// Unhold lifts the hold on agent, or every hold when agent is empty, and
// returns the holds it lifted. Held jobs become claimable at once.
func (q *Queue) Unhold(ctx context.Context, agent string) ([]Hold, error) {
	where, args := ``, []any{}
	if agent != "" {
		where, args = ` WHERE agent = ?`, []any{agent}
	}
	rows, err := q.db.QueryContext(ctx, `DELETE FROM holds`+where+` RETURNING agent, since, by`, args...)
	if err != nil {
		return nil, err
	}
	return scanHolds(rows)
}

// Holds lists the holds that are on, the hold on every agent first.
func (q *Queue) Holds(ctx context.Context) ([]Hold, error) {
	rows, err := q.db.QueryContext(ctx, `SELECT agent, since, by FROM holds
		ORDER BY agent != '*', agent`)
	if err != nil {
		return nil, err
	}
	return scanHolds(rows)
}

// HeldFor returns the hold that covers agent (its own, or the one on every
// agent, whichever started first), or nil when agent may run.
func (q *Queue) HeldFor(ctx context.Context, agent string) (*Hold, error) {
	rows, err := q.db.QueryContext(ctx, `SELECT agent, since, by FROM holds
		WHERE agent = '*' OR agent = ? ORDER BY since LIMIT 1`, agent)
	if err != nil {
		return nil, err
	}
	hs, err := scanHolds(rows)
	if err != nil || len(hs) == 0 {
		return nil, err
	}
	return &hs[0], nil
}

// Covers reports whether one of holds stops agent.
func Covers(holds []Hold, agent string) bool {
	for _, h := range holds {
		if h.All() || h.Agent == agent {
			return true
		}
	}
	return false
}

func scanHolds(rows *sql.Rows) ([]Hold, error) {
	defer rows.Close()
	var out []Hold
	for rows.Next() {
		var h Hold
		var since int64
		if err := rows.Scan(&h.Agent, &since, &h.By); err != nil {
			return nil, err
		}
		h.Since = time.UnixMilli(since)
		out = append(out, h)
	}
	return out, rows.Err()
}

// holdClause is the part of Claim's query that skips held jobs, and its
// arguments: a job is claimable when its kind is exempt or no hold covers
// its agent.
func (q *Queue) holdClause() (string, []any) {
	free := `NOT EXISTS (SELECT 1 FROM holds h WHERE h.agent = '*' OR h.agent = j.agent)`
	if len(q.Policy.Exempt) == 0 {
		return ` AND ` + free, nil
	}
	in, kinds := placeholders(q.Policy.Exempt)
	return ` AND (j.kind IN (` + in + `) OR ` + free + `)`, kinds
}

func placeholders(vals []string) (string, []any) {
	args := make([]any, len(vals))
	for i, v := range vals {
		args[i] = v
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(vals)), ","), args
}
