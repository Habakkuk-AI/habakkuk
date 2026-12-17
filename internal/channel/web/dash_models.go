package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/config"
)

// Settings → Models: connect model providers from the dashboard. A key
// pasted here is tested, then kept encrypted in control.db and never shown
// again (only its last four characters). Saved keys come before the
// environment's (ANTHROPIC_API_KEY and the like), which stay the fallback.

// ProviderStatus is one provider on the Models page. It never carries a key.
type ProviderStatus struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	// Configured: config.yaml names the provider. Known: it is one the
	// page offers to connect even when the config does not name it yet.
	Configured bool `json:"configured"`
	Known      bool `json:"known"`
	Connected  bool `json:"connected"`
	// Via is how it is connected: saved (a key saved here), env (a
	// variable), login (a subscription sign-in), keyless (a local server
	// or AWS's own credentials), or "" when it is not.
	Via    string `json:"via"`
	Detail string `json:"detail"` // in words: "Saved key ending 4f2a", "From ANTHROPIC_API_KEY"
	Last4  string `json:"last4,omitempty"`
	Source string `json:"source,omitempty"` // how a saved key arrived: pasted or signed in
	// SavedAt is when the saved key was saved and tested.
	SavedAt time.Time `json:"saved_at,omitzero"`
	// Env names the variables used when no key is saved here; EnvSet says
	// whether any of them is set now.
	Env    []string `json:"env,omitempty"`
	EnvSet bool     `json:"env_set,omitempty"`
	// CanPaste: the provider takes an API key. KeyURL is where to make one.
	CanPaste bool   `json:"can_paste"`
	KeyURL   string `json:"key_url,omitempty"`
	KeyHint  string `json:"key_hint,omitempty"` // how its keys start, e.g. sk-ant-
	// SignIn names a sign-in the provider offers: "oauth" (sign in and get
	// a key, OpenRouter) or a subscription login ("chatgpt", "copilot").
	SignIn      string `json:"sign_in,omitempty"`
	SignInLabel string `json:"sign_in_label,omitempty"`
	Note        string `json:"note,omitempty"`
	Problem     string `json:"problem,omitempty"` // a saved key that cannot be read, a login that expired
}

// LoginState is a subscription sign-in started from the dashboard.
type LoginState struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	URL   string `json:"url,omitempty"`  // the page to open
	Code  string `json:"code,omitempty"` // the code to enter there
	State string `json:"state"`          // waiting, done or failed
	Error string `json:"error,omitempty"`
}

// ModelAdmin connects and disconnects providers. The app implements it.
type ModelAdmin interface {
	// Providers describes every provider cfg names, and the ones the page
	// offers to connect, connected or not.
	Providers(ctx context.Context, cfg *config.Config) []ProviderStatus
	// SaveKey tests a key with the provider, saves it encrypted and puts
	// it to use. A provider config.yaml does not name yet is added to it.
	SaveKey(ctx context.Context, provider, key string) (ProviderStatus, error)
	// RemoveKey forgets a saved key; the environment's keys stay in use.
	RemoveKey(ctx context.Context, provider string) (ProviderStatus, error)
	// StartOAuth begins a sign-in that ends with a key (OpenRouter's PKCE
	// flow). callback is where the provider sends the browser back; ""
	// makes the provider show the code to paste instead.
	StartOAuth(ctx context.Context, provider, callback string) (url, state string, err error)
	// FinishOAuth trades the code for a key, tests and saves it.
	FinishOAuth(ctx context.Context, state, code string) (ProviderStatus, error)
	// StartLogin begins a subscription sign-in (chatgpt, copilot).
	StartLogin(ctx context.Context, kind string) (LoginState, error)
	// Login reports on a sign-in StartLogin began.
	Login(id string) (LoginState, bool)
}

// ModelError is a refusal to show as it is: a key the provider turned
// down, an unknown provider. Status is the HTTP status (default 400).
type ModelError struct {
	Status int
	Msg    string
}

func (e *ModelError) Error() string { return e.Msg }

type modelAgent struct {
	Name      string   `json:"name"`
	Model     string   `json:"model"`
	Fallbacks []string `json:"fallbacks"`
	FastModel string   `json:"fast_model,omitempty"`
}

func (s *Server) modelRoutes(api func(string, http.HandlerFunc)) {
	api("GET /api/model-settings", s.modelSettings)
	api("PUT /api/model-settings/defaults", s.modelDefaultsSave)
	api("PUT /api/model-providers/{name}/key", s.providerKeySave)
	api("DELETE /api/model-providers/{name}/key", s.providerKeyRemove)
	api("POST /api/model-providers/{name}/oauth", s.providerOAuthStart)
	api("POST /api/model-oauth/finish", s.providerOAuthFinish)
	api("POST /api/model-logins/{kind}", s.providerLoginStart)
	api("GET /api/model-logins/{id}", s.providerLoginGet)
}

func (s *Server) modelAdmin(w http.ResponseWriter) ModelAdmin {
	if s.Dash == nil || s.Dash.Keys == nil {
		httpError(w, http.StatusNotImplemented, "connecting models needs hk serve")
		return nil
	}
	return s.Dash.Keys
}

