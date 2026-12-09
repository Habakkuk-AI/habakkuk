package app

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/agent"
	"github.com/habakkuk-ai/habakkuk/internal/channel"
	"github.com/habakkuk-ai/habakkuk/internal/config"
	"github.com/habakkuk-ai/habakkuk/internal/llm"
	"github.com/habakkuk-ai/habakkuk/internal/llm/auth"
	"github.com/habakkuk-ai/habakkuk/internal/protocols/mcp"
	"github.com/habakkuk-ai/habakkuk/internal/protocols/mcp/connect"
	"github.com/habakkuk-ai/habakkuk/internal/protocols/mcp/oauthtest"
	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

// chatAdapter records what it sends; with dms it opens one-to-one chats.
type chatAdapter struct {
	mu   sync.Mutex
	sent []channel.Address
	text []string
}

func (c *chatAdapter) Run(ctx context.Context, _ channel.Inbox) error { <-ctx.Done(); return nil }
func (c *chatAdapter) Send(_ context.Context, to channel.Address, text, _ string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent, c.text = append(c.sent, to), append(c.text, text)
	return nil
}
func (c *chatAdapter) Format(s string) string    { return s }
func (c *chatAdapter) MaxLen() int               { return 4000 }
func (c *chatAdapter) StaleAfter() time.Duration { return time.Minute }

type dmAdapter struct{ *chatAdapter }

func (d dmAdapter) OpenDirect(_ context.Context, from channel.Address) (channel.Address, error) {
	team, _, _ := strings.Cut(from.Conversation, "/")
	return channel.Address{Account: from.Account, Conversation: team + "/D-" + from.Sender}, nil
}

func (c *chatAdapter) all() ([]channel.Address, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]channel.Address(nil), c.sent...), append([]string(nil), c.text...)
}

// whoamiModel calls the whoami tool for every message and reports what it
// returned.
type whoamiModel struct{}

func (whoamiModel) Send(_ context.Context, _ []llm.Target, req llm.Request, _ func(llm.Event)) (*llm.Response, error) {
	last := req.Messages[len(req.Messages)-1]
	for _, b := range last.Blocks {
		if b.Type == llm.ToolResult {
			return &llm.Response{Message: llm.Message{Role: llm.Assistant, Blocks: []llm.Block{{Type: llm.Text, Text: "tool: " + b.Text}}}, StopReason: llm.StopEnd}, nil
		}
	}
	return &llm.Response{Message: llm.Message{Role: llm.Assistant, Blocks: []llm.Block{
		{Type: llm.ToolUse, ToolUseID: "w1", ToolName: "mcp__team__whoami", Input: json.RawMessage(`{}`)},
	}}, StopReason: llm.StopToolUse}, nil
}

type accountsRig struct {
	a     *App
	as    *oauthtest.Server
	chat  *chatAdapter
	logs  *bytes.Buffer
	group channel.Address
	sess  string
}

