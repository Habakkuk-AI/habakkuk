---
title: Roadmap
description: "The release phases, what ships in each one, and the known gaps."
order: 3
---

Habakkuk ships in phases. Below is what goes into each one, and the gaps that are already known. The repo stays private until 0.3. Then it opens under the Apache License 2.0.

| Phase | Ships | Done when |
|---|---|---|
| **0.1 Core** (done) | Turn loop, Anthropic and OpenAI-compatible providers with retry, key rotation and fallback, tool registry and permission modes, durable job queue, split storage with retention, CLI | A turn with tools survives `kill -9` mid-tool and resumes on restart (verified live 2026-11-06) |
| **0.2 Channels** (built) | Slack (multi-workspace Socket Mode), WhatsApp (linked device), Telegram; routes from accounts and conversations to agents; pairing codes; chat approvals; per-channel supervisor with heartbeat watchdog; idempotent turns and resumable deliveries; transactional credentials with rotating backups | Cutting the network or filling the disk never corrupts credentials; Slack reconnects without restarting the process |
| 0.3 Org | Multiple agents with their own SOUL files; board (built: cards, claims, proof, dependencies, results back to the creator); subagent delegation as jobs (built); schedules with at-most-once slots (built); script schedules that run a command without the model and post its output only when there is something to say (built); LLM reviewer for exec approvals (built: `approvals: reviewer` or `reviewer_then_human`, fixed strict prompt, malformed answers ask, decisions logged and in the transcript); release builds (built: static binaries, checksums, ghcr.io image and `install.sh` on each `v*` tag) | One agent assigns a card, another completes it across a restart |
| 0.4 Knowledge (memory and skills built) | Memory (built: Markdown notes as the source of truth, FTS5 index with bm25 rebuilt from file mtimes, prompt snapshot, save/search/read/forget tools; semantic search over embeddings fused with FTS, USER.md profile, background review and nightly consolidation, provenance and untrusted marking); `SKILL.md` skills (built: shared and per-agent folders with agent precedence, prompt snapshot, view/file/save tools with backups; later: idle-time curator); MCP client (built: stdio and Streamable HTTP servers, toolset per server, reconnect with backoff, per-server risk, approve and allow lists) | Cross-session recall test passes; existing Habakkuk skills load unchanged |
| 0.5 Migration | Importer for existing agent setups (personas, skills, schedules, task boards, MCP servers); shadow mode beside an existing agent | A week in shadow mode with no missed or duplicated replies |

## Known gaps

- Replies stream into the chat only on Telegram and Slack, the two platforms where Habakkuk can edit messages. Elsewhere a reply arrives when the turn finishes, with a typing indicator or one "still working" notice while it runs.
- A steering note (`/steer`) is lost if a turn takes it and then loses its lease before writing it. The window for this is one model call.
- `send_file` delivery is at-least-once at the last step. If a crash happens after the platform accepted a file but before the job completed, the file is sent again. It's also sent again if a model repeats the call after a restart (a new tool call ID).
- You can add script schedules with the CLI only. You can't declare them in `config.yaml` yet. There's no command to edit one in place, so remove it and add it again.

## Planned for teams

These come up once an agent works for a team and not for one person. None of them is built yet.

- **People's own accounts.** Today every connection an agent uses belongs to the agent, so a teammate's request reaches a service under the same login as yours. The plan is for a connection to be either the agent's or each person's own. A person's connection would be used only for their own requests, never for a schedule's run. When it's missing, the agent would send that person a link to connect it and continue after they do.
- **Memory for each person.** An agent has one `USER.md` profile, which assumes one user. The plan is a profile for each person the agent talks to, kept apart from the agent's own notes. There would also be a shared folder of read-only notes that every agent can see. A guest's turn would read and write only that guest's profile.
- **Outbound limits for commands.** `fetch_url` and `view_image` already refuse private and cloud metadata addresses, but a shell command can connect anywhere. The plan is an outbound allowlist of hosts and ports for each agent's commands, with private and metadata addresses refused by default.
- **Tests from real conversations.** Retros find what went wrong, but a fix is never checked against the conversation that showed the problem. The plan is to save a turn as a test case with one command, and to rerun the saved cases after any change to `SOUL.md`, a skill or the model. Cases would be judged on the path the agent took (tools called, approvals asked), not only on its final reply.
- **One stop for everything.** `/stop` stops one chat's turn, and `hk schedules pause` stops schedules. There's no single command that stops every running turn, sub-agent and queued job at once. The plan is `hk stop --all`, which cancels running work, holds the queue and pauses schedules until `hk resume`.

## Known gaps on Windows

Windows builds are new, and so far they've only run on CI. Two things need someone with a Windows machine. First, the browser doesn't follow popups opened by a page (the port-based launch Windows uses). Second, the dashboard's live activity stream timed out in one CI test. Both tests are skipped on Windows, with a pointer here. Computer use isn't supported on Windows yet.
