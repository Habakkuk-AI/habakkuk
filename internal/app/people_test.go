package app

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/agent"
	"github.com/habakkuk-ai/habakkuk/internal/agent/people"
	"github.com/habakkuk-ai/habakkuk/internal/channel"
	"github.com/habakkuk-ai/habakkuk/internal/config"
	"github.com/habakkuk-ai/habakkuk/internal/knowledge/memory"
	"github.com/habakkuk-ai/habakkuk/internal/llm"
)

// teamConfig has a Slack account open to everyone, with one owner by id,
// and a closed Telegram account.
func teamConfig() *config.Config {
	return &config.Config{Channels: map[string]*config.Channel{
		"team": {Type: "slack", AllowFrom: []string{"U_OWNER", "*"}},
		"tg":   {Type: "telegram", AllowFrom: []string{"1001"}},
		"wa":   {Type: "whatsappagent", AllowFrom: []string{"*"}},
	}}
}

func origin(t *testing.T, a channel.Address) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// person is who TurnPolicy and TurnPerson together say a turn speaks with.
func person(cfg *config.Config, raw json.RawMessage) agent.Person {
	p, _ := TurnPolicy(cfg, "habakkuk", raw)
	return TurnPerson(cfg, raw, p.Guest)
}

func TestTurnPerson(t *testing.T) {
	cfg := teamConfig()
	group := channel.Address{Account: "team", Conversation: "T1/C1"}
	msg := func(sender, name string) channel.Message {
		return channel.Message{Account: "team", Conversation: "T1/C1", Sender: sender, SenderName: name}
	}

	// The owner, from any platform, is one person.
	owner := person(cfg, origin(t, group.From(msg("U_OWNER", "Ann"), true)))
	if !owner.Owner || owner.Key != people.OwnerKey || owner.ID != "U_OWNER" || owner.Platform != "slack" {
		t.Fatalf("owner in the group: %+v", owner)
	}
	if p := person(cfg, origin(t, channel.Address{Account: "tg", Conversation: "1001"}.From(channel.Message{Sender: "1001"}, true))); !p.Owner || p.Key != owner.Key {
		t.Fatalf("owner on telegram: %+v", p)
	}

	// Guests in a group each have their own key, scoped to the Slack team.
	bea := person(cfg, origin(t, group.From(msg("U_BEA", "Bea"), false)))
	cal := person(cfg, origin(t, group.From(msg("U_CAL", "Cal"), false)))
	if bea.Owner || bea.Key != people.KeyFor("slack", "team", "T1", "U_BEA") || bea.Name != "Bea" || bea.Workspace != "T1" {
		t.Fatalf("guest: %+v", bea)
	}
	if cal.Key == bea.Key || !people.ValidKey(cal.Key) {
		t.Fatalf("two guests: %s %s", bea.Key, cal.Key)
	}
	other := channel.Address{Account: "team", Conversation: "T2/C9"}.From(msg("U_BEA", "Bea"), false)
	if p := person(cfg, origin(t, other)); p.Key == bea.Key {
		t.Fatal("the same Slack id in another workspace is the same person")
	}
	// A guest who claims to be the owner in the origin's trust is still
	// judged by the policy: an unknown address is the strictest case.
	if p := person(cfg, json.RawMessage(`not json`)); p.Owner || p.HasProfile() {
		t.Fatalf("unknown origin: %+v", p)
	}

	// Turns with no human sender: the owner, unless the account is open to
	// everyone, where they count as a guest's and have no person; a
	// schedule a guest made keeps them.
	if p := person(cfg, nil); !p.Owner {
		t.Fatalf("CLI or schedule with no chat: %+v", p)
	}
	if p := person(cfg, origin(t, channel.Address{Account: "tg", Conversation: "1001"})); !p.Owner {
		t.Fatalf("schedule in the owner's chat: %+v", p)
	}
	if p := person(cfg, origin(t, group)); p.Owner || p.HasProfile() {
		t.Fatalf("schedule on the open account: %+v", p)
	}
	made := group
	made.Sender, made.SenderName = "U_BEA", "Bea"
	if p := person(cfg, origin(t, made)); p.Owner || p.Key != bea.Key {
		t.Fatalf("schedule Bea made: %+v", p)
	}
	// A WhatsApp agent only hears from the person who made it: the owner.
	if p := person(cfg, origin(t, channel.Address{Account: "wa", Conversation: "c"}.From(channel.Message{Sender: "user:7"}, true))); !p.Owner {
		t.Fatalf("whatsapp agent: %+v", p)
	}
}

