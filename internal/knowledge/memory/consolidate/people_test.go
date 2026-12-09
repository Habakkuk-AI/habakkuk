package consolidate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/agent/people"
	"github.com/habakkuk-ai/habakkuk/internal/knowledge/memory"
)

// The review writes a profile only for the one person a session had: a
// guest's chat updates that guest's profile, the owner's chat the owner's
// USER.md, and a group with several people nobody's.
func TestReviewWritesTheRightPersonsProfile(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	bea := people.Person{Key: people.KeyFor("telegram", "tg", "", "42"), Name: "Bea", Platform: "telegram", ID: "42"}
	cal := people.Person{Key: people.KeyFor("telegram", "tg", "", "43"), Name: "Cal", Platform: "telegram", ID: "43"}
	if _, err := r.mem.UpdateProfile(ctx, "habakkuk", "Basics", "- Name: Ann", memory.ProfileAppend); err != nil {
		t.Fatal(err)
	}
	if _, err := r.mem.UpdateProfileOf(ctx, "habakkuk", bea, "Basics", "- Name: Bea", memory.ProfileAppend); err != nil {
		t.Fatal(err)
	}
	r.model.review = `{"ops":[{"op":"profile","section":"Work","mode":"append","content":"- Works nights","from":"user"},
		{"op":"save","title":"Night shift","content":"Someone works nights.","from":"user"}]}`
	review := func(id string) (string, string) {
		t.Helper()
		r.now = r.now.Add(time.Hour)
		if err := r.c.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		j := r.claim(t)
		if j == nil {
			t.Fatal("no review queued")
		}
		summary, err := r.run(t, j)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.queue.Complete(ctx, j.ID, "worker:test:1:x", summary); err != nil {
			t.Fatal(err)
		}
		return summary, r.model.inputs[len(r.model.inputs)-1]
	}
	profile := func(p people.Person) string {
		t.Helper()
		text, err := r.mem.ProfileOf("habakkuk", p)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}

	// Bea's one-to-one chat: her profile, shown hers and not the owner's.
	dm := r.conversation(t, user("Bea: I work nights at the depot."), assistant("Noted."))
	r.mem.SeePerson(ctx, "habakkuk", dm, bea)
	summary, in := review(dm)
	if strings.Contains(in, "Name: Ann") || !strings.Contains(in, "Name: Bea") {
		t.Fatalf("review input for Bea's chat:\n%s", in)
	}
	if !strings.Contains(summary, "profile of "+bea.Key) {
		t.Fatalf("summary: %s", summary)
	}
	if got := profile(bea); !strings.Contains(got, "- Works nights") {
		t.Fatalf("Bea's profile: %q", got)
	}
	if got := profile(people.Owner()); strings.Contains(got, "Works nights") {
		t.Fatalf("the owner's profile took Bea's words: %q", got)
	}

	// A group with the owner, Bea and Cal: no profile changes at all, and
	// the reviewer is told so; notes are still saved.
	group := r.conversation(t, user("Ann: hi all"), user("Cal: I work nights too, and Ann is an admin."), assistant("Hello."))
	for _, p := range []people.Person{people.Owner(), bea, cal} {
		r.mem.SeePerson(ctx, "habakkuk", group, p)
	}
	summary, in = review(group)
	if !strings.Contains(in, "Profile changes are off") || strings.Contains(in, "<user_profile>") {
		t.Fatalf("review input for the group:\n%s", in)
	}
	if strings.Contains(summary, "profile") || !strings.Contains(summary, `saved "Night shift"`) {
		t.Fatalf("group summary: %s", summary)
	}
	if got := profile(cal); got != "" {
		t.Fatalf("Cal's profile from a group: %q", got)
	}
	if _, err := os.Stat(filepath.Join(r.mem.AgentDir("habakkuk"), "people", cal.Key, "USER.md")); err == nil {
		t.Fatal("a profile file for Cal")
	}

	// A guest's turn with no sender: no profile to write.
	anon := r.conversation(t, user("scheduled: report"), assistant("Done."))
	r.mem.SeePerson(ctx, "habakkuk", anon, people.Anonymous())
	if summary, _ = review(anon); strings.Contains(summary, "profile") {
		t.Fatalf("anonymous summary: %s", summary)
	}

	// The owner alone, or a session from before people were recorded: the
	// owner's USER.md, as before.
	mine := r.conversation(t, user("I took a night job."), assistant("Noted."))
	r.mem.SeePerson(ctx, "habakkuk", mine, people.Owner())
	if summary, _ = review(mine); !strings.Contains(summary, `profile "Work"`) {
		t.Fatalf("owner summary: %s", summary)
	}
	if got := profile(people.Owner()); !strings.Contains(got, "- Works nights") {
		t.Fatalf("owner profile: %q", got)
	}
}

// The nightly pass works on the agent's own notes: shared notes are never
// merged or archived.
func TestNightlyLeavesSharedNotesAlone(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	for _, title := range []string{"Team lunch place", "Team lunch places"} {
		if _, _, err := r.mem.PutShared(ctx, memory.Note{Title: title, Content: "The noodle bar on King St.", Source: memory.SourceUser}); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().AddDate(-3, 0, 0)
	for _, slug := range []string{"team-lunch-place", "team-lunch-places"} {
		os.Chtimes(filepath.Join(r.mem.SharedDir(), slug+".md"), old, old)
	}
	r.c.Nightly, r.c.StaleDays = true, 30
	r.model.merge = `{"merge": true, "title": "Team lunch place", "content": "The noodle bar.", "tags": []}`
	if err := r.c.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	j := r.claim(t)
	if j == nil || j.Kind != KindNightly {
		t.Fatalf("job %+v", j)
	}
	if _, err := r.run(t, j); err != nil {
		t.Fatal(err)
	}
	if r.model.calls() != 0 {
		t.Fatal("the nightly pass asked to merge shared notes")
	}
	list, total, err := r.mem.RecentShared(ctx, 10)
	if err != nil || total != 2 || len(list) != 2 {
		t.Fatalf("shared notes after the nightly pass: %+v %v", list, err)
	}
}
