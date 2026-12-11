package goals

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/habakkuk-ai/habakkuk/internal/config"
)

// Sync makes the store match the goals in config.yaml. The config owns
// the fields it sets; the store owns what happens (status, check-ins,
// links). A new config goal is created active, and returned so the caller
// can queue its kickoff. A goal removed from the config is dropped, not
// deleted, so its history stays; put back, it is active again. A status
// the owner set elsewhere (paused, done) is kept.
func (s *Store) Sync(ctx context.Context, cfg *config.Config) (created []*Goal, errs []error) {
	ids := map[string]string{} // agent/key -> id
	type pending struct {
		g      *Goal
		parent string
	}
	var parents []pending
	agents := cfg.AgentNames()
	for _, name := range agents {
		ac := cfg.Agents[name]
		if ac == nil {
			continue
		}
		keys := make([]string, 0, len(ac.Goals))
		for k := range ac.Goals {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, key := range keys {
			gc := ac.Goals[key]
			if gc == nil {
				continue
			}
			g, isNew, err := s.syncOne(ctx, cfg, name, key, gc)
			if err != nil {
				errs = append(errs, fmt.Errorf("agents.%s.goals.%s: %w", name, key, err))
				continue
			}
			ids[name+"/"+key] = g.ID
			if isNew && g.Status.Open() {
				created = append(created, g)
			}
			parent := ""
			if gc.Parent != "" {
				parent = gc.Parent
				if !strings.Contains(parent, "/") {
					parent = name + "/" + parent
				}
			}
			parents = append(parents, pending{g, parent})
		}
	}
	for _, p := range parents {
		want := ""
		if p.parent != "" {
			want = ids[p.parent]
		}
		if p.g.Parent == want {
			continue
		}
		if _, err := s.Edit(ctx, p.g.ID, Changes{Parent: &want}, SourceConfig); err != nil {
			errs = append(errs, fmt.Errorf("agents.%s.goals.%s: parent: %w", p.g.Agent, p.g.ConfigKey, err))
		}
	}
	// Config goals that are gone from the config are dropped.
	rows, err := s.List(ctx, Filter{})
	if err != nil {
		return created, append(errs, err)
	}
	for _, g := range rows {
		if g.ConfigKey == "" || ids[g.Agent+"/"+g.ConfigKey] != "" {
			continue
		}
		if _, err := s.SetStatus(ctx, g.ID, Dropped, SourceConfig, "removed from config.yaml"); err != nil {
			errs = append(errs, fmt.Errorf("drop goal %s removed from config.yaml: %w", g.ID, err))
		}
	}
	return created, errs
}

// syncOne creates or updates one config goal.
func (s *Store) syncOne(ctx context.Context, cfg *config.Config, agentName, key string, gc *config.Goal) (*Goal, bool, error) {
	due, err := ParseDue(gc.Due, s.loc)
	if err != nil {
		return nil, false, err
	}
	checkin := gc.Checkin
	if checkin == "" {
		checkin = cfg.GoalCheckin()
	}
	existing, err := s.Resolve(ctx, agentName+"/"+key)
	if err != nil {
		g := Goal{Agent: agentName, ConfigKey: key, Title: gc.Title, Detail: gc.Detail, Measure: gc.Measure,
			Target: gc.Target, Unit: gc.Unit, Baseline: gc.Baseline, Current: gc.Baseline, Due: due, Checkin: checkin,
			ReportTo: gc.ReportTo, Ask: gc.Ask, Report: gc.Report, Source: SourceConfig, CreatedBy: SourceConfig}
		created, err := s.Create(ctx, g, SourceConfig)
		if err != nil {
			return nil, false, err
		}
		return created, true, nil
	}
	report, ask := gc.Report, gc.Ask
	if report == "" {
		report = ReportEvery
	}
	if ask == "" {
		ask = "owner"
	}
	var c Changes
	changed := false
	str := func(dst **string, have, want string) {
		if have != want {
			v := want
			*dst, changed = &v, true
		}
	}
	str(&c.Title, existing.Title, strings.TrimSpace(gc.Title))
	str(&c.Detail, existing.Detail, strings.TrimSpace(gc.Detail))
	str(&c.Measure, existing.Measure, strings.TrimSpace(gc.Measure))
	str(&c.Unit, existing.Unit, strings.TrimSpace(gc.Unit))
	str(&c.Checkin, existing.Checkin, strings.TrimSpace(checkin))
	str(&c.ReportTo, existing.ReportTo, strings.TrimSpace(gc.ReportTo))
	str(&c.Ask, existing.Ask, ask)
	str(&c.Report, existing.Report, report)
	if num(existing.Target) != num(gc.Target) {
		if gc.Target == nil {
			c.ClearTarget = true
		} else {
			c.Target = gc.Target
		}
		changed = true
	}
	if gc.Baseline != nil && num(existing.Baseline) != num(gc.Baseline) {
		c.Baseline, changed = gc.Baseline, true
	}
	if !existing.Due.Equal(due) {
		c.Due, changed = &due, true
	}
	g := existing
	if changed {
		if g, err = s.Edit(ctx, existing.ID, c, SourceConfig); err != nil {
			return nil, false, err
		}
	}
	if g.Status == Dropped && s.droppedByConfig(ctx, g.ID) {
		// Back in the config: active again.
		if g, err = s.SetStatus(ctx, g.ID, Active, SourceConfig, "back in config.yaml"); err != nil {
			return nil, false, err
		}
		return g, true, nil
	}
	return g, false, nil
}

// droppedByConfig reports whether the goal's last status change was the
// config sync dropping it.
func (s *Store) droppedByConfig(ctx context.Context, id string) bool {
	var actor string
	err := s.db.QueryRowContext(ctx, `SELECT actor FROM goal_events WHERE goal = ? AND kind = 'status' ORDER BY id DESC LIMIT 1`,
		id).Scan(&actor)
	return err == nil && actor == SourceConfig
}
