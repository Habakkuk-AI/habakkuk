package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// A person who is not the owner signs in to an MCP server (accounts:
// person) through Habakkuk's public HTTP surface: the authorization server
// redirects their browser to <public_url>/oauth/callback. The sign-in is
// started in one step (StartMCPWeb, which returns the link) and finished
// in another (FinishMCPWeb, from the callback), so what the second step
// needs is a value the caller keeps between them. Where there is no public
// URL, StartMCPDevice runs the device flow instead.

// OAuthClient is a client registered with an authorization server.
type OAuthClient struct {
	ID     string `json:"id"`
	Secret string `json:"secret,omitempty"`
	Auth   string `json:"auth"` // none | post | basic
}

func (c OAuthClient) internal() oauthClient {
	return oauthClient{id: c.ID, secret: c.Secret, auth: c.Auth}
}

func exported(c oauthClient) OAuthClient {
	return OAuthClient{ID: c.id, Secret: c.secret, Auth: c.auth}
}

// MCPWebLogin is a sign-in to a remote MCP server for someone else.
type MCPWebLogin struct {
	URL          string   // the MCP endpoint
	ClientID     string   // a pre-registered client; empty uses Client or registers one
	ClientSecret string   // that client's secret, if any
	Scopes       []string // scopes to request; empty takes what the server asks for
	Redirect     string   // the public callback, <public_url>/oauth/callback (web flow only)
	State        string   // the state the callback must carry back (web flow only)
	// Client is a client registered earlier for this server and redirect;
	// nil registers a new one, which comes back in the result to keep.
	Client *OAuthClient
}

// MCPWebStart is a web sign-in waiting for its redirect. Keep it, private,
// until the callback: it holds the PKCE verifier.
type MCPWebStart struct {
	AuthURL     string      `json:"-"`
	Verifier    string      `json:"verifier"`
	Redirect    string      `json:"redirect"`
	Client      OAuthClient `json:"client"`
	Registered  bool        `json:"-"` // Client was registered by this start
	Resource    string      `json:"resource"`
	TokenURL    string      `json:"token_url"`
	Issuer      string      `json:"issuer"`
	IssRequired bool        `json:"iss_required,omitempty"`
	Scope       string      `json:"scope,omitempty"`
	RevokeURL   string      `json:"revoke_url,omitempty"`
}

// ErrNoRegistration means the authorization server neither takes dynamic
// registration nor has a client_id configured for it.
var ErrNoRegistration = errors.New("the authorization server does not offer dynamic client registration")

// webClient is the client for a web or device sign-in: the configured one,
// the one registered before, or a new registration.
func (s *Store) webClient(ctx context.Context, l MCPWebLogin, meta *mcpServerMeta, redirect string, grants []string) (oauthClient, bool, error) {
	if l.ClientID != "" {
		c := oauthClient{id: l.ClientID, secret: l.ClientSecret, auth: "none"}
		if c.secret != "" {
			c.auth = "basic"
			if slices.Contains(meta.asm.TokenEndpointAuthMethodsSupported, "client_secret_post") {
				c.auth = "post"
			}
		}
		return c, false, nil
	}
	if l.Client != nil && l.Client.ID != "" {
		return l.Client.internal(), false, nil
	}
	if meta.asm.RegistrationEndpoint == "" {
		return oauthClient{}, false, fmt.Errorf("%w (%s): register an OAuth client with redirect URI %s and set client_id (and client_secret_env) on the server",
			ErrNoRegistration, meta.asm.Issuer, redirect)
	}
	c, err := s.registerClient(ctx, meta, redirect, grants, "web")
	return c, err == nil, err
}

func scopesFor(l MCPWebLogin, meta *mcpServerMeta) []string {
	scopes := l.Scopes
	if len(scopes) == 0 {
		scopes = meta.scopes
	}
	if !slices.Contains(scopes, "offline_access") && slices.Contains(meta.asm.ScopesSupported, "offline_access") {
		scopes = append(slices.Clone(scopes), "offline_access")
	}
	return scopes
}

// StartMCPWeb discovers the server's authorization server, registers a
// client for the redirect when needed and builds the sign-in link.
func (s *Store) StartMCPWeb(ctx context.Context, l MCPWebLogin) (*MCPWebStart, error) {
	if l.Redirect == "" || l.State == "" {
		return nil, errors.New("a web sign-in needs a redirect URL and a state")
	}
	meta, err := s.discoverMCP(ctx, l.URL)
	if err != nil {
		return nil, err
	}
	scopes := scopesFor(l, meta)
	cl, registered, err := s.webClient(ctx, l, meta, l.Redirect, []string{"authorization_code", "refresh_token"})
	if err != nil {
		return nil, err
	}
	verifier := randomURLSafe(32)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"response_type": {"code"}, "client_id": {cl.id}, "redirect_uri": {l.Redirect},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		"state": {l.State}, "resource": {meta.resource},
	}
	if len(scopes) > 0 {
		q.Set("scope", strings.Join(scopes, " "))
	}
	authURL := meta.asm.AuthorizationEndpoint
	if strings.Contains(authURL, "?") {
		authURL += "&" + q.Encode()
	} else {
		authURL += "?" + q.Encode()
	}
	return &MCPWebStart{
		AuthURL: authURL, Verifier: verifier, Redirect: l.Redirect, Client: exported(cl), Registered: registered,
		Resource: meta.resource, TokenURL: meta.asm.TokenEndpoint, Issuer: meta.asm.Issuer,
		IssRequired: meta.asm.AuthorizationResponseIssParameterSupported, Scope: strings.Join(scopes, " "),
		RevokeURL: meta.asm.RevocationEndpoint,
	}, nil
}

