package web

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/channel"
	"github.com/habakkuk-ai/habakkuk/internal/core/events"
)

func TestOfficeStepPicksARoomForEveryKindOfWork(t *testing.T) {
	for tool, want := range map[string][2]string{
		"web_search":          {roomLibrary, "Searching the web"},
		"browser_click":       {roomLibrary, "Browsing the web"},
		"read_document":       {roomLibrary, "Reading a document"},
		"memory_search":       {roomLibrary, "Looking through its notes"},
		"exec":                {roomWorkshop, "Running a command"},
		"process_kill":        {roomWorkshop, "Minding a running command"},
		"edit_file":           {roomWorkshop, "Editing a file"},
		"mcp__gh__create_pr":  {roomWorkshop, "Using a connected app"},
		"board_create":        {roomPlanning, "Working on the board"},
		"memory_save":         {roomPlanning, "Writing a note to remember"},
		"schedule_create":     {roomPlanning, "Planning a schedule"},
		"delegate":            {roomMeeting, "Handing work to a helper"},
		"meeting_join":        {roomMeeting, "In an online meeting"},
		"clarify":             {roomManager, "Waiting for your answer"},
		"send_file":           {roomMail, "Sending a file"},
		"habakkuk_send":       {roomMail, "Sending a message"},
		"something_brand_new": {roomDesk, stepWorking},
	} {
		room, step := officeStep(tool)
		if room != want[0] || step != want[1] {
			t.Errorf("officeStep(%q) = %q, %q; want %q, %q", tool, room, step, want[0], want[1])
		}
	}
}

func TestOfficeTablesAreConsistent(t *testing.T) {
	rooms := map[string]bool{}
	for _, r := range officeRooms {
		if rooms[r.ID] {
			t.Errorf("room %q listed twice", r.ID)
		}
		rooms[r.ID] = true
	}
	seen := map[string]bool{}
	for _, tl := range officeTools {
		if !rooms[tl.Room] {
			t.Errorf("tool %q goes to %q, which is not a room", tl.Tool, tl.Room)
		}
		if seen[tl.Tool] {
			t.Errorf("tool %q listed twice", tl.Tool)
		}
		seen[tl.Tool] = true
		// A pattern listed after a name it covers would never be reached.
		for _, earlier := range officeTools {
			if earlier.Tool == tl.Tool {
				break
			}
			if p, ok := strings.CutSuffix(earlier.Tool, "*"); ok && strings.HasPrefix(tl.Tool, p) {
				t.Errorf("tool %q is hidden by the earlier pattern %q", tl.Tool, earlier.Tool)
			}
		}
	}
	for _, text := range officeTexts() {
		if strings.ContainsAny(text, "—–·") {
			t.Errorf("%q has a dash or middle dot", text)
		}
	}
}

func officeTexts() []string {
	var out []string
	for _, r := range officeRooms {
		out = append(out, r.Name, r.About)
	}
	for _, tl := range officeTools {
		out = append(out, tl.Step)
	}
	return out
}

// officeRig is an office with a clock the test moves.
type officeRig struct {
	o   *office
	now time.Time
	q   officeQueue
}

func newOfficeRig() *officeRig {
	r := &officeRig{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), q: officeQueue{running: map[string][]string{}}}
	r.o = &office{now: func() time.Time { return r.now }}
	return r
}

var officeTeam = map[string]bool{"lead": true, "eng": true, "growth": true}

func (r *officeRig) event(session, agentName string, e events.Event) {
	e.Session = session
	r.o.observe(e, agentName, "Weekly report", true, func(n string) bool { return officeTeam[n] })
}

func (r *officeRig) wait(d time.Duration) { r.now = r.now.Add(d) }

func (r *officeRig) at(t *testing.T, name string) officeAgent {
	t.Helper()
	for _, a := range r.o.view([]string{"eng", "growth", "lead"}, r.q, nil) {
		if a.Name == name {
			return a
		}
	}
	t.Fatalf("no %s on the floor", name)
	return officeAgent{}
}

func (r *officeRig) expect(t *testing.T, name, room, step string) officeAgent {
	t.Helper()
	a := r.at(t, name)
	if a.Room != room || a.Step != step {
		t.Fatalf("%s is in %q doing %q, want %q doing %q", name, a.Room, a.Step, room, step)
	}
	return a
}

