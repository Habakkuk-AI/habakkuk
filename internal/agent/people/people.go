// Package people says who a turn speaks with. An agent in a team chat talks
// to several people, so what it keeps about "the user" is kept per person:
// the owner's profile is the agent's USER.md, and everyone else's is
// people/<key>/USER.md in the agent's folder.
//
// The package is a leaf: the turn loop puts a Person on the turn's context
// (agent.WithPerson), and the memory tools, the prompt and anything built
// later on it (such as a person's own connections) read it back with From.
package people

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"regexp"
	"strings"
)

// OwnerKey is the Key of the owner: whoever the engine treats as the owner
// (listed by id in allow_from, paired, the CLI, the TUI, the dashboard). It
// is the same on every platform, so the owner has one profile.
const OwnerKey = "owner"

// Person is who sent the message a turn answers.
type Person struct {
	// Key names the person's memory, stable across sessions and restarts.
	// It is OwnerKey for the owner, KeyFor(...) for anyone else, and "" for
	// a guest's turn with no sender behind it (a schedule on an account
	// open to everyone), which has no profile at all.
	Key string
	// Owner is set when the engine treats the sender as the owner: not a
	// guest. A guest's turn never has it.
	Owner bool
	// Name is the display name the platform gave, or "".
	Name string
	// Where the person was seen: the channel type ("telegram", "slack"),
	// the channel account from the config, the platform workspace when
	// user ids are only unique inside one (a Slack team), and the
	// platform's user id. All "" for a turn started on this machine.
	Platform  string
	Account   string
	Workspace string
	ID        string
}

// Owner is the owner with no platform identity: the CLI, the TUI, a
// schedule, the board, an agent's delegated task.
func Owner() Person { return Person{Key: OwnerKey, Owner: true} }

// Anonymous is a guest's turn with no sender behind it. It has no profile.
func Anonymous() Person { return Person{} }

// HasProfile reports whether the person has a profile the agent may read
// and write.
func (p Person) HasProfile() bool { return p.Owner || ValidKey(p.Key) }

// Label names the person for the prompt and for people: the display name,
// else the platform id, else "the owner" or "someone".
func (p Person) Label() string {
	switch {
	case strings.TrimSpace(p.Name) != "":
		return strings.Join(strings.Fields(p.Name), " ")
	case p.Owner:
		return "the owner"
	case p.ID != "":
		return p.ID
	}
	return "someone"
}

type personKey struct{}

// With returns ctx carrying p.
func With(ctx context.Context, p Person) context.Context {
	return context.WithValue(ctx, personKey{}, p)
}

// From is the person ctx carries. With none, it is the owner (Owner()):
// only turns started on this machine and background work run without one.
// Callers that act for a guest must check the turn's policy too; the
// memory tools do.
func From(ctx context.Context) Person {
	if p, ok := ctx.Value(personKey{}).(Person); ok {
		return p
	}
	return Owner()
}

var (
	reJunk = regexp.MustCompile(`[^a-z0-9]+`)
	reKey  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,79}$`)
)

// KeyFor derives the Key of a person who is not the owner from where they
// were seen. It is a readable prefix (the platform and the id, lowercased,
// with anything but letters and digits made a hyphen) and a hash of the
// exact values, so ids that differ only in case or punctuation, or the
// same id on two accounts, never share a key. The result is safe as a
// folder name on every filesystem.
func KeyFor(platform, account, workspace, id string) string {
	sum := sha256.Sum256([]byte(platform + "\x00" + account + "\x00" + workspace + "\x00" + id))
	return slug(platform, "chat", 20) + "-" + slug(id, "user", 32) + "-" + hex.EncodeToString(sum[:5])
}

func slug(s, empty string, n int) string {
	s = strings.Trim(reJunk.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > n {
		s = strings.TrimRight(s[:n], "-")
	}
	if s == "" {
		return empty
	}
	return s
}

// ValidKey reports whether key can name a person who is not the owner: a
// folder name of lowercase letters, digits and hyphens, never OwnerKey.
func ValidKey(key string) bool {
	return key != OwnerKey && reKey.MatchString(key)
}

// Dir is the folder of a person who is not the owner, inside an agent's
// folder: <agentDir>/people/<key>. It is "" for the owner and for a key
// that is not valid.
func Dir(agentDir, key string) string {
	if !ValidKey(key) {
		return ""
	}
	return filepath.Join(agentDir, "people", key)
}

// ProfileFile is the name of a profile file.
const ProfileFile = "USER.md"

// ProfilePath is the profile of p in an agent's folder: USER.md for the
// owner, people/<key>/USER.md for anyone else, and "" for a person with no
// profile.
func ProfilePath(agentDir string, p Person) string {
	if p.Owner {
		return filepath.Join(agentDir, ProfileFile)
	}
	if d := Dir(agentDir, p.Key); d != "" {
		return filepath.Join(d, ProfileFile)
	}
	return ""
}

// ProfileName is how history and pins name a person's profile, relative to
// the agent's folder: "USER.md" for the owner, "people/<key>/USER.md" for
// anyone else.
func ProfileName(p Person) string {
	if p.Owner {
		return ProfileFile
	}
	return "people/" + p.Key + "/" + ProfileFile
}
