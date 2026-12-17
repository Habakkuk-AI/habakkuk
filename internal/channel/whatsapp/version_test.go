package whatsapp

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/proto/waWa6"
	wastore "go.mau.fi/whatsmeow/store"

	"github.com/habakkuk-ai/habakkuk/internal/channel"
)

func fakeVersion(cur uint32, fetch func() (uint32, error)) (*clientVersion, *int) {
	calls := new(int)
	return &clientVersion{
		cur: wastore.WAVersionContainer{2, 3000, cur},
		fetch: func(context.Context) (*wastore.WAVersionContainer, error) {
			*calls++
			n, err := fetch()
			if err != nil {
				return nil, err
			}
			return &wastore.WAVersionContainer{2, 3000, n}, nil
		},
	}, calls
}

func TestRefreshVersion(t *testing.T) {
	ctx := context.Background()
	v, calls := fakeVersion(100, func() (uint32, error) { return 200, nil })
	old := v.current()
	if err := v.refresh(ctx, old); err != nil {
		t.Fatal(err)
	}
	if got := v.current().String(); got != "2.3000.200" {
		t.Fatalf("version after refresh: %s", got)
	}
	// A second account refused on the old version uses what the first found.
	if err := v.refresh(ctx, old); err != nil || *calls != 1 {
		t.Fatalf("second account: err %v, %d look-ups", err, *calls)
	}
}

func TestRefreshVersionWithNothingNewer(t *testing.T) {
	for _, latest := range []uint32{90, 100} {
		v, _ := fakeVersion(100, func() (uint32, error) { return latest, nil })
		err := v.refresh(context.Background(), v.current())
		if !errors.As(err, new(channel.Fatal)) || !errors.Is(err, errOutdated) || !strings.Contains(err.Error(), "hk update") {
			t.Fatalf("latest %d: %v", latest, err)
		}
		if v.current()[2] != 100 {
			t.Fatalf("latest %d moved the version to %s", latest, v.current())
		}
	}
}

// A look-up that fails is worth another try soon, so it isn't Fatal.
func TestRefreshVersionLookupFails(t *testing.T) {
	offline := errors.New("offline")
	v, _ := fakeVersion(100, func() (uint32, error) { return 0, offline })
	err := v.refresh(context.Background(), v.current())
	if !errors.Is(err, offline) || errors.As(err, new(channel.Fatal)) || v.current()[2] != 100 {
		t.Fatalf("err %v, version %s", err, v.current())
	}
}

func TestWithVersion(t *testing.T) {
	ver := wastore.WAVersionContainer{2, 3000, 200}
	p := withVersion(&waWa6.ClientPayload{UserAgent: &waWa6.ClientPayload_UserAgent{}}, ver)
	if got := p.GetUserAgent().GetAppVersion().GetTertiary(); got != 200 || p.DevicePairingData != nil {
		t.Fatalf("login payload: %v", p)
	}
	p = withVersion(&waWa6.ClientPayload{
		UserAgent:         &waWa6.ClientPayload_UserAgent{},
		DevicePairingData: &waWa6.ClientPayload_DevicePairingRegistrationData{BuildHash: []byte("old")},
	}, ver)
	if hash := ver.Hash(); string(p.DevicePairingData.BuildHash) != string(hash[:]) {
		t.Fatal("linking kept the old version's hash")
	}
}

// A linked account refused for its version reports the new one on its next
// connection, and the supervisor retries it soon rather than giving up.
func TestRunRecoversFromAnOldVersion(t *testing.T) {
	ctx := context.Background()
	a := New("test", filepath.Join(t.TempDir(), "wa.db"), "", slog.New(slog.DiscardHandler))
	defer a.Close()
	a.version, _ = fakeVersion(100, func() (uint32, error) { return 200, nil })
	c, err := a.open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cli, s := a.newClient(c.NewDevice())
	sent := func() uint32 { return cli.GetClientPayload().GetUserAgent().GetAppVersion().GetTertiary() }
	if got := sent(); got != 100 {
		t.Fatalf("first connection reported %d", got)
	}
	err = s.recover(ctx, errOutdated)
	if !errors.Is(err, errOutdated) || errors.As(err, new(channel.Fatal)) {
		t.Fatalf("recover: %v", err)
	}
	if got := sent(); got != 200 {
		t.Fatalf("next connection reported %d", got)
	}
	if other := errors.New("other"); s.recover(ctx, other) != other {
		t.Fatal("an unrelated failure changed")
	}
}
