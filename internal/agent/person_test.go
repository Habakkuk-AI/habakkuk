package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/agent/people"
	"github.com/habakkuk-ai/habakkuk/internal/llm"
	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

// The frozen prompt holds nobody's profile: in a shared chat the sender
// changes from message to message, so each turn adds its sender's.
func TestFrozenPromptHoldsNoProfile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "USER.md"), []byte("## Basics\n\n- Name: Ade\n"), 0o600)
	for _, snap := range []Snapshot{{}, {Memory: true}} {
		if p := BuildSystemPrompt("habakkuk", dir, "/ws", snap); strings.Contains(p, "About the user") || strings.Contains(p, "Ade") {
			t.Fatalf("profile in the frozen prompt:\n%s", p)
		}
	}
}

func TestPersonProfileSection(t *testing.T) {
	dir := t.TempDir()
	section := func(p Person, memory bool) string {
		var b strings.Builder
		writePersonProfile(&b, dir, p, memory)
		return b.String()
	}
	owner := people.Owner()
	if got := section(owner, false); got != "" {
		t.Fatalf("section without memory or a profile: %q", got)
	}
	if got := section(owner, true); !strings.Contains(got, "# About the user") || !strings.Contains(got, "no profile of them yet") {
		t.Fatalf("empty owner profile: %q", got)
	}
	os.WriteFile(filepath.Join(dir, "USER.md"), []byte("## Basics\n\n- Name: Ade\n"), 0o600)
	got := section(owner, true)
	if !strings.Contains(got, "from your owner") || !strings.Contains(got, "<user_profile>\n## Basics\n\n- Name: Ade\n</user_profile>") || !strings.Contains(got, "user_profile_update") {
		t.Fatalf("owner profile: %q", got)
	}

	// A guest sees their own profile, labelled with their name, and never
	// the owner's.
	guest := Person{Key: people.KeyFor("slack", "team", "T1", "U_BEA"), Name: "Bea", Platform: "slack", ID: "U_BEA"}
	if got := section(guest, true); strings.Contains(got, "Ade") || !strings.Contains(got, `"Bea" (slack), who is not your owner`) || !strings.Contains(got, "no profile of them yet") {
		t.Fatalf("guest without a profile: %q", got)
	}
	os.MkdirAll(people.Dir(dir, guest.Key), 0o700)
	os.WriteFile(people.ProfilePath(dir, guest), []byte("## Work\n\n- Runs the night shift\n"), 0o600)
	got = section(guest, true)
	if strings.Contains(got, "Ade") || !strings.Contains(got, "- Runs the night shift") || !strings.Contains(got, `"Bea"`) {
		t.Fatalf("guest profile: %q", got)
	}
	// Another guest sees neither.
	other := Person{Key: people.KeyFor("slack", "team", "T1", "U_CAL"), Name: "Cal", Platform: "slack", ID: "U_CAL"}
	if got := section(other, true); strings.Contains(got, "Ade") || strings.Contains(got, "night shift") {
		t.Fatalf("another guest saw a profile: %q", got)
	}
	// A guest's turn with no sender has no profile at all.
	if got := section(people.Anonymous(), true); strings.Contains(got, "Ade") || strings.Contains(got, "<user_profile>") || !strings.Contains(got, "no profile for this turn") {
		t.Fatalf("anonymous: %q", got)
	}

	os.WriteFile(filepath.Join(dir, "USER.md"), []byte(strings.Repeat("é", maxProfileChars)), 0o600)
	if got := section(owner, false); !strings.Contains(got, "the profile is cut") || strings.Contains(got, "user_profile_update") {
		t.Fatalf("long profile not cut, or tools named without the memory toolset: %q", got[len(got)-200:])
	}
}

