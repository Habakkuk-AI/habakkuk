---
title: Files and shell
description: "The core tools for files, commands, patches and search, plus background processes, Docker and SSH sandboxes, outbound limits for commands, and checkpoints you can roll back to."
order: 1
---

An agent works with files and runs commands through the tools described here. You can sandbox those commands, and undo what a turn changed.

Every agent has a workspace, which is the folder its file tools and commands work in. Set it with `workspace:`. If you don't, the agent uses `$HABAKKUK_HOME/agents/<name>/workspace`.

```yaml
agents:
  habakkuk:
    workspace: ~/habakkuk-workspace
```

## Workspace tools

These tools are in the `core` toolset:

| Tool | What it does |
|---|---|
| `read_file`, `list_dir` | Read a file or list a folder |
| `write_file`, `edit_file` | Write a file, or replace text in one |
| `apply_patch` | Change many files at once, from a unified diff or the `*** Begin Patch` format. Every hunk is applied in memory before anything is written |
| `search_files` | A regular expression search, with `rg` when it is installed |
| `exec` | Run a command |
| `fetch_url` | Fetch a page or file over HTTP(S) |
| `todo` | A checklist the agent keeps for the task in progress |
| `clarify` | Ask you a question and wait for the answer |

In `workspace` mode, reads and writes inside the workspace run without asking. `exec` needs approval, and so do writes outside the workspace. See [Permissions and approvals](../agents/approvals.md).

When someone sends a file in a chat, it's copied to `workspace/inbox/` so the tools can open it.

## Background processes

Call `exec` with `background: true` to start a command and get a process id back straight away. After that:

- `process_list`, `process_output`, `process_wait`, `process_kill` and `process_write` work on that process.
- Its output goes to `$HABAKKUK_HOME/procs/<id>.log`. The log is capped.
- With `notify: true`, the process starts a turn when it exits, and that turn tells the agent.

Background processes live as long as the Habakkuk process does.

## Sandboxes

The `sandbox` setting on an agent decides where `exec` and background processes run:

| `sandbox` | Commands run | File tools |
|---|---|---|
| `none` (default) | Here, each in its own process group (with bash; PowerShell on Windows) | The local workspace |
| `docker` | In one long-lived container per agent (`habakkuk-<agent>`) | The local workspace, bind-mounted at the same path |
| `ssh` | On a remote host, in `workdir` | Reads stay local; `write_file`, `edit_file` and `apply_patch` are refused; change files there with `exec` |

```yaml
agents:
  coder:
    sandbox: docker
    docker: {image: "debian:stable-slim", network: false, cpus: "2", memory: 2g}   # also: user
  remote:
    sandbox: ssh
    ssh: {host: build.example.com, user: habakkuk, key_env: BUILD_SSH_KEY, workdir: /srv/work}   # also: port
```

The two sandboxes work by driving the `docker` and `ssh` command-line tools, so those have to be on `PATH`. On Windows, a Docker sandbox mounts the workspace at `/workspace`. An agent whose commands run in a sandbox can't use [computer use](computer-use.md), because that happens on this machine. For more, see [Architecture: sandboxes](../reference/architecture.md#sandboxes).

## Outbound limits for commands

`fetch_url` and `view_image` already stay off private addresses, but a command can connect anywhere. An `egress` section limits where an agent's commands may connect: `exec`, background processes and script schedules.

```yaml
agents:
  coder:
    egress:
      allow: [api.github.com, "*.npmjs.org", "pypi.org:443", files.pythonhosted.org]
      private: false        # the default
      mode: enforce         # the default; or proxy
tools:
  egress: {allow: ["*"]}    # optional: a default for every agent without its own
```

Without `egress` (on the agent or in `tools`), commands connect anywhere, as before. With it, connections are refused unless they match the list:

| Entry | Allows |
|---|---|
| `api.github.com` | That host, any port |
| `*.npmjs.org` | Every name under `npmjs.org` (`registry.npmjs.org`, `a.b.npmjs.org`), not `npmjs.org` itself |
| `pypi.org:443` | That host on port 443 only |
| `*` or `*:443` | Any public host (on any port, or on 443) |
| `203.0.113.7`, `[2001:db8::1]:443` | That address |

Loopback, private, link-local, carrier-NAT (`100.64.0.0/10`) and cloud metadata addresses are refused even for an allowed name, unless you set `private: true`. Habakkuk checks the addresses a name resolves to, in every spelling (IPv4-mapped, NAT64 and 6to4 included), so a public name that points inward is refused too. An agent's own section replaces `tools.egress`; `egress: {mode: off}` takes an agent out of the default.

### How it works

Each agent with a limit gets its own proxy inside Habakkuk. Commands get `HTTP_PROXY`, `HTTPS_PROXY` and `ALL_PROXY` (with `NO_PROXY` cleared and `NODE_USE_ENV_PROXY=1` for Node.js), so curl, git over HTTPS, pip, npm, Go and Python programs use it. The proxy resolves names itself, so commands need no DNS. A refused connection gets a `403` with a one-line reason (for HTTPS, curl prints `CONNECT tunnel failed, response 403`), Habakkuk logs it with the agent, host, port and reason, and the conversation that ran the command shows it in `hk chat`, the TUI and the dashboard. The proxy also checks a password it gives each agent's commands, so another agent's commands can't borrow its list.

