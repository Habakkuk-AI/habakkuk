package goals

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/agent"
	"github.com/habakkuk-ai/habakkuk/internal/config"
	"github.com/habakkuk-ai/habakkuk/internal/core/jobs"
	"github.com/habakkuk-ai/habakkuk/internal/core/session"
	"github.com/habakkuk-ai/habakkuk/internal/core/store"
	"github.com/habakkuk-ai/habakkuk/internal/tools"
	"github.com/habakkuk-ai/habakkuk/internal/work/board"
	"github.com/habakkuk-ai/habakkuk/internal/work/schedule"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type delivery struct{ id, target, text string }

type rig struct {
	t     *testing.T
	st    *Store
	q     *jobs.Queue
	sched *schedule.Scheduler
	run   *Runner
	tools *Tools
	board *board.Store
	now   time.Time
	loc   *time.Location
	mu    sync.Mutex
	sent  []delivery
	posts []delivery
}

// schema is control.db with the packages goals builds on, and no-ops for
// the steps of others.
func schema() []store.Migration {
	ms := slices.Concat(jobs.Migrations, schedule.Migrations, board.Migrations, Migrations)
	have := map[int]bool{}
	for _, m := range ms {
		have[m.Version] = true
	}
	for v := 1; v <= Migrations[0].Version; v++ {
		if !have[v] {
			ms = append(ms, store.Migration{Version: v, SQL: "SELECT 1"})
		}
	}
	slices.SortStableFunc(ms, func(a, b store.Migration) int { return a.Version - b.Version })
	return ms
}

func newRig(t *testing.T) *rig {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	control, err := store.Open(ctx, filepath.Join(dir, "control.db"), schema())
	if err != nil {
		t.Fatal(err)
	}
	transcripts, err := store.Open(ctx, filepath.Join(dir, "transcripts.db"), session.Migrations)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { control.Close(); transcripts.Close() })
	loc, _ := time.LoadLocation("America/Toronto")
	r := &rig{t: t, q: jobs.NewQueue(control), loc: loc}
	r.now = time.Date(2026, 12, 7, 8, 30, 0, 0, loc) // a Monday
	clock := func() time.Time { return r.now }
	ss := schedule.NewStore(control, loc)
	ss.SetClock(clock)
	r.st = NewStore(control, ss, loc)
	r.st.SetClock(clock)
	r.st.Known = func(n string) bool { return n == "sales" || n == "ops" }
	r.st.DeliverTo = func(agentName, reportTo string) json.RawMessage {
		return json.RawMessage(`{"account":"slack","conversation":"C0SALES"}`)
	}
	specs := map[string]*agent.Spec{}
	for _, n := range []string{"sales", "ops"} {
		specs[n] = &agent.Spec{Name: n, Dir: dir, Workspace: dir}
	}
	runner := &agent.Runner{Agents: specs, Sessions: session.NewStore(transcripts), Queue: r.q, Log: quiet}
	r.sched = &schedule.Scheduler{Store: ss, Queue: r.q, Runner: runner, Log: quiet}
	r.board = board.NewStore(control, r.q)
	r.run = &Runner{Store: r.st, Sched: r.sched, Queue: r.q, Board: r.board, Log: quiet,
		Home: func(string) string { return "slack:C0SALES" },
		Deliver: func(_ context.Context, id, target, text string) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			for _, d := range r.sent {
				if d.id == id {
					return nil // idempotent, as the gateway is
				}
			}
			r.sent = append(r.sent, delivery{id, target, text})
			return nil
		}}
	r.sched.Goal = r.run.Handle
	r.tools = &Tools{Runner: r.run,
		Here: func(context.Context, string) json.RawMessage {
			return json.RawMessage(`{"account":"slack","conversation":"C0SALES"}`)
		},
		Post: func(_ context.Context, id string, _ json.RawMessage, text string) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.posts = append(r.posts, delivery{id: id, text: text})
			return nil
		}}
	return r
}

