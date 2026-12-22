package whatsapp

import (
	"slices"
	"testing"

	"go.mau.fi/whatsmeow/types"
)

func TestTextMessageTagsInGroups(t *testing.T) {
	group := types.NewJID("120363012345678901", types.GroupServer)
	m := textMessage(group, "@2348111994693 you snooze you lose. cc @14375526807, not me@example.com")
	ext := m.GetExtendedTextMessage()
	if ext == nil || ext.GetText() == "" {
		t.Fatalf("want an extended text message, got %v", m)
	}
	want := []string{"2348111994693@s.whatsapp.net", "14375526807@s.whatsapp.net"}
	if got := ext.GetContextInfo().GetMentionedJID(); !slices.Equal(got, want) {
		t.Fatalf("tags %v, want %v", got, want)
	}
	if m := textMessage(group, "no tags here"); m.GetConversation() != "no tags here" {
		t.Fatalf("plain group text: %v", m)
	}
	dm := types.NewJID("2348111994693", types.DefaultUserServer)
	if m := textMessage(dm, "@2348111994693 hi"); m.GetConversation() == "" {
		t.Fatalf("a DM is sent as plain text: %v", m)
	}
}

func TestGroupNamesCache(t *testing.T) {
	var g groupNames
	jid := types.NewJID("120363012345678901", types.GroupServer)
	if n := g.name(t.Context(), nil, jid, nil); n != "" {
		t.Fatalf("unknown group: %q", n)
	}
	g.set(jid, "Josh Career")
	if n := g.name(t.Context(), nil, jid, nil); n != "Josh Career" {
		t.Fatalf("cached: %q", n)
	}
}
