package web

// The office: the dashboard page that shows the team as people on an office
// floor. Each agent walks to the room that fits what it is doing right now.
// GET /api/office answers where everyone is; GET /api/office/live streams
// the same answer whenever it changes.
//
// Rooms come from what an agent is doing, never from its name, so the floor
// works for any team. The two tables below are the whole mapping: change a
// room or a line there. A line says what kind of thing the agent is doing
// ("Searching the web") and never what it read, wrote or sent: no message
// text, file contents, tool input or figures reach the page.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/channel"
	"github.com/habakkuk-ai/habakkuk/internal/core/events"
	"github.com/habakkuk-ai/habakkuk/internal/core/session"
)

// The rooms on the floor, in the order the page lists them.
const (
	roomLounge   = "lounge"
	roomDesk     = "desk"
	roomLibrary  = "library"
	roomWorkshop = "workshop"
	roomPlanning = "planning"
	roomMeeting  = "meeting"
	roomManager  = "manager"
	roomMail     = "mail"
)

type officeRoom struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	About string `json:"about"` // what an agent does there, for the page's key
}

var officeRooms = []officeRoom{
	{roomLounge, "Lounge", "Free, with nothing to do right now"},
	{roomDesk, "Desks", "Thinking and writing at its own desk"},
	{roomLibrary, "Library", "Searching the web, reading pages and documents, looking through notes"},
	{roomWorkshop, "Workshop", "Running commands, working on files, using the computer or connected apps"},
	{roomPlanning, "Planning room", "The board, schedules, goals and notes to remember"},
	{roomMeeting, "Meeting room", "Handing work to another agent, or in an online meeting"},
	{roomManager, "Manager's office", "Waiting for your approval or your answer"},
	{roomMail, "Mail room", "Sending replies, messages and files"},
}

// officeTool sends a tool to a room with one plain line about it. A Tool
// that ends in "*" matches every tool whose name starts with the rest. The
// first match wins; a tool that matches nothing is work at the desk.
type officeTool struct{ Tool, Room, Step string }

var officeTools = []officeTool{
	// Research
	{"web_search", roomLibrary, "Searching the web"},
	{"fetch_url", roomLibrary, "Reading a web page"},
	{"fetch_page", roomLibrary, "Reading a web page"},
	{"browser_*", roomLibrary, "Browsing the web"},
	{"read_document", roomLibrary, "Reading a document"},
	{"view_image", roomLibrary, "Looking at an image"},
	{"memory_read", roomLibrary, "Looking through its notes"},
	{"memory_search", roomLibrary, "Looking through its notes"},
	{"memory_history", roomLibrary, "Looking through its notes"},
	{"user_profile_read", roomLibrary, "Looking through its notes"},
	{"session_search", roomLibrary, "Looking through past chats"},
	{"habakkuk_session*", roomLibrary, "Looking through past chats"},
	{"skill_view", roomLibrary, "Reading a skill"},
	{"skill_file", roomLibrary, "Reading a skill"},

	// Hands-on work
	{"exec", roomWorkshop, "Running a command"},
	{"process_*", roomWorkshop, "Minding a running command"},
	{"read_file", roomWorkshop, "Reading a file"},
	{"list_dir", roomWorkshop, "Looking through files"},
	{"search_files", roomWorkshop, "Searching files"},
	{"write_file", roomWorkshop, "Writing a file"},
	{"edit_file", roomWorkshop, "Editing a file"},
	{"apply_patch", roomWorkshop, "Editing files"},
	{"computer_*", roomWorkshop, "Using the computer"},
	{"image_generate", roomWorkshop, "Making an image"},
	{"video_generate", roomWorkshop, "Making a video"},
	{"ha_*", roomWorkshop, "Working the smart home"},
	{"node*", roomWorkshop, "Using a paired device"},
	{"mcp__*", roomWorkshop, "Using a connected app"},

	// Planning
	{"board_*", roomPlanning, "Working on the board"},
	{"habakkuk_board*", roomPlanning, "Working on the board"},
	{"schedule_*", roomPlanning, "Planning a schedule"},
	{"habakkuk_schedule*", roomPlanning, "Planning a schedule"},
	{"goal_*", roomPlanning, "Checking on a goal"},
	{"todo", roomPlanning, "Updating its to-do list"},
	{"memory_save", roomPlanning, "Writing a note to remember"},
	{"memory_forget", roomPlanning, "Tidying its notes"},
	{"user_profile_update", roomPlanning, "Writing a note to remember"},
	{"skill_save", roomPlanning, "Saving a skill"},

	// With others
	{"delegate", roomMeeting, "Handing work to a helper"},
	{"meeting_*", roomMeeting, "In an online meeting"},
	{"habakkuk_ask", roomMeeting, "Asking another agent"},
	{"a2a_*", roomMeeting, "Talking with an outside agent"},
	{"clarify", roomManager, "Waiting for your answer"},

	// Out the door
	{"send_file", roomMail, "Sending a file"},
	{"send_email", roomMail, "Sending an email"},
	{"habakkuk_send", roomMail, "Sending a message"},
	{"speak", roomMail, "Recording a voice note"},
	{"poll", roomMail, "Posting a poll"},
}

