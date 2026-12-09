// Package connect runs people's own sign-ins to MCP servers with accounts:
// person. A sign-in starts with Begin, which returns the link to send the
// person, and ends at the callback on the HTTP surface
// (<public_url>/oauth/callback), which stores their tokens apart from the
// owner's. With no public URL, the device flow is used when the server
// offers it.
//
// The OAuth state binds the sign-in to one agent, server and person: it is
// signed with a key kept in mcp-people.json, carries its expiry, and names
// a pending record that the callback removes before it does anything else,
// so a state works once, before it expires, and only for the person it was
// made for. The PKCE verifier stays in that record, never in the link.
package connect

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/agent/people"
	"github.com/habakkuk-ai/habakkuk/internal/config"
	"github.com/habakkuk-ai/habakkuk/internal/llm/auth"
	"github.com/habakkuk-ai/habakkuk/internal/protocols/mcp"
)

// CallbackPath is where the authorization server sends the person's
// browser back, on the HTTP surface.
const CallbackPath = "/oauth/callback"

// DefaultTTL is how long a sign-in link works.
const DefaultTTL = 10 * time.Minute

// CallbackURL is the redirect URL for a public base URL.
func CallbackURL(publicURL string) string {
	return strings.TrimRight(publicURL, "/") + CallbackPath
}

// ErrNoCallback means a person cannot sign in from here: there is no
// public URL for the callback and the server offers no device flow.
var ErrNoCallback = errors.New("people cannot sign in here yet: the owner has to set http.public_url so the sign-in can come back to this server")

// ErrBadState is the error of a callback whose state is not one this
// service made for an unexpired, unused sign-in.
var ErrBadState = errors.New("this sign-in link is not valid: it may have been used already or expired; send /connect again for a new one")

// Request is one person's sign-in to one server for one agent.
type Request struct {
	Agent    string `json:"agent"`
	Server   string `json:"server"`
	Key      string `json:"key"`
	Name     string `json:"name,omitempty"`
	Platform string `json:"platform,omitempty"`
	// Notify is where to tell them they are connected: the one-to-one
	// chat the link went to, in the caller's encoding.
	Notify json.RawMessage `json:"notify,omitempty"`
	// Session and Origin are the chat session whose request needed the
	// connection and that turn's origin, for a follow-up turn once they
	// are connected; empty when the person asked with /connect.
	Session string          `json:"session,omitempty"`
	Origin  json.RawMessage `json:"origin,omitempty"`
}

// Link is how the person signs in.
type Link struct {
	URL  string // the page to open
	Code string // the code to enter there (device flow); "" for the web flow
	TTL  time.Duration
}

// Service runs sign-ins. Set the fields, then use it from any goroutine.
type Service struct {
	Store   *auth.PeopleStore
	Servers map[string]*config.MCPServer
	// PublicURL is http.public_url; "" means no web callback, so the
	// device flow is used.
	PublicURL string
	Secret    func(string) string
	// Done runs after a sign-in finished and the login is stored.
	Done func(ctx context.Context, r Request)
	// Failed runs when a device sign-in running in the background fails.
	Failed func(ctx context.Context, r Request, err error)
	TTL    time.Duration
	Log    *slog.Logger

	once   sync.Once
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func (s *Service) init() {
	s.once.Do(func() {
		s.ctx, s.cancel = context.WithCancel(context.Background())
		if s.Log == nil {
			s.Log = slog.New(slog.DiscardHandler)
		}
	})
}

// Close stops device sign-ins still waiting.
func (s *Service) Close() {
	s.init()
	s.cancel()
	s.wg.Wait()
}

func (s *Service) ttl() time.Duration {
	if s.TTL > 0 {
		return s.TTL
	}
	return DefaultTTL
}

func (s *Service) now() time.Time {
	if s.Store != nil && s.Store.Auth != nil && s.Store.Auth.Now != nil {
		return s.Store.Auth.Now()
	}
	return time.Now()
}

func (s *Service) secret(name string) string {
	if s.Secret == nil || name == "" {
		return ""
	}
	return s.Secret(name)
}

// server checks that a person may sign in to the server at all.
func (s *Service) server(name string) (*config.MCPServer, error) {
	srv := s.Servers[name]
	if srv == nil {
		return nil, fmt.Errorf("there is no MCP server called %s", name)
	}
	if !srv.PerPerson() {
		return nil, fmt.Errorf("%s uses one account for everyone, not each person's own", name)
	}
	return srv, nil
}

// Uses reports whether any server takes people's own accounts.
func Uses(servers map[string]*config.MCPServer) bool {
	for _, srv := range servers {
		if srv.PerPerson() {
			return true
		}
	}
	return false
}

// pending is what the callback needs, kept in mcp-people.json until then.
type pending struct {
	Request Request           `json:"request"`
	Start   *auth.MCPWebStart `json:"start"`
	Payload statePayload      `json:"payload"`
}

// statePayload is what a state says, signed.
type statePayload struct {
	Agent   string `json:"a"`
	Server  string `json:"s"`
	Key     string `json:"k"`
	Expires int64  `json:"e"`
	Nonce   string `json:"n"`
}

func (p statePayload) id() string {
	sum := sha256.Sum256([]byte(p.Nonce))
	return hex.EncodeToString(sum[:])
}

func sign(key, payload []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("habakkuk mcp sign-in state v1\x00"))
	m.Write(payload)
	return m.Sum(nil)
}

