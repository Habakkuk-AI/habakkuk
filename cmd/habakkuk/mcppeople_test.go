package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/config"
	"github.com/habakkuk-ai/habakkuk/internal/llm/auth"
)

// hk mcp people lists who connected, never their tokens; hk mcp
// disconnect forgets one person's sign-in.
func TestMCPPeopleAndDisconnect(t *testing.T) {
	home := t.TempDir()
	ps := auth.NewPeopleStore(home, auth.NewStore(home))
	ctx := context.Background()
	login := auth.PersonLogin{Entry: auth.Entry{Kind: auth.MCP, AccessToken: "secret-access", RefreshToken: "secret-refresh"},
		Name: "Bea", Platform: "slack", LastUsed: time.Now()}
	if err := ps.Put(ctx, "habakkuk", "linear", "slack-bea-1", login); err != nil {
		t.Fatal(err)
	}
	if err := ps.Put(ctx, "team", "linear", "slack-bea-1", login); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := listPeople(&out, ps, "linear"); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "slack-bea-1") || !strings.Contains(s, "Bea") || strings.Contains(s, "secret") {
		t.Fatalf("people:\n%s", s)
	}
	out.Reset()
	if err := disconnectPerson(ctx, &out, ps, "linear", "slack-bea-1", "habakkuk"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "forgot slack-bea-1's sign-in") || !strings.Contains(out.String(), "cannot revoke") {
		t.Fatalf("disconnect: %s", out.String())
	}
	if l, _ := ps.Logins("habakkuk", "linear"); len(l) != 0 {
		t.Fatalf("still there: %v", l)
	}
	if l, _ := ps.Logins("team", "linear"); len(l) != 1 {
		t.Fatalf("-agent ignored: %v", l)
	}
}

func TestPeopleSignInDoctor(t *testing.T) {
	cfg := &config.Config{MCP: map[string]*config.MCPServer{"linear": {Accounts: "person"}}}
	var out bytes.Buffer
	if n := peopleSignInDoctor(cfg, &out); n != 1 || !strings.Contains(out.String(), "public_url") {
		t.Fatalf("no public_url: %d %s", n, out.String())
	}
	out.Reset()
	cfg.HTTP = &config.HTTP{PublicURL: "https://hk.example.com"}
	if n := peopleSignInDoctor(cfg, &out); n != 0 || !strings.Contains(out.String(), "https://hk.example.com/oauth/callback") {
		t.Fatalf("with public_url: %d %s", n, out.String())
	}
	if n := peopleSignInDoctor(&config.Config{}, &out); n != 0 {
		t.Fatal("flagged with no person servers")
	}
}
