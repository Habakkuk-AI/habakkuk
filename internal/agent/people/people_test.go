package people

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestKeyFor(t *testing.T) {
	k := KeyFor("slack", "team", "T012", "U0ABC")
	if !ValidKey(k) || !strings.HasPrefix(k, "slack-u0abc-") {
		t.Fatalf("key %q", k)
	}
	if KeyFor("slack", "team", "T012", "U0ABC") != k {
		t.Fatal("not stable")
	}
	// Every part counts, and ids that only differ in case or punctuation
	// stay apart.
	for _, other := range []string{
		KeyFor("slack", "team", "T999", "U0ABC"),
		KeyFor("slack", "other", "T012", "U0ABC"),
		KeyFor("discord", "team", "T012", "U0ABC"),
		KeyFor("slack", "team", "T012", "u0abc"),
		KeyFor("slack", "team", "T012", "U0-ABC"),
	} {
		if other == k {
			t.Fatalf("collision: %q", other)
		}
	}
	// Anything a platform calls an id becomes a safe folder name.
	for _, id := range []string{"../../etc", "@ade:matrix.org", "+1 555 0100", "名前", strings.Repeat("x", 500), ""} {
		k := KeyFor("matrix", "m", "", id)
		if !ValidKey(k) || strings.ContainsAny(k, `/\.:@ `) || filepath.Base(k) != k {
			t.Errorf("id %q: key %q", id, k)
		}
	}
}

func TestValidKey(t *testing.T) {
	for _, k := range []string{OwnerKey, "", "..", "a/b", "Upper-1", "-lead", strings.Repeat("a", 81)} {
		if ValidKey(k) {
			t.Errorf("%q is valid", k)
		}
	}
	if Dir("/a", OwnerKey) != "" || Dir("/a", "../x") != "" {
		t.Fatal("Dir took a bad key")
	}
}

func TestProfilePaths(t *testing.T) {
	dir := "/home/agents/habakkuk"
	if got := ProfilePath(dir, Owner()); got != filepath.Join(dir, "USER.md") {
		t.Fatalf("owner: %s", got)
	}
	g := Person{Key: KeyFor("telegram", "tg", "", "42")}
	if got := ProfilePath(dir, g); got != filepath.Join(dir, "people", g.Key, "USER.md") {
		t.Fatalf("guest: %s", got)
	}
	if ProfileName(g) != "people/"+g.Key+"/USER.md" || ProfileName(Owner()) != "USER.md" {
		t.Fatal("profile names")
	}
	if ProfilePath(dir, Anonymous()) != "" || Anonymous().HasProfile() {
		t.Fatal("a turn with no person has a profile")
	}
}

func TestFromDefaultsToTheOwner(t *testing.T) {
	if p := From(context.Background()); !p.Owner || p.Key != OwnerKey {
		t.Fatalf("no person: %+v", p)
	}
	g := Person{Key: KeyFor("telegram", "tg", "", "42"), Name: "Bea"}
	if p := From(With(context.Background(), g)); p != g {
		t.Fatalf("got %+v", p)
	}
	if p := From(With(context.Background(), Anonymous())); p.Owner || p.HasProfile() {
		t.Fatalf("anonymous became %+v", p)
	}
	if g.Label() != "Bea" || Owner().Label() != "the owner" || (Person{ID: "42"}).Label() != "42" {
		t.Fatal("labels")
	}
}
