package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"golang.org/x/oauth2"

	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

// A server with accounts: person signs each call in with the account of
// the person behind the turn, not one login for everyone. The owner's
// calls use the server's own login (hk mcp login) on its shared session,
// as before. Anyone else's use their own tokens (People), on a session of
// their own that closes after PersonIdle unused. Work nobody asked for
// just now (schedules, board cards, background and delegated tasks, other
// systems' requests) never uses anyone's account on such a server.

// Caller is who a call to a server with accounts: person is for.
type Caller struct {
	Key   string // the person's key ("owner" for the owner); "" when nobody is behind the turn
	Name  string // how to name them in messages
	Owner bool   // the engine treats them as the owner
	Guest bool   // the turn's policy treats them as a guest
	// Unattended names the kind of run when it is not a person's own
	// request made just now ("a scheduled run"); "" when it is.
	Unattended string
}

// PersonTokens supplies people's own tokens for servers with accounts:
// person. The app backs it with mcp-people.json.
type PersonTokens interface {
	// PersonToken returns a valid access token for the person's login to
	// the server for the agent, refreshing it first when needed. It
	// returns an error wrapping ErrNotConnected when they have none or it
	// can no longer be refreshed.
	PersonToken(ctx context.Context, agent, server, key string) (string, error)
	// PersonInvalidate says the server refused this token, so the next
	// PersonToken refreshes it.
	PersonInvalidate(ctx context.Context, agent, server, key, token string) error
}

// ErrNotConnected means the person has no usable login to the server: they
// have to sign in (again).
var ErrNotConnected = errors.New("not connected")

const defaultPersonIdle = 10 * time.Minute

// personConn is one person's session with one server for one agent.
type personConn struct {
	agent, key string
	oauth      *personOAuth

	mu   sync.Mutex // held while connecting
	conn *conn
	last time.Time // guarded by the server's pmu
}

func personKey(agent, key string) string { return agent + "\x00" + key }

// callAs runs a tool for the person behind the turn.
func (s *server) callAs(ctx context.Context, env *tools.Env, name string, input json.RawMessage) (string, error) {
	if s.m.Caller == nil {
		return "", fmt.Errorf("MCP server %s uses each person's own account, and this process cannot tell who is asking", s.name)
	}
	c := s.m.Caller(ctx, env)
	switch {
	case c.Unattended != "":
		return "", fmt.Errorf("MCP server %s uses each person's own account, so it works only on a person's own request, and this is %s with nobody's request behind it. Do not retry; tell the user to ask for it themselves in a chat", s.name, c.Unattended)
	case !c.Owner && c.Key == "":
		return "", fmt.Errorf("MCP server %s uses each person's own account, so it works only on a person's own request, and nobody you can tell apart sent this message", s.name)
	case c.Guest && !s.cfg.Guests:
		return "", fmt.Errorf("MCP server %s is not available to people other than the owner here; tell the user only the owner can use it", s.name)
	case c.Owner:
		return s.call(ctx, name, input) // the owner's login, as with accounts: agent
	case s.m.People == nil:
		return "", fmt.Errorf("MCP server %s uses each person's own account, and no store for them is set up", s.name)
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout())
	defer cancel()
	if _, err := s.m.People.PersonToken(ctx, env.Agent, s.name, c.Key); err != nil {
		if errors.Is(err, ErrNotConnected) {
			return "", s.needSignIn(ctx, env, c)
		}
		return "", fmt.Errorf("MCP server %s: reading %s's connection failed: %v", s.name, c.Name, err)
	}
	pc := s.personConn(env.Agent, c.Key)
	cn, err := s.personSession(ctx, pc)
	if err == nil {
		var out string
		out, err = s.callOn(ctx, cn, name, input, func(err error) { s.dropPerson(pc, cn) })
		if err == nil || !pc.oauth.wasRefused() {
			return out, err
		}
	}
	if pc.oauth.wasRefused() {
		s.dropPerson(pc, nil)
		return "", s.needSignIn(ctx, env, c)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		err = errors.New("timed out connecting")
	}
	return "", fmt.Errorf("MCP server %s is unavailable: %v", s.name, err)
}

// needSignIn is the error of a call whose person must connect first. The
// app's SignIn sends them the link privately; the error itself never holds
// the link, since it goes into the transcript.
func (s *server) needSignIn(ctx context.Context, env *tools.Env, c Caller) error {
	next := fmt.Sprintf("Tell them to message you one to one and send /connect %s.", s.name)
	if s.m.SignIn != nil {
		next = s.m.SignIn(context.WithoutCancel(ctx), env, s.name, c)
	}
	return fmt.Errorf("MCP server %s uses each person's own account, and %s has not connected theirs (or the connection expired), so nothing was done. %s", s.name, quoteCaller(c), next)
}

func quoteCaller(c Caller) string {
	if c.Name == "" {
		return "the person who asked"
	}
	return fmt.Sprintf("%q", c.Name)
}

// personConn returns the record of a person's session, making it on first
// use, and marks it used now.
func (s *server) personConn(agent, key string) *personConn {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	k := personKey(agent, key)
	pc := s.people[k]
	if pc == nil {
		pc = &personConn{agent: agent, key: key}
		pc.oauth = &personOAuth{s: s, agent: agent, key: key}
		s.people[k] = pc
	}
	pc.last = time.Now()
	return pc
}

