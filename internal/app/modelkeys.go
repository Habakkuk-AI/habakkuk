package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/channel/web"
	"github.com/habakkuk-ai/habakkuk/internal/config"
	"github.com/habakkuk-ai/habakkuk/internal/llm"
	"github.com/habakkuk-ai/habakkuk/internal/llm/auth"
	"github.com/habakkuk-ai/habakkuk/internal/llm/keystore"
)

// Connecting model providers from the dashboard (Settings → Models). Keys
// are tested before they are saved, kept encrypted by the keystore, and put
// to use at once by swapping the router's credentials; a provider the
// config does not name yet is added to config.yaml and used after a
// restart. The environment's keys stay behind the saved one as fallbacks.

// savedKeyName is the router's name for a key saved from the dashboard.
const savedKeyName = "saved key"

// knownProvider is a provider the Models page offers to connect even when
// config.yaml does not name it.
type knownProvider struct {
	name, title, keyURL, keyHint string
	signIn, signInLabel, note    string
}

var knownProviders = []knownProvider{
	{name: "anthropic", title: "Anthropic (Claude)", keyURL: "https://console.anthropic.com/settings/keys", keyHint: "sk-ant-",
		note: "Anthropic lets apps like this one use API keys only, so there is no sign-in."},
	{name: "openai", title: "OpenAI", keyURL: "https://platform.openai.com/api-keys", keyHint: "sk-",
		signIn: auth.ChatGPT, signInLabel: "Sign in with ChatGPT",
		note: "Signing in with ChatGPT uses your ChatGPT plan instead of an API key; it shows up as its own provider, chatgpt."},
	{name: "openrouter", title: "OpenRouter", keyURL: "https://openrouter.ai/settings/keys", keyHint: "sk-or-",
		signIn: "oauth", signInLabel: "Sign in with OpenRouter",
		note: "One key for hundreds of models from every major lab."},
}

var loginTitles = map[string]string{auth.ChatGPT: "ChatGPT plan", auth.Copilot: "GitHub Copilot plan"}

func known(name string) (knownProvider, bool) {
	for _, k := range knownProviders {
		if k.name == name {
			return k, true
		}
	}
	return knownProvider{}, false
}

// openKeys opens the saved provider keys. A master key that cannot be
// read turns saved keys off (with a warning) rather than stopping the app.
func (a *App) openKeys(ctx context.Context, home string) {
	master, err := keystore.MasterKey(home, a.Secret)
	if err == nil {
		a.Keys, err = keystore.Open(ctx, a.Control, master)
	}
	if err != nil {
		a.Log.Warn("saved model keys are off: the secret key could not be read", "err", err)
		a.Keys = nil
		return
	}
	for _, m := range a.Keys.List() {
		if m.Unreadable {
			a.Log.Warn("a saved model key cannot be opened with this secret key; connect it again in Settings → Models", "provider", m.Provider)
		}
	}
}

// keyCredentials are a key-based provider's credentials: the key saved
// from the dashboard first, then each variable in keys_env.
func (a *App) keyCredentials(name string, p *config.Provider) []llm.Credential {
	var creds []llm.Credential
	if k := a.Keys.Get(name); k != "" {
		creds = append(creds, llm.Credential{Name: savedKeyName, Key: k})
	}
	for _, env := range p.KeysEnv {
		creds = append(creds, llm.Credential{Name: env, Key: a.Secret(env)})
	}
	if p.KeyOptional() && !hasKey(creds) {
		// Local servers and the AWS credential chain need no key.
		creds = append(creds, llm.Credential{Name: "none",
			Token: func(context.Context) (string, error) { return "", nil }})
	}
	return creds
}

// modelAdmin is the dashboard's ModelAdmin.
type modelAdmin struct {
	a      *App
	client *http.Client

	mu     sync.Mutex
	oauth  map[string]oauthStart // state -> verifier
	logins map[string]*web.LoginState
}

type oauthStart struct {
	provider, verifier string
	at                 time.Time
}

func (a *App) newModelAdmin() *modelAdmin {
	return &modelAdmin{a: a, client: &http.Client{Timeout: 20 * time.Second},
		oauth: map[string]oauthStart{}, logins: map[string]*web.LoginState{}}
}

func userErr(format string, args ...any) error {
	return &web.ModelError{Msg: fmt.Sprintf(format, args...)}
}

// Providers lists the known providers first, then the rest cfg names.
func (m *modelAdmin) Providers(_ context.Context, cfg *config.Config) []web.ProviderStatus {
	if cfg == nil {
		cfg = m.a.Cfg
	}
	var out []web.ProviderStatus
	seen := map[string]bool{}
	for _, k := range knownProviders {
		out = append(out, m.status(cfg, k.name))
		seen[k.name] = true
	}
	for _, name := range slices.Sorted(mapsKeys(cfg.Providers)) {
		if !seen[name] {
			out = append(out, m.status(cfg, name))
		}
	}
	return out
}