// Sessions made before profiles were per person froze the owner's profile
// into their prompt; each turn removes it.
func TestStripLegacyProfile(t *testing.T) {
	base := "You are X.\n\n# Standing instructions\n\nBe brief."
	withProfile := base + "\n\n# About the user\n\nYour profile of the user (USER.md). Keep it short.\n\n<user_profile>\n## Basics\n\n# Name: Ade\n</user_profile>\n\n# Memory\n\nNotes."
	if got := stripProfile(withProfile); got != base+"\n\n# Memory\n\nNotes." {
		t.Fatalf("strip:\n%s", got)
	}
	empty := base + "\n\n# About the user\n\nYou have no profile of the user yet. Keep it.\n\n# Memory\n\nNotes."
	if got := stripProfile(empty); got != base+"\n\n# Memory\n\nNotes." {
		t.Fatalf("strip empty:\n%s", got)
	}
	// An owner's own heading of that name is theirs, not the old section.
	own := base + "\n\n# About the user\n\nCall me Ade."
	if got := stripProfile(own); got != own {
		t.Fatalf("stripped the owner's own heading:\n%s", got)
	}
}

// promptModel records each request's system prompt and answers at once.
type promptModel struct {
	mu      sync.Mutex
	systems []string
}

func (m *promptModel) Send(_ context.Context, _ []llm.Target, req llm.Request, _ func(llm.Event)) (*llm.Response, error) {
	m.mu.Lock()
	m.systems = append(m.systems, req.System)
	m.mu.Unlock()
	return &llm.Response{Message: llm.Message{Role: llm.Assistant, Blocks: []llm.Block{{Type: llm.Text, Text: "ok"}}}, StopReason: llm.StopEnd, Model: "fake/m"}, nil
}

func (m *promptModel) last() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.systems[len(m.systems)-1]
}

// testOrigin is the origin the tests' PersonFunc and Policy read.
type testOrigin struct {
	Guest  bool   `json:"guest"`
	Sender string `json:"sender"`
	Name   string `json:"name"`
}

