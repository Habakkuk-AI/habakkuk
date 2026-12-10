package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/habakkuk-ai/habakkuk/internal/tools"
)

// DefaultImage is used when an agent's docker sandbox names no image. It has
// bash and setsid, which the command wrapper uses.
const DefaultImage = "debian:stable-slim"

// Docker runs an agent's commands in one long-lived container per agent,
// started on first use with the workspace bind-mounted at the same path, so
// file tools and commands see the same files at the same paths. The
// container is labelled with a hash of its settings and recreated when they
// change; otherwise it outlives Habakkuk and is reused.
type Docker struct {
	Agent     string
	Workspace string
	Image     string
	Network   bool   // false runs with --network none
	CPUs      string // --cpus, e.g. "2"
	Memory    string // --memory, e.g. "2g"
	User      string // --user, e.g. "501:20"; "" keeps the image's user
	Bin       string // the docker CLI; default "docker"
	// Egress, when set, keeps the container's outbound connections to an
	// egress proxy (see DockerEgress).
	Egress *DockerEgress

	mu      sync.Mutex
	checked time.Time // when the container was last seen running
	relayOK bool      // the relay binary was checked against the engine

	relayMu    sync.Mutex
	relay      *relayProc
	relayOther time.Time // when another process's relay was last found serving
}

// relayProc is a running `docker exec` of the egress relay.
type relayProc struct {
	cmd  *exec.Cmd
	in   *os.File // the relay's standard input; closing it stops the relay
	done chan struct{}
}

// DockerEgress keeps a container's outbound connections to an egress proxy
// in Habakkuk. The relay binary is mounted read-only in the container and
// run with `docker exec -i`: it listens on 127.0.0.1:Port inside the
// container and carries each connection over that exec's input and output
// to Serve, here. That works with an engine in a virtual machine too, and
// with Isolate the container has no network at all, so the relay is its
// only way out.
type DockerEgress struct {
	Relay   string // a Linux habakkuk binary for the engine's architecture
	Port    int
	Isolate bool
	// Env returns the proxy variables for one command (KEY=VALUE).
	Env func(ctx context.Context) ([]string, error)
	// Serve is the host side of the relay: it reads the relay's output
	// from r and writes its input to w until r ends, calling ready once the
	// relay listens.
	Serve func(r io.Reader, w io.Writer, ready func()) error
}

// EgressRelayPath is where the relay binary is mounted in the container.
const EgressRelayPath = "/.habakkuk/relay"

// relayInUse is the relay's exit code when another Habakkuk process's relay
// already listens in the container.
const relayInUse = 3

func (d *Docker) Remote() bool     { return false }
func (d *Docker) Describe() string { return "docker container " + d.Container() }

func (d *Docker) bin() string {
	if d.Bin != "" {
		return d.Bin
	}
	return "docker"
}

var unsafeName = regexp.MustCompile(`[^a-zA-Z0-9_.-]`)

// Container is the container's name.
func (d *Docker) Container() string {
	return "habakkuk-" + unsafeName.ReplaceAllString(d.Agent, "_")
}

func (d *Docker) image() string {
	if d.Image != "" {
		return d.Image
	}
	return DefaultImage
}

// ConfigHash identifies the settings the container was created with.
func (d *Docker) ConfigHash() string {
	parts := []string{d.image(), fmt.Sprint(d.Network), d.CPUs, d.Memory, d.User, d.Workspace}
	if e := d.Egress; e != nil {
		parts = append(parts, "egress", e.Relay, fmt.Sprint(e.Port), fmt.Sprint(e.Isolate))
	}
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:6])
}

// RunArgs are the arguments that create the container.
func (d *Docker) RunArgs() []string {
	args := []string{"run", "-d", "--name", d.Container(), "--init",
		"--label", "habakkuk.agent=" + d.Agent, "--label", "habakkuk.config=" + d.ConfigHash(),
		"-v", d.Workspace + ":" + d.containerPath(d.Workspace), "-w", d.containerPath(d.Workspace), "-e", "HOME=/tmp"}
	if !d.Network || d.Egress != nil && d.Egress.Isolate {
		args = append(args, "--network", "none")
	}
	if d.CPUs != "" {
		args = append(args, "--cpus", d.CPUs)
	}
	if d.Memory != "" {
		args = append(args, "--memory", d.Memory)
	}
	if d.User != "" {
		args = append(args, "--user", d.User)
	}
	if e := d.Egress; e != nil {
		args = append(args, "-v", e.Relay+":"+EgressRelayPath+":ro")
	}
	return append(args, d.image(), "sleep", "infinity")
}

