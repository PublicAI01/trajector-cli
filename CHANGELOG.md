# Changelog

All notable changes to trajector are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/); versions follow
[Semantic Versioning](https://semver.org/).

## [0.8.4] - 2026-12-31

0.8.3 was tagged and never released; what it held is here.

### Changed

- Redaction no longer masks a string only because it looks random. Most
  of what that masked was not secret: lockfile and commit hashes,
  session ids, base64 content, chain addresses. They are now uploaded as
  written. A random string is still masked when the name of a secret
  stands just before it, however the two are joined, and only the string
  goes: `apiKey := "…"`, `process.env.API_KEY || "…"`,
  `["--token", "…"]`, `Authorization: ApiKey …`, `<password>…</password>`,
  `{"name": "API_KEY", "value": "…"}`. Where it is not clear that a string
  is a secret, it is left as it is; PRIVACY.md says what that leaves out.
- Private keys in base64, as a kubeconfig holds them, keys that start with
  `sk-`, fine-grained GitHub tokens of 60 characters or more,
  Google API keys that touch Chinese text, Google OAuth client secrets,
  Telegram bot tokens and the tokens of Discord webhooks are masked by
  their format.
- The user and password of a `Basic` header and the password after the
  `-p` of a MySQL client are masked.
- PRIVACY.md and the README no longer say that unredacted text never leaves
  your machine. Redaction is best-effort: do not enable trajector in
  projects with secrets you cannot expose.
- The data agreement says the same, and its version moves to 2026-12-31.
  Recording goes on for a device that accepted the version of 2026-11-18:
  the upgrade tells it what changed, and `enable` shows the new text.
- An email address at a domain reserved for examples and tests, such as
  `dev@example.com` or `root@localhost`, is no longer masked, and
  neither is an image file name such as `Icon@2x.png`.
- A password that is spelled as a word is masked where it is used as a password and
  no longer wherever the same word stands. Beside
  `postgres://postgres:postgres@…`, `image: postgres:16` stays as it is.
- The word `password` is no longer taken for the password of a login, as
  in `passwd: password updated successfully` beside a host.

### Fixed

- A secret is masked when its key and value stand inside the value of
  another key that names a secret, as in `token: api_key: …`,
  `auth: 'token: …'`, `{"auth": {"token": "…"}}` in a sentence, or
  `key = os.getenv("APP_SECRET", "…")`. Before, the outer value was
  judged not to be a secret and the one inside it was not looked at.
  The same goes for a key that follows a login password with no space,
  as in `password: …,api_key: …`.
- The default in `${API_KEY:-…}` is masked when it is a secret, and the
  text around it stays a valid expansion.
- In JSON held inside a string, a secret under a key that the JSON
  repeats is masked in every copy. Before, one written with an escape
  such as `\u0041` in an earlier copy was left as it was.
- A secret or an email address in a string that also holds a byte that
  is not valid UTF-8 is masked. Before, it was found and left as it was.
- A session file that Claude Code moves, and that is back at its old
  path a moment later, is no longer uploaded a second time from its
  first line, with every later line sent twice. It is read at its new
  path, together with the agent files beside it. Where an earlier
  version left a project reading one session file at two paths,
  `trajector doctor` or the next upgrade leaves one of them.
- A session file that moves on while its old path is a link to where it
  was is read again. Before, nothing read it any more.

## [0.8.2] - 2026-12-18

### Changed

- A batch fills by the size of what it uploads, where an image the
  service already holds is a short reference, and takes the calls of one
  session together. Before, it filled by the size of the calls on disk,
  so in sessions that carry images most batches held one call, and with
  many sessions at once the spool could fill faster than it uploaded.
- A batch that is sent again after you sign in again no longer carries
  an image in full in every call that repeats it.

### Fixed

- Taking over the proxy of an earlier version, as the first session
  after an upgrade does, waits until that proxy has let the port go.
  Before, one connection attempt that failed while the earlier proxy
  was still uploading on its way out could start the new proxy too
  early: it gave way to the earlier one, nothing served once that one
  exited, the session was told to reinstall trajector, and its requests
  failed until the next prompt started the proxy.
- `trajector uninstall` stops the proxy when one connection attempt to
  it fails while it still runs. Before, uninstall took the proxy for
  stopped and left it running, and with `--delete-data` the proxy could
  write data again after uninstall had deleted it. A session hook in
  the same moment no longer starts a second proxy beside the running one
  and reports that the proxy could not start.
- A session whose directory is enabled after the session started, and
  before Claude Code wrote the session file, is read for the project of
  that directory only, from its first line. Before, the file could be
  read and uploaded twice, also for the enabled project above that
  directory, or the lines written until the next Claude Code hook could
  be skipped.
- Built with Go 1.27.5, which fixes security issues in the standard
  library.

## [0.8.1] - 2026-12-03

### Fixed

- The lines of a session file written after Claude Code moves it away
  and back (as when a session enters and leaves a worktree), after it
  moves to another enabled project, and after its project is disabled
  and enabled again are recorded; before, they were not. trajector now
  keeps on this device how far it read each session file after it
  stops following it, and goes on from there. A project that a session
  moved into starts at the end of the file as it is when that project
  starts to follow it: lines that the session wrote before that, and
  that the project it left had not read, are not recorded. Records not
  yet uploaded when a project is disabled are still deleted and not
  read again.
- A session started in a directory below the project root, such as a
  subdirectory or a worktree, is recorded, and so is what a session
  writes after Claude Code moves it into a worktree below the root.
  Before, the session file was not followed when the Claude Code hook
  ran below the root, and those lines were not recorded.
- trajector reads a session file for one project only. Before, a session
  in a directory with a project of its own inside another enabled
  project could be read for both, and some of its lines were then not
  recorded. `trajector doctor` and the next upgrade end the second
  reading of such a file, and the one that stays goes on from where the
  further of the two had read.
- `trajector status`, `trajector doctor` and `trajector disable` work in
  any directory below an enabled project's root, and name the project.
  Before, they said the project was not enabled.
- A session file that Claude Code moved from a directory outside the
  project to another directory outside it, and then into the project,
  is recorded from the move into the project when trajector reads it
  for the first time. Before, the lines the session wrote in the first
  directory were recorded too. On that first read, the lines before the
  first move are recorded only when they were all written in the
  project, also when that move leaves the project.
- A phone number is masked only when all of it is on one line. Before,
  digits at the end of one line and at the start of the next, such as
  the line numbers in a file that a tool read, could be masked as one
  phone number, and the line break between them was lost. Digits with
  a tab between them are no longer masked as a phone number either.
- Reading session files stops when the spool is three quarters full
  and leaves the rest of it to the calls the proxy records; git
  observations wait the same way. Before, a first read of many earlier
  sessions could fill the spool, and the calls made during that time
  were not recorded. The lines of a session file that are not read then
  stay in the file, and a later reading takes them when the spool has
  room.
- Session files that a full spool left partly unread are read once the
  spool has room again, also when their session has ended or the proxy
  did not run for a day in between. Before, such a file waited until a
  Claude Code hook named its session again or `trajector doctor` ran,
  and the lines of a session that was over could stay unread.
- An enabled project whose injection was removed from its settings by
  hand has its session files read also when the proxy is not running.
  Before, they were read only through the proxy, so a read that
  `trajector doctor` or a hook asked for while the proxy was down did
  nothing. `trajector doctor` now says that such a project is still
  enabled and its session files may still be read and uploaded.
- `trajector status` and the diagnostic bundle count each enabled
  project once. A project that had been disabled was still counted, and
  one enabled again after a disable was counted twice.

### Changed

- A directory you enable inside another enabled project is a project of
  its own: sessions started there from then on belong to it, and
  `trajector enable` says so. Before, the outer project also recorded
  them. After you disable the inner project, the outer project records
  that directory again, and `trajector disable` says so.
- A session started in a directory that belongs to no enabled project
  is not recorded at all, also when it later changes its working
  directory into an enabled project. In earlier versions, such a
  session was recorded from the first line of its session file once a
  Claude Code hook ran at that project's root.

## [0.8.0] - 2026-11-24

### Changed

- trajector keeps its record of the session files it reads, and of how
  far it has read each, in a new layout: one small file for each
  session file, where there was one file for the whole project. Before,
  every hook and every read rewrote that one file, one at a time. In a
  project with many sessions and a long history the file grew to
  several megabytes, and a hook could wait many seconds for its turn.
  Now a read writes only the file of the session file it read, and a
  hook no longer waits behind the reads of other sessions.
- The first time this release needs a project, it moves the project's
  record to the new layout. An upgrade starts a background process
  that does so for each enabled project; otherwise the proxy,
  `trajector status`, `trajector doctor` or `trajector enable` does,
  whichever comes first. A Claude Code hook never does it and never
  waits for it, and `trajector doctor bundle` does not either: the
  bundle leaves the record as it finds it and says that it waits for
  the move. How far each file was read carries over, so nothing is
  recorded a second time. A project with thousands of session files
  can take ten seconds or more, longer on a slow disk; its session
  files are read once the move is done.
- A release before this one does not read a project in the new layout.
  If you go back to an earlier release, it stops recording from the
  session files of every project this release has moved. It leaves the
  record as it is, except that `trajector disable` there still removes
  the record of the project it disables. Calls through the proxy are
  recorded as before. `trajector status` of the earlier release says
  that it cannot read the record and points to `trajector doctor`; the
  way back is to upgrade again, which continues from where reading
  stopped. There is no move back to the old layout.
- The record no longer keeps a session file that Claude Code has
  deleted and whose session is no longer running. Such a file is left
  out when a project is moved to the new layout, and is dropped when an
  upgrade finishes and when `trajector doctor` runs. A file that is
  still on disk stays in the record. So does a file whose whole
  directory cannot be reached, as on a volume that is not mounted:
  before, the next read dropped it, and the file was read from its
  start again once it was back.
- `trajector status` and `trajector doctor` say how many files of the
  record cannot be read, when there are any. The session file such a
  file stands for is not read. The diagnostic bundle carries the same
  count.

### Fixed

- Lines of a session file are no longer left out of the recording when
  trajector could not save how far it had read the file. Before, a read
  whose position could not be saved (the write failed, or the process
  was stopped first) was repeated later from the same position. If the
  file had grown by then, the repeat held more lines than the first
  read, the spool kept the first, and the position moved past the lines
  only the repeat held. Now the repeat reads exactly what the first
  read did, and the lines the file gained since are read after it.
- A session that moves into a directory below the project root, such
  as a subdirectory or a worktree under `.claude/worktrees/`, is still
  recorded. Before, every move away from the root itself counted as a
  move out of the project: nothing the session wrote after it was kept,
  in its own file or in its agents' files, until it moved back to the
  root. A session that started in that same directory was recorded all
  along. A move to a directory outside the root is still not recorded,
  also when a link below the root leads there. A session an earlier
  release counted as moved out stays so until its next move.
- A part of a session file that holds a move inside the project is
  uploaded. Claude Code writes a line for such a move, and its desktop
  app writes the line again every turn. The line names the directory in
  a field this redaction did not know, so trajector held the whole part
  on your machine, as it does for any shape it cannot mask, and the
  session reached the service with a part missing for every turn. The
  directory in that line is now replaced with the placeholder, like
  `cwd`. Parts already held for this reason are uploaded the next time
  `trajector doctor` runs.
- The opening lines of a session are no longer left out when its file
  is first read after Claude Code wrote a move into the project. Such a
  line does not say where the session came from, so everything before
  it was passed over, also for a session that had been in the project
  all along. The lines before it state the directory they were written
  in; they are now kept when every such directory is in the project,
  and passed over as before when one is not or when none is stated.
- A session started, or a prompt sent, right after an upgrade no longer
  fails with "could not start the capture proxy" while the proxy is in
  fact running. Before, when two trajector processes replaced the proxy
  of the older release at the same moment, only one of them started the
  new proxy, and the other could fail in two ways. It kept waiting for
  the port to come free while the new proxy already held it, and gave
  up after 20 seconds with "previous proxy ... did not release the
  port". Or its request to the older proxy arrived while that proxy was
  already leaving, and it failed at once with "asking the previous
  proxy to drain". Now it sees that the new proxy is serving and leaves
  it in place.
- The proxy started by an upgrade is no longer stopped and started a
  second time a moment later. Before, a trajector process that was
  replacing the proxy of the older release at the same moment could
  send its request to stop to the new proxy.

## [0.7.1] - 2026-11-21

### Changed

- The account of calls the proxy did not record
  (`dropped-captures.json`, also in the diagnostic bundle and in the
  counters each upload carries) names the cause of a failed write to the
  spool. Before, every such failure except a full spool was counted as
  "spool write failed". The causes now counted apart are: the disk was
  full, the file being written was removed, the spool's path was
  missing, permission was denied, too many files were open, the file
  system was read-only, and the disk reported a read or write error.
  Counts made by an earlier release stay under their old name.
- `trajector status` and `trajector doctor` say how many calls were not
  recorded because the disk that holds the spool had no space left,
  since when, and when the last one was. A full disk is not a full
  spool: the spool's own limit (2 GiB by default) may be far from
  reached.

### Fixed

- A call is no longer left out of the recording because writing it to
  disk took more than 10 seconds. Before, another trajector process
  (each Claude Code hook starts one) could take the file still being
  written for the leftover of a proxy that had crashed, and delete it;
  the call was then not recorded. The proxy now writes the call again,
  unless the project was disabled in the meantime. It writes it again
  once: a call whose second write is as slow is still not recorded.

## [0.7.0] - 2026-11-18

### Added

- `trajector repo assess [<path>]` prints a readout of one git
  repository: counts read from its history and its file paths, such as
  how many commits change tests and implementation code together. It
  runs only read-only `git` commands, reads no file content, needs no
  enabled project, and sends nothing. `--json` prints the same readout
  as JSON.
- `trajector repo assess --submit --preview=<file>` sends that readout,
  the repository's first and current commit ids, the kind of host of
  each remote, each commit's message and changed paths with their line
  counts, and the answers to four questions to the trajector service.
  Message lines that name a person (`Co-authored-by:`, `Signed-off-by:`
  and the like) are left out, and messages and paths are masked for
  secrets, email addresses and phone numbers on this machine first;
  any other text of a message is sent as written. Before anything
  is sent it writes all of it to the preview file, shows the repository
  assessment terms (separate from the data agreement), and asks you to
  confirm. If you answer that someone else owns the repository, or that
  you are not sure, it sends nothing. The author names and email
  addresses of commits, remote URLs, file content and diffs are never
  sent. A shallow clone is not submitted. See
  [PRIVACY.md](PRIVACY.md#repository-assessment).

### Changed

- trajector now needs macOS 13 Ventura or later. Release binaries are
  now built with Go 1.27.4, which does not support earlier macOS
  versions. On macOS 12 or earlier the new version does not start;
  automatic upgrades check for this and keep the version already
  installed, and Homebrew refuses to install it there.
- Each upload now carries more counters about the client itself, next
  to the five it already carried: how long the proxy has run, how many
  records wait on disk by kind and how long the oldest has waited, how
  many uploads failed since the last one the service acknowledged and
  how the latest failed, the account of the calls the proxy did not
  record and why, the operating system and processor family, and
  whether the build was made from source with changes not committed.
  Every value is a count, a size, a duration, a platform name or a
  yes/no; none is content and none is a path. `PRIVACY.md` lists every
  field, and the data agreement names the block. There is still no
  separate reporting channel: no upload, no counters.
- The proxy's account of the calls it did not record, which `status`
  and `doctor` have shown since 0.6.1, is now described in
  `PRIVACY.md`: it lives in `dropped-captures.json` and holds, per
  reason, a count, the bytes, and the first and last time.
- Section 7 of the data agreement and `PRIVACY.md` now say what a
  deletion request cannot reach: copies already delivered, which stay
  under the license you granted, and anything already published in an
  open dataset. Everything else is deleted. The agreement version moves
  to 2026-11-18, so `enable` asks once more.

## [0.6.1] - 2026-11-05

### Fixed

- The proxy uses much less CPU when it uploads. Before an upload,
  trajector masks secrets and personal data in each recorded request,
  and every request of a Claude Code session repeats the conversation
  so far. trajector scanned that repeated text again in every request,
  and scanned each piece of text twice, at about one second of one CPU
  core for each MB of requests. Now text is scanned once, and text that
  an earlier request in the same upload carried is not scanned again.
  The masked data that is uploaded does not change.
- When an upload fails with a server error or a network error, automatic
  uploads now wait before they try again: one minute after the first
  failure, doubling up to 15 minutes, as they already did after an
  attempt that ran out of time. `trajector status` and `trajector doctor`
  show the pause as "Uploads are paused until <time>: the last attempt
  failed.", `trajector doctor` now also shows what the last attempt
  failed with, as `trajector status` already did, and `trajector upload
  --force` still tries at once. Before,
  the proxy built and masked the same batch again every minute for as
  long as the service kept failing, which kept about a fifth of one CPU
  core busy while nothing else was happening.
- A newer build now takes the proxy over within about 15 seconds while
  the old proxy is still uploading a backlog. The old proxy stops its
  upload at the next batch, runs its last flush inside that budget, and
  hands the port over; what it did not upload waits in the spool for the
  new proxy, under the batch id already assigned, so nothing is lost or
  uploaded twice. Before, the hand-over waited until the old proxy had
  uploaded everything, which on a large backlog took hours, and the
  upgrade only completed when the old proxy was stopped by hand.
- `trajector status` and `trajector doctor` now count the calls a full
  spool did not record: since when, how many, how many bytes, and when
  the last one was refused. The count is kept in `dropped-captures.json`
  in the state directory, so it survives proxy restarts, and the doctor
  bundle carries it. When the spool is full while this device's own
  proxy is uploading with nothing holding it back, both commands now say
  that captures arrive faster than uploads leave, instead of recommending
  `trajector upload --force`, which only runs what is already running.
  On a device that is not signed in, where nothing uploads, they
  recommend `trajector login` instead.
- A password that a field name marks as a credential is now also masked
  where the same value appears as a plain list element on the other side
  of a JSON document carried inside a string value, for example a
  tool result that holds `{"password": ...}` while the request's `argv`
  list repeats the value, or the other way round. Before, the copy in
  the list left the machine unmasked when the value was not random
  enough for the other detection layers to catch.

## [0.6.0] - 2026-10-23

### Changed

- `trajector login` on a new pairing now says that a session counts
  when it runs on a collected model, carries reasoning summaries, and
  changes code. While recording is on, `trajector enable` now ends with
  the next steps: start a new Claude Code session in the project and
  change some code, find each session under My data on the dashboard,
  and read what a session needs at
  https://docs.publicai.io/publicai-documentation/publicai-trajector-cli/rewards.
  When `enable` pairs the device first, it no longer tells you to run
  `trajector enable`.
- When the service refuses uploads from your account, for example
  because the account is suspended or its participation in the beta has
  ended, `trajector upload`, `trajector status` and `trajector doctor`
  now show the service's message, and automatic uploads stop retrying.
  `trajector upload --force` tries again. Captured data stays on this
  machine. Before, trajector told you to check for a proxy or firewall
  and kept retrying.
- When the service pauses uploads until you complete a step on the web,
  `trajector upload`, `trajector status` and `trajector doctor` now say
  "Uploads are paused until you complete a step the service asks for."
  and "Complete the step at <link>", followed by the service's own
  message, which names the step. Before, they always said the data
  authorization was not complete, also when the step was a different
  one, such as agreeing to updated terms.
- While recording is paused, `trajector doctor` and `trajector doctor
  --all` state the pause and the command that lifts it once, at the top.
  Each project's self-check now says that the proxy routes the project
  and points to the pause above, and the pause counts as one problem
  instead of one more for each project.

### Fixed

- The lines a running Claude Code session shows when nothing of it is
  being recorded, or when its reasoning has no summaries, now appear as
  a message from the hook (for example `Stop says: trajector: …`).
  Before, Claude Code showed them as a hook error ("Failed with
  non-blocking status code"), which read as trajector being broken.
  The one-time note that a project is not contributing coding data is
  now a hook message too; before, Claude Code gave it to the model and
  did not show it to you. When a session closes, the line that nothing
  is recorded is still printed as a failed `SessionEnd` hook, because
  that is the only output Claude Code shows from that hook.
- When `status`, `doctor`, `enable`, the session hooks or the proxy's
  error for an unusable base URL tell you to run `trajector enable`
  again in a project that is already enabled, they now say "(with
  --no-proxy and --no-earlier if you use them)". Before, they named only
  --no-proxy or no flag, so a project enabled with --no-earlier that
  followed them had its earlier sessions collected. The lines
  that tell you how to collect earlier sessions still name only
  --no-proxy.
- When Claude Code's `Read` tool opens an image or a PDF, Claude Code
  keeps a copy of its base64 content in the session file. Redaction read
  that copy as text and masked most of it, so the copy that was uploaded
  was broken and the masking protected nothing. The copy now goes up as
  it is, the same as the content in the message that carries it. With
  image and document upload turned off, it is still replaced by a
  placeholder. Other text on the same line is still masked.
- `trajector disable`, pausing recording, and `trajector enable` now
  take effect for the very next request through the proxy. Before, a
  request that arrived up to one second later could still be decided by
  the earlier state: after `trajector disable` deleted the project's
  unuploaded data, such a request could be recorded again, and right
  after recording paused it could still be recorded. `trajector enable`
  could also fail its self-check with "the proxy does not know this
  project's token" when the proxy had read the routing table less than
  a second before.

## [0.5.0] - 2026-10-14

### Added

- When most of the reasoning blocks trajector has read from a running
  Claude Code session carry no text, the session shows one line that
  says how to turn reasoning summaries on where the session was started:
  the command line, the desktop app, or a program that runs Claude Code.
  It is shown at most once a day (UTC) per project, never blocks the
  session, and is based only on what this device read.

### Changed

- `showThinkingSummaries` is now a setting trajector requires: sessions
  recorded without reasoning summaries are not rewarded, but they are
  still recorded and uploaded. The current rule is published at
  https://docs.publicai.io/publicai-documentation/publicai-trajector-cli/reasoning-summaries.
  `trajector enable` says so when it asks, and `trajector status` says so
  while the setting is off for the project, also after you declined it.
  `enable` asks the same way as before: yes is the suggested answer
  unless you turned the setting off yourself, and with no interactive
  session nothing is asked and nothing is written.
- Section 5 of the data agreement, Client settings, now says that
  `showThinkingSummaries` is required; recording pauses until you run
  `trajector enable` once to accept it (with --no-proxy if you use it).
  PRIVACY.md has a new section, "A setting we require".
- `trajector status` and `trajector enable` call these settings "Claude
  Code settings" instead of "Optional settings".

### Fixed

- After you install a release whose data agreement changed, by
  `trajector upgrade` or by replacing the binary, `trajector status` and
  `trajector doctor` now say at once that recording is paused until you
  run `trajector enable` (with --no-proxy if you use it). Before, they
  said `Recording: on` and `Everything checks out.` until a Claude Code
  session started or took its next prompt.

## [0.4.0] - 2026-10-13

### Added

- trajector now keeps itself up to date: the session hooks ask GitHub for
  a newer release at most once a day, or once an hour while the trajector
  service says this version is too old, and install it in the background
  only if its checksum matches; PRIVACY.md says what the request carries
  under "What leaves your machine". This starts only after you run
  `trajector enable` to accept the current data agreement, which
  describes the check (see Changed).
- An installation Homebrew owns is never replaced: you are told once
  per release which command upgrades it.
- Setting `"auto_upgrade": false` in `config.json` turns the automatic
  check off, so nothing goes to GitHub unless you run `trajector upgrade`.
- After trajector upgrades itself, your next trajector command says so,
  and the session hooks of every enabled project are completed with any
  hook the new release adds.
- `status` and `doctor` show when the last automatic check ran and what
  it found, or why automatic upgrades are off.
- `trajector doctor --all` checks this device and then every enabled
  project in one run.

### Changed

- The data agreement has a new section 6, Updates, which describes the
  automatic check, and section 2 now says that the branch name is masked;
  recording pauses until you run `trajector enable` once to accept it
  (with --no-proxy if you use it).
- `trajector upgrade` now ends by saying that trajector also checks on
  its own and how to stop that, when it does: the binary in place is a
  published release, `auto_upgrade` is not false, and the data agreement
  you accepted describes the check.
- `trajector upgrade` now runs the new release once, and then has it
  start a proxy of its own, before it keeps it. If either fails, the
  previous binary is put back in place, the command says that the new
  version was not installed and why, and it exits with status 1. If the
  previous binary cannot be put back, the error says where it is.
- When another upgrade is running on this device, `trajector upgrade`
  waits two seconds, then says so and exits with status 1.
- When an upgrade was interrupted before the new build accepted it,
  `trajector doctor` and the next upgrade put the previous binary back
  in place. A `trajector upgrade` that does this stops there, says which
  version it put back, and exits with status 1; run it again.

### Fixed

- When `status`, `doctor`, `enable` or the session hooks tell you to run
  `trajector enable` again in a project that is already enabled, they
  now add "(with --no-proxy if you use it)". This includes the command
  that ends a recording pause after the data agreement changed or the
  consent record could not be read, the optional-settings lines of
  `status`, the last step every command gives when the routing table
  cannot be read, and the fixes `doctor` gives when a project's
  settings or its consent record and the routing table disagree.
  `trajector enable` without the flag sets up the proxy, so before this
  a project enabled with `--no-proxy` that followed such a line was
  changed to record through the proxy.
- When the search for a project's session files cannot list a
  session's `subagents/workflows/` directory or one of its run
  directories, `doctor` now shows that directory under "Not looked
  at". `status` shows the directories the last search that registered
  the project's session files could not list: the search `enable` runs,
  or the one `doctor` runs when it registers sessions from before the
  project was enabled. A directory appears there, and goes away after
  you fix it, only when such a search runs again. In a project enabled
  with `--no-earlier` neither search runs, so only `doctor` shows it.
  Before this, the subagent conversations in it were not collected and
  nothing said so.
- A reply still streaming when a newer build takes over now finishes on
  the old proxy, up to 10 minutes.
- When a newer build has taken over the proxy and then cannot start its
  own, the session hooks, `status` and `doctor` now say that this
  version cannot start its proxy and that trajector does not work until
  it is reinstalled. The session hooks say it as their first line.
- A proxy that is still exiting after `trajector uninstall
  --delete-data` stopped it no longer creates the data directories that
  uninstall deleted.

## [0.3.7] - 2026-10-12

### Fixed

- When `enable` fails and undoes its changes, it no longer reports "all
  changes rolled back" if it could not look at the project's
  `.gitignore`, for example because of its permissions. It now reports
  "rollback incomplete" with the reason, because the line it added can
  still be in the file.
- A Claude Code tool-use id (`toolu_01` and 22 letters or digits) in
  message text, such as the one a task notification carries, is kept
  as it is. It was masked as a random-looking secret before, which
  cut the link between the notification and the tool call it reports
  on. A longer string that only starts with such an id is still
  masked.

### Security

- The proxy closes a connection that does not send the headers of a
  request within 30 seconds, and a kept-alive connection that sends no
  new request for 10 minutes. Any account on the machine can connect
  to the proxy's port, and before this such connections stayed open.
  Request bodies and streamed responses have no time limit, so long
  requests and responses are not cut off.
- Masking rules are updated to betterleaks v1.9.0, which grows the
  rule set from 417 to 463 rules with keys for services such as
  fal.ai, Resend, Zoho and Bitbucket Data Center. Its Atlassian rule
  now matches only current Atlassian API tokens; an old 24-character
  token next to a word such as `jira` or `confluence` is no longer
  masked by it, though one under a key such as `JIRA_API_TOKEN` still
  is. Atlassian expired all such tokens by May 2026.
- A JSON line or document in which one object names the same key twice
  is masked as plain text. Before this, only the last of the two values
  was checked, because a JSON reader keeps only that one, so a secret
  in the other was uploaded as it was. As plain text every byte is
  checked, so an id or signature in such a line can be masked too.
  Claude Code does not write such lines, and a line without a repeated
  key is masked exactly as before.

## [0.3.6] - 2026-10-10

### Changed

- The progress hook also runs when a subagent stops, so a subagent's
  conversation is read as soon as it ends rather than when the main
  session's turn ends. `enable` installs it; a project enabled with an
  earlier version gets it the next time you run `trajector enable` in
  it, and until then its subagents are read when the turn ends.
- Release binaries are now built with Go 1.26.9. Earlier releases were
  built with Go 1.26.0 and do not have the standard-library fixes of
  Go 1.26.1 to 1.26.9.

### Fixed

- The conversations of subagents that the Workflow tool starts are now
  read and uploaded, like those of other subagents. Claude Code keeps
  them under `subagents/workflows/<run>/` in the session's directory,
  below the other subagents, and earlier versions did not look there.
  Only the agents' conversation files and their metadata are read; the
  run's journal, its snapshot and its script are not. `enable` also collects
  them from the sessions a project already has. While a proxy of an
  earlier version is still running after the upgrade, these files wait
  for this version: the earlier one leaves them alone, and this one
  reads them once its proxy starts, also for a session that ended in
  the meantime.

## [0.3.5] - 2026-09-29

### Added

- You can stop the upload of image and document content. Set
  `"upload_images_and_documents": false` in `config.json` in your user
  config directory. Each image or document whose content a call holds
  as base64 then goes up as a placeholder: the SHA-256 digest of that
  text, its media type and, when the text decodes, its size in bytes
  and, for a PNG, JPEG or GIF image, its width and height. The copy of
  an image or PDF that the Read tool keeps in a session file goes up as
  the same placeholder. The images that older versions of Claude Code
  keep from a notebook's cell outputs are not covered: they are
  uploaded whatever the setting says. The next upload uses the
  setting, also for records captured before you changed it. You do
  not have to restart the proxy. If the option is not in the file,
  image and document content is uploaded. `trajector status` shows
  which of the two is in effect, and with upload off it names the
  notebook images the setting does not cover.
- `trajector status` and `trajector doctor bundle` now run when
  `config.json` cannot be read. They say why, and that images and
  documents go up as placeholders until the file reads again; the
  proxy log says the same. Every other command still stops on such a
  file.

### Changed

- An image or document block that a session sends again no longer
  goes up in full each time. When the service says that it can restore
  them, a later copy of the block in the same session goes up as a
  reference: the SHA-256 digest of the base64 text of a copy that the
  service already holds.
  Only the `source` of the block changes; signatures, message ids and
  the order of blocks stay as recorded. Until the service says so,
  every copy goes up in full. A long session that reads images again
  and again uploads much less. For a session recorded by the proxy, a
  reference is only to a copy of the same project and the same UTC
  date, so an image goes up in full once more after midnight UTC.
- The data agreement says that masking reads text only: it cannot see
  what an image or a PDF shows, so a key or a password in a screenshot
  goes up with it unless you turn image and document upload off. It
  says what a placeholder holds, and that the images older versions of
  Claude Code keep from a notebook's cell outputs are uploaded
  whatever the setting says. `PRIVACY.md` says the same and says how
  a repeated image goes up. The agreement version moves to
  2026-09-29, so `enable` asks once more.

### Fixed

- A notice from the service no longer stays in `status` and `doctor`
  after the service withdraws it. An acknowledgement that sends the
  notice empty now clears the stored notice; one that leaves the notice
  out still keeps it.

### Security

- Masking rules are updated to betterleaks v1.8.1. Its one generic
  rule is now four (API key, password, user name and credential URI),
  and the rule set grows from 325 to 417 rules. Rules rated below
  medium confidence, which are the generic API key, password and user
  name rules, are not used: they matched ordinary settings,
  placeholders and URL query values, and a password match ran on past
  `&` to the end of a URL.
- A value under a key that names a secret is masked when it has the
  shape of one: at least 8 characters that mix letters with digits or
  symbols (under a password key, letters alone will do when they are
  not spelled as words), that do not repeat themselves, and that are
  not a placeholder, a name joined with `_`, `-`, `.` or `/`, or a
  reference such as a path, a URL, a variable or a publishable key.
  The keys are those that end in `password`, `passwd`, `pwd`, `密码`,
  `口令`, `token`, `secret`, `api_key`, `access_key`, `secret_key` or
  `private_key` (so `X-Api-Key`, `client_secret` and `auth_token`
  too), those whose last word is `key`, `auth`, `credential`,
  `credentials` or `creds`, as in `SIGNING_KEY` or `encryptionKey`,
  and `pw`, `AK` and `SK`. A trailing number does not change a key
  (`API_KEY_2`). The key and value may be written as `key: value`,
  `key=value`, a JSON field, a markdown bold key, an index assignment
  (`env["KEY"] = "…"`) or two arguments of a call
  (`setenv("KEY", "…")`). Each key of a chain on one line, as in
  `api_key=…&client_secret=…` or `token=abc,secret=…`, is read on its
  own. A value too short for the entropy check, such as a 20-character
  hex API key or a 16-character password, was masked before only by
  the generic rule above.
- A password next to a login target is masked when it is at least 4
  characters of printable ASCII with no space, quote, bracket, `$`,
  `;` or backslash, and is not a placeholder or a reference such as a
  path, a URL or a variable. That is a value under an unquoted
  password key within three lines of `user@host`, an IPv4 address or
  a `host:` line, unless it ends in `,` or `;` as an entry of a code
  literal does; a value after `user@host pass` or
  `user@host:port password`, where the word must end at a space or a
  separator, so `passwordless` and `passphrase` are other words; and
  the `-p` argument of `sshpass`. A secret-shaped token that ends a
  line after `user@host:port` is masked too. Two or more AWS access
  key ids with no separator between them are masked as one.
- The two rules above do not take a value that holds `***` or `...`
  for a secret: that is a key shown masked or cut short, such as
  `sk-****Ab12`. A database password key, a connection string and a
  JSON password beside host and user keys still mask such a value.

## [0.3.4] - 2026-09-24

### Added

- trajector is published to a Homebrew tap: on macOS,
  `brew install publicai01/tap/trajector`. `trajector upgrade` on such
  an install says to run `brew upgrade trajector` instead of replacing
  the binary Homebrew manages.

### Changed

- A session file is now read in segments of at most 8 MiB of lines
  each. The first read of a large session file, such as one a project
  had before you enabled it, used to make one segment of the whole
  file. A line longer than 8 MiB is a segment of its own; lines are
  never split, and a line longer than 32 MiB is still not read.
- The reason `status`, `doctor` and the diagnostic bundle give for a
  redaction pause now states what sets it: a session file line read
  without the newline that ends it. It said before that session
  records changed shape, but since 0.3.2 a shape this build does not
  know holds back only its own segment and pauses nothing. The way
  out is the same: `trajector upgrade`, then `trajector doctor`.
- While a redaction pause stands, `status` no longer lists under the
  project the fields holding a path this build does not cover. Such a
  field holds back only its own segment, which the spool section
  counts; under the pause, `status` states only how many reads ended
  in a line without a newline.

### Fixed

- A session that moved to a directory the project does not cover and
  then came back was never read again: its entry was retired for good
  when it left. Now nothing the session writes while it is away is
  kept or uploaded, in its main file or in its agents' files, even
  when a file is rewritten, and reading goes on once it comes back. A
  session an earlier release retired this way is read on from where
  that release stopped. `status` counts the sessions that are away
  right now, without naming where they went.
- 0.3.0 through 0.3.3 could skip lines of a session file that two
  readers read at the same time: the resident process reading on a
  hook's word and on its own sweep, or a reader a hook started. Both
  reads started from the same point and made a record under the same
  id, only the first record was kept, and the point read to could
  move past lines that only the other record held. Those lines were
  never uploaded, and this release does not upload them: they are
  still in the session file on your machine, but the point read to is
  past them. Now one reader at a time reads a given file, in one
  process or across processes. A reader that waits more than two
  seconds for a busy file gives up. When the reader holding the file
  is in the same process, it reads the file once more before its read
  ends; otherwise the lines the other reader came for wait for the
  next read.
- A routing table that exists but cannot be read or parsed no longer
  stops recording without a word. Nothing is recorded, and traffic
  goes where the Security entry below says. `status` now opens with
  `Recording: STOPPED on this device (routing table unreadable)` and
  exits 1; `status`, `doctor`, the diagnostic bundle and any command
  that needs the table name the file and the failure. All but the
  bundle also state the steps out: move the file aside; for each
  project you enabled that goes through a relay, write the relay's URL
  back to `ANTHROPIC_BASE_URL` in its `.claude/settings.local.json`,
  and for one that uses the official endpoint, delete that line; then
  run `trajector enable` in each of them. `doctor` reports it and
  changes nothing: it no longer stops at the table, and it leaves the
  file and each project's injection as they are. `trajector doctor
  bundle` still writes its archive. A session that runs while the
  table cannot be read is told once that nothing of it is recorded.
  `status` still reads a missing table as a device where nothing is
  enabled; the proxy does not (see Security). `enable` no longer
  grants the official endpoint to a project whose settings still carry
  trajector's base URL while the table records no grant for it, as
  after the table was moved aside: it refuses and states the same
  steps. `doctor` reports such an injection instead of removing it.

### Security

- A proxy whose routing table stops being readable, or goes missing,
  no longer sends enabled projects' traffic to the official endpoint.
  Before, every token then resolved to nothing and went to the default
  upstream, so a project chained to a third-party relay sent the
  relay's credential headers there. The proxy now keeps forwarding
  each token to the upstream the last table it read recorded, and
  records nothing. A proxy that has not read the table since it
  started, because the file cannot be read or is not there, refuses a
  request that carries a token, with 502 and a line that says to run
  `trajector doctor`, instead of guessing where it goes. While the
  table can be read, nothing changes.

## [0.3.3] - 2026-09-21

### Added

- `trajector enable --no-earlier` leaves the session files a project
  already has alone: they are neither registered nor read, so only the
  sessions that run from now on are collected. The choice is recorded
  on the grant, and `status` states it under the project with the way
  back. It stands beside `--no-proxy` and neither implies the other.

### Changed

- The data agreement says that the session files a project had before
  you enabled it are read right away, and that `--no-earlier` leaves
  them alone; `PRIVACY.md` says the same, names `trajector doctor` as
  the command that uploads the records a build holds on your machine
  because it cannot redact their shape, and says that a diagnostics
  archive names a program that holds the proxy port against this
  build. The agreement version moves to 2026-09-21, so `enable` asks
  once more.

### Fixed

- The session files a project already had are now read after `enable`
  instead of waiting for a session hook to name them. `enable` asks
  the resident process to read each of them, starts a reader where no
  resident process is up, and says how many it is reading. Since
  0.3.1 these files were registered and then never read in the shape
  that routes traffic through the proxy, because the resident process
  reads the files of running sessions and the files a hook names.
  `enable` and `doctor` also ask for every registered session file
  this device never read, which is what such an install left behind.
  In a project enabled with `--no-earlier`, neither asks for the files
  older than its grant. Where no reader takes the ask, neither
  pretends it did: `enable` says the files are registered and names
  `trajector doctor` as the way to ask again, and `doctor` reports it
  instead of counting it repaired.
- A process that holds the proxy port and answers nothing is now
  reported as what it is — `another process holds the proxy port` —
  with the command that names the holder on this platform, the
  holder's name and process id where this device can read them, and
  `trajector doctor` named as the step after the port is free rather
  than as the fix. It was previously reported as a proxy this device
  could not confirm, with a fix that could not succeed. A silent
  holder that is provably this build's own proxy is stopped and
  replaced, as a hung proxy of ours; anything else is left alone.
- `doctor` no longer answers an unregistered session file with `This
  workspace is not trusted yet`. Sessions written before the project
  was enabled are named as such and registered on the spot; sessions
  written after it that no hook reported are reported as what they
  are — `could not determine why the hooks did not report N
  session(s)` — with the causes this device cannot read listed under
  it. Neither counts as a problem, so `doctor` does not exit 1 over
  session files that predate the grant; what it does count is a
  repair it could not make.

## [0.3.2] - 2026-09-20

### Added

- `status` and the session hooks tell you when nothing is being
  recorded. `status` opens with one line — `Recording: on (N
  project(s))`, `Recording: PAUSED on this device`, `Recording:
  STOPPED on this device (spool full)`, or `Recording: off in this
  project` — and `enable` ends with the same line. While a pause
  stands or the spool is full, the first session hook of a session
  writes `trajector: nothing of this session is being recorded; run
  trajector status` once, which Claude Code shows as a non-blocking
  hook notice.
- A global `--no-color` flag.

### Changed

- Problems are printed as three lines: what stopped, why, and the one
  command that ends it on a line of its own, so it can be copied whole.
  The pauses, a missing session hook, a full spool, quarantined
  batches, a proxy port this device could not take, and an unreadable
  token store are all stated this way.
- `status` and `doctor` state severity on one scale both read from.
  `doctor` marks every line it prints — `error:`, `warning:`, `ok:`,
  `fixed:`, `note:` — and `status` marks what is wrong, `error:` or
  `warning:`, and leaves the rest of its lines unmarked. `WARNING:` is
  now `warning:`, and `doctor`'s `problem:` is now `error:`. Within a
  `status` section, what is broken is printed first.
- A terminal gets colour and a glyph before each marked line: `✓ ✗ !`
  where the locale states UTF-8 and `+ x !` otherwise. `NO_COLOR`,
  `TERM=dumb` and `--no-color` turn the colour off. Output to a pipe or
  a file stays plain ASCII with no escape sequences.
- `status` exits 1 when it printed anything at error severity, so a
  script can tell a recording device from a stopped one without reading
  the text.
- A segment whose shape is new to this build is now held on this
  machine instead of pausing recording everywhere. It is kept where
  nothing uploads it, reading goes on from the next segment, and
  `status` and `doctor` say how many segments are held, for how many
  sessions, and how much disk they take. A later build that reads a
  held segment cleanly moves it back for upload when `doctor` runs, and
  `trajector forget <session-id>` deletes what is held for that
  session. Recording still pauses everywhere when a read contradicts
  itself.
- `doctor` lifts a redaction pause without waiting for another build,
  once this build has read the session files again and found nothing
  it cannot redact. A pause an older build set is still lifted after
  the upgrade, as before.

### Fixed

- `trajector forget --help` prints usage instead of treating `--help`
  as a session id; every command now answers `--help` and refuses an
  unknown flag before reading its arguments.
- A slash command typed as a prompt — `/exit` written to a
  `queue-operation` or a `system` / `local_command` line — no longer
  reads as a session file shape this build cannot redact, so it no
  longer pauses recording device-wide. The value is what the user
  typed, not where the session ran, and the same text stands in the
  user line it came from.
- A consent record that cannot be read or parsed is no longer reported
  as a changed data agreement. It pauses recording device-wide under
  its own reason, and `status`, `doctor` and the diagnostic bundle name
  the file, the failure, and `trajector enable` as the way out. Running
  `trajector enable` and accepting the agreement writes a new record
  and resumes recording.
- A service that refuses this client access to the upload endpoint no
  longer stops uploads for as long as the process lives. The refusal
  now waits and asks again — one minute, then double, up to fifteen.
  When the next attempt is due is kept on disk, so a restart waits out
  what is left of it; how far the doubling has gone is not kept, so a
  restarted process counts its own refusals from one minute again. A
  refused device credential is kept on disk too, and is still never
  retried by itself: `trajector login` ends it. Only one of the two
  stands at a time — the later refusal replaces the earlier — and
  `status` and `doctor` state whichever holds, with when uploads
  stopped and, for a refused endpoint, when the next attempt is due.

## [0.3.1] - 2026-09-20

### Added

- Session files are read while the session runs. `enable` installs one
  more session hook, run when the model stops and when a batch of tools
  finishes; it tells the resident process which file just gained lines,
  and the process reads that one file at once. When no resident process
  is up the hook falls back to what 0.3.0 did: a one-shot reader that
  brings the process up on its way out. `doctor` adds the hook to an
  injection made before it existed.
- The resident process looks at the files of running sessions on its
  own every five minutes, for a session whose hooks are disabled, a
  process that started after the session did, or a session killed
  before its last hook ran. A file is hot while the session's process
  runs or a hook named it within the last day; a cold file is never
  looked at until a hook names it again. The registry keeps both facts
  beside the cursor; nothing new is stored elsewhere.
- Records read from session files leave the machine on thresholds of
  their own — 1 MiB or five minutes, adjustable by the service
  handshake — and at once when a session ends or its process is gone
  and its file stopped growing.
- The data agreement and `PRIVACY.md` say that a call read from the
  session file while the session was running counts as witnessed. The
  agreement version moves to 2026-09-20, so `enable` asks once more.

### Changed

- The resident process now counts a running session as being in use:
  it exits after 30 minutes with neither traffic forwarded nor a
  session file gaining lines, and waits two hours instead while a
  session's process is still running. It never stays up for good.

## [0.3.0] - 2026-09-19

### Added

- A second source of records: the session files Claude Code writes on
  your machine. `trajector enable` now installs session hooks (session
  start, prompt submit, session end). Each hook registers the
  session's own files and starts a one-shot reader that appends what
  the files gained since the last run to the spool and exits — nothing
  runs permanently and nothing is watched. Files are read only for
  projects you enabled; a project that was never enabled has no path
  trajector could even construct. At enable time trajector also finds
  the project's earlier session files (up to a fixed limit, without
  listing any other project's directory) and tells you how many it
  found and how old the oldest is.
- `trajector enable --no-proxy` records a project from its session files
  only. The hooks stand, no base URL is injected, and Claude Code's
  `/remote-control` stays available inside the project. `enable`
  states which shape it installed, and `status` and `doctor` say which
  shape a project records in.
- Before injecting, `enable` judges from the configuration readable on
  this machine whether Claude Code will load trajector's hooks at all
  (hooks disabled in a settings layer, managed settings, a workspace
  not yet trusted, a project on a Windows drive mounted into WSL). It
  says what it found and what to do; it never guesses past what it can
  read.
- Session file contents pass the same redaction as recorded calls, and
  first have the fields that name the session's directory on disk
  replaced with a placeholder. Every other path is uploaded as observed;
  `PRIVACY.md` says so in exactly those terms.
- Recording pauses device-wide when a build meets session file lines
  whose shape its redaction does not cover, so nothing unmasked is ever
  stored. `status` names the reason, `trajector upgrade` tells you the
  next step while the pause stands, and `trajector doctor` lifts the
  pause once a different build has read the files.
- `trajector forget [session-id]` deletes one session's not-yet-uploaded
  records from this machine — from both spool slots and from any
  quarantined batch — and reports one total. It defaults to the current
  session.
- `trajector status` shows the second source per project: how many files
  are registered and when they were last read, what is waiting to
  upload by kind (`rawcall`, `segment`, `session snapshot`, `git snapshot`),
  what the reader
  noticed about the files' shape (counts and field names only, never a
  path or a session id), and how many assistant lines carried no
  reasoning — with a pointer to `showThinkingSummaries` when that
  setting is off. `doctor` additionally walks the project's session
  files and reports sessions that were written without a hook of
  trajector's noticing them; `doctor bundle` carries the same findings.
- `enable` and `status` say what a call the local proxy did not witness
  is worth, before anything of yours is uploaded: a call is witnessed
  when the proxy handled its request and its response on your machine,
  so the sessions a project had before it was enabled, and any session
  that runs while the proxy does not, are rewarded at a lower rate than
  witnessed ones. The tokens are counted in full either way. The data
  agreement, `PRIVACY.md` and the README say the same. The client
  states the rule and no figure: the current rates are published at
  <https://docs.publicai.io/publicai-documentation/publicai-trajector-cli/rewards>,
  and the agreement carries no address of its own.
- A third source of records: the state of an enabled project's git
  repository, observed when a session opens, when it closes, and after
  a shell command that makes a commit. Each record states what `git`
  printed — the commit checked out, its first parent, the branch, and
  the paths that changed between two commits with the identifiers git
  prints beside them. **Only paths and identifiers, never the content
  of any file**, and nothing is written to your repository. `enable`
  installs one more session hook for it, and `doctor` adds that hook to
  an injection made before it existed.

### Changed

- The data agreement covers the second and third sources and its version
  is bumped. Recording pauses for existing users until the new terms are
  reconfirmed with `trajector enable`; forwarding is untouched. The
  version is the day the build carrying the terms was released, and
  `PRIVACY.md` names the version it describes.
- The data agreement says which paths are masked and which are uploaded
  as observed, in the terms `PRIVACY.md` already used: the few fields
  whose value is the directory a session ran in are replaced with a
  placeholder, and every other path a record holds goes up as observed.
  It previously claimed that every field identifying where the project
  lives on disk was masked, which is more than the client does.
- `status` states, for every enabled project, that sessions started
  under another spelling of the project's path — or under a directory
  name Claude Code was told to use instead — are stored under names
  this device does not compute and are not collected. Where a folder
  name trajector would derive could also belong to a different path on
  your machine, it leaves that whole folder alone and says which one
  and why.
- Uploads now use batch schema version 3: one batch carries recorded
  calls, session file segments, metadata snapshots and git observations
  together, and the batch and every record body in it declare one
  version.
- The word `record` now means any entry the spool stores and a batch
  carries; `rawcall`, `segment` and `snapshot` are its kinds. Counts in
  `upload`, `status`, `doctor`, `discard` and `forget` say which they
  count; a count over mixed kinds says "record(s)".
- On a second `enable`, an optional setting trajector already turned on
  is asked as `Keep it on? [Y/n]`. Every question about an optional
  setting now points the same way: yes means on.
- `trajector doctor` reads a project's recording shape from the grant
  written at enable time; the project's settings file is checked
  against it and repaired when it disagrees, never the other way round.
- `CLAUDE_CONFIG_DIR` is honoured wherever trajector reads or writes
  Claude Code's own files: the user-level settings that carry the
  discovery hook, the managed settings, and `remote-settings.json`.
  `doctor` removes a hook trajector left in `~/.claude/settings.json`
  on a machine where Claude Code reads another directory, and says so.
  The reason `doctor` gives for hooks that will not load names the
  settings layer that decided it, not a file path.
- `enable` rolls back through a ledger of every change it made, in
  reverse order: the routing grant, the consent record, the session
  file registry, the project's settings file and the `.gitignore` lines
  it appended. Accepting the agreement and lifting a reconfirmation
  pause are your answers, not files enable touched, and stand.
- A session file whose session leaves the project is retired in the
  registry rather than forgotten, so enabling the project again does
  not read it from the start or send the same record twice.
- The reader keeps a small diagnostic log of line shapes this build did
  not expect. It is bounded (1 MiB, trimmed to its newest half) and no
  longer grows on shapes the build already knows about.
- `trajector logout` states the device-wide pause in the same words
  `status` and `doctor` use: "Recording is paused everywhere", the
  reason, and the one command that ends it.
- `status`, `doctor`, `discard` and `forget` count every kind of record
  the spool holds from one declared list of kinds, so a kind this build
  stores is counted on every surface rather than only on the ones that
  remembered to name it. `forget` now also removes a record that
  declares a kind this build does not know but names your session.

### Fixed

- A device-wide pause now stops the session file reader as well as the
  proxy. Before, "Recording is paused everywhere" in `status` was true
  of recorded calls only.
- One `doctor` run no longer gives two answers about a project's shape:
  it could report that the proxy was not needed and then rewrite the
  base URL into the same project's settings.
- Counts printed as "rawcall(s)" over batches that also held session
  records now say "record(s)".
- A session file line whose object keys are themselves paths can no
  longer surface a path as a "field name" in `status` or in a
  diagnostic bundle.
- A batch left pending by an interrupted upload resumes only the
  records it named, even when a record in the other slot carries the
  same id, and finds them without rereading every record on this
  machine. An offline run used to reread the whole spool once a minute
  for as long as the batch stood, and one unreadable record anywhere
  could block the resend for good.
- A git observation is counted among the records waiting to upload.
  `status` left the kind out of the line, so a spool holding only
  observations was reported as having nothing waiting; `trajector
  forget` left observations behind in a quarantined batch, and
  `doctor requeue` reported such a batch stuck and kept it.
- Stopping the machine no longer kills a recording proxy outright. A
  reboot or a logout asks it to stop and gives it time to finish: live
  Claude Code sessions are drained, captures already complete are
  written, and the uploader runs its last flush.
- A base URL that carries its own credentials (`https://user:pass@relay`)
  works through trajector. The credentials were dropped on the way out,
  so such a relay answered 401 to everything the moment trajector stood
  in the path.
- A large batch over a slow link is no longer cut off after 30 seconds
  whatever budget the upload had escalated to — which retried the same
  attempt forever and eventually filled the spool and stopped
  recording.
- `trajector upgrade` flushes the new binary to disk before it replaces
  the old one, so a crash during the upgrade can no longer leave an
  empty file where trajector was.
- A consent record that cannot be read pauses recording and says so,
  instead of being taken for an agreement that is current.
- The spool's own accounting of its size survives records deleted while
  it is being measured — by `trajector disable` in another process, or
  by the uploader — instead of undercounting and letting the quota stop
  binding.
- Claude Code's settings files are read the same way trajector writes
  them, so a read racing one of trajector's own writes no longer has
  `doctor` report an injection problem that does not exist and rewrite
  a settings file that was already correct.
- The service refusing this device's credential (401) or refusing it
  access (403) stops automatic uploads and says which it was;
  everything captured is kept. When the service will not accept this
  device's pairing token, `status` says so and tells you to run
  `trajector login`, and uploads resume at the next flush after you
  do, with no fixed wait. A 401 used to re-offer the whole batch every
  minute for the life of the process, and a 403 quarantined batches
  one a minute until the spool had walked into a store that is never
  retried automatically.
- In a git record the branch name is masked in the same pass as the
  changed paths, so a secret in a branch name is masked exactly as one
  in a path is. `PRIVACY.md` says which of a git record's fields are
  masked and which are uploaded as git printed them.
- `ARCHITECTURE.md` stated that records carry `schema_version 1`. They
  carry 3.
- A session's records no longer wait on disk for the next prompt. The
  flush the recording process runs as it stops now uploads whatever the
  spool holds instead of leaving what is under 10 MiB and newer than 24
  hours for a run that may be days away. A service that refused this
  build, this account or this device is still not asked again on the way
  out.

### Security

- A credential value that contains a `,`, `;` or `&` is masked to its
  end. Only the head was masked before, which left the rest of the
  password in a record that reads as redacted.
- A credential named by its key is masked in the JSON spelling too
  (`"db_password": "…"`), not only in `KEY=value`. A JSON document that
  arrives inside a string — a tool result, an MCP answer, a read of a
  `.json` config — was masked as structure and shipped in the clear as
  text.
- A credential that also appears as a bare array element — an argument
  vector, say — is masked there as well, under the verdict its own key
  established elsewhere in the same record.
- An AWS access key id is masked on its own. It was masked only when a
  secret access key stood within a few lines of it; an id in a sentence
  you typed, in the output of a command, or in the
  `aws_access_key_id = …` line of a credentials file was not. The
  documented `AKIA…EXAMPLE` placeholder is masked too.
- A Slack `xox…-` token is masked by its prefix alone, so a token whose
  body does not match a catalogued shape is masked all the same.

## [0.2.1] - 2026-08-31

### Added

- `trajector enable` asks about one optional Claude Code setting,
  `showThinkingSummaries`. Claude Code stopped generating these
  summaries by default in v2.1.89; turning the setting on shows you the
  model's reasoning again, and makes contributed records carry it
  instead of an empty field — which is why we ask. The question states,
  on screen before you answer: which key changes and to what, what it
  does for you, what it does for us, that it costs you nothing
  (reasoning is generated and billed either way), that it reaches this
  project only, how to undo it, and that declining changes nothing
  else. Accepting has trajector write the project's own
  `settings.local.json` and record what was there before; a value you
  set yourself is stated, left alone, and never recorded; a value you
  explicitly turned off elsewhere flips the suggested answer to no and
  names the settings layer it came from. Without an interactive session
  — a script, a pipeline — nothing is asked and nothing is written.
- `trajector disable` and `trajector uninstall` put an accepted setting
  back exactly as it was before trajector wrote it — the key deleted if
  it was absent, an explicit `false` restored — unless you edited it
  since: your later edit always wins. Declining ends the asking; the
  choice stays visible in `trajector status`, and rerunning `enable` is
  how you change your mind.
- `trajector status` closes the project section with the setting's
  state: a recommendation while it is off and never declined, one
  factual line once declined, and "on" marked as trajector's write or
  as your own. `doctor` says nothing about it — an optional setting
  left off is not a fault.
- `PRIVACY.md` publishes the rule all of this follows: what a setting
  must satisfy before trajector may ask for it, how trajector may ask
  (never blocking, one refusal ends it), what must be disclosed every
  time, and the conditions under which `enable` may write a setting at
  all.

### Changed

- The data agreement gains a clause covering these settings writes and
  their exact undo, and its version is bumped. Recording pauses for
  existing users until the new terms are reconfirmed with
  `trajector enable`; forwarding is untouched.

## [0.2.0] - 2026-08-30

### Added

- Uploads pause when the service refuses them until the account's data
  authorization is complete. Everything captured is kept, nothing is
  quarantined, automatic uploads stop instead of re-offering the batch
  every cycle, and `upload`, `status`, and `doctor` all point at the
  page the service names for completing it. This refusal can stand
  together with a required upgrade, and the surfaces name both.
- `status` and `doctor` can now see an upload backoff. When the service
  asks uploads to slow down, or an attempt runs out of time, the pause
  and its expiry are recorded beside the uploader's other state — so
  both surfaces say uploads are paused and until when, a proxy
  restarted inside the wait honours what is left of it, and the next
  acknowledged upload clears it.
- `doctor` explains every upload gate the same way — the required
  upgrade, the incomplete data authorization, an active backoff — one
  sentence for what is true and one for what ends it.
- `doctor` tells a batch the service refused apart from records this
  machine set aside because they no longer read back as rawcalls, and
  offers each kind only the way out that works: requeue or discard for
  a refusal, discard alone for unreadable records — which requeue now
  refuses up front instead of failing one record at a time.

### Changed

- One unreadable record no longer slows the batch it is in: packing
  answers for every record in one pass, uploads the readable ones, and
  reports everything set aside at once.
- After an attempt that ran out of time, `trajector upload` reports the
  resulting pause the same way every later flush does, and says the
  last attempt timed out — which is not the service asking to slow
  down, and no longer reads like it.
- Building from source embeds the version git describes instead of
  reporting `dev`, so the service's version gates see a real version.

### Fixed

- `install.sh` picks the same release `trajector upgrade` picks. It
  used to select a draft release when one named the highest version —
  failing the install against assets that do not exist — and to let a
  release candidate published after its finished version win on
  publication order. Both installers now rank releases by
  semantic-version precedence, skipping drafts, and one test drives
  both against the same release index so their answers cannot drift
  apart again.
- `enable` and `disable` against a configuration directory this user
  cannot write fail within a second with the real permission error,
  instead of retrying for thirty seconds and reporting a lock timeout.
- Ten batches of small robustness fixes across capture, redaction,
  forwarding, settings handling, and the lifecycle commands, produced
  by an unattended scan-fix-review pipeline with the full test suite
  and an independent review pass gating each batch.

## [0.1.1] - 2026-08-14

### Changed

- Releases carry macOS and Linux only. The Windows build is not
  published: the code compiles and is tested for it, but the end-to-end
  pass against the service has only been run on the other two, and an
  archive on the releases page reads as a platform we support. The
  0.1.0 Windows archives stay published — nothing that already runs
  stops running — but `trajector upgrade` on such a build now reports
  that this release's archive is not published and leaves the working
  binary in place, and `install.sh` sends Windows to WSL instead of to
  a download that would 404. Publishing resumes with the platform.

### Added

- `install.sh`: a one-line install for macOS and Linux that picks the
  right archive, verifies it against the release's checksums, and
  refuses to install anything unverified. Windows gets printed manual
  instructions, including how to clear the download mark.
- `trajector upgrade`: replaces this binary with the newest published
  release. The archive is verified before anything is replaced, a
  failed upgrade leaves the working binary untouched, and an
  installation a package manager owns is handed back to that manager.
- Every surface that reports the service asking for a newer client —
  `upload`, `status`, `doctor` — now names `trajector upgrade`, and
  relays what the service said about the refusal when it said anything.
  A required version number alone cannot explain why or by when; the
  sentence beside it can. The diagnostic bundle carries it too.

### Fixed

- `status` and `doctor` no longer tell a client that already meets the
  service's minimum version to upgrade. The service announces that
  minimum on every acknowledgement, so one successful upload used to
  leave a compliant build carrying the requirement and the instruction
  for good — and reading the very same two lines on the one occasion
  they meant something. Both surfaces now compare the two versions:
  a build that meets the minimum hears nothing about it, a build that
  is behind is told so and told what to run, and a pair no order covers
  — a development build, say — is stated without a remedy it cannot
  act on. A refusal the service explained is still relayed in full
  whatever the comparison says: while it stands, uploads really are
  stopped.
- `trajector upload --force` no longer answers a pause by suggesting
  `--force`. Neither pause the service can impose — a refusal or a
  request to slow down — is what `--force` bypasses; it bypasses this
  client's own upload thresholds. A run that already used it was being
  sent back to the switch it was holding down. The offer now appears
  only where it is the real next step: on a run that has not tried it.
- `trajector status` names the span its capture counts cover. They
  count one proxy's run, and the proxy exits when it goes idle, when a
  newer release takes the port, and with the machine — so calling them
  a day's work read low in exactly the direction a user takes for "it
  has stopped recording", and a restart could print a spool holding
  captures beside a count of zero. They are now labelled for the run
  whose uptime is on the line above, and no longer reset at midnight
  as well: two origins for one number left no span a reader could name.
- `trajector upgrade` no longer installs over a path that is not a
  file. What a rename does when a directory stands where the binary
  belongs differs between systems, and on Windows it moved the
  directory aside and left the new binary in its place. The refusal is
  now the program's own, before anything is written.
- A session started from a shell that configures its own base URL no
  longer has that relay replaced by the official endpoint. The hook
  that reconciles a project's upstream runs inside a session whose
  environment already carries our injection, which hid the shell's own
  setting from it; it now recognises that it cannot see the answer and
  keeps what the grant recorded, instead of guessing.

### Security

- The service's wording for a rejected batch is stripped of anything
  that could draw on a terminal, both where it arrives off the network
  and where it is read back from a quarantined batch's reason file.
  It is printed by `upload`, printed again by `doctor` among `ok:` and
  `problem:` lines, and carried in the diagnostic bundle, so it could
  otherwise forge a whole line the user reads as our own verdict. It is
  also cut without breaking a character.
- Free text the service supplies — the upgrade explanation and the
  handshake notice — is stripped of anything that could draw on a
  terminal before it is stored or printed: escape sequences, carriage
  returns, line breaks, and invisible or direction-changing characters
  all become spaces, and the result is one capped line. Printed beside
  our own output, such text could otherwise forge a line the user
  reads as the client's own report.

## [0.1.0] - 2026-08-09

First release: local capture proxy with lazy lifecycle, consent-gated
routing, verbatim capture with streaming reassembly, local redaction,
spooling with a bounded quota, acknowledged idempotent batch uploads,
enable/disable/logout/uninstall lifecycle, status and doctor (including
quarantine requeue and diagnostic bundles), and the release pipeline.

Hardened ahead of the tag:

- The proxy port's holder is trusted only after it answers an
  admin-token challenge, with one token published per listen address.
  Management calls that act on the port wait out a sibling still
  starting up instead of blaming it, and each rides a connection of its
  own, so a takeover never leaves a dead pooled connection behind.
- Only a strictly older release is asked to drain and hand the port
  over, and the flush a proxy runs on its way out is bounded so the
  port is released inside its successor's wait; whatever that flush did
  not upload stays spooled and uploads later under the same batch id.
- Upload attempts get a time budget sized to the batch, unreadable
  records are set aside instead of stalling every upload, and
  `trajector doctor discard` deletes a quarantined batch for good — the
  terminal counterpart to `trajector doctor requeue`.
- `trajector status` says why recording stopped — a full or otherwise
  unwritable spool — in the same words doctor uses, and the dashboard
  stays whole when a store cannot be read.
- State files are replaced and read atomically on every platform,
  Windows rename collisions included.

[0.8.4]: https://github.com/PublicAI01/trajector-cli/compare/v0.8.2...v0.8.4
[0.8.2]: https://github.com/PublicAI01/trajector-cli/compare/v0.8.1...v0.8.2
[0.8.1]: https://github.com/PublicAI01/trajector-cli/compare/v0.8.0...v0.8.1
[0.8.0]: https://github.com/PublicAI01/trajector-cli/compare/v0.7.1...v0.8.0
[0.7.1]: https://github.com/PublicAI01/trajector-cli/compare/v0.7.0...v0.7.1
[0.7.0]: https://github.com/PublicAI01/trajector-cli/compare/v0.6.1...v0.7.0
[0.6.1]: https://github.com/PublicAI01/trajector-cli/compare/v0.6.0...v0.6.1
[0.6.0]: https://github.com/PublicAI01/trajector-cli/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/PublicAI01/trajector-cli/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/PublicAI01/trajector-cli/compare/v0.3.7...v0.4.0
[0.3.7]: https://github.com/PublicAI01/trajector-cli/compare/v0.3.6...v0.3.7
[0.3.6]: https://github.com/PublicAI01/trajector-cli/compare/v0.3.5...v0.3.6
[0.3.5]: https://github.com/PublicAI01/trajector-cli/compare/v0.3.4...v0.3.5
[0.3.4]: https://github.com/PublicAI01/trajector-cli/compare/v0.3.3...v0.3.4
[0.3.3]: https://github.com/PublicAI01/trajector-cli/compare/v0.3.2...v0.3.3
[0.3.2]: https://github.com/PublicAI01/trajector-cli/compare/v0.3.1...v0.3.2
[0.3.1]: https://github.com/PublicAI01/trajector-cli/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/PublicAI01/trajector-cli/compare/v0.2.1...v0.3.0
[0.2.1]: https://github.com/PublicAI01/trajector-cli/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/PublicAI01/trajector-cli/compare/v0.1.1...v0.2.0
[0.1.1]: https://github.com/PublicAI01/trajector-cli/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/PublicAI01/trajector-cli/releases/tag/v0.1.0
