// Package keystore keeps the model provider API keys people connect from
// the dashboard (Settings → Models), encrypted in control.db.
//
// Each key is sealed with AES-256-GCM under a master key that never goes
// in the database: HABAKKUK_SECRET_KEY when set, else secret.key in
// $HABAKKUK_HOME (32 random bytes, mode 0600, made on first use). The
// provider's name is the sealed value's additional data, so a key copied
// onto another provider's row does not open. Only the last four
// characters are kept in the clear, for people to tell keys apart; the
// key itself is never returned to the dashboard or written to a log.
package keystore

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/core/store"
)

// EnvMasterKey names the variable that can hold the master key (32 bytes,
// base64 or hex). It wins over secret.key.
const EnvMasterKey = "HABAKKUK_SECRET_KEY"

// MasterKeyFile is the master key's file in $HABAKKUK_HOME.
const MasterKeyFile = "secret.key"

// Migrations add the provider_keys table to control.db.
var Migrations = []store.Migration{{Version: 10, SQL: `
CREATE TABLE provider_keys (
	provider   TEXT PRIMARY KEY,
	sealed     BLOB NOT NULL,
	last4      TEXT NOT NULL,
	source     TEXT NOT NULL DEFAULT 'pasted',
	saved_at   INTEGER NOT NULL,
	checked_at INTEGER NOT NULL DEFAULT 0
);`}}

// Sources say how a key arrived.
const (
	SourcePasted = "pasted"    // pasted into the dashboard
	SourceOAuth  = "signed in" // made by signing in to the provider (OpenRouter)
)

// ErrUnreadable is a saved key that the master key cannot open: the
// master key changed or the row was damaged. Saving the key again fixes it.
var ErrUnreadable = errors.New("the saved key cannot be read with this secret key; connect it again")

// Meta is what may be shown about a saved key.
type Meta struct {
	Provider  string    `json:"provider"`
	Last4     string    `json:"last4"`
	Source    string    `json:"source"`
	SavedAt   time.Time `json:"saved_at"`
	CheckedAt time.Time `json:"checked_at,omitzero"`
	// Unreadable: the key is stored but cannot be opened (ErrUnreadable).
	Unreadable bool `json:"unreadable,omitempty"`
}

// Store reads and writes saved keys. Opened keys are kept in memory, so a
// model call never waits on the database.
type Store struct {
	db   *sql.DB
	aead cipher.AEAD
	now  func() time.Time

	mu   sync.RWMutex
	keys map[string]string // provider -> key, the readable ones
	meta map[string]Meta
}

// Open loads the saved keys from db with the master key.
func Open(ctx context.Context, db *sql.DB, master []byte) (*Store, error) {
	if len(master) != 32 {
		return nil, fmt.Errorf("the secret key must be 32 bytes, not %d", len(master))
	}
	block, err := aes.NewCipher(master)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, aead: aead, now: time.Now, keys: map[string]string{}, meta: map[string]Meta{}}
	return s, s.load(ctx)
}