// ExecArgs are the arguments that run script in dir inside the container.
// env names variables the command gets from the docker CLI's own
// environment (so their values never appear in a process list).
func (d *Docker) ExecArgs(script, dir, pidfile string, stdin bool, env ...string) []string {
	args := []string{"exec"}
	if stdin {
		args = append(args, "-i")
	}
	for _, k := range env {
		args = append(args, "-e", k)
	}
	return append(args, "-w", d.containerPath(dir), d.Container(), "sh", "-c", wrapper(pidfile, script))
}

// containerWorkspace is where a Windows workspace is mounted: Linux
// containers cannot use a C:\ path, so the same-path mount only works on
// Unix hosts.
const containerWorkspace = "/workspace"

// containerPath maps a host path to the container: unchanged on Unix, and
// under /workspace on Windows for paths inside the workspace.
func (d *Docker) containerPath(p string) string { return d.containerPathFor(runtime.GOOS, p) }

func (d *Docker) containerPathFor(goos, p string) string {
	if goos != "windows" {
		return p
	}
	rel, err := filepath.Rel(d.Workspace, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return p
	}
	return path.Join(containerWorkspace, filepath.ToSlash(rel))
}

// KillArgs are the arguments that kill the command whose pid file is given.
func (d *Docker) KillArgs(pidfile string) []string {
	return []string{"exec", d.Container(), "sh", "-c", killScript(pidfile)}
}

func (d *Docker) Command(ctx context.Context, script, dir string, stdin bool) (*exec.Cmd, func(), error) {
	var env, names []string
	if d.Egress != nil {
		var err error
		if env, err = d.Egress.Env(ctx); err != nil {
			return nil, nil, err
		}
		for _, kv := range env {
			k, _, _ := strings.Cut(kv, "=")
			names = append(names, k)
		}
	}
	if err := d.ensure(ctx); err != nil {
		return nil, nil, err
	}
	if d.Egress != nil {
		if err := d.ensureRelay(); err != nil {
			return nil, nil, err
		}
	}
	pf := pidFile()
	cmd := exec.Command(d.bin(), d.ExecArgs(script, dir, pf, stdin, names...)...)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	return cmd, remoteKiller(tools.GroupKiller(cmd), d.bin(), d.KillArgs(pf)), nil
}

// ensure makes sure the container exists with the current settings and is
// running. A container seen running in the last 30 seconds is trusted.
func (d *Docker) ensure(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if time.Since(d.checked) < 30*time.Second {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute) // a first run may pull the image
	defer cancel()
	if d.Egress != nil && !d.relayOK {
		if err := d.checkRelay(ctx); err != nil {
			return err
		}
		d.relayOK = true
	}
	name := d.Container()
	out, err := d.docker(ctx, "inspect", "--format", `{{.State.Running}} {{index .Config.Labels "habakkuk.config"}}`, name)
	running, label, _ := strings.Cut(strings.TrimSpace(out), " ")
	switch {
	case err != nil: // no such container
		if err := d.create(ctx); err != nil {
			return err
		}
	case label != d.ConfigHash():
		if _, err := d.docker(ctx, "rm", "-f", name); err != nil {
			return fmt.Errorf("replace container %s: %w", name, err)
		}
		if err := d.create(ctx); err != nil {
			return err
		}
	case running != "true":
		if _, err := d.docker(ctx, "start", name); err != nil {
			return fmt.Errorf("start container %s: %w", name, err)
		}
	}
	d.checked = time.Now()
	return nil
}

// create runs the container. Another Habakkuk process may have created it a
// moment earlier; a running container with our settings is as good.
func (d *Docker) create(ctx context.Context) error {
	_, err := d.docker(ctx, d.RunArgs()...)
	if err == nil {
		return nil
	}
	out, ierr := d.docker(ctx, "inspect", "--format", `{{.State.Running}} {{index .Config.Labels "habakkuk.config"}}`, d.Container())
	if ierr == nil && strings.TrimSpace(out) == "true "+d.ConfigHash() {
		return nil
	}
	return fmt.Errorf("start container %s: %w", d.Container(), err)
}

// RelayArgs are the arguments that run the egress relay in the container.
func (d *Docker) RelayArgs() []string {
	return []string{"exec", "-i", d.Container(), EgressRelayPath, "__egress", "relay", "-stdio",
		"-listen", fmt.Sprintf("127.0.0.1:%d", d.Egress.Port)}
}