// profileModel saves "SAVE: text" to the sender's profile, and records the
// system prompt of every turn's request (not the titles').
type profileModel struct {
	mu      sync.Mutex
	systems []string
}

func (m *profileModel) Send(_ context.Context, _ []llm.Target, req llm.Request, _ func(llm.Event)) (*llm.Response, error) {
	if strings.HasPrefix(req.System, "You name conversations") {
		return &llm.Response{Message: llm.Message{Role: llm.Assistant, Blocks: []llm.Block{{Type: llm.Text, Text: "A title"}}}, StopReason: llm.StopEnd, Model: "fake/m"}, nil
	}
	m.mu.Lock()
	m.systems = append(m.systems, req.System)
	m.mu.Unlock()
	last := req.Messages[len(req.Messages)-1]
	for _, b := range last.Blocks {
		if b.Type == llm.ToolResult {
			return &llm.Response{Message: llm.Message{Role: llm.Assistant, Blocks: []llm.Block{{Type: llm.Text, Text: "saved: " + b.Text}}},
				StopReason: llm.StopEnd, Model: "fake/m"}, nil
		}
	}
	if _, text, ok := strings.Cut(last.Text(), "SAVE: "); ok {
		in, _ := json.Marshal(map[string]string{"section": "Notes", "content": strings.TrimSpace(text)})
		return &llm.Response{Message: llm.Message{Role: llm.Assistant, Blocks: []llm.Block{
			{Type: llm.ToolUse, ToolUseID: "p", ToolName: "user_profile_update", Input: in}}}, StopReason: llm.StopToolUse, Model: "fake/m"}, nil
	}
	return &llm.Response{Message: llm.Message{Role: llm.Assistant, Blocks: []llm.Block{{Type: llm.Text, Text: "ok"}}}, StopReason: llm.StopEnd, Model: "fake/m"}, nil
}

func (m *profileModel) last() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.systems[len(m.systems)-1]
}

