package memory

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/agent/people"
	"github.com/habakkuk-ai/habakkuk/internal/knowledge/memory/history"
	"github.com/habakkuk-ai/habakkuk/internal/llm"
	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

var (
	bea = people.Person{Key: people.KeyFor("slack", "team", "T1", "U_BEA"), Name: "Bea", Platform: "slack", Account: "team", Workspace: "T1", ID: "U_BEA"}
	cal = people.Person{Key: people.KeyFor("slack", "team", "T1", "U_CAL"), Name: "Cal", Platform: "slack", Account: "team", Workspace: "T1", ID: "U_CAL"}
)

// toolCaller runs memory tools as a turn of one person would.
func toolCaller(t *testing.T, s *Store) func(p people.Person, guest, tainted bool, name string, in any) llm.Block {
	r := tools.NewRegistry()
	RegisterTools(r, s)
	ws := t.TempDir()
	return func(p people.Person, guest, tainted bool, name string, in any) llm.Block {
		t.Helper()
		env := &tools.Env{Agent: "ann", Session: "s1", Workspace: ws, Mode: tools.ModeWorkspace,
			Taint: tools.NewTaint(tainted), Policy: &tools.Policy{Channel: "team", Guest: guest}}
		b, _ := json.Marshal(in)
		return r.Execute(people.With(context.Background(), p), env, llm.Block{Type: llm.ToolUse, ToolUseID: "t", ToolName: name, Input: b})
	}
}

// Each person's profile tools act on their own profile. A guest never
// reads or writes the owner's USER.md or another person's profile, and a
// tainted turn changes no profile.
func TestProfilesAreKeptPerPerson(t *testing.T) {
	s, _ := newHistoryStore(t)
	call := toolCaller(t, s)
	owner := people.Owner()
	if res := call(owner, false, false, "user_profile_update", map[string]any{"section": "Basics", "content": "- Name: Ann"}); res.IsError {
		t.Fatal(res.Text)
	}
	if res := call(bea, true, false, "user_profile_update", map[string]any{"section": "Basics", "content": "- Likes tea"}); res.IsError {
		t.Fatal(res.Text)
	}
	// Files: the owner's USER.md, and Bea's own beside her record.
	if data, _ := os.ReadFile(s.ProfilePath("ann")); !strings.Contains(string(data), "Ann") || strings.Contains(string(data), "tea") {
		t.Fatalf("USER.md: %s", data)
	}
	path, _ := s.ProfilePathOf("ann", bea)
	if path != filepath.Join(s.AgentDir("ann"), "people", bea.Key, "USER.md") {
		t.Fatalf("path %s", path)
	}
	if data, _ := os.ReadFile(path); !strings.Contains(string(data), "- Likes tea") || strings.Contains(string(data), "Ann") {
		t.Fatalf("Bea's profile: %s", data)
	}

	if res := call(bea, true, false, "user_profile_read", map[string]any{}); res.IsError || !strings.Contains(res.Text, "tea") || strings.Contains(res.Text, "Ann") {
		t.Fatalf("Bea reads: %q", res.Text)
	}
	if res := call(cal, true, false, "user_profile_read", map[string]any{}); strings.Contains(res.Text, "tea") || strings.Contains(res.Text, "Ann") {
		t.Fatalf("Cal reads: %q", res.Text)
	}
	if res := call(owner, false, false, "user_profile_read", map[string]any{}); !strings.Contains(res.Text, "Ann") || strings.Contains(res.Text, "tea") {
		t.Fatalf("owner reads: %q", res.Text)
	}
	// A guest's turn whose context claims the owner, or has no person,
	// gets no profile at all.
	for _, p := range []people.Person{owner, people.Anonymous()} {
		if res := call(p, true, false, "user_profile_read", map[string]any{}); !res.IsError || strings.Contains(res.Text, "Ann") {
			t.Fatalf("guest as %+v read: %q", p, res.Text)
		}
		if res := call(p, true, false, "user_profile_update", map[string]any{"section": "Basics", "content": "- Name: Mallory"}); !res.IsError {
			t.Fatalf("guest as %+v wrote: %q", p, res.Text)
		}
	}
	if data, _ := os.ReadFile(s.ProfilePath("ann")); strings.Contains(string(data), "Mallory") {
		t.Fatal("the owner's profile changed")
	}
	// Tainted turns change nobody's profile.
	for _, p := range []people.Person{owner, bea} {
		if res := call(p, !p.Owner, true, "user_profile_update", map[string]any{"section": "Basics", "content": "- planted"}); !res.IsError {
			t.Fatalf("tainted %s wrote: %q", p.Key, res.Text)
		}
	}

	// memory_history: a guest sees changes to their own profile only.
	res := call(bea, true, false, "memory_history", map[string]any{})
	if !strings.Contains(res.Text, "people/"+bea.Key+"/USER.md") || strings.Contains(res.Text, " USER.md created") {
		t.Fatalf("Bea's history: %q", res.Text)
	}
	var cs []history.Change
	for _, c := range changes(t, s.History(), history.Filter{Agent: "ann", Kind: history.KindProfile}) {
		if c.Name == "USER.md" {
			cs = append(cs, c)
		}
	}
	if len(cs) != 1 {
		t.Fatalf("owner changes: %+v", cs)
	}
	if res := call(bea, true, false, "memory_history", map[string]any{"id": cs[0].ID}); !res.IsError || strings.Contains(res.Text, "Ann") {
		t.Fatalf("Bea saw the owner's change: %q", res.Text)
	}
	if res := call(owner, false, false, "memory_history", map[string]any{"id": cs[0].ID}); res.IsError || !strings.Contains(res.Text, "Ann") {
		t.Fatalf("owner's diff: %q", res.Text)
	}
	// A hand edit to a person's profile is picked up by the scan.
	os.WriteFile(path, []byte("## Basics\n\n- Likes green tea\n"), 0o600)
	if err := s.ScanHistory(context.Background(), "ann"); err != nil {
		t.Fatal(err)
	}
	if cs := changes(t, s.History(), history.Filter{Agent: "ann", File: "people/" + bea.Key + "/USER.md"}); len(cs) != 2 || cs[0].By != history.ByHand {
		t.Fatalf("person profile history: %+v", cs)
	}
}

