package app

import (
	"context"
	"encoding/json"
	"path/filepath"

	"github.com/habakkuk-ai/habakkuk/internal/agent"
	"github.com/habakkuk-ai/habakkuk/internal/agent/projtrust"
	"github.com/habakkuk-ai/habakkuk/internal/channel"
	"github.com/habakkuk-ai/habakkuk/internal/config"
	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

// TurnPolicy is the tool policy of a turn of an agent that came from
// origin (a channel.Address; empty for a turn started on this machine). It
// also reports whether the origin is outside content (a webhook or
// trigger payload), which taints the turn.
func TurnPolicy(cfg *config.Config, agentName string, origin json.RawMessage) (p *tools.Policy, external bool) {
	p = &tools.Policy{}
	ac := cfg.Agents[agentName]
	if ac != nil {
		p.AllowTaintedExec = ac.AllowTaintedExec
		p.TrustedWrite, _ = cfg.TrustedWriteDirs(agentName)
	}
	// Folders that neither a trusted folder nor an approval rule covers.
	p.Protected, p.Home = cfg.ProtectedDirs(), cfg.Home
	for _, name := range cfg.AgentNames() { // an agent home configured elsewhere
		p.Protected = append(p.Protected, cfg.AgentDir(name))
	}
	if len(origin) == 0 {
		// No reply address: the CLI and TUI, but also the API, MCP
		// clients, editors, A2A and schedules with no chat. applyPolicy
		// makes it local only for a turn the owner typed here.
		return p, false
	}
	var addr channel.Address
	if json.Unmarshal(origin, &addr) != nil {
		// Not an address we know: treat it as the strictest case.
		p.Channel, p.Guest = "unknown", true
		return p, false
	}
	external = addr.Trust == channel.TrustExternal
	ch := cfg.Channels[addr.Account]
	if ch == nil {
		// An account the config no longer has: not this machine, and no
		// chat whose rules could apply.
		p.Channel, p.Guest = addr.Account, addr.Trust != channel.TrustOwner
		return p, external
	}
	if !ch.MessagingChannel() {
		if !external {
			p.Place = tools.PlaceLocal // the local web chat and dashboard
		}
		return p, external
	}
	p.Channel = addr.Account
	switch addr.Trust {
	case channel.TrustGuest:
		p.Guest = true
		// A sender the owner let in by "*": on an account set to ask, the
		// owner answers in the agent's home chat (agent.askHome).
		p.GuestAsk = ch.GuestsAskHome() && ac != nil && ac.Home != ""
	case "":
		// A turn with no sender behind it (a schedule, a goal carried on): on an
		// account anyone can talk to, or in one of its guest chats, assume
		// a guest asked for it.
		p.Guest = ch.GuestIn(addr.Conversation)
	}
	if !p.Guest && !external {
		// The owner's chat, or a schedule delivering there: rules saved in
		// this chat apply, and those from the config.
		p.Place = tools.ChatPlace(addr.Account, addr.Conversation)
	}
	if ac != nil {
		p.Allowed = map[tools.Capability]bool{}
		for c := range ac.ChannelAllowed() {
			p.Allowed[tools.Capability(c)] = true
		}
	}
	return p, external
}

// applyPolicy is the Runner's PolicyFunc.
func (a *App) applyPolicy(ctx context.Context, spec *agent.Spec, origin json.RawMessage, env *tools.Env) {
	p, external := TurnPolicy(a.Cfg, spec.Name, origin)
	p.Protected = append(p.Protected, a.scheduledScriptDirs(ctx)...)
	info := agent.TurnInfoFrom(ctx)
	if len(origin) == 0 && info.Local {
		p.Place = tools.PlaceLocal
	}
	if info.Source == agent.SourceA2A {
		// Another agent's task is outside content: no rule answers for
		// it (the runner taints the turn too).
		p.Place = ""
	}
	// The owner's record of trusted project files is never a tool's to write.
	p.Locked = append(p.Locked, (&projtrust.Store{Home: a.Cfg.Home}).Folder())
	env.Policy = p
	if external {
		env.Taint.Mark()
	}
}

// scheduledScriptDirs are the folders scheduled commands run in or name: a
// file written there would run on the next tick, so no trusted folder
// covers them.
func (a *App) scheduledScriptDirs(ctx context.Context) []string {
	if a.Schedules == nil {
		return nil
	}
	list, err := a.Schedules.List(ctx, "")
	if err != nil {
		a.Log.Warn("list schedules for the trusted-folder guard failed", "err", err)
		return nil
	}
	var out []string
	for _, sc := range list {
		if sc.Command == "" {
			continue
		}
		if sc.Workdir != "" {
			dir := sc.Workdir
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(a.Cfg.WorkspaceDir(sc.Agent), dir)
			}
			out = append(out, dir)
		}
		out = append(out, config.CommandDirs(sc.Command)...)
	}
	return out
}

// Rules are an agent's approval rules: agents.<name>.allow, then the ones
// saved by "Always allow" in the agent's folder.
func (a *App) Rules(agentName string) *tools.RuleFile {
	return &tools.RuleFile{Path: filepath.Join(a.Cfg.AgentDir(agentName), tools.RulesFileName), Config: a.Cfg.AllowRules(agentName)}
}