func newAccountsRig(t *testing.T) *accountsRig {
	t.Helper()
	ctx := context.Background()
	a := openWithMemory(t, "")
	r := &accountsRig{a: a, as: oauthtest.New(t), chat: &chatAdapter{}, logs: &bytes.Buffer{},
		group: channel.Address{Account: "team", Conversation: "T1/C1"}}
	log := slog.New(slog.NewTextHandler(&syncBuffer{b: r.logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	a.Log = log
	a.Cfg.Channels = map[string]*config.Channel{"team": {Type: "slack", AllowFrom: []string{"U_OWNER", "*"}}}
	a.Cfg.MCP = map[string]*config.MCPServer{"team": {URL: r.as.MCPURL(), Auth: "oauth", Accounts: "person", Guests: true, Risk: "network"}}
	a.Cfg.Agents["habakkuk"].Toolsets = append(a.Cfg.Agents["habakkuk"].Toolsets, "mcp:team")
	a.Runner.Agents["habakkuk"].Toolsets = a.Cfg.Agents["habakkuk"].Toolsets
	a.Runner.Models = whoamiModel{}
	a.MCP = mcp.New(a.Cfg.MCP, a.Tools, a.Secret, log)
	t.Cleanup(a.MCP.Close)
	owner, refresh := r.as.Issue("owner")
	if err := a.Auth.Put(ctx, auth.MCPLoginName("team"), auth.Entry{Kind: auth.MCP, AccessToken: owner, RefreshToken: refresh,
		ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	a.MCP.Tokens = a.Auth
	a.Gateway = &channel.Gateway{Channels: a.Cfg.Channels, Adapters: map[string]channel.Adapter{"team": r.chat}, Runner: a.Runner, Log: log,
		Store: channel.NewStore(a.Control), Queue: a.Queue}
	a.openConnections(t.TempDir())
	cb := httptest.NewServer(a.Connect.Handler())
	t.Cleanup(cb.Close)
	a.Connect.PublicURL = cb.URL
	a.MCP.Start(ctx)
	sess, err := a.Runner.NewSession(ctx, "habakkuk")
	if err != nil {
		t.Fatal(err)
	}
	r.sess = sess.ID
	return r
}

type syncBuffer struct {
	mu sync.Mutex
	b  *bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

// turn runs one turn of the session and returns its reply.
func (r *accountsRig) turn(t *testing.T, tr agent.Turn) string {
	t.Helper()
	ctx := context.Background()
	tr.Session = r.sess
	id, err := r.a.Runner.SubmitTurn(ctx, tr)
	if err != nil {
		t.Fatal(err)
	}
	return r.run(t, id)
}

func (r *accountsRig) run(t *testing.T, id string) string {
	t.Helper()
	ctx := context.Background()
	j, _ := r.a.Queue.Claim(ctx, "w", time.Minute, agent.KindTurn)
	if j == nil || (id != "" && j.ID != id) {
		t.Fatalf("claim %v, want %s", j, id)
	}
	final, err := r.a.Runner.HandleTurn(ctx, j, "w")
	if err != nil {
		t.Fatal(err)
	}
	_ = r.a.Queue.Complete(ctx, j.ID, "w", final)
	return final
}

func (r *accountsRig) from(sender string, owner bool) json.RawMessage {
	m := channel.Message{Account: "team", Conversation: r.group.Conversation, ID: "m-" + sender, Sender: sender, SenderName: sender}
	raw, _ := json.Marshal(r.group.From(m, owner))
	return raw
}

var linkRe = regexp.MustCompile(`https?://\S+/authorize\?\S+`)

// End to end: a guest in a group is never shown a link there; with a
// platform that opens DMs the link goes to them alone; after they sign in
// the chat's turn carries on with their own account, while the owner keeps
// theirs, and a scheduled run uses neither.
func TestPersonAccountsEndToEnd(t *testing.T) {
	r := newAccountsRig(t)
	bea := r.from("U_BEA", false)

	// The adapter cannot open a DM: nothing is sent, the agent is told
	// how they connect.
	final := r.turn(t, agent.Turn{Text: "U_BEA: who am I there?", Origin: bea})
	if !strings.Contains(final, "/connect team") || strings.Contains(final, "http") {
		t.Fatalf("no DM: %q", final)
	}
	if sent, _ := r.chat.all(); len(sent) != 0 {
		t.Fatalf("sent %+v", sent)
	}

	// It can: the link goes to Bea's DM, never the group.
	r.a.Gateway.Adapters["team"] = dmAdapter{r.chat}
	final = r.turn(t, agent.Turn{Text: "U_BEA: who am I there?", Origin: bea})
	if !strings.Contains(final, "private message") || strings.Contains(final, "http") {
		t.Fatalf("with DM: %q", final)
	}
	sent, texts := r.chat.all()
	if len(sent) != 1 || sent[0].Conversation != "T1/D-U_BEA" {
		t.Fatalf("link sent to %+v", sent)
	}
	link := linkRe.FindString(texts[0])
	if link == "" {
		t.Fatalf("no link in %q", texts[0])
	}

	// Bea signs in: she is told in her DM, and the group's turn carries on.
	status, page, err := oauthtest.SignIn(link, "bea")
	if err != nil || status != http.StatusOK {
		t.Fatalf("sign-in %d %q %v", status, page, err)
	}
	sent, texts = r.chat.all()
	if len(sent) != 2 || sent[1].Conversation != "T1/D-U_BEA" || !strings.Contains(texts[1], "connected to team") {
		t.Fatalf("connected notice %+v %q", sent, texts)
	}
	if final := r.run(t, ""); final != "tool: signed in as bea" {
		t.Fatalf("follow-up turn: %q", final)
	}
	if final := r.turn(t, agent.Turn{Text: "Ann: and me?", Origin: r.from("U_OWNER", true)}); final != "tool: signed in as owner" {
		t.Fatalf("owner: %q", final)
	}
	if final := r.turn(t, agent.Turn{Text: "U_BEA: again", Origin: bea}); final != "tool: signed in as bea" {
		t.Fatalf("bea again: %q", final)
	}
	// A schedule Bea made runs with her as its person, but uses no account.
	final = r.turn(t, agent.Turn{Text: "scheduled", Origin: bea, Source: agent.SourceSchedule})
	if !strings.Contains(final, "works only on a person's own request") {
		t.Fatalf("schedule: %q", final)
	}

	// No token, refresh token, link or state in the transcript or the log.
	logins, _ := r.a.People.Logins("habakkuk", "team")
	var beas auth.PersonLogin
	for _, l := range logins {
		beas = l
	}
	msgs, err := r.a.Sessions.Messages(context.Background(), r.sess)
	if err != nil {
		t.Fatal(err)
	}
	var transcript strings.Builder
	for _, m := range msgs {
		for _, b := range m.Message.Blocks {
			transcript.WriteString(b.Text + "\n")
		}
	}
	state := regexp.MustCompile(`state=([^&\s]+)`).FindStringSubmatch(link)[1]
	for _, secret := range []string{beas.AccessToken, beas.RefreshToken, state, "/authorize?"} {
		if secret == "" {
			t.Fatalf("no secret to look for: %+v", beas)
		}
		if strings.Contains(transcript.String(), secret) {
			t.Fatalf("%q in the transcript:\n%s", secret, transcript.String())
		}
		if strings.Contains(r.logs.String(), secret) {
			t.Fatalf("%q in the log:\n%s", secret, r.logs.String())
		}
	}
}

// The chat commands: the owner is pointed at hk mcp login, a guest gets a
// link, and disconnect forgets and revokes.
func TestConnectionCommands(t *testing.T) {
	r := newAccountsRig(t)
	cc := connectionCommands{r.a}
	ctx := context.Background()
	dm := channel.Address{Account: "team", Conversation: "T1/D1"}
	beaFrom := dm.From(channel.Message{Sender: "U_BEA", SenderName: "Bea", Direct: true}, false)
	owner := dm.From(channel.Message{Sender: "U_OWNER", Direct: true}, true)

	if out, err := cc.Connect(ctx, "habakkuk", "team", owner); err != nil || !strings.Contains(out, "hk mcp login team") {
		t.Fatalf("owner: %q %v", out, err)
	}
	out, err := cc.Connect(ctx, "habakkuk", "team", beaFrom)
	link := linkRe.FindString(out)
	if err != nil || link == "" {
		t.Fatalf("bea: %q %v", out, err)
	}
	if _, err := cc.Connect(ctx, "habakkuk", "nope", beaFrom); err == nil {
		t.Fatal("connected an unknown server")
	}
	if status, _, _ := oauthtest.SignIn(link, "bea"); status != http.StatusOK {
		t.Fatal(status)
	}
	if out, _ := cc.Connections(ctx, "habakkuk", beaFrom); !strings.Contains(out, "- team, since") {
		t.Fatalf("connections: %q", out)
	}
	out, err = cc.Disconnect(ctx, "habakkuk", "team", beaFrom)
	if err != nil || !strings.Contains(out, "revoked") {
		t.Fatalf("disconnect: %q %v", out, err)
	}
	if len(r.as.Revoked()) == 0 {
		t.Fatal("nothing revoked")
	}
	if out, _ := cc.Connections(ctx, "habakkuk", beaFrom); !strings.Contains(out, "haven't connected") {
		t.Fatalf("after disconnect: %q", out)
	}

	// Without guests: true, guests cannot connect at all.
	r.a.Cfg.MCP["team"].Guests = false
	if _, err := cc.Connect(ctx, "habakkuk", "team", beaFrom); err == nil {
		t.Fatal("a guest connected a server closed to guests")
	}
}

// Who a call is for: only a person's own request counts.
func TestMCPCaller(t *testing.T) {
	env := &tools.Env{Policy: &tools.Policy{Guest: true}}
	base := agent.WithPerson(context.Background(), agent.Person{Key: "slack-bea-1234567890", Name: "Bea"})
	for _, tc := range []struct {
		info agent.TurnInfo
		want string
	}{
		{agent.TurnInfo{}, ""},
		{agent.TurnInfo{Typed: true}, ""},
		{agent.TurnInfo{Source: agent.SourceSchedule}, "a scheduled run"},
		{agent.TurnInfo{Source: agent.SourceBoard}, "a board card"},
		{agent.TurnInfo{Source: agent.SourceA2A}, "a request from another agent"},
		{agent.TurnInfo{Delegated: true}, "a task delegated to a sub-agent"},
		{agent.TurnInfo{Background: true}, "background work"},
	} {
		c := MCPCaller(agent.WithTurnInfo(base, tc.info), env)
		if !strings.HasPrefix(c.Unattended, tc.want) || (tc.want == "") != (c.Unattended == "") || !c.Guest || c.Owner || c.Key == "" {
			t.Errorf("%+v: %+v", tc.info, c)
		}
	}
	// A guest's policy wins over a context that claims the owner.
	c := MCPCaller(agent.WithPerson(context.Background(), agent.Person{Key: "owner", Owner: true}), env)
	if c.Owner {
		t.Fatalf("guest as owner: %+v", c)
	}
	_ = connect.CallbackPath
}