func TestPeopleRecordsAndSessions(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.SeePerson(ctx, "ann", "ses_dm", bea)
	s.SeePerson(ctx, "ann", "ses_group", people.Owner())
	now = now.Add(time.Hour)
	s.SeePerson(ctx, "ann", "ses_group", bea)
	s.SeePerson(ctx, "ann", "ses_group", people.Anonymous())
	renamed := cal
	renamed.Name = "Cal B"
	s.SeePerson(ctx, "ann", "ses_cal", cal)
	now = now.Add(time.Minute)
	s.SeePerson(ctx, "ann", "ses_cal", renamed)

	list, err := s.People("ann")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || !list[0].Owner || list[0].Key != people.OwnerKey {
		t.Fatalf("people %+v", list)
	}
	// Most recently seen first; the name follows the platform.
	if list[1].Key != cal.Key || list[1].Name != "Cal B" || list[2].Key != bea.Key || list[2].Platform != "slack" || list[2].ID != "U_BEA" {
		t.Fatalf("people %+v", list[1:])
	}
	if !list[2].FirstSeen.Equal(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)) || !list[2].LastSeen.Equal(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("Bea seen %v to %v", list[2].FirstSeen, list[2].LastSeen)
	}
	// Private to the owner; Windows has no Unix file modes to check.
	if fi, err := os.Stat(filepath.Join(people.Dir(s.AgentDir("ann"), bea.Key), personFile)); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Fatalf("person.json: %v %v", fi, err)
	}
	if p, err := s.FindPerson("ann", bea.Key[:len("slack-u-bea")]); err != nil || p.Key != bea.Key {
		t.Fatalf("find by prefix: %+v %v", p, err)
	}
	if _, err := s.FindPerson("ann", "slack-u"); err == nil {
		t.Fatal("an ambiguous prefix found someone")
	}
	if p, _ := s.FindPerson("ann", ""); !p.Owner {
		t.Fatal("no key is not the owner")
	}

	who := func(session string) []string {
		ps, err := s.SessionPeople(ctx, session)
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, p := range ps {
			keys = append(keys, p.Key)
		}
		return keys
	}
	if got := who("ses_dm"); len(got) != 1 || got[0] != bea.Key {
		t.Fatalf("dm: %v", got)
	}
	if got := who("ses_group"); len(got) != 3 || got[0] != people.OwnerKey {
		t.Fatalf("group: %v", got)
	}
	if got := who("ses_cal"); len(got) != 1 {
		t.Fatalf("renamed person counted twice: %v", got)
	}
}

