package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/config"
	"github.com/habakkuk-ai/habakkuk/internal/llm"
	"github.com/habakkuk-ai/habakkuk/internal/protocols/mcp/oauthtest"
	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

// fakePeople holds people's tokens by agent, server and key.
type fakePeople struct {
	mu     sync.Mutex
	tokens map[string]string
	asked  int
}

func (f *fakePeople) PersonToken(_ context.Context, agent, server, key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	tok, ok := f.tokens[agent+"/"+server+"/"+key]
	if !ok {
		return "", fmt.Errorf("%w: no login", ErrNotConnected)
	}
	return tok, nil
}

func (f *fakePeople) PersonInvalidate(_ context.Context, agent, server, key, token string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tokens[agent+"/"+server+"/"+key] == token {
		delete(f.tokens, agent+"/"+server+"/"+key) // no refresh in this fake: they must sign in again
	}
	return nil
}

func (f *fakePeople) set(agent, server, key, tok string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens[agent+"/"+server+"/"+key] = tok
}

// ownerTokens is the owner's login (hk mcp login).
type ownerTokens struct{ tok string }

func (o ownerTokens) MCPToken(context.Context, string) (string, error) { return o.tok, nil }
func (o ownerTokens) MCPInvalidate(context.Context, string, string) error {
	return nil
}

type callerKey struct{}

// personRig is a manager with one server whose calls use each person's own
// account, the caller of a call taken from its context.
type personRig struct {
	m       *Manager
	reg     *tools.Registry
	as      *oauthtest.Server
	people  *fakePeople
	logs    *bytes.Buffer
	signIns []Caller
	mu      sync.Mutex
}

