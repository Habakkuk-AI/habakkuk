// Package goals keeps an agent's goals: dated objectives it works on for
// weeks. Each active goal owns one schedule, whose slots are the goal's
// check-ins. A check-in is a turn of the agent in a fresh session, built
// from evidence Habakkuk gathers itself; the agent ends it with the
// goal_checkin tool, and Habakkuk writes the report from what it recorded.
//
// Goals give an agent a reason to act, never a permission: check-ins run
// under the same rules as any scheduled run. Every status change is a
// compare-and-swap on rev, so several processes can share the store.
package goals

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/core/jobs"
	"github.com/habakkuk-ai/habakkuk/internal/core/store"
	"github.com/habakkuk-ai/habakkuk/internal/work/schedule"
)

// Migrations for control.db; they follow the board migrations.
var Migrations = []store.Migration{{Version: 8, SQL: `
CREATE TABLE goals (
	id           TEXT PRIMARY KEY,
	agent        TEXT NOT NULL,
	config_key   TEXT NOT NULL DEFAULT '',
	title        TEXT NOT NULL,
	detail       TEXT NOT NULL DEFAULT '',
	measure      TEXT NOT NULL DEFAULT '',
	target       REAL,
	unit         TEXT NOT NULL DEFAULT '',
	baseline     REAL,
	current      REAL,
	due          INTEGER NOT NULL DEFAULT 0,
	checkin      TEXT NOT NULL,
	schedule     TEXT NOT NULL DEFAULT '',
	report_to    TEXT NOT NULL DEFAULT '',
	ask          TEXT NOT NULL DEFAULT 'owner',
	report       TEXT NOT NULL DEFAULT 'every' CHECK (report IN ('every','changes')),
	parent       TEXT NOT NULL DEFAULT '',
	status       TEXT NOT NULL CHECK (status IN
	             ('proposed','active','paused','blocked','done','missed','dropped')),
	health       TEXT NOT NULL DEFAULT '' CHECK (health IN ('','on_track','at_risk','off_track')),
	reports_to   TEXT NOT NULL DEFAULT 'owner',
	source       TEXT NOT NULL CHECK (source IN ('config','chat','cli','dashboard','agent')),
	created_by   TEXT NOT NULL,
	tainted      INTEGER NOT NULL DEFAULT 0,
	rev          INTEGER NOT NULL DEFAULT 0,
	created_at   INTEGER NOT NULL,
	updated_at   INTEGER NOT NULL,
	closed_at    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX goals_agent ON goals (agent, status);
CREATE UNIQUE INDEX goals_config ON goals (agent, config_key) WHERE config_key <> '';
CREATE INDEX goals_schedule ON goals (schedule) WHERE schedule <> '';
CREATE TABLE goal_checkins (
	goal       TEXT NOT NULL,
	n          INTEGER NOT NULL,
	slot       INTEGER NOT NULL,
	job        TEXT NOT NULL,
	session    TEXT NOT NULL DEFAULT '',
	outcome    TEXT NOT NULL CHECK (outcome IN ('running','recorded','skipped','failed')),
	health     TEXT NOT NULL DEFAULT '',
	status     TEXT NOT NULL DEFAULT '',
	value      REAL,
	evidence   TEXT NOT NULL DEFAULT '',
	summary    TEXT NOT NULL DEFAULT '',
	plan       TEXT NOT NULL DEFAULT '[]',
	question   TEXT NOT NULL DEFAULT '',
	ask        TEXT NOT NULL DEFAULT '',
	reason     TEXT NOT NULL DEFAULT '',
	recorded   INTEGER NOT NULL DEFAULT 0,
	reported   INTEGER NOT NULL DEFAULT 0,
	at         INTEGER NOT NULL,
	PRIMARY KEY (goal, n)
);
CREATE UNIQUE INDEX goal_checkins_job ON goal_checkins (job);
CREATE INDEX goal_checkins_session ON goal_checkins (session) WHERE session <> '';
CREATE INDEX goal_checkins_open ON goal_checkins (outcome, reported);
CREATE TABLE goal_links (
	goal  TEXT NOT NULL,
	kind  TEXT NOT NULL CHECK (kind IN ('card','schedule','subturn','session')),
	ref   TEXT NOT NULL,
	at    INTEGER NOT NULL,
	PRIMARY KEY (goal, kind, ref)
);
CREATE INDEX goal_links_ref ON goal_links (kind, ref);
CREATE TABLE goal_events (
	id     INTEGER PRIMARY KEY,
	goal   TEXT NOT NULL,
	actor  TEXT NOT NULL,
	kind   TEXT NOT NULL,
	detail TEXT NOT NULL DEFAULT '',
	at     INTEGER NOT NULL
);
CREATE INDEX goal_events_goal ON goal_events (goal, id);
`}}

