package config

import (
	"strings"
	"testing"
)

const homeBase = mediaBase + `channels:
  wa-marketing: {type: whatsappagent, token_env: WA_MARKETING_KEY, agent: habakkuk}
`

func withAgent(agent string) string {
	return strings.Replace(homeBase, "{model: p/m}", agent, 1)
}

func TestHomeDefaults(t *testing.T) {
	cfg, err := Parse([]byte(withAgent("{model: p/m, home: \"wa-marketing:creator\"}")))
	if err != nil {
		t.Fatal(err)
	}
	if a := cfg.Agents["habakkuk"]; a.Home != "wa-marketing:creator" || a.ReportHome != ReportHomeResults {
		t.Fatalf("agent: home %q report_home %q", a.Home, a.ReportHome)
	}
	cfg, err = Parse([]byte(withAgent("{model: p/m, home: \"wa-marketing:creator:t1\", report_home: all}")))
	if err != nil || cfg.Agents["habakkuk"].ReportHome != ReportHomeAll {
		t.Fatalf("all: %v", err)
	}
	cfg, err = Parse([]byte(homeBase))
	if err != nil || cfg.Agents["habakkuk"].ReportHome != "" {
		t.Fatalf("no home: report_home %q, %v", cfg.Agents["habakkuk"].ReportHome, err)
	}
	if _, err := Parse([]byte(withAgent("{model: p/m, report_home: off}"))); err != nil {
		t.Fatalf("report_home off without home: %v", err)
	}
}

func TestHomeValidation(t *testing.T) {
	for agent, want := range map[string]string{
		`{model: p/m, home: "telegram:123"}`:                         `names channel "telegram", which is not configured`,
		`{model: p/m, home: "wa-marketing"}`:                         "want CHANNEL:CONVERSATION",
		`{model: p/m, home: "wa-marketing:"}`:                        "want CHANNEL:CONVERSATION",
		`{model: p/m, home: ":creator"}`:                             "want CHANNEL:CONVERSATION",
		`{model: p/m, home: "wa-marketing:creator", report_home: x}`: `report_home "x" must be off, results or all`,
		`{model: p/m, report_home: all}`:                             "report_home all needs home",
	} {
		_, err := Parse([]byte(withAgent(agent)))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want %q, got %v", agent, want, err)
		}
	}
}

func TestChatsValidation(t *testing.T) {
	cfg, err := Parse([]byte(withAgent(`{model: p/m, chats: {joshua: "wa-marketing:120363012345678901@g.us", olu_2: "wa-marketing:+2348031234567"}}`)))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Agents["habakkuk"].Chats["joshua"]; got != "wa-marketing:120363012345678901@g.us" {
		t.Fatalf("chats: %q", got)
	}
	for agent, want := range map[string]string{
		`{model: p/m, chats: {joshua: "telegram:123"}}`:        `names channel "telegram", which is not configured`,
		`{model: p/m, chats: {joshua: "wa-marketing"}}`:        "want CHANNEL:CONVERSATION",
		`{model: p/m, chats: {"my friend": "wa-marketing:1"}}`: "must be letters, digits",
	} {
		_, err := Parse([]byte(withAgent(agent)))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want %q, got %v", agent, want, err)
		}
	}
}

func TestUnknownDMsValidation(t *testing.T) {
	base := strings.Replace(homeBase, "agent: habakkuk}", "agent: habakkuk, unknown_dms: %s}", 1)
	for _, v := range []string{"pair", "ignore"} {
		if _, err := Parse([]byte(strings.Replace(base, "%s", v, 1))); err != nil {
			t.Errorf("%s: %v", v, err)
		}
	}
	if _, err := Parse([]byte(strings.Replace(base, "%s", "maybe", 1))); err == nil || !strings.Contains(err.Error(), "unknown_dms") {
		t.Errorf("maybe: %v", err)
	}
}

func TestGuestChatsValidation(t *testing.T) {
	base := strings.Replace(homeBase, "agent: habakkuk}", "agent: habakkuk, guest_chats: [%s]}", 1)
	if _, err := Parse([]byte(strings.Replace(base, "%s", `"120363012345678901@g.us"`, 1))); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse([]byte(strings.Replace(base, "%s", `"*"`, 1))); err == nil || !strings.Contains(err.Error(), "guest_chats") {
		t.Fatalf("*: %v", err)
	}
}
