package channel

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/habakkuk-ai/habakkuk/internal/agent"
	"github.com/habakkuk-ai/habakkuk/internal/config"
)

// originOf reads the origin a message's turn was queued with.
func originOf(t *testing.T, r *rig, m Message) Address {
	t.Helper()
	var a Address
	waitFor(t, "turn queued", func() bool {
		j, err := r.q.Get(context.Background(), TurnID(m))
		if err != nil || j == nil {
			return false
		}
		var p agent.TurnPayload
		return j.Decode(&p) == nil && json.Unmarshal(p.Origin, &a) == nil
	})
	return a
}

// A turn's origin says who sent its message, so the turn knows whose
// profile to use; in a group each sender is named.
func TestTurnOriginCarriesTheSender(t *testing.T) {
	r := newRig(t, &config.Channel{AllowFrom: []string{"7", "*"}, Groups: "all"})
	owner := dm("m1", "hello")
	r.g.Handle(context.Background(), owner)
	if a := originOf(t, r, owner); a.Sender != "7" || a.SenderName != "Sam" || a.Trust != TrustOwner {
		t.Fatalf("owner's origin %+v", a)
	}
	guest := Message{Account: "tg", Conversation: "-500", ID: "m2", Sender: "9", SenderName: " Bea ", Text: "hi"}
	r.g.Handle(context.Background(), guest)
	if a := originOf(t, r, guest); a.Sender != "9" || a.SenderName != "Bea" || a.Trust != TrustGuest || a.Conversation != "-500" {
		t.Fatalf("guest's origin %+v", a)
	}
}

type fakeProfiles struct {
	fakeMemory
	mu   sync.Mutex
	from []Address
}

func (f *fakeProfiles) SenderProfile(_ context.Context, _ string, from Address) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.from = append(f.from, from)
	return "profile of " + from.Sender + " as " + from.Trust, nil
}

// /profile shows the sender their own profile, in a one-to-one chat only.
func TestProfileCommand(t *testing.T) {
	r := newRig(t, &config.Channel{AllowFrom: []string{"7", "*"}, Groups: "all"})
	mem := &fakeProfiles{}
	r.g.Memory = mem
	guest := dm("m1", "/profile")
	guest.Sender = "9"
	r.g.Handle(context.Background(), guest)
	waitFor(t, "profile", hasText(r.a, "profile of 9 as guest"))
	inGroup := Message{Account: "tg", Conversation: "-500", ID: "m2", Sender: "7", Text: "/profile"}
	r.g.Handle(context.Background(), inGroup)
	waitFor(t, "refused in a group", hasText(r.a, "/profile works only in a one-to-one chat"))
	mem.mu.Lock()
	defer mem.mu.Unlock()
	if len(mem.from) != 1 {
		t.Fatalf("asked for %+v", mem.from)
	}
}
