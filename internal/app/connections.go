package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/agent"
	"github.com/habakkuk-ai/habakkuk/internal/channel"
	"github.com/habakkuk-ai/habakkuk/internal/llm/auth"
	"github.com/habakkuk-ai/habakkuk/internal/protocols/mcp"
	"github.com/habakkuk-ai/habakkuk/internal/protocols/mcp/connect"
	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

// openConnections wires people's own accounts on MCP servers with
// accounts: person: their tokens (mcp-people.json), who each call is for,
// the private sign-in link, the callback on the HTTP surface and the chat
// commands.
func (a *App) openConnections(home string) {
	a.People = auth.NewPeopleStore(home, a.Auth)
	a.MCP.People = personTokens{a.People}
	a.MCP.Caller = MCPCaller
	public := ""
	if a.Cfg.HTTP != nil {
		public = a.Cfg.HTTP.PublicURL
	}
	a.Connect = &connect.Service{Store: a.People, Servers: a.Cfg.MCP, PublicURL: public, Secret: a.Secret, Log: a.Log,
		Done: a.connected, Failed: a.connectFailed}
	a.closers = append(a.closers, a.Connect.Close)
	a.MCP.SignIn = a.mcpSignIn
	if a.Web != nil && public != "" && connect.Uses(a.Cfg.MCP) {
		a.Web.OAuth = a.Connect.Handler()
	}
	if a.Gateway != nil {
		a.Gateway.Connections = connectionCommands{a}
	}
}

// personTokens gives the MCP manager people's tokens, mapping "they have
// to sign in again" onto mcp.ErrNotConnected.
type personTokens struct{ s *auth.PeopleStore }

func (p personTokens) PersonToken(ctx context.Context, agentName, server, key string) (string, error) {
	tok, err := p.s.Token(ctx, agentName, server, key)
	if errors.Is(err, auth.ErrNotLoggedIn) || errors.Is(err, auth.ErrLoginExpired) {
		return "", fmt.Errorf("%w: %v", mcp.ErrNotConnected, err)
	}
	return tok, err
}

func (p personTokens) PersonInvalidate(ctx context.Context, agentName, server, key, token string) error {
	return p.s.Invalidate(ctx, agentName, server, key, token)
}

// MCPCaller says who a call to a server with accounts: person is for: the
// person behind the turn, and whether they asked just now. A delegated
// task never counts as their request: a sub-agent may be another agent,
// whose connections are separate, and its work is not the request the
// person is waiting on.
func MCPCaller(ctx context.Context, env *tools.Env) mcp.Caller {
	p := agent.PersonFrom(ctx)
	info := agent.TurnInfoFrom(ctx)
	c := mcp.Caller{Key: p.Key, Name: p.Label(), Owner: p.Owner}
	if env != nil && env.Policy != nil && env.Policy.Guest {
		c.Guest, c.Owner = true, false
	}
	switch {
	case info.Delegated:
		c.Unattended = "a task delegated to a sub-agent"
	case info.Source == agent.SourceSchedule:
		c.Unattended = "a scheduled run"
	case info.Source == agent.SourceBoard:
		c.Unattended = "a board card"
	case info.Source == agent.SourceA2A:
		c.Unattended = "a request from another agent"
	case info.Source != "":
		c.Unattended = "unattended work"
	case info.Background:
		c.Unattended = "background work, such as a webhook or a follow-up nobody sent"
	}
	return c
}

// signInEvery is how long after sending a person a sign-in link another
// call needing it sends none.
const signInEvery = 2 * time.Minute

// signInText is the private message carrying a person's link.
func signInText(server string, l connect.Link) string {
	if l.Code != "" {
		return fmt.Sprintf("To let me use %s with your own account, open %s and enter the code %s. It's only for you, so don't share it.", server, l.URL, l.Code)
	}
	return fmt.Sprintf("To let me use %s with your own account, sign in here. The link works once, for the next %d minutes, and only for you, so don't share it:\n\n%s",
		server, int(l.TTL.Minutes()), l.URL)
}

// connectInstruction is what the agent tells someone it could not reach
// one to one.
func connectInstruction(server string) string {
	return fmt.Sprintf("Do not post any link here. Tell them to message you one to one and send /connect %s there; they will get a sign-in link only they can see.", server)
}

