//go:build linux

package egress

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

const jailSupported = true

// wrapJail rewrites cmd so it runs inside new user, network and mount
// namespaces through this binary's jail action, which brings up loopback,
// hides the sockets in hide, starts the relay to socket on
// 127.0.0.1:RelayPort and then runs the original program as the original
// user. Needs no root: the kernel must allow unprivileged user namespaces.
func wrapJail(cmd *exec.Cmd, self, socket string, hide []string) {
	args := []string{self, HelperArg, "jail", "-socket", socket,
		"-uid", strconv.Itoa(os.Getuid()), "-gid", strconv.Itoa(os.Getgid())}
	for _, h := range hide {
		args = append(args, "-hide", h)
	}
	args = append(append(args, "--", cmd.Path), cmd.Args[1:]...)
	cmd.Path, cmd.Args, cmd.Err = self, args, nil
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	a := cmd.SysProcAttr
	a.Cloneflags |= syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET | syscall.CLONE_NEWNS
	a.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}}
	a.GidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}
	a.GidMappingsEnableSetgroups = false
}

type multiFlag []string

func (m *multiFlag) String() string     { return fmt.Sprint(*m) }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

// runJail is the jail action, running as root of a fresh user namespace
// that owns a fresh network and mount namespace.
func runJail(args []string) int {
	fs := flag.NewFlagSet("jail", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	socket := fs.String("socket", "", "the proxy's unix socket")
	uid := fs.Int("uid", -1, "the user to run as")
	gid := fs.Int("gid", -1, "the group to run as")
	var hide multiFlag
	fs.Var(&hide, "hide", "a socket or folder to hide")
	if err := fs.Parse(args); err != nil || fs.NArg() == 0 || *uid < 0 || *gid < 0 {
		fmt.Fprintln(os.Stderr, "habakkuk egress: bad jail arguments")
		return 125
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(os.Stderr, "habakkuk egress: "+format+"\n", a...)
		return 125
	}
	if err := loopbackUp(); err != nil {
		return fail("cannot bring up loopback in the command's network namespace: %v", err)
	}
	if err := hidePaths(hide); err != nil {
		return fail("%v", err)
	}
	if *socket != "" {
		l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(RelayPort)))
		if err != nil {
			return fail("cannot start the relay: %v", err)
		}
		go func() { _ = Relay(l, *socket) }()
	}
	rest := fs.Args()
	child := &exec.Cmd{Path: rest[0], Args: rest, Env: os.Environ(),
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}
	// A user namespace inside ours maps the original user back, so the
	// command sees its own uid and has no capabilities over the network
	// or the mounts.
	child.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: *uid, HostID: 0, Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: *gid, HostID: 0, Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT)
	if err := child.Start(); err != nil {
		var ee *exec.Error
		if errors.As(err, &ee) {
			return fail("%v", err)
		}
		return fail("cannot start the command: %v", err)
	}
	go func() {
		for s := range sigs {
			_ = child.Process.Signal(s)
		}
	}()
	err := child.Wait()
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return exit.ExitCode()
	}
	return fail("%v", err)
}

// loopbackUp sets the up flag on lo, which a new network namespace starts
// without.
func loopbackUp() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	ifr, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr); err != nil {
		return err
	}
	ifr.SetUint16(ifr.Uint16() | unix.IFF_UP)
	return unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr)
}

// hidePaths covers each existing folder with an empty tmpfs and each other
// file (a socket) with /dev/null, in the jail's own mount namespace, so the
// command cannot ask a local service that has a network to connect for it.
// A path that exists and cannot be hidden is an error: the jail fails
// closed.
func hidePaths(paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("cannot make the mounts private: %w", err)
	}
	seen := map[string]bool{}
	for _, p := range paths {
		real, err := filepath.EvalSymlinks(p)
		if err != nil || seen[real] {
			continue // absent: nothing to hide
		}
		seen[real] = true
		info, err := os.Stat(real)
		if err != nil {
			continue
		}
		if info.IsDir() {
			err = unix.Mount("tmpfs", real, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "mode=0700,size=64k")
		} else {
			err = unix.Mount("/dev/null", real, "", unix.MS_BIND, "")
		}
		if err != nil {
			return fmt.Errorf("cannot hide %s: %w", real, err)
		}
	}
	return nil
}