func TestOfficeFollowsATurnThroughTheRooms(t *testing.T) {
	r := newOfficeRig()
	r.expect(t, "lead", roomLounge, stepFree)
	r.q.running["lead"] = []string{"turn"}
	r.expect(t, "lead", roomDesk, stepStarting) // a job runs before the first event

	r.event("s1", "lead", events.Event{Kind: events.Thinking, Text: "private thoughts"})
	r.expect(t, "lead", roomDesk, stepThinking)
	r.event("s1", "lead", events.Event{Kind: events.ToolStart, ToolID: "c1", Tool: "web_search", Input: json.RawMessage(`{"query":"private"}`)})
	if a := r.expect(t, "lead", roomLibrary, "Searching the web"); a.Task != "Weekly report" {
		t.Fatalf("task = %q", a.Task)
	}
	// Calls in parallel: the latest one shows, and the other comes back
	// when it ends.
	r.wait(time.Second)
	r.event("s1", "lead", events.Event{Kind: events.ToolStart, ToolID: "c2", Tool: "exec"})
	r.expect(t, "lead", roomWorkshop, "Running a command")
	r.event("s1", "lead", events.Event{Kind: events.ToolDone, ToolID: "c2", Tool: "exec"})
	r.expect(t, "lead", roomLibrary, "Searching the web")
	r.event("s1", "lead", events.Event{Kind: events.ToolDone, ToolID: "c1", Tool: "web_search"})
	r.expect(t, "lead", roomLibrary, "Searching the web") // a call holds its room a moment
	r.wait(showFor)
	r.expect(t, "lead", roomDesk, stepThinking)
	r.event("s1", "lead", events.Event{Kind: events.Text, Text: "the reply"})
	r.expect(t, "lead", roomDesk, stepWriting)

	r.event("s1", "lead", events.Event{Kind: events.TurnDone, Text: "the reply"})
	r.q.running = map[string][]string{}
	r.expect(t, "lead", roomMail, stepReplying)
	r.wait(replyFor + time.Second)
	r.expect(t, "lead", roomLounge, stepFree)

	// The next turn in the same chat picks up again.
	r.event("s1", "lead", events.Event{Kind: events.ToolStart, ToolID: "c3", Tool: "board_update"})
	r.expect(t, "lead", roomPlanning, "Working on the board")
}

func TestOfficeHandOffMeetsInTheMeetingRoom(t *testing.T) {
	r := newOfficeRig()
	r.q.running["lead"] = []string{"turn"}
	r.event("s1", "lead", events.Event{Kind: events.ToolStart, ToolID: "d1", Tool: "delegate",
		Input: json.RawMessage(`{"agent":"eng","task":"a secret plan","context":"more secrets"}`)})
	lead := r.expect(t, "lead", roomMeeting, "Handing work to eng")
	eng := r.expect(t, "eng", roomMeeting, "Taking on work from lead")
	if lead.With != "eng" || eng.With != "lead" {
		t.Fatalf("with = %q, %q", lead.With, eng.With)
	}
	// After the hand-off the helper works and the lead waits at its desk.
	r.wait(handoffFor + time.Second)
	r.q.running["eng"] = []string{"subturn"}
	r.event("s2", "eng", events.Event{Kind: events.ToolStart, ToolID: "e1", Tool: "edit_file"})
	r.expect(t, "eng", roomWorkshop, "Editing a file")
	r.expect(t, "lead", roomDesk, "Waiting for eng's report")
	// The report comes back: both meet again, briefly.
	r.event("s2", "eng", events.Event{Kind: events.TurnDone})
	r.event("s1", "lead", events.Event{Kind: events.ToolDone, ToolID: "d1", Tool: "delegate"})
	r.expect(t, "lead", roomMeeting, "Hearing back from eng")
	r.expect(t, "eng", roomMeeting, "Reporting back to lead")
	r.wait(reportFor + time.Second)
	delete(r.q.running, "eng")
	r.expect(t, "lead", roomDesk, stepThinking)
	r.expect(t, "eng", roomLounge, stepFree)

	// Only the agent's name is read from the call: no task text anywhere.
	out, _ := json.Marshal(r.o.view([]string{"eng", "lead"}, r.q, nil))
	if strings.Contains(string(out), "secret") {
		t.Fatalf("the task leaked: %s", out)
	}
}