// ensureRelay makes sure an egress relay listens in the container: this
// process's, or another Habakkuk process's (then this one leaves it be for
// half a minute before looking again).
func (d *Docker) ensureRelay() error {
	d.relayMu.Lock()
	defer d.relayMu.Unlock()
	if r := d.relay; r != nil {
		select {
		case <-r.done:
			d.relay = nil
		default:
			return nil
		}
	}
	if time.Since(d.relayOther) < 30*time.Second {
		return nil
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return err
	}
	var stderr bytes.Buffer
	cmd := exec.Command(d.bin(), d.RelayArgs()...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, &stderr
	if err := cmd.Start(); err != nil {
		inR.Close()
		inW.Close()
		outR.Close()
		outW.Close()
		return fmt.Errorf("start the egress relay: %w", err)
	}
	inR.Close()
	outW.Close()
	r := &relayProc{cmd: cmd, in: inW, done: make(chan struct{})}
	ready := make(chan struct{})
	var once sync.Once
	go func() {
		_ = d.Egress.Serve(outR, inW, func() { once.Do(func() { close(ready) }) })
		outR.Close()
	}()
	exited := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		inW.Close()
		close(r.done)
		exited <- err
	}()
	select {
	case <-ready:
		d.relay = r
		return nil
	case err := <-exited:
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == relayInUse {
			d.relayOther = time.Now()
			return nil
		}
		return fmt.Errorf("the egress relay in container %s stopped: %v: %s", d.Container(), err, strings.TrimSpace(stderr.String()))
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		return fmt.Errorf("the egress relay in container %s did not start", d.Container())
	}
}

// Close stops this process's egress relay.
func (d *Docker) Close() {
	d.relayMu.Lock()
	r := d.relay
	d.relay = nil
	d.relayMu.Unlock()
	if r != nil {
		r.in.Close()
		select {
		case <-r.done:
		case <-time.After(5 * time.Second):
			_ = r.cmd.Process.Kill()
		}
	}
}

// checkRelay makes sure the relay binary can run in the engine's
// containers: a Linux executable for the engine's architecture.
func (d *Docker) checkRelay(ctx context.Context) error {
	e := d.Egress
	if e.Relay == "" {
		return fmt.Errorf("egress in a docker sandbox needs a Linux build of habakkuk to run as the relay inside the container, and this is a %s build; set egress.relay_binary to the Linux build for the Docker engine's architecture", runtime.GOOS)
	}
	arch, err := elfArch(e.Relay)
	if err != nil {
		return fmt.Errorf("egress relay %s: %w", e.Relay, err)
	}
	out, err := d.docker(ctx, "version", "--format", "{{.Server.Os}}/{{.Server.Arch}}")
	if err != nil {
		return fmt.Errorf("egress: ask the Docker engine its architecture: %w", err)
	}
	if engine := strings.TrimSpace(out); engine != "linux/"+arch {
		return fmt.Errorf("egress relay %s is a linux/%s program, and the Docker engine runs %s containers; set egress.relay_binary to a matching Linux build of habakkuk", e.Relay, arch, engine)
	}
	return nil
}

// elfArch is the Go architecture name of a Linux executable.
func elfArch(path string) (string, error) {
	f, err := elf.Open(path)
	if err != nil {
		return "", fmt.Errorf("not a Linux executable: %w", err)
	}
	defer func() { _ = f.Close() }()
	switch f.Machine {
	case elf.EM_X86_64:
		return "amd64", nil
	case elf.EM_AARCH64:
		return "arm64", nil
	case elf.EM_386:
		return "386", nil
	case elf.EM_ARM:
		return "arm", nil
	case elf.EM_RISCV:
		return "riscv64", nil
	case elf.EM_PPC64:
		return "ppc64le", nil
	case elf.EM_S390:
		return "s390x", nil
	}
	return "", fmt.Errorf("unknown architecture %v", f.Machine)
}

// Remove deletes the container; the next command creates it again.
func (d *Docker) Remove(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.checked = time.Time{}
	_, err := d.docker(ctx, "rm", "-f", d.Container())
	return err
}

func (d *Docker) docker(ctx context.Context, args ...string) (string, error) {
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, d.bin(), args...)
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(errb.String()); msg != "" {
			return out.String(), fmt.Errorf("%w: %s", err, msg)
		}
		return out.String(), err
	}
	return out.String(), nil
}
