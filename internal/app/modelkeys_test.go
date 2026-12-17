package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/habakkuk-ai/habakkuk/internal/channel/web"
	"github.com/habakkuk-ai/habakkuk/internal/config"
	"github.com/habakkuk-ai/habakkuk/internal/core/store"
	"github.com/habakkuk-ai/habakkuk/internal/llm/keystore"
)

// fakeAnthropic answers the model list for one good key and refuses any
// other, as Anthropic's API does.
func fakeAnthropic(t *testing.T, good string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("X-Api-Key") != good {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
			return
		}
		io.WriteString(w, `{"data":[{"id":"claude-test","type":"model","display_name":"Test","created_at":"2025-01-01T00:00:00Z"}],"has_more":false,"first_id":"claude-test","last_id":"claude-test"}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func openModelApp(t *testing.T, baseURL string) (*App, string) {
	t.Helper()
	home := t.TempDir()
	cfg := strings.Replace(config.Template, "workspace: ~/habakkuk-workspace", "workspace: "+filepath.Join(home, "ws"), 1)
	cfg = strings.Replace(cfg, "    type: anthropic\n", "    type: anthropic\n    base_url: "+baseURL+"\n", 1)
	if err := store.WriteFileAtomic(filepath.Join(home, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := Open(context.Background(), home, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a, home
}

func TestSavedKeyIsTestedEncryptedAndUsedFirst(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "env-key-0000")
	t.Setenv(keystore.EnvMasterKey, "")
	srv := fakeAnthropic(t, "sk-ant-good-WXYZ")
	a, home := openModelApp(t, srv.URL)
	m := a.newModelAdmin()
	ctx := context.Background()

	// A key the provider refuses is not saved.
	_, err := m.SaveKey(ctx, "anthropic", "sk-ant-wrong")
	var me *web.ModelError
	if !errors.As(err, &me) || !strings.Contains(me.Msg, "turned that key down") {
		t.Fatalf("bad key: err = %v", err)
	}
	if a.Keys.Get("anthropic") != "" {
		t.Fatal("a refused key was saved")
	}

	st, err := m.SaveKey(ctx, "anthropic", "  sk-ant-good-WXYZ\n")
	if err != nil {
		t.Fatal(err)
	}
	if !st.Connected || st.Via != "saved" || st.Last4 != "WXYZ" || !st.EnvSet {
		t.Fatalf("status = %+v", st)
	}

	// The saved key comes first, the environment's after it.
	creds := a.Router.Credentials("anthropic")
	if len(creds) != 2 || creds[0].Name != savedKeyName || creds[0].Key != "sk-ant-good-WXYZ" || creds[1].Key != "env-key-0000" {
		t.Fatalf("credentials = %+v", creds)
	}
	// Output is scrubbed of it like any other key.
	found := false
	for _, v := range a.SecretValues() {
		found = found || v == "sk-ant-good-WXYZ"
	}
	if !found {
		t.Fatal("saved key not in SecretValues")
	}
	// Nothing on disk holds it in the clear.
	for _, f := range []string{"control.db", "control.db-wal", "config.yaml"} {
		if b, err := os.ReadFile(filepath.Join(home, f)); err == nil && strings.Contains(string(b), "sk-ant-good-WXYZ") {
			t.Fatalf("%s holds the key in the clear", f)
		}
	}
	if _, err := os.Stat(filepath.Join(home, keystore.MasterKeyFile)); err != nil {
		t.Fatalf("no secret.key made: %v", err)
	}

	// Removing it falls back to the environment.
	st, err = m.RemoveKey(ctx, "anthropic")
	if err != nil {
		t.Fatal(err)
	}
	if !st.Connected || st.Via != "env" || st.Detail != "From ANTHROPIC_API_KEY" {
		t.Fatalf("after remove: %+v", st)
	}
	if creds := a.Router.Credentials("anthropic"); len(creds) != 1 || creds[0].Key != "env-key-0000" {
		t.Fatalf("credentials after remove = %+v", creds)
	}
}

func TestSavedKeySurvivesRestart(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv(keystore.EnvMasterKey, "")
	srv := fakeAnthropic(t, "sk-ant-good-1234")
	a, home := openModelApp(t, srv.URL)
	if _, err := a.newModelAdmin().SaveKey(context.Background(), "anthropic", "sk-ant-good-1234"); err != nil {
		t.Fatal(err)
	}
	a.Close()
	b, err := Open(context.Background(), home, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if creds := b.Router.Credentials("anthropic"); len(creds) == 0 || creds[0].Key != "sk-ant-good-1234" {
		t.Fatalf("credentials after restart = %+v", creds)
	}
}

func TestProvidersPageListsKnownOnesUnconnected(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("OPENROUTER_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	a, _ := openModelApp(t, "http://127.0.0.1:1")
	list := a.newModelAdmin().Providers(context.Background(), nil)
	got := map[string]web.ProviderStatus{}
	for _, p := range list {
		got[p.Name] = p
	}
	if p := got["openai"]; !p.Known || p.Configured || p.Connected || !p.CanPaste || p.SignIn != "chatgpt" {
		t.Errorf("openai = %+v", p)
	}
	if p := got["openrouter"]; !p.Configured || p.Connected || p.SignIn != "oauth" || p.Detail != "Not connected" {
		t.Errorf("openrouter = %+v", p)
	}
	if p := got["anthropic"]; p.SignIn != "" || !strings.Contains(p.Note, "API keys only") {
		t.Errorf("anthropic = %+v", p)
	}
	if list[0].Name != "anthropic" || list[1].Name != "openai" || list[2].Name != "openrouter" {
		t.Errorf("order = %s, %s, %s", list[0].Name, list[1].Name, list[2].Name)
	}
}

func TestOAuthStartUsesPKCE(t *testing.T) {
	a, _ := openModelApp(t, "http://127.0.0.1:1")
	m := a.newModelAdmin()
	u, state, err := m.StartOAuth(context.Background(), "openrouter", "http://localhost:8787/app/")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(u, "https://openrouter.ai/auth?") || !strings.Contains(u, "code_challenge_method=S256") ||
		!strings.Contains(u, "hk_oauth%3D"+state) {
		t.Fatalf("url = %s", u)
	}
	if strings.Contains(u, m.oauth[state].verifier) {
		t.Fatal("the verifier went into the URL")
	}
	if _, _, err := m.StartOAuth(context.Background(), "openrouter", "http://192.168.1.5:8787/app/"); err == nil {
		t.Fatal("a plain-http LAN callback was accepted")
	}
	if _, err := m.FinishOAuth(context.Background(), "nope", "code"); err == nil {
		t.Fatal("an unknown state finished")
	}
}