// What an agent does outside a tool call.
const (
	stepFree      = "Free for the next task"
	stepThinking  = "Thinking"
	stepWriting   = "Writing a reply"
	stepRetrying  = "Trying again"
	stepReplying  = "Sending its reply"
	stepStarting  = "Getting started"
	stepDelivery  = "Delivering a message"
	stepApproval  = "Waiting for your approval"
	stepWorking   = "Working"
	stepHelper    = "Starting a helper"
	stepProblem   = "Stopped after a problem"
	officeTaskMax = 60 // runes of a chat's title
)

// How long the short scenes last: a hand-off in the meeting room, a report
// back, a reply on its way out. A tool call holds its room for at least
// showFor, so a call that takes a moment (a board card, a note) still shows. A turn that went quiet without ending (the
// process stopped under it) is dropped after staleAfter unless its agent
// still has a job running; anything finished is forgotten after forgetAfter,
// and a turn that never ended after abandonAfter.
const (
	handoffFor   = 8 * time.Second
	showFor      = 3 * time.Second
	reportFor    = 5 * time.Second
	replyFor     = 4 * time.Second
	staleAfter   = 45 * time.Second
	forgetAfter  = 15 * time.Minute
	abandonAfter = 6 * time.Hour
	officeTick   = 3 * time.Second // the live stream checks queue and approvals this often
)

// officeStep is the room and line for a tool call.
func officeStep(tool string) (room, step string) {
	for _, t := range officeTools {
		if t.Tool == tool {
			return t.Room, t.Step
		}
		if p, ok := strings.CutSuffix(t.Tool, "*"); ok && strings.HasPrefix(tool, p) {
			return t.Room, t.Step
		}
	}
	return roomDesk, stepWorking
}

// officeAgent is one person on the floor.
type officeAgent struct {
	Name    string `json:"name"`
	Display string `json:"display,omitempty"` // the name the user gave it, when it has one
	Room    string `json:"room"`
	Step    string `json:"step"`           // what it is doing, in a few plain words
	Task    string `json:"task,omitempty"` // the chat's title, when a model or the user gave it one
	With    string `json:"with,omitempty"` // the other agent in a meeting
}

type officeView struct {
	Rooms  []officeRoom  `json:"rooms"`
	Agents []officeAgent `json:"agents"`
}

// officeAct is what a session is doing now, or a tool call it is in.
type officeAct struct {
	Room, Step, With string
	At               time.Time
	Report           bool // a delegation that waits for its helper's report
}

type officeSession struct {
	agent, title string
	titleAt      time.Time // when title was last read
	act          officeAct
	// next is what follows a tool call that ended before showFor: it shows
	// from hold on.
	next  officeAct
	hold  time.Time
	tools map[string]officeAct // running tool calls by id
	seen  time.Time            // the last event
	done  bool                 // the turn ended
	until time.Time            // a finished turn shows act until then
}

// officeMeeting puts two agents in the meeting room for a moment.
type officeMeeting struct {
	a, b         string
	aStep, bStep string
	until        time.Time
	handoff      bool // waits while a's hand-off waits for approval
}

// now is what the session is doing at now: the tool call it holds, or what
// came after it once the hold is over.
func (st *officeSession) now(now time.Time) officeAct {
	if st.next.Room != "" && !now.Before(st.hold) {
		st.act, st.next = st.next, officeAct{}
	}
	return st.act
}

