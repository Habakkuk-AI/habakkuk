package connect

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/agent/people"
	"github.com/habakkuk-ai/habakkuk/internal/config"
	"github.com/habakkuk-ai/habakkuk/internal/llm/auth"
	"github.com/habakkuk-ai/habakkuk/internal/protocols/mcp/oauthtest"
)

var (
	aliceKey = people.KeyFor("slack", "team", "T1", "U_ALICE")
	bobKey   = people.KeyFor("slack", "team", "T1", "U_BOB")
)

type rig struct {
	svc  *Service
	as   *oauthtest.Server
	home string
	now  time.Time
	mu   sync.Mutex
	done []Request
}

func newRig(t *testing.T, public bool) *rig {
	t.Helper()
	r := &rig{as: oauthtest.New(t), home: t.TempDir(), now: time.Now()}
	a := auth.NewStore(r.home)
	a.Now = func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now }
	a.Sleep = func(ctx context.Context, d time.Duration) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
			return nil
		}
	}
	r.svc = &Service{
		Store:   auth.NewPeopleStore(r.home, a),
		Servers: map[string]*config.MCPServer{"team": {URL: r.as.MCPURL(), Auth: "oauth", Accounts: "person", Guests: true}},
		Done: func(_ context.Context, req Request) {
			r.mu.Lock()
			r.done = append(r.done, req)
			r.mu.Unlock()
		},
	}
	if public {
		mux := http.NewServeMux()
		mux.Handle(CallbackPath, r.svc.Handler())
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)
		r.svc.PublicURL = srv.URL
	}
	t.Cleanup(r.svc.Close)
	return r
}

func (r *rig) advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

func (r *rig) dones() []Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Request(nil), r.done...)
}

func (r *rig) begin(t *testing.T, key, name string) Link {
	t.Helper()
	l, err := r.svc.Begin(context.Background(), Request{Agent: "habakkuk", Server: "team", Key: key, Name: name, Platform: "slack",
		Session: "s1", Origin: json.RawMessage(`{"account":"team"}`)})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// The callback stores the token for the person the sign-in was started
// for, and the link works once.
func TestCallbackStoresTokenForThePerson(t *testing.T) {
	r := newRig(t, true)
	link := r.begin(t, aliceKey, "Alice")
	u, _ := url.Parse(link.URL)
	if u.Query().Get("redirect_uri") != r.svc.PublicURL+CallbackPath || u.Query().Get("code_challenge") == "" {
		t.Fatalf("link %s", link.URL)
	}
	if strings.Contains(link.URL, "verifier") {
		t.Fatal("the PKCE verifier is in the link")
	}
	status, page, err := oauthtest.SignIn(link.URL, "alice")
	if err != nil || status != http.StatusOK || !strings.Contains(page, "connected to team") {
		t.Fatalf("callback %d %q %v", status, page, err)
	}
	if strings.Contains(page, "at-alice") || strings.Contains(page, "rt-alice") {
		t.Fatalf("a token on the page: %s", page)
	}
	logins, _ := r.svc.Store.Logins("habakkuk", "team")
	l, ok := logins[aliceKey]
	if len(logins) != 1 || !ok || !strings.HasPrefix(l.AccessToken, "at-alice-") || l.RefreshToken == "" || l.Name != "Alice" || l.RevokeURL == "" {
		t.Fatalf("stored %+v", logins)
	}
	if d := r.dones(); len(d) != 1 || d[0].Key != aliceKey || d[0].Session != "s1" {
		t.Fatalf("done %+v", d)
	}
	// The owner's auth.json is untouched.
	if _, err := os.Stat(filepath.Join(r.home, "auth.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("auth.json: %v", err)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(filepath.Join(r.home, auth.PeopleFile))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode %v %v", auth.PeopleFile, fi.Mode(), err)
		}
	}

	// Replayed: the same state again is refused.
	status, page, _ = oauthtest.SignIn(link.URL, "mallory")
	if status != http.StatusBadRequest || !strings.Contains(page, "not valid") {
		t.Fatalf("replay %d %q", status, page)
	}
	logins, _ = r.svc.Store.Logins("habakkuk", "team")
	if !strings.HasPrefix(logins[aliceKey].AccessToken, "at-alice-") || len(logins) != 1 {
		t.Fatalf("replay changed the logins: %+v", logins)
	}
}

// An expired state is refused.
func TestCallbackRefusesExpiredState(t *testing.T) {
	r := newRig(t, true)
	link := r.begin(t, aliceKey, "Alice")
	r.advance(DefaultTTL + time.Second)
	status, page, _ := oauthtest.SignIn(link.URL, "alice")
	if status != http.StatusBadRequest || !strings.Contains(page, "not valid") {
		t.Fatalf("expired %d %q", status, page)
	}
	if logins, _ := r.svc.Store.Logins("habakkuk", "team"); len(logins) != 0 {
		t.Fatalf("stored %+v", logins)
	}
}