// mcpSignIn sends a person who has not connected a server a sign-in link,
// in a one-to-one chat with them only, and says what the agent should tell
// them. The link never goes into the result, which the transcript keeps.
func (a *App) mcpSignIn(ctx context.Context, env *tools.Env, server string, c mcp.Caller) string {
	var origin channel.Address
	raw := agent.OriginFrom(ctx)
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &origin)
	}
	if a.Gateway == nil || origin.Account == "" {
		return connectInstruction(server)
	}
	dm, err := a.Gateway.PrivateChat(ctx, origin)
	if err != nil {
		return connectInstruction(server)
	}
	// One link at a time: a model that retries must not flood their chat.
	sentKey := env.Agent + "\x00" + server + "\x00" + c.Key
	if at, ok := a.signInSent.Load(sentKey); ok && time.Since(at.(time.Time)) < signInEvery {
		return "Habakkuk sent them a sign-in link a moment ago, privately. Tell them to use it; do not retry until they have signed in."
	}
	notify, _ := json.Marshal(dm)
	p := agent.PersonFrom(ctx)
	link, err := a.Connect.Begin(ctx, connect.Request{Agent: env.Agent, Server: server, Key: c.Key, Name: c.Name, Platform: p.Platform,
		Notify: notify, Session: env.Session, Origin: raw})
	switch {
	case errors.Is(err, connect.ErrNoCallback):
		return fmt.Sprintf("Tell them they can't sign in to %s from here yet: the owner has to give this server a public address (http.public_url). Do not retry.", server)
	case err != nil:
		a.Log.Warn("mcp sign-in could not start", "server", server, "agent", env.Agent, "err", err)
		return fmt.Sprintf("Starting their sign-in failed (%v). Tell them to try /connect %s in a one-to-one chat with you later.", err, server)
	}
	if err := a.Gateway.SendNow(ctx, dm, signInText(server, link)); err != nil {
		a.Log.Warn("mcp sign-in link not sent", "server", server, "channel", dm.Account, "err", err)
		return connectInstruction(server)
	}
	a.signInSent.Store(sentKey, time.Now())
	where := "in a private message to them, not in this chat"
	if origin.Direct {
		where = "in this one-to-one chat (you do not see it)"
	}
	return fmt.Sprintf("Habakkuk has sent them a sign-in link %s. Tell them to open it and sign in. Do not ask them to paste a link, code or password here. When they have signed in, you will get a message that the connection is ready, and you can carry on.", where)
}

// connected tells the person they are connected, and when a chat request
// needed the connection, starts a turn there so the agent carries on.
func (a *App) connected(ctx context.Context, r connect.Request) {
	a.MCP.ClosePerson(r.Agent, r.Server, r.Key) // a session signed in as before is stale
	if a.Gateway == nil {
		return
	}
	var dm channel.Address
	if json.Unmarshal(r.Notify, &dm) == nil && dm.Account != "" {
		text := fmt.Sprintf("You're connected to %s with your own account. Send /disconnect %s whenever you want me to forget it.", r.Server, r.Server)
		if err := a.Gateway.SendNow(ctx, dm, text); err != nil {
			a.Log.Warn("connected notice not sent", "channel", dm.Account, "err", err)
		}
	}
	if r.Session == "" || len(r.Origin) == 0 {
		return
	}
	a.signInSent.Delete(r.Agent + "\x00" + r.Server + "\x00" + r.Key)
	name := strings.Join(strings.Fields(r.Name), " ") // the platform's display name, which they chose
	if len([]rune(name)) > 60 {
		name = string([]rune(name)[:60])
	}
	if name == "" {
		name = "The person who asked"
	}
	text := fmt.Sprintf("[%s has just connected %s with their own account. Carry on with what they asked for.]", name, r.Server)
	if _, err := a.Runner.SubmitTurn(ctx, agent.Turn{Session: r.Session, Text: text, Origin: r.Origin}); err != nil {
		a.Log.Warn("follow-up after sign-in not queued", "session", r.Session, "err", err)
		return
	}
	if a.Runner.Wake != nil {
		a.Runner.Wake()
	}
}

// connectFailed tells a person their device sign-in did not finish.
func (a *App) connectFailed(ctx context.Context, r connect.Request, err error) {
	var dm channel.Address
	if a.Gateway == nil || json.Unmarshal(r.Notify, &dm) != nil || dm.Account == "" {
		return
	}
	text := fmt.Sprintf("Signing in to %s didn't finish (%v). Send /connect %s to try again.", r.Server, err, r.Server)
	if err := a.Gateway.SendNow(ctx, dm, text); err != nil {
		a.Log.Warn("sign-in failure notice not sent", "channel", dm.Account, "err", err)
	}
}

// errNoSender: a command came from someone the engine cannot tell apart
// (no sender id on an account open to everyone).
var errNoSender = errors.New("this chat does not say who you are")

// connectionCommands backs /connect, /disconnect and /connections.
type connectionCommands struct{ a *App }

// person is who sent a command, as their turn would see them.
func (cc connectionCommands) person(agentName string, from channel.Address) agent.Person {
	raw, _ := json.Marshal(from)
	policy, _ := TurnPolicy(cc.a.Cfg, agentName, raw)
	return TurnPerson(cc.a.Cfg, raw, policy.Guest)
}

