package auth

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/core/store"
)

// PeopleFile is the name of the file, in $HABAKKUK_HOME, that keeps the
// logins people made to MCP servers with accounts: person. It is kept
// apart from auth.json, which holds the owner's own logins, and like it
// is written with mode 0600 and refreshed under a file lock.
const PeopleFile = "mcp-people.json"

// PersonLogin is one person's sign-in to one MCP server for one agent.
type PersonLogin struct {
	Entry
	Name        string    `json:"name,omitempty"`     // their display name when they connected
	Platform    string    `json:"platform,omitempty"` // where they connected from (telegram, slack)
	ConnectedAt time.Time `json:"connected_at"`
	LastUsed    time.Time `json:"last_used,omitzero"`
}

// Pending is a sign-in that has been started and not finished: its data
// (the caller's) and when it stops being accepted.
type Pending struct {
	Data    json.RawMessage `json:"data"`
	Expires time.Time       `json:"expires"`
}

type peopleFile struct {
	Version int `json:"version"`
	// StateKey signs the state of sign-ins (connect package).
	StateKey []byte `json:"state_key,omitempty"`
	// Logins by agent, then server, then person key.
	Logins map[string]map[string]map[string]PersonLogin `json:"logins"`
	// Clients registered for people's sign-ins, by ClientKey.
	Clients map[string]OAuthClient `json:"clients,omitempty"`
	// Pending sign-ins by an id the caller derives from their state.
	Pending map[string]Pending `json:"pending,omitempty"`
}

// PeopleStore keeps people's logins (PeopleFile). Its tokens are refreshed
// like the owner's, through Auth.
type PeopleStore struct {
	Path string
	Auth *Store // HTTP client, clock and refresh

	mu sync.Mutex
}

// NewPeopleStore returns the store at $HABAKKUK_HOME/mcp-people.json.
func NewPeopleStore(home string, a *Store) *PeopleStore {
	return &PeopleStore{Path: filepath.Join(home, PeopleFile), Auth: a}
}

func (p *PeopleStore) now() time.Time { return p.Auth.now() }

func (p *PeopleStore) read() (peopleFile, error) {
	f := peopleFile{Version: 1}
	data, err := os.ReadFile(p.Path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return f, err
	}
	if err == nil {
		if err := json.Unmarshal(data, &f); err != nil {
			return f, fmt.Errorf("%s: %w", p.Path, err)
		}
	}
	if f.Logins == nil {
		f.Logins = map[string]map[string]map[string]PersonLogin{}
	}
	if f.Clients == nil {
		f.Clients = map[string]OAuthClient{}
	}
	if f.Pending == nil {
		f.Pending = map[string]Pending{}
	}
	return f, nil
}

// update runs fn under the process mutex and the file lock and writes the
// result, dropping expired sign-ins on the way.
func (p *PeopleStore) update(ctx context.Context, fn func(f *peopleFile) error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	unlock, err := lockFile(ctx, p.Path+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	f, err := p.read()
	if err != nil {
		return err
	}
	if err := fn(&f); err != nil {
		return err
	}
	now := p.now()
	for id, pd := range f.Pending {
		if !now.Before(pd.Expires) {
			delete(f.Pending, id)
		}
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p.Path), 0o700); err != nil {
		return err
	}
	return store.WriteFileAtomic(p.Path, append(data, '\n'), 0o600)
}

func (f *peopleFile) get(agent, server, key string) (PersonLogin, bool) {
	l, ok := f.Logins[agent][server][key]
	return l, ok
}

func (f *peopleFile) put(agent, server, key string, l PersonLogin) {
	if f.Logins[agent] == nil {
		f.Logins[agent] = map[string]map[string]PersonLogin{}
	}
	if f.Logins[agent][server] == nil {
		f.Logins[agent][server] = map[string]PersonLogin{}
	}
	f.Logins[agent][server][key] = l
}

func (f *peopleFile) remove(agent, server, key string) {
	delete(f.Logins[agent][server], key)
	if len(f.Logins[agent][server]) == 0 {
		delete(f.Logins[agent], server)
	}
	if len(f.Logins[agent]) == 0 {
		delete(f.Logins, agent)
	}
}

// touchEvery is how stale LastUsed may get before a call writes it again,
// so a busy server does not rewrite the file on every call.
const touchEvery = 10 * time.Minute