// makeState signs a payload into the state string.
func makeState(key []byte, p statePayload) (string, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	return enc.EncodeToString(raw) + "." + enc.EncodeToString(sign(key, raw)), nil
}

// readState checks a state's signature and expiry.
func readState(key []byte, state string, now time.Time) (statePayload, error) {
	enc := base64.RawURLEncoding
	body, mac, ok := strings.Cut(state, ".")
	if !ok {
		return statePayload{}, ErrBadState
	}
	raw, err1 := enc.DecodeString(body)
	got, err2 := enc.DecodeString(mac)
	if err1 != nil || err2 != nil || !hmac.Equal(got, sign(key, raw)) {
		return statePayload{}, ErrBadState
	}
	var p statePayload
	if json.Unmarshal(raw, &p) != nil || p.Nonce == "" || p.Key == "" {
		return statePayload{}, ErrBadState
	}
	if !now.Before(time.Unix(p.Expires, 0)) {
		return statePayload{}, ErrBadState
	}
	return p, nil
}

func (s *Service) login(srv *config.MCPServer) auth.MCPWebLogin {
	return auth.MCPWebLogin{
		URL: mcp.Expand(srv.URL, s.secret), ClientID: srv.ClientID, ClientSecret: s.secret(srv.ClientSecretEnv), Scopes: srv.Scopes,
	}
}

// Begin starts a sign-in and returns the link for the person. Send it to
// them only, in a one-to-one chat.
func (s *Service) Begin(ctx context.Context, r Request) (Link, error) {
	s.init()
	srv, err := s.server(r.Server)
	if err != nil {
		return Link{}, err
	}
	if !people.ValidKey(r.Key) {
		return Link{}, errors.New("only people other than the owner sign in this way; the owner signs in with hk mcp login")
	}
	if srv.ClientSecretEnv != "" && s.secret(srv.ClientSecretEnv) == "" {
		return Link{}, fmt.Errorf("%s is not set, so nobody can sign in to %s yet", srv.ClientSecretEnv, r.Server)
	}
	l := s.login(srv)
	if s.PublicURL == "" {
		return s.beginDevice(ctx, r, srv, l)
	}
	key, err := s.Store.StateKey(ctx)
	if err != nil {
		return Link{}, err
	}
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return Link{}, err
	}
	p := statePayload{Agent: r.Agent, Server: r.Server, Key: r.Key, Expires: s.now().Add(s.ttl()).Unix(),
		Nonce: base64.RawURLEncoding.EncodeToString(nonce)}
	if l.State, err = makeState(key, p); err != nil {
		return Link{}, err
	}
	l.Redirect = CallbackURL(s.PublicURL)
	clientKey := auth.ClientKey(r.Server, l.URL, l.Redirect)
	if l.ClientID == "" {
		if l.Client, err = s.Store.Client(clientKey); err != nil {
			return Link{}, err
		}
	}
	start, err := s.Store.Auth.StartMCPWeb(ctx, l)
	if err != nil {
		return Link{}, err
	}
	if start.Registered {
		if err := s.Store.PutClient(ctx, clientKey, start.Client); err != nil {
			return Link{}, err
		}
	}
	data, err := json.Marshal(pending{Request: r, Start: start, Payload: p})
	if err != nil {
		return Link{}, err
	}
	if err := s.Store.PutPending(ctx, p.id(), auth.Pending{Data: data, Expires: time.Unix(p.Expires, 0)}); err != nil {
		return Link{}, err
	}
	return Link{URL: start.AuthURL, TTL: s.ttl()}, nil
}

