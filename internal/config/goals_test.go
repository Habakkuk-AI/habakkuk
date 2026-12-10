package config

import (
	"strings"
	"testing"
)

func TestGoalsConfig(t *testing.T) {
	base := strings.Replace(Template, "effort: high", `effort: high
    mission: Win cleaning contracts.
    goals:
      revenue:
        title: Reach $20,000 in monthly revenue
        target: 20000
        due: 2027-03-31
        checkin: "mon 09:00"
      offices:
        title: Sign ten office contracts
        parent: revenue`, 1)
	cfg, err := Parse([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.Agents["habakkuk"]
	if a.Mission != "Win cleaning contracts." || a.Goals["revenue"].Target == nil || *a.Goals["revenue"].Target != 20000 {
		t.Fatalf("agent: %+v", a)
	}
	for name, bad := range map[string]string{
		"no title":    "title: Reach $20,000 in monthly revenue\n",
		"bad due":     "due: 2027-03-31\n",
		"bad cadence": `checkin: "mon 09:00"` + "\n",
		"bad parent":  "parent: revenue",
	} {
		repl := map[string]string{
			"no title":    "title: \"\"\n",
			"bad due":     "due: March\n",
			"bad cadence": "checkin: whenever\n",
			"bad parent":  "parent: nowhere",
		}[name]
		if _, err := Parse([]byte(strings.Replace(base, bad, repl, 1))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