// office follows the events bus and keeps, per session, what it is doing.
type office struct {
	once     sync.Once
	mu       sync.Mutex
	now      func() time.Time
	sessions map[string]*officeSession
	meetings []officeMeeting
	watchers map[chan struct{}]struct{}
}

func (o *office) clock() time.Time {
	if o.now != nil {
		return o.now()
	}
	return time.Now()
}

// startOffice starts following the bus once; ctx ends it.
func (s *Server) startOffice(ctx context.Context) {
	s.office.once.Do(func() {
		if s.Gateway == nil || s.Gateway.Runner == nil || s.Gateway.Runner.Bus == nil {
			return
		}
		evs, cancel := s.Gateway.Runner.Bus.SubscribeAll()
		go func() {
			defer cancel()
			t := time.NewTicker(time.Minute)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case e := <-evs:
					s.observeOffice(ctx, e)
				case <-t.C:
					s.office.prune()
				}
			}
		}()
	})
}

// observeOffice looks up who the event's session belongs to, then records it.
func (s *Server) observeOffice(ctx context.Context, e events.Event) {
	o := &s.office
	o.mu.Lock()
	st := o.sessions[e.Session]
	stale := st == nil || st.title == "" && o.clock().Sub(st.titleAt) > 20*time.Second
	o.mu.Unlock()
	agentName, title := "", ""
	if stale {
		sess, err := s.Gateway.Runner.Sessions.Get(ctx, e.Session)
		if err != nil {
			return
		}
		agentName, title = sess.Agent, officeTitle(sess)
	}
	o.observe(e, agentName, title, stale, s.knownAgentName)
}

func (s *Server) knownAgentName(name string) bool {
	_, ok := s.Gateway.Runner.Agents[name]
	return ok
}

// officeTitle is a session's title when a model or the user wrote it; the
// default title is the start of the first message, which the page never shows.
func officeTitle(sess *session.Session) string {
	if sess.TitleSource != session.TitleAuto && sess.TitleSource != session.TitleUser {
		return ""
	}
	return shortText(strings.Join(strings.Fields(sess.Title), " "), officeTaskMax)
}

// delegateTarget reads only the agent a delegate call names and whether it
// runs in the background; the task itself is never read.
func delegateTarget(input json.RawMessage) (agent string, background bool) {
	var in struct {
		Agent      string `json:"agent"`
		Background bool   `json:"background"`
	}
	_ = json.Unmarshal(input, &in)
	return strings.TrimSpace(in.Agent), in.Background
}