// Status is where a goal is in its life.
type Status string

const (
	Proposed Status = "proposed" // waiting for the owner's yes; runs nothing
	Active   Status = "active"
	Paused   Status = "paused"
	Blocked  Status = "blocked" // still checked in on; reports shrink to a line
	Done     Status = "done"
	Missed   Status = "missed"
	Dropped  Status = "dropped"
)

// Open reports whether a goal in this status still runs check-ins.
func (s Status) Open() bool { return s == Active || s == Blocked }

// Closed reports whether the goal has ended.
func (s Status) Closed() bool { return s == Done || s == Missed || s == Dropped }

// Health is the agent's judgement at the last check-in.
const (
	OnTrack  = "on_track"
	AtRisk   = "at_risk"
	OffTrack = "off_track"
)

// Where a goal came from.
const (
	SourceConfig    = "config"
	SourceChat      = "chat"
	SourceCLI       = "cli"
	SourceDashboard = "dashboard"
	SourceAgent     = "agent"
)

// User is the actor for changes the owner makes from the CLI, a chat
// command or the dashboard.
const User = "user"

// Report modes.
const (
	ReportEvery   = "every"
	ReportChanges = "changes"
)

// ScheduleName is the name of the schedule a goal owns.
func ScheduleName(goalID string) string { return "goal:" + goalID }

// Goal is one objective of one agent.
type Goal struct {
	ID        string
	Agent     string
	ConfigKey string // the key under agents.<agent>.goals, or ""
	Title     string
	Detail    string // why it matters, limits, the owner's own words
	Measure   string // how progress is measured, in plain words
	Target    *float64
	Unit      string
	Baseline  *float64
	Current   *float64
	Due       time.Time // end of the due day; zero for an ongoing goal
	Checkin   string    // the cadence as written: daily, weekly, "mon 09:00" or cron
	Schedule  string    // the schedule this goal owns, while it has one
	ReportTo  string    // a hk send target; "" is the agent's home chat
	Ask       string    // who answers when it is blocked: owner or an agent
	Report    string    // every or changes
	Parent    string    // another goal's id
	Status    Status
	Health    string
	ReportsTo string // a person key; "owner" for now
	Source    string
	CreatedBy string
	Tainted   bool
	Rev       int
	CreatedAt time.Time
	UpdatedAt time.Time
	ClosedAt  time.Time
}

// Defaults for a store; the config's goals section overrides them.
const (
	DefaultCheckin   = "weekly"
	DefaultMaxActive = 5
	// MinInterval is the shortest gap between two check-ins. More often
	// than that is a schedule's job.
	MinInterval = 6 * time.Hour
)

// Store keeps goals in control.db.
type Store struct {
	db    *sql.DB
	sched *schedule.Store
	loc   *time.Location
	now   func() time.Time
	// MaxActive caps an agent's active goals (default 5).
	MaxActive int
	// Deliver resolves where a goal's check-ins ask for approvals: the
	// reply address of its report chat (report_to, else the agent's home).
	// Nil, or an empty result, means no chat: calls that need a person are
	// denied, as in a schedule with no chat.
	DeliverTo func(agent, reportTo string) json.RawMessage
	// Known reports whether an agent exists; nil accepts any name.
	Known func(agent string) bool
	// Checkin is the default cadence (goals.checkin); default weekly.
	Checkin string
}

func NewStore(db *sql.DB, sched *schedule.Store, loc *time.Location) *Store {
	if loc == nil {
		loc = time.Local
	}
	return &Store{db: db, sched: sched, loc: loc, now: time.Now, MaxActive: DefaultMaxActive}
}

// Location is the timezone due dates and cadences are read in.
func (s *Store) Location() *time.Location { return s.loc }

// SetClock replaces the store's clock, for tests.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

