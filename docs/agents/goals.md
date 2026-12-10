---
title: Goals
description: "Give an agent a mission and dated goals. It checks its own progress on a cadence, re-plans, asks when it's stuck and reports to its home chat, with no schedules to write."
order: 10
---

A goal is an objective an agent works on for weeks, with a date: "reach $20,000 in monthly revenue by March", "sign ten new office contracts by the end of February". You give an agent its goals the way you'd brief a new hire. Habakkuk then runs a **check-in** on each goal on a cadence. In a check-in the agent measures where things stand, judges whether it's on track, re-plans, hands out work through the [board](board.md) and `delegate`, and records the result. Habakkuk writes a short report from that result and sends it to the agent's home chat.

You don't write a schedule for any of it. Each goal owns one, and its check-ins run with the same rules as any scheduled run.

## Give an agent a mission and goals

```yaml
goals:                              # optional; defaults for every agent
  checkin: weekly                   # daily | weekly | "mon 09:00" | a cron expression
  max_active: 5                     # active goals per agent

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
      ten-offices:
        title: Sign ten new office contracts
        measure: Signed contracts in the CRM with a start date
        target: 10
        unit: contracts
        due: 2027-02-28
        parent: revenue-20k
```

- `mission` is one paragraph on what the agent is for. It goes into the agent's system prompt after `SOUL.md`, with a list of its open goals. `SOUL.md` still says who the agent is and how it behaves.
- The key under `goals:` (`revenue-20k`) is the goal's stable name. Change the fields and the goal changes; remove the key and the goal is dropped, with its history kept.
- `due` is a date in the config's `timezone` and means the end of that day. Leave it out for an ongoing goal.
- `target` is the number to reach. Leave it out for a goal that can only be judged, such as "have a hiring plan the owner approves".
- `checkin` is `daily` (09:00), `weekly` (Monday 09:00, the default), `daily 08:30`, a day and a time (`"fri 16:00"`), or a cron expression. Check-ins come at most once every 6 hours; more often than that is a [schedule](schedules.md)'s job.
- `report_to` sends reports to another chat (`CHANNEL:CONVERSATION[:THREAD]`); the default is the agent's `home`.
- `report: changes` reports only when health or status changes, a question is asked, or the goal ends. The default, `every`, reports after each check-in.
- `ask` is who answers when the goal is blocked: `owner` (the default) or another agent's name.
- `parent` names another goal of the same agent by its key, or `AGENT/KEY` for another agent's.

`hk serve` syncs these goals into `control.db` when it starts and when you save `config.yaml`. An agent with a mission or goals gets the `goals` toolset even when its `toolsets` list leaves it out.

## Give a goal in chat

Tell the agent in plain words: "get the business to 20K monthly revenue by March, check in every Monday". It saves the goal with `goal_create`, and Habakkuk itself posts what was saved, with the weekday of the due date and the first check-in time:

```text
Goal saved (gol_4f1c...): Reach $20,000 in monthly revenue
- Target: $20,000 (from $12,400)
- Due: Wednesday, March 31, 2027
- Check-ins: weekly, next Mon Dec 14 09:00
- Reports go to slack:C0SALES
Wrong? Tell me, or /goals edit gol_4f1c due YYYY-MM-DD
```

A misread date shows at once. Fix it by saying so, or with `/goals edit`.

Only a message you typed yourself, one to one, makes an active goal. Any other turn (one that had read web pages or files, a schedule, a board card, a sub-agent) saves the goal as **proposed**: it runs nothing, and you're asked in the agent's home chat to `/goals approve ID` or `/goals drop ID`. A guest can't set goals at all, unless the channel has `guest_approvals: home`; then the guest's goal is proposed to you the same way.

An agent may break a goal it holds into smaller goals under it. Those start active. It can't set goals under another agent's goal.

From the terminal:

```bash
hk goals add -agent sales -title 'Reach $20,000 in monthly revenue' \
  -measure "Revenue for the last full month" -target 20000 -unit USD/month \
  -baseline 12400 -due 2027-03-31 -checkin "mon 09:00"
```

## Check-ins

A new goal's first check-in runs within a minute. It's the agent's first day on the goal: it restates the goal, says how it will measure progress, lays out a plan for the first period and lists what it needs from you.