// observe records one event. With fresh set, agentName and title are the
// session's as just read from the store.
func (o *office) observe(e events.Event, agentName, title string, fresh bool, known func(string) bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.clock()
	if o.sessions == nil {
		o.sessions = map[string]*officeSession{}
	}
	st := o.sessions[e.Session]
	if st == nil {
		if !fresh || agentName == "" {
			return
		}
		st = &officeSession{agent: agentName, tools: map[string]officeAct{}}
		o.sessions[e.Session] = st
	}
	if fresh {
		st.title, st.titleAt = title, now
	}
	st.seen = now
	if st.done && e.Kind != events.TurnDone && e.Kind != events.TurnError && e.Kind != events.Review {
		st.done, st.until = false, time.Time{} // the next turn has started
	}
	// set shows a step at the desk, after any tool call still held.
	set := func(room, step, with string) {
		act := officeAct{Room: room, Step: step, With: with, At: now}
		if now.Before(st.hold) {
			st.next = act
		} else {
			st.act, st.next = act, officeAct{}
		}
	}
	// now shows a step at once.
	show := func(act officeAct) { st.act, st.next, st.hold = act, officeAct{}, time.Time{} }
	switch e.Kind {
	case events.ToolStart:
		room, step := officeStep(e.Tool)
		act := officeAct{Room: room, Step: step, At: now}
		if e.Tool == "delegate" {
			to, background := delegateTarget(e.Input)
			if to == "" || to == st.agent || !known(to) {
				act.Room, act.Step = roomDesk, stepHelper
			} else {
				act.Step, act.With, act.Report = "Handing work to "+to, to, !background
				o.meetings = append(o.meetings, officeMeeting{a: st.agent, b: to, handoff: true,
					aStep: "Handing work to " + to, bStep: "Taking on work from " + st.agent, until: now.Add(handoffFor)})
			}
		}
		st.tools[e.ToolID] = act
		show(act)
		st.hold = now.Add(showFor)
	case events.ToolDone:
		act, ok := st.tools[e.ToolID]
		delete(st.tools, e.ToolID)
		if ok && act.Report {
			o.meetings = append(o.meetings, officeMeeting{a: st.agent, b: act.With,
				aStep: "Hearing back from " + act.With, bStep: "Reporting back to " + st.agent, until: now.Add(reportFor)})
		}
		if last, ok := latestAct(st.tools); ok {
			st.act, st.next = last, officeAct{}
		} else {
			set(roomDesk, stepThinking, "")
		}
	case events.Thinking:
		if len(st.tools) == 0 {
			set(roomDesk, stepThinking, "")
		}
	case events.Text:
		if len(st.tools) == 0 {
			set(roomDesk, stepWriting, "")
		}
	case events.Retry:
		set(roomDesk, stepRetrying, "")
	case events.TurnDone:
		clear(st.tools)
		st.done, st.until = true, now.Add(replyFor)
		show(officeAct{Room: roomMail, Step: stepReplying, At: now})
	case events.TurnError:
		clear(st.tools)
		st.done, st.until = true, now.Add(replyFor)
		show(officeAct{Room: roomLounge, Step: stepProblem, At: now})
	default:
		return
	}
	o.notify()
}

func latestAct(m map[string]officeAct) (officeAct, bool) {
	var out officeAct
	found := false
	for _, a := range m {
		if !found || a.At.After(out.At) {
			out, found = a, true
		}
	}
	return out, found
}

func (o *office) notify() {
	for ch := range o.watchers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (o *office) watch() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	o.mu.Lock()
	if o.watchers == nil {
		o.watchers = map[chan struct{}]struct{}{}
	}
	o.watchers[ch] = struct{}{}
	o.mu.Unlock()
	return ch, func() {
		o.mu.Lock()
		delete(o.watchers, ch)
		o.mu.Unlock()
	}
}

// prune forgets finished sessions and meetings that are over.
func (o *office) prune() {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.clock()
	for id, st := range o.sessions {
		if quiet := now.Sub(st.seen); quiet > forgetAfter && (st.done || quiet > abandonAfter) {
			delete(o.sessions, id)
		}
	}
	o.meetings = slices.DeleteFunc(o.meetings, func(m officeMeeting) bool { return now.After(m.until) })
}

// officeQueue is what the queue and the chats say beyond the bus: the job
// kinds each agent has running, and the session of each waiting approval.
type officeQueue struct {
	running   map[string][]string // agent -> job kinds
	approvals []string            // sessions waiting on the user
}

// view places every agent, in the order of names.
func (o *office) view(names []string, q officeQueue, agentOf func(session string) (agent, title string)) []officeAgent {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.clock()
	waiting := map[string]string{} // agent -> task title of its approval
	for _, id := range q.approvals {
		var name, title string
		if st := o.sessions[id]; st != nil {
			name, title = st.agent, st.title
		} else if agentOf != nil {
			name, title = agentOf(id)
		}
		if name != "" {
			if _, ok := waiting[name]; !ok {
				waiting[name] = title
			}
		}
	}
	out := make([]officeAgent, 0, len(names))
	for _, name := range names {
		a := officeAgent{Name: name}
		if title, ok := waiting[name]; ok {
			a.Room, a.Step, a.Task = roomManager, stepApproval, title
			out = append(out, a)
			continue
		}
		if m, ok := o.meetingOf(name, now, waiting); ok {
			a.Room = roomMeeting
			if m.a == name {
				a.Step, a.With = m.aStep, m.b
			} else {
				a.Step, a.With = m.bStep, m.a
			}
			out = append(out, a)
			continue
		}
		if st := o.current(name, now, len(q.running[name]) > 0); st != nil {
			act := st.now(now)
			a.Room, a.Step, a.With, a.Task = act.Room, act.Step, act.With, st.title
			if a.Room == roomMeeting && act.Report { // the hand-off is over; it waits at its desk
				a.Room, a.Step = roomDesk, "Waiting for "+a.With+"'s report"
			}
			out = append(out, a)
			continue
		}
		switch kinds := q.running[name]; {
		case len(kinds) == 0:
			a.Room, a.Step = roomLounge, stepFree
		case !slices.ContainsFunc(kinds, func(k string) bool { return k != channel.KindDeliver }):
			a.Room, a.Step = roomMail, stepDelivery
		default:
			a.Room, a.Step = roomDesk, stepStarting
		}
		out = append(out, a)
	}
	return out
}