// personSession returns the person's live session, connecting first if
// needed. The first person to connect to a server nobody else could list
// gives its tools to the registry.
func (s *server) personSession(ctx context.Context, pc *personConn) (*conn, error) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if pc.conn != nil {
		return pc.conn, nil
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return nil, errClosed
	}
	pc.oauth.reset()
	cctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	c, list, err := s.dialAs(cctx, pc.oauth)
	if err != nil {
		return nil, err
	}
	pc.conn = c
	s.mu.Lock()
	first := len(s.tools) == 0
	if first {
		s.tools = list
	}
	s.mu.Unlock()
	if first {
		s.m.register(s, list)
	}
	s.m.startReaper()
	s.m.spawn(func() {
		_ = c.cs.Wait()
		s.dropPerson(pc, c)
	})
	return c, nil
}

// dropPerson closes a person's session: c, or whichever is open when c is
// nil.
func (s *server) dropPerson(pc *personConn, c *conn) {
	pc.mu.Lock()
	if pc.conn == nil || (c != nil && pc.conn != c) {
		pc.mu.Unlock()
		return
	}
	c = pc.conn
	pc.conn = nil
	pc.mu.Unlock()
	if !s.m.spawn(c.close) {
		c.close()
	}
}

// closePeople forgets the person sessions match picks and returns their
// connections for the caller to close.
func (s *server) closePeople(match func(*personConn) bool) []*conn {
	s.pmu.Lock()
	var pcs []*personConn
	for k, pc := range s.people {
		if match(pc) {
			pcs = append(pcs, pc)
			delete(s.people, k)
		}
	}
	s.pmu.Unlock()
	var out []*conn
	for _, pc := range pcs {
		pc.mu.Lock()
		if pc.conn != nil {
			out = append(out, pc.conn)
			pc.conn = nil
		}
		pc.mu.Unlock()
	}
	return out
}

// ClosePerson closes a person's session with a server, as after they
// disconnect it.
func (m *Manager) ClosePerson(agent, server, key string) {
	s := m.servers[server]
	if s == nil {
		return
	}
	for _, c := range s.closePeople(func(pc *personConn) bool { return pc.agent == agent && pc.key == key }) {
		c.close()
	}
}

// PersonSessions counts the open person sessions of a server, for tests
// and status.
func (m *Manager) PersonSessions(server string) int {
	s := m.servers[server]
	if s == nil {
		return 0
	}
	s.pmu.Lock()
	pcs := make([]*personConn, 0, len(s.people))
	for _, pc := range s.people {
		pcs = append(pcs, pc)
	}
	s.pmu.Unlock()
	n := 0
	for _, pc := range pcs {
		pc.mu.Lock()
		if pc.conn != nil {
			n++
		}
		pc.mu.Unlock()
	}
	return n
}

func (m *Manager) personIdle() time.Duration {
	if m.PersonIdle > 0 {
		return m.PersonIdle
	}
	return defaultPersonIdle
}

// startReaper closes person sessions that went unused for PersonIdle.
func (m *Manager) startReaper() {
	m.reaper.Do(func() {
		idle := m.personIdle()
		every := min(max(idle/4, 10*time.Millisecond), time.Minute)
		m.spawn(func() {
			t := time.NewTicker(every)
			defer t.Stop()
			for {
				select {
				case <-m.ctx.Done():
					return
				case <-t.C:
				}
				cutoff := time.Now().Add(-idle)
				for _, s := range m.servers {
					for _, c := range s.closePeople(func(pc *personConn) bool { return pc.last.Before(cutoff) }) {
						c.close()
					}
				}
			}
		})
	})
}

// personOAuth signs a person's session in with their own token.
type personOAuth struct {
	s          *server
	agent, key string

	mu        sync.Mutex
	last      string
	refreshed time.Time
	refused   bool // the server refused their login: they must sign in again
}

var _ sdkauth.OAuthHandler = (*personOAuth)(nil)

func (h *personOAuth) TokenSource(context.Context) (oauth2.TokenSource, error) { return h, nil }

func (h *personOAuth) reset() {
	h.mu.Lock()
	h.refused = false
	h.mu.Unlock()
}

func (h *personOAuth) wasRefused() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.refused
}

func (h *personOAuth) Token() (*oauth2.Token, error) {
	ctx, cancel := context.WithTimeout(h.s.m.ctx, 30*time.Second)
	defer cancel()
	tok, err := h.s.m.People.PersonToken(ctx, h.agent, h.s.name, h.key)
	if err != nil {
		if errors.Is(err, ErrNotConnected) {
			h.mu.Lock()
			h.refused = true
			h.mu.Unlock()
		}
		return nil, err
	}
	h.mu.Lock()
	h.last = tok
	h.mu.Unlock()
	return &oauth2.Token{AccessToken: tok, TokenType: "Bearer"}, nil
}

// Authorize runs when the server answers 401 or 403 with a person's
// token: the first refusal refreshes the token, a second one soon after
// means they must sign in again.
func (h *personOAuth) Authorize(ctx context.Context, _ *http.Request, resp *http.Response) error {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden {
		return errors.New("the server refused access with this person's account (HTTP 403); it may lack a scope the call needs")
	}
	h.mu.Lock()
	last, recent := h.last, time.Since(h.refreshed) < time.Minute
	if !recent {
		h.refreshed = time.Now()
	}
	if last == "" || recent {
		h.refused = true
	}
	h.mu.Unlock()
	if last == "" || recent {
		return errors.New("the server refused this person's sign-in")
	}
	return h.s.m.People.PersonInvalidate(ctx, h.agent, h.s.name, h.key, last)
}