// personServers lists the servers with accounts: person that an agent uses
// and that p may use.
func (cc connectionCommands) personServers(agentName string, p agent.Person) []string {
	ac := cc.a.Cfg.Agents[agentName]
	if ac == nil {
		return nil
	}
	var out []string
	for name, srv := range cc.a.Cfg.MCP {
		if srv.PerPerson() && slices.Contains(ac.Toolsets, "mcp:"+name) && (p.Owner || srv.Guests) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func (cc connectionCommands) check(agentName, server string, p agent.Person) error {
	srv := cc.a.Cfg.MCP[server]
	if !slices.Contains(cc.personServers(agentName, p), server) {
		if names := cc.personServers(agentName, p); len(names) > 0 {
			return fmt.Errorf("%s isn't a service you can connect here. You can connect: %s", server, strings.Join(names, ", "))
		}
		return fmt.Errorf("%s isn't a service you can connect here", server)
	}
	if srv == nil {
		return fmt.Errorf("%s isn't a service you can connect here", server)
	}
	return nil
}

func (cc connectionCommands) Connect(ctx context.Context, agentName, server string, from channel.Address) (string, error) {
	p := cc.person(agentName, from)
	if p.Owner {
		return fmt.Sprintf("You're the owner, so I use your own sign-in to %s, made with `hk mcp login %s` on the server. There's nothing to connect here.", server, server), nil
	}
	if !p.HasProfile() {
		return "", errNoSender
	}
	if err := cc.check(agentName, server, p); err != nil {
		return "", err
	}
	notify, _ := json.Marshal(channel.Address{Account: from.Account, Conversation: from.Conversation, Thread: from.Thread, Direct: true})
	link, err := cc.a.Connect.Begin(ctx, connect.Request{Agent: agentName, Server: server, Key: p.Key, Name: p.Label(), Platform: p.Platform, Notify: notify})
	if errors.Is(err, connect.ErrNoCallback) {
		return fmt.Sprintf("You can't sign in to %s from here yet: the owner has to give this server a public address first.", server), nil
	}
	if err != nil {
		return "", err
	}
	return signInText(server, link), nil
}

func (cc connectionCommands) Disconnect(ctx context.Context, agentName, server string, from channel.Address) (string, error) {
	p := cc.person(agentName, from)
	if p.Owner {
		return fmt.Sprintf("You're the owner: run `hk mcp logout %s` on the server to forget your sign-in.", server), nil
	}
	if !p.HasProfile() {
		return "", errNoSender
	}
	found, revokeErr, err := cc.a.Connect.Disconnect(ctx, agentName, server, p.Key)
	if err != nil {
		return "", err
	}
	cc.a.MCP.ClosePerson(agentName, server, p.Key)
	switch {
	case !found:
		return fmt.Sprintf("You hadn't connected %s.", server), nil
	case revokeErr == nil:
		return fmt.Sprintf("Done: I forgot your sign-in to %s, and %s revoked it.", server, server), nil
	case errors.Is(revokeErr, auth.ErrNoRevocation):
		return fmt.Sprintf("Done: I forgot your sign-in to %s. %s can't revoke it from here, so remove Habakkuk from the apps connected to your account there too.", server, server), nil
	default:
		cc.a.Log.Warn("mcp token revocation failed", "server", server, "err", revokeErr)
		return fmt.Sprintf("I forgot your sign-in to %s, but asking %s to revoke it failed (%v). Remove Habakkuk from the apps connected to your account there too.", server, server, revokeErr), nil
	}
}

func (cc connectionCommands) Connections(_ context.Context, agentName string, from channel.Address) (string, error) {
	p := cc.person(agentName, from)
	if p.Owner {
		return "You're the owner: I use your own sign-ins from `hk mcp login` for every service. `hk mcp people NAME` on the server lists who else has connected.", nil
	}
	if !p.HasProfile() {
		return "", errNoSender
	}
	mine, err := cc.a.People.Servers(agentName, p.Key)
	if err != nil {
		return "", err
	}
	can := cc.personServers(agentName, p)
	if len(mine) == 0 {
		if len(can) == 0 {
			return "You haven't connected anything, and there's nothing here you can connect with your own account.", nil
		}
		return fmt.Sprintf("You haven't connected anything yet. You can connect: %s (send /connect NAME).", strings.Join(can, ", ")), nil
	}
	var b strings.Builder
	b.WriteString("Connected with your own account:")
	for _, name := range slices.Sorted(maps.Keys(mine)) {
		fmt.Fprintf(&b, "\n- %s, since %s", name, mine[name].ConnectedAt.Format("2 Jan 2006"))
	}
	b.WriteString("\n\n/disconnect NAME forgets one.")
	return b.String(), nil
}