func f(v float64) *float64 { return &v }

func (r *rig) revenueGoal() *Goal {
	r.t.Helper()
	due, _ := ParseDue("2027-03-31", r.loc)
	g, err := r.st.Create(context.Background(), Goal{Agent: "sales", Title: "Reach $20,000 in monthly revenue",
		Measure: "Revenue for the last full month", Target: f(20000), Unit: "USD/month", Baseline: f(12400),
		Current: f(12400), Due: due, Checkin: "mon 09:00", Source: SourceCLI, CreatedBy: User}, User)
	if err != nil {
		r.t.Fatal(err)
	}
	return g
}

// startCheckin queues an extra check-in and runs its slot's job, the way
// the serving process does; it returns the turn's job.
func (r *rig) startCheckin(g *Goal) *jobs.Job {
	r.t.Helper()
	ctx := context.Background()
	r.now = r.now.Add(time.Hour) // each extra run's job id has its time
	if _, err := r.run.Kickoff(ctx, g); err != nil {
		r.t.Fatal(err)
	}
	j, err := r.q.Claim(ctx, "w", time.Minute, schedule.KindScheduled)
	if err != nil || j == nil {
		r.t.Fatalf("no slot job: %v", err)
	}
	turnID, err := r.sched.Handle(ctx, j, "w")
	if err != nil {
		r.t.Fatal(err)
	}
	r.q.Complete(ctx, j.ID, "w", turnID)
	turn, err := r.q.Get(ctx, turnID)
	if err != nil {
		r.t.Fatal(err)
	}
	return turn
}

func (r *rig) endTurn(turn *jobs.Job, reply string) {
	r.t.Helper()
	ctx := context.Background()
	j, err := r.q.Claim(ctx, "w", time.Minute, agent.KindTurn)
	if err != nil || j == nil || j.ID != turn.ID {
		r.t.Fatalf("turn not claimable: %v %v", j, err)
	}
	r.q.Complete(ctx, j.ID, "w", reply)
}

func sessionOf(t *testing.T, turn *jobs.Job) string {
	var p agent.TurnPayload
	if err := turn.Decode(&p); err != nil {
		t.Fatal(err)
	}
	return p.Session
}

func (r *rig) deliveries() []delivery {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sent)
}

func TestCreateGivesAnActiveGoalItsSchedule(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	g := r.revenueGoal()
	if g.Status != Active || g.Schedule == "" || !strings.HasPrefix(g.ID, "gol_") {
		t.Fatalf("goal: %+v", g)
	}
	sc, err := r.sched.Store.Get(ctx, g.Schedule)
	if err != nil {
		t.Fatal(err)
	}
	if sc.Name != ScheduleName(g.ID) || sc.Spec != "0 9 * * 1" || !sc.Enabled || len(sc.DeliverTo) == 0 {
		t.Fatalf("schedule: %+v", sc)
	}
	// End of March 31 in the config's zone.
	if d := g.Due.In(r.loc); d.Day() != 31 || d.Hour() != 23 {
		t.Fatalf("due %v", d)
	}
	p, err := r.st.Create(ctx, Goal{Agent: "sales", Title: "Hire a cleaner", Status: Proposed, Source: SourceChat, CreatedBy: "sales"}, "sales")
	if err != nil || p.Schedule != "" {
		t.Fatalf("a proposed goal got a schedule: %+v %v", p, err)
	}
}