func mapsKeys[V any](mp map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range mp {
			if !yield(k) {
				return
			}
		}
	}
}

// providerConfig is how cfg defines name, or how adding it by its preset
// would.
func providerConfig(cfg *config.Config, name string) (*config.Provider, bool) {
	if p, ok := cfg.Providers[name]; ok && p != nil {
		return p, true
	}
	pr, ok := config.Presets[name]
	if !ok || pr.Name != name {
		return nil, false
	}
	p := &config.Provider{Type: pr.Type, BaseURL: pr.BaseURL, Preset: name}
	if pr.KeyEnv != "" {
		p.KeysEnv = []string{pr.KeyEnv}
	}
	return p, false
}

func (m *modelAdmin) status(cfg *config.Config, name string) web.ProviderStatus {
	a := m.a
	st := web.ProviderStatus{Name: name, Title: name}
	k, isKnown := known(name)
	if isKnown {
		st.Known, st.Title, st.KeyURL, st.KeyHint = true, k.title, k.keyURL, k.keyHint
		st.SignIn, st.SignInLabel, st.Note = k.signIn, k.signInLabel, k.note
	}
	p, configured := providerConfig(cfg, name)
	st.Configured = configured
	if p == nil {
		return st
	}
	if p.Auth != "" {
		st.Title = loginTitles[p.Auth]
		if st.Title == "" {
			st.Title = name
		}
		st.SignIn, st.SignInLabel = p.Auth, "Sign in again"
		if logins, err := a.Auth.List(); err == nil {
			if e, ok := logins[p.Auth]; ok {
				st.Connected, st.Via = true, "login"
				st.Detail = "Signed in"
				if e.Email != "" {
					st.Detail += " as " + e.Email
				}
				return st
			}
		}
		st.Detail = "Not signed in"
		st.SignInLabel = "Sign in"
		return st
	}
	st.CanPaste = len(p.KeysEnv) > 0
	st.Env = p.KeysEnv
	for _, env := range p.KeysEnv {
		if a.Secret(env) != "" {
			st.EnvSet = true
			break
		}
	}
	if meta, ok := a.Keys.Meta(name); ok {
		st.Last4, st.Source, st.SavedAt = meta.Last4, meta.Source, meta.SavedAt
		if meta.Unreadable {
			st.Problem = "The saved key ending " + meta.Last4 + " can't be read with this server's secret key (HABAKKUK_SECRET_KEY or secret.key changed). Connect it again."
		} else {
			st.Connected, st.Via = true, "saved"
			st.Detail = "Saved key ending " + meta.Last4
			if meta.Source == keystore.SourceOAuth {
				st.Detail = "Signed in, key ending " + meta.Last4
			}
			return st
		}
	}
	switch {
	case st.EnvSet:
		st.Connected, st.Via = true, "env"
		for _, env := range p.KeysEnv {
			if a.Secret(env) != "" {
				st.Detail = "From " + env
				break
			}
		}
	case p.KeyOptional():
		st.Connected, st.Via, st.Detail = true, "keyless", "No key needed"
		if p.Type == config.TypeBedrock {
			st.Detail = "Uses your AWS credentials"
		}
	default:
		st.Detail = "Not connected"
	}
	return st
}

// SaveKey tests key, saves it and puts it to use.
func (m *modelAdmin) SaveKey(ctx context.Context, name, key string) (web.ProviderStatus, error) {
	return m.saveKey(ctx, name, key, keystore.SourcePasted)
}

func (m *modelAdmin) saveKey(ctx context.Context, name, key, source string) (web.ProviderStatus, error) {
	a := m.a
	if a.Keys == nil {
		return web.ProviderStatus{}, userErr("Saved keys are off on this server because its secret key could not be read; see the server log.")
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return web.ProviderStatus{}, userErr("Paste a key first.")
	}
	if strings.ContainsAny(key, " \t\r\n") {
		return web.ProviderStatus{}, userErr("That doesn't look like one key: it has spaces or line breaks in it.")
	}
	cfg := m.liveConfig()
	p, configured := providerConfig(cfg, name)
	_, isKnown := known(name)
	if p == nil || (!configured && !isKnown) {
		return web.ProviderStatus{}, &web.ModelError{Status: http.StatusNotFound, Msg: "Habakkuk has no provider called " + name + "."}
	}
	if p.Auth != "" || len(p.KeysEnv) == 0 {
		return web.ProviderStatus{}, userErr("%s doesn't take an API key.", name)
	}
	if err := m.testKey(ctx, name, p, key); err != nil {
		return web.ProviderStatus{}, err
	}
	if !configured {
		if a.Cfg.Home == "" {
			return web.ProviderStatus{}, userErr("This process can't add %s to config.yaml.", name)
		}
		if _, err := config.AddProvider(a.Cfg.Home, name, ""); err != nil {
			return web.ProviderStatus{}, err
		}
	}
	if _, err := a.Keys.Put(ctx, name, key, source); err != nil {
		return web.ProviderStatus{}, err
	}
	a.reloadCredentials(name)
	return m.status(m.liveConfig(), name), nil
}