func TestOfficeBackgroundAndUnknownHandOffs(t *testing.T) {
	r := newOfficeRig()
	r.q.running["lead"] = []string{"turn"}
	r.event("s1", "lead", events.Event{Kind: events.ToolStart, ToolID: "d1", Tool: "delegate", Input: json.RawMessage(`{"agent":"growth","background":true}`)})
	r.event("s1", "lead", events.Event{Kind: events.ToolDone, ToolID: "d1", Tool: "delegate"})
	r.wait(handoffFor + time.Second)
	// A background helper reports later as a new message: no report meeting.
	r.expect(t, "lead", roomDesk, stepThinking)
	r.expect(t, "growth", roomLounge, stepFree)

	for _, input := range []string{`{}`, `{"agent":"lead"}`, `{"agent":"stranger"}`} {
		r.event("s1", "lead", events.Event{Kind: events.ToolStart, ToolID: "d2", Tool: "delegate", Input: json.RawMessage(input)})
		r.expect(t, "lead", roomDesk, stepHelper)
		r.event("s1", "lead", events.Event{Kind: events.ToolDone, ToolID: "d2", Tool: "delegate"})
	}
}

func TestOfficeApprovalsGoToTheManager(t *testing.T) {
	r := newOfficeRig()
	r.q.running["eng"] = []string{"turn"}
	r.event("s1", "eng", events.Event{Kind: events.ToolStart, ToolID: "c1", Tool: "exec"})
	r.q.approvals = []string{"s1"}
	if a := r.expect(t, "eng", roomManager, stepApproval); a.Task != "Weekly report" {
		t.Fatalf("task = %q", a.Task)
	}
	// An approval in a chat the office has not seen yet is looked up.
	r.q.approvals = []string{"other"}
	got := r.o.view([]string{"growth"}, r.q, func(id string) (string, string) { return "growth", "" })
	if got[0].Room != roomManager {
		t.Fatalf("growth is in %q", got[0].Room)
	}
}

func TestOfficeDropsTurnsThatWentQuiet(t *testing.T) {
	r := newOfficeRig()
	r.event("s1", "eng", events.Event{Kind: events.ToolStart, ToolID: "c1", Tool: "exec"})
	r.wait(staleAfter + time.Second)
	r.expect(t, "eng", roomLounge, stepFree) // no job: the process stopped under it
	r.q.running["eng"] = []string{"turn"}
	r.expect(t, "eng", roomWorkshop, "Running a command") // a long command

	r.q.running["eng"] = []string{channel.KindDeliver}
	r.wait(forgetAfter + time.Second)
	r.o.prune()
	r.expect(t, "eng", roomWorkshop, "Running a command") // still running, so still there
	r.q.running = map[string][]string{"eng": {channel.KindDeliver}}
	r.event("s1", "eng", events.Event{Kind: events.TurnError, Text: "boom"})
	r.expect(t, "eng", roomLounge, stepProblem)
	r.wait(replyFor + time.Second)
	r.expect(t, "eng", roomMail, stepDelivery)
}

func TestOfficeIgnoresSessionsItCannotPlace(t *testing.T) {
	r := newOfficeRig()
	r.o.observe(events.Event{Session: "s9", Kind: events.Text}, "", "", true, func(string) bool { return true })
	r.o.observe(events.Event{Session: "s8", Kind: events.Text}, "", "", false, func(string) bool { return true })
	if len(r.o.sessions) != 0 {
		t.Fatalf("sessions = %v", r.o.sessions)
	}
}

// The page draws the office itself: no library, nothing fetched from
// elsewhere, and small enough to stay light.
func TestOfficePageIsSelfContained(t *testing.T) {
	data, err := ui.ReadFile("ui/office.js")
	if err != nil {
		t.Fatal(err)
	}
	src := strings.ReplaceAll(string(data), `"http://www.w3.org/2000/svg"`, "") // the SVG namespace, not a fetch
	for _, bad := range []string{"http://", "https://", "//cdn", "import(", "fetch(", "XMLHttpRequest", "eval(", "new Function"} {
		if strings.Contains(src, bad) {
			t.Errorf("office.js contains %q", bad)
		}
	}
	if len(data) > 64<<10 {
		t.Errorf("office.js is %d bytes; keep it under 64 KiB", len(data))
	}
	index, _ := ui.ReadFile("ui/index.html")
	if !strings.Contains(string(index), `<script src="office.js" defer></script>`) {
		t.Error("index.html does not load office.js")
	}
}

