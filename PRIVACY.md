# Privacy and data flow

This page describes everything trajector does with data on your machine and
what leaves it. The client is fully open source; every statement here can be
checked against the code in this repository.

It describes version 2026-12-31 of the data agreement — the version
`trajector enable` shows you in full and records when you accept it. The
agreement and this page state the same terms and change together; the
version is the day the build carrying those terms was released.

## What is collected

Nothing, until you opt a project in. `trajector enable`, run inside a
project, shows the data agreement and requires an explicit yes. Only after
that is anything collected from the project, and it is collected from three
sources: the project's Claude Code API traffic, which flows through the
local proxy; the session files Claude Code writes on your machine for that
project; and the state of that project's git repository at a few moments
during a session.

**From the proxy.** For an enabled project, the proxy records **successful
`POST /v1/messages` exchanges, verbatim**: the full request (system prompt,
tools, messages) and the full response (content, thinking signatures,
usage), plus the HTTP status, timestamps, API version headers, and a
**hash** of the project's root path. Streamed responses are reassembled into
the equivalent non-streaming object; when reassembly fails, the raw stream
text is kept and the record is marked `garbled` instead of being dropped or
repaired.

**From the session files.** Claude Code writes a file for every session it
runs in a project. For an enabled project, trajector reads those files and
records their lines as Claude Code wrote them, while the session runs: a
session hook reports each turn to the resident process, which reads the
file then, and looks at the files of running sessions on its own every
few minutes in case a hook was missed. The session files contain
what the proxy cannot see: your tool results, including the contents of the
files that were read and the changes that were written; your working
directory and git branch; and the full conversations of subagents.

**From git.** When a session starts, when it ends, and after a shell command
that makes a commit, trajector runs `git` in the enabled project and records
what it prints: the commit that is checked out, its first parent, the branch
name, and the list of paths that changed between two commits together with
the blob identifiers git prints beside them. **Only paths and identifiers are
recorded — never the content of any file**, and no `git` command trajector
runs writes anything to your repository. Each such record also says how far
inside the project the session was running, never the absolute directory.

**Sessions from before you enabled the project.** When you enable a
project, trajector also collects, once, the session files that project had
already written before that moment. `trajector enable` tells you how many
there are and how old the oldest one is, and reads them in the background
right away. After that, trajector does not scan backwards again unless you
ask it to. `trajector enable --no-earlier` leaves them alone: those files
are then never registered, and nothing reads them.

Records are observed facts and are never rewritten: model identifiers,
thinking signatures, and usage figures stay exactly as the API produced
them, session lines stay exactly as Claude Code wrote them, and what `git`
prints is copied as printed.

## What is never collected

- **Projects you did not enable.** Consent is enforced structurally, on both
  sources. On the proxy, only requests carrying an enabled project's token
  are recorded; everything else is forwarded untouched — recording it is not
  a code path that exists. For session files, trajector never lists the
  folder where Claude Code keeps them: the paths it opens are derived from
  the enabled projects' own paths, so the paths to other projects' session
  files are never constructed and those files are never opened. Where a
  derived folder name could also belong to a different path on your machine,
  trajector leaves that whole folder alone, and `trajector status` says which
  one and why.
- **Credentials.** `Authorization`, `x-api-key`, and other credential
  headers are never written to disk, in any file, in any state.
- **Project paths.** Stored records and uploads identify a project only by a
  hash of its root path. In session records, the few fields whose value is
  the directory the session ran in are masked before upload. Every other path
  is kept as observed: the environment description Claude Code writes at the
  start of a session, and your tool results, may hold file paths from your
  machine, and trajector does not rewrite them, because rewriting them would
  destroy the data itself.
