package memory

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/agent/people"
	"github.com/habakkuk-ai/habakkuk/internal/core/store"
)

// People: an agent keeps a profile of each person it talks to. The owner's
// is USER.md; everyone else's is people/<key>/USER.md, beside a small
// person.json that says who they are and when the agent last heard from
// them. memory.db records which people spoke in each session, so the
// background review writes a profile only from a session where that
// person was the only one talking.

// personFile is the metadata beside a person's profile.
const personFile = "person.json"

// seenEvery is how often a person's last-seen time is written while they
// keep talking.
const seenEvery = 10 * time.Minute

// PersonInfo is what the people list shows about one person.
type PersonInfo struct {
	Key       string    `json:"key"`
	Name      string    `json:"name,omitempty"`
	Platform  string    `json:"platform,omitempty"`
	Account   string    `json:"account,omitempty"`
	Workspace string    `json:"workspace,omitempty"`
	ID        string    `json:"id,omitempty"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
	// Owner and Size are not stored: the owner's row comes from USER.md,
	// and Size is the profile's size in bytes.
	Owner bool  `json:"-"`
	Size  int64 `json:"-"`
}

// Person is the people.Person this record describes.
func (i PersonInfo) Person() people.Person {
	if i.Owner {
		return people.Owner()
	}
	return people.Person{Key: i.Key, Name: i.Name, Platform: i.Platform, Account: i.Account, Workspace: i.Workspace, ID: i.ID}
}

// SeePerson records that p spoke in a session of agent: which people each
// session had, for the review, and, for anyone but the owner, their name
// and when they were first and last seen. Errors are only logged: a turn
// never fails over bookkeeping.
func (s *Store) SeePerson(ctx context.Context, agent, sessionID string, p people.Person) {
	if _, err := s.dir(agent); err != nil {
		return
	}
	now := s.now().UTC().Truncate(time.Second)
	key := p.Key
	if p.Owner {
		key = people.OwnerKey
	} else if !people.ValidKey(key) {
		key = "" // a guest's turn with no sender
	}
	if sessionID != "" {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO session_people (session, person, agent, first, last) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (session, person) DO UPDATE SET last = excluded.last WHERE session_people.last < excluded.last - 60`,
			sessionID, key, agent, now.Unix(), now.Unix()); err != nil {
			s.log.Warn("record session person failed", "agent", agent, "session", sessionID, "err", err)
		}
	}
	if p.Owner || !people.ValidKey(p.Key) {
		return
	}
	if err := s.touchPerson(agent, p, now); err != nil {
		s.log.Warn("record person failed", "agent", agent, "person", p.Key, "err", err)
	}
}

// touchPerson writes person.json when it is missing, the name changed or
// the last-seen time is older than seenEvery.
func (s *Store) touchPerson(agent string, p people.Person, now time.Time) error {
	dir := people.Dir(s.AgentDir(agent), p.Key)
	path := filepath.Join(dir, personFile)
	s.mu.Lock()
	defer s.mu.Unlock()
	info, err := readPerson(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		info = PersonInfo{Key: p.Key, FirstSeen: now}
	case err != nil:
		return err
	case info.Name == p.Name && now.Sub(info.LastSeen) < seenEvery:
		return nil
	}
	info.Key, info.Platform, info.Account, info.Workspace, info.ID = p.Key, p.Platform, p.Account, p.Workspace, p.ID
	if p.Name != "" {
		info.Name = p.Name
	}
	info.LastSeen = now
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return store.WriteFileAtomic(path, append(data, '\n'), 0o600)
}

func readPerson(path string) (PersonInfo, error) {
	var info PersonInfo
	data, err := os.ReadFile(path)
	if err != nil {
		return info, err
	}
	err = json.Unmarshal(data, &info)
	return info, err
}

// People lists the people an agent keeps a profile of: the owner first,
// then everyone else, most recently seen first. A folder under people/
// with a profile but no person.json (written by hand) is listed by its
// key alone.
func (s *Store) People(agent string) ([]PersonInfo, error) {
	if _, err := s.dir(agent); err != nil {
		return nil, err
	}
	owner := PersonInfo{Key: people.OwnerKey, Owner: true}
	if st, err := os.Stat(s.ProfilePath(agent)); err == nil {
		owner.Size, owner.LastSeen = st.Size(), st.ModTime().UTC()
	}
	out := []PersonInfo{owner}
	root := filepath.Join(s.AgentDir(agent), "people")
	entries, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var others []PersonInfo
	for _, e := range entries {
		if !e.IsDir() || !people.ValidKey(e.Name()) {
			continue
		}
		info, err := readPerson(filepath.Join(root, e.Name(), personFile))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.log.Warn("unreadable person record", "agent", agent, "person", e.Name(), "err", err)
		}
		info.Key = e.Name() // the folder names the person, whatever the file says
		if st, err := os.Stat(filepath.Join(root, e.Name(), people.ProfileFile)); err == nil {
			info.Size = st.Size()
			if info.LastSeen.IsZero() {
				info.LastSeen = st.ModTime().UTC()
			}
		}
		others = append(others, info)
	}
	slices.SortFunc(others, func(a, b PersonInfo) int {
		if c := b.LastSeen.Compare(a.LastSeen); c != 0 {
			return c
		}
		return strings.Compare(a.Key, b.Key)
	})
	return append(out, others...), nil
}

// FindPerson finds one person an agent keeps a profile of by key, or by a
// prefix of a key that only one person's key starts with. "owner" (or "")
// is the owner.
func (s *Store) FindPerson(agent, key string) (PersonInfo, error) {
	key = strings.TrimSpace(key)
	list, err := s.People(agent)
	if err != nil {
		return PersonInfo{}, err
	}
	if key == "" || key == people.OwnerKey {
		return list[0], nil
	}
	var found []PersonInfo
	for _, p := range list[1:] {
		if p.Key == key {
			return p, nil
		}
		if strings.HasPrefix(p.Key, key) {
			found = append(found, p)
		}
	}
	switch len(found) {
	case 0:
		return PersonInfo{}, errors.New("no person " + key + "; hk memory people lists them")
	case 1:
		return found[0], nil
	}
	return PersonInfo{}, errors.New("several people's keys start with " + key + "; give more of the key")
}

// SessionPerson is one person who spoke in a session.
type SessionPerson struct {
	Key   string // people.OwnerKey, another person's key, or "" for a guest's turn with no sender
	First time.Time
	Last  time.Time
}

// SessionPeople lists who spoke in a session, by the turns the runner
// recorded (SeePerson), in the order they first spoke.
func (s *Store) SessionPeople(ctx context.Context, sessionID string) ([]SessionPerson, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT person, first, last FROM session_people WHERE session = ? ORDER BY first, person`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionPerson
	for rows.Next() {
		var p SessionPerson
		var first, last int64
		if err := rows.Scan(&p.Key, &first, &last); err != nil {
			return nil, err
		}
		p.First, p.Last = time.Unix(first, 0).UTC(), time.Unix(last, 0).UTC()
		out = append(out, p)
	}
	return out, rows.Err()
}