// reloadCredentials puts a provider's current keys into the running
// router, when the running config has it (else a restart picks it up).
func (a *App) reloadCredentials(name string) {
	p, ok := a.Cfg.Providers[name]
	if !ok || p == nil || p.Auth != "" || a.Router == nil {
		return
	}
	a.Router.SetCredentials(name, a.keyCredentials(name, p))
}

func (m *modelAdmin) RemoveKey(ctx context.Context, name string) (web.ProviderStatus, error) {
	a := m.a
	if a.Keys == nil {
		return web.ProviderStatus{}, userErr("Saved keys are off on this server.")
	}
	ok, err := a.Keys.Delete(ctx, name)
	if err != nil {
		return web.ProviderStatus{}, err
	}
	if !ok {
		return web.ProviderStatus{}, &web.ModelError{Status: http.StatusNotFound, Msg: "There's no saved key for " + name + "."}
	}
	a.reloadCredentials(name)
	return m.status(m.liveConfig(), name), nil
}

func (m *modelAdmin) liveConfig() *config.Config {
	if m.a.Cfg.Home != "" {
		if cfg, err := config.Load(m.a.Cfg.Home); err == nil {
			return cfg
		}
	}
	return m.a.Cfg
}

// testKey asks the provider whether it takes key, in words a person can
// act on when it does not.
func (m *modelAdmin) testKey(ctx context.Context, name string, p *config.Provider, key string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if k, ok := known(name); ok {
		name = k.title // say it the way the page does
	}
	var err error
	if isOpenRouter(p) {
		err = m.openRouterKey(ctx, p, key)
	} else {
		ep := m.a.endpoint("test", &config.Provider{Type: p.Type, BaseURL: p.BaseURL, Region: p.Region})
		lister, ok := ep.Provider.(llm.ModelLister)
		if !ok {
			return nil // nothing to test it with; the first call will tell
		}
		_, err = lister.ListModels(ctx, key)
	}
	if err == nil {
		return nil
	}
	switch llm.Classify(err).Kind {
	case llm.ErrAuth:
		return userErr("%s turned that key down. Check you copied all of it, and that it hasn't been revoked.", name)
	case llm.ErrBilling:
		return userErr("%s took the key but says the account is out of credit. Top it up, then save again.", name)
	case llm.ErrNetwork, llm.ErrCanceled:
		return userErr("Couldn't reach %s to test the key. Check this server's internet connection and try again.", name)
	}
	return userErr("%s didn't accept the key: %s", name, shortErr(err))
}

func shortErr(err error) string {
	s := err.Error()
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

func isOpenRouter(p *config.Provider) bool {
	return p.Preset == "openrouter" || strings.Contains(p.BaseURL, "openrouter.ai")
}

func openRouterBase(p *config.Provider) string {
	if p != nil && p.BaseURL != "" {
		return strings.TrimRight(p.BaseURL, "/")
	}
	return "https://openrouter.ai/api/v1"
}

// openRouterKey tests an OpenRouter key: its model list answers anyone,
// so ask about the key itself.
func (m *modelAdmin) openRouterKey(ctx context.Context, p *config.Provider, key string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, openRouterBase(p)+"/key", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := m.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	return &llm.APIError{Status: resp.StatusCode, Message: fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))}
}

// StartOAuth begins OpenRouter's PKCE sign-in, which ends with a key.
func (m *modelAdmin) StartOAuth(_ context.Context, name, callback string) (string, string, error) {
	if name != "openrouter" {
		return "", "", userErr("%s has no sign-in that gives a key; paste a key instead.", name)
	}
	if callback != "" {
		u, err := url.Parse(callback)
		if err != nil || (u.Scheme != "https" && !(u.Scheme == "http" && isLoopback(u.Hostname()))) {
			return "", "", userErr("The sign-in can only come back to an https address or this computer.")
		}
	}
	verifier, state := randomString(48), randomString(16)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}
	if callback != "" {
		cb, _ := url.Parse(callback)
		cq := cb.Query()
		cq.Set("hk_oauth", state)
		cb.RawQuery = cq.Encode()
		q.Set("callback_url", cb.String())
	} else {
		q.Set("key_label", "Habakkuk")
	}
	m.mu.Lock()
	for s, o := range m.oauth { // forget sign-ins nobody finished
		if time.Since(o.at) > 15*time.Minute {
			delete(m.oauth, s)
		}
	}
	m.oauth[state] = oauthStart{provider: name, verifier: verifier, at: time.Now()}
	m.mu.Unlock()
	return "https://openrouter.ai/auth?" + q.Encode(), state, nil
}

func isLoopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1" || strings.HasSuffix(host, ".localhost")
}

func randomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)[:n]
}

// FinishOAuth trades OpenRouter's code for a key, then saves it like a
// pasted one.
func (m *modelAdmin) FinishOAuth(ctx context.Context, state, code string) (web.ProviderStatus, error) {
	m.mu.Lock()
	o, ok := m.oauth[state]
	delete(m.oauth, state)
	m.mu.Unlock()
	if !ok || time.Since(o.at) > 15*time.Minute {
		return web.ProviderStatus{}, userErr("That sign-in has expired or was already used. Start it again.")
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return web.ProviderStatus{}, userErr("The sign-in didn't give a code. Start it again.")
	}
	p, _ := providerConfig(m.liveConfig(), o.provider)
	body, _ := json.Marshal(map[string]string{"code": code, "code_verifier": o.verifier, "code_challenge_method": "S256"})
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, openRouterBase(p)+"/auth/keys", bytes.NewReader(body))
	if err != nil {
		return web.ProviderStatus{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return web.ProviderStatus{}, userErr("Couldn't reach OpenRouter to finish signing in. Try again.")
	}
	defer resp.Body.Close()
	var out struct {
		Key string `json:"key"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out) != nil || out.Key == "" {
		return web.ProviderStatus{}, userErr("OpenRouter didn't accept the sign-in (HTTP %d). Start it again.", resp.StatusCode)
	}
	return m.saveKey(ctx, o.provider, out.Key, keystore.SourceOAuth)
}

// StartLogin begins a subscription sign-in (the device flow hk auth login
// runs) and returns once the page and code to show are known.
func (m *modelAdmin) StartLogin(ctx context.Context, kind string) (web.LoginState, error) {
	kind = strings.ToLower(kind)
	if !slices.Contains(auth.Kinds, kind) {
		return web.LoginState{}, userErr("There's no sign-in called %s.", kind)
	}
	st := &web.LoginState{ID: randomString(16), Kind: kind, State: "waiting"}
	shown := make(chan struct{})
	var once sync.Once
	m.mu.Lock()
	m.logins[st.ID] = st
	m.mu.Unlock()
	go func() {
		lctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		_, err := m.a.Auth.Login(lctx, kind, kind, func(d auth.DeviceCode) {
			m.mu.Lock()
			st.URL, st.Code = d.URL, d.Code
			m.mu.Unlock()
			once.Do(func() { close(shown) })
		})
		if err == nil && m.a.Cfg.Home != "" && !m.hasLoginProvider(kind) {
			_, err = config.AddProvider(m.a.Cfg.Home, kind, kind)
		}
		m.mu.Lock()
		if err != nil {
			st.State, st.Error = "failed", "The sign-in didn't finish: "+shortErr(err)
			m.a.Log.Warn("dashboard sign-in failed", "kind", kind, "err", err)
		} else {
			st.State = "done"
			m.a.Log.Info("signed in from the dashboard", "kind", kind)
		}
		m.mu.Unlock()
		once.Do(func() { close(shown) })
		// Keep the outcome for the page to read, then let it go.
		time.AfterFunc(30*time.Minute, func() {
			m.mu.Lock()
			delete(m.logins, st.ID)
			m.mu.Unlock()
		})
	}()
	select {
	case <-shown:
	case <-ctx.Done():
		return web.LoginState{}, ctx.Err()
	case <-time.After(30 * time.Second):
		return web.LoginState{}, userErr("The %s sign-in didn't start in time. Try again.", kind)
	}
	got, _ := m.Login(st.ID)
	if got.State == "failed" {
		return got, userErr("%s", got.Error)
	}
	return got, nil
}

func (m *modelAdmin) hasLoginProvider(kind string) bool {
	for _, p := range m.liveConfig().Providers {
		if p != nil && p.Auth == kind {
			return true
		}
	}
	return false
}

func (m *modelAdmin) Login(id string) (web.LoginState, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.logins[id]
	if !ok {
		return web.LoginState{}, false
	}
	return *st, true
}
