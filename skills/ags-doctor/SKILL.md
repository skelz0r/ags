---
name: ags-doctor
description: Answer "why did this ags job not run" or "why did it fail" by reading the daemon's health, the job's configuration and its run history, then propose the fix. Use when the user says a scheduled agent job did not run, ran late, was skipped or failed, or asks whether the ags daemon works. Also when an `ags action` brief says to load it to diagnose a failing precheck or job from the inbox.
---

# ags-doctor

Read before concluding; every command accepts `--json`.

1. `ags doctor --json`: service (LaunchAgent or systemd unit) loaded,
   daemon alive and its last tick, machine config valid, every
   command's program found, every project valid, config errors the
   daemon sees, then one check per item of `ags attention` (the same
   derivation as the TUI and the inbox). A failing check is
   often the whole answer. Health checks name what to look for:
   - `loop`: the same report `ref` handed off 5 times in 7 days: the
     precheck does not remember what it already handed over (keep it
     in `AGS_JOB_STATE_DIR`, or `ags seen`), or the agent cannot fix
     the item and reports `done` anyway;
   - `precheck_flaky`: 3 precheck errors in 24 h, hidden behind a later
     skip: an unstable source (exit 75 for an outage) or a timeout;
   - `warn` checks (`silent_skip`, `skip_warnings`, `unproductive`,
     `slow_precheck`) do not fail the command: a skip without reason,
     skips carrying warnings, mostly `nothing`/`blocked` reports, a
     precheck near its timeout;
   - `project settings <command>` (`warn`): this `claude` command
     may run the hooks and MCP servers committed in the project, which
     the approval shows only when `approve_files` lists them. The fix is in the machine config, the user's call:
     `--setting-sources user`, which also leaves out the project's
     `CLAUDE.md` and skills, or the sources they accept;
   - `circuit_open`: the job reached its ceiling of hand-offs over
     24 h and the daemon stopped handing off; its precheck still runs
     and records `skipped (circuit open)`. Find why it loops (often a
     `loop` before it), fix it, then `ags resume <project>/<job>`; a
     pace that is wanted takes `max_handoffs_per_day` in the job;
   - `navette`: navette refuses this inbox item, so its problem never
     reached the inbox; the detail gives the client's reason. The other
     items go through, this one is tried again every hour;
   - `machine`: the daemon has no `SSH_AUTH_SOCK`, runs an older build
     than the installed binary (`ags install` restarts it), or finds
     several `ags` in its `PATH`.
2. `ags jobs --project <project> --json`: is the job there, `enabled`,
   `approved`, its schedule in words, its timezone and next run.