// One group session with the owner and two guests: each turn's prompt
// shows its sender's profile under their name, the profile tools write the
// sender's own, and no guest sees the owner's or the other guest's.
func TestGroupSessionKeepsEachPersonsProfile(t *testing.T) {
	ctx := context.Background()
	a := openWithMemory(t, "")
	a.Cfg.Channels = teamConfig().Channels
	model := &profileModel{}
	a.Runner.Models = model
	sess, err := a.Runner.NewSession(ctx, "habakkuk")
	if err != nil {
		t.Fatal(err)
	}
	group := channel.Address{Account: "team", Conversation: "T1/C1"}
	n := 0
	say := func(sender, name string, owner bool, text string) (string, string) {
		t.Helper()
		n++
		m := channel.Message{Account: "team", Conversation: "T1/C1", ID: "m" + string(rune('0'+n)), Sender: sender, SenderName: name}
		id, err := a.Runner.SubmitTurn(ctx, agent.Turn{Session: sess.ID, Text: name + ": " + text, Origin: origin(t, group.From(m, owner))})
		if err != nil {
			t.Fatal(err)
		}
		j, _ := a.Queue.Claim(ctx, "w", time.Minute, agent.KindTurn)
		if j == nil || j.ID != id {
			t.Fatalf("claim %v", j)
		}
		final, err := a.Runner.HandleTurn(ctx, j, "w")
		if err != nil {
			t.Fatal(err)
		}
		a.Queue.Complete(ctx, j.ID, "w", final)
		return final, model.last()
	}
	if final, _ := say("U_OWNER", "Ann", true, "SAVE: - Owner of the bakery"); !strings.Contains(final, "profile of Ann") {
		t.Fatalf("owner save: %q", final)
	}
	if final, _ := say("U_BEA", "Bea", false, "SAVE: - Bakes the sourdough"); !strings.Contains(final, "Bea") {
		t.Fatalf("Bea save: %q", final)
	}
	_, prompt := say("U_BEA", "Bea", false, "what do you know about me?")
	if !strings.Contains(prompt, `"Bea" (slack)`) || !strings.Contains(prompt, "Bakes the sourdough") || strings.Contains(prompt, "bakery") {
		t.Fatalf("Bea's prompt:\n%s", prompt)
	}
	_, prompt = say("U_CAL", "Cal", false, "and me?")
	if strings.Contains(prompt, "sourdough") || strings.Contains(prompt, "bakery") || !strings.Contains(prompt, `"Cal"`) {
		t.Fatalf("Cal's prompt:\n%s", prompt)
	}
	_, prompt = say("U_OWNER", "Ann", true, "hi")
	if !strings.Contains(prompt, "Owner of the bakery") || strings.Contains(prompt, "sourdough") {
		t.Fatalf("owner's prompt:\n%s", prompt)
	}

	owner, _ := a.Memory.Profile("habakkuk")
	bea := people.Person{Key: people.KeyFor("slack", "team", "T1", "U_BEA")}
	beas, _ := a.Memory.ProfileOf("habakkuk", bea)
	if !strings.Contains(owner, "bakery") || strings.Contains(owner, "sourdough") || !strings.Contains(beas, "sourdough") || strings.Contains(beas, "bakery") {
		t.Fatalf("owner %q, Bea %q", owner, beas)
	}
	// Who spoke is recorded: the people list and the session's people.
	list, _ := a.Memory.People("habakkuk")
	if len(list) != 3 || list[1].Name == "" || list[2].Name == "" {
		t.Fatalf("people %+v", list)
	}
	if ps, _ := a.Memory.SessionPeople(ctx, sess.ID); len(ps) != 3 {
		t.Fatalf("session people %+v", ps)
	}

	// /profile shows the sender their own.
	mc := memoryCommands{mem: a.Memory, cfg: a.Cfg}
	out, err := mc.SenderProfile(ctx, "habakkuk", group.From(channel.Message{Sender: "U_BEA"}, false))
	if err != nil || !strings.Contains(out, "sourdough") || strings.Contains(out, "bakery") {
		t.Fatalf("/profile for Bea: %q %v", out, err)
	}
	if _, err := mc.SenderProfile(ctx, "habakkuk", group); err == nil {
		t.Fatal("/profile with no sender on an open account")
	}
}

// The owner's turns list the shared notes; a guest's do not.
func TestSharedNotesInThePrompt(t *testing.T) {
	ctx := context.Background()
	a := openWithMemory(t, "")
	a.Cfg.Channels = teamConfig().Channels
	model := &profileModel{}
	a.Runner.Models = model
	if _, _, err := a.Memory.PutShared(ctx, memory.Note{Title: "Returns policy", Content: "30 days with a receipt.", Source: memory.SourceUser}); err != nil {
		t.Fatal(err)
	}
	sess, _ := a.Runner.NewSession(ctx, "habakkuk")
	if strings.Contains(sess.SystemPrompt, "Returns policy") {
		t.Fatal("shared notes frozen into the session prompt")
	}
	run := func(o json.RawMessage) string {
		t.Helper()
		id, _ := a.Runner.SubmitTurn(ctx, agent.Turn{Session: sess.ID, Text: "hi", Origin: o})
		j, _ := a.Queue.Claim(ctx, "w", time.Minute, agent.KindTurn)
		if j == nil || j.ID != id {
			t.Fatalf("claim %v", j)
		}
		if _, err := a.Runner.HandleTurn(ctx, j, "w"); err != nil {
			t.Fatal(err)
		}
		a.Queue.Complete(ctx, j.ID, "w", "")
		return model.last()
	}
	group := channel.Address{Account: "team", Conversation: "T1/C1"}
	if p := run(origin(t, group.From(channel.Message{Sender: "U_OWNER"}, true))); !strings.Contains(p, "# Shared notes") || !strings.Contains(p, "Returns policy (shared:returns-policy)") {
		t.Fatalf("owner's prompt:\n%s", p)
	}
	if p := run(origin(t, group.From(channel.Message{Sender: "U_BEA"}, false))); strings.Contains(p, "Returns policy") {
		t.Fatalf("guest's prompt:\n%s", p)
	}
}