func (s *Store) load(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT provider, sealed, last4, source, saved_at, checked_at FROM provider_keys`)
	if err != nil {
		return err
	}
	defer rows.Close()
	keys, meta := map[string]string{}, map[string]Meta{}
	for rows.Next() {
		var m Meta
		var sealed []byte
		var saved, checked int64
		if err := rows.Scan(&m.Provider, &sealed, &m.Last4, &m.Source, &saved, &checked); err != nil {
			return err
		}
		m.SavedAt = time.Unix(saved, 0)
		if checked > 0 {
			m.CheckedAt = time.Unix(checked, 0)
		}
		if key, err := s.open(m.Provider, sealed); err != nil {
			m.Unreadable = true
		} else {
			keys[m.Provider] = key
		}
		meta[m.Provider] = m
	}
	if err := rows.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	s.keys, s.meta = keys, meta
	s.mu.Unlock()
	return nil
}

// sealed values start with a version byte, then the nonce, then the
// ciphertext with its tag.
const version = 1

func (s *Store) seal(provider, key string) []byte {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms
	}
	out := append([]byte{version}, nonce...)
	return s.aead.Seal(out, nonce, []byte(key), []byte("provider:"+provider))
}

func (s *Store) open(provider string, sealed []byte) (string, error) {
	n := s.aead.NonceSize()
	if len(sealed) < 1+n || sealed[0] != version {
		return "", ErrUnreadable
	}
	plain, err := s.aead.Open(nil, sealed[1:1+n], sealed[1+n:], []byte("provider:"+provider))
	if err != nil {
		return "", ErrUnreadable
	}
	return string(plain), nil
}

// Last4 is the part of a key that may be shown: its last four characters.
func Last4(key string) string {
	key = strings.TrimSpace(key)
	if len(key) <= 4 {
		return strings.Repeat("•", len(key))
	}
	return key[len(key)-4:]
}

// Put saves a provider's key, replacing any saved before. The caller has
// already tested it, so it is marked checked now.
func (s *Store) Put(ctx context.Context, provider, key, source string) (Meta, error) {
	key = strings.TrimSpace(key)
	if provider == "" || key == "" {
		return Meta{}, errors.New("a provider and a key are needed")
	}
	if source == "" {
		source = SourcePasted
	}
	now := s.now()
	m := Meta{Provider: provider, Last4: Last4(key), Source: source, SavedAt: now, CheckedAt: now}
	_, err := s.db.ExecContext(ctx, `INSERT INTO provider_keys (provider, sealed, last4, source, saved_at, checked_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(provider) DO UPDATE SET sealed = excluded.sealed, last4 = excluded.last4,
			source = excluded.source, saved_at = excluded.saved_at, checked_at = excluded.checked_at`,
		provider, s.seal(provider, key), m.Last4, source, now.Unix(), now.Unix())
	if err != nil {
		return Meta{}, err
	}
	s.mu.Lock()
	s.keys[provider], s.meta[provider] = key, m
	s.mu.Unlock()
	return m, nil
}

// Get returns a provider's saved key, or "" when none can be used.
func (s *Store) Get(provider string) string {
	if s == nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.keys[provider]
}

// Meta describes a provider's saved key, if there is one.
func (s *Store) Meta(provider string) (Meta, bool) {
	if s == nil {
		return Meta{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.meta[provider]
	return m, ok
}

// List describes every saved key, by provider name.
func (s *Store) List() []Meta {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Meta, 0, len(s.meta))
	for _, m := range s.meta {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Provider < out[j].Provider })
	return out
}

// Values returns every readable saved key, so output can be scrubbed of
// them the way it is of keys in the environment.
func (s *Store) Values() []string {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.keys))
	for _, k := range s.keys {
		out = append(out, k)
	}
	return out
}

// Delete forgets a provider's saved key. It reports whether there was one.
func (s *Store) Delete(ctx context.Context, provider string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM provider_keys WHERE provider = ?`, provider)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	s.mu.Lock()
	delete(s.keys, provider)
	delete(s.meta, provider)
	s.mu.Unlock()
	return n > 0, nil
}

// MasterKey returns the master key: HABAKKUK_SECRET_KEY (as getenv reads
// it) when set, else the one in home's secret.key, made on first use.
func MasterKey(home string, getenv func(string) string) ([]byte, error) {
	if getenv != nil {
		if v := strings.TrimSpace(getenv(EnvMasterKey)); v != "" {
			k, err := decodeKey(v)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", EnvMasterKey, err)
			}
			return k, nil
		}
	}
	path := filepath.Join(home, MasterKeyFile)
	data, err := os.ReadFile(path)
	if err == nil {
		k, err := decodeKey(strings.TrimSpace(string(data)))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		return k, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	enc := base64.StdEncoding.EncodeToString(k) + "\n"
	// O_EXCL: if another process made the file first, use that one.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return MasterKey(home, nil)
	}
	if err != nil {
		return nil, err
	}
	if _, err := f.WriteString(enc); err != nil {
		f.Close()
		return nil, err
	}
	return k, f.Close()
}

func decodeKey(v string) ([]byte, error) {
	for _, dec := range []func(string) ([]byte, error){
		base64.StdEncoding.DecodeString, base64.RawStdEncoding.DecodeString,
		base64.URLEncoding.DecodeString, base64.RawURLEncoding.DecodeString, hex.DecodeString,
	} {
		if k, err := dec(v); err == nil && len(k) == 32 {
			return k, nil
		}
	}
	return nil, errors.New("want 32 bytes as base64 or hex (openssl rand -base64 32 makes one)")
}
