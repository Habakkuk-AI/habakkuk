package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/habakkuk-ai/habakkuk/internal/config"
)

// fakeKeys is a ModelAdmin that takes one key.
type fakeKeys struct{ saved string }

func (f *fakeKeys) Providers(context.Context, *config.Config) []ProviderStatus {
	st := ProviderStatus{Name: "anthropic", Title: "Anthropic", Known: true, CanPaste: true}
	if f.saved != "" {
		st.Connected, st.Via, st.Last4 = true, "saved", f.saved[len(f.saved)-4:]
	}
	return []ProviderStatus{st}
}
func (f *fakeKeys) SaveKey(_ context.Context, name, key string) (ProviderStatus, error) {
	if key != "sk-good-ABCD" {
		return ProviderStatus{}, &ModelError{Msg: "Anthropic turned that key down."}
	}
	f.saved = key
	return f.Providers(nil, nil)[0], nil
}
func (f *fakeKeys) RemoveKey(context.Context, string) (ProviderStatus, error) {
	f.saved = ""
	return f.Providers(nil, nil)[0], nil
}
func (f *fakeKeys) StartOAuth(context.Context, string, string) (string, string, error) {
	return "https://openrouter.ai/auth?x", "st", nil
}
func (f *fakeKeys) FinishOAuth(context.Context, string, string) (ProviderStatus, error) {
	return ProviderStatus{}, &ModelError{Msg: "expired"}
}
func (f *fakeKeys) StartLogin(context.Context, string) (LoginState, error) {
	return LoginState{ID: "l1", State: "waiting", Code: "ABCD-1234"}, nil
}
func (f *fakeKeys) Login(id string) (LoginState, bool) {
	return LoginState{ID: id, State: "done"}, id == "l1"
}

func TestModelsPageNeverReturnsTheKey(t *testing.T) {
	r := newDashRig(t)
	keys := &fakeKeys{}
	r.s.Dash.Keys = keys

	if code, _ := r.do(t, "GET", "/api/model-settings", "", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", code)
	}
	bad := r.send(t, "PUT", "/api/model-providers/anthropic/key", `{"key":"sk-wrong"}`, http.StatusBadRequest)
	if !strings.Contains(bad["error"].(string), "turned that key down") {
		t.Fatalf("bad key answer = %v", bad)
	}
	out := r.send(t, "PUT", "/api/model-providers/anthropic/key", `{"key":"sk-good-ABCD"}`, http.StatusOK)
	page := r.get(t, "/api/model-settings")
	for _, m := range []map[string]any{out, page} {
		b, _ := json.Marshal(m)
		if strings.Contains(string(b), "sk-good") {
			t.Fatalf("the key came back: %s", b)
		}
	}
	p := list(page, "providers")[0].(map[string]any)
	if p["last4"] != "ABCD" || p["connected"] != true {
		t.Fatalf("provider = %v", p)
	}
	if len(list(page, "agents")) != 1 {
		t.Fatalf("agents = %v", page["agents"])
	}
	r.send(t, "DELETE", "/api/model-providers/anthropic/key", "", http.StatusOK)
	r.send(t, "POST", "/api/model-oauth/finish", `{"state":"x","code":"y"}`, http.StatusBadRequest)
	if got := r.send(t, "POST", "/api/model-logins/chatgpt", `{}`, http.StatusOK); got["code"] != "ABCD-1234" {
		t.Fatalf("login = %v", got)
	}
	r.get(t, "/api/model-logins/l1")
	r.send(t, "GET", "/api/model-logins/nope", "", http.StatusNotFound)
}
