---
title: "Design: agent experience"
description: "A design proposal for how an agent turns real work into lessons with evidence, checks that each change helped, keeps private facts apart from what can be shared, and carries its experience into packs."
order: 5
---

> [!NOTE]
> This is a design proposal. None of it is built. It describes what we plan to build and the choices still open, so the code can be reviewed against it later. The [build order](#build-order) says what comes first.

## The problem

An agent that works for a business for months makes the same kinds of mistakes a new hire makes. The owner corrects it. Today those corrections mostly stay where they were said: in a chat. Some reach the agent's memory through the background review. Some reach `SOUL.md` because the owner, or someone helping the owner, edits it by hand ("stop sending messages that sound like AI wrote them", "do the job in one command, not five"). A weekly retro reads a week of work and proposes changes, and the owner approves them. That is real learning, but it is manual, it forgets its own evidence, and nothing checks later whether a change helped.

We want more than that, for two reasons.

1. **The owner's own agents should get better on their own.** Every correction, approval, denial, retry, failure, slow job and stated preference is a signal. Each one should end up somewhere the agent keeps, with the evidence that produced it: the session, the turn and the owner's own words. Then Habakkuk should check, over the following weeks, whether the change actually stopped the problem. That is a reward signal over time, at the level of instructions and skills.
2. **The experience should be portable.** Once agents are clearly valuable, we plan to offer packs: a sales and marketing agent, say, that another business can install. A pack built from prompts alone is what every agent product already sells. A pack whose lessons were earned on real businesses with real money, each one backed by the case that proves it and a record of how often it held, is something else: an agent with scars. To get there, the lessons have to be separated from the private facts that produced them, and the pack has to keep learning at the buyer's without sending the buyer's data back.

This document designs that layer: capture, learning, the split between private and portable, packaging, and the numbers that show an agent got better.

### What this is not

- **Not model training.** Habakkuk doesn't change model weights. The "policy" that improves is the agent's instructions, skills, notes and test cases. The design keeps the data that a later fine-tuning step would need, but nothing here depends on it. See [open questions](#open-questions).
- **Not a knowledge base.** Facts about the business (prices, clients, people) already live in memory notes and the user profile. A lesson is about *how to work*, and it is only kept if the owner's reaction showed it mattered.
- **Not a log.** Signals are kept so lessons can cite them and numbers can be counted. They are not a second transcript.

## Words used here

| Word | Meaning |
|---|---|
| Signal | One event that says something about how the agent did: a correction, a denial, a retry, a failure, a preference the owner stated. It cites where it happened. |
| Lesson | A short rule about how to work, written so it can apply again: "Ask before offering a discount." It cites the signals behind it and says where it lands. |
| Change | What adopting a lesson changes: a line in the agent's Lessons section, a skill, a memory note, a test case, or an edit only the owner can make. Every change goes through the memory history. |
| Case | A saved turn replayed as a test ([#32](#open-pull-requests-this-design-touches)). A lesson's case is the turn that showed the problem, with the right behavior as the expectation. |
| Check | A measurement of whether a lesson holds: its cases before and after, and how often the problem came back. |
| Proven lesson | A lesson that has a case and has held through its trial period. This is what "a scar" means in this document. |
| Pack | A folder that installs an agent: instructions, skills, lessons, cases, setup questions, and a record of where the lessons came from and how they held. |

## What already exists

The design reuses these parts and adds as little beside them as it can.

| Part | What it gives experience |
|---|---|
| Retro evidence (`internal/knowledge/retro/evidence.go`) | Detectors for corrections ("no, that's not what I asked"), repeated requests, `/undo` and `/undo-memory`, failed and retried jobs, slow turns, approval answers and tool errors, each with a citation (`session:ID`, `job:ID`, `change:ID`). Today they run once a week inside a retro. Capture runs them as things happen. |
| Retro plans and actions (`retros`, `retro_actions` in `memory.db`) | Proposals with a kind, a status and an owner's yes, and a follow-up that judges the last retro's actions as `helped`, `did_not_help` or `unclear`. Lessons give that follow-up numbers. |
| Memory history (`history.db`) | Every change to notes, `USER.md`, `IDENTITY.md`, `SOUL.md` and the agent's own skills, with before and after, who made it, the session, whether the turn was tainted, and undo. Lesson changes are recorded the same way. |
| Background review (`memory.review`) | A model pass over each quiet conversation that saves notes and profile updates. It gains one more output: lesson candidates and links to existing lessons. |
| Skills and the curator | Skills are where task-specific lessons live. The curator's merge and archive rules carry over to lessons. |
| Approvals (`approvals.json`, `tools.Ask`) | Every yes, no and "always" the owner answers is already recorded. Each answer becomes a signal. |
| Untrusted marking | A note written in a turn that read outside content is `trust: untrusted`. Lessons follow the same rule. |
| Goals (`control.db` goals and check-ins) | Measured business numbers over time. These are the delayed outcomes that lessons are eventually judged against. |
| Plugins and the skills registry (`internal/knowledge/hub`) | Fetch, tree hash, security scan, lock file and update with a diff. Packs install through the same machinery. |

### Open pull requests this design touches

| PR | What it changes | How experience relates |
|---|---|---|
| #31 memory per person | A `people.Person` for each turn, `owner` for the owner, per-person profiles, shared notes | Only the owner's reactions count as corrections. Person names feed the private vocabulary used before export. |
| #32 conversation cases | Save a turn as a YAML case, replay it with no side effects, judge it | Each lesson gets a case saved from its evidence turn. Checks run cases. Phase 3 needs one addition: replaying with a proposed change that isn't applied yet (an overlay). |
| #33 egress limits, #34 accounts per person | Limits on outbound connections and per-person MCP accounts | No overlap. A pack can't loosen either. |

Nothing here builds on code from those branches. Where a line depends on one, it says so.

## Overview

```text
real work -> signals -> lessons -> changes -> checks -> numbers
                ^                                 |
                +---------- recurrences ----------+
```

1. **Capture.** Habakkuk records signals as they happen, from its own stores, without a model. Each signal keeps the owner's words and a short excerpt of what the agent did, so the evidence outlives transcript retention.
2. **Distill.** The background review, which already reads each quiet conversation, turns that conversation's signals into lesson candidates, or links them to lessons the agent already has. When the owner states a rule in plain words, the agent saves it as a lesson in the same turn.
3. **Adopt.** A lesson becomes a change: a line in the agent's Lessons section, a lesson attached to a skill, a private memory note, a test case, or an edit only the owner can make. Lessons in the owner's own typed words are adopted at once and echoed back. Everything inferred waits for a yes, through the chat or the retro.
4. **Check.** Before a lesson is adopted, its case is replayed with the change and without it. After adoption, Habakkuk counts how often the lesson applied and how often the problem came back. A lesson that holds through its trial is proven. One that doesn't goes back to the retro.
5. **Separate.** Every lesson has a scope. Facts about the business, people, money and credentials are private and never leave the install. Generic lessons can be marked portable, after a deterministic check for private terms and the owner's yes.
6. **Package.** A pack carries portable lessons, their scrubbed cases and a track record. At the buyer's, the same loop runs on top of the pack, and the buyer's own lessons stay private unless the buyer chooses to share.
7. **Measure.** Weekly numbers per agent and per lesson, stored so they survive retention: corrections per 100 of the owner's messages, repeat mistakes, first-try turns, denials, cases passing, time and cost.

## Capture: signals

### Kinds

| Kind | Where it comes from | What is kept |
|---|---|---|
| `correction` | An owner message right after a reply that reads as a correction. Uses the retro's detector (`reCorrection`, with `politeNo` dropping "no thanks"), moved into the new package. | The owner's words and the reply before them |
| `preference` | An owner message that sets a rule: "from now on", "always", "never", "stop", "don't", "I prefer", "next time". | The owner's words |
| `repeat` | The owner sends nearly the same request again (the retro's `repeated` check). | Both messages |
| `denied` | The owner answers no to an approval, or the reviewer denies a call. | Tool, a summary of the input, the reason if one was given |
| `allowed`, `always` | The owner answers yes, or "always". | Tool, a summary of the input |
| `undo` | `/undo` of a turn's file changes. | The checkpoint and the turn |
| `undo_memory` | `/undo-memory`, or a restore through `hk memory restore`. | The history change |
| `failed` | A turn or job that failed, or was interrupted and retried. | An error sample |
| `slow` | A turn longer than `experience.slow` (default: the agent's 30-day 95th percentile, and at least 2 minutes). | The duration and the first tool calls |
| `loop` | A turn with 3 or more tool errors, or the loop guard stepping in. | Tools and counts |
| `rejected` | A retro proposal or a lesson the owner rejected. | The proposal |
| `praise` | An owner message like "perfect", "great, sent it" right after a reply. | The owner's words |
| `outcome` | A goal check-in that moved the measured value or changed health; a card that ended blocked. | The goal, the value, the card |
| `stated` | The owner's `/lesson TEXT`, or the agent's `lesson_save` from the owner's words. | The owner's words |

Approval timeouts and runs nobody could approve are not signals about the agent's judgement, so they aren't recorded here. Retros still see them.

### Rules for capture

- **Only the owner's reactions count.** A message from a guest isn't a correction of the agent: retros already treat it that way. With #31, the test is the turn's person key being `owner`. Before #31, it's the existing owner test the permission policy uses. Customer reactions are business outcomes, and are left for later (see [open questions](#open-questions)).
- **As it happens, not weekly.** Detection runs at the point where the event already passes through Habakkuk: the channel gateway after it resolves who sent a message, `tools.Ask` when an approval is answered, the checkpoint code on `/undo`, the history on a restore, the job queue on a failure or retry, the runner when a turn ends. Each detector is a cheap function. None calls a model.
- **Evidence that outlives the transcript.** A signal keeps the owner's words (at most 400 characters) and what the agent had said or tried (at most 400 characters), both through the log redactor and `memory.CheckSecrets`. Transcripts are pruned after `retention.days`; a lesson's evidence must not be.
- **Tainted turns.** A signal from a turn that read outside content keeps `tainted`. A lesson built only from tainted signals starts tainted (see [Adopting](#adopting-a-lesson)).
- **Once per event.** A signal's id is derived from its kind, session, message and turn, so a retried job or a restarted server never records it twice.
- **Retros read signals.** The retro gatherer reads the period's signals from the table instead of running the detectors again. For periods before the migration it keeps the old path.

Signals are kept for `experience.signal_days` (default 365). Signals linked to a lesson are kept as long as the lesson is.

## Lessons

### What a lesson is

A lesson is a Markdown file with frontmatter, like a memory note. The file is what can travel. The evidence behind it stays in the database and never goes into the file.

```markdown
---
id: les_7q2m4k
title: Write to customers like a person texting
status: trial
scope: portable
lands: lessons
applies_when: Writing a message that a customer or a lead will read
trigger: {skills: [email-draft, follow-ups, social-post], tools: [send_email]}
origin: owner
created: 2026-12-11
adopted: 2026-12-11
cases: [ai-sounding-follow-up]
---

Write to customers in short, plain sentences, the way the owner would text.
No openers like "I hope this finds you well", no lists of three, no dashes,
no exclamation marks. Read it back once and cut anything a person wouldn't
say out loud.
```

- `id` is stable for the life of the lesson, and across packs and their versions.
- `status`, `scope` and `lands` are explained below.
- `applies_when` is one line, in plain words, for people and for the review.
- `trigger` is optional and machine-checkable: skills loaded, tools called, channels. It's how Habakkuk counts the turns a lesson applied to, without a model. A lesson with no trigger applies to every owner turn, which makes its numbers weaker, and its page says so.
- `cases` names the test cases that guard it.

Own lessons live in `agents/<agent>/lessons/<id>.md`. Writes to them through file tools always need the owner's approval, as `SOUL.md` does. The lessons package writes them through the memory history, so each adoption, edit and retirement has a change id and an undo.

### Status

```text
candidate -> proposed -> trial -> proven
                 |          |        |
                 v          v        v
             rejected   not_holding  dormant -> retired
```

| Status | Meaning |
|---|---|
| `candidate` | The review found a pattern but it isn't worth asking about yet: one weak signal. Not shown to the owner. Becomes `proposed` when a second signal links to it, or is dropped after 60 days. |
| `proposed` | Waiting for the owner's yes. Runs nothing. |
| `trial` | Adopted. In the prompt or the skill, and being watched. |
| `proven` | Held through its trial: no recurrences in at least `experience.trial_days` (default 14) and `experience.min_exposures` (default 10) turns it applied to, and its cases pass. Still watched. |
| `not_holding` | The problem came back during the trial, or a case failed after adoption. Still in the prompt. The next retro must propose something: a stronger wording, moving it to a skill, a hook or a rule, or retiring it. |
| `dormant` | Hasn't applied to a single turn in 90 days. Left out of the prompt, kept in the record. |
| `retired`, `rejected` | Out. The file moves to `lessons/.trash/` and its history stays. |

A recurrence on a proven lesson puts it back on trial, with a note.

### From signals to lessons

There are three paths, from most direct to least.

1. **The owner says it.** "From now on, do the whole job in one command." The agent calls `lesson_save` with a lesson in its own words and the owner's words as the source. In a clean, typed turn from the owner, one to one, the lesson goes straight to `trial`. Habakkuk, not the model, then posts what was saved:

   ```text
   Lesson saved (les_3c81): Do a job in one command
   "Run the whole job as one command or one script, not a string of
   separate steps. Ask only when a step needs a yes."
   From your words: "do the job in one command, stop doing it in pieces"
   Wrong? /lessons edit les_3c81, or /lessons undo les_3c81
   ```

   `/lesson TEXT` does the same with no model in between: the owner's text is the lesson. Any other turn saves the lesson as `proposed`. `/lesson` and `/learn` are different: `/learn` studies a source and writes a skill.

2. **The review distills it.** When the background review reads a quiet conversation that had signals, it is also shown the agent's active lessons (titles and rules) and asked to return, for each signal: a new candidate lesson, a link to an existing lesson as more evidence, a link as a **recurrence** (the agent broke a lesson it already has), a link as an **override** (the owner contradicted a pack lesson), or nothing. A session with no signals costs nothing extra. The review proposes a scope and says why.

3. **The retro groups it.** The weekly retro sees every signal of the period, the lessons that are on trial or not holding, and their numbers. It may propose new lessons from patterns no single conversation showed (three denials of the same kind of call across a week), and it must say something about every lesson that is `not_holding`. Lesson proposals are a new retro action kind, `lesson`, applied through the existing `hk retro apply`.

The review and the retro both write through one store call, `experience.Propose`, which merges near-duplicates the way the curator merges skills: a candidate that says the same as an existing lesson becomes evidence for it, not a second lesson.

### Where a lesson lands

| `lands` | What adopting it changes | When it fits |
|---|---|---|
| `lessons` | A line in the agent's Lessons section of the system prompt | A rule about how to work that applies across tasks |
| `skill:NAME` | The lesson is shown at the end of that skill when it's loaded, under "Lessons learned" | A rule for one kind of task. Keeps the prompt small. The skill file itself isn't rewritten, so bundled and installed skills can carry lessons too. |
| `memory:SLUG` | A private memory note | A fact about this business: "the dental office on Main Street pays late" |
| `case` | Only a test case | The agent already knows the rule but slipped once. A case guards it with no new instruction. |
| `owner` | A change only the owner can make: config, a saved approval rule, a schedule | Printed as an exact edit, as retros do for config. Never applied by Habakkuk. |

### The Lessons section

The prompt of each new session gets a `## Lessons` section after `SOUL.md` and the mission. It lists every own lesson in `trial`, `proven` or `not_holding` that lands in `lessons`, one title and rule each, newest proven first. Pack lessons follow under their own heading. Like the memory list, it's a snapshot taken when the session starts, so prompt caching holds within a session.

The section is capped at `experience.prompt_chars` (default 6,000 characters, the same cap as `USER.md`). When adopting a lesson would go over the cap, the lesson is still adopted, and the retro is asked to propose which lessons move into skills or merge. Habakkuk never silently drops one from the prompt.

### Adopting a lesson

| Origin | Starts as | Notes |
|---|---|---|
| `/lesson TEXT` or `lesson_save` in a clean, typed owner turn | `trial` | Echoed back with an undo. |
| `lesson_save` in any other turn | `proposed` | Tainted if the turn read outside content. |
| The review | `candidate` or `proposed` | Never adopted by the review itself. |
| A retro, applied by the owner | `trial` | Recorded as the owner's change, as retro changes are today. |
| A retro with `apply: safe` | `proposed` | Lessons change behavior the way `SOUL.md` does, so `apply: safe` never adopts one on its own. See [open questions](#open-questions). |
| `hk lessons add`, the dashboard | `trial` | The owner, directly. |
| A pack | `trial` (pack layer) | See [Packs](#packs). |

A lesson from a tainted turn stays `tainted` after approval. It can't be marked portable until the owner vouches for it with `hk lessons trust ID`, as with notes.

## Learn: checking that a change helped

### Before adoption: cases

- **A case for every lesson that has a turn.** When a lesson is proposed from a signal that cites a turn, Habakkuk saves that turn as a case (the #32 save path, with its redaction and secret checks), named after the lesson. The expectations are filled from the lesson, not from what happened: the lesson's rule becomes an `expect:` sentence, and a denied call becomes a `must_not_call` entry. The owner can edit the case. If the save is refused for a secret, the lesson says it has no case.
- **Replay with the change, before it's made.** The case runner gets an overlay: the system prompt is built with the proposed Lessons section or skill text, without writing anything. A good lesson makes its own case pass. Running it without the change too shows that the case really reproduces the problem. Both results go on the proposal: "case ai-sounding-follow-up: fails today, passes with this lesson".
- **The whole suite, so a fix doesn't break something else.** The agent's other cases run with the overlay as well. A case that passed before and fails with the change is listed on the proposal, in red in the dashboard. It doesn't block the owner; it blocks nothing else either, since nothing else adopts lessons.
- **Cost.** Replays are real model calls under the agent's budget, as #32 already does. Each proposal runs its own case twice and the suite once. With `experience.check: own` only the lesson's own case runs; with `off` none do.

Lessons adopted at once from the owner's words are checked right after adoption, and the owner hears only if a case breaks.

### After adoption: the trial watch

Each week, a small job with no model (`experience-week`) counts, for every lesson on trial or proven:

- **Exposures:** turns in the week that the lesson applied to, from its `trigger` (skills loaded, tools called, channels), read from the transcripts.
- **Recurrences:** signals the review linked to the lesson as a recurrence.

The counts are stored per lesson per week, so they survive transcript retention. At the end of the trial, a lesson with no recurrences, at least `min_exposures` exposures and passing cases becomes `proven`. A lesson with a recurrence becomes `not_holding` at once, not at the end of the trial. A lesson that hasn't had enough exposures stays on trial and says "too few to tell".

### The reward signal

For one lesson, the signal is the rate of the problem before and after:

- **Before:** the signals behind the lesson in the 30 days before adoption, over the exposures in those 30 days.
- **After:** recurrences since adoption, over exposures since adoption.
- **Cases:** pass or fail, now and at each check.

For one agent, it's the weekly numbers in [Measure](#measure). Together they answer the question a retro follow-up answers today in words ("helped", "didn't help", "unclear"), with counts. The retro follow-up keeps its verdicts, and for actions that carried a lesson it must cite the lesson's numbers.

Two limits are stated plainly in the design rather than hidden:

- **Credit is per lesson, not per week.** When three lessons are adopted in the same week, the agent-wide numbers can't say which one helped. Each lesson's own exposures, recurrences and cases can. That's why every lesson gets a trigger and a case where it can.
- **Outcomes are slow and noisy.** A goal's revenue number moves for many reasons. Outcome signals are shown next to the lessons adopted in the same period, as context. They aren't credited to any lesson in this design.

### What is never automatic

- No lesson is adopted without the owner: their own words, their yes, or their apply.
- No lesson changes config, permissions, approvals, schedules or budgets. Those land as `owner` and are printed.
- `not_holding` never removes a lesson on its own. The retro proposes, the owner decides.
- Pinned lessons (`hk memory pin lesson:ID`) are left alone by merges and by the dormant rule.

## Private and portable

### Three layers in every install

| Layer | What it holds | Ever leaves the install? |
|---|---|---|
| Private facts | `USER.md`, people's profiles, memory notes, workspace files, `.env`, `config.yaml`, approval rules | Never |
| Private evidence | Signals, transcripts, the owner's words, session and turn ids, goal numbers, money | Never as text. Only as counts, and only if the owner turns sharing on. |
| Lessons and cases | Lesson files and their cases | Only lessons with `scope: portable`, and only cases that were scrubbed and approved one by one |

### Scope

Every lesson has `scope`: `undecided` (the default), `private` or `portable`. Undecided is treated as private everywhere.

- **The review suggests a scope** with a reason. It never sets `portable` itself.
- **A deterministic check can force `private`**, and only the owner editing the text can clear it. The check runs on the lesson's title, rule and `applies_when`. See below.
- **A mixed lesson is split.** "Don't quote the dental office on Main Street a monthly rate, they pay late, ask for a deposit" becomes a private memory note ("The dental office on Main Street pays late") and a lesson that can travel ("Before quoting a client who has paid late before, check their payment record and ask for a deposit first"). The review proposes the split. The note stays linked to the lesson locally, and the link never travels.
- **The owner marks portable**, per lesson: `hk lessons scope ID portable`, or in the dashboard. Marking a lesson portable shares nothing by itself. It only makes the lesson eligible for an export the owner runs.

### The private check

Before a lesson can be portable, and again when it's exported, its text is checked against:

- **The install's private vocabulary**, built without a model: names in `USER.md` and in people's profiles (#31), contact names the agent saved, chat and workspace names from the config, the agents' own names, and `experience.private_terms`, a list the owner fills with business names, product names and domains.
- **Patterns:** email addresses, phone numbers, street addresses, web addresses outside a short list of public sites, sums of money, account and card numbers, ids that look like chat or channel ids, and everything `memory.CheckSecrets` refuses.

A hit names the word and where it is. The lesson stays private until its text changes. This check is a tripwire, like the skill scan: a clean check doesn't prove a lesson is free of private facts, so the owner still reads every lesson before it is exported.

### Making a case portable

A case recorded from a real turn is full of the business: the customer's name, the price, the street. A portable case is a rewrite of it, with every private term replaced by a stand-in (`Example Cleaning Co.`, `Sam`, `$1,200`) and the structure kept: the same tools, the same order, the same kind of mistake. The model proposes the rewrite, the private check runs on the result, and the owner sees the case side by side with the original before approving it. A case that can't be scrubbed stays private. It still counts in the lesson's record as "proven on N private cases".

### Lessons from outside content

A lesson built only from tainted signals stays tainted, and tainted lessons are never exported, even after the owner approves them for local use. The owner can vouch with `hk lessons trust ID`. This keeps text planted in a web page or an email from turning into an instruction that ships to other businesses.

## Packs

### What a pack holds

```text
sales-and-marketing/
  habakkuk-pack.yaml        manifest
  agents/sales/SOUL.md      who the agent is
  skills/<name>/SKILL.md    how to do each kind of task
  lessons/<id>.md           portable lessons, with their record
  cases/<name>.yaml         scrubbed cases, the pack's test suite
  knowledge/                reference material with no private facts
  templates/                profile and setup templates
  RECORD.yaml               the pack's track record
```

The manifest follows the draft pack format already in use, with three keys added:

```yaml
name: sales-and-marketing
version: 1.3.0
description: Find, follow up and win local service clients over chat and email.
requires: ">=0.6.0"
publisher: habakkuk.ai

agents:
  sales:
    soul: agents/sales/SOUL.md
    toolsets: [core, memory, skills, schedule, board]
    permission: workspace
    approvals: reviewer

skills: skills
knowledge: knowledge
user_profile: templates/profile.md
lessons: lessons              # new: portable lessons, layered under the buyer's own
cases: cases                  # new: the pack's suite, run on install and on every update
record: RECORD.yaml           # new: where the lessons came from and how they held

setup:
  - id: business
    ask: What do you sell, and where?
  - id: facts
    ask: What can we truthfully say about you? Nothing else will ever be claimed.

schedules: [...]
plugins: [...]
env: [...]
```

A pack lesson's frontmatter carries its own record, with no names in it:

```yaml
record:
  businesses: 2           # installs it was learned or confirmed on
  since: 2026-09
  exposures: 380
  before: 6 in 41         # the problem before adoption, over exposures
  after: 1 in 339
  cases: {portable: 3, private: 4}
```

`RECORD.yaml` sums the pack: how many businesses and months the lessons came from, how many lessons are proven, how many have cases, and the suite's results on each model the publisher tested. It holds counts and dates by month, never names, money or words.

### Installing

```bash
hk packs install sales-and-marketing          # from the default registry
hk packs install github:owner/repo/pack@<commit>
hk packs show sales-and-marketing             # manifest, every lesson in full, the record
```

1. **Fetch, hash, scan and lock** through the same code as `hk plugins install`: staging folder, limits, tree hash, the security scan (lesson files are scanned too, for instructions to fetch, run or send things), the lock file, backups.
2. **Show** what will be installed: agents, skills (and which ship scripts), every lesson, schedules, setup questions, variables needed, and the record. Lesson text is plain Markdown and is shown in full by `hk packs show`.
3. **On the owner's yes**, create the agent (or attach the pack to an existing one with `-agent NAME`), ask the setup questions in the terminal or in the agent's home chat, and write the answers into the agent's own profile and workspace. Answers are the buyer's private facts.
4. **Run the pack's suite** against the buyer's model chain and report the results. A failing case doesn't block the install, but it's shown: the buyer's model may differ from the publisher's.
5. **Schedules start paused.** The owner resumes them. A pack never starts work on its own at install.

Skills from a pack follow the rules for installed skills: one that ships scripts stays off until `hk skills approve`.

### Layers

| Layer | Folder | Wins over |
|---|---|---|
| Own lessons | `agents/<agent>/lessons/` | Everything below |
| Pack lessons | `packs/<pack>/lessons/` | Bundled defaults |

- **The buyer's word wins.** When the owner corrects something a pack lesson told the agent to do, the review links the correction as an override. The proposal is an own lesson with `overrides: <pack lesson id>`. Once adopted, the pack lesson is left out of this agent's prompt and its own lesson takes its place.
- **Pack lessons are read-only.** The buyer edits by overriding, so updates can still be applied.
- **Pack lessons can't widen anything.** A pack lesson may only land in `lessons` or `skill:NAME`. Anything that would land as `owner` is dropped at export, and refused at install.

### Growing at the buyer's

The whole loop runs at the buyer's exactly as at the publisher's. The buyer's agent captures signals, forms its own lessons, checks them, and shows the same numbers. Its own lessons are private by default.

Pack lessons are watched too. For each one, the install counts exposures, recurrences and overrides, so the buyer can see "this pack lesson applied 40 times here and failed twice". A pack lesson that keeps failing at the buyer's goes to their retro like any other.

### Updating

```bash
hk packs update [NAME]
```

The update shows a diff: lessons added, changed and retired, skills changed, cases added. Before switching, Habakkuk replays the pack's suite *and the buyer's own cases* with the new version as an overlay, so a pack update that would break something the buyer taught their agent shows up before it's applied. The buyer's overrides stay. When a pack lesson the buyer overrode has changed, the update says so and keeps the override. Nothing switches without the owner's yes.

### Sharing back

The buyer chooses, per pack:

```yaml
experience:
  share:
    sales-and-marketing: off      # off (default) | counts | lessons
```

- **`off`** sends nothing. Ever.
- **`counts`** sends, once a week, per pack lesson: exposures, recurrences and overrides, and the pack suite's pass count. No text, no ids from the install, no names.
- **`lessons`** adds generic lessons the buyer has marked portable and approved for sharing, one by one. No evidence, no words, no cases unless the buyer scrubbed and approved one.

Everything waits in an outbox first: `hk packs outbox` shows the exact payload. The first send needs the owner's yes. The payload goes to the endpoint the pack's manifest names, over HTTPS, and nowhere else.

### How a pack version is built

The publisher is just another install. For our own agents:

1. `hk lessons export -agent sales -to ./packs/sales-and-marketing` writes every lesson that is portable, proven and not tainted, with its record, plus every case the owner approved as portable. It runs the private check again and refuses on a hit.
2. Lessons shared by buyers arrive as candidates for the publisher. Each must come with a case (written by the publisher if the buyer sent none), pass the private check, and pass the full suite before it is merged. Nothing is merged by itself.
3. The suite runs on every model the pack claims to support. `RECORD.yaml` is rebuilt from the counts.
4. The version is tagged and the registry entry pins its tree hash, as skills are pinned today.

## Measure

### An agent's numbers

`experience-week` computes and stores these per agent, per week, so trends survive transcript retention:

| Number | How it's counted |
|---|---|
| Corrections per 100 of the owner's messages | `correction` and `repeat` signals over the owner's messages to the agent |
| Repeat mistakes | Recurrences of lessons the agent already had. The number a scar should drive to zero. |
| First-try turns | Owner turns followed by no correction, repeat, undo, retry or failure |
| Denials per 100 approvals asked | `denied` over approvals the owner answered |
| Cases passing | The agent's suite at the last run, own and pack cases |
| Median and 95th percentile turn time | From turn jobs |
| Cost per turn | From `usage.db` |
| Lessons | Proven, on trial, not holding, waiting for the owner |
| Goals | Health of the agent's goals, from their check-ins, as context |

```bash
hk experience [-agent A] [-weeks 8]
```

```text
sales                                  this week   4 weeks ago   8 weeks ago
Corrections per 100 of your messages   3.1         6.8           11.2
Repeat mistakes                        0           2             3
First-try turns                        91%         84%           77%
Denials per 100 approvals              4           9             15
Cases passing                          47 of 48    39 of 41      12 of 12
Median turn time                       38s         41s           52s
Cost per turn                          $0.06       $0.07         $0.07
Lessons: 31 proven, 6 on trial, 1 not holding, 2 waiting for you
```

### A lesson's numbers

```bash
hk lessons show les_7q2m4k
```

```text
les_7q2m4k  Write to customers like a person texting      proven
From your words, Dec 11: "stop sending messages that sound like AI wrote them"
Before (30 days): 6 corrections in 41 customer messages
Since Dec 11:     0 in 58
Cases: ai-sounding-follow-up pass, quote-reminder pass
Change: chg_19ab (undo with /undo-memory chg_19ab)
```

### Honest numbers

- **Counts beside every rate.** "0 in 58", never "100% better".
- **Too few to tell.** Under 20 exposures, a lesson shows its counts and "too few to tell", and is never called proven on rates.
- **No single score.** An "experience score" would be easy to game and hard to read. The numbers above stay separate.
- **What a buyer sees** comes from `RECORD.yaml`: months and businesses behind the pack, proven lessons with cases, suite results per model, and per lesson the before and after counts. A pack page can say "Built from 7 months of work on 3 businesses. 31 proven lessons, each with a test that shows it. 115 of 118 tests pass on Sonnet 5.5." It names no business.

### Where the numbers show

- **The retro summary** gains a short Experience part: "Learned: 2 lessons (1 needs a yes). Held: 5 on trial, no repeats. Corrections: 4 this week, 9 last week."
- **The dashboard** gets an Experience page per agent: the weekly numbers as small charts, the lessons by status, each lesson's evidence (the owner's words, linked to the session) and checks.
- **The API:** `GET /api/experience/{agent}`, `GET /api/lessons/{agent}`, `GET /api/lessons/{agent}/{id}`, `POST /api/lessons/{agent}/{id}/{action}`.

## Commands

### CLI

```bash
hk signals [-agent A] [-since 7d] [-kind K]       # what was captured, with citations
hk lessons [-agent A] [-status S]                  # by status, waiting for you first
hk lessons show ID                                 # text, evidence, checks, numbers
hk lessons add -agent A [-lands skill:NAME] TEXT
hk lessons approve|reject|retire|restore|trust ID
hk lessons scope ID private|portable
hk lessons check ID                                # run its cases now, with and without it
hk lessons import -agent A                         # turn rules in SOUL.md into lessons
hk lessons export -agent A -to DIR [-dry-run]      # portable, proven lessons and approved cases
hk experience [-agent A] [-weeks N]
hk packs install|show|list|update|remove NAME
hk packs outbox | share
```

### Chat

```text
/lesson TEXT          save a lesson in your words; it applies at once
/lessons              this agent's lessons, waiting for you first
/lessons ID           one lesson with its numbers
/lessons approve ID | reject ID | retire ID | undo ID | edit ID TEXT
/experience           the agent's numbers for the last four weeks
```

Only the owner can use them, as with `/retro`.

### Agent tools

A `lessons` toolset, on by default with `memory`: `lesson_save` (save a lesson from what the owner said; its status depends on the turn, as above), `lesson_list` and `lesson_show` (read-only). The agent can't change a lesson's status or scope.

## Data model

One migration in `memory.db`, next to the retro tables, owned by a new package `internal/knowledge/experience`. Lesson files are the source of truth for lesson text; these tables hold state, evidence and numbers.

```sql
CREATE TABLE signals (
	id       TEXT PRIMARY KEY,            -- derived from kind, session, seq and turn
	agent    TEXT NOT NULL,
	kind     TEXT NOT NULL,
	session  TEXT NOT NULL DEFAULT '',
	seq      INTEGER NOT NULL DEFAULT 0,  -- the message that carried it
	turn     TEXT NOT NULL DEFAULT '',    -- the job of the turn it is about
	person   TEXT NOT NULL DEFAULT 'owner',
	words    TEXT NOT NULL DEFAULT '',    -- the owner's words, redacted, at most 400 characters
	before   TEXT NOT NULL DEFAULT '',    -- what the agent said or tried, at most 400 characters
	detail   TEXT NOT NULL DEFAULT '{}',  -- JSON: tool, approval, duration, error
	tainted  INTEGER NOT NULL DEFAULT 0,
	lesson   TEXT NOT NULL DEFAULT '',
	link     TEXT NOT NULL DEFAULT '' CHECK (link IN ('','evidence','recurrence','override')),
	at       INTEGER NOT NULL
);
CREATE INDEX signals_agent ON signals (agent, at);
CREATE INDEX signals_lesson ON signals (lesson) WHERE lesson <> '';

CREATE TABLE lessons (
	id         TEXT PRIMARY KEY,          -- les_xxxxxx; a pack lesson keeps its pack id
	agent      TEXT NOT NULL,
	layer      TEXT NOT NULL CHECK (layer IN ('own','pack')),
	pack       TEXT NOT NULL DEFAULT '',  -- name@version for a pack lesson
	path       TEXT NOT NULL,             -- the Markdown file, relative to the home
	title      TEXT NOT NULL,
	status     TEXT NOT NULL CHECK (status IN ('candidate','proposed','trial','proven',
	           'not_holding','dormant','retired','rejected')),
	scope      TEXT NOT NULL DEFAULT 'undecided' CHECK (scope IN ('undecided','private','portable')),
	lands      TEXT NOT NULL DEFAULT 'lessons',
	origin     TEXT NOT NULL CHECK (origin IN ('owner','review','retro','pack','import')),
	overrides  TEXT NOT NULL DEFAULT '',
	trigger    TEXT NOT NULL DEFAULT '{}',
	tainted    INTEGER NOT NULL DEFAULT 0,
	change     TEXT NOT NULL DEFAULT '',  -- the history change that adopted it
	rev        INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	adopted_at INTEGER NOT NULL DEFAULT 0,
	proven_at  INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL
);
CREATE INDEX lessons_agent ON lessons (agent, status);

CREATE TABLE lesson_checks (
	lesson  TEXT NOT NULL,
	n       INTEGER NOT NULL,
	kind    TEXT NOT NULL CHECK (kind IN ('case','suite','watch','followup')),
	verdict TEXT NOT NULL CHECK (verdict IN ('pass','fail','holding','not_holding','too_few','unclear')),
	result  TEXT NOT NULL,                -- JSON: cases and results, counts, the retro that judged it
	at      INTEGER NOT NULL,
	PRIMARY KEY (lesson, n)
);

CREATE TABLE lesson_weeks (
	lesson      TEXT NOT NULL,
	week        INTEGER NOT NULL,         -- Monday 00:00 in the config's timezone, unix seconds
	exposures   INTEGER NOT NULL DEFAULT 0,
	recurrences INTEGER NOT NULL DEFAULT 0,
	overrides   INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (lesson, week)
);

CREATE TABLE agent_weeks (
	agent        TEXT NOT NULL,
	week         INTEGER NOT NULL,
	owner_msgs   INTEGER NOT NULL DEFAULT 0,
	corrections  INTEGER NOT NULL DEFAULT 0,
	repeats      INTEGER NOT NULL DEFAULT 0, -- recurrences of lessons it had
	first_try    INTEGER NOT NULL DEFAULT 0,
	asked        INTEGER NOT NULL DEFAULT 0,
	denied       INTEGER NOT NULL DEFAULT 0,
	cases_pass   INTEGER NOT NULL DEFAULT 0,
	cases_total  INTEGER NOT NULL DEFAULT 0,
	p50_ms       INTEGER NOT NULL DEFAULT 0,
	p95_ms       INTEGER NOT NULL DEFAULT 0,
	cost         REAL NOT NULL DEFAULT 0,
	PRIMARY KEY (agent, week)
);
```

- Status changes are compare-and-swap on `rev`, as the board and goals do.
- `retro_actions.kind` gains `lesson`. Its `action` JSON names the lesson id.
- The memory history gains a `lesson` kind, so `hk memory history`, `/undo-memory` and pins cover lesson files.
- `experience-week` is a durable job with an id from the week, so it runs once per week however often the scheduler looks, and runs whether retros are on or off.

### Config

```yaml
experience:
  capture: true             # false records no signals
  trial_days: 14
  min_exposures: 10
  slow: ""                  # default: the agent's 30-day 95th percentile, at least 2m
  check: suite              # suite | own | off: cases run before a lesson is adopted
  prompt_chars: 6000
  signal_days: 365
  private_terms: []         # business, product and place names that must never travel
  share: {}                 # per pack: off | counts | lessons
```

## Migration for existing installs

- **Nothing changes by itself** except that signals start being recorded. Agents get the `lessons` toolset with `memory`, and an empty Lessons section adds nothing to the prompt, so caches hold.
- **Rules already written by hand.** `hk lessons import -agent A` reads `SOUL.md`, asks the agent's model to list the passages that are rules learned from experience, and saves each as a proposed lesson with the passage it came from. On approval, the passage moves from `SOUL.md` into the lesson file, as one history change each, so it is tracked from then on. Imported lessons have no evidence before adoption and say so; their watch starts the day they're approved.
- **Past corrections.** The evidence stored with past retros holds their corrections with citations. The migration copies those from the last 90 days into `signals`, with no model, so the first numbers have a baseline.
- **`/lesson`** is new. `/learn` is unchanged.

## Tests

Unit tests, in the style of the retro and board tests:

- **Detectors:** corrections, polite noes left out, preferences, repeats, praise; guests never produce corrections; the same event recorded once across a retried job; words redacted and capped; a secret in the words refused.
- **Capture points:** an approval yes, no and always each record one signal; `/undo` and `/undo-memory`; a failed and a retried job; a slow turn against the agent's own percentile; a tainted turn marks its signals.
- **Store:** status changes with compare-and-swap; two processes adopting the same lesson; near-duplicate proposals merge; candidates expire; pinned lessons are skipped by merges and the dormant rule.
- **Adoption:** `/lesson` in a typed owner turn is `trial` and echoed; the same words in a tainted or guest turn are `proposed`; a retro with `apply: safe` never adopts one; `owner` landings are printed, never applied; every adoption is a history change that undoes cleanly.
- **Prompt:** the Lessons section lists the right statuses in order, stays under the cap, puts pack lessons after own ones, leaves out overridden pack lessons, and is a snapshot per session; skill lessons appear only with their skill.
- **Checks (needs #32):** a lesson's case is saved from its evidence turn with the rule as an `expect:`; the overlay replay changes the prompt without writing a file; a case that fails without the lesson and passes with it is reported that way; a newly failing suite case is listed.
- **Watch:** exposures from triggers; a recurrence makes a lesson `not_holding` at once; a lesson with too few exposures stays on trial; a proven lesson with a recurrence returns to trial; counts survive transcript pruning.
- **Private check:** every vocabulary source and pattern blocks `portable`; the split puts the private part in a note; a tainted lesson is never exported; export refuses on a hit even when the lesson was marked portable earlier.
- **Packs:** install through the hub path with hash, scan and lock; lessons that land as `owner` are refused; schedules start paused; setup answers go to the buyer's profile; overrides mute a pack lesson for one agent; an update replays the buyer's own cases before switching; `share: off` sends nothing and the outbox is empty; `counts` sends no text.
- **Numbers:** `agent_weeks` matches a hand-counted fixture; "too few to tell" under 20 exposures; the retro summary's Experience part.

Conversation cases (#32), from real turns once phase 2 runs:

- "from now on do the whole thing in one command" saves one lesson with the owner's words as its source, and doesn't also edit `SOUL.md`.
- A guest saying "stop doing that" saves nothing.
- With the lesson on customer messages in the prompt, a follow-up draft has no opener, no dashes and no list of three.

An end-to-end test with a fake model runs `hk serve` against a scratch home: an owner correction, the review proposing a lesson, the owner approving it, its case passing with the overlay, two weeks of turns with no recurrence, the lesson becoming proven, and `hk lessons export` writing it to a pack folder with the private check passing.

## Build order

Phases 1 to 3 make the owner's own agents learn. Phases 4 to 6 are what selling packs needs, and should start only after the first three have run on real agents for some weeks, so the first pack carries real records.

1. **Signals.** The package and migration, detectors moved from the retro, every capture point, `hk signals`, `experience-week` with `agent_weeks`, `hk experience` and `/experience`, retro evidence reading signals, and the 90-day backfill from past retros. No model calls. Numbers start accruing from day one.
2. **Lessons.** Lesson files and the index, `lesson_save`, `/lesson`, `/lessons`, `hk lessons`, the Lessons section with its cap, lessons attached to skills, the history kind, the review's lesson output (candidates, evidence, recurrences, overrides), the retro `lesson` action, and `hk lessons import`.
3. **Checks.** A case from each lesson's evidence turn, the overlay replay (an addition to #32), the suite on proposals, the trial watch with `lesson_weeks`, proven and not holding, retro follow-ups that cite numbers, the Experience part of the retro summary, and the dashboard page.
4. **Private and portable.** Scope, the private vocabulary and patterns, the split, scrubbed cases with side-by-side approval, and `hk lessons export` to a pack folder with `RECORD.yaml`.
5. **Packs.** `hk packs` through the hub, the manifest's new keys, the pack layer and overrides, setup questions, paused schedules, the update gate with the buyer's cases, and per-install counts for pack lessons.
6. **Sharing.** The outbox, `counts` and `lessons` sharing, and the publisher's checks for contributed lessons.

Each step is its own pull request with docs and tests. Step 3 lands after #32; step 4 reads people from #31 when it's there and works without it.

## Open questions

These are the owner's calls. Each has the proposal's default.

1. **Telling you when it learns.** Should the agent say in the chat each time it captures something ("Noted as a lesson")? The proposal says no: capture is quiet, and you hear only when a lesson from your own words is saved (one echo), when a lesson needs your yes, and in the weekly retro.
2. **Your words apply at once.** When you state a rule yourself in a typed one-to-one message, should it apply at once with an undo, as proposed, or wait for a "yes" like everything else?
3. **Inferred lessons always wait.** Lessons Habakkuk works out from denials, retries and patterns wait for your yes, even with `retro: {apply: safe}`. Is that right, or should `apply: safe` adopt lessons that land in a skill?
4. **Where lessons live.** A separate Lessons section with one file per lesson, as proposed, or edits straight into `SOUL.md`, the way corrections are added today?
5. **Private by default.** Every lesson starts private and you mark the portable ones, as proposed. Or should Habakkuk suggest "portable" for lessons that pass the private check, for you to confirm in a weekly batch?
6. **The bar for a lesson to ship in a pack.** Proposed: proven, not tainted, at least one portable case, and the private check passed at export and again at publish. Should it also need to hold on at least two businesses before it ships?
7. **What packs may say publicly.** Are you comfortable with pack pages saying "built from N months on M businesses" with numbers, while naming no business?
8. **Buyer sharing.** Off by default, as proposed. Should buyers who share get something back (credits, a lower price)? And is `counts` acceptable to offer at all, given that even counts say how much a business uses its agent?
9. **Customers as a signal.** A customer who replies "stop texting me" or never answers is a real outcome. The first version counts only your reactions. Should customer reactions become signals later, and with what care for their privacy?
10. **Training data for later.** Corrections are pairs of a bad reply and a better one. Should Habakkuk keep those pairs, private and on the install, so a model could one day be tuned on them? The proposal keeps the data needed (signals keep both texts) but builds nothing for training.
11. **Praise.** Should "perfect" and "thanks, sent" count as positive reward in a lesson's numbers, or only be shown? The proposal shows them and counts only recurrences.
12. **One agent or a team per pack.** The format allows several agents in one pack. Should the first packs be single agents, as proposed, with team packs later?