const columns = `id, agent, config_key, title, detail, measure, target, unit, baseline, current, due,
	checkin, schedule, report_to, ask, report, parent, status, health, reports_to, source, created_by,
	tainted, rev, created_at, updated_at, closed_at`

func scan(r interface{ Scan(...any) error }) (*Goal, error) {
	var g Goal
	var target, baseline, current sql.NullFloat64
	var due, created, updated, closed int64
	if err := r.Scan(&g.ID, &g.Agent, &g.ConfigKey, &g.Title, &g.Detail, &g.Measure, &target, &g.Unit,
		&baseline, &current, &due, &g.Checkin, &g.Schedule, &g.ReportTo, &g.Ask, &g.Report, &g.Parent,
		&g.Status, &g.Health, &g.ReportsTo, &g.Source, &g.CreatedBy, &g.Tainted, &g.Rev, &created, &updated,
		&closed); err != nil {
		return nil, err
	}
	g.Target, g.Baseline, g.Current = nullable(target), nullable(baseline), nullable(current)
	if due > 0 {
		g.Due = time.Unix(due, 0)
	}
	g.CreatedAt, g.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
	if closed > 0 {
		g.ClosedAt = time.UnixMilli(closed)
	}
	return &g, nil
}

func nullable(n sql.NullFloat64) *float64 {
	if !n.Valid {
		return nil
	}
	v := n.Float64
	return &v
}