After that, each check-in is a turn in a fresh session. Before it starts, Habakkuk gathers the evidence from its own records, with no model: the goal and its numbers, the time used against the progress made, the parent and child goals, the last four check-ins with their plans, and the board cards linked to the goal with their results. The agent then:

1. measures the current value with its tools, and says where the number came from;
2. judges `on_track`, `at_risk` or `off_track`;
3. reviews the last plan, step by step;
4. re-plans the next period;
5. acts: board cards for longer work, `delegate` for quick questions, small things now;
6. asks one clear question if it can't go on without you;
7. ends by calling `goal_checkin` with the result.

A check-in that ends without `goal_checkin` is recorded as failed. Two failures in a row tell you once.

## Reports

Habakkuk writes the report from what the agent recorded, so it looks the same every time:

```text
Goal: Reach $20,000 in monthly revenue (due Wed Mar 31, 16 weeks left)
At risk. Now $13,900 of $20,000 (was $12,400 at the start; 20% of the way there, 25% of the time used).
Up $1,500 since the baseline, but the pace reaches about $18,500 by March.

Next
- Follow up the four quotes sent in November (card crd_7a1)
- List 30 office managers in the north end (card crd_7a2)

Needs you
- May I offer 10% off the first month for new office contracts?
  Reply here.
```

Each report is sent once, even if Habakkuk restarts during a check-in. A goal that stays blocked on the same question gets a one-line report until something changes. A check-in isn't also reported through `report_home`, so the home chat doesn't get the same news twice. With no `report_to` and no `home`, reports stay in `hk goals show`.

## Done, blocked, paused

- The agent may mark a goal **done**, but only with evidence that the target is met. The report says so, and `/goals reopen ID` undoes it.
- **Blocked** means the goal can't move without an answer. Check-ins keep running so the agent notices when things change. Blocked goals are listed first in `hk goals`.
- **Paused** stops the check-ins. **Dropped** ends the goal and keeps its history. Neither touches the cards the goal started: they're real work, and you may still want them.

## Goals never widen what an agent may do

A goal gives an agent a reason to act, never a permission.

- Check-ins run with the agent's own permission mode, toolsets, sandbox and budget.
- Calls that need approval are asked in the goal's report chat, as for a scheduled run, and saved approval rules never answer for them. With no report chat, they're denied.
- A goal from a turn that had read outside content stays **tainted** after you approve it. Its check-ins start tainted, and their recorded text is cut to 280 characters with no links.
- A check-in that would start while the agent is over a spending limit is skipped.
- At most `max_active` active goals per agent (default 5), and at most one check-in every 6 hours.

## Commands

```bash
hk goals [-agent A] [-all]            # open goals; -all adds done, missed and dropped ones
hk goals show ID                      # fields, check-ins, links and history
hk goals add -agent A -title T [...]  # see above
hk goals edit ID [-title ...] [-target N] [-due DATE] [-checkin SPEC] [-to TARGET] [-report every|changes]
hk goals checkin ID                   # an extra check-in now
hk goals pause|resume|done|drop|reopen|approve ID [-note TEXT]
hk goals export [-agent A]            # goals made in chat, as YAML for config.yaml
```

`ID` is the goal's id, a unique prefix of four characters or more, or `AGENT/KEY` for a goal set in `config.yaml`. A goal set in `config.yaml` is edited there; the commands can still pause, resume, close or reopen it.

In a chat, only you (never a guest) can use:

```text
/goals                     this agent's goals, with health and next check-in
/goals ID                  one goal in full
/goals checkin ID
/goals pause ID | resume ID | done ID | drop ID | reopen ID | approve ID
/goals edit ID due 2027-04-30 | target 25000 | checkin "fri 16:00"
```

Check-ins need `hk serve` running. The `/goal` command in [sessions](sessions.md) is something else: it keeps one conversation working turn after turn on a task.

## Not yet

This is the first part of goals. Still to come, as the [design](../contributing/design-goals.md) describes: questions with reminders and answers by `/goals answer`, a final check-in on the due date that decides done or missed, cards made in a check-in linked to the goal on their own, goals in retros, linking existing schedules, per-goal budgets, `hk goals suggest`, and a dashboard page.
