//go:build !linux

package egress

import (
	"fmt"
	"os"
	"os/exec"
)

const jailSupported = false

func wrapJail(*exec.Cmd, string, string, []string) {}

func runJail([]string) int {
	fmt.Fprintln(os.Stderr, "habakkuk egress: network namespaces exist only on Linux")
	return 125
}