// FinishMCPWeb checks the callback's query (whose state the caller already
// matched) and trades the code for tokens. The entry is not stored.
func (s *Store) FinishMCPWeb(ctx context.Context, w *MCPWebStart, query url.Values) (Entry, error) {
	code, err := redirectCode(query, w.Issuer, w.IssRequired)
	if err != nil {
		return Entry{}, err
	}
	cl := w.Client.internal()
	tok, err := s.tokenRequest(ctx, w.TokenURL, cl, url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {w.Redirect},
		"code_verifier": {w.Verifier}, "resource": {w.Resource},
	})
	if err != nil {
		return Entry{}, err
	}
	e := Entry{Kind: MCP, TokenURL: w.TokenURL, ClientID: cl.id, ClientSecret: cl.secret, TokenAuth: cl.auth,
		Resource: w.Resource, Scope: w.Scope, Issuer: w.Issuer, RevokeURL: w.RevokeURL}
	return s.applyToken(e, tok), nil
}

// MCPDeviceStart is a device sign-in waiting for the person to enter the
// code. Poll waits for them.
type MCPDeviceStart struct {
	URL    string // the page to open; it already holds the code when the server offers that
	Code   string
	Client OAuthClient
	// Registered: Client was registered by this start.
	Registered bool

	s    *Store
	dc   deviceCode
	meta *mcpServerMeta
	cl   oauthClient
}

// StartMCPDevice starts the device flow (RFC 8628) for someone else. It
// returns ErrNoBrowserFlow when the authorization server does not offer it.
func (s *Store) StartMCPDevice(ctx context.Context, l MCPWebLogin) (*MCPDeviceStart, error) {
	meta, err := s.discoverMCP(ctx, l.URL)
	if err != nil {
		return nil, err
	}
	if meta.device == "" {
		return nil, fmt.Errorf("%w (%s)", ErrNoBrowserFlow, meta.asm.Issuer)
	}
	scopes := scopesFor(l, meta)
	cl, registered, err := s.webClient(ctx, l, meta, "http://127.0.0.1/callback",
		[]string{"authorization_code", "refresh_token", deviceGrant})
	if err != nil {
		return nil, err
	}
	dc, err := s.deviceStart(ctx, meta, cl, scopes)
	if err != nil {
		return nil, err
	}
	d := &MCPDeviceStart{URL: dc.Verification, Code: dc.UserCode, Client: exported(cl), Registered: registered,
		s: s, dc: dc, meta: meta, cl: cl}
	if dc.VerificationFull != "" {
		d.URL = dc.VerificationFull
	}
	d.meta.scopes = scopes
	return d, nil
}

// Poll waits until the person signs in, the code expires or ctx ends. The
// entry is not stored.
func (d *MCPDeviceStart) Poll(ctx context.Context) (Entry, error) {
	tok, err := d.s.devicePoll(ctx, d.meta.asm.TokenEndpoint, d.meta.resource, d.cl, d.dc)
	if err != nil {
		return Entry{}, err
	}
	e := Entry{Kind: MCP, TokenURL: d.meta.asm.TokenEndpoint, ClientID: d.cl.id, ClientSecret: d.cl.secret,
		TokenAuth: d.cl.auth, Resource: d.meta.resource, Scope: strings.Join(d.meta.scopes, " "), Issuer: d.meta.asm.Issuer,
		RevokeURL: d.meta.asm.RevocationEndpoint}
	return d.s.applyToken(e, tok), nil
}

// ErrNoRevocation means the authorization server publishes no revocation
// endpoint, so a token can only be forgotten, not revoked.
var ErrNoRevocation = errors.New("the authorization server offers no token revocation")

// RevokeMCP asks the authorization server to revoke a login's tokens (RFC
// 7009): the refresh token, which revokes the grant on most servers, then
// the access token.
func (s *Store) RevokeMCP(ctx context.Context, e Entry) error {
	if e.RevokeURL == "" {
		return ErrNoRevocation
	}
	cl := oauthClient{id: e.ClientID, secret: e.ClientSecret, auth: e.TokenAuth}
	var errs []error
	for _, t := range []struct{ token, hint string }{{e.RefreshToken, "refresh_token"}, {e.AccessToken, "access_token"}} {
		if t.token == "" {
			continue
		}
		resp, err := s.postClientForm(ctx, e.RevokeURL, url.Values{"token": {t.token}, "token_type_hint": {t.hint}}, cl)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			// The body is not shown: a server may echo the request.
			errs = append(errs, fmt.Errorf("revoking the %s: HTTP %d", strings.ReplaceAll(t.hint, "_", " "), resp.StatusCode))
		}
	}
	return errors.Join(errs...)
}
