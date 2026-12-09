package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/habakkuk-ai/habakkuk/internal/knowledge/memory"
)

const memorySharedUsage = `  hk memory shared [search QUERY | show SLUG | add [-tags a,b] TITLE [TEXT] | rm SLUG]
    (shared notes every agent can read; add reads TEXT from standard input when it is left out)`

// memoryProfileCmd prints one profile an agent keeps: the owner's USER.md
// by default, or another person's with -person KEY (a unique prefix will
// do), and the file to edit.
func memoryProfileCmd(mem *memory.Store, agentName string, args []string) error {
	fs := flag.NewFlagSet("memory profile", flag.ContinueOnError)
	key := fs.String("person", "", "the person whose profile to show (hk memory people lists them); default the owner")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: hk memory profile [-person KEY]")
	}
	info, err := mem.FindPerson(agentName, *key)
	if err != nil {
		return err
	}
	who := info.Person()
	path, err := mem.ProfilePathOf(agentName, who)
	if err != nil {
		return err
	}
	text, err := mem.ProfileOf(agentName, who)
	if err != nil {
		return err
	}
	label := "the owner"
	if !info.Owner {
		label = personLabel(info)
	}
	if text == "" {
		fmt.Printf("agent %s has no profile of %s yet (%s)\n", agentName, label, path)
		return nil
	}
	fmt.Printf("%s\n\nprofile of %s; file: %s\n", text, label, path)
	return nil
}

// memoryPeopleCmd lists the people an agent keeps a profile of.
func memoryPeopleCmd(mem *memory.Store, agentName string) error {
	list, err := mem.People(agentName)
	if err != nil {
		return err
	}
	fmt.Printf("%-40s  %-20s  %-10s  %-16s  %s\n", "KEY", "NAME", "PLATFORM", "LAST SEEN", "SIZE")
	for _, p := range list {
		name, platform, seen := p.Name, p.Platform, "-"
		if p.Owner {
			name, platform = "(owner)", "any"
		}
		if !p.LastSeen.IsZero() {
			seen = p.LastSeen.Local().Format("2006-01-02 15:04")
		}
		fmt.Printf("%-40s  %-20s  %-10s  %-16s  %d B\n", p.Key, clipCell(orDash(strings.TrimSpace(name)), 20), clipCell(orDash(platform), 10), seen, p.Size)
	}
	if len(list) == 1 {
		fmt.Printf("nobody but the owner yet; others appear after their first message (%s)\n", filepath.Join(mem.AgentDir(agentName), "people"))
	}
	return nil
}

// memorySharedCmd lists, searches, shows, adds and removes shared notes.
func memorySharedCmd(ctx context.Context, mem *memory.Store, args []string, limit int) error {
	usage := errors.New("usage:\n" + memorySharedUsage)
	if len(args) == 0 {
		list, total, err := mem.RecentShared(ctx, limit)
		if err != nil {
			return err
		}
		if total == 0 {
			fmt.Printf("no shared notes yet (%s); add one with hk memory shared add TITLE TEXT\n", mem.SharedDir())
			return nil
		}
		for _, e := range list {
			fmt.Printf("%s  %-32s  %s%s%s\n", e.Updated.Format("2006-01-02"), e.Slug, e.Title, tagSuffix(e.Tags), untrustedSuffix(e.Untrusted))
		}
		if total > len(list) {
			fmt.Printf("(%d of %d shown)\n", len(list), total)
		}
		return nil
	}
	switch args[0] {
	case "search":
		if len(args) < 2 {
			return usage
		}
		hits, err := mem.SearchShared(ctx, strings.Join(args[1:], " "), nil, limit)
		if err != nil {
			return err
		}
		if len(hits) == 0 {
			fmt.Println("no shared notes match")
		}
		for _, h := range hits {
			fmt.Printf("%s  %s%s\n    %s\n", h.Slug, h.Title, tagSuffix(h.Tags), h.Snippet)
		}
	case "show":
		if len(args) != 2 {
			return usage
		}
		m, err := mem.ReadShared(ctx, strings.TrimPrefix(args[1], memory.SharedPrefix))
		if err != nil {
			return err
		}
		fmt.Printf("%s\n\nfile: %s\n", memory.FormatNote(m), filepath.Join(mem.SharedDir(), m.Slug+".md"))
	case "add":
		fs := flag.NewFlagSet("memory shared add", flag.ContinueOnError)
		tags := fs.String("tags", "", "comma-separated tags")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return usage
		}
		text := strings.Join(fs.Args()[1:], " ")
		if strings.TrimSpace(text) == "" {
			data, err := io.ReadAll(io.LimitReader(os.Stdin, memory.MaxContent+1))
			if err != nil {
				return err
			}
			text = string(data)
		}
		var tagList []string
		if *tags != "" {
			tagList = strings.Split(*tags, ",")
		}
		m, created, err := mem.PutShared(ctx, memory.Note{Title: fs.Arg(0), Content: text, Tags: tagList, Source: memory.SourceUser})
		if err != nil {
			return err
		}
		verb := "updated"
		if created {
			verb = "added"
		}
		fmt.Printf("%s shared note %q (slug %s%s); file: %s\n", verb, m.Title, memory.SharedPrefix, m.Slug, filepath.Join(mem.SharedDir(), m.Slug+".md"))
	case "rm", "forget":
		if len(args) != 2 {
			return usage
		}
		slug := strings.TrimPrefix(args[1], memory.SharedPrefix)
		dst, err := mem.ForgetShared(ctx, slug)
		if err != nil {
			return err
		}
		fmt.Printf("removed shared note %s; moved to %s\n", slug, dst)
	default:
		return usage
	}
	return nil
}

func personLabel(p memory.PersonInfo) string {
	parts := []string{p.Key}
	if p.Name != "" {
		parts = append(parts, fmt.Sprintf("%q", p.Name))
	}
	if p.Platform != "" {
		parts = append(parts, "on "+p.Platform)
	}
	return strings.Join(parts, " ")
}

// clipCell keeps a table cell to n runes.
func clipCell(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "~"
	}
	return s
}
