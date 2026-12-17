package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waWa6"
	wastore "go.mau.fi/whatsmeow/store"

	"github.com/habakkuk-ai/habakkuk/internal/channel"
)

// errOutdated means WhatsApp refused the connection because the client
// version it was given is too old.
var errOutdated = errors.New("whatsapp says this client version is out of date")

// versionTimeout caps the look-up of WhatsApp Web's current version.
const versionTimeout = 20 * time.Second

// clientVersion is the WhatsApp Web version Habakkuk reports when it
// connects. It starts as the one built into the library, which the protocol
// code was written for. WhatsApp raises its minimum from time to time and
// then refuses older versions; only then does refresh look up the current
// one. All accounts share it, so one look-up serves them all.
type clientVersion struct {
	mu    sync.Mutex
	cur   wastore.WAVersionContainer
	fetch func(context.Context) (*wastore.WAVersionContainer, error)
}

var sharedVersion = &clientVersion{
	cur: wastore.GetWAVersion(),
	fetch: func(ctx context.Context) (*wastore.WAVersionContainer, error) {
		return whatsmeow.GetLatestVersion(ctx, nil)
	},
}

func (v *clientVersion) current() wastore.WAVersionContainer {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.cur
}

// refresh replaces a version WhatsApp refused. A nil error means the next
// connection reports a newer one.
func (v *clientVersion) refresh(ctx context.Context, refused wastore.WAVersionContainer) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if refused.LessThan(v.cur) {
		return nil // another account already looked it up
	}
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	latest, err := v.fetch(ctx)
	if err != nil {
		return fmt.Errorf("%w (%s), and looking up the current one failed: %w", errOutdated, refused, err)
	}
	if !refused.LessThan(*latest) {
		return channel.Fatal{Err: fmt.Errorf("%w (%s) and there is no newer one to report: run `hk update`", errOutdated, refused)}
	}
	v.cur = *latest
	return nil
}

// session is one client's use of the version: it remembers which one the
// client last reported, since that is the one a refusal is about.
type session struct {
	version *clientVersion
	mu      sync.Mutex
	used    wastore.WAVersionContainer
}

// newClient is a client for dev that reports a's version on every
// connection, including the ones the library makes by itself. The version
// goes on each client's own payload because the library's setting is a plain
// global, which other accounts may be reading.
func (a *Adapter) newClient(dev *wastore.Device) (*whatsmeow.Client, *session) {
	s := &session{version: a.version, used: a.version.current()}
	cli := whatsmeow.NewClient(dev, logger{a.Log.With("whatsapp", a.Account)})
	cli.GetClientPayload = func() *waWa6.ClientPayload {
		ver := s.version.current()
		s.mu.Lock()
		s.used = ver
		s.mu.Unlock()
		return withVersion(dev.GetClientPayload(), ver)
	}
	return cli, s
}

func (s *session) refresh(ctx context.Context) error {
	s.mu.Lock()
	used := s.used
	s.mu.Unlock()
	return s.version.refresh(ctx, used)
}

// recover is what Run returns for err. After a refusal it looks up a newer
// version first, so the supervisor's next run connects with it.
func (s *session) recover(ctx context.Context, err error) error {
	if !errors.Is(err, errOutdated) {
		return err
	}
	if err := s.refresh(ctx); err != nil {
		return err
	}
	return fmt.Errorf("%w; reconnecting as %s", errOutdated, s.version.current())
}

func withVersion(p *waWa6.ClientPayload, ver wastore.WAVersionContainer) *waWa6.ClientPayload {
	p.UserAgent.AppVersion = ver.ProtoAppVersion()
	if reg := p.DevicePairingData; reg != nil { // linking also sends a hash of it
		hash := ver.Hash()
		reg.BuildHash = hash[:]
	}
	return p
}
