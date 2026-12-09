package channel

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// DirectOpener is implemented by adapters that can open a one-to-one chat
// with someone they saw in a group (Slack conversations.open, a Telegram
// private chat, a Discord DM channel).
type DirectOpener interface {
	// OpenDirect returns the address of a one-to-one chat with the sender
	// of a turn's origin (from.Sender, seen in from.Conversation).
	OpenDirect(ctx context.Context, from Address) (Address, error)
}

// ErrNoPrivateChat means a message meant for one person could not be sent
// to them alone: the turn came from a group and the platform (or the bot)
// cannot open a one-to-one chat with them.
var ErrNoPrivateChat = errors.New("cannot reach this person in a one-to-one chat")

// PrivateChat is the one-to-one chat with the person who sent a turn's
// message: the chat the message came in when it was one to one, else one
// the adapter opens with them. It never returns a group.
func (g *Gateway) PrivateChat(ctx context.Context, origin Address) (Address, error) {
	if g.Adapters[origin.Account] == nil {
		return Address{}, fmt.Errorf("%w: no chat account %q", ErrNoPrivateChat, origin.Account)
	}
	if origin.Direct {
		return Address{Account: origin.Account, Conversation: origin.Conversation, Thread: origin.Thread, Direct: true}, nil
	}
	o, ok := g.Adapters[origin.Account].(DirectOpener)
	if !ok || origin.Sender == "" {
		return Address{}, ErrNoPrivateChat
	}
	dm, err := o.OpenDirect(ctx, origin)
	if err != nil {
		return Address{}, fmt.Errorf("%w: %v", ErrNoPrivateChat, err)
	}
	return Address{Account: origin.Account, Conversation: dm.Conversation, Thread: dm.Thread, Direct: true}, nil
}

// SendNow sends markdown to a chat at once, outside the job system, so the
// text is never stored in a delivery job or noted in any session. Use it
// for text only that chat may see, such as a sign-in link.
func (g *Gateway) SendNow(ctx context.Context, to Address, markdown string) error {
	to.ReplyTo = ""
	return g.send(ctx, to, markdown)
}

// SendPrivately sends markdown to the person who sent a turn's message, in
// a one-to-one chat only (PrivateChat), at once (SendNow). It returns the
// chat it used.
func (g *Gateway) SendPrivately(ctx context.Context, origin Address, markdown string) (Address, error) {
	to, err := g.PrivateChat(ctx, origin)
	if err != nil {
		return Address{}, err
	}
	if err := g.SendNow(ctx, to, markdown); err != nil {
		return Address{}, fmt.Errorf("%w: %v", ErrNoPrivateChat, err)
	}
	return to, nil
}

// ConnectionCommands backs /connect, /disconnect and /connections: a
// person's own sign-ins to MCP servers with accounts: person. from is the
// address the message's turn would carry as its origin (Address.From).
// Replies are Markdown for the chat; errors are shown as they are.
type ConnectionCommands interface {
	// Connect starts the person's sign-in to server and returns the reply
	// carrying their link; it is sent only to the one-to-one chat the
	// command came from.
	Connect(ctx context.Context, agent, server string, from Address) (string, error)
	// Disconnect forgets the person's login to server and revokes it where
	// the server can.
	Disconnect(ctx context.Context, agent, server string, from Address) (string, error)
	// Connections lists what the person has connected.
	Connections(ctx context.Context, agent string, from Address) (string, error)
}

// connectionCall checks a connection command may run here and returns the
// sender's address. Only in a one-to-one chat: a sign-in link must reach
// its person alone, and what they connected is theirs.
func (g *Gateway) connectionCall(ctx context.Context, c *Call, name string) (Address, bool) {
	if g.Connections == nil {
		c.Reply("Personal connections are not set up on this agent.")
		return Address{}, false
	}
	if c.Msg.Account != "" && !c.Msg.Direct {
		c.Reply(name + " works only in a one-to-one chat with me, so nothing about your accounts is shown to everyone here. Message me directly and send it there.")
		return Address{}, false
	}
	from := c.To
	if c.Msg.Account != "" {
		from = from.From(c.Msg, g.owner(ctx, c.Channel, c.Msg))
	}
	return from, true
}

func (g *Gateway) cmdConnect(ctx context.Context, c *Call) {
	from, ok := g.connectionCall(ctx, c, "/connect")
	if !ok {
		return
	}
	server := strings.TrimSpace(c.Args)
	if server == "" {
		c.Reply("Usage: /connect NAME (the name of the service, as I gave it to you)")
		return
	}
	out, err := g.Connections.Connect(ctx, g.memoryAgent(ctx, c), server, from)
	if err != nil {
		c.Reply("Couldn't start the sign-in: " + err.Error())
		return
	}
	c.Reply(out)
}

func (g *Gateway) cmdDisconnect(ctx context.Context, c *Call) {
	from, ok := g.connectionCall(ctx, c, "/disconnect")
	if !ok {
		return
	}
	server := strings.TrimSpace(c.Args)
	if server == "" {
		c.Reply("Usage: /disconnect NAME (/connections lists them)")
		return
	}
	out, err := g.Connections.Disconnect(ctx, g.memoryAgent(ctx, c), server, from)
	if err != nil {
		c.Reply("Couldn't disconnect: " + err.Error())
		return
	}
	c.Reply(out)
}

func (g *Gateway) cmdConnections(ctx context.Context, c *Call) {
	from, ok := g.connectionCall(ctx, c, "/connections")
	if !ok {
		return
	}
	out, err := g.Connections.Connections(ctx, g.memoryAgent(ctx, c), from)
	if err != nil {
		c.Reply("Couldn't list your connections: " + err.Error())
		return
	}
	c.Reply(out)
}