- **Telemetry.** There is no separate reporting channel. A block of
  counters about the client itself rides along inside data uploads you
  already consented to — every field is listed under
  [Counters that ride along with each upload](#counters-that-ride-along-with-each-upload)
  — and no upload means no counters. The one-time project discovery hint is
  computed locally and never touches the network.
- **Diagnostics, unless you send them.** `trajector doctor bundle` writes an
  archive you can inspect and attach to a report yourself. It contains
  identities, counters, and timestamps — never captured records, credentials,
  or clear-text tokens. Where another program holds the proxy port and this
  build may not use it, the archive also names that program and its process
  id, as your operating system reports them, so you can see what stands in
  the way. It names neither for a holder that can be a proxy of your own,
  and neither where this machine cannot read them. Nothing reports home on
  its own.

## What happens on your machine

Recorded calls, recorded session lines, and recorded git observations wait
in a local spool, in files
and directories readable only by your user account (0600/0700), under a
bounded disk quota (2 GiB by default). A full spool stops recording; it
never evicts captured data. The proxy keeps an account of the calls it
did not record, in `dropped-captures.json` in its state directory: for
each reason it names — a full spool, a call larger than the record limit,
a call that ended before it was captured in full, a record it could not
assemble or write — how many calls, how many bytes they held, and when
the first and the last were given up. It holds no content and no path, it
is not reset when the proxy restarts, and `trajector status` and
`trajector doctor` show it. trajector only reads the session files Claude
Code writes; it never writes to them.

Before anything is uploaded, records from every source pass the **same local
redaction pass**. It masks secrets — API keys, tokens, passwords, and other
credential-shaped strings — and personally identifying strings — email
addresses and phone numbers — while preserving JSON structure, message
order, tool-call pairing, and thinking signatures. In session records, the
few fields whose value is, by construction, the directory the session ran in
— `cwd` is the one you will recognize — are replaced with a placeholder
first, and the lines then pass the same redaction as recorded calls. Every
other path is uploaded as observed, including the working directory stated
in the environment description Claude Code writes at the start of a session,
and any file your messages and tool results name: trajector does not rewrite
an observation, because rewriting it would destroy the record.
In a git record the branch name and the changed paths pass the same masking,
and the commit and blob identifiers are left exactly as git printed them.
A session record whose shape this build's redaction does not cover is held
on your machine, in a place nothing uploads from, and reading goes on from
the next record; `trajector status` and `trajector doctor` say how many are
held, a later build that reads them cleanly uploads them the next time you
run `trajector doctor`, and `trajector forget <session-id>` deletes them.

**Redaction is best-effort.** We mask secrets and personal data on your
machine before upload, and again on our servers before delivery to buyers.
Both passes can miss some, and what they miss may be in the data we sell.
Do not enable trajector in projects with secrets you cannot expose.

Known limitations: masking applies to values only — a secret placed in a
JSON key position is not masked, because keys are structure and the pass
never rewrites them. A password that looks like a plain word, such as
`password: hunter2hunter`, can be left as written when no login target such
as `user@host` is within three lines of it, because nothing tells it apart
from ordinary text. A password that contains `***` or `...` can be left as
written too, because a value shown masked or cut short looks the same.

**Nothing is masked for being random alone.** A secret is masked when its
format is one trajector knows, or when it is random and the name of a secret
stands just before it: `api_key`, `password`, an `Authorization` or `Cookie`
header, a flag such as `--token`. Where that is not clear, the text is
uploaded as written, because hashes, identifiers and code look much the same
and masking them would destroy the record. So some secrets can be left as
written even with a name beside them: one that is short, one of letters
alone, one in hexadecimal, one with punctuation inside, one longer than 512
characters. So can a key pasted on a line of its own, one named only further
away in a sentence, and the signature of a signed address. Email addresses
at the domains reserved for examples and tests, such as `example.com` and
`localhost`, are not masked either.

**Images and documents.** Claude Code sends an image or a PDF document to
the API as base64 content inside a message: a screenshot you paste, or a
file that a tool such as `Read` opens. trajector records this content with
the rest of the call. **Redaction cannot see what an image or a PDF
shows**: it masks text, and this content is not text. A key, a password, or
another person's personal data in a screenshot goes up with it.

You can stop this. Set `"upload_images_and_documents": false` in
`config.json` in your user config directory. Then each image and document
is uploaded only as a placeholder: the SHA-256 digest of its base64
content, its media type, its size in bytes and, for a PNG, JPEG or GIF
image, its width and height. This covers the image or document in the
call, and the copy that Claude Code keeps in its session file when a tool
such as `Read` opens an image or a PDF. One copy is not covered: older
versions of Claude Code may also keep the images that a notebook's cells
output, in the session file's record of a `Read` of that notebook. That
copy is uploaded whatever the setting says; current versions of Claude
Code do not keep it. The next upload uses the setting, also for records
that were captured before you changed it. If the setting is not in the
file, images and documents are uploaded. If `config.json` cannot be read
while the proxy runs, images and documents go up as placeholders until it
can, and `trajector status` says so and why. `trajector status` always
shows which of the two is in effect. Your rewards do not change
with this setting. When data from a session that has placeholders is
delivered, it is labelled as such.

## Settings we ask you to change

Some Claude Code settings make the data you contribute more complete, and so
more valuable to us. That is our reason for asking, and we say so every time
we ask.

**By default we ask; we do not act.** trajector tells you what to change and
leaves the change to you. What `trajector enable` asks you is the one
exception, and it is described below.

### A setting we require

One setting is not optional: `showThinkingSummaries`. Claude Code stopped
generating summaries of the model's reasoning by default in v2.1.89; this
setting turns them back on. Sessions recorded without reasoning summaries are
not rewarded: they are still recorded and uploaded, but they earn nothing. The
exact rule — what counts as a session with summaries, and how the desktop app,
`claude -p` and the SDK turn them on — is published at
https://docs.publicai.io/publicai-documentation/publicai-trajector-cli/reasoning-summaries
and is not fixed by the client.

Everything else in this section applies to it, with two exceptions: declining
it has the cost just described, and one refusal does not end it. When sessions
in a project you enabled carry no reasoning summaries, trajector may remind you
with a session notice at most once a day in that project. It never blocks you,
and it stays listed in `trajector status`.

### What we may ask you to change

An optional setting qualifies only if all six of these hold:

1. **It costs you nothing.** Your token usage is identical with it on or off.
2. **It does not make your own use of Claude Code worse.**
3. **You can change it back yourself**, at any time, without us.
4. **Its effect is visible to you** — not something only we can observe.
5. **Declining costs you nothing.** Recording, compensation, and everything
   trajector does are identical whether you accept or decline.
6. **Its effect does not reach past what you already consented to.** A setting
   that would change Claude Code's behaviour in projects you never enabled
   does not qualify.

A setting that fails any one of these is never asked for.

### How we may ask

- **Never blocking.** A recommendation appears only in the output of a command
  you ran yourself, or as a session notice that does not interrupt you. There
  is nothing you must answer in order to continue.
- **One refusal ends it for an optional setting.** Decline an item and
  trajector stops bringing it up. It stays listed in `trajector status`, where
  you can change your mind, and appears nowhere else.

### What we tell you, every time

Before you decide, for each setting:

- which key changes, and to what
- what it does for you
- what it does for us — why we want it
- how far it reaches: this project only, or every project on this machine
- how to undo it
- what happens if you decline

### The one exception: what `trajector enable` asks you

`trajector enable` asks you about each qualifying setting and writes the ones
you accept. This is the only place trajector writes a setting it does not need
in order to function, and it is allowed only when all of these hold:

- **the answer we suggest is yes — unless your own configuration already says
  otherwise.** A setting you have explicitly turned off elsewhere is suggested
  as no, and says what it is set to now, what accepting would change it to, and
  what leaving it alone costs you.
- every setting states all six disclosures above, on screen, at the moment you
  answer
- **declining is as visible and as easy as accepting**, and the question cannot
  go by without being seen
- every setting stays visible and changeable afterwards in `trajector status`
- **the change can be undone exactly** — restored to what it was before we
  wrote it. A setting we cannot undo exactly is never asked about here, only
  suggested for you to apply yourself.
- **it is asked only where a person can answer.** With no interactive session —
  a script, a pipeline, or any flag that answers for you — nothing is asked and
  nothing is written, because none of the conditions above can be met when
  nobody is reading.

Nothing here fixes the shape of the question. A prompt, a list, or anything
else is allowed as long as every condition holds; a shape that cannot meet one
of them is not.

### Settings added later

When a later release adds a setting, you hear about it once through the
non-blocking path above, whether or not you have already run `enable`. It
follows the same rule: one refusal ends it.

## What leaves your machine

Redacted records of all three kinds — recorded API calls, recorded session
lines, and recorded git observations — are packed into compressed batches (by default when 10 MiB or 24
hours accumulate) and uploaded over HTTPS to the trajector service,
authenticated by your device pairing token. The upload destination can be
changed only through `config.json` in your user config directory (field
`platform_url`, https required off-loopback) — never through an environment
variable, so nothing a repository ships can redirect your uploads. A
non-default destination is announced at `enable` and at proxy start; it is
never silent. Each batch carries a client-side
idempotency key, so a retried upload can never be counted twice. Local
records are deleted **only after** the service acknowledges the batch by
echoing that key; any other answer leaves your data in place for retry.

### Counters that ride along with each upload

Each batch carries, next to its records, a block of counters about the
client itself. It replaces a separate telemetry channel: nothing is
reported unless a batch is uploaded, and the block travels with nothing
else. Every value is a count, a size in bytes, a duration in seconds, a
platform name or a yes/no; none is content from a record, and none is a
path. The fields, by the names they travel under:

- `recorded_today`, `sse_degraded_today`, `captures_dropped`: how many
  calls the running proxy recorded today, how many streamed responses it
  could not reassemble, and how many calls it gave up on. They start again
  each time the proxy starts.
- `proxy_uptime_seconds`: how long the proxy that built the batch has been
  running.
- `spool_usage_bytes`, `spool_quota_bytes`: how much is waiting on disk,
  and the limit.
- `spool_waiting`: how many records are waiting on disk, by kind: recorded
  calls, session segments, session metadata snapshots, git observations.
- `spool_oldest_record_age_seconds`: how long the oldest waiting record has
  waited.
- `upload_failures_since_last_ack`, `upload_last_failure_class`: how many
  uploads failed since the last one the service acknowledged, and how the
  latest failed: it ran out of time, the service asked for a pause, or a
  server or network error.
- `dropped_captures`: the account kept in `dropped-captures.json`, described
  above: for each reason, a count, the bytes, and the first and last time.
- `os`, `arch`: the operating system and processor family this build runs
  on, as the Go toolchain names them, such as `linux` and `amd64`.
- `build_modified`: whether this build was made from a source tree with
  changes not committed, as the Go toolchain recorded it. The build says
  this of itself; nothing checks it.

trajector also asks GitHub whether a newer release exists. The request is an
HTTPS GET to
`https://api.github.com/repos/PublicAI01/trajector-cli/releases`, unless
`releases_url` in `config.json` names another https source. The only
header it sets is `User-Agent: trajector/<version>`; it carries no token, no
project data, and no device identifier. GitHub sees the network address the
request comes from. The session hooks start this check at most once every 24
hours, or at most once an hour while the trajector service answers that this
version is too old. When a newer release exists, trajector downloads its
archive and `trajector_checksums.txt` from that release, and installs it
only if the checksum matches. An installation a package manager owns, such
as Homebrew, is never replaced: you are told once per release to run
`brew upgrade trajector`. `trajector upgrade` sends the same request when
you run it. To stop the automatic check, set `"auto_upgrade": false` in
`config.json`. Then nothing goes to GitHub unless you run
`trajector upgrade`. A build made from source never checks.

A session often sends the same image again with each later call. When the
trajector service states that it can restore them, each image or document
goes up in full at least once in each session — for a call recorded by the
proxy, at least once in each project and UTC day — and a later copy goes
up as the SHA-256 digest of its base64 content. The service puts each copy
back in the data it delivers.

A repository assessment that you send with `trajector repo assess
--submit` is not a record and is not part of a batch; what it sends is in
[Repository assessment](#repository-assessment).

Contributed data is sold to third-party buyers and contributors are
compensated. That fact is public by design; buyer identity and commercial
terms are confidential, the sale itself is not. Records captured through a
third-party base URL (a relay you configured yourself) are labelled as
third-party origin; reward terms are the same regardless of origin.

What a record is worth does depend on whether the local proxy witnessed the
call it is of. A call is witnessed when the proxy handled its request and
its response on your machine. A call trajector read from the session file
while the session was still running — which is how a project enabled with
`--no-proxy` is recorded: the session hooks tell the resident process each
time the file gains a turn, and it reads that file then — may also count
as witnessed. The sessions a project had before you enabled it, and any
session whose file was read only after it ended, are not witnessed. Calls
that were not witnessed are rewarded at a lower rate than witnessed ones;
the tokens are counted in full either way, and only the amount is reduced.
This page states the rule and no figure: the current
rates are published at
[docs.publicai.io](https://docs.publicai.io/publicai-documentation/publicai-trajector-cli/rewards)
and are not fixed by the client.

## Revoking consent and deleting data

Every deletion below applies to all three kinds of records — recorded API
calls, recorded session lines, and recorded git observations — in the same
way. It reaches trajector's own
copies only: the session files Claude Code writes on your machine are yours,
and trajector never modifies or deletes them — not on `disable`, not on
`uninstall`.

- `trajector disable` (per project): removes the settings injection, revokes
  the project token, and deletes the project's local unuploaded records —
  both the spool and any upload-rejected quarantine.
- `trajector disable --purge`: additionally asks the service to delete the
  project's uploaded but not yet delivered data.
- `trajector doctor discard <batch-id>` (or `--all`): deletes a
  quarantined batch's records from this machine for good, after asking
  you to confirm. It is a local deletion only — nothing is sent anywhere
  and nothing already uploaded is affected.
- `trajector logout`: revokes the device token and pauses recording
  everywhere; forwarding is unaffected. Logging in again resumes.
- `trajector uninstall`: removes every injection, stops the proxy, and
  optionally deletes all local data. Run it before deleting the binary —
  removing the binary alone does not clean up the settings injections.

Deletion cannot reach copies already delivered to buyers, which stay under
the license you granted, or anything already published in an open dataset.
It reaches everything else.

## Repository assessment

`trajector repo assess [<path>]` describes one git repository that you name.
It is not part of recording: it needs no enabled project, it runs only when
you run it, and it has its own terms, separate from the data agreement. The
current version of those terms is 2026-11-16. `trajector repo assess
--submit` shows them in full and asks you to agree before it sends anything
the first time, and again whenever the version changes; trajector records
on this device which version you agreed to, and when. Agreeing to them does
not agree to the data agreement, and the data agreement does not cover
them.

### What it reads on your machine

It runs `git` in the repository with read-only commands. It reads the
commit history reachable from `HEAD`, merges left out: each commit's id,
author time, author name and email address, `Co-authored-by` trailers,
message, and the paths it changed. It reads the path names of one tree. It
does not open any file in the repository, and no `git` command it runs
writes to it. Author names and email addresses are used only to count the
authors and to give each one a number; they are not printed and not sent.

Without `--submit`, nothing else is read, nothing is written, and nothing
is sent: the command prints the readout and ends. `--json` prints the same
readout as JSON.

With `--submit`, it also reads:

- the commit `HEAD` names and the repository's first (root) commit;
- the URL of each remote from the repository's git configuration, only to
  name the kind of host it is on, and whether the repository is a partial
  clone;
- for each changed path, the number of lines added and deleted, which `git`
  computes from the file content. trajector reads only the two numbers. A
  partial clone lacks the file content, and `git` would fetch it over the
  network, so for a partial clone no line counts are computed: they are
  sent as `null`.

Reading the repository never goes to the network: every `git` command runs
with no transport allowed, so not even a partial clone can fetch what it
lacks. A partial clone made without trees (`--filter=tree:<depth>`) lacks the
paths each commit changed, so the command refuses it and says so. A shallow
clone gets a readout, marked incomplete; `--submit` refuses it before asking
anything, because its history and its first commit are not all there.

### What `--submit` sends

Before anything is sent, `--submit` asks four questions, writes everything
it would send to the file you name with `--preview=<file>`, shows the terms
until you agree to them, and asks you to confirm. The file holds the
request body as it is sent, indented for reading; it is never written over
an existing file, and trajector does not delete it. If you answer the first
question with "someone else owns it" or "I am not sure", the command stops
there and sends nothing. With every answer given as a flag and `--yes`, the
command asks nothing, and it refuses to run until you have agreed to the
current terms once.

The submission is one HTTPS request to the trajector service, gzip-compressed
and authenticated by your device pairing token. It is sent once: if it does
not go through, the command says why, and nothing is kept on your machine to
send it again. It holds these fields:

| Field | What it holds |
|---|---|
| `format` | The version of this layout |
| `consent_version` | The version of the terms you agreed to |
| `repo` | `root_commit`: the id of the repository's first commit (of several, the earliest); `head_commit`: the id of the commit `HEAD` names; `remote_hosts`: for each remote only the kind of host, one of `github`, `gitlab`, `bitbucket` or `other`, never the URL. If any of this code is public, these ids can identify it |
| `declaration` | Your four answers: `ownership`, `ever_public`, `in_production`, `ai_share` |
| `readout` | The readout the command printed: `rule_version`, `as_of`, `shallow`, `commits`, `first_commit`, `span_years`, `active_months`, `authors`, `authors_ge3`, `top_author_share`, `commits_by_year` (for each `year`, its number of `commits`), `commits_last3y`, `test_commits`, `src_commits`, `cochange`, `cochange_src1_5`, `cochange_src2p`, `cochange_last3y`, `adjacent_pairs`, `cochange_or_adj`, `cochange_rate`, `ci_commits`, `agent_commit_share`, `files`, `src_files`, `test_files`, `test_code_files`, `test_file_share`, `main_lang`, `main_lang_share`, `n_langs_10pct`, `has_ci`, `has_manifest`, `has_lock`, `manifest_lock_paired`, `has_docker`. Counts, shares, yes-or-no values, dates and a language name |
| `commits` | `total`: how many commits there are; `truncated`: whether `items` leaves the oldest out; `items`: the commits, newest first, at most 20,000 |
| each of `items` | `id`: the commit id; `authored_at`: the author time; `author`: a number that stands for the author in this submission; `agent`: whether a coding agent made or co-authored the commit; `message`: the **commit message**, without the lines that name a person (`Co-authored-by:`, `Signed-off-by:` and every other `<word>-by:` line, and `Cc:` lines), at most 2,000 bytes; `message_truncated`: whether it was cut; `paths`: the **changed file paths**, at most 200; `path_count`: how many paths the commit changed; `paths_truncated`: whether some were left out |
| each of `paths` | `path`: the path relative to the repository root, at most 1,024 bytes; `added` and `deleted`: the number of lines, or `null` |

Commit messages and paths pass the same local redaction as every other
upload before they are cut to size: secrets, email addresses and phone
numbers are masked by their form. Any other name, path, URL or word that
someone wrote in a commit message is sent as it was written: redaction
cannot know which of them are confidential to you. The preview file shows
what remains.

What the service does with a submission: it uses it to assess the repository
and to decide whether to contact you about buying or licensing it, at the
email address of your trajector account. Trajector may also use submissions
in aggregate, in a form that identifies no repository and no person, to
check and adjust how it assesses repositories. It uses a submission for
nothing beyond these two uses. A submission gives no one any right to your
code, and commits neither you nor trajector to anything.

### What it never sends

- File content and diffs. The only thing taken from file content is the two
  line counts per path.
- The author name and email address of any commit: each author is a number.
- Message lines that name a person, such as `Co-authored-by:` and
  `Signed-off-by:`. A name written anywhere else in a message is sent as
  written.
- Remote URLs and host names, other than the kind of host named above.
- The location of the repository on your machine: every changed path is
  relative to the repository root, and a path that is not is left out. A
  path written in a commit message is sent as written.
- Anything at all without `--submit`, and anything before you confirm.

### Deleting a submission

Email support@publicai.io from the email address of your trajector account,
with the submission id the command printed or the repository's first commit
id; that submission is deleted. If you ask us to close your trajector
account, we delete all of your submissions. The preview file is yours: delete it as you would any
other file.

## Questions

Open an issue in this repository, or see [SECURITY.md](SECURITY.md) for
reporting vulnerabilities privately.