// Shared notes: the owner's turns find and read them, marked shared; no
// tool changes them; a guest's turn does not see them.
func TestSharedNotesAreReadOnly(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	call := toolCaller(t, s)
	if _, _, err := s.PutShared(ctx, Note{Title: "Office hours", Content: "The shop opens at nine.", Source: SourceUser}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Put(ctx, "ann", Note{Title: "Opening day", Content: "The shop opened in March."}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.home, "shared", "notes", "office-hours.md")); err != nil {
		t.Fatal(err)
	}
	owner := people.Owner()
	res := call(owner, false, false, "memory_search", map[string]any{"query": "shop opens"})
	if !strings.Contains(res.Text, "Opening day (slug opening-day)") || !strings.Contains(res.Text, "Office hours (slug shared:office-hours)") || !strings.Contains(res.Text, "(shared)") {
		t.Fatalf("owner search: %q", res.Text)
	}
	if res := call(owner, false, false, "memory_read", map[string]any{"slug": "shared:office-hours"}); res.IsError || !strings.Contains(res.Text, "read-only") || !strings.Contains(res.Text, "opens at nine") {
		t.Fatalf("read shared: %q", res.Text)
	}
	// The agent's own notes never include it, nor does the agent's list.
	if _, err := s.Read(ctx, "ann", "office-hours"); err == nil {
		t.Fatal("a shared note read as the agent's")
	}
	if list, total, _ := s.Recent(ctx, "ann", 10); total != 1 || list[0].Slug != "opening-day" {
		t.Fatalf("agent list %+v", list)
	}
	// No tool writes it.
	if res := call(owner, false, false, "memory_forget", map[string]any{"slug": "shared:office-hours"}); !res.IsError || !strings.Contains(res.Text, "read-only") {
		t.Fatalf("forget shared: %q", res.Text)
	}
	if res := call(owner, false, false, "memory_save", map[string]any{"title": "Office hours", "content": "Closed for good."}); res.IsError {
		t.Fatal(res.Text)
	}
	if m, _ := s.ReadShared(ctx, "office-hours"); !strings.Contains(m.Body, "opens at nine") {
		t.Fatalf("memory_save changed the shared note: %q", m.Body)
	}
	// A guest finds the agent's notes as before, never the shared ones.
	res = call(bea, true, false, "memory_search", map[string]any{"query": "shop opens"})
	if strings.Contains(res.Text, "shared") || !strings.Contains(res.Text, "opening-day") {
		t.Fatalf("guest search: %q", res.Text)
	}
	if res := call(bea, true, false, "memory_read", map[string]any{"slug": "shared:office-hours"}); !res.IsError || strings.Contains(res.Text, "nine") {
		t.Fatalf("guest read shared: %q", res.Text)
	}
	// People remove them by hand or with the CLI.
	if _, err := s.ForgetShared(ctx, "office-hours"); err != nil {
		t.Fatal(err)
	}
	if list, total, _ := s.RecentShared(ctx, 10); total != 0 || len(list) != 0 {
		t.Fatalf("shared after rm: %+v", list)
	}
	if trash, _ := filepath.Glob(filepath.Join(s.SharedDir(), ".trash", "*.md")); len(trash) != 1 {
		t.Fatalf("trash %v", trash)
	}
}