func dbFloat(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func dueUnix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// Get returns one goal by id.
func (s *Store) Get(ctx context.Context, id string) (*Goal, error) {
	g, err := scan(s.db.QueryRowContext(ctx, `SELECT `+columns+` FROM goals WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("no goal %s", id)
	}
	return g, err
}

// Resolve finds a goal by its id, a unique prefix of four characters or
// more (with or without "gol_"), or AGENT/KEY for a config goal.
func (s *Store) Resolve(ctx context.Context, ref string) (*Goal, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, errors.New("which goal? give its id")
	}
	if ag, key, ok := strings.Cut(ref, "/"); ok {
		g, err := scan(s.db.QueryRowContext(ctx, `SELECT `+columns+` FROM goals WHERE agent = ? AND config_key = ?`, ag, key))
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("no goal %s in config.yaml", ref)
		}
		return g, err
	}
	if g, err := s.Get(ctx, ref); err == nil {
		return g, nil
	}
	short := strings.TrimPrefix(ref, "gol_")
	if len(short) < 4 {
		return nil, fmt.Errorf("no goal %s", ref)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM goals WHERE id LIKE ? LIMIT 2`, "gol_"+short+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []*Goal
	for rows.Next() {
		g, err := scan(rows)
		if err != nil {
			return nil, err
		}
		found = append(found, g)
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("no goal %s", ref)
	case 1:
		return found[0], nil
	}
	return nil, fmt.Errorf("%s matches more than one goal; give more of the id", ref)
}

// Filter narrows List.
type Filter struct {
	Agent string
	// All includes closed goals (done, missed, dropped); otherwise only
	// open, paused and proposed ones are listed.
	All bool
}

// List returns goals: blocked first, then by agent and creation.
func (s *Store) List(ctx context.Context, f Filter) ([]Goal, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM goals
		WHERE (? = '' OR agent = ?) AND (? OR status NOT IN ('done','missed','dropped'))
		ORDER BY status = 'blocked' DESC, agent, created_at`, f.Agent, f.Agent, f.All)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Goal
	for rows.Next() {
		g, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *g)
	}
	return out, rows.Err()
}

// BySchedule returns the goal that owns a schedule, or nil.
func (s *Store) BySchedule(ctx context.Context, scheduleID string) (*Goal, error) {
	g, err := scan(s.db.QueryRowContext(ctx, `SELECT `+columns+` FROM goals WHERE schedule = ?`, scheduleID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return g, err
}

// Create saves a new goal. An active goal gets its schedule; the caller
// queues its kickoff check-in (Checkins.Kickoff).
func (s *Store) Create(ctx context.Context, g Goal, actor string) (*Goal, error) {
	if g.Status == "" {
		g.Status = Active
	}
	if g.Status != Active && g.Status != Proposed {
		return nil, fmt.Errorf("a new goal is active or proposed, not %s", g.Status)
	}
	if err := s.validate(ctx, &g, true); err != nil {
		return nil, err
	}
	if g.Status == Active {
		if err := s.roomFor(ctx, g.Agent, ""); err != nil {
			return nil, err
		}
	}
	now := s.now()
	g.ID, g.CreatedAt, g.UpdatedAt, g.Rev = jobs.NewID("gol"), now, now, 0
	if g.ReportsTo == "" {
		g.ReportsTo = "owner"
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO goals (id, agent, config_key, title, detail, measure, target,
		unit, baseline, current, due, checkin, report_to, ask, report, parent, status, reports_to, source,
		created_by, tainted, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		g.ID, g.Agent, g.ConfigKey, g.Title, g.Detail, g.Measure, dbFloat(g.Target), g.Unit, dbFloat(g.Baseline),
		dbFloat(g.Current), dueUnix(g.Due), g.Checkin, g.ReportTo, g.Ask, g.Report, g.Parent, g.Status, g.ReportsTo,
		g.Source, g.CreatedBy, g.Tainted, now.UnixMilli(), now.UnixMilli())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, fmt.Errorf("agent %s already has a goal %s", g.Agent, g.ConfigKey)
		}
		return nil, err
	}
	s.event(ctx, g.ID, actor, "created", string(g.Status)+" from "+g.Source)
	if g.Status == Active {
		if err := s.ensureSchedule(ctx, &g); err != nil {
			// Undo the half-made goal; the schedule error is what matters.
			_, _ = s.db.ExecContext(ctx, `DELETE FROM goals WHERE id = ?`, g.ID)
			_, _ = s.db.ExecContext(ctx, `DELETE FROM goal_events WHERE goal = ?`, g.ID)
			return nil, err
		}
	}
	return s.Get(ctx, g.ID)
}

// validate checks and normalizes a goal's fields. isNew also checks that
// a due date is in the future.
func (s *Store) validate(ctx context.Context, g *Goal, isNew bool) error {
	g.Agent, g.Title = strings.TrimSpace(g.Agent), strings.TrimSpace(g.Title)
	if g.Agent == "" || g.Title == "" {
		return errors.New("a goal needs an agent and a title")
	}
	if s.Known != nil && !s.Known(g.Agent) {
		return fmt.Errorf("unknown agent %q", g.Agent)
	}
	if len(g.Title) > 200 {
		return errors.New("keep the title under 200 characters; put the rest in detail")
	}
	if g.Checkin = strings.TrimSpace(g.Checkin); g.Checkin == "" {
		g.Checkin = s.Checkin
	}
	if g.Checkin == "" {
		g.Checkin = DefaultCheckin
	}
	if _, err := Cadence(g.Checkin, s.loc); err != nil {
		return err
	}
	if g.Report == "" {
		g.Report = ReportEvery
	}
	if g.Report != ReportEvery && g.Report != ReportChanges {
		return fmt.Errorf("report %q: want every or changes", g.Report)
	}
	if g.Ask = strings.TrimSpace(g.Ask); g.Ask == "" {
		g.Ask = "owner"
	}
	if g.Ask != "owner" && s.Known != nil && !s.Known(g.Ask) {
		return fmt.Errorf("ask %q: want owner or a configured agent", g.Ask)
	}
	for _, v := range []*float64{g.Target, g.Baseline, g.Current} {
		if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0)) {
			return errors.New("target, baseline and current must be plain numbers")
		}
	}
	if isNew && !g.Due.IsZero() && !g.Due.After(s.now()) {
		return fmt.Errorf("due date %s has already passed", g.Due.In(s.loc).Format("2006-01-02"))
	}
	if g.Parent != "" {
		p, err := s.Get(ctx, g.Parent)
		if err != nil {
			return fmt.Errorf("parent: %w", err)
		}
		for hop, at := 0, p; at != nil; hop++ {
			if at.ID == g.ID || hop > 20 {
				return errors.New("parent would make a loop of goals")
			}
			if at.Parent == "" {
				break
			}
			if at, err = s.Get(ctx, at.Parent); err != nil {
				break
			}
		}
	}
	return nil
}

// roomFor refuses a goal that would take an agent past MaxActive; except
// is a goal already counted.
func (s *Store) roomFor(ctx context.Context, agentName, except string) error {
	limit := s.MaxActive
	if limit <= 0 {
		limit = DefaultMaxActive
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM goals WHERE agent = ? AND status IN ('active','blocked')
		AND id <> ?`, agentName, except).Scan(&n); err != nil {
		return err
	}
	if n >= limit {
		return fmt.Errorf("agent %s already has %d active goals (goals.max_active is %d): finish, pause or drop one first", agentName, n, limit)
	}
	return nil
}

// ensureSchedule gives an open goal its check-in schedule, enabled, or
// creates one. The schedule's prompt is built at run time.
func (s *Store) ensureSchedule(ctx context.Context, g *Goal) error {
	spec, err := Cadence(g.Checkin, s.loc)
	if err != nil {
		return err
	}
	if g.Schedule != "" {
		sc, err := s.sched.Get(ctx, g.Schedule)
		if err == nil && sc.Spec == spec {
			if !sc.Enabled {
				return s.sched.SetEnabled(ctx, sc.ID, true)
			}
			return nil
		}
		if err == nil {
			// The cadence changed: a fresh schedule.
			if err := s.sched.Delete(ctx, sc.ID); err != nil {
				return err
			}
		}
	}
	var to json.RawMessage
	if s.DeliverTo != nil {
		to = s.DeliverTo(g.Agent, g.ReportTo)
	}
	sc, err := s.sched.Create(ctx, schedule.Schedule{Agent: g.Agent, Name: ScheduleName(g.ID), Spec: spec,
		Prompt: "Check in on goal " + g.ID + " (the prompt is built for each run).", DeliverTo: to, Tainted: g.Tainted})
	if err != nil {
		return err
	}
	g.Schedule = sc.ID
	_, err = s.db.ExecContext(ctx, `UPDATE goals SET schedule = ? WHERE id = ?`, sc.ID, g.ID)
	return err
}

// pauseSchedule stops a goal's check-ins without losing the schedule.
func (s *Store) pauseSchedule(ctx context.Context, g *Goal) error {
	if g.Schedule == "" {
		return nil
	}
	if sc, err := s.sched.Get(ctx, g.Schedule); err == nil && sc.Enabled {
		return s.sched.SetEnabled(ctx, g.Schedule, false)
	}
	return nil
}

// NextCheckin is when the goal's next check-in runs, or zero.
func (s *Store) NextCheckin(ctx context.Context, g *Goal) time.Time {
	if g.Schedule == "" || !g.Status.Open() {
		return time.Time{}
	}
	sc, err := s.sched.Get(ctx, g.Schedule)
	if err != nil || !sc.Enabled {
		return time.Time{}
	}
	return sc.NextRun
}

// ErrConflict means another process changed the goal first.
var ErrConflict = errors.New("the goal changed meanwhile; try again")

// SetStatus moves a goal to a new status, compare-and-swap on rev, and
// starts or stops its check-ins to match. note is kept in the goal's
// events.
func (s *Store) SetStatus(ctx context.Context, id string, to Status, actor, note string) (*Goal, error) {
	g, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if g.Status == to {
		return g, nil
	}
	if err := allowed(g.Status, to); err != nil {
		return nil, err
	}
	if to.Open() && !g.Status.Open() {
		if err := s.roomFor(ctx, g.Agent, g.ID); err != nil {
			return nil, err
		}
		if to == Active && !g.Due.IsZero() && !g.Due.After(s.now()) {
			return nil, fmt.Errorf("goal %s was due %s: set a new due date first (hk goals edit %s -due YYYY-MM-DD)",
				g.ID, g.Due.In(s.loc).Format("2006-01-02"), g.ID)
		}
	}
	closed := int64(0)
	if to.Closed() {
		closed = s.now().UnixMilli()
	}
	res, err := s.db.ExecContext(ctx, `UPDATE goals SET status = ?, rev = rev + 1, updated_at = ?, closed_at = ?
		WHERE id = ? AND rev = ?`, to, s.now().UnixMilli(), closed, g.ID, g.Rev)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, ErrConflict
	}
	detail := string(g.Status) + " -> " + string(to)
	if note != "" {
		detail += ": " + note
	}
	s.event(ctx, g.ID, actor, "status", detail)
	g.Status = to
	if to.Open() {
		if err := s.ensureSchedule(ctx, g); err != nil {
			return g, err
		}
	} else if err := s.pauseSchedule(ctx, g); err != nil {
		return g, err
	}
	return s.Get(ctx, g.ID)
}

// allowed says which status changes make sense.
func allowed(from, to Status) error {
	switch to {
	case Active:
		// approve, resume, reopen, unblock
		return nil
	case Proposed:
		return errors.New("a goal can't go back to proposed")
	case Paused:
		if from.Open() {
			return nil
		}
	case Blocked:
		if from.Open() {
			return nil
		}
	case Done, Dropped:
		if from != Done && from != Dropped {
			return nil
		}
	case Missed:
		if from.Open() || from == Paused {
			return nil
		}
	default:
		return fmt.Errorf("unknown status %q", to)
	}
	return fmt.Errorf("a %s goal can't become %s", from, to)
}

// Changes are the fields an edit sets; nil leaves a field as it is.
type Changes struct {
	Title, Detail, Measure, Unit, Checkin, ReportTo, Ask, Report, Parent *string
	Target, Baseline                                                     *float64
	Due                                                                  *time.Time
	ClearTarget                                                          bool
}

// ErrConfigGoal refuses an edit to a goal that config.yaml sets.
var ErrConfigGoal = errors.New("this goal is set in config.yaml: edit it there")

// Edit changes a goal's fields. A config goal is changed only by the
// config sync (actor "config").
func (s *Store) Edit(ctx context.Context, id string, c Changes, actor string) (*Goal, error) {
	g, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if g.ConfigKey != "" && actor != SourceConfig {
		return nil, fmt.Errorf("%w (agents.%s.goals.%s)", ErrConfigGoal, g.Agent, g.ConfigKey)
	}
	old := *g
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = strings.TrimSpace(*v)
		}
	}
	set(&g.Title, c.Title)
	set(&g.Detail, c.Detail)
	set(&g.Measure, c.Measure)
	set(&g.Unit, c.Unit)
	set(&g.Checkin, c.Checkin)
	set(&g.ReportTo, c.ReportTo)
	set(&g.Ask, c.Ask)
	set(&g.Report, c.Report)
	set(&g.Parent, c.Parent)
	if c.Target != nil {
		g.Target = c.Target
	}
	if c.ClearTarget {
		g.Target = nil
	}
	if c.Baseline != nil {
		g.Baseline = c.Baseline
	}
	if c.Due != nil {
		g.Due = *c.Due
	}
	if err := s.validate(ctx, g, false); err != nil {
		return nil, err
	}
	if c.Due != nil && !g.Due.IsZero() && !g.Due.After(s.now()) {
		return nil, fmt.Errorf("due date %s has already passed", g.Due.In(s.loc).Format("2006-01-02"))
	}
	res, err := s.db.ExecContext(ctx, `UPDATE goals SET title = ?, detail = ?, measure = ?, target = ?, unit = ?,
		baseline = ?, due = ?, checkin = ?, report_to = ?, ask = ?, report = ?, parent = ?, rev = rev + 1, updated_at = ?
		WHERE id = ? AND rev = ?`, g.Title, g.Detail, g.Measure, dbFloat(g.Target), g.Unit, dbFloat(g.Baseline),
		dueUnix(g.Due), g.Checkin, g.ReportTo, g.Ask, g.Report, g.Parent, s.now().UnixMilli(), g.ID, g.Rev)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, ErrConflict
	}
	if diff := describeChanges(&old, g); diff != "" {
		s.event(ctx, g.ID, actor, "edited", diff)
	}
	if g.Status.Open() && (old.Checkin != g.Checkin || old.ReportTo != g.ReportTo) {
		if old.ReportTo != g.ReportTo && g.Schedule != "" {
			// The report chat is where approvals are asked: a new schedule.
			if err := s.sched.Delete(ctx, g.Schedule); err != nil {
				return nil, err
			}
			g.Schedule = ""
		}
		if err := s.ensureSchedule(ctx, g); err != nil {
			return nil, err
		}
	}
	return s.Get(ctx, g.ID)
}

