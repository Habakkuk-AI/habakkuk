package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMountedEndpointsSkipTheAPIGuard(t *testing.T) {
	s := &Server{Log: quiet}
	s.Mount("sms", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "sms "+r.URL.Path)
	}))
	h := s.Handler()
	for path, want := range map[string]string{
		"/channels/sms":             "sms /",
		"/channels/sms/":            "sms /",
		"/channels/sms/media/abc":   "sms /media/abc",
		"/channels/other":           "",
		"/channels/sms-not-a-child": "",
	} {
		r := httptest.NewRequest(http.MethodPost, "http://habakkuk.example.com"+path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if want == "" {
			if w.Code == http.StatusOK {
				t.Errorf("%s answered %q", path, w.Body)
			}
			continue
		}
		if w.Code != http.StatusOK || w.Body.String() != want || w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: %d %q", path, w.Code, w.Body)
		}
	}
	// Without a token the API still answers only loopback names.
	r := httptest.NewRequest(http.MethodGet, "http://habakkuk.example.com/api/agents", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("api through a public name: %d", w.Code)
	}
}

// The sign-in callback is reached by a browser coming from the
// authorization server's site, so it skips the token, the loopback rule
// and the cross-site check; the rest of the API does not.
func TestOAuthCallbackSkipsTheAPIGuard(t *testing.T) {
	s := &Server{Log: quiet, OAuth: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "callback "+r.URL.Query().Get("state"))
	})}
	h := s.Handler()
	r := httptest.NewRequest(http.MethodGet, "http://habakkuk.example.com/oauth/callback?state=s1&code=c", nil)
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Body.String() != "callback s1" {
		t.Fatalf("callback: %d %q", w.Code, w.Body)
	}
	r = httptest.NewRequest(http.MethodGet, "http://habakkuk.example.com/api/agents", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("api without token off loopback: %d", w.Code)
	}
}