// meetingOf is the meeting name is in now. A hand-off waits while the
// agent handing it over waits for approval: the helper stays where it is,
// and the meeting starts once the hand-off is allowed.
func (o *office) meetingOf(name string, now time.Time, waiting map[string]string) (officeMeeting, bool) {
	for i := len(o.meetings) - 1; i >= 0; i-- {
		m := &o.meetings[i]
		if m.a != name && m.b != name || !now.Before(m.until) {
			continue
		}
		if _, held := waiting[m.a]; held && m.handoff {
			m.until = now.Add(handoffFor)
			continue
		}
		return *m, true
	}
	return officeMeeting{}, false
}

// current is the agent's session that says the most about it now: the one
// with the latest event among those still working, or that finished a
// moment ago.
func (o *office) current(name string, now time.Time, running bool) *officeSession {
	var best *officeSession
	for _, st := range o.sessions {
		if st.agent != name {
			continue
		}
		live := !st.done && (running || now.Sub(st.seen) < staleAfter)
		lingering := st.done && now.Before(st.until)
		if (live || lingering) && (best == nil || st.seen.After(best.seen)) {
			best = st
		}
	}
	return best
}

// officeNow reads the queue and the waiting approvals and places everyone.
func (s *Server) officeNow(ctx context.Context) (officeView, error) {
	q := officeQueue{running: map[string][]string{}}
	run, err := s.Gateway.Queue.Running(ctx, 500)
	if err != nil {
		return officeView{}, err
	}
	for _, j := range run {
		q.running[j.Agent] = append(q.running[j.Agent], j.Kind)
	}
	for _, a := range s.Gateway.Approvals() {
		q.approvals = append(q.approvals, a.Session)
	}
	agentOf := func(id string) (string, string) {
		sess, err := s.Gateway.Runner.Sessions.Get(ctx, id)
		if err != nil {
			return "", ""
		}
		return sess.Agent, officeTitle(sess)
	}
	agents := s.office.view(s.agentNames(), q, agentOf)
	names := s.displayNames()
	for i := range agents {
		agents[i].Display = names[agents[i].Name]
	}
	return officeView{Rooms: officeRooms, Agents: agents}, nil
}

// officeSnapshot answers where every agent is now.
func (s *Server) officeSnapshot(w http.ResponseWriter, r *http.Request) {
	s.startOffice(context.WithoutCancel(r.Context()))
	v, err := s.officeNow(r.Context())
	if err != nil {
		s.fail(w, "read the office", err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// officeLive streams the office as Server-Sent Events: an "office" event
// with the whole floor whenever someone moves or their line changes.
func (s *Server) officeLive(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	s.startOffice(context.WithoutCancel(ctx))
	wake, stop := s.office.watch()
	defer stop()
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "retry: 3000\n\n")

	var last []byte
	send := func() {
		v, err := s.officeNow(ctx)
		if err != nil {
			return
		}
		data, _ := json.Marshal(v)
		if string(data) == string(last) {
			return
		}
		last = data
		fmt.Fprintf(w, "event: office\ndata: %s\n\n", data)
	}
	send()
	tick := time.NewTicker(officeTick)
	defer tick.Stop()
	alive := time.NewTicker(keepalive)
	defer alive.Stop()
	for {
		if err := rc.Flush(); err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
			// Gather a burst of quick calls into one update.
			select {
			case <-ctx.Done():
				return
			case <-time.After(250 * time.Millisecond):
			}
			send()
		case <-tick.C:
			send()
		case <-alive.C:
			fmt.Fprint(w, ": keepalive\n\n")
		}
	}
}
