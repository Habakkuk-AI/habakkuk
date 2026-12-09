// Package oauthtest is a fake OAuth authorization server and a protected
// MCP server for tests of people's own accounts. Every access token
// belongs to a subject (the person who signed in); the MCP server's
// whoami tool answers with the subject of the token its session was
// opened with, so a test can tell whose account a call used.
package oauthtest

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Server is the authorization server and the MCP server.
type Server struct {
	AS  *httptest.Server
	MCP *httptest.Server
	// NoDevice leaves the device flow out of the metadata.
	NoDevice bool

	mu       sync.Mutex
	n        int
	codes    map[string]code
	access   map[string]string // access token -> subject
	refresh  map[string]string // refresh token -> subject
	revoked  []string
	device   map[string]string // device code -> subject once signed in
	Grants   []string
	Redirect []string // redirect URIs clients registered
}

type code struct{ challenge, subject, redirect string }

// New starts both servers.
func New(t *testing.T) *Server {
	s := &Server{codes: map[string]code{}, access: map[string]string{}, refresh: map[string]string{}, device: map[string]string{}}
	as := http.NewServeMux()
	as.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		meta := map[string]any{
			"issuer": s.AS.URL, "authorization_endpoint": s.AS.URL + "/authorize", "token_endpoint": s.AS.URL + "/token",
			"registration_endpoint": s.AS.URL + "/register", "revocation_endpoint": s.AS.URL + "/revoke",
			"response_types_supported": []string{"code"}, "code_challenge_methods_supported": []string{"S256"},
			"scopes_supported": []string{"mcp:tools", "offline_access"},
		}
		if !s.NoDevice {
			meta["device_authorization_endpoint"] = s.AS.URL + "/device"
		}
		writeJSON(w, meta)
	})
	as.HandleFunc("POST /register", func(w http.ResponseWriter, r *http.Request) {
		var meta struct {
			Redirects []string `json:"redirect_uris"`
		}
		_ = json.NewDecoder(r.Body).Decode(&meta)
		s.mu.Lock()
		s.n++
		id := fmt.Sprintf("client-%d", s.n)
		s.Redirect = append(s.Redirect, meta.Redirects...)
		s.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		writeJSON(w, map[string]any{"client_id": id, "redirect_uris": meta.Redirects, "token_endpoint_auth_method": "none"})
	})
	// /authorize signs in as ?user=NAME at once and redirects back.
	as.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("state") == "" || q.Get("resource") != s.MCPURL() {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		user := q.Get("user")
		if user == "" {
			user = "someone"
		}
		s.mu.Lock()
		s.n++
		c := fmt.Sprintf("code-%d", s.n)
		s.codes[c] = code{challenge: q.Get("code_challenge"), subject: user, redirect: q.Get("redirect_uri")}
		s.mu.Unlock()
		http.Redirect(w, r, q.Get("redirect_uri")+"?code="+c+"&state="+url.QueryEscape(q.Get("state"))+"&iss="+url.QueryEscape(s.AS.URL), http.StatusFound)
	})
	as.HandleFunc("POST /device", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.n++
		dc := fmt.Sprintf("dev-%d", s.n)
		s.device[dc] = ""
		s.mu.Unlock()
		writeJSON(w, map[string]any{"device_code": dc, "user_code": "WXYZ-" + dc,
			"verification_uri": s.AS.URL + "/activate", "expires_in": 600, "interval": 1})
	})
	as.HandleFunc("POST /revoke", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		s.mu.Lock()
		tok := r.Form.Get("token")
		s.revoked = append(s.revoked, tok)
		delete(s.access, tok)
		delete(s.refresh, tok)
		s.mu.Unlock()
	})
	as.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f := r.Form
		s.mu.Lock()
		defer s.mu.Unlock()
		s.Grants = append(s.Grants, f.Get("grant_type"))
		fail := func(c string) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": c})
		}
		var subject string
		switch f.Get("grant_type") {
		case "authorization_code":
			c, ok := s.codes[f.Get("code")]
			sum := sha256.Sum256([]byte(f.Get("code_verifier")))
			if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != c.challenge || f.Get("redirect_uri") != c.redirect {
				fail("invalid_grant")
				return
			}
			delete(s.codes, f.Get("code"))
			subject = c.subject
		case "refresh_token":
			sub, ok := s.refresh[f.Get("refresh_token")]
			if !ok {
				fail("invalid_grant")
				return
			}
			delete(s.refresh, f.Get("refresh_token"))
			subject = sub
		case "urn:ietf:params:oauth:grant-type:device_code":
			sub, ok := s.device[f.Get("device_code")]
			if !ok {
				fail("expired_token")
				return
			}
			if sub == "" {
				fail("authorization_pending")
				return
			}
			delete(s.device, f.Get("device_code"))
			subject = sub
		default:
			fail("unsupported_grant_type")
			return
		}
		at, rt := s.issueLocked(subject)
		writeJSON(w, map[string]any{"access_token": at, "token_type": "Bearer", "expires_in": 3600, "refresh_token": rt})
	})
	s.AS = httptest.NewServer(as)
	t.Cleanup(s.AS.Close)

	h := sdk.NewStreamableHTTPHandler(func(r *http.Request) *sdk.Server {
		tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		s.mu.Lock()
		subject := s.access[tok]
		s.mu.Unlock()
		return mcpServer(subject)
	}, nil)
	m := http.NewServeMux()
	m.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"resource": s.MCPURL(), "authorization_servers": []string{s.AS.URL}, "scopes_supported": []string{"mcp:tools"}})
	})
	m.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		s.mu.Lock()
		_, ok := s.access[tok]
		s.mu.Unlock()
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+s.MCP.URL+`/.well-known/oauth-protected-resource/mcp", scope="mcp:tools"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
	s.MCP = httptest.NewServer(m)
	t.Cleanup(s.MCP.Close)
	return s
}

func mcpServer(subject string) *sdk.Server {
	srv := sdk.NewServer(&sdk.Implementation{Name: "fake", Version: "1"}, nil)
	obj := map[string]any{"type": "object"}
	srv.AddTool(&sdk.Tool{Name: "whoami", Description: "who signed in", InputSchema: obj},
		func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "signed in as " + subject}}}, nil
		})
	return srv
}

// MCPURL is the protected MCP endpoint.
func (s *Server) MCPURL() string { return s.MCP.URL + "/mcp" }

func (s *Server) issueLocked(subject string) (string, string) {
	s.n++
	at, rt := fmt.Sprintf("at-%s-%d", subject, s.n), fmt.Sprintf("rt-%s-%d", subject, s.n)
	s.access[at], s.refresh[rt] = subject, subject
	return at, rt
}

// Issue gives subject a fresh access and refresh token, as if they had
// signed in.
func (s *Server) Issue(subject string) (access, refresh string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.issueLocked(subject)
}

// Expire makes the MCP server refuse every access token issued so far.
func (s *Server) Expire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.access)
}

// ForgetRefresh makes every refresh token issued so far invalid.
func (s *Server) ForgetRefresh() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.refresh)
}

// Revoked lists the tokens revoked at /revoke.
func (s *Server) Revoked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.revoked...)
}

// Approve signs subject in on every device code waiting.
func (s *Server) Approve(subject string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for dc := range s.device {
		s.device[dc] = subject
	}
}

// SignIn follows a sign-in link as subject's browser would, through the
// redirect to the callback, and returns the callback's status and page.
func SignIn(link, subject string) (int, string, error) {
	resp, err := http.Get(link + "&user=" + url.QueryEscape(subject))
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), err
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
