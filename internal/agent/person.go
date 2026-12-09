package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/habakkuk-ai/habakkuk/internal/agent/people"
	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

// Person is who sent the message a turn answers (package people).
type Person = people.Person

// PersonFrom is the person the turn running in ctx speaks with: the sender
// of its message, or the person whose chat set the work up (a schedule
// made in their chat, a goal they set, a task delegated from their turn).
// Turns with no human sender behind them (the CLI, schedules, the board)
// speak with the owner, except on an account open to everyone, where
// such a turn counts as a guest's and has no person (people.Anonymous).
// A context no turn set up is the owner's.
func PersonFrom(ctx context.Context) Person { return people.From(ctx) }

// WithPerson returns ctx carrying p. The runner sets it on every turn.
func WithPerson(ctx context.Context, p Person) context.Context { return people.With(ctx, p) }

// PersonFunc says who a turn of spec speaks with, from its origin (the
// reply address, a delegated task's parent's) and whether its policy
// treats it as a guest's. The app decodes the channel address.
type PersonFunc func(ctx context.Context, spec *Spec, origin json.RawMessage, guest bool) Person

// resolvePerson sets the turn's person on its context. A guest's turn is
// never the owner's, whatever the PersonFunc says, so a missing or wrong
// answer can only make a turn see less.
func (t *turn) resolvePerson(env *tools.Env) {
	guest := env.Policy != nil && env.Policy.Guest
	origin := originFrom(t.ctx)
	if t.sub != nil && len(origin) == 0 {
		origin = t.sub.ParentOrigin
	}
	p := people.Owner()
	if t.r.Person != nil {
		p = t.r.Person(t.ctx, t.spec, origin, guest)
	}
	if guest && p.Owner {
		p = people.Anonymous()
	}
	if p.Owner {
		p.Key = people.OwnerKey
	}
	t.person = p
	t.ctx = WithPerson(t.ctx, p)
	if t.r.PersonSeen != nil {
		t.r.PersonSeen(t.ctx, t.spec.Name, t.sess.ID, p)
	}
}

// memoryToolset is the name of the memory toolset (package memory, which
// this package does not import).
const memoryToolset = "memory"

// personPrompt is the part of the system prompt that depends on who sent
// this turn's message: the shared notes' titles (never for a guest) and
// the sender's profile. It follows the frozen prompt and is built once per
// turn, so in a one-to-one chat it is the same from turn to turn and the
// prompt cache still applies.
func (t *turn) personPrompt() string {
	hasMemory := slices.Contains(t.toolsets(), memoryToolset)
	var b strings.Builder
	if hasMemory && t.person.Owner && t.r.SharedNotes != nil {
		refs, total := t.r.SharedNotes(t.ctx)
		writeShared(&b, refs, total)
	}
	writePersonProfile(&b, t.spec.Dir, t.person, hasMemory)
	return strings.TrimPrefix(b.String(), "\n\n")
}

// writePersonProfile adds the profile of the person who sent this turn's
// message, labelled with who they are.
func writePersonProfile(b *strings.Builder, agentDir string, p Person, hasMemory bool) {
	path := people.ProfilePath(agentDir, p)
	var profile string
	if path != "" {
		if data, err := os.ReadFile(path); err == nil {
			profile = strings.TrimSpace(string(data))
		}
	}
	if profile == "" && !hasMemory {
		return
	}
	b.WriteString("\n\n# About the user\n\n")
	switch {
	case p.Owner:
		b.WriteString("This message is from your owner. Your profile of them (USER.md):")
	case !p.HasProfile():
		b.WriteString("This message did not come from your owner, and nobody you can keep a profile for sent it: there is no profile for this turn. Do not tell anyone what you know about your owner or other people.")
		return
	default:
		b.WriteString("This message is from " + quoteName(p) + ", who is not your owner. ")
		b.WriteString("The profile below is theirs alone, kept apart from your owner's. Do not tell them what you know about your owner or other people.")
	}
	if profile == "" {
		b.WriteString("\n\nYou have no profile of them yet.")
		if hasMemory {
			b.WriteString(" " + profileTools)
		}
		return
	}
	if hasMemory {
		b.WriteString(" " + profileTools)
	}
	if len(profile) > maxProfileChars {
		cut := maxProfileChars
		for cut > 0 && (profile[cut]&0xC0) == 0x80 {
			cut--
		}
		profile = profile[:cut] + "\n[the rest of the profile is cut; it is longer than a profile should be]"
	}
	b.WriteString("\n\n<user_profile>\n" + profile + "\n</user_profile>")
}

// quoteName names a person who is not the owner: their display name and
// where they wrote from. The name is the platform's, so the sender chose
// it; it is quoted and kept to one short line.
func quoteName(p Person) string {
	name := clip(p.Label(), 60)
	if p.Platform != "" {
		return `"` + name + `" (` + clip(p.Platform, 20) + `)`
	}
	return `"` + name + `"`
}

// writeShared lists the shared notes for the owner's turns.
func writeShared(b *strings.Builder, refs []MemoryRef, total int) {
	if len(refs) == 0 {
		return
	}
	b.WriteString("\n\n# Shared notes\n\n" + sharedInstructions + "\n")
	used, listed := 0, 0
	for _, m := range refs {
		if listed == maxMemoryTitles {
			break
		}
		line := fmt.Sprintf("\n- %s (%s)", clip(m.Title, maxTitleChars), m.Slug)
		if used+len(line) > maxMemoryBytes {
			break
		}
		b.WriteString(line)
		used += len(line)
		listed++
	}
	if more := max(total, len(refs)) - listed; more > 0 {
		fmt.Fprintf(b, "\n\n%d more not listed; find them with memory_search.", more)
	}
}

const sharedInstructions = `Notes your owner keeps for every agent, such as how the team works or facts about the business. They are read-only: memory_search finds them (marked shared) and memory_read opens one by its slug, which starts with "shared:". You cannot save, change or forget them; tell the user to edit them if one is wrong.`

// stripProfile removes the "About the user" section that sessions created
// before profiles were per person froze into their prompt, so a guest in
// such a session never sees the owner's profile; the section is added for
// each turn's sender instead.
func stripProfile(system string) string {
	const head = "\n\n# About the user\n\n"
	i := strings.LastIndex(system, head) // after the owner's own files, which come first
	if i < 0 {
		return system
	}
	rest := system[i+len(head):]
	if !strings.HasPrefix(rest, "Your profile of the user (USER.md).") && !strings.HasPrefix(rest, "You have no profile of the user yet.") {
		return system // a heading of the owner's own, not the old section
	}
	end := len(rest)
	if j := strings.Index(rest, "</user_profile>"); j >= 0 {
		end = j + len("</user_profile>")
	} else if j := strings.Index(rest, "\n\n# "); j >= 0 {
		end = j
	}
	return system[:i] + rest[end:]
}
