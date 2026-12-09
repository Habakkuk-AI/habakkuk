package channel

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/habakkuk-ai/habakkuk/internal/config"
)

type fakeConnections struct {
	mu    sync.Mutex
	calls []string
	from  []Address
}

func (f *fakeConnections) note(what string, from Address) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, what)
	f.from = append(f.from, from)
}

func (f *fakeConnections) Connect(_ context.Context, agent, server string, from Address) (string, error) {
	f.note("connect "+agent+" "+server, from)
	return "sign in here: https://auth.example/authorize?state=SECRET", nil
}

func (f *fakeConnections) Disconnect(_ context.Context, agent, server string, from Address) (string, error) {
	f.note("disconnect "+server, from)
	return "forgot " + server, nil
}

func (f *fakeConnections) Connections(_ context.Context, agent string, from Address) (string, error) {
	f.note("list", from)
	return "you connected nothing", nil
}

// /connect, /disconnect and /connections answer in a one-to-one chat only;
// in a group the link is never posted.
func TestConnectionCommandsOnlyOneToOne(t *testing.T) {
	r := newRig(t, &config.Channel{AllowFrom: []string{"7", "*"}, Groups: "all"})
	fc := &fakeConnections{}
	r.g.Connections = fc
	ctx := context.Background()

	group := Message{Account: "tg", Conversation: "-500", ID: "g1", Sender: "9", SenderName: "Bea", Text: "/connect team"}
	r.g.Handle(ctx, group)
	waitFor(t, "refusal", hasText(r.a, "/connect works only in a one-to-one chat"))
	for _, s := range r.a.texts() {
		if strings.Contains(s, "SECRET") {
			t.Fatalf("link posted in a group: %q", s)
		}
	}

	m := dm("d1", "/connect team")
	m.Sender = "9"
	r.g.Handle(ctx, m)
	waitFor(t, "link", hasText(r.a, "state=SECRET"))
	r.a.mu.Lock()
	for i, s := range r.a.sent {
		if !strings.Contains(s.Text, "SECRET") {
			continue
		}
		if s.To.Conversation != "100" {
			t.Errorf("link went to %+v", s.To)
		}
		// Sent outside the job system: no delivery job holds the link.
		if r.a.keys[i] != "" {
			t.Errorf("link sent by delivery job %s", r.a.keys[i])
		}
	}
	r.a.mu.Unlock()
	m = dm("d2", "/disconnect team")
	m.Sender = "9"
	r.g.Handle(ctx, m)
	waitFor(t, "disconnect", hasText(r.a, "forgot team"))
	m = dm("d3", "/connections")
	m.Sender = "9"
	r.g.Handle(ctx, m)
	waitFor(t, "list", hasText(r.a, "you connected nothing"))

	fc.mu.Lock()
	defer fc.mu.Unlock()
	if strings.Join(fc.calls, ",") != "connect habakkuk team,disconnect team,list" {
		t.Fatalf("calls %v", fc.calls)
	}
	if f := fc.from[0]; f.Sender != "9" || f.Trust != TrustGuest || !f.Direct {
		t.Fatalf("from %+v", f)
	}
}

// opener is a recorder that can open one-to-one chats.
type opener struct {
	*recorder
	fail bool
}

func (o *opener) OpenDirect(_ context.Context, from Address) (Address, error) {
	if o.fail {
		return Address{}, errors.New("the user never started the bot")
	}
	return Address{Account: from.Account, Conversation: "dm-" + from.Sender}, nil
}

// SendPrivately reaches the person alone: in the chat they wrote in when
// it was one to one, in a DM the adapter opens otherwise, and never in a
// group.
func TestSendPrivately(t *testing.T) {
	r := newRig(t, &config.Channel{AllowFrom: []string{"*"}})
	ctx := context.Background()
	direct := Address{Account: "tg", Conversation: "100", Sender: "9", Direct: true}
	group := Address{Account: "tg", Conversation: "-500", Sender: "9"}

	if to, err := r.g.SendPrivately(ctx, direct, "secret one"); err != nil || to.Conversation != "100" {
		t.Fatalf("direct: %+v %v", to, err)
	}
	// The recorder cannot open DMs: nothing is sent for a group.
	if _, err := r.g.SendPrivately(ctx, group, "secret two"); !errors.Is(err, ErrNoPrivateChat) {
		t.Fatalf("group without opener: %v", err)
	}
	o := &opener{recorder: r.a}
	r.g.Adapters["tg"] = o
	if to, err := r.g.SendPrivately(ctx, group, "secret three"); err != nil || to.Conversation != "dm-9" || !to.Direct {
		t.Fatalf("group with opener: %+v %v", to, err)
	}
	o.fail = true
	if _, err := r.g.SendPrivately(ctx, group, "secret four"); !errors.Is(err, ErrNoPrivateChat) {
		t.Fatalf("opener failing: %v", err)
	}
	if _, err := r.g.SendPrivately(ctx, Address{Account: "tg", Conversation: "-500"}, "secret five"); !errors.Is(err, ErrNoPrivateChat) {
		t.Fatalf("no sender: %v", err)
	}
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	if len(r.a.sent) != 2 {
		t.Fatalf("sent %+v", r.a.sent)
	}
	for _, s := range r.a.sent {
		if s.To.Conversation == "-500" {
			t.Fatalf("sent to the group: %+v", s)
		}
	}
}

// A turn's origin says whether its message came one to one.
func TestTurnOriginSaysDirect(t *testing.T) {
	r := newRig(t, &config.Channel{AllowFrom: []string{"7", "*"}, Groups: "all"})
	m := dm("m1", "hello")
	r.g.Handle(context.Background(), m)
	if a := originOf(t, r, m); !a.Direct {
		t.Fatalf("direct origin %+v", a)
	}
	g := Message{Account: "tg", Conversation: "-500", ID: "m2", Sender: "9", Text: "hi"}
	r.g.Handle(context.Background(), g)
	if a := originOf(t, r, g); a.Direct {
		t.Fatalf("group origin %+v", a)
	}
}
