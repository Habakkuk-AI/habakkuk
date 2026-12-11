package events

import "testing"

func TestSubscribeAllSeesEverySession(t *testing.T) {
	b := NewBus()
	one, cancelOne := b.Subscribe("s1")
	defer cancelOne()
	all, cancelAll := b.SubscribeAll()

	b.Publish(Event{Session: "s1", Kind: Text, Text: "a"})
	b.Publish(Event{Session: "s2", Kind: ToolStart, Tool: "web_search"})

	if e := <-one; e.Session != "s1" {
		t.Fatalf("session subscriber got %+v", e)
	}
	select {
	case e := <-one:
		t.Fatalf("session subscriber got another session's event %+v", e)
	default:
	}
	for _, want := range []string{"s1", "s2"} {
		if e := <-all; e.Session != want {
			t.Fatalf("SubscribeAll got %q, want %q", e.Session, want)
		}
	}

	cancelAll()
	b.Publish(Event{Session: "s3", Kind: Text})
	select {
	case e := <-all:
		t.Fatalf("cancelled subscriber got %+v", e)
	default:
	}
}

func TestSubscribeAllDropsWhenFull(t *testing.T) {
	b := NewBus()
	_, cancel := b.SubscribeAll()
	defer cancel()
	for range 1000 { // must not block with nobody reading
		b.Publish(Event{Session: "s", Kind: Text})
	}
}
