package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Goals holds the defaults for agents' goals (agents.<name>.goals); nil is
// the defaults.
type Goals struct {
	// Checkin is the default cadence: daily, weekly (Monday 09:00, the
	// default), a day and time ("mon 09:00") or a cron expression.
	Checkin string `yaml:"checkin"`
	// MaxActive caps each agent's active goals (default 5).
	MaxActive int `yaml:"max_active"`
}

// Goal is one goal set in the config. Its key under agents.<name>.goals is
// its stable name. Habakkuk syncs it into control.db, where its check-ins
// and status live.
type Goal struct {
	Title    string   `yaml:"title,omitempty"`
	Detail   string   `yaml:"detail,omitempty"`
	Measure  string   `yaml:"measure,omitempty"` // how progress is measured, in plain words
	Target   *float64 `yaml:"target,omitempty"`  // leave out for a goal that can only be judged
	Unit     string   `yaml:"unit,omitempty"`
	Baseline *float64 `yaml:"baseline,omitempty"`
	// Due is a date, YYYY-MM-DD, in the config's timezone: the end of that
	// day. Empty is an ongoing goal.
	Due     string `yaml:"due,omitempty"`
	Checkin string `yaml:"checkin,omitempty"`
	// ReportTo is a `hk send` target for reports; empty is the agent's
	// home chat.
	ReportTo string `yaml:"report_to,omitempty"`
	// Ask is who answers when the goal is blocked: owner (default) or an
	// agent's name.
	Ask string `yaml:"ask,omitempty"`
	// Report is every (default: after each check-in) or changes (only
	// when health or status changes, a question is asked, or it ends).
	Report string `yaml:"report,omitempty"`
	// Parent is another goal of this agent (its key), or AGENT/KEY.
	Parent string `yaml:"parent,omitempty"`
}

// validateGoals checks agents' missions and goals.
func (c *Config) validateGoals() []error {
	var errs []error
	if g := c.Goals; g != nil {
		if g.MaxActive < 0 {
			errs = append(errs, fmt.Errorf("goals: max_active must be positive"))
		}
		if g.Checkin != "" {
			if err := checkCadence(g.Checkin); err != nil {
				errs = append(errs, fmt.Errorf("goals: %v", err))
			}
		}
	}
	for _, name := range c.AgentNames() {
		a := c.Agents[name]
		if a == nil {
			continue
		}
		if len(a.Mission) > 4000 {
			errs = append(errs, fmt.Errorf("agent %s: keep mission to a paragraph (under 4000 characters)", name))
		}
		for key, g := range a.Goals {
			bad := func(format string, args ...any) {
				errs = append(errs, fmt.Errorf("agent %s: goals.%s: "+format, append([]any{name, key}, args...)...))
			}
			if g == nil {
				bad("is empty")
				continue
			}
			if strings.ContainsAny(key, "/ ") || key == "" {
				bad("the key can't contain / or spaces")
			}
			if strings.TrimSpace(g.Title) == "" {
				bad("needs a title")
			}
			if g.Due != "" {
				if _, err := time.Parse("2006-01-02", g.Due); err != nil {
					bad("due %q: want YYYY-MM-DD", g.Due)
				}
			}
			if g.Checkin != "" {
				if err := checkCadence(g.Checkin); err != nil {
					bad("%v", err)
				}
			}
			switch g.Report {
			case "", "every", "changes":
			default:
				bad("report %q must be every or changes", g.Report)
			}
			if g.Ask != "" && g.Ask != "owner" && c.Agents[g.Ask] == nil {
				bad("ask %q: want owner or a configured agent", g.Ask)
			}
			if g.ReportTo != "" {
				if account, ok := HomeChannel(g.ReportTo); !ok {
					bad("report_to %q: want CHANNEL:CONVERSATION[:THREAD]", g.ReportTo)
				} else if c.Channels[account] == nil {
					bad("report_to %q names channel %q, which is not configured", g.ReportTo, account)
				}
			}
			if p := g.Parent; p != "" {
				pa, pk, cross := strings.Cut(p, "/")
				if !cross {
					pa, pk = name, p
				}
				if other := c.Agents[pa]; other == nil || other.Goals[pk] == nil {
					bad("parent %q is not a goal in this config", p)
				} else if pa == name && pk == key {
					bad("a goal can't be its own parent")
				}
			}
		}
	}
	return errs
}

// checkCadence reads a check-in cadence the way goals do: daily, weekly,
// "daily HH:MM", a day and a time, or a 5-field cron expression.
func checkCadence(spec string) error {
	s := strings.ToLower(strings.Join(strings.Fields(spec), " "))
	f := strings.Fields(s)
	switch {
	case s == "daily" || s == "weekly":
		return nil
	case len(f) == 2:
		if _, ok := weekday(f[0]); !ok && f[0] != "daily" {
			break
		}
		hh, mm, ok := strings.Cut(f[1], ":")
		h, e1 := strconv.Atoi(hh)
		m, e2 := strconv.Atoi(mm)
		if ok && e1 == nil && e2 == nil && h >= 0 && h < 24 && m >= 0 && m < 60 {
			return nil
		}
	case len(f) == 5:
		if _, err := retroCron.Parse(s); err == nil {
			return nil
		}
	}
	return fmt.Errorf("checkin %q: want daily, weekly, a day and time (\"mon 09:00\") or a cron expression", spec)
}

// GoalCheckin is the default check-in cadence.
func (c *Config) GoalCheckin() string {
	if c.Goals != nil && c.Goals.Checkin != "" {
		return c.Goals.Checkin
	}
	return "weekly"
}

// GoalMaxActive is how many active goals an agent may have.
func (c *Config) GoalMaxActive() int {
	if c.Goals != nil && c.Goals.MaxActive > 0 {
		return c.Goals.MaxActive
	}
	return 5
}
