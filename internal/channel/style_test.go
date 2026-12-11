package channel

import (
	"context"
	"testing"
	"time"
)

func TestReplaceDashes(t *testing.T) {
	cases := []struct{ in, want string }{
		{"No dashes here.", "No dashes here."},
		{"It's off now — it spent $14.", "It's off now, it spent $14."},
		{"It's off now—it spent $14.", "It's off now, it spent $14."},
		{"Toronto – Montreal", "Toronto, Montreal"},
		{"Open 9–5, Monday to Friday", "Open 9 to 5, Monday to Friday"},
		{"Pages 10 — 12", "Pages 10 to 12"},
		{"— first\n— second", "- first\n- second"},
		{"Done -- shipped.", "Done, shipped."},
		{"Ends with a dash —", "Ends with a dash"},
		{"Aside — like this — ends.", "Aside, like this, ends."},
		{"Rent · Food · Bus", "Rent, Food, Bus"},
		{"A dash before a stop —.", "A dash before a stop."},
		{"Keep `a—b` and\n```\nx — y\n```\nbut fix c — d", "Keep `a—b` and\n```\nx — y\n```\nbut fix c, d"},
		{"Unclosed `tick — here", "Unclosed `tick, here"},
		{"well-known and re-run stay", "well-known and re-run stay"},
	}
	for _, c := range cases {
		if got := ReplaceDashes(c.in); got != c.want {
			t.Errorf("ReplaceDashes(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRenderReplacesDashesOnlyWhenOn(t *testing.T) {
	a := &fakeStyleAdapter{}
	off := &Gateway{}
	if got := off.render(a, "a — b"); got != "a — b" {
		t.Errorf("off: got %q", got)
	}
	on := &Gateway{NoDashes: true}
	if got := on.render(a, "a — b"); got != "a, b" {
		t.Errorf("on: got %q", got)
	}
}

type fakeStyleAdapter struct{}

func (fakeStyleAdapter) Run(context.Context, Inbox) error                    { return nil }
func (fakeStyleAdapter) Send(context.Context, Address, string, string) error { return nil }
func (fakeStyleAdapter) Format(md string) string                             { return md }
func (fakeStyleAdapter) MaxLen() int                                         { return 4096 }
func (fakeStyleAdapter) StaleAfter() time.Duration                           { return time.Minute }