3. `ags runs --job <project>/<job> --since 14d --json`: what the daemon
   decided for each occurrence. Consecutive skips with the same reason
   are one entry: `skipped_count` occurrences from `scheduled_for` to
   `skipped_last`.
   - `missed` with `missed_count`: the machine was asleep or off past
     `catch_up` (12h by default);
   - `skipped (unapproved)`: the shared prompt, precheck, command or a declared file
     changed, or a local job uses a project preprompt not approved yet,
     or a job left `.ags.yml` and only its override remains:
     `ags approve <project>/<job>` shows the diff. `changed
     during the precheck` in its reason (or in the `warnings` of
     another outcome): a new version may already have run once.
     The diff shows the checkout as it is now, not always what ran:
     read the git log of the file around the run too;
   - `skipped (paused)`: `enabled: false`, usually in `.ags.local.yml`;
   - `skipped (unknown command)`: the machine config no longer defines
     the job's command: put it back, or name another in the job;
   - `skipped (withdrawn)`: the project was removed or the job deleted
     while the run waited for its slot or its precheck;
   - `skipped (overlap)`: the previous run was still going;
   - `skipped (precheck)`: the precheck exited 1 with nothing on
     stderr, its output is the reason. A series far longer than usual,
     or skips taking much longer than the job's usual precheck, can be
     a precheck crashing silently: recorded before ags told crashes
     apart (no `exit_code`), or a script that rescues its exception
     into `exit 1`. Read its `precheck_log` with `ags show`, then run
     the precheck by hand in the project, `AGS_APPROVED_DIR` set to the
     `approved/` directory of the run when the precheck uses it, only
     if step 2 shows the job `approved`: by hand nothing checks it.
     Otherwise show the pending diff (`ags approve <project>/<job>
     --json` lists it and approves nothing; refused as `inside_run`,
     say so and leave it to the user) and stop there: nobody approved
     the version in the file. By hand the precheck has neither the
     job's state directories nor the daemon's `PATH`: one that reads
     its state (`ags seen`, a saved revision) tells nothing that way,
     read its log instead;
   - `skipped (unavailable)`: the precheck exited 75, its source was
     down; past the job's `outage_tolerance` (30m by default) it turns
     into `precheck_error` (`precheck unavailable for <duration>`).
     The fix is upstream (the API, a token), or a longer tolerance;
   - a skip with `warnings`: the precheck said it could not read
     everything (a time budget spent, a page that failed), apart from
     its reason. Many in a row: raise its `precheck_timeout` or make it
     cheaper. `precheck_seconds` close to the timeout says the same.
     `changed during the precheck` is ags's own, see `unapproved`;
   - `precheck_error`: the precheck crashed (exit 1 with stderr, other
     exit code, timeout, over 64 KiB of stdout for a prompt using
     `{precheck.output}`): the reason says which. A reason
     `precheck exit 1[: ...]` means it wrote on stderr: an uncaught
     exception, a failing command, or a warning printed before a skip;
     `ags show` holds its stderr in `precheck_log`, after its stdout
     and the progress lines it wrote to `$AGS_PRECHECK_LOG`, the last
     of which says where a precheck killed at its timeout was.
     The fix is in the precheck script (or moving its warning to
     `$AGS_PRECHECK_WARNINGS`); `ags doctor` reports the job while its
     latest precheck within 7 days crashed;
   - a watch that stays silent (`skipped (precheck)`) while its
     source is noisy, or never hands an item over again: an agent may
     have snoozed it, `ags snoozes <project>/<job>` lists the active
     snoozes with their end, count ceiling, run and reason, and
     `ags show <run>` those that run set. A snooze holds only for the
     prechecks that go through `ags seen`, on this machine;
   - the same item handed over run after run: its agent resolves it at
     the source as noise and the next occurrence reopens it. The fix
     is in the prompt: snooze it (see `ags-config`) rather than
     resolve it;
   - `failed`: read the run;
   - `succeeded` says the command exited 0, for a hand-off that it
     handed off: what the agent then did is its `report` (status
     `done`, `nothing`, `failed` or `blocked`, a summary, a `ref`), or
     `awaits_report` with no report when it has not run `ags report`
     yet; `ags doctor` flags such a run past its command's
     `report_within` (24h by default).
4. `ags show <run id> --json`: rendered prompt, precheck output, stdout,
   stderr, exit code, argv, report.
5. If commands fail with `state.json is unreadable`: no job runs
   until it is repaired. Show the user the file and its size; never
   remove nor rewrite it without their order, a fresh one forgets every
   cursor and approval, an older copy makes occurrences run again.
6. If nothing was recorded at all: the job is new (nothing fires for
   the past), the project file is invalid (`ags validate <path>`), or
   the daemon was not running (on Linux, often a logout without
   `loginctl enable-linger`).

Propose the fix (approve, resume (which also closes an open circuit), correct the cron or the precheck,
raise `catch_up`, `timeout` or `precheck_timeout`, fix the command in the machine config)
and let the user apply changes to the machine config.

## Diagnosing from the inbox

A session started by « Diagnostiquer » or « Diagnostiquer et
corriger » (or a free text) on an `ags:` item of a failing precheck,
a failing job or a job health signal gets its brief from `ags action`
(see `ags-config`): follow it with the steps above, starting from the
run it names.

- The cause is in the job (a precheck that crashes, a prompt that misleads the agent):
  fix it in the shared `.ags.yml` (or the file its `approve_files`
  lists) only, `ags validate` until it
  passes, then commit as the project's rules say. Never
  `.ags.local.yml`, never `ags approve`: the daemon turns the item into
  an approval of the new version for the user.
- The cause is outside the job (an access, a network, a script of the
  project not in `approve_files`): fix it, then check it with the rerun command the brief
  gives; the daemon reposts the item with the result, or closes it,
  then closes this tab: archive nothing, close nothing.
- Only the user can fix it (a credential, a paid account, a decision):
  ask with `navette ask --key '<key>'` what you need, and change nothing
  else.
- A health signal that is expected for this job (a watcher whose
  analyses rightly find nothing): do not loosen nor tighten the job,
  say so with `navette ask --key '<key>'` and suggest « C’est normal
  pour ce job (<signal>) ».
- Never archive nor repost the item: the daemon owns it.