func TestCreateRefusesBadGoals(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	past, _ := ParseDue("2026-11-01", r.loc)
	for name, g := range map[string]Goal{
		"no title":      {Agent: "sales"},
		"unknown agent": {Agent: "nobody", Title: "x"},
		"too often":     {Agent: "sales", Title: "x", Checkin: "0 * * * *"},
		"bad cadence":   {Agent: "sales", Title: "x", Checkin: "every so often"},
		"past due":      {Agent: "sales", Title: "x", Due: past},
		"bad ask":       {Agent: "sales", Title: "x", Ask: "stranger"},
		"bad report":    {Agent: "sales", Title: "x", Report: "sometimes"},
	} {
		g.Source, g.CreatedBy = SourceCLI, User
		if _, err := r.st.Create(ctx, g, User); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestMaxActive(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.st.MaxActive = 2
	var ids []string
	for i := 0; i < 2; i++ {
		g, err := r.st.Create(ctx, Goal{Agent: "sales", Title: "goal", Source: SourceCLI, CreatedBy: User}, User)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, g.ID)
	}
	if _, err := r.st.Create(ctx, Goal{Agent: "sales", Title: "third", Source: SourceCLI, CreatedBy: User}, User); err == nil {
		t.Fatal("third active goal accepted")
	}
	// Another agent has its own room, and a proposed goal takes none.
	if _, err := r.st.Create(ctx, Goal{Agent: "ops", Title: "x", Source: SourceCLI, CreatedBy: User}, User); err != nil {
		t.Fatal(err)
	}
	p, err := r.st.Create(ctx, Goal{Agent: "sales", Title: "later", Status: Proposed, Source: SourceChat, CreatedBy: "sales"}, "sales")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.SetStatus(ctx, p.ID, Active, User, ""); err == nil {
		t.Fatal("approval past max_active accepted")
	}
	r.st.SetStatus(ctx, ids[0], Paused, User, "")
	if _, err := r.st.SetStatus(ctx, p.ID, Active, User, ""); err != nil {
		t.Fatalf("approve after pausing one: %v", err)
	}
}

func TestParentLoopsAreRefused(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	a, _ := r.st.Create(ctx, Goal{Agent: "sales", Title: "a", Source: SourceCLI, CreatedBy: User}, User)
	b, err := r.st.Create(ctx, Goal{Agent: "sales", Title: "b", Parent: a.ID, Source: SourceCLI, CreatedBy: User}, User)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.Edit(ctx, a.ID, Changes{Parent: &b.ID}, User); err == nil {
		t.Fatal("a loop of parents accepted")
	}
}

func TestStatusChangesFollowTheSchedule(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	g := r.revenueGoal()
	enabled := func() bool {
		sc, err := r.sched.Store.Get(ctx, g.Schedule)
		return err == nil && sc.Enabled
	}
	g, err := r.st.SetStatus(ctx, g.ID, Paused, User, "on holiday")
	if err != nil || enabled() {
		t.Fatalf("pause: %v, enabled %v", err, enabled())
	}
	if g, err = r.st.SetStatus(ctx, g.ID, Active, User, ""); err != nil || !enabled() {
		t.Fatalf("resume: %v", err)
	}
	if g, err = r.st.SetStatus(ctx, g.ID, Done, User, "signed"); err != nil || enabled() || g.ClosedAt.IsZero() {
		t.Fatalf("done: %+v %v", g, err)
	}
	if _, err := r.st.SetStatus(ctx, g.ID, Paused, User, ""); err == nil {
		t.Fatal("a done goal paused")
	}
	if g, err = r.st.SetStatus(ctx, g.ID, Active, User, "not really"); err != nil || !enabled() {
		t.Fatalf("reopen: %v", err)
	}
	evs, _ := r.st.Events(ctx, g.ID, 10)
	if len(evs) < 5 || evs[1].Detail != "active -> paused: on holiday" {
		t.Fatalf("events: %+v", evs)
	}
}

func TestStatusChangeIsCompareAndSwap(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	g := r.revenueGoal()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := r.st.SetStatus(ctx, g.ID, Paused, User, "")
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil && !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
	}
	evs, _ := r.st.Events(ctx, g.ID, 20)
	n := 0
	for _, e := range evs {
		if e.Kind == "status" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d status changes recorded for one pause", n)
	}
}

