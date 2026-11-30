package tools

import "fmt"

// Guests read only inside the workspace.
//
// A guest is someone the owner did not vouch for: a sender let in by
// allow_from "*", such as a colleague in a shared Slack channel. Their
// turns never get the shell, the computer or writes outside the workspace
// (policy.go), but reading used to be open everywhere, so a guest could ask
// the agent to open the owner's files, other agents' work or the home with
// its .env, and get the answer in the chat. A guest's reads now stay inside
// the agent's workspace once links are followed, and so does what a guest
// can learn from background processes the owner started.
//
// Memory and past sessions are kept per agent, not per sender, so a guest
// still reads what the agent remembers. Give the people you share a channel
// with their own agent, with its own workspace and memory, and route their
// channels to it (docs/deploy/security.md).

// ReadPath resolves a path a tool is about to read. For the owner it is
// Resolve. For a guest the path must lie inside the workspace once its
// links are followed, and the real path is returned so a link swapped in
// after the check cannot lead the read elsewhere.
func (e *Env) ReadPath(p string) (string, error) {
	abs := e.Resolve(p)
	if !e.guest() {
		return abs, nil
	}
	if e.Workspace == "" {
		return "", fmt.Errorf("%w: this agent has no workspace, and a message from someone other than the owner can read only files in it", ErrDenied)
	}
	real, ok := realPath(abs)
	ws, wok := realPath(e.Workspace)
	if !wok {
		ws = e.Workspace
	}
	if !ok || !underAny([]string{ws}, real) {
		return "", fmt.Errorf("%w: %s is outside the workspace, and this message is not from the owner, so it can read only files in the workspace; tell the user the owner has to look at it", ErrDenied, p)
	}
	return real, nil
}

// guestProcesses refuses a guest a look at background processes: they run
// for the owner, and their output is the owner's.
func guestProcesses(env *Env) error {
	if env.guest() {
		return fmt.Errorf("%w: background processes are not available to messages from people other than the owner", ErrDenied)
	}
	return nil
}

func (e *Env) guest() bool { return e.Policy != nil && e.Policy.Guest }