// Token returns a valid access token for a person's login, refreshing it
// first when needed. It returns an error wrapping ErrNotLoggedIn when they
// have not connected, and ErrLoginExpired when the server refused the
// refresh; either way only a new sign-in helps.
func (p *PeopleStore) Token(ctx context.Context, agent, server, key string) (string, error) {
	f, err := p.read()
	if err != nil {
		return "", err
	}
	l, ok := f.get(agent, server, key)
	if !ok {
		return "", fmt.Errorf("%s: %w", server, ErrNotLoggedIn)
	}
	now := p.now()
	if p.Auth.fresh(l.Entry) && now.Sub(l.LastUsed) < touchEvery {
		return l.AccessToken, nil
	}
	var tok string
	err = p.update(ctx, func(f *peopleFile) error {
		cur, ok := f.get(agent, server, key)
		if !ok {
			return fmt.Errorf("%s: %w", server, ErrNotLoggedIn)
		}
		if !p.Auth.fresh(cur.Entry) {
			next, err := p.Auth.refreshMCP(ctx, cur.Entry)
			if err != nil {
				return err
			}
			next.UpdatedAt = now
			cur.Entry = next
		}
		cur.LastUsed = now
		f.put(agent, server, key, cur)
		tok = cur.AccessToken
		return nil
	})
	return tok, err
}

// Invalidate marks a person's access token as used up when it is still the
// one given, so the next Token refreshes it.
func (p *PeopleStore) Invalidate(ctx context.Context, agent, server, key, token string) error {
	return p.update(ctx, func(f *peopleFile) error {
		cur, ok := f.get(agent, server, key)
		if !ok || cur.AccessToken != token {
			return nil
		}
		cur.ExpiresAt = p.now().Add(-time.Minute)
		f.put(agent, server, key, cur)
		return nil
	})
}

// Put stores a person's login, replacing any they had.
func (p *PeopleStore) Put(ctx context.Context, agent, server, key string, l PersonLogin) error {
	now := p.now()
	l.UpdatedAt = now
	if l.ConnectedAt.IsZero() {
		l.ConnectedAt = now
	}
	return p.update(ctx, func(f *peopleFile) error {
		f.put(agent, server, key, l)
		return nil
	})
}

// Delete forgets a person's login and returns it, so its tokens can be
// revoked.
func (p *PeopleStore) Delete(ctx context.Context, agent, server, key string) (PersonLogin, bool, error) {
	var old PersonLogin
	var found bool
	err := p.update(ctx, func(f *peopleFile) error {
		old, found = f.get(agent, server, key)
		f.remove(agent, server, key)
		return nil
	})
	return old, found, err
}

// Logins returns the logins to one server, by person key.
func (p *PeopleStore) Logins(agent, server string) (map[string]PersonLogin, error) {
	f, err := p.read()
	if err != nil {
		return nil, err
	}
	return maps.Clone(f.Logins[agent][server]), nil
}

// Servers returns the servers a person has connected for an agent, by
// server name.
func (p *PeopleStore) Servers(agent, key string) (map[string]PersonLogin, error) {
	f, err := p.read()
	if err != nil {
		return nil, err
	}
	out := map[string]PersonLogin{}
	for server, byKey := range f.Logins[agent] {
		if l, ok := byKey[key]; ok {
			out[server] = l
		}
	}
	return out, nil
}

// Agents lists the agents with any login, sorted.
func (p *PeopleStore) Agents() ([]string, error) {
	f, err := p.read()
	if err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(f.Logins)), nil
}

// ClientKey names a registered client: one per server, MCP endpoint and
// redirect.
func ClientKey(server, endpoint, redirect string) string {
	return server + "\n" + endpoint + "\n" + redirect
}

// Client returns a client registered earlier, or nil.
func (p *PeopleStore) Client(key string) (*OAuthClient, error) {
	f, err := p.read()
	if err != nil {
		return nil, err
	}
	c, ok := f.Clients[key]
	if !ok {
		return nil, nil
	}
	return &c, nil
}

// PutClient keeps a registered client for the next sign-in.
func (p *PeopleStore) PutClient(ctx context.Context, key string, c OAuthClient) error {
	return p.update(ctx, func(f *peopleFile) error {
		f.Clients[key] = c
		return nil
	})
}

// StateKey returns the key that signs sign-in states, made on first use.
func (p *PeopleStore) StateKey(ctx context.Context) ([]byte, error) {
	f, err := p.read()
	if err != nil {
		return nil, err
	}
	if len(f.StateKey) == 32 {
		return f.StateKey, nil
	}
	var key []byte
	err = p.update(ctx, func(f *peopleFile) error {
		if len(f.StateKey) != 32 {
			f.StateKey = make([]byte, 32)
			if _, err := rand.Read(f.StateKey); err != nil {
				return err
			}
		}
		key = f.StateKey
		return nil
	})
	return key, err
}

// PutPending keeps a started sign-in until it expires.
func (p *PeopleStore) PutPending(ctx context.Context, id string, pd Pending) error {
	return p.update(ctx, func(f *peopleFile) error {
		f.Pending[id] = pd
		return nil
	})
}

// TakePending removes a started sign-in and returns it, so it can be used
// once. An expired one is removed and not returned.
func (p *PeopleStore) TakePending(ctx context.Context, id string) (Pending, bool, error) {
	var pd Pending
	var ok bool
	err := p.update(ctx, func(f *peopleFile) error {
		pd, ok = f.Pending[id]
		delete(f.Pending, id)
		if ok && !p.now().Before(pd.Expires) {
			ok = false
		}
		return nil
	})
	return pd, ok, err
}