func TestOfficeEndpoint(t *testing.T) {
	r := newDashRig(t)
	if code, _ := r.do(t, "GET", "/api/office", "", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("without a token: %d", code)
	}
	out := r.get(t, "/api/office")
	if n := len(list(out, "rooms")); n != len(officeRooms) {
		t.Fatalf("rooms = %d", n)
	}
	var names []string
	for _, a := range list(out, "agents") {
		m := a.(map[string]any)
		names = append(names, m["name"].(string))
		if m["room"] != roomLounge {
			t.Fatalf("%v is not free at the start", m)
		}
	}
	if !slices.Equal(names, []string{"habakkuk", "ops"}) {
		t.Fatalf("agents = %v", names)
	}
}

func TestOfficeLiveFollowsATurn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("event streams time out on the Windows CI runner, as TestDashLiveStreamsActivity")
	}
	r := newDashRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", r.ts.URL+"/api/office/live", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var mu sync.Mutex
	var rooms []string // where habakkuk was, in order
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(res.Body)
		for sc.Scan() {
			data, ok := strings.CutPrefix(sc.Text(), "data: ")
			if !ok {
				continue
			}
			var v officeView
			json.Unmarshal([]byte(data), &v)
			for _, a := range v.Agents {
				if a.Name == "habakkuk" {
					mu.Lock()
					rooms = append(rooms, a.Room)
					mu.Unlock()
				}
			}
		}
	}()
	waitFor(t, "first snapshot", func() bool { mu.Lock(); defer mu.Unlock(); return len(rooms) > 0 })
	r.chat(t, "of1", "hello office")
	waitFor(t, "the reply on its way out", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Contains(rooms, roomMail)
	})
	cancel()
	<-done
	if rooms[0] != roomLounge {
		t.Fatalf("rooms = %v", rooms)
	}
}

func TestOfficeQuickCallsStillShow(t *testing.T) {
	r := newOfficeRig()
	r.q.running["growth"] = []string{"turn"}
	r.event("s1", "growth", events.Event{Kind: events.ToolStart, ToolID: "b1", Tool: "board_create"})
	r.event("s1", "growth", events.Event{Kind: events.ToolDone, ToolID: "b1", Tool: "board_create"})
	r.event("s1", "growth", events.Event{Kind: events.Thinking})
	r.expect(t, "growth", roomPlanning, "Working on the board")
	r.wait(showFor / 2)
	r.event("s1", "growth", events.Event{Kind: events.Text})
	r.expect(t, "growth", roomPlanning, "Working on the board")
	r.wait(showFor / 2)
	r.expect(t, "growth", roomDesk, stepWriting)
	// The reply goes out at once, hold or not.
	r.event("s1", "growth", events.Event{Kind: events.ToolStart, ToolID: "b2", Tool: "memory_save"})
	r.event("s1", "growth", events.Event{Kind: events.ToolDone, ToolID: "b2", Tool: "memory_save"})
	r.event("s1", "growth", events.Event{Kind: events.TurnDone})
	r.expect(t, "growth", roomMail, stepReplying)
}

func TestOfficeHandOffWaitsForApproval(t *testing.T) {
	r := newOfficeRig()
	r.q.running["lead"] = []string{"turn"}
	r.event("s1", "lead", events.Event{Kind: events.ToolStart, ToolID: "d1", Tool: "delegate", Input: json.RawMessage(`{"agent":"eng"}`)})
	r.q.approvals = []string{"s1"} // the hand-off itself needs a yes
	for range 3 {
		r.wait(handoffFor / 2)
		r.expect(t, "lead", roomManager, stepApproval)
		r.expect(t, "eng", roomLounge, stepFree)
	}
	r.q.approvals = nil
	r.expect(t, "lead", roomMeeting, "Handing work to eng")
	r.expect(t, "eng", roomMeeting, "Taking on work from lead")
	r.wait(handoffFor + time.Second)
	r.expect(t, "eng", roomLounge, stepFree)
}
