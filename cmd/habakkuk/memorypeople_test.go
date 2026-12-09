package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/habakkuk-ai/habakkuk/internal/agent/people"
	"github.com/habakkuk-ai/habakkuk/internal/config"
	"github.com/habakkuk-ai/habakkuk/internal/core/store"
	"github.com/habakkuk-ai/habakkuk/internal/knowledge/memory"
	"github.com/habakkuk-ai/habakkuk/internal/knowledge/memory/history"
)

func TestMemoryPeopleAndSharedCLI(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	if err := store.WriteFileAtomic(filepath.Join(home, "config.yaml"), []byte(config.Template), 0o600); err != nil {
		t.Fatal(err)
	}
	mem, err := memory.Open(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	bea := people.Person{Key: people.KeyFor("telegram", "tg", "", "42"), Name: "Bea", Platform: "telegram", ID: "42"}
	mem.SeePerson(ctx, "habakkuk", "ses_1", bea)
	if _, err := mem.UpdateProfileOf(ctx, "habakkuk", bea, "Basics", "- Likes tea", memory.ProfileAppend); err != nil {
		t.Fatal(err)
	}
	mem.Close()

	for _, args := range [][]string{
		{"people"},
		{"profile"},
		{"profile", "-person", bea.Key},
		{"profile", "-person", "telegram-42"},
		{"shared"},
		{"shared", "add", "-tags", "team", "Office hours", "Open", "nine", "to", "five."},
		{"shared", "search", "office"},
		{"shared", "show", "shared:office-hours"},
		{"pin", "profile:" + bea.Key},
		{"shared", "rm", "office-hours"},
	} {
		if err := memoryCmd(ctx, home, args); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	for _, args := range [][]string{
		{"profile", "-person", "nobody"},
		{"profile", "extra"},
		{"people", "extra"},
		{"shared", "show", "missing"},
		{"shared", "rm"},
		{"shared", "add"},
		{"shared", "bogus"},
	} {
		if err := memoryCmd(ctx, home, args); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
	if trash, _ := filepath.Glob(filepath.Join(home, "shared", "notes", ".trash", "*.md")); len(trash) != 1 {
		t.Fatalf("shared trash %v", trash)
	}
	if _, err := os.Stat(filepath.Join(home, "shared", "notes", "office-hours.md")); err == nil {
		t.Fatal("removed shared note still there")
	}
	h, err := history.Open(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if ok, _ := h.Pinned(ctx, "habakkuk", history.KindProfile, people.ProfileName(bea)); !ok {
		t.Fatal("pin profile:KEY did not pin Bea's profile")
	}
}