func describeChanges(a, b *Goal) string {
	var parts []string
	add := func(name, x, y string) {
		if x != y {
			parts = append(parts, fmt.Sprintf("%s %q -> %q", name, x, y))
		}
	}
	add("title", a.Title, b.Title)
	add("measure", a.Measure, b.Measure)
	add("target", num(a.Target), num(b.Target))
	add("baseline", num(a.Baseline), num(b.Baseline))
	add("due", dateOr(a.Due, "none"), dateOr(b.Due, "none"))
	add("checkin", a.Checkin, b.Checkin)
	add("report_to", a.ReportTo, b.ReportTo)
	add("ask", a.Ask, b.Ask)
	add("report", a.Report, b.Report)
	add("parent", a.Parent, b.Parent)
	if a.Detail != b.Detail {
		parts = append(parts, "detail changed")
	}
	return strings.Join(parts, "; ")
}

func dateOr(t time.Time, none string) string {
	if t.IsZero() {
		return none
	}
	return t.Format("2006-01-02")
}

// event records something that happened to a goal. A failure to record is
// not the change's failure.
func (s *Store) event(ctx context.Context, goal, actor, kind, detail string) {
	_, _ = s.db.ExecContext(ctx, `INSERT INTO goal_events (goal, actor, kind, detail, at) VALUES (?, ?, ?, ?, ?)`,
		goal, actor, kind, detail, s.now().UnixMilli())
}

