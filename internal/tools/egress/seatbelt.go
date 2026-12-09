package egress

import (
	"fmt"
	"os/exec"
	"strings"
)

// sandboxExec is macOS's sandbox runner. Apple marks it deprecated but
// ships it, and it needs no privileges.
const sandboxExec = "/usr/bin/sandbox-exec"

// SeatbeltProfile is the macOS sandbox profile for a command whose only
// way out is the proxy on 127.0.0.1:port. Everything else is as usual;
// the network is closed except for listening on loopback (local servers
// keep working) and, with private, connecting to loopback. Closing the
// network also closes Unix sockets, which covers the DNS resolver, the
// Docker socket and other local services that could connect for the
// command.
//
// deny lists folders the command may not read at all: other agents'
// egress folders, whose tokens would open their wider allowlists.
func SeatbeltProfile(port int, private bool, deny ...string) string {
	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n(deny network*)\n")
	for _, d := range deny {
		fmt.Fprintf(&b, "(deny file-read* file-write* (subpath %s))\n", sbString(d))
	}
	b.WriteString("(allow network-bind network-inbound (local ip \"localhost:*\"))\n")
	fmt.Fprintf(&b, "(allow network-outbound (remote ip \"localhost:%d\"))\n", port)
	if private {
		b.WriteString("(allow network-outbound (remote ip \"localhost:*\"))\n")
	}
	return b.String()
}

// sbString quotes s as a sandbox profile string.
func sbString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// wrapSeatbelt rewrites cmd to run under sandbox-exec with the profile.
func wrapSeatbelt(cmd *exec.Cmd, port int, private bool, deny []string) {
	args := append([]string{"sandbox-exec", "-p", SeatbeltProfile(port, private, deny...), cmd.Path}, cmd.Args[1:]...)
	cmd.Path, cmd.Args, cmd.Err = sandboxExec, args, nil
}
