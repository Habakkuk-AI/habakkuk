package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/config"
	"github.com/habakkuk-ai/habakkuk/internal/llm/auth"
	"github.com/habakkuk-ai/habakkuk/internal/protocols/mcp/connect"
)

const mcpPeopleUsage = `usage: hk mcp people NAME
  Lists who has connected their own account to the MCP server NAME
  (accounts: person), for each agent: their key, name, where they
  connected from, when, and when the connection was last used`

const mcpDisconnectUsage = `usage: hk mcp disconnect NAME -person KEY [-agent AGENT]
  Forgets a person's own sign-in to the MCP server NAME and revokes it
  where the server can. Without -agent it does so for every agent;
  hk mcp people NAME lists the keys`

// personServer checks NAME is a server people connect to.
func personServer(home, name string) error {
	cfg, err := config.Load(home)
	if err != nil {
		return err
	}
	s := cfg.MCP[name]
	switch {
	case s == nil:
		return fmt.Errorf("no MCP server %q in config.yaml", name)
	case !s.PerPerson():
		return fmt.Errorf("MCP server %s uses one account for everyone (accounts: agent); people do not connect to it", name)
	}
	return nil
}

func mcpPeopleCmd(home string, args []string) error {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return errors.New(mcpPeopleUsage)
	}
	if err := personServer(home, args[0]); err != nil {
		return err
	}
	return listPeople(os.Stdout, auth.NewPeopleStore(home, auth.NewStore(home)), args[0])
}

// listPeople prints who connected a server. It never prints a token.
func listPeople(w io.Writer, ps *auth.PeopleStore, server string) error {
	agents, err := ps.Agents()
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	n := 0
	for _, agentName := range agents {
		logins, err := ps.Logins(agentName, server)
		if err != nil {
			return err
		}
		for _, key := range slices.Sorted(maps.Keys(logins)) {
			if n == 0 {
				fmt.Fprintln(tw, "AGENT\tPERSON\tNAME\tFROM\tCONNECTED\tLAST USED")
			}
			n++
			l := logins[key]
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", agentName, key, orDash(l.Name), orDash(l.Platform), when(l.ConnectedAt), when(l.LastUsed))
		}
	}
	if n == 0 {
		fmt.Fprintf(w, "nobody has connected %s with their own account yet\n", server)
		return nil
	}
	return tw.Flush()
}

func when(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Local().Format("2006-01-02 15:04")
}

func mcpDisconnectCmd(ctx context.Context, home string, args []string) error {
	fs := flag.NewFlagSet("mcp disconnect", flag.ContinueOnError)
	person := fs.String("person", "", "the person's key (hk mcp people NAME)")
	agentName := fs.String("agent", "", "only this agent's connection")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, mcpDisconnectUsage) }
	var name string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") { // NAME first, flags after
		name, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if name == "" && fs.NArg() == 1 {
		name = fs.Arg(0)
	} else if fs.NArg() != 0 {
		return errors.New(mcpDisconnectUsage)
	}
	if name == "" || *person == "" {
		return errors.New(mcpDisconnectUsage)
	}
	if err := personServer(home, name); err != nil {
		return err
	}
	return disconnectPerson(ctx, os.Stdout, auth.NewPeopleStore(home, auth.NewStore(home)), name, *person, *agentName)
}

func disconnectPerson(ctx context.Context, w io.Writer, ps *auth.PeopleStore, server, key, only string) error {
	agents, err := ps.Agents()
	if err != nil {
		return err
	}
	if only != "" {
		agents = []string{only}
	}
	n := 0
	for _, agentName := range agents {
		old, found, err := ps.Delete(ctx, agentName, server, key)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		n++
		switch err := ps.Auth.RevokeMCP(ctx, old.Entry); {
		case err == nil:
			fmt.Fprintf(w, "%s: forgot %s's sign-in to %s, and the server revoked it\n", agentName, key, server)
		case errors.Is(err, auth.ErrNoRevocation):
			fmt.Fprintf(w, "%s: forgot %s's sign-in to %s; the server cannot revoke it from here, so they should remove Habakkuk from their connected apps there\n", agentName, key, server)
		default:
			fmt.Fprintf(w, "%s: forgot %s's sign-in to %s, but revoking it failed (%v)\n", agentName, key, server, err)
		}
	}
	if n == 0 {
		fmt.Fprintf(w, "%s has no sign-in to %s\n", key, server)
	}
	return nil
}

// peopleSignInDoctor checks that people can sign in to servers with
// accounts: person: their sign-in comes back to <public_url>/oauth/callback.
func peopleSignInDoctor(cfg *config.Config, w io.Writer) int {
	var names []string
	for _, name := range slices.Sorted(maps.Keys(cfg.MCP)) {
		if cfg.MCP[name].PerPerson() {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return 0
	}
	if cfg.HTTP == nil || cfg.HTTP.PublicURL == "" {
		fmt.Fprintf(w, "mcp people's sign-ins: no callback URL for %s (accounts: person); people can only sign in where a server offers the device flow. "+
			"fix: add an http section with public_url, the address the internet reaches this server at\n", strings.Join(names, ", "))
		return 1
	}
	fmt.Fprintf(w, "mcp people's sign-ins: callback %s (register it as the redirect URI on servers that need a client_id)\n", connect.CallbackURL(cfg.HTTP.PublicURL))
	return 0
}
