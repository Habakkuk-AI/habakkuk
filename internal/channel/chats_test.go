package channel

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/agent"
	"github.com/habakkuk-ai/habakkuk/internal/config"
	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

func TestMessageChatTool(t *testing.T) {
	r := newTeamRig(t, agent.ReportResults, "")
	r.g.Runner.Agents["marketing"].Chats = map[string]string{"alex": "slack:C9", "sam": "slack:C10"}
	tool := messageChatTool{r.g}
	run := func(env *tools.Env, call, chat, text string) (string, error) {
		in, _ := json.Marshal(map[string]string{"chat": chat, "text": text})
		return tool.Run(tools.WithCallID(context.Background(), call), env, in)
	}
	env := &tools.Env{Agent: "marketing", Session: "ses_1", Mode: tools.ModeWorkspace}
	if out, err := run(env, "c1", "alex", "Your weekly update is ready."); err != nil || !strings.Contains(out, "alex") {
		t.Fatalf("post: %q %v", out, err)
	}
	if _, err := run(env, "c1", "alex", "Your weekly update is ready."); err != nil { // the same call, retried
		t.Fatal(err)
	}
	waitFor(t, "post", hasText(r.slack, "Your weekly update is ready."))
	time.Sleep(100 * time.Millisecond)
	if got := r.slack.sentTo(); len(got) != 1 || got[0].Conversation != "C9" {
		t.Fatalf("slack got %+v, want one post to C9", got)
	}

	if _, err := run(env, "c2", "mum", "hi"); err == nil || !strings.Contains(err.Error(), "alex, sam") {
		t.Fatalf("unlisted chat: %v", err)
	}
	if _, err := run(&tools.Env{Agent: "boss", Session: "ses_2"}, "c3", "alex", "hi"); err == nil || !strings.Contains(err.Error(), "no other chats") {
		t.Fatalf("agent without chats: %v", err)
	}
	if _, err := run(env, "c4", "alex", " "); err == nil {
		t.Fatal("empty text accepted")
	}
	guest := &tools.Env{Agent: "marketing", Session: "ses_1", Policy: &tools.Policy{Guest: true}}
	if _, err := run(guest, "c5", "alex", "hi"); !errors.Is(err, tools.ErrDenied) {
		t.Fatalf("guest: %v", err)
	}
	ro := &tools.Env{Agent: "marketing", Session: "ses_1", Mode: tools.ModeReadOnly}
	if _, err := run(ro, "c6", "alex", "hi"); !errors.Is(err, tools.ErrDenied) {
		t.Fatalf("read-only: %v", err)
	}
}

// A turn that read outside content asks the owner before every post.
func TestMessageChatConfirmsWhenTainted(t *testing.T) {
	in := json.RawMessage(`{"chat":"alex","text":"hi"}`)
	if c := (messageChatTool{}).Confirm(context.Background(), &tools.Env{}, in); c != "" {
		t.Fatalf("clean turn asks: %q", c)
	}
	c := (messageChatTool{}).Confirm(context.Background(), &tools.Env{Taint: tools.NewTaint(true)}, in)
	if !strings.Contains(c, "alex") || !strings.Contains(c, "outside content") {
		t.Fatalf("tainted turn: %q", c)
	}
}

func TestUnknownDMsIgnore(t *testing.T) {
	r := newRig(t, &config.Channel{UnknownDMs: config.UnknownDMsIgnore})
	r.g.Handle(context.Background(), dm("m1", "hi"))
	time.Sleep(150 * time.Millisecond)
	if got := r.a.texts(); len(got) != 0 || r.model.calls != 0 {
		t.Fatalf("unknown sender got %q and %d model calls", got, r.model.calls)
	}
}

// guest_chats opens one group to everyone in it, as guests, and nothing else.
func TestGuestChats(t *testing.T) {
	r := newRig(t, &config.Channel{AllowFrom: []string{"1"}, GuestChats: []string{"-5"}, UnknownDMs: config.UnknownDMsIgnore})
	ctx := context.Background()
	other := Message{Account: "tg", Conversation: "-6", ID: "o1", Sender: "8", SenderName: "Bo", Text: "hello?", Mentioned: true}
	r.g.Handle(ctx, other)
	r.g.Handle(ctx, dm("d1", "let me in"))
	in := Message{Account: "tg", Conversation: "-5", ID: "g1", Sender: "8", SenderName: "Bo", Text: "check my draft", Mentioned: true}
	r.g.Handle(ctx, in)
	waitFor(t, "guest chat reply", hasText(r.a, "echo: Bo: check my draft"))
	time.Sleep(100 * time.Millisecond)
	if got := r.a.texts(); len(got) != 1 {
		t.Fatalf("got %q, want only the guest chat's reply", got)
	}
	ch := r.g.Channels["tg"]
	if !ch.GuestIn("-5") || ch.GuestIn("-6") || r.g.owner(ctx, ch, in) {
		t.Fatal("a guest chat member must be a guest, and only there")
	}
}

func TestGroupLineNamesTheGroup(t *testing.T) {
	r := newRig(t, &config.Channel{AllowFrom: []string{"8"}})
	g := Message{Account: "tg", Conversation: "-5", ID: "g1", Sender: "8", SenderName: "Bo", ChatName: "Alex  Updates", Text: "send the latest notes", Mentioned: true}
	r.g.Handle(context.Background(), g)
	waitFor(t, "reply", hasText(r.a, `[in the group chat "Alex Updates"]`))
}
