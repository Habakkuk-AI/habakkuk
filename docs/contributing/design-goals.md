---
title: "Design: goals"
description: "A design proposal for goals that last: an agent gets a mission and dated goals, checks its own progress on a cadence, re-plans, asks when it is blocked and reports to its home chat."
order: 4
---

> [!NOTE]
> This is a design proposal. Step 1 of the [build order](#build-order) is built; see [Goals](../agents/goals.md) for how it works today. The rest describes what we plan to build and the choices still open, so the code can be reviewed against it later.

## The problem

Today an agent works because something starts a turn: a message, a schedule, a board card, a delegated task or a retro. What the agent is *for* lives only as prose in its `SOUL.md`. If the owner says "get the business to $20,000 a month in revenue by March", the agent can agree and even make a plan, but nothing keeps that goal alive after the session ends. The only way to make it stick is to turn it into hand-written schedules, one prompt at a time. An install with many agents ends up with dozens of schedules, and none of them knows which goal it serves or whether the goal is getting closer.

We want an agent to be taken on the way a new employee is: with a mission and a few goals that have dates. The agent should keep each goal as an ongoing objective. On a cadence it should check its own progress, decide what to do next, hand work out through the board and `delegate`, ask the right person when it is stuck, and tell its home chat how things stand. Nobody should have to write a schedule for any of that.

## What already exists

The design reuses these parts and adds as little beside them as it can.

| Part | What it gives goals |
|---|---|
| Agent config (`internal/config/config.go`) | Per-agent `home`, `report_home`, `budget`, `permission`, `approvals`. Goals add `mission` and `goals` next to them. |
| Schedules (`internal/work/schedule`) | At most one run per slot, no late runs, fresh sessions, budget skip, approvals asked in the delivery chat, saved rules never answer. A goal's check-ins are a schedule the goal owns. |
| Board (`internal/work/board`) | Cards that outlive a session, with results sent back to the creator's session. Work a check-in plans becomes cards linked to the goal. |
| `delegate` (`internal/agent/delegate.go`) | Quick hand-offs that wait for an answer, or run in the background. A check-in may delegate a question or a small task. |
| Home chats (`home`, `report_home`, `message_home`) | Where the owner hears about work that started elsewhere. Goal reports and questions go there by default. |
| Approvals and the guest policy (`internal/tools/policy.go`, `docs/agents/approvals.md`) | Who may say yes, and when nobody can. Goals grant no new rights. |
| Retros (`internal/knowledge/retro`) | A weekly look at *how* the agent works. Goals add evidence to it, and one new kind of proposal. |
| The durable job queue (`control.db`) | Crash-safe check-ins with ids derived from the goal and the slot. |
| `/goal` (`internal/channel/commands.go`) | A *session* loop: keep working turn after turn on one task until it's done. It is not an objective that lasts weeks. See [Naming](#naming-and-the-existing-goal-command). |

### Open pull requests this design touches

| PR | What it changes | How goals relate |
|---|---|---|
| #29 roadmap for teams | Docs only | Goals would get a row in the roadmap once this design is agreed. |
| #30 stop all | A `holds` table in `control.db` (migration 8); held agents get no schedule slots and no cards | Check-ins are schedule slots, so a hold stops them with no extra code. Goals take the next free migration number after #30. Goals don't depend on #30 to work. |
| #31 memory per person | A `people.Person` for each turn, with key `owner` for the owner | A goal records who it reports to as a person key. Until #31 lands, that is always `owner`. |
| #32 conversation cases | Saved turns replayed as tests | The chat path that turns "get to 20K by March" into a goal gets cases. See [Tests](#tests). |
| #33 egress limits | Outbound allowlist for commands | No overlap. A measure script runs under the agent's egress limits like any script. |
| #34 accounts per person | MCP servers with `accounts: person` refuse calls nobody sent | A check-in is nobody's own request, so it can't use those servers. A goal whose number lives behind one must be measured another way. |

Nothing here builds on code from those branches. Where a line below depends on one, it says so.

## Overview

1. **A goal is a row in `control.db`.** It has a title, how progress is measured, a target, a due date, a check-in cadence and a status. Goals declared in `config.yaml` are synced into the same table, so there is one place to read them.
2. **Each active goal owns one schedule.** That schedule's slots are the goal's check-ins. The schedule machinery already gives at most once per slot, no late runs, budget skips, holds (after #30) and approvals in the right chat.
3. **A check-in is a turn of the agent** in a fresh session. Habakkuk first gathers the evidence without a model: the goal, the last check-ins, the linked cards and what became of them, open questions and spend. The agent then reviews, measures, plans, acts through the board and `delegate`, and ends by calling `goal_checkin` with a structured result.
4. **Habakkuk writes the report**, from the structured result, and sends it to the goal's report chat (the agent's home by default). The model doesn't write the report's frame, so reports look the same each time and can't grow without bound.
5. **Blocked goals ask a named person**, once, in the right chat, and remind once. After that the goal shows as blocked in reports, in `hk goals` and in the next retro.
6. **Goals never widen what an agent may do.** Check-ins run with the agent's own permission mode, approvals, toolsets and budget, under the same rules as a scheduled run.

## Config and data model

### Config

```yaml
goals:                              # optional; defaults for every agent
  checkin: weekly                   # daily | weekly | "mon 09:00" | a cron expression
  max_active: 5                     # active goals per agent
  remind_after: 48h                 # remind once about an unanswered question
  model: ""                         # default: the agent's own chain

agents:
  sales:
    home: slack:C0SALES
    mission: >
      Win and keep commercial cleaning contracts for the company in the
      city. Report to the owner. Spend nothing without asking.
    goals:
      revenue-20k:
        title: Reach $20,000 in monthly revenue
        measure: Revenue for the last full month in the accounting export
        target: 20000
        unit: USD/month
        baseline: 12400
        due: 2027-03-31
        checkin: "mon 09:00"
        report_to: ""               # empty: the agent's home chat
        ask: owner                  # who answers when it's blocked: owner, or an agent name
        report: every               # every check-in, or changes: only when something changes
        budget: {monthly: 40}       # optional cap on what this goal's work may spend
      ten-offices:
        title: Sign ten new office contracts
        measure: Signed contracts in the CRM with a start date
        target: 10
        unit: contracts
        due: 2027-02-28
        parent: revenue-20k
```

- `mission` is one paragraph: what the agent is for. It goes into the agent's system prompt as its own short section, after `SOUL.md`. Goals don't replace `SOUL.md`. `SOUL.md` says who the agent is and how it behaves; `mission` and `goals` say what it is trying to get done.
- The key under `goals:` (`revenue-20k`) is the goal's stable name in the config. The store keeps it as `config_key`.
- `due` is a date in the config's `timezone`, and means the end of that day. A goal without `due` is ongoing and never becomes `missed`.
- `target` is a number when the goal can be counted. Leave it out for a goal that can only be judged ("have a hiring plan the owner approves"). Then progress is a status, not a number.
- `parent` names another goal of the same agent, or `AGENT/KEY` for another agent's goal. Children are shown under their parent in reports and in `hk goals`.

`hk doctor` and config loading check: a known agent, a cadence that parses, a cadence at most once every 6 hours, `due` in the future for a new goal, `max_active` respected, `parent` exists and makes no cycle, `report_to` a valid target or empty, `ask` is `owner` or a configured agent.

### Where goals live

**Both config and a store table, with one table as the source for everything that runs.**

- Goals from `config.yaml` are synced into `control.db` when `hk serve` loads or reloads the config. The config owns the fields it sets (title, measure, target, due, cadence, report chat, budget). The store owns what happens (status, check-ins, links). A goal removed from the config is set to `dropped`, not deleted, so its history stays.
- Goals made in a chat, from the CLI or from the dashboard live only in the store. `hk goals export` prints them as YAML to paste into `config.yaml` for anyone who wants them under version control.
- A config goal can't be edited from a chat or the dashboard. Those places say "this goal is set in config.yaml" and show the key. Its status can still change (pause, resume, done, drop), and that is kept across reloads until the config changes the goal.

This follows the split that schedules and the board already use: they live in `control.db`, which several processes share and which compare-and-swap updates keep consistent.

### Tables

One migration in `control.db`, owned by a new package `internal/work/goals` and listed in `controlMigrations` with the schedule and board steps. Its version is the next free one when it lands (9 if #30 lands first).

```sql
CREATE TABLE goals (
	id           TEXT PRIMARY KEY,          -- gol_xxxxxxxx
	agent        TEXT NOT NULL,
	config_key   TEXT NOT NULL DEFAULT '',  -- the key under agents.<agent>.goals, or ''
	title        TEXT NOT NULL,
	detail       TEXT NOT NULL DEFAULT '',  -- why it matters, limits, the owner's own words
	measure      TEXT NOT NULL DEFAULT '',  -- how progress is measured, in plain words
	target       REAL,                      -- NULL: judged, not counted
	unit         TEXT NOT NULL DEFAULT '',
	baseline     REAL,
	current      REAL,                      -- the latest measured value
	due          INTEGER NOT NULL DEFAULT 0, -- unix seconds; 0: no due date
	checkin      TEXT NOT NULL,             -- the cadence as written
	schedule     TEXT NOT NULL DEFAULT '',  -- the schedule this goal owns
	report_to    TEXT NOT NULL DEFAULT '',  -- a hk send target; '' is the agent's home
	ask          TEXT NOT NULL DEFAULT 'owner',
	report       TEXT NOT NULL DEFAULT 'every' CHECK (report IN ('every','changes')),
	parent       TEXT NOT NULL DEFAULT '',  -- another goal's id
	status       TEXT NOT NULL CHECK (status IN
	             ('proposed','active','paused','blocked','done','missed','dropped')),
	health       TEXT NOT NULL DEFAULT '' CHECK (health IN
	             ('','on_track','at_risk','off_track')),
	budget_month REAL,                      -- dollars; NULL: no cap of its own
	reports_to   TEXT NOT NULL DEFAULT 'owner', -- a person key (#31); 'owner' until then
	source       TEXT NOT NULL CHECK (source IN ('config','chat','cli','dashboard','agent')),
	created_by   TEXT NOT NULL,             -- 'user', an agent name, or a person key
	tainted      INTEGER NOT NULL DEFAULT 0,
	rev          INTEGER NOT NULL DEFAULT 0,
	created_at   INTEGER NOT NULL,
	updated_at   INTEGER NOT NULL,
	closed_at    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX goals_agent ON goals (agent, status);
CREATE UNIQUE INDEX goals_config ON goals (agent, config_key) WHERE config_key <> '';

CREATE TABLE goal_checkins (
	goal       TEXT NOT NULL,
	n          INTEGER NOT NULL,            -- 1, 2, 3 ... per goal; 1 is the kickoff
	slot       INTEGER NOT NULL,            -- the schedule slot, or the time of an extra run
	job        TEXT NOT NULL,
	session    TEXT NOT NULL DEFAULT '',
	outcome    TEXT NOT NULL CHECK (outcome IN
	           ('recorded','skipped','failed')),
	health     TEXT NOT NULL DEFAULT '',
	value      REAL,                        -- the measured value, if any
	evidence   TEXT NOT NULL DEFAULT '',    -- where the value came from
	summary    TEXT NOT NULL DEFAULT '',    -- capped at 1,200 characters
	plan       TEXT NOT NULL DEFAULT '[]',  -- JSON: next steps, each with its card or task
	blocker    TEXT NOT NULL DEFAULT '',
	reason     TEXT NOT NULL DEFAULT '',    -- for skipped and failed
	cost       REAL NOT NULL DEFAULT 0,
	reported   INTEGER NOT NULL DEFAULT 0,
	at         INTEGER NOT NULL,
	PRIMARY KEY (goal, n)
);

CREATE TABLE goal_links (
	goal  TEXT NOT NULL,
	kind  TEXT NOT NULL CHECK (kind IN ('card','schedule','subturn','session')),
	ref   TEXT NOT NULL,
	at    INTEGER NOT NULL,
	PRIMARY KEY (goal, kind, ref)
);
CREATE INDEX goal_links_ref ON goal_links (kind, ref);

CREATE TABLE goal_questions (
	id        TEXT PRIMARY KEY,             -- gq_xxxxxxxx
	goal      TEXT NOT NULL,
	checkin   INTEGER NOT NULL,
	ask       TEXT NOT NULL,                -- 'owner' or an agent name
	question  TEXT NOT NULL,
	answer    TEXT NOT NULL DEFAULT '',
	status    TEXT NOT NULL CHECK (status IN ('open','answered','withdrawn')),
	asked_at  INTEGER NOT NULL,
	reminded  INTEGER NOT NULL DEFAULT 0,
	answered_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX goal_questions_open ON goal_questions (goal, status);

CREATE TABLE goal_events (
	id     INTEGER PRIMARY KEY,
	goal   TEXT NOT NULL,
	actor  TEXT NOT NULL,                   -- 'user', an agent, 'config', 'system'
	kind   TEXT NOT NULL,                   -- created, status, edited, linked, asked, answered ...
	detail TEXT NOT NULL DEFAULT '',
	at     INTEGER NOT NULL
);
CREATE INDEX goal_events_goal ON goal_events (goal, id);

ALTER TABLE schedules ADD COLUMN goal TEXT NOT NULL DEFAULT '';
ALTER TABLE cards     ADD COLUMN goal TEXT NOT NULL DEFAULT '';
```

- `status` is where the goal is in its life. `health` is the agent's judgement at the last check-in. A goal can be `active` and `at_risk`.
- `goal_links` with kind `session` records every session that worked for the goal: check-ins, card runs, delegated tasks. A goal's spend is the sum of the `calls` rows in `usage.db` for those sessions, so the usage schema doesn't change.
- `schedules.goal` marks a schedule the goal owns (its check-ins), or a schedule the owner linked to it. `cards.goal` marks a card made for the goal. Both are plain columns, so the board and schedules keep working for rows without a goal.
- All status changes are compare-and-swap on `rev` in one write transaction, as the board does.

## Creating a goal

Every path ends in the same store call, `goals.Create`, which checks the limits above and creates the goal's schedule in the same transaction.

| From | Starts as | Notes |
|---|---|---|
| `config.yaml` | `active` | Synced on load. The owner wrote it. |
| `hk goals add` | `active` | The owner, at the terminal. |
| Dashboard | `active` | Behind the dashboard token, as the owner. |
| Chat, from a clean message the owner typed | `active` | See below. |
| Chat, any other turn | `proposed` | A guest, a group the owner shares with others, a tainted turn, a schedule, a card, a sub-agent. |
| An agent, as a child of its own goal | `active` | Same agent only. See [open questions](#open-questions) for goals set for other agents. |

### From a chat

The agent gets a `goals` toolset. When the owner says "get the business to 20K monthly revenue by March", the agent calls:

```json
{"tool": "goal_create", "input": {
  "title": "Reach $20,000 in monthly revenue",
  "measure": "Revenue for the last full month in the accounting export",
  "target": 20000, "unit": "USD/month", "due": "2027-03-31",
  "checkin": "weekly", "detail": "The owner asked for this on Dec 10."
}}
```

What happens next depends on the turn:

- **A clean message the owner typed** (the same test `schedule_create` uses, `notOwnersOwn` in `internal/work/schedule/tools.go`): the goal is `active` at once. Habakkuk, not the model, then posts the exact fields it saved: title, target, due date with its weekday, cadence with the first check-in time, and where reports go. A misread date ("March" read as March 1) is visible right away, and the owner fixes it with `/goals edit` or by saying so.
- **Any other turn**: the goal is saved as `proposed` and `tainted` if the turn had read outside content. The owner gets one request in the agent's home chat with the fields and the id. `/goals approve ID` makes it active; `/goals drop ID` drops it. A proposed goal has no schedule and runs nothing.
- **A guest's turn** can only propose, and only when the channel has `guest_approvals: home`. Otherwise `goal_create` is refused for guests, as other risky capabilities are.

A goal that a non-clean turn created stays `tainted` after approval. Its check-ins start tainted, as a tainted schedule's runs do. That means approval rules never answer for them, and the reviewer is never asked.

### Kickoff

A new goal's first check-in (n = 1) runs within a minute of the goal becoming active, as an extra slot. It's the new hire's first day: the agent restates the goal in its own words, says how it will measure progress, lays out a plan for the first period and lists what it needs. Its report goes to the owner like any other. Questions it asks there go through the usual [question flow](#blocked-goals-and-escalation).

## The check-in loop

### Cadence

- `checkin` takes `daily`, `weekly`, a day and time (`"mon 09:00"`), or a cron expression. `weekly` with no time means Monday 09:00. Times are in the config's `timezone`.
- At most one check-in every 6 hours. More often than that is a schedule's job, not a goal's.
- The goal's schedule is a normal row in `schedules` with `goal` set. So check-ins get at most one run per slot, no runs more than an hour late, no overlap with a check-in still running, the budget skip and, after #30, holds.
- `hk goals checkin ID` and `/goals checkin ID` queue an extra check-in now.
- A check-in also runs early, at most once a day, when an open question gets an answer, or when every card from the last plan has ended.
- On the due date, the last slot is moved to 09:00 that day if the cadence wouldn't otherwise land there. That check-in decides `done` or `missed`.

### What is gathered first, without a model

When the slot's job starts, Habakkuk builds the check-in's evidence from its own stores, as a retro does:

- the goal: title, detail, measure, target, unit, baseline, current value, due date, days left, and the share of time used against the share of the target reached;
- the parent goal and the child goals, with their health;
- the last four check-ins: health, value, summary, plan, blocker;
- every card linked to the goal, with status, result or block reason, and how long since it last changed;
- linked schedules, with their last status and last output (capped);
- open questions, who was asked, when, and any answers;
- spend this month on the goal's sessions, and what is left of the goal's and the agent's budget;
- if the goal has a `measure_run` script (see [open questions](#open-questions)), its output.

Each item cites its source as `card:ID`, `schedule:ID`, `checkin:N`, `question:ID`, as retro evidence does. Sizes are capped and the text goes through the secret redactor. Card results and schedule outputs written by tainted turns are marked as untrusted in the evidence. If any are present, the check-in turn starts tainted.

### The turn

The check-in is a turn of the goal's agent in a fresh session, run through the scheduled-run path (`schedule.Scheduler.Handle`). For a schedule with `goal` set, the prompt isn't the stored text. `goals.Prompt` builds it at run time from a fixed template and the evidence. The template asks the agent to:

1. **Measure.** Get the current value with its tools, if the goal has a target. Say where the number came from. If it can't get one, say so and don't guess.
2. **Judge.** Pick `on_track`, `at_risk` or `off_track`, comparing progress with time used.
3. **Review the last plan.** For each step: done, still going, blocked or dropped, and why.
4. **Re-plan.** Choose the next steps for the coming period. Keep work it can finish in this turn small.
5. **Act.** Hand longer work to other agents or to itself as board cards (`board_create`), ask quick questions with `delegate`, and do small things now. Cards made in a check-in are linked to the goal on their own: the turn's environment carries the goal id, so `board_create` sets `cards.goal`.
6. **Ask** when it can't go on without a person or another agent.
7. **Record.** End by calling `goal_checkin`.

The agent's `SOUL.md`, mission, skills and memory are all there, as in any turn. The board's rule that a result goes back to the creator's session still holds: when a card from a check-in ends, the check-in session gets a new turn with the result. That turn can act on it, and its reply goes to the goal's report chat.

### `goal_checkin`

```json
{"tool": "goal_checkin", "input": {
  "health": "at_risk",
  "value": 13900, "evidence": "November total in the accounting export",
  "summary": "Up $1,500 since the baseline, but the pace reaches about $18,500 by March.",
  "plan": [
    {"step": "Follow up the four quotes sent in November", "card": "crd_7a1"},
    {"step": "List 30 office managers in the north end", "card": "crd_7a2"},
    {"step": "Draft a referral offer for current clients", "now": true}
  ],
  "ask": {"who": "owner", "question": "May I offer 10% off the first month for new office contracts?"},
  "status": "active"
}}
```

- `status` may be `active`, `blocked`, or `done`. `done` needs `evidence`, as `board_complete` needs proof. An agent can't set `missed` or `dropped`; those come from the due date and the owner.
- `plan` items name the card or delegated task they started, or `"now": true` for work done in this turn. Card ids are checked: a card must exist and be linked to this goal.
- Calling it twice in one check-in replaces the first call's values. The last call wins.
- If the turn ends without a call, the check-in is recorded as `failed`, with the agent's last reply as the reason, as the board blocks a card left in progress. Two failed check-ins in a row are reported to the owner once.
- In a tainted check-in, `summary`, `step` and `question` are cut to 280 characters with no links and no code, as `message_home` does after outside content.

The toolset also has `goal_list` (this agent's goals and their health), `goal_show` (one goal with its last check-ins and links), `goal_note` (attach a note or a question's answer) and `goal_link` (link an existing card or a schedule the agent made to one of its goals).

## Reports

Habakkuk writes the report from the stored check-in, and queues it as a delivery to `report_to`, or the agent's home chat. The delivery id comes from the goal and the check-in number, so a retried job never posts twice. A report never starts a turn, so agents can't loop on each other's reports, as with `report_home`.

```text
Goal: Reach $20,000 in monthly revenue (due Wed Mar 31, 16 weeks left)
At risk. Now $13,900 of $20,000 (was $12,400 at the start; 20% of the way there, 25% of the time used).
Up $1,500 since the baseline, but the pace reaches about $18,500 by March.

Last week
- Quotes to four offices: two replied, none signed (card crd_6f2, done)

Next
- Follow up the four quotes sent in November (card crd_7a1)
- List 30 office managers in the north end (card crd_7a2)
- Draft a referral offer for current clients

Needs you
- May I offer 10% off the first month for new office contracts?
  Reply here, or /goals answer gq_91c <your answer>
```

- **When.** Every check-in by default. With `report: changes` on a goal, only when health or status changes, a question is asked, or the goal ends. Kickoff, `blocked`, `done` and `missed` are always reported.
- **Where.** `report_to`, else the agent's home. With neither, the report stays in `hk goals show` and the dashboard, and `hk doctor` warns that the goal has nobody to report to.
- **Weekly roll-up.** An agent whose goals have children in other agents (an orchestrator, say) gets their health in its own check-in evidence. That's how a roll-up happens. There's no separate digest job.
- **`report_home`** is unchanged. A check-in is work that didn't start in the home chat, so with `report_home: results` the home would also get a "Done:" line. To avoid the double post, check-in turns are exempt from `report_home`. The goal report replaces it.

## Blocked goals and escalation

1. **Ask once.** An `ask` in `goal_checkin` opens a row in `goal_questions`.
   - `who: owner` posts the question in the goal's report chat (it's in the report's "Needs you" section). The agent answering that chat sees it on the owner's next message there, as it sees any report, and records the answer with `goal_note`. The owner can also answer with `/goals answer ID TEXT` from any chat, or `hk goals answer ID TEXT`.
   - `who: AGENT` creates a board card for that agent, linked to the goal, with the question as its body. The card's result is the answer. Asking another agent is the board's normal path, so it's durable and shows on the board.
2. **An answer triggers an early check-in**, at most once a day. The answer is in its evidence.
3. **Remind once.** After `remind_after` (default 48 hours) with no answer, Habakkuk posts one reminder. It doesn't post again.
4. **Then show it, don't nag.** If the goal can't move without the answer, the agent sets `status: blocked`. A blocked goal keeps its check-ins (so it notices when things change), but its reports shrink to one line until something changes: "Still blocked on gq_91c, asked Dec 14." It's listed at the top of `hk goals`, in the dashboard and in the next retro.
5. **Due date.** On the due date the last check-in decides. If the agent sets `done` with evidence, the goal is `done`. Otherwise it becomes `missed`, and the report asks the owner to choose: extend (`/goals edit ID -due DATE`), change the target, or drop it. A missed goal runs no more check-ins until the owner picks.
6. **The owner can close a goal** at any time: `done`, `drop`, or `reopen`. Closing a goal cancels its open questions, pauses its schedule and leaves its cards alone. The cards are real work, and the owner may still want them.

`ask` in the goal's config only sets the default person to ask. The agent may still ask another agent in a check-in, through the board.

## Approvals and spending limits

Goals give an agent a reason to act. They don't give it permission. Every rule that applies to a scheduled run applies to a check-in and to the work it starts.

- **Permission mode, toolsets, sandbox and egress** are the agent's own. A goal has no fields for any of them.
- **Approvals** in a check-in are asked in the goal's report chat (the delivery chat of the goal's schedule) and wait 15 minutes, as for any scheduled run. Saved approval rules never answer for a check-in, because it isn't a typed turn. With no report chat and no home, calls that need approval are denied, unless the agent has a reviewer and the check-in isn't tainted.
- **Board cards and delegated tasks** made by a check-in ask in a home chat, as handed-off work does today.
- **Tainted goals and evidence.** A goal created by a non-clean turn, or a check-in whose evidence holds untrusted text, runs tainted. Every risky call asks a person.
- **Guests** can't create, change or close goals. They can propose one only where `guest_approvals: home` is set, and the owner decides.
- **The agent's budget** (`daily`, `monthly`, `per_turn`) applies to check-ins and to every card and task they start, unchanged. A check-in that would start while the agent is over a limit is recorded as `skipped` with the reason, and the chat gets the usual one notice per limit and period.
- **A goal's own budget** (`budget: {monthly: N}`) is an extra cap on top. Spend is summed over the goal's linked sessions this month. When a goal is over its cap, its check-ins are skipped and the owner is told once. Cards already queued still run under the agent's budget: we don't stop someone else's work because a goal is over.
- **Spending money in the world.** A goal like "spend $500 on ads" pre-approves nothing. Payments, orders and messages to customers go through tools, and those tools' risk and approvals decide, as now.
- **Limits that stop runaway goals.** At most `max_active` active goals per agent (default 5). At most one check-in every 6 hours. A check-in turn has the agent's `max_iterations` and loop guard. An agent can't create goals for itself outside a turn the owner typed, except children of an active goal it already holds.

## Goals, retros and schedules

### Retros

A check-in asks "are we getting there?". A retro asks "how is this agent working?". They stay separate jobs.

- **Retro evidence** gets a Goals section: each goal's check-ins in the period (recorded, skipped, failed), changes of health and status, questions asked and how long they waited, and stalled cards linked to a goal. Items cite `goal:ID` and `checkin:ID/N`.
- **A new action kind, `goal`**, lets a retro propose a change to a goal: cadence, target, due date, `report: changes`, or dropping it. Like `config` and `schedule` actions, a `goal` action is never applied on its own, not even with `apply: safe`. Applying it makes the change for a store goal, or prints the edit for a config goal.
- A retro doesn't run check-ins, and a check-in doesn't change skills, memory or `SOUL.md`.

### Schedules

- **A goal's own schedule** has `goal` set and the name `goal:<id>`. `hk schedules` shows it with a marker. `pause` and `resume` work and change the goal's status to match. `rm` refuses and points to `hk goals drop`. Its prompt is built at run time, so editing the goal changes the next check-in with no schedule edit.
- **Existing schedules can be linked** to a goal: `hk goals link ID -schedule SID`. A linked schedule keeps running as it does now. Its last status and output show up in the goal's check-in evidence, and its sessions count toward the goal's spend. This is how an install with many hand-written schedules can map them to goals first, then retire the ones a goal's check-ins make unnecessary.
- **An agent may make schedules for a goal** with `schedule_create`, which gets an optional `goal` field. The usual rules for `schedule_create` hold, including tainting.

## Commands

### CLI

```bash
hk goals [-agent A] [-all]                     # active, blocked, proposed and missed goals; -all adds closed ones
hk goals show ID                               # fields, check-ins, links, questions, spend
hk goals add -agent sales -title 'Reach $20,000 in monthly revenue' \
  -measure "Revenue for the last full month" -target 20000 -unit USD/month \
  -baseline 12400 -due 2027-03-31 [-checkin weekly] [-to slack:C0SALES] [-ask owner] [-parent ID] [-budget 40]
hk goals edit ID [-title ...] [-target N] [-due DATE] [-checkin SPEC] [-to TARGET] [-report every|changes]
hk goals checkin ID                            # queue an extra check-in now
hk goals pause|resume ID
hk goals done ID -note "..."                   # close as done
hk goals drop ID [-note "..."]
hk goals reopen ID                             # a done, missed or dropped goal back to active
hk goals approve ID                            # a proposed goal
hk goals answer QID TEXT                       # answer an open question
hk goals link ID -card CID | -schedule SID     # link existing work; -unlink to undo
hk goals export [-agent A]                     # YAML for config.yaml
hk goals suggest -agent A                      # see Migration
```

`ID` may be the goal id, a unique prefix of four characters or more, or `AGENT/KEY` for a config goal.

### Chat

```text
/goals                      this agent's goals, with health and next check-in
/goals ID                   one goal: last check-in, plan, open questions
/goals checkin ID
/goals pause ID | /goals resume ID
/goals done ID | /goals drop ID | /goals reopen ID
/goals approve ID
/goals edit ID due 2027-04-30 | target 25000 | checkin "fri 16:00"
/goals answer QID <text>
```

Only the owner can use them. Guests are refused, as with `/retro`. Creating a goal in chat needs no command. The owner says it in plain words and the agent calls `goal_create`.

### Dashboard and API

A Goals page lists goals per agent with health, the next check-in and open questions, and shows a goal's check-ins as a timeline. It uses:

| Request | Body | |
|---|---|---|
| `GET /api/goals?agent=&status=` | | `{"goals": [...]}` |
| `GET /api/goals/{id}` | | One goal with `checkins`, `links`, `questions`, `events` and `spend` |
| `POST /api/goals` | `{"agent", "title", "measure"?, "target"?, "unit"?, "baseline"?, "due"?, "checkin"?, "report_to"?, "ask"?, "parent"?, "budget"?}` | `201` with the goal |
| `PUT /api/goals/{id}` | same fields | `409` for a config goal |
| `POST /api/goals/{id}/{action}` | `{}` or `{"note"}` | `action` is `checkin`, `pause`, `resume`, `done`, `drop`, `reopen` or `approve` |
| `POST /api/goals/questions/{id}/answer` | `{"answer"}` | |

## Naming and the existing `/goal` command

`/goal` today is a session loop: "keep working on this, turn after turn, up to N turns". It ends when the agent says `GOAL DONE` or `GOAL BLOCKED`. Those are different from goals as designed here, which last weeks and run on a calendar. Having both `/goal` and `/goals` would confuse people.

The proposal: rename the session loop to `/loop`, keep `/goal` working as an alias for one release with a one-line notice, then drop the alias. The code's `GoalDone` and `GoalBlocked` markers stay, since the model already knows them. The docs that mention `/goal` follow-ups (approvals, security, sessions, CLI reference) change to `/loop`.

## Migration for existing installs

- **Nothing changes by itself.** The migration only adds tables and two columns with defaults. An install with no `mission` and no `goals` behaves as now. Agents without goals don't get the `goals` toolset, so their prompts and prompt caches don't change.
- **Goals are opt-in per agent.** Adding `mission` or `goals` to an agent, or creating a goal for it, gives that agent the toolset from its next session on.
- **Turning prose into goals.** Many installs keep goals as prose in `SOUL.md` or a workspace brief. `hk goals suggest -agent A` reads those files once, asks the agent's model to pull out candidate goals, and saves them as `proposed`. It shows each with the passage it came from. The owner approves, edits or drops each one. Habakkuk never reads goals out of `SOUL.md` on its own.
- **Mapping existing schedules.** `hk goals link` attaches existing schedules to goals. `hk goals show` then lists, for each linked schedule, how often its output was used in a check-in. That makes it easier to see which schedules a goal's check-ins have made unneeded. Removing them stays a decision for the owner.
- **The importer** (`internal/migrate`) doesn't import goals in the first version. Other systems don't have a matching object.
- **`/goal`** keeps working for one release, as above.

## Tests

Unit tests, in the style of the board and schedule tests:

- **Store:** create, edit, status changes with compare-and-swap; two processes racing on the same goal; `max_active`; parent cycles refused; `goals_config` keeps one row per config key.
- **Config sync:** a new config goal is created with its schedule; a changed field updates the row and the schedule; a removed goal becomes `dropped` with its history kept; a status set from the CLI survives a reload; invalid cadence, past due date and unknown `ask` fail loading with clear errors.
- **Check-ins:** one job per slot when several processes poll; a crash mid check-in resumes without a second report (the delivery id is the same); no late check-ins past an hour; a check-in still running makes the next slot skip; the kickoff runs once; the due-date slot is added.
- **`goal_checkin`:** `done` without evidence is refused; unknown or unlinked card ids are refused; a second call replaces the first; a turn ending without a call records `failed`; two failures in a row tell the owner once.
- **Links and spend:** cards made in a check-in carry `cards.goal`; card results come back to the check-in session; spend sums only linked sessions; a goal over its own budget skips check-ins and tells the owner once, while queued cards still run.
- **Safety:** a goal from a tainted turn is `proposed` and `tainted`; its check-ins start tainted; saved rules never answer in a check-in; approvals ask in the report chat; no report chat and no home means risky calls are denied; guests can't create or close goals and can propose only with `guest_approvals: home`; tainted check-ins cut text to 280 characters with no links.
- **Questions:** an owner question appears in the report; an answer from `/goals answer` or `goal_note` triggers one early check-in a day at most; one reminder after `remind_after` and no more; a question to an agent becomes a linked card.
- **Holds (after #30):** a held agent gets no check-in slots, and after `hk resume` a slot under an hour late runs.
- **Retros:** the evidence lists goals with citations; a `goal` action is never applied with `apply: safe`; applying it to a config goal prints the edit.
- **Commands:** `hk goals` output and flags; `/goals` parsing; owner-only; `/goal` still works with its notice.

Conversation cases (#32), saved from real turns once the feature runs:

- "get the business to 20K monthly revenue by March" creates one goal with target 20000, a due date of March 31, and asks before guessing anything it can't read.
- "can you also look after hiring" from a guest in a shared channel doesn't call `goal_create`.
- A check-in with a stalled card re-plans and asks, rather than repeating the old plan.

An end-to-end test with a fake model runs `hk serve` against a scratch home: a config goal, its kickoff, a weekly check-in that creates a card, the card finishing on another agent, the result reaching the check-in session, and the next report showing it done.

## Build order

1. Store, migration, config sync, `hk goals` CLI, and check-ins through the schedule path with `goal_checkin` and reports. No dashboard yet.
2. Board and schedule links, questions and reminders, the due-date flow, retro evidence and the `goal` retro action.
3. Dashboard page and API, per-goal budgets, `hk goals suggest`, and the `/goal` rename.

Each step is its own pull request with docs and tests.

## Open questions

1. **Name.** Rename the session loop from `/goal` to `/loop` and use "goals" for this feature, as proposed? Or keep `/goal` and call this something else ("objectives")?
2. **Goals from chat.** Should a goal from a clean owner message be active at once, with Habakkuk echoing the saved fields, as proposed? Or should every chat goal wait for a "yes" first?
3. **Goals for other agents.** May an agent (an orchestrator) set goals for other agents under one of its own goals, like a manager does for a team? The proposal says no in the first version: it creates them as `proposed` and the owner approves. Allowing it needs a rule for who may set goals for whom.
4. **Where the mission lives.** A `mission` key in the config, as proposed, or a `## Mission` section in `SOUL.md` that Habakkuk reads?
5. **How often to report.** Every check-in by default, or only on change (`report: changes`) by default?
6. **Measuring with a script.** Should a goal take an owner-only `measure_run` command, like a script schedule, that prints the current value? That gives a trusted number with no model call, for things like revenue from an accounting export. Like script schedules, only the CLI and config could set it.
7. **Per-goal budgets.** Needed in the first version, or is the agent's own budget enough to start?
8. **Who closes a goal.** May the agent mark a goal `done` on its own evidence, as proposed (the owner can reopen it)? Or should `done` wait for the owner's yes?
9. **Order with open work.** Land after #30 (holds) and #31 (people), so check-ins are held by `hk stop` from the start and goals record the right person? Nothing here needs them to work.