// Event is one entry in a goal's history.
type Event struct {
	Actor, Kind, Detail string
	At                  time.Time
}

// Events returns a goal's last n events, oldest first.
func (s *Store) Events(ctx context.Context, goal string, n int) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT actor, kind, detail, at FROM
		(SELECT * FROM goal_events WHERE goal = ? ORDER BY id DESC LIMIT ?) ORDER BY id`, goal, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var at int64
		if err := rows.Scan(&e.Actor, &e.Kind, &e.Detail, &at); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(at)
		out = append(out, e)
	}
	return out, rows.Err()
}

// Link records that a card, schedule, delegated task or session worked
// for a goal.
func (s *Store) Link(ctx context.Context, goal, kind, ref string) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO goal_links (goal, kind, ref, at) VALUES (?, ?, ?, ?)`,
		goal, kind, ref, s.now().UnixMilli())
	return err
}

// Links returns a goal's links of one kind ("" for all), oldest first.
func (s *Store) Links(ctx context.Context, goal, kind string) ([]LinkRef, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT kind, ref, at FROM goal_links WHERE goal = ? AND (? = '' OR kind = ?)
		ORDER BY at`, goal, kind, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LinkRef
	for rows.Next() {
		var l LinkRef
		var at int64
		if err := rows.Scan(&l.Kind, &l.Ref, &at); err != nil {
			return nil, err
		}
		l.At = time.UnixMilli(at)
		out = append(out, l)
	}
	return out, rows.Err()
}

// LinkRef is one linked piece of work.
type LinkRef struct {
	Kind, Ref string
	At        time.Time
}

// ParseChange reads one field edit, as /goals edit and hk goals edit take
// it: title, detail, measure, target (a number, or none), unit, baseline,
// due (YYYY-MM-DD or none), checkin, to (report_to), ask, report, parent.
func ParseChange(field, value string, loc *time.Location) (Changes, error) {
	var c Changes
	v := strings.TrimSpace(value)
	switch strings.ToLower(field) {
	case "title":
		c.Title = &v
	case "detail":
		c.Detail = &v
	case "measure":
		c.Measure = &v
	case "unit":
		c.Unit = &v
	case "checkin":
		c.Checkin = &v
	case "to", "report_to":
		c.ReportTo = &v
	case "ask":
		c.Ask = &v
	case "report":
		c.Report = &v
	case "parent":
		c.Parent = &v
	case "target", "baseline":
		if strings.EqualFold(v, "none") && field == "target" {
			c.ClearTarget = true
			break
		}
		f, err := strconv.ParseFloat(strings.NewReplacer(",", "", "$", "").Replace(v), 64)
		if err != nil {
			return c, fmt.Errorf("%s %q: want a number", field, v)
		}
		if field == "target" {
			c.Target = &f
		} else {
			c.Baseline = &f
		}
	case "due":
		d, err := ParseDue(v, loc)
		if err != nil {
			return c, err
		}
		c.Due = &d
	default:
		return c, fmt.Errorf("can't edit %q: title, detail, measure, target, unit, baseline, due, checkin, to, ask, report or parent", field)
	}
	return c, nil
}
