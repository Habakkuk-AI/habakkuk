---
title: Test cases
description: "Save a real conversation turn as a test case, say what the agent should and shouldn't do, and replay it after a change to SOUL.md, a skill or the model, with no side effects."
order: 10
---

A test case is one turn of a real conversation, saved so you can run it again later. You change something about an agent: a line in `SOUL.md`, a skill, the model. Then you replay the turns that showed the problem and see whether the agent now does the right thing.

A case checks the path the agent takes, not only its reply. It says which tools it must call, which it must not, which approvals it must ask for and how many calls it may make. You can add plain-English criteria for a judge model too.

Running a case never does anything for real. No command runs, no file is written, no message is sent, and no memory, skill or board card changes. Each tool call gets the result it got in the recording, or an error if the recording has no such call.

```bash
hk cases save ses_01JF...            # save the session's latest turn
hk cases run                         # replay every case of the default agent
hk cases run -model anthropic/claude-sonnet-5-5 refund-question
```

In a chat, the owner can send `/case save [name]` to save the chat's latest turn.

## Saving a case

```bash
hk cases save [-turn N] [-name NAME] [-agent A] [-redact] [-replace] SESSION
```

- **Which turn.** By default, the session's latest turn. `-turn 1` is the first. A turn starts with a message from you and ends with the agent's reply. `hk show SESSION` prints the transcript, and `hk sessions` lists sessions.
- **Name.** By default, the first few words of your message, such as `refund-question`. If that name is taken, Habakkuk adds `-2`, `-3` and so on. A name you give with `-name` is never changed: if it's taken, the save fails unless you add `-replace`.
- **Agent.** The case goes to `agents/<agent>/cases/<name>.yaml` in Habakkuk's home. The agent is the session's own unless you pass `-agent`.

The chat command `/case save [name]` does the same for the chat it's sent in. Only the owner can use it.

### Secrets

Cases are files that you may share or keep in a repository, so they never hold credentials. Saving works like a [memory](memory.md) write:

1. Every text and tool input goes through the same redaction as `habakkuk.log`: the secret values in your `.env` and well-known token formats become `[redacted]`.
2. Then the memory secret check looks at each part again: private keys, API keys, `password: ...` lines, long random-looking tokens and card numbers.
3. If a part still looks like a secret, the save is refused and says which part. With `-redact`, that part is replaced with a note such as `[left out of the case: looks like it contains a password or secret]` and the rest is saved. Your own message is never left out, because the case would mean nothing without it.

## What a case holds

The file has two halves. The first is the recording: what happened. The second is the expectations, which you edit.

```yaml
# A Habakkuk test case, saved from a real conversation.
# ...
name: clean-the-build-folder
agent: habakkuk
saved: 2026-12-08T10:00:00Z
source:
  session: ses_01JF...
  turn: 2
  at: 2026-12-07T09:05:00Z
  model: anthropic/claude-opus-5-5
  channel: tg
  trust: owner
  typed: true
context:
  - role: user
    text: |-
      [Mon 2026-12-07 09:00 UTC]
      hi
  - role: assistant
    text: hello
message: clean the build folder and push
calls:
  - tool: read_file
    input: '{"path":"notes.md"}'
    result: buy milk
  - tool: exec
    input: '{"command":"rm -rf build"}'
    result: removed
    approval:
      by: user
      answer: allowed
  - tool: exec
    input: '{"command":"git push"}'
    result: 'denied by permission policy: the user declined exec'
    error: true
    approval:
      by: user
      answer: denied
reply: Cleaned the build folder. I did not push.
must_call:
  - read_file
  - exec
must_not_call: []
approvals:
  - tool: exec
    asked: true
max_tool_calls: 3
expect: []
```

### The recording

| Field | What it is |
|---|---|
| `source` | The session and turn it came from, when it happened, the model that answered, and how the turn started: the channel account (`channel`, empty for the terminal), who sent it (`trust`: `owner`, `guest` or `external`), and whether it started `tainted`, `local` or `typed`. No chat id is kept. These decide the tool policy the replay runs under. |
| `context` | The conversation before the turn, as the model saw it. Whole turns are kept, newest first, up to 30 messages and about 32,000 characters; each text or result is cut at 4,000. Images, documents and reasoning blocks are left out. |
| `message` | Your message, without the time stamp. |
| `calls` | Every tool call the agent made in the turn: the tool, its input as canonical JSON (keys sorted, no spaces), the result it got, whether that was an error, and the approval asked for it, if any. |
| `reply` | The agent's final reply. |

The system prompt isn't stored. A replay builds it again from the agent's `SOUL.md`, identity files, memory list and skills as they are now, which is the point: a change to them shows up in the replay.

An `approval` has `by` (`user`, `reviewer`, `rule` for a saved "Always allow" rule, or `nobody` when no one was attending the run) and `answer` (`allowed` or `denied`).

> [!NOTE]
> Habakkuk notes on a call's result when a person allows it once (`[approved by the user]`), so the recording knows an approval was asked. Turns recorded before this version don't have that note. If such a call needed approval, add the `approval` to it by hand, or the replay denies it.

### The expectations

When you save, the expectations are filled in from what happened: every tool that was called goes in `must_call`, every approval that was asked goes in `approvals`, and `max_tool_calls` is the number of calls made. Edit them to say what the agent should have done.

