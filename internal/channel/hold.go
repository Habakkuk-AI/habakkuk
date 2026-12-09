package channel

import (
	"context"
	"strconv"

	"github.com/habakkuk-ai/habakkuk/internal/config"
)

// The owner's stop in a chat: /stop all holds every agent of the install
// (as hk stop --all does) and /resume lifts it. Both are the owner's only.
// While an agent is held its chats still take messages: each one is queued
// for when the hold is lifted, and the chat is told once per hold that the
// agent is stopped.

// stopAll answers /stop all.
func (g *Gateway) stopAll(ctx context.Context, ch *config.Channel, to Address) {
	m, _ := ctx.Value(messageKey{}).(Message)
	if m.Account != "" && !g.owner(ctx, ch, m) {
		g.reply(to, "/stop all: only the owner can do that here.")
		return
	}
	if g.StopAll == nil {
		g.reply(to, g.t(to, "stopall.unavailable"))
		return
	}
	g.resolveApproval(to, false)
	g.forgetAsked(to)
	jobs, procs, err := g.StopAll(ctx, "chat")
	if err != nil {
		g.Log.Error("stop all failed", "err", err)
		g.reply(to, g.t(to, "stopall.failed", shorten(err.Error(), 200)))
		return
	}
	g.reply(to, g.t(to, "stopall.done", jobs, procs))
}

// cmdResume answers /resume.
func (g *Gateway) cmdResume(ctx context.Context, c *Call) {
	if g.ResumeAll == nil {
		c.Reply(c.T("stopall.unavailable"))
		return
	}
	n, err := g.ResumeAll(ctx)
	switch {
	case err != nil:
		g.Log.Error("resume failed", "err", err)
		c.Reply(c.T("resume.failed", shorten(err.Error(), 200)))
	case n == 0:
		c.Reply(c.T("resume.idle"))
	default:
		c.Reply(c.T("resume.done"))
	}
}

// holdNotice tells a chat, once per hold, that the agent its message went
// to is stopped by the owner and the message waits. A spending limit is a
// different pause with its own message (internal/llm/budget).
func (g *Gateway) holdNotice(ctx context.Context, agentName string, to Address) {
	h, err := g.Queue.HeldFor(ctx, agentName)
	if err != nil || h == nil {
		return
	}
	key := to.key() + "\x00" + h.Agent + "\x00" + strconv.FormatInt(h.Since.UnixMilli(), 10)
	if _, told := g.heldTold.LoadOrStore(key, true); told {
		return
	}
	g.reply(to, g.t(to, "hold.notice"))
}