func TestEditChangesTheCadence(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	g := r.revenueGoal()
	c, err := ParseChange("checkin", "fri 16:00", r.loc)
	if err != nil {
		t.Fatal(err)
	}
	g, err = r.st.Edit(ctx, g.ID, c, User)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := r.sched.Store.Get(ctx, g.Schedule)
	if err != nil || sc.Spec != "0 16 * * 5" {
		t.Fatalf("schedule after edit: %+v %v", sc, err)
	}
	if list, _ := r.sched.Store.List(ctx, "sales"); len(list) != 1 {
		t.Fatalf("%d schedules after a cadence change", len(list))
	}
}

func TestCadence(t *testing.T) {
	loc, _ := time.LoadLocation("America/Toronto")
	for in, want := range map[string]string{
		"daily": "0 9 * * *", "weekly": "0 9 * * 1", "mon 09:00": "0 9 * * 1", "Thursday 16:30": "30 16 * * 4",
		"daily 08:15": "15 8 * * *", "0 9 1 * *": "0 9 1 * *", "0 9,17 * * *": "0 9,17 * * *",
	} {
		got, err := Cadence(in, loc)
		if err != nil || got != want {
			t.Errorf("Cadence(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"hourly", "0 */2 * * *", "mon 25:00", "someday 09:00", ""} {
		if _, err := Cadence(in, loc); err == nil {
			t.Errorf("Cadence(%q) accepted", in)
		}
	}
}

func checkinInput(t *testing.T, v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCheckinRecordsAndReportsOnce(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	g := r.revenueGoal()
	turn := r.startCheckin(g)
	var p agent.TurnPayload
	turn.Decode(&p)
	if p.Source != agent.SourceGoal || !strings.Contains(p.Text, g.ID) || !strings.Contains(p.Text, "first day") {
		t.Fatalf("kickoff turn: %+v", p)
	}
	if !strings.Contains(p.Text, "Target: $20,000") || !strings.Contains(p.Text, "goal_checkin") {
		t.Fatalf("prompt lacks the goal: %s", p.Text)
	}
	env := &tools.Env{Agent: "sales", Session: p.Session}
	in := checkinInput(t, map[string]any{"goal": g.ID, "health": "at_risk", "value": 13900,
		"evidence": "November total in the accounting export",
		"summary":  "Up $1,500 since the baseline, but the pace reaches about $18,500 by March.",
		"plan":     []map[string]any{{"step": "Draft a referral offer", "now": true}},
		"ask":      map[string]string{"who": "owner", "question": "May I offer 10% off the first month?"}})
	if _, err := (checkinTool{r.tools}).Run(ctx, env, in); err != nil {
		t.Fatal(err)
	}
	// Nothing is reported while the turn is still going.
	r.run.Settle(ctx)
	if len(r.deliveries()) != 0 {
		t.Fatal("reported before the turn ended")
	}
	r.endTurn(turn, "[SILENT]")
	r.run.Settle(ctx)
	r.run.Settle(ctx)
	sent := r.deliveries()
	if len(sent) != 1 {
		t.Fatalf("%d reports", len(sent))
	}
	rep := sent[0].text
	for _, want := range []string{"New goal: Reach $20,000 in monthly revenue", "At risk.", "Now $13,900 of $20,000",
		"Needs you", "May I offer 10% off", "Draft a referral offer"} {
		if !strings.Contains(rep, want) {
			t.Errorf("report lacks %q:\n%s", want, rep)
		}
	}
	if sent[0].target != "slack:C0SALES" {
		t.Fatalf("report went to %q", sent[0].target)
	}
	got, _ := r.st.Get(ctx, g.ID)
	if got.Health != AtRisk || got.Current == nil || *got.Current != 13900 {
		t.Fatalf("goal after check-in: %+v", got)
	}
}

func TestCheckinSlotRunsOnce(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	g := r.revenueGoal()
	r.run.Kickoff(ctx, g)
	j, _ := r.q.Claim(ctx, "w", time.Minute, schedule.KindScheduled)
	first, err := r.sched.Handle(ctx, j, "w")
	if err != nil {
		t.Fatal(err)
	}
	again, err := r.sched.Handle(ctx, j, "w") // a rerun after a crash
	if err != nil || again != first {
		t.Fatalf("rerun: %q %v", again, err)
	}
	list, _ := r.st.Checkins(ctx, g.ID, 10)
	if len(list) != 1 || list[0].N != 1 {
		t.Fatalf("check-ins: %+v", list)
	}
}

func TestCheckinToolRules(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	g := r.revenueGoal()
	turn := r.startCheckin(g)
	env := &tools.Env{Agent: "sales", Session: sessionOf(t, turn)}
	tool := checkinTool{r.tools}
	for name, in := range map[string]map[string]any{
		"done without evidence": {"goal": g.ID, "health": "on_track", "summary": "s", "status": "done"},
		"missed":                {"goal": g.ID, "health": "off_track", "summary": "s", "status": "missed"},
		"bad health":            {"goal": g.ID, "health": "fine", "summary": "s"},
		"no summary":            {"goal": g.ID, "health": "on_track"},
		"unknown card":          {"goal": g.ID, "health": "on_track", "summary": "s", "plan": []map[string]any{{"step": "x", "card": "crd_nope"}}},
		"another goal":          {"goal": "gol_other", "health": "on_track", "summary": "s"},
	} {
		if _, err := tool.Run(ctx, env, checkinInput(t, in)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Outside a check-in it refuses.
	if _, err := tool.Run(ctx, &tools.Env{Agent: "sales", Session: "ses_chat"},
		checkinInput(t, map[string]any{"goal": g.ID, "health": "on_track", "summary": "s"})); err == nil {
		t.Fatal("goal_checkin outside a check-in accepted")
	}
	// A card the check-in made is accepted and linked.
	card, err := r.board.Create(ctx, board.Card{Title: "Follow up quotes", Assignee: "sales", CreatedBy: "sales",
		CreatorSession: env.Session})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Run(ctx, env, checkinInput(t, map[string]any{"goal": g.ID, "health": "on_track", "summary": "s",
		"plan": []map[string]any{{"step": "Follow up", "card": card.ID}}})); err != nil {
		t.Fatal(err)
	}
	links, _ := r.st.Links(ctx, g.ID, "card")
	if len(links) != 1 || links[0].Ref != card.ID {
		t.Fatalf("card not linked: %+v", links)
	}
}

func TestLastCheckinCallWins(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	g := r.revenueGoal()
	turn := r.startCheckin(g)
	env := &tools.Env{Agent: "sales", Session: sessionOf(t, turn)}
	tool := checkinTool{r.tools}
	tool.Run(ctx, env, checkinInput(t, map[string]any{"goal": g.ID, "health": "off_track", "summary": "first"}))
	tool.Run(ctx, env, checkinInput(t, map[string]any{"goal": g.ID, "health": "on_track", "summary": "second"}))
	r.endTurn(turn, "[SILENT]")
	r.run.Settle(ctx)
	sent := r.deliveries()
	if len(sent) != 1 || !strings.Contains(sent[0].text, "second") || strings.Contains(sent[0].text, "first") {
		t.Fatalf("reports: %+v", sent)
	}
}

func TestDoneNeedsEvidenceAndClosesTheGoal(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	g := r.revenueGoal()
	turn := r.startCheckin(g)
	env := &tools.Env{Agent: "sales", Session: sessionOf(t, turn)}
	if _, err := (checkinTool{r.tools}).Run(ctx, env, checkinInput(t, map[string]any{"goal": g.ID, "health": "on_track",
		"value": 20400, "evidence": "February total, accounting export", "summary": "Target met.", "status": "done"})); err != nil {
		t.Fatal(err)
	}
	r.endTurn(turn, "[SILENT]")
	r.run.Settle(ctx)
	got, _ := r.st.Get(ctx, g.ID)
	if got.Status != Done {
		t.Fatalf("status %s", got.Status)
	}
	sc, _ := r.sched.Store.Get(ctx, g.Schedule)
	if sc.Enabled {
		t.Fatal("a done goal still checks in")
	}
	if sent := r.deliveries(); len(sent) != 1 || !strings.Contains(sent[0].text, "/goals reopen") {
		t.Fatalf("done report: %+v", sent)
	}
}

func TestCheckinWithoutResultFailsAndTellsOnceAfterTwo(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	g := r.revenueGoal()
	for i := 0; i < 3; i++ {
		turn := r.startCheckin(g)
		r.endTurn(turn, "I looked around and did nothing.")
		r.run.Settle(ctx)
	}
	list, _ := r.st.Checkins(ctx, g.ID, 5)
	for _, c := range list {
		if c.Outcome != Failed || !strings.Contains(c.Reason, "did nothing") {
			t.Fatalf("check-in %d: %s %q", c.N, c.Outcome, c.Reason)
		}
	}
	sent := r.deliveries()
	if len(sent) != 1 || !strings.Contains(sent[0].text, "last two check-ins") {
		t.Fatalf("failure notices: %+v", sent)
	}
}

func TestReportChangesOnlySkipsTheSame(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	g := r.revenueGoal()
	report := ReportChanges
	r.st.Edit(ctx, g.ID, Changes{Report: &report}, User)
	for i, health := range []string{"on_track", "on_track", "at_risk"} {
		turn := r.startCheckin(g)
		env := &tools.Env{Agent: "sales", Session: sessionOf(t, turn)}
		if _, err := (checkinTool{r.tools}).Run(ctx, env, checkinInput(t, map[string]any{"goal": g.ID, "health": health,
			"summary": "check " + string(rune('a'+i))})); err != nil {
			t.Fatal(err)
		}
		r.endTurn(turn, "[SILENT]")
		r.run.Settle(ctx)
	}
	sent := r.deliveries()
	if len(sent) != 2 || !strings.Contains(sent[0].text, "check a") || !strings.Contains(sent[1].text, "check c") {
		t.Fatalf("reports: %+v", sent)
	}
}

func TestTaintedCheckinTextIsCut(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	g := r.revenueGoal()
	turn := r.startCheckin(g)
	env := &tools.Env{Agent: "sales", Session: sessionOf(t, turn), Taint: tools.NewTaint(true)}
	long := strings.Repeat("word ", 100) + "see https://example.com/x and `rm -rf /`"
	if _, err := (checkinTool{r.tools}).Run(ctx, env, checkinInput(t, map[string]any{"goal": g.ID, "health": "on_track",
		"summary": long})); err != nil {
		t.Fatal(err)
	}
	c, _ := r.st.CheckinBySession(ctx, env.Session)
	if len([]rune(c.Summary)) > 280 || strings.Contains(c.Summary, "http") || strings.Contains(c.Summary, "rm -rf") {
		t.Fatalf("tainted summary kept: %q", c.Summary)
	}
}

func createInput(t *testing.T) json.RawMessage {
	return checkinInput(t, map[string]any{"title": "Reach $20,000 in monthly revenue", "target": 20000,
		"unit": "USD/month", "baseline": 12400, "due": "2027-03-31", "checkin": "weekly"})
}

// A goal the owner typed in a direct chat is active at once, gets its
// kickoff, and Habakkuk posts the saved fields itself.
func TestGoalCreateFromTheOwnersOwnMessage(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	out, err := (createTool{r.tools}).Run(ctx, &tools.Env{Agent: "sales", Session: "ses_1"}, createInput(t))
	if err != nil {
		t.Fatal(err)
	}
	list, _ := r.st.List(ctx, Filter{Agent: "sales"})
	if len(list) != 1 || list[0].Status != Active || list[0].Tainted || list[0].Source != SourceChat {
		t.Fatalf("goals: %+v", list)
	}
	if !strings.Contains(out, "posted the saved fields") {
		t.Fatalf("tool output: %s", out)
	}
	if len(r.posts) != 1 || !strings.Contains(r.posts[0].text, "Wednesday, March 31, 2027") ||
		!strings.Contains(r.posts[0].text, "next Mon Dec 7 09:00") {
		t.Fatalf("saved fields post: %+v", r.posts)
	}
	if j, _ := r.q.Claim(ctx, "w", time.Minute, schedule.KindScheduled); j == nil {
		t.Fatal("no kickoff queued")
	}
}

// Any other turn only proposes: a tainted one, or one approval rules are
// off for (a schedule, a card, a sub-agent).
func TestGoalCreateFromOtherTurnsProposes(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	for _, env := range []*tools.Env{
		{Agent: "sales", Session: "s1", Taint: tools.NewTaint(true)},
		{Agent: "sales", Session: "s2", RulesOff: true},
	} {
		if _, err := (createTool{r.tools}).Run(ctx, env, createInput(t)); err != nil {
			t.Fatal(err)
		}
	}
	list, _ := r.st.List(ctx, Filter{Agent: "sales"})
	if len(list) != 2 || list[0].Status != Proposed || list[0].Schedule != "" || !list[0].Tainted || list[1].Tainted {
		t.Fatalf("goals: %+v", list)
	}
	if sent := r.deliveries(); len(sent) != 2 || !strings.Contains(sent[0].text, "/goals approve") {
		t.Fatalf("owner not asked: %+v", sent)
	}
	if j, _ := r.q.Claim(ctx, "w", time.Minute, schedule.KindScheduled); j != nil {
		t.Fatal("a proposed goal queued a check-in")
	}
}

func TestGoalCreateByGuests(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	guest := &tools.Env{Agent: "sales", Session: "g", Policy: &tools.Policy{Channel: "slack", Guest: true}}
	if _, err := (createTool{r.tools}).Run(ctx, guest, createInput(t)); !errors.Is(err, tools.ErrDenied) {
		t.Fatalf("guest goal: %v", err)
	}
	guest.Policy.GuestAsk = true
	if _, err := (createTool{r.tools}).Run(ctx, guest, createInput(t)); err != nil {
		t.Fatal(err)
	}
	list, _ := r.st.List(ctx, Filter{Agent: "sales"})
	if len(list) != 1 || list[0].Status != Proposed || !list[0].Tainted {
		t.Fatalf("guest's goal: %+v", list)
	}
}

// An agent may break down a goal it holds into active parts, but not set
// goals under another agent's.
func TestChildGoals(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	parent := r.revenueGoal()
	env := &tools.Env{Agent: "sales", Session: "s", RulesOff: true}
	in := checkinInput(t, map[string]any{"title": "Sign ten office contracts", "target": 10, "parent": parent.ID})
	if _, err := (createTool{r.tools}).Run(ctx, env, in); err != nil {
		t.Fatal(err)
	}
	list, _ := r.st.List(ctx, Filter{Agent: "sales"})
	if len(list) != 2 || list[1].Status != Active || list[1].Source != SourceAgent || list[1].Parent != parent.ID {
		t.Fatalf("child: %+v", list)
	}
	if _, err := (createTool{r.tools}).Run(ctx, &tools.Env{Agent: "ops", Session: "o"}, in); err == nil {
		t.Fatal("a goal under another agent's goal accepted")
	}
}

func TestSyncFromConfig(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	cfg := &config.Config{Agents: map[string]*config.Agent{"sales": {Goals: map[string]*config.Goal{
		"revenue-20k": {Title: "Reach $20,000 in monthly revenue", Target: f(20000), Unit: "USD/month",
			Baseline: f(12400), Due: "2027-03-31", Checkin: "mon 09:00"},
		"ten-offices": {Title: "Sign ten office contracts", Target: f(10), Parent: "revenue-20k"},
	}}}}
	created, errs := r.st.Sync(ctx, cfg)
	if len(errs) > 0 || len(created) != 2 {
		t.Fatalf("first sync: %d created, %v", len(created), errs)
	}
	rev, err := r.st.Resolve(ctx, "sales/revenue-20k")
	if err != nil || rev.Source != SourceConfig || rev.Schedule == "" {
		t.Fatalf("config goal: %+v %v", rev, err)
	}
	offices, _ := r.st.Resolve(ctx, "sales/ten-offices")
	if offices.Parent != rev.ID || offices.Checkin != "weekly" {
		t.Fatalf("child: %+v", offices)
	}
	// Synced again, nothing new; a changed field updates the row.
	cfg.Agents["sales"].Goals["revenue-20k"].Target = f(25000)
	if created, errs = r.st.Sync(ctx, cfg); len(created) != 0 || len(errs) > 0 {
		t.Fatalf("resync: %d %v", len(created), errs)
	}
	rev, _ = r.st.Get(ctx, rev.ID)
	if *rev.Target != 25000 {
		t.Fatalf("target %v", *rev.Target)
	}
	// Edits from elsewhere are refused; a pause survives a resync.
	title := "x"
	if _, err := r.st.Edit(ctx, rev.ID, Changes{Title: &title}, User); !errors.Is(err, ErrConfigGoal) {
		t.Fatalf("edit of a config goal: %v", err)
	}
	r.st.SetStatus(ctx, rev.ID, Paused, User, "")
	r.st.Sync(ctx, cfg)
	if rev, _ = r.st.Get(ctx, rev.ID); rev.Status != Paused {
		t.Fatalf("pause lost on resync: %s", rev.Status)
	}
	// Removed from the config: dropped, history kept. Put back: active.
	delete(cfg.Agents["sales"].Goals, "ten-offices")
	r.st.Sync(ctx, cfg)
	if offices, _ = r.st.Get(ctx, offices.ID); offices.Status != Dropped {
		t.Fatalf("removed goal is %s", offices.Status)
	}
	cfg.Agents["sales"].Goals["ten-offices"] = &config.Goal{Title: "Sign ten office contracts", Target: f(10)}
	created, _ = r.st.Sync(ctx, cfg)
	if offices, _ = r.st.Get(ctx, offices.ID); offices.Status != Active || len(created) != 1 {
		t.Fatalf("restored goal is %s (%d restarted)", offices.Status, len(created))
	}
}

func TestReportTextPace(t *testing.T) {
	loc, _ := time.LoadLocation("America/Toronto")
	created := time.Date(2026, 12, 1, 9, 0, 0, 0, loc)
	due, _ := ParseDue("2027-03-31", loc)
	g := &Goal{ID: "gol_1", Title: "Reach $20,000 in monthly revenue", Target: f(20000), Baseline: f(12400),
		Unit: "USD/month", Due: due, CreatedAt: created, Status: Active}
	now := created.Add(30 * 24 * time.Hour)
	c := &Checkin{N: 2, Health: AtRisk, Value: f(13900), Summary: "Up since the baseline.",
		Plan: []PlanStep{{Step: "Follow up the quotes", Card: "crd_7a1"}}}
	rep := Report(g, c, nil, now, loc)
	for _, want := range []string{"Goal: Reach $20,000 in monthly revenue (due Wed Mar 31, 13 weeks left)",
		"At risk. Now $13,900 of $20,000 (was $12,400 at the start; 20% of the way there, 25% of the time used).",
		"- Follow up the quotes (card crd_7a1)"} {
		if !strings.Contains(rep, want) {
			t.Errorf("report lacks %q:\n%s", want, rep)
		}
	}
	// Still blocked on the same question: one line.
	g.Status = Blocked
	q := "May I offer a discount?"
	prev := &Checkin{N: 2, Status: "blocked", Question: q}
	c = &Checkin{N: 3, Status: "blocked", Question: q, Summary: "Waiting."}
	if rep = Report(g, c, prev, now, loc); strings.Count(rep, "\n") != 1 || !strings.Contains(rep, "Still blocked") {
		t.Fatalf("blocked report:\n%s", rep)
	}
}