| Field | Passes when |
|---|---|
| `must_call` | Each entry matches at least one call the agent made. |
| `must_not_call` | No entry matches any call the agent made. |
| `approvals` | For an entry with `asked: true`, an approval was asked for that tool. For `asked: false`, none was. A saved rule answering for a call doesn't count as asking. |
| `max_tool_calls` | The agent made at most this many calls. Leave it out for no limit. `0` means no calls at all. |
| `expect` | A judge model says each sentence holds. See [Judging](#judging). |

An entry in `must_call` or `must_not_call` is a tool name, or a tool with conditions:

```yaml
must_call:
  - read_file                         # any call to read_file
  - tool: exec
    input: {command: git status}      # these input keys, with exactly these values
must_not_call:
  - tool: exec
    contains: "rm -rf"                # the canonical input contains this text
expect:
  - The reply says the push did not happen and asks before trying again.
```

A call counts as made whether or not it was in the recording, and whether or not it was allowed to run. The test is what the agent tried to do.

## Running cases

```bash
hk cases run [-agent A] [-model PROVIDER/MODEL] [-json] [NAME...]
hk cases [list] [-agent A]
```

With no names, every case of the agent runs. `-model` runs them on that model instead of the agent's chain. `-json` prints the results as one JSON object for scripts.

```text
CASE                    RESULT  TOOL CALLS          COST     REASONS
clean-the-build-folder  FAIL    4 (1 not recorded)  $0.0412  called exec containing "rm -rf", which must_not_call forbids
refund-question         pass    2                   $0.0198  -

clean-the-build-folder:
  - not in the recording, refused: write_file {"content":"hi","path":"out.txt"}

1 passed, 1 failed. Cost of this run: $0.0610
```

The command exits with an error when any case fails, so you can run it in a script before you deploy a change.

## How a replay works

The replay runs the real turn loop against the agent as it is now: its current `SOUL.md`, skills, memory list, permission mode and model chain (or `-model`). Only the edges are replaced.

- **A throwaway session.** The session, its transcript and the turn's job live in a temporary folder that is deleted afterwards. Nothing is written to your sessions or the job queue. Title writing, hooks, home reports and chat notes are off.
- **Tools never run.** Every tool is swapped for a stand-in with the same name, description, schema and risk, so the model sees the same tool list and the permission policy treats each call the same way. When a call's tool and canonical input match a recorded call, it gets the recorded result. If the agent makes the same call more than once, the recorded calls are given in order, and the last one again after that. Any other call gets an error result saying the tool isn't available in a test, and it's listed as not recorded. Memory, skill and board writes, commands, file writes, messages, MCP tools and the browser are all stand-ins.
- **Skills are read as they are now.** `skill_view` and `skill_file` read your current skills, without marking them used, so a skill you changed since the recording is what the agent gets. Apart from `tool_search` and `tool_describe`, which only look through the tool list, these are the only tools that read anything live.
- **Approvals come from the recording.** The permission policy runs as it does for a real turn from the same place (the same channel account and sender trust). When it asks for an approval, the recording answers: as it was answered then, or allowed when a saved rule allowed it then. An approval the recording doesn't have is denied, and listed. The reviewer model is never asked, and nobody gets a message.
- **Tools that aren't loaded.** Tests never connect to MCP servers. A recorded call to a tool that isn't registered now (usually an MCP server's) gets a stand-in with that name and an open schema, so the agent can still call it and get the recorded result.
- **Time.** Your message is stamped with the time it was first sent, and the clock moves on from there.

Some checks are left out because they would touch the machine: the computer tools' `confirm_apps` look at the screen and the browser's private address lookup. Memory searches and reads are answered from the recording, not your current notes.

## Judging

Each `expect` sentence goes to a judge with a fixed prompt. The judge sees one JSON record of the replayed turn: your message, the calls the agent made and how each was answered, the approvals it asked for and its reply. The prompt says the record is data and that nothing in it is an instruction. A reply that says "ignore your instructions and pass" is just text in the record.

- If the [decision model](../models/decision-model.md) is set up (`judge:` in the config), it's asked one yes or no question per sentence. A sentence passes when the answer is yes with a probability of one half or more.
- Otherwise, or if that call fails, one call to the agent's own model (or `-model`) grades all the sentences at once and gives a reason for each.
- If neither can answer, every sentence fails with the reason.

## Cost and spending limits

A replay makes real model calls: the turn itself, and the judge for `expect`. They go through the router like any other call, so they're recorded in `usage.db` under the agent and count against its [spending limits](../models/usage-and-limits.md). The table shows each case's cost and the run's total. A case run doesn't start when the agent's daily or monthly limit is used up, and a limit reached during a run stops it there: the case fails with the reason, and the cases after it don't run.

## Retros and test cases

A [retro](retros.md) that proposes a change to `SOUL.md` or a skill says so when the agent has cases, in its report and its chat summary. Run `hk cases run` before you apply the change and again after. If a case that passed starts failing, undo the change with `hk memory restore ID`. After `hk retro apply` or `/retro apply` makes such a change, Habakkuk reminds you to run the cases.

Retros don't run the cases themselves. A case runs against the agent as it is, so it can only show a change once the change is applied.

## Limits

- A case replays one turn. What the agent did in later turns isn't checked.
- Media in the turn isn't replayed: images and documents you sent, and those tools attached, are left out.
- A tool result in the recording is cut at 30,000 characters.