// modelSettings is the whole Models page: the providers and how each is
// connected, and every agent's models.
func (s *Server) modelSettings(w http.ResponseWriter, r *http.Request) {
	adm := s.modelAdmin(w)
	if adm == nil {
		return
	}
	cfg := s.liveConfig()
	agents := []modelAgent{}
	if cfg != nil {
		for _, name := range cfg.AgentNames() {
			a := cfg.Agents[name]
			if a == nil {
				continue
			}
			fb := a.Fallbacks
			if fb == nil {
				fb = []string{}
			}
			agents = append(agents, modelAgent{Name: name, Model: a.Model, Fallbacks: fb, FastModel: a.FastModel})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"providers": adm.Providers(r.Context(), cfg),
		"agents":    agents,
		"writable":  s.Dash.Home != "",
		"restart":   s.restartInfo(),
	})
}

// modelDefaultsSave gives every agent the same main and backup models.
func (s *Server) modelDefaultsSave(w http.ResponseWriter, r *http.Request) {
	if s.Dash == nil || s.Dash.Home == "" {
		httpError(w, http.StatusNotImplemented, "these settings cannot be saved from this process")
		return
	}
	var in struct {
		Model     string    `json:"model"`
		Fallbacks *[]string `json:"fallbacks"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.Model == "" && in.Fallbacks == nil {
		httpError(w, http.StatusBadRequest, `give "model", "fallbacks" or both`)
		return
	}
	if in.Fallbacks != nil && slices.Contains(*in.Fallbacks, in.Model) && in.Model != "" {
		httpError(w, http.StatusBadRequest, "a backup model cannot be the main model too")
		return
	}
	if _, err := config.SetAllAgentModels(s.Dash.Home, in.Model, in.Fallbacks); err != nil {
		configError(w, err)
		return
	}
	s.Log.Info("default models saved from the dashboard", "model", in.Model)
	s.resetModelList()
	writeJSON(w, http.StatusOK, s.restartInfo())
}

func (s *Server) providerKeySave(w http.ResponseWriter, r *http.Request) {
	adm := s.modelAdmin(w)
	if adm == nil {
		return
	}
	var in struct {
		Key string `json:"key"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	name := r.PathValue("name")
	st, err := adm.SaveKey(r.Context(), name, in.Key)
	if err != nil {
		s.modelFail(w, "save the key", err)
		return
	}
	s.Log.Info("model provider connected from the dashboard", "provider", name)
	s.resetModelList()
	writeJSON(w, http.StatusOK, map[string]any{"provider": st, "restart": s.restartInfo()})
}

func (s *Server) providerKeyRemove(w http.ResponseWriter, r *http.Request) {
	adm := s.modelAdmin(w)
	if adm == nil {
		return
	}
	name := r.PathValue("name")
	st, err := adm.RemoveKey(r.Context(), name)
	if err != nil {
		s.modelFail(w, "remove the key", err)
		return
	}
	s.Log.Info("saved model key removed from the dashboard", "provider", name)
	s.resetModelList()
	writeJSON(w, http.StatusOK, map[string]any{"provider": st, "restart": s.restartInfo()})
}

func (s *Server) providerOAuthStart(w http.ResponseWriter, r *http.Request) {
	adm := s.modelAdmin(w)
	if adm == nil {
		return
	}
	var in struct {
		Callback string `json:"callback"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	url, state, err := adm.StartOAuth(r.Context(), r.PathValue("name"), in.Callback)
	if err != nil {
		s.modelFail(w, "start the sign-in", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": url, "state": state})
}

func (s *Server) providerOAuthFinish(w http.ResponseWriter, r *http.Request) {
	adm := s.modelAdmin(w)
	if adm == nil {
		return
	}
	var in struct {
		State string `json:"state"`
		Code  string `json:"code"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	st, err := adm.FinishOAuth(r.Context(), in.State, in.Code)
	if err != nil {
		s.modelFail(w, "finish the sign-in", err)
		return
	}
	s.Log.Info("model provider connected by signing in from the dashboard", "provider", st.Name)
	s.resetModelList()
	writeJSON(w, http.StatusOK, map[string]any{"provider": st, "restart": s.restartInfo()})
}

func (s *Server) providerLoginStart(w http.ResponseWriter, r *http.Request) {
	adm := s.modelAdmin(w)
	if adm == nil {
		return
	}
	st, err := adm.StartLogin(r.Context(), r.PathValue("kind"))
	if err != nil {
		s.modelFail(w, "start the sign-in", err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) providerLoginGet(w http.ResponseWriter, r *http.Request) {
	adm := s.modelAdmin(w)
	if adm == nil {
		return
	}
	st, ok := adm.Login(r.PathValue("id"))
	if !ok {
		httpError(w, http.StatusNotFound, "no such sign-in; start again")
		return
	}
	if st.State == "done" {
		s.resetModelList()
	}
	writeJSON(w, http.StatusOK, map[string]any{"login": st, "restart": s.restartInfo()})
}

// modelFail answers a ModelError as it is and anything else as a 500.
func (s *Server) modelFail(w http.ResponseWriter, what string, err error) {
	var me *ModelError
	if errors.As(err, &me) {
		status := me.Status
		if status == 0 {
			status = http.StatusBadRequest
		}
		httpError(w, status, me.Msg)
		return
	}
	s.fail(w, what, err)
}

// resetModelList makes the model picker ask the providers again, since
// what a provider offers can change with its key.
func (s *Server) resetModelList() {
	if s.Dash != nil && s.Dash.ResetModels != nil {
		s.Dash.ResetModels()
	}
}
