package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/protocols/mcp/oauthtest"
)

// People's tokens are kept apart from the owner's, by agent, server and
// person, and refreshed like the owner's.
func TestPeopleStoreRefreshesAndKeepsPeopleApart(t *testing.T) {
	as := oauthtest.New(t)
	home := t.TempDir()
	now := time.Now()
	a := NewStore(home)
	a.Now = func() time.Time { return now }
	p := NewPeopleStore(home, a)
	ctx := context.Background()
	at, rt := as.Issue("alice")
	e := Entry{Kind: MCP, AccessToken: at, RefreshToken: rt, ExpiresAt: now.Add(time.Hour), TokenURL: as.AS.URL + "/token",
		ClientID: "c", TokenAuth: "none", Resource: as.MCPURL()}
	if err := p.Put(ctx, "habakkuk", "team", "alice-1", PersonLogin{Entry: e, Name: "Alice"}); err != nil {
		t.Fatal(err)
	}
	if tok, err := p.Token(ctx, "habakkuk", "team", "alice-1"); err != nil || tok != at {
		t.Fatalf("token %q %v", tok, err)
	}
	for _, other := range [][3]string{{"other", "team", "alice-1"}, {"habakkuk", "other", "alice-1"}, {"habakkuk", "team", "bob-1"}} {
		if _, err := p.Token(ctx, other[0], other[1], other[2]); !errors.Is(err, ErrNotLoggedIn) {
			t.Fatalf("%v: %v", other, err)
		}
	}
	if logins, _ := a.List(); len(logins) != 0 {
		t.Fatalf("auth.json got %v", logins)
	}

	// Refused once: the next Token refreshes, rotating the refresh token.
	if err := p.Invalidate(ctx, "habakkuk", "team", "alice-1", at); err != nil {
		t.Fatal(err)
	}
	tok, err := p.Token(ctx, "habakkuk", "team", "alice-1")
	if err != nil || tok == at || !strings.HasPrefix(tok, "at-alice-") {
		t.Fatalf("refreshed %q %v", tok, err)
	}
	logins, _ := p.Logins("habakkuk", "team")
	if l := logins["alice-1"]; l.RefreshToken == rt || l.LastUsed.IsZero() || l.Name != "Alice" {
		t.Fatalf("after refresh %+v", l)
	}

	// A refused refresh token means signing in again.
	as.ForgetRefresh()
	_ = p.Invalidate(ctx, "habakkuk", "team", "alice-1", tok)
	if _, err := p.Token(ctx, "habakkuk", "team", "alice-1"); !errors.Is(err, ErrLoginExpired) {
		t.Fatalf("expired refresh: %v", err)
	}
}

// A pending sign-in is taken once and not after it expires.
func TestPeopleStorePendingIsSingleUse(t *testing.T) {
	now := time.Now()
	a := NewStore(t.TempDir())
	a.Now = func() time.Time { return now }
	p := NewPeopleStore(t.TempDir(), a)
	ctx := context.Background()
	_ = p.PutPending(ctx, "one", Pending{Data: []byte(`1`), Expires: now.Add(time.Minute)})
	_ = p.PutPending(ctx, "two", Pending{Data: []byte(`2`), Expires: now.Add(time.Minute)})
	if pd, ok, err := p.TakePending(ctx, "one"); !ok || err != nil || string(pd.Data) != "1" {
		t.Fatalf("take %v %v", ok, err)
	}
	if _, ok, _ := p.TakePending(ctx, "one"); ok {
		t.Fatal("taken twice")
	}
	now = now.Add(2 * time.Minute)
	if _, ok, _ := p.TakePending(ctx, "two"); ok {
		t.Fatal("taken after it expired")
	}
}