// beginDevice starts the device flow and waits for it in the background.
func (s *Service) beginDevice(ctx context.Context, r Request, srv *config.MCPServer, l auth.MCPWebLogin) (Link, error) {
	clientKey := auth.ClientKey(r.Server, l.URL, "device")
	if l.ClientID == "" {
		var err error
		if l.Client, err = s.Store.Client(clientKey); err != nil {
			return Link{}, err
		}
	}
	d, err := s.Store.Auth.StartMCPDevice(ctx, l)
	if errors.Is(err, auth.ErrNoBrowserFlow) {
		return Link{}, ErrNoCallback
	}
	if err != nil {
		return Link{}, err
	}
	if d.Registered {
		if err := s.Store.PutClient(ctx, clientKey, d.Client); err != nil {
			return Link{}, err
		}
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		e, err := d.Poll(s.ctx)
		if err == nil {
			err = s.store(s.ctx, r, e)
		}
		if err != nil {
			if s.ctx.Err() == nil {
				s.Log.Warn("mcp sign-in failed", "server", r.Server, "agent", r.Agent, "err", err)
				if s.Failed != nil {
					s.Failed(s.ctx, r, err)
				}
			}
			return
		}
		if s.Done != nil {
			s.Done(s.ctx, r)
		}
	}()
	return Link{URL: d.URL, Code: d.Code}, nil
}

func (s *Service) store(ctx context.Context, r Request, e auth.Entry) error {
	return s.Store.Put(ctx, r.Agent, r.Server, r.Key, auth.PersonLogin{Entry: e, Name: r.Name, Platform: r.Platform})
}

// Callback finishes a web sign-in from the redirect's query: it checks the
// state, uses it up, trades the code for tokens and stores them for the
// person the state was made for. It returns that sign-in's request.
func (s *Service) Callback(ctx context.Context, q url.Values) (Request, error) {
	s.init()
	if s.Store == nil {
		return Request{}, ErrBadState
	}
	key, err := s.Store.StateKey(ctx)
	if err != nil {
		return Request{}, err
	}
	p, err := readState(key, q.Get("state"), s.now())
	if err != nil {
		return Request{}, err
	}
	pd, ok, err := s.Store.TakePending(ctx, p.id())
	if err != nil {
		return Request{}, err
	}
	if !ok {
		return Request{}, ErrBadState
	}
	var rec pending
	if err := json.Unmarshal(pd.Data, &rec); err != nil || rec.Start == nil {
		return Request{}, ErrBadState
	}
	r := rec.Request
	if rec.Payload != p || r.Agent != p.Agent || r.Server != p.Server || r.Key != p.Key {
		return Request{}, ErrBadState // the state was made for another sign-in
	}
	if _, err := s.server(r.Server); err != nil {
		return Request{}, err
	}
	e, err := s.Store.Auth.FinishMCPWeb(ctx, rec.Start, q)
	if err != nil {
		return Request{}, err
	}
	if err := s.store(ctx, r, e); err != nil {
		return Request{}, err
	}
	if s.Done != nil {
		s.Done(context.WithoutCancel(ctx), r)
	}
	return r, nil
}

// Handler serves the callback. The page says whether the sign-in worked
// and holds nothing else: no link, no token, no referrer.
func (s *Service) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "default-src 'none'")
		h.Set("Content-Type", "text/html; charset=utf-8")
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		req, err := s.Callback(r.Context(), r.URL.Query())
		msg := fmt.Sprintf("You're connected to %s. You can close this tab and go back to the chat.", req.Server)
		if err != nil {
			s.Log.Info("mcp sign-in callback refused", "err", err)
			w.WriteHeader(http.StatusBadRequest)
			msg = "Sign-in failed: " + err.Error()
		}
		fmt.Fprintf(w, "<!doctype html><meta charset=utf-8><title>Habakkuk</title><p>%s</p>", html.EscapeString(msg))
	})
}

// Disconnect forgets a person's login and asks the server to revoke it.
// found is false when they had none. revokeErr says why revocation did not
// happen (auth.ErrNoRevocation when the server offers none); the login is
// forgotten either way.
func (s *Service) Disconnect(ctx context.Context, agent, server, key string) (found bool, revokeErr error, err error) {
	old, found, err := s.Store.Delete(ctx, agent, server, key)
	if err != nil || !found {
		return found, nil, err
	}
	return true, s.Store.Auth.RevokeMCP(ctx, old.Entry), nil
}
