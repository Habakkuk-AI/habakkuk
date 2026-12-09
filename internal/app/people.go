package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/habakkuk-ai/habakkuk/internal/agent"
	"github.com/habakkuk-ai/habakkuk/internal/agent/people"
	"github.com/habakkuk-ai/habakkuk/internal/channel"
	"github.com/habakkuk-ai/habakkuk/internal/config"
	"github.com/habakkuk-ai/habakkuk/internal/knowledge/memory"
)

// TurnPerson is who a turn speaks with, from its origin (a channel.Address
// carrying the sender) and whether its policy treats it as a guest's
// (TurnPolicy). Anyone the engine treats as the owner is the owner, with
// one profile across platforms. A guest is keyed by the channel type, the
// account, the workspace when the platform's user ids are only unique in
// one (a Slack team) and their platform id. A guest's turn with no sender
// in its origin (a schedule on an account open to everyone) has no person.
func TurnPerson(cfg *config.Config, origin json.RawMessage, guest bool) agent.Person {
	var addr channel.Address
	if len(origin) > 0 {
		_ = json.Unmarshal(origin, &addr)
	}
	p := people.Person{Name: addr.SenderName, Account: addr.Account, ID: addr.Sender}
	if addr.Sender != "" {
		p.Platform = addr.Account
		if ch := cfg.Channels[addr.Account]; ch != nil && ch.Type != "" {
			p.Platform = ch.Type
		}
		p.Workspace = workspaceOf(p.Platform, addr.Conversation)
	} else {
		p.Account = ""
	}
	if !guest {
		p.Owner, p.Key = true, people.OwnerKey
		return p
	}
	if p.ID == "" {
		return people.Anonymous()
	}
	p.Key = people.KeyFor(p.Platform, p.Account, p.Workspace, p.ID)
	return p
}

// workspaceOf is the workspace a conversation belongs to on platforms
// whose user ids are unique only inside one: a Slack conversation is
// "TEAM/CHANNEL".
func workspaceOf(platform, conversation string) string {
	if platform != "slack" {
		return ""
	}
	team, _, ok := strings.Cut(conversation, "/")
	if !ok {
		return ""
	}
	return team
}

// turnPerson is the Runner's PersonFunc.
func (a *App) turnPerson(_ context.Context, _ *agent.Spec, origin json.RawMessage, guest bool) agent.Person {
	return TurnPerson(a.Cfg, origin, guest)
}

// sharedNotes lists the shared notes for the prompt of the owner's turns.
func (a *App) sharedNotes(ctx context.Context) ([]agent.MemoryRef, int) {
	list, total, err := a.Memory.RecentShared(ctx, 50)
	if err != nil {
		a.Log.Warn("shared notes listing failed", "err", err)
		return nil, 0
	}
	var out []agent.MemoryRef
	for _, e := range list {
		out = append(out, agent.MemoryRef{Title: e.Title, Slug: memory.SharedPrefix + e.Slug, Untrusted: e.Untrusted})
	}
	return out, total
}

// wirePeople tells the runner who each turn speaks with, records it, and
// lists the shared notes.
func (a *App) wirePeople() {
	a.Runner.Person = a.turnPerson
	if a.Memory == nil {
		return
	}
	a.Runner.PersonSeen = a.Memory.SeePerson
	a.Runner.SharedNotes = a.sharedNotes
}

// SenderProfile shows whoever sent a chat message the profile the agent
// keeps of them (channel.ProfileCommands): the owner's USER.md, or that
// person's own. from is the message's origin, as its turn would carry it.
func (m memoryCommands) SenderProfile(_ context.Context, agentName string, from channel.Address) (string, error) {
	raw, _ := json.Marshal(from)
	policy, _ := TurnPolicy(m.cfg, agentName, raw)
	who := TurnPerson(m.cfg, raw, policy.Guest)
	if !who.HasProfile() {
		return "", memory.ErrNoPerson
	}
	text, err := m.mem.ProfileOf(agentName, who)
	if err != nil {
		return "", err
	}
	if text == "" {
		return "I have no profile of you yet. Tell me what you'd like me to remember about you, and I'll keep it here.", nil
	}
	return fmt.Sprintf("What I keep about you:\n\n%s", text), nil
}
