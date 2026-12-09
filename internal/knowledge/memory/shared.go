package memory

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
)

// Shared notes are a folder of notes every agent can read:
// $HABAKKUK_HOME/shared/notes/*.md, in the same format as an agent's notes.
// People write them by hand or with `hk memory shared`; no tool can save,
// forget or merge one, and the nightly pass never touches them. They are
// indexed in memory.db under sharedKey, which no agent can be named (an
// agent name never holds a "/"), so the methods that take an agent can
// never reach them.
//
// A guest's turn does not see them: an agent's own notes are its owner's
// to share with guests (by giving guests their own agent), but shared
// notes reach every agent, so showing them to guests would undo that.

const sharedKey = "/shared"

// SharedPrefix starts a shared note's slug wherever the model sees it, so
// memory_read can tell it from the agent's own note of the same name.
const SharedPrefix = "shared:"

// SharedDir is the folder of shared notes.
func (s *Store) SharedDir() string { return filepath.Join(s.home, "shared", "notes") }

// SharedSlug reports whether ref names a shared note ("shared:<slug>") and
// returns its slug.
func SharedSlug(ref string) (string, bool) {
	return strings.CutPrefix(strings.TrimSpace(ref), SharedPrefix)
}

// SearchShared ranks the shared notes against query, as Search does.
func (s *Store) SearchShared(ctx context.Context, query string, tags []string, limit int) ([]Hit, error) {
	s.EmbedPending(ctx, sharedKey)
	return s.search(ctx, sharedKey, s.SharedDir(), query, tags, limit)
}

// RecentShared lists up to limit shared notes, most recently updated first,
// and how many there are.
func (s *Store) RecentShared(ctx context.Context, limit int) ([]Entry, int, error) {
	return s.recent(ctx, sharedKey, s.SharedDir(), limit)
}

// ReadShared reads one shared note.
func (s *Store) ReadShared(_ context.Context, slug string) (Memory, error) {
	if err := validSlug(slug); err != nil {
		return Memory{}, err
	}
	m, err := readFile(filepath.Join(s.SharedDir(), slug+".md"))
	if errors.Is(err, fs.ErrNotExist) {
		return m, fmt.Errorf("no shared note %q; find slugs with memory_search", slug)
	}
	return m, err
}

// PutShared writes a shared note, as Put does for an agent's. Only people
// call it (the CLI); no tool does.
func (s *Store) PutShared(ctx context.Context, n Note) (Memory, bool, error) {
	n.Untrusted = false
	m, created, err := s.put(ctx, sharedKey, s.SharedDir(), n)
	if err == nil {
		s.EmbedPending(ctx, sharedKey)
	}
	return m, created, err
}

// ForgetShared moves a shared note to shared/notes/.trash/.
func (s *Store) ForgetShared(ctx context.Context, slug string) (string, error) {
	return s.forget(ctx, sharedKey, s.SharedDir(), slug)
}