`mode` decides what stops a program that ignores the proxy variables:

| Where commands run | `mode: enforce` (default) | `mode: proxy` |
|---|---|---|
| `sandbox: none` on Linux | **Enforced.** Each command gets its own user, network and mount namespace (no root needed). Its only network is loopback, where a relay forwards to the proxy | Advisory |
| `sandbox: none` on macOS | **Enforced.** Each command runs under a sandbox profile (`sandbox-exec`) that closes the network except the proxy's loopback port | Advisory |
| `sandbox: none` on Windows | **Commands are refused**: nothing here can enforce it | Advisory |
| `sandbox: docker` | **Enforced.** The container has no network; a relay inside it carries connections to the proxy | Advisory: the container keeps its network |
| `sandbox: ssh` | Not supported: the config is refused | |

Advisory means only the variables are set: a program that ignores them (or a script that unsets them) connects directly. `hk security` and `hk doctor` say which you have.

`enforce` never falls back quietly: when the mechanism isn't available, the command doesn't run and the error says why. `hk doctor` runs a check inside each agent's confinement: that the proxy answers with the agent's password, and, when enforced, that a direct connection and a DNS lookup both fail.

### What to know about each mechanism

**Linux namespaces.** These need unprivileged user namespaces. Most distributions allow them. Ubuntu 23.10 and later restrict them with AppArmor, and the command then fails to start; either allow them (`sysctl kernel.apparmor_restrict_unprivileged_userns=0`, or an AppArmor profile for the `habakkuk` binary), use `sandbox: docker`, or set `mode: proxy`. Inside, the command runs as you, but `sudo` and other setuid programs don't work. Each command has its own loopback, so a server one command starts can't be reached from the next one; start and use it in the same command.

A network namespace doesn't cover Unix sockets, which are files. Habakkuk hides the ones it knows could connect for a command: Docker, Podman and containerd sockets, D-Bus and systemd (which can start programs outside the namespace), the name service cache, your runtime folder (`$XDG_RUNTIME_DIR`), tmux, X11, Habakkuk's own SSH connections and other agents' proxy folders. Another local program that accepts requests over a socket elsewhere (for example an SSH connection you share with `ControlMaster`) could still be asked to connect. For a firmer boundary, use `sandbox: docker`.

**macOS sandbox profile.** Apple marks `sandbox-exec` as deprecated but ships it, and it needs no privileges. The profile closes the network, Unix sockets included (so the DNS resolver and the Docker socket are out of reach), except the proxy's port. Commands may still listen on loopback; with `private: true` they may also connect to loopback.

**Docker.** The relay is a Linux build of `habakkuk`, mounted read-only in the container and run with `docker exec`; it carries connections over that exec's input and output, so it works with an engine in a virtual machine (Docker Desktop, OrbStack). On Linux Habakkuk uses its own binary. On macOS and Windows, download the Linux build for your engine's architecture from the release page and set `egress.relay_binary` to its path; without it, commands are refused with that advice. `docker.network: false` and `egress` together are refused, since the container would have no way out at all.

### What it doesn't cover

- Script schedules always run on this machine, so they get the local mechanism even when the agent's commands run in Docker.
- MCP servers, hooks, plugins' commands, the browser and Habakkuk's own connections (models, channels) are not limited by `egress`.
- A program that speaks something other than HTTP or a `CONNECT` tunnel through a proxy (plain SSH, raw TCP without proxy support) can't connect under `enforce`.

## Checkpoints

A checkpoint is a snapshot of the workspace that you can roll back to. Habakkuk takes one before the first call in a turn that may change the workspace. It keeps the snapshot in a shadow git repository in `$HABAKKUK_HOME/checkpoints/<agent>` and never touches the workspace's own `.git`. Checkpoints need `git` on `PATH`.

From the terminal, you can list the snapshots and roll back to one:

```bash
hk checkpoints [-agent A]                   # workspace snapshots taken before turns changed files
hk rollback [-agent A] [-y] ID [PATH] # restore the workspace, or one path, to a snapshot
```

In a chat, send `/undo` to put the workspace back to how it was before the conversation's latest turn that changed it. Send it again to walk further back. If a turn is running, send `/stop` first.

Checkpoints are on by default. Two settings on the agent control them:

```yaml
agents:
  habakkuk:
    checkpoints: true        # the default; false turns snapshots off
    checkpoint_max_mb: 200   # skip a snapshot whose new and changed files are larger
```

## Safety guards

Habakkuk refuses to run some commands in every permission mode. These are recursive deletion of `/` or your home, `mkfs`, `dd` onto a disk, fork bombs, and a remote download piped into a shell. `fetch_url` won't fetch loopback, LAN or cloud metadata addresses unless you set `tools.allow_private_urls`, and an `egress` section does the same for commands (see [Outbound limits for commands](#outbound-limits-for-commands)). For more, see [Safety guards](../agents/approvals.md#safety-guards).