func newPersonRig(t *testing.T, cfg *config.MCPServer) *personRig {
	t.Helper()
	as := oauthtest.New(t)
	cfg.URL, cfg.Auth, cfg.Accounts = as.MCPURL(), "oauth", "person"
	if cfg.Risk == "" {
		cfg.Risk = "network"
	}
	r := &personRig{reg: tools.NewRegistry(), as: as, people: &fakePeople{tokens: map[string]string{}}, logs: &bytes.Buffer{}}
	log := slog.New(slog.NewTextHandler(&lockedWriter{w: r.logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.m = New(map[string]*config.MCPServer{"team": cfg}, r.reg, func(string) string { return "" }, log)
	owner, _ := as.Issue("owner")
	r.m.Tokens = ownerTokens{owner}
	r.m.People = r.people
	r.m.Caller = func(ctx context.Context, _ *tools.Env) Caller {
		c, _ := ctx.Value(callerKey{}).(Caller)
		return c
	}
	r.m.SignIn = func(_ context.Context, _ *tools.Env, server string, c Caller) string {
		r.mu.Lock()
		r.signIns = append(r.signIns, c)
		r.mu.Unlock()
		return "Habakkuk has sent them a sign-in link privately."
	}
	t.Cleanup(r.m.Close)
	r.m.Start(context.Background()) // the owner's session lists the tools
	return r
}

type lockedWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func (r *personRig) call(t *testing.T, c Caller, guest bool) llm.Block {
	t.Helper()
	ctx := context.WithValue(context.Background(), callerKey{}, c)
	env := &tools.Env{Agent: "habakkuk", Session: "s1", Mode: tools.ModeWorkspace}
	if guest {
		env.Policy = &tools.Policy{Channel: "team", Guest: true}
	}
	return r.reg.Execute(ctx, env, llm.Block{Type: llm.ToolUse, ToolUseID: "c1", ToolName: "mcp__team__whoami", Input: json.RawMessage(`{}`)})
}

var (
	alice = Caller{Key: "slack-alice-0a1b2c3d4e", Name: "Alice", Guest: true}
	bob   = Caller{Key: "slack-bob-0a1b2c3d4e", Name: "Bob", Guest: true}
	owner = Caller{Key: "owner", Name: "the owner", Owner: true}
)

// Each call uses the token of the person behind the turn, on a session of
// their own; the owner keeps the server's own login.
func TestPersonCallsUseTheirOwnToken(t *testing.T) {
	r := newPersonRig(t, &config.MCPServer{Guests: true})
	a, _ := r.as.Issue("alice")
	b, _ := r.as.Issue("bob")
	r.people.set("habakkuk", "team", alice.Key, a)
	r.people.set("habakkuk", "team", bob.Key, b)
	for _, tc := range []struct {
		c     Caller
		guest bool
		want  string
	}{{alice, true, "alice"}, {bob, true, "bob"}, {owner, false, "owner"}, {alice, true, "alice"}} {
		res := r.call(t, tc.c, tc.guest)
		if res.IsError || res.Text != "signed in as "+tc.want {
			t.Fatalf("%s: %+v", tc.c.Name, res)
		}
	}
	if n := r.m.PersonSessions("team"); n != 2 {
		t.Fatalf("person sessions %d, want 2 (the owner uses the shared one)", n)
	}
	// No token is in a result or the log.
	logs := r.logs.String()
	for _, tok := range []string{a, b} {
		if strings.Contains(logs, tok) {
			t.Fatalf("token %s in the log:\n%s", tok, logs)
		}
	}
}

// A run nobody asked for just now never uses a person's account, nor
// sends a sign-in link.
func TestPersonAccountsRefuseUnattendedRuns(t *testing.T) {
	r := newPersonRig(t, &config.MCPServer{Guests: true})
	a, _ := r.as.Issue("alice")
	r.people.set("habakkuk", "team", alice.Key, a)
	for _, kind := range []string{"a scheduled run", "a board card", "a task delegated to a sub-agent"} {
		for _, c := range []Caller{alice, owner} {
			c.Unattended = kind
			res := r.call(t, c, c.Guest)
			if !res.IsError || !strings.Contains(res.Text, "works only on a person's own request") || !strings.Contains(res.Text, kind) {
				t.Fatalf("%s for %s: %+v", kind, c.Name, res)
			}
		}
	}
	// A guest's turn with nobody behind it (a schedule on an open account).
	if res := r.call(t, Caller{Guest: true}, true); !res.IsError || !strings.Contains(res.Text, "own request") {
		t.Fatalf("anonymous: %+v", res)
	}
	if r.people.asked != 0 || len(r.signIns) != 0 || r.m.PersonSessions("team") != 0 {
		t.Fatalf("an unattended run touched a person's account: asked %d, sign-ins %v", r.people.asked, r.signIns)
	}
}

// Guests cannot use the server without guests: true, and with it their
// calls still go through the guest policy.
func TestPersonAccountsGuests(t *testing.T) {
	r := newPersonRig(t, &config.MCPServer{})
	a, _ := r.as.Issue("alice")
	r.people.set("habakkuk", "team", alice.Key, a)
	if res := r.call(t, alice, true); !res.IsError || !strings.Contains(res.Text, "not available to people other than the owner") {
		t.Fatalf("guests off: %+v", res)
	}
	if r.m.PersonSessions("team") != 0 {
		t.Fatal("a refused guest opened a session")
	}

	// risk: exec makes every tool a capability guests never get.
	r = newPersonRig(t, &config.MCPServer{Guests: true, Risk: "exec"})
	a, _ = r.as.Issue("alice")
	r.people.set("habakkuk", "team", alice.Key, a)
	res := r.call(t, alice, true)
	if !res.IsError || !strings.Contains(res.Text, tools.ErrDenied.Error()) {
		t.Fatalf("guest policy: %+v", res)
	}
}

// A person who has not connected gets a sign-in (sent by SignIn, never in
// the result), and once they have, the call works.
func TestPersonWithoutLoginIsAskedToSignIn(t *testing.T) {
	r := newPersonRig(t, &config.MCPServer{Guests: true})
	res := r.call(t, alice, true)
	if !res.IsError || !strings.Contains(res.Text, `"Alice" has not connected`) || !strings.Contains(res.Text, "sign-in link privately") {
		t.Fatalf("not connected: %+v", res)
	}
	if strings.Contains(res.Text, "http") {
		t.Fatalf("a link in the result: %s", res.Text)
	}
	if len(r.signIns) != 1 || r.signIns[0].Key != alice.Key {
		t.Fatalf("sign-ins %+v", r.signIns)
	}
	a, _ := r.as.Issue("alice")
	r.people.set("habakkuk", "team", alice.Key, a)
	if res := r.call(t, alice, true); res.IsError || res.Text != "signed in as alice" {
		t.Fatalf("after connecting: %+v", res)
	}

	// The server stops taking the token and there is no refresh: the
	// person is asked to sign in again, and their session is closed.
	r.as.Expire()
	res = r.call(t, alice, true)
	if !res.IsError || !strings.Contains(res.Text, "has not connected") || len(r.signIns) != 2 {
		t.Fatalf("refused token: %+v (sign-ins %d)", res, len(r.signIns))
	}
	waitUntil(t, "session closed", func() bool { return r.m.PersonSessions("team") == 0 })
}

// A person's session closes after PersonIdle unused, and ClosePerson
// closes it at once.
func TestPersonSessionsCloseWhenIdle(t *testing.T) {
	r := newPersonRig(t, &config.MCPServer{Guests: true})
	r.m.PersonIdle = 150 * time.Millisecond
	a, _ := r.as.Issue("alice")
	b, _ := r.as.Issue("bob")
	r.people.set("habakkuk", "team", alice.Key, a)
	r.people.set("habakkuk", "team", bob.Key, b)
	r.call(t, alice, true)
	if r.m.PersonSessions("team") != 1 {
		t.Fatal("no session")
	}
	waitUntil(t, "idle session closed", func() bool { return r.m.PersonSessions("team") == 0 })
	// It reopens on the next call.
	if res := r.call(t, alice, true); res.IsError || res.Text != "signed in as alice" {
		t.Fatalf("reopened: %+v", res)
	}
	r.m.PersonIdle = time.Hour // too late for the running reaper; ClosePerson is tested next
	r.call(t, bob, true)
	r.m.ClosePerson("habakkuk", "team", bob.Key)
	r.m.ClosePerson("habakkuk", "team", alice.Key)
	if n := r.m.PersonSessions("team"); n != 0 {
		t.Fatalf("after ClosePerson: %d", n)
	}
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