// A state changed to name another person, or signed with another key, is
// refused, and the real sign-in still works.
func TestCallbackRefusesStateForAnotherPerson(t *testing.T) {
	r := newRig(t, true)
	link := r.begin(t, aliceKey, "Alice")
	u, _ := url.Parse(link.URL)
	state := u.Query().Get("state")
	body, mac, _ := strings.Cut(state, ".")
	raw, _ := base64.RawURLEncoding.DecodeString(body)
	var p statePayload
	if err := json.Unmarshal(raw, &p); err != nil || p.Key != aliceKey || p.Agent != "habakkuk" || p.Server != "team" {
		t.Fatalf("payload %+v %v", p, err)
	}
	ctx := context.Background()
	p.Key = bobKey
	forged, _ := json.Marshal(p)
	for name, st := range map[string]string{
		"other person":  base64.RawURLEncoding.EncodeToString(forged) + "." + mac,
		"other key":     mustState(t, []byte("0123456789abcdef0123456789abcdef"), p),
		"no signature":  body,
		"empty":         "",
		"garbage":       "a.b",
		"other server":  mustStateFor(t, r, p, func(p *statePayload) { p.Key = aliceKey; p.Server = "other" }),
		"another agent": mustStateFor(t, r, p, func(p *statePayload) { p.Key = aliceKey; p.Agent = "other" }),
	} {
		if _, err := r.svc.Callback(ctx, url.Values{"state": {st}, "code": {"x"}}); !errors.Is(err, ErrBadState) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A state for bob, properly signed, but pointing at alice's sign-in.
	if _, err := r.svc.Callback(ctx, url.Values{"state": {mustStateFor(t, r, p, func(p *statePayload) { p.Key = bobKey })}, "code": {"x"}}); !errors.Is(err, ErrBadState) {
		t.Errorf("bob's state on alice's sign-in: %v", err)
	}
	if logins, _ := r.svc.Store.Logins("habakkuk", "team"); len(logins) != 0 {
		t.Fatalf("stored %+v", logins)
	}
	// That last one used up alice's pending sign-in: she starts again.
	link = r.begin(t, aliceKey, "Alice")
	if status, page, _ := oauthtest.SignIn(link.URL, "alice"); status != http.StatusOK {
		t.Fatalf("alice's own sign-in %d %q", status, page)
	}
	logins, _ := r.svc.Store.Logins("habakkuk", "team")
	if _, ok := logins[aliceKey]; !ok || len(logins) != 1 {
		t.Fatalf("stored %+v", logins)
	}
}

func mustState(t *testing.T, key []byte, p statePayload) string {
	t.Helper()
	s, err := makeState(key, p)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// mustStateFor signs a changed payload with the service's own key, as
// only the service itself could.
func mustStateFor(t *testing.T, r *rig, p statePayload, change func(*statePayload)) string {
	t.Helper()
	key, err := r.svc.Store.StateKey(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	change(&p)
	return mustState(t, key, p)
}

// Disconnect forgets the login and revokes it at the server.
func TestDisconnectForgetsAndRevokes(t *testing.T) {
	r := newRig(t, true)
	link := r.begin(t, aliceKey, "Alice")
	if status, _, _ := oauthtest.SignIn(link.URL, "alice"); status != http.StatusOK {
		t.Fatal(status)
	}
	logins, _ := r.svc.Store.Logins("habakkuk", "team")
	stored := logins[aliceKey]
	ctx := context.Background()
	found, revokeErr, err := r.svc.Disconnect(ctx, "habakkuk", "team", aliceKey)
	if err != nil || !found || revokeErr != nil {
		t.Fatalf("disconnect %v %v %v", found, revokeErr, err)
	}
	if rv := strings.Join(r.as.Revoked(), ","); !strings.Contains(rv, stored.RefreshToken) || !strings.Contains(rv, stored.AccessToken) {
		t.Fatalf("revoked %s", rv)
	}
	if _, err := r.svc.Store.Token(ctx, "habakkuk", "team", aliceKey); !errors.Is(err, auth.ErrNotLoggedIn) {
		t.Fatalf("token after disconnect: %v", err)
	}
	if found, _, _ := r.svc.Disconnect(ctx, "habakkuk", "team", aliceKey); found {
		t.Fatal("disconnected twice")
	}
}

// Without a public URL the device flow is used when the server offers it,
// and otherwise the sign-in says what the owner must set.
func TestDeviceFlowWithoutPublicURL(t *testing.T) {
	r := newRig(t, false)
	link := r.begin(t, bobKey, "Bob")
	if link.Code == "" || !strings.Contains(link.URL, "/activate") {
		t.Fatalf("device link %+v", link)
	}
	r.as.Approve("bob")
	deadline := time.Now().Add(5 * time.Second)
	for len(r.dones()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	logins, _ := r.svc.Store.Logins("habakkuk", "team")
	if !strings.HasPrefix(logins[bobKey].AccessToken, "at-bob-") {
		t.Fatalf("stored %+v", logins)
	}

	r2 := newRig(t, false)
	r2.as.NoDevice = true
	_, err := r2.svc.Begin(context.Background(), Request{Agent: "habakkuk", Server: "team", Key: bobKey})
	if !errors.Is(err, ErrNoCallback) {
		t.Fatalf("no device flow: %v", err)
	}
}

// Only servers with accounts: person, and only people other than the
// owner, sign in this way.
func TestBeginRefuses(t *testing.T) {
	r := newRig(t, true)
	r.svc.Servers["shared"] = &config.MCPServer{URL: r.as.MCPURL(), Auth: "oauth"}
	ctx := context.Background()
	for name, req := range map[string]Request{
		"owner":     {Agent: "habakkuk", Server: "team", Key: people.OwnerKey},
		"no key":    {Agent: "habakkuk", Server: "team"},
		"shared":    {Agent: "habakkuk", Server: "shared", Key: aliceKey},
		"no such":   {Agent: "habakkuk", Server: "nope", Key: aliceKey},
		"traversal": {Agent: "habakkuk", Server: "team", Key: "../x"},
	} {
		if _, err := r.svc.Begin(ctx, req); err == nil {
			t.Errorf("%s: began", name)
		}
	}
}
