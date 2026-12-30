package whatsapp

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

// groupNameTTL is how long a group's title is trusted before it is looked
// up again; a rename also updates it at once (events.GroupInfo).
const groupNameTTL = time.Hour

// groupNames caches group titles, so a group message can tell the agent
// whose chat it is in. A lookup is a request to WhatsApp, which must not
// run inside the event handler that delivers messages: a title not cached
// yet is fetched in the background, and the messages that follow carry it.
type groupNames struct {
	mu      sync.Mutex
	names   map[string]groupName
	pending map[string]bool
}

type groupName struct {
	name string
	at   time.Time
}

func (g *groupNames) set(jid types.JID, name string) {
	if jid.IsEmpty() || name == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.names == nil {
		g.names = map[string]groupName{}
	}
	g.names[jid.ToNonAD().String()] = groupName{name: name, at: time.Now()}
}

// name returns the group's cached title, or "" while it is unknown, and
// starts a lookup when the title is missing or stale.
func (g *groupNames) name(ctx context.Context, cli *whatsmeow.Client, jid types.JID, log *slog.Logger) string {
	key := jid.String()
	g.mu.Lock()
	n, ok := g.names[key]
	stale := !ok || time.Since(n.at) > groupNameTTL
	fetch := stale && cli != nil && !g.pending[key]
	if fetch {
		if g.pending == nil {
			g.pending = map[string]bool{}
		}
		g.pending[key] = true
	}
	g.mu.Unlock()
	if fetch {
		go func() {
			defer func() { g.mu.Lock(); delete(g.pending, key); g.mu.Unlock() }()
			lctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			info, err := cli.GetGroupInfo(lctx, jid)
			if err != nil {
				if log != nil {
					log.Debug("whatsapp group title lookup failed", "group", key, "err", err)
				}
				return
			}
			g.set(jid, info.Name)
		}()
	}
	return n.name
}