// Each turn's prompt shows the profile of the person who sent it: in one
// group session the owner sees theirs, a guest sees their own, and a
// guest's turn never gets the owner's, even when the PersonFunc says so.
func TestTurnPromptShowsTheSendersProfile(t *testing.T) {
	ctx := context.Background()
	model := &promptModel{}
	h := newHarness(t, model)
	spec := h.runner.Agents["habakkuk"]
	spec.Toolsets = []string{"core", memoryToolset}
	os.WriteFile(filepath.Join(spec.Dir, "USER.md"), []byte("## Basics\n\n- Name: Ade\n"), 0o600)
	bea := Person{Key: people.KeyFor("telegram", "tg", "", "42"), Name: "Bea", Platform: "telegram", ID: "42"}
	os.MkdirAll(people.Dir(spec.Dir, bea.Key), 0o700)
	os.WriteFile(people.ProfilePath(spec.Dir, bea), []byte("## Basics\n\n- Likes tea\n"), 0o600)

	h.runner.Policy = func(_ context.Context, _ *Spec, origin json.RawMessage, env *tools.Env) {
		var o testOrigin
		_ = json.Unmarshal(origin, &o)
		env.Policy = &tools.Policy{Channel: "tg", Guest: o.Guest}
	}
	lying := false // the PersonFunc wrongly calls a guest the owner
	h.runner.Person = func(_ context.Context, _ *Spec, origin json.RawMessage, guest bool) Person {
		var o testOrigin
		_ = json.Unmarshal(origin, &o)
		switch {
		case !guest || lying:
			return people.Owner()
		case o.Sender == "42":
			return bea
		}
		return people.Anonymous()
	}
	type seen struct {
		session, key string
	}
	var mu sync.Mutex
	var seenLog []seen
	h.runner.PersonSeen = func(_ context.Context, _, sessionID string, p Person) {
		mu.Lock()
		seenLog = append(seenLog, seen{sessionID, p.Key})
		mu.Unlock()
	}
	h.runner.SharedNotes = func(context.Context) ([]MemoryRef, int) {
		return []MemoryRef{{Title: "Office hours", Slug: "shared:office-hours"}}, 1
	}
	s, _ := h.runner.NewSession(ctx, "habakkuk")
	n := 0
	run := func(o testOrigin) string {
		t.Helper()
		n++
		origin, _ := json.Marshal(o)
		id, err := h.runner.SubmitTurn(ctx, Turn{ID: "t" + string(rune('a'+n)), Session: s.ID, Text: "hi", Origin: origin})
		if err != nil {
			t.Fatal(err)
		}
		j, _ := h.queue.Claim(ctx, "w", time.Minute, KindTurn)
		if j == nil || j.ID != id {
			t.Fatal("turn not claimable")
		}
		if _, err := h.runner.HandleTurn(ctx, j, "w"); err != nil {
			t.Fatal(err)
		}
		h.queue.Complete(ctx, j.ID, "w", "")
		return model.last()
	}

	owner := run(testOrigin{Sender: "1", Name: "Ade"})
	if !strings.Contains(owner, "- Name: Ade") || !strings.Contains(owner, "Office hours (shared:office-hours)") {
		t.Fatalf("owner's turn:\n%s", owner)
	}
	guest := run(testOrigin{Guest: true, Sender: "42", Name: "Bea"})
	if strings.Contains(guest, "- Name: Ade") || !strings.Contains(guest, "- Likes tea") || !strings.Contains(guest, `"Bea"`) {
		t.Fatalf("guest's turn:\n%s", guest)
	}
	if strings.Contains(guest, "Office hours") {
		t.Fatal("a guest's turn listed the shared notes")
	}
	lying = true
	if p := run(testOrigin{Guest: true, Sender: "42"}); strings.Contains(p, "- Name: Ade") || strings.Contains(p, "<user_profile>") {
		t.Fatalf("a guest's turn got the owner's profile:\n%s", p)
	}
	lying = false
	if p := run(testOrigin{Guest: true}); strings.Contains(p, "- Name: Ade") || strings.Contains(p, "Likes tea") {
		t.Fatalf("a guest's turn with no sender saw a profile:\n%s", p)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []seen{{s.ID, people.OwnerKey}, {s.ID, bea.Key}, {s.ID, ""}, {s.ID, ""}}
	if len(seenLog) != len(want) {
		t.Fatalf("seen %v, want %v", seenLog, want)
	}
	for i := range want {
		if seenLog[i] != want[i] {
			t.Fatalf("seen %v, want %v", seenLog, want)
		}
	}
}

// A delegated task speaks with the person its parent did: it has no
// origin of its own and inherits the parent's.
func TestDelegatedTaskKeepsThePerson(t *testing.T) {
	h := newHarness(t, &promptModel{})
	parent, _ := json.Marshal(testOrigin{Guest: true, Sender: "42"})
	var got json.RawMessage
	h.runner.Person = func(_ context.Context, _ *Spec, origin json.RawMessage, guest bool) Person {
		got = origin
		return Person{Key: people.KeyFor("telegram", "tg", "", "42"), ID: "42"}
	}
	s, _ := h.runner.NewSession(context.Background(), "habakkuk")
	tr := &turn{r: h.runner, ctx: context.Background(), spec: h.runner.Agents["habakkuk"], sess: s,
		sub: &SubturnSpec{ParentOrigin: parent}}
	tr.resolvePerson(&tools.Env{Policy: &tools.Policy{Guest: true}})
	if string(got) != string(parent) {
		t.Fatalf("origin %s, want the parent's %s", got, parent)
	}
	if p := PersonFrom(tr.ctx); p.ID != "42" || p.Owner {
		t.Fatalf("person %+v", p)
	}
	// Work nobody sent (no PersonFunc, no policy) is the owner's.
	h.runner.Person = nil
	tr = &turn{r: h.runner, ctx: context.Background(), spec: h.runner.Agents["habakkuk"], sess: s}
	tr.resolvePerson(&tools.Env{})
	if p := PersonFrom(tr.ctx); !p.Owner || p.Key != people.OwnerKey {
		t.Fatalf("person %+v", p)
	}
}
