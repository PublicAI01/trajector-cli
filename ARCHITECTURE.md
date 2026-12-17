# Architecture

Trajector is a single Go binary with three jobs: route an enabled project's
Claude Code API traffic through a local proxy, record those exchanges
verbatim as a best-effort sidecar, and upload redacted batches. This page
describes how the pieces fit; the package-by-package map is in the
[README](README.md#layout).

```
Claude Code ──HTTP──▶ 127.0.0.1:41100 (trajector proxy) ──▶ upstream API
   ▲    settings.local.json:                │
   │      ANTHROPIC_BASE_URL ─┐             ├──▶ spool (rawcalls, local)
   └── session hooks ─────────┘             │        │ redact → batch
        (start proxy on demand)             │        ▼
                                            │    trajector service (HTTPS)
                                            └──▶ healthz / selfcheck
```

## The consent boundary is the routing layer

`trajector enable` mints a random per-project token, records it in a routing
table, and injects `ANTHROPIC_BASE_URL=http://127.0.0.1:41100/t/<token>`
into the project's own `.claude/settings.local.json`. The proxy records an
exchange only when its token resolves to an active grant. Traffic without a
valid token — disabled projects, revoked tokens, bare paths — is forwarded
untouched and never recorded. Privacy does not depend on a filter being
correct; unauthorized capture has no code path.

Reading a project's session files and observing its git repository ask the
routing table the same question before they store anything, so every
recording path passes one gate: a device-wide pause — a withdrawn
agreement, a line shape this build cannot mask — stops both readers as well
as the proxy. Forwarding is never gated.

Enable is transactional: settings injection, routing grant, consent record,
and a `.gitignore` check either all land, verified by an end-to-end
self-check against the live proxy (no upstream call, nothing billed), or
enable undoes what it wrote, entry by entry, through the writer that owns
each file.

## Forwarding is sacred

The proxy is a transparent reverse proxy first. Recording runs inside one
guarded region: any failure there — disk full, malformed stream, internal
error — is counted and dropped, and the forwarded bytes are unaffected.
Streaming responses pass through unbuffered; capture reads a tee, so what
the client and upstream see does not depend on whether recording succeeds
or is even enabled.

The port is fixed at 41100 and loopback-only, and there is no fallback
port: every injected settings file names this address, so a proxy that
cannot bind either finds a healthy sibling already serving (the normal
concurrent-start outcome) or fails loudly. A foreign process on the port is
reported, never fought — enable refuses to inject, and session hooks warn.

## Nothing runs permanently

There is no daemon. Session hooks injected by enable run
`trajector hook ensure-proxy` at session start and prompt submit,
`trajector hook session-end` at session end,
`trajector hook git-snapshot` after a shell tool use, and
`trajector hook progress` when the model or a subagent stops or a
batch of tools finishes; any CLI touchpoint does the same as the
first. If a healthy proxy is listening, that is a no-op; only a proxy
announcing a strictly older release is asked to drain in-flight requests and hand the port
over — an equal or newer proxy is reused, and so is one whose version
cannot be ordered against this build's (a dev build, for instance), so
coexisting builds never drain each other. The hand-over is bounded: an
upload the old proxy has running stops at its next batch; the whole exit,
the wait for a running upload included, gets about 15 seconds; and
whatever is left waits in the spool for the new proxy under the batch id
already pinned. Nothing listening starts a
supervisor that restarts a crashed proxy with backoff. Idle for 30
minutes — no traffic forwarded and no session file gaining lines — the
proxy exits on its own; while a session's process is still running the
wait is two hours, never unbounded.

The session hooks also observe the project's git repository at the
moments a commit can have appeared — a session opening or closing, and a
shell command that made one. Each observation is one record of what
`git` printed: the commit checked out, its first parent, the branch, and
the paths that changed between two commits. No file content is read, and
nothing is written to the repository. Which commit was last observed is
local state like a reading cursor and is never uploaded.

Each session hook also registers the session's own files, once Claude
Code has written the main one, and has them read. They are its main file
and the files of its subagents, which Claude Code keeps under
`subagents/` in the session's directory, and under
`subagents/workflows/<run>/` for the agents of a workflow run.
The hook names the session's main file to the resident proxy, over its
loopback admin endpoint, and the proxy reads the files of that
session, its main file and its agent files, and appends what each
gained since last time to the spool. With no proxy up,
the hook starts a one-shot process that does the same for the project
and brings the proxy up on its way out. Claude Code is the listener;
nothing here watches a file — the proxy only looks, every five minutes,
at the files of sessions that are running (a live process, or a hook
within the last day), for a hook that was disabled, a proxy that started
late, or a session killed before its last hook. A cold file is not
looked at until a hook names it again, with two exceptions. A proxy
that starts reads the agent files of workflow runs that still hold
unread lines: a version released before those files were known never
read them, and a session may have ended while such a version was the
one running. And a reading of a project that stopped because the spool
had no room marks the project, and the proxy then reads every file of
that project, cold or not, at each of its five-minute looks, until one
such reading goes to its end; the files it had not reached may belong
to sessions that ended, or went quiet for a day, in the meantime. Each
read starts from where the last left off, and
notes where the segment it read ends before it stores the segment. A
run that is killed, or fails, before it advances the cursor is followed
by one that reads that same segment again, to the noted end and no
further, so the spool absorbs the repeat by record id; what the file
gained in the meantime goes into the next segment. Consent covers
the project root and every directory below it, so a session that
moves from one of them to another is read as before; a directory
reached through a link that leads out of the root is not covered. A
file whose session moves to a directory consent does not cover stays
registered: what the session writes while it is outside is passed over
and never stored, in its main file and in its agent files alike, and a
rewrite of the file does not change that. Reading resumes after the
session comes back. A file read from its start for the first time may
hold a move, into the project or out of it, that does not say where the
session came from; the lines before the first move are kept only when
they state the directory they were written in and every such directory
is covered. Enabling the project again does not read the file
from its start, so its lines are never stored and sent a second time.
When this device stops following a session file, it keeps how far it
read the file and the message ids it consumed, without the file's
path, so that it goes on from there when the file is followed again.
When another project follows the file, as after the session moved
there, it keeps the segment index and the message ids, and starts at
the end of the file as it is then, after its last complete line.
What it keeps is removed at the next upgrade or `trajector doctor`
once it is 30 days old.

The registry of the files being read is kept per project, in a project
file and a directory beside it. Each file read has an entry of its
own, which holds how far the file has been read; each session has a
small file that says when it was last named: by a hook, by the proxy
process when the session's file grew, or by `trajector enable` for a
file with lines left to read. A read holds
the lock of the one entry it reads and writes that entry and no other,
twice for a segment it stores: where the segment ends, then the cursor
past it. A read that finds nothing new writes nothing. A hook adds the
entries that are missing and refreshes the session's file. For a file
whose path changed, it waits at most two seconds for a read that
holds the entry of the old path; when it cannot take that entry, it
makes no entry, and the next hook does. The project file is rewritten
rarely, under a lock of its own, which a read takes only when it
removes its entry.

The layout has a number, kept in the project file. A version that
meets a number it does not know stops reading that project's session
files and changes nothing in the registry, with one exception:
`trajector disable` removes the project's registry whatever its
layout, and `trajector doctor` and the finish of an upgrade remove the
registry that a disable stopped early left in place. The project file names the lowest version that reads it. Releases before 0.8.0 kept one file per
project, and they stop in this way when they meet the layout above,
for example after a downgrade. A version that meets the earlier layout
migrates the project before it reads it, once, and the cursors carry
over, so no line is read a second time. Every process migrates but
two. A session hook that meets a project not yet migrated starts a
one-shot process, which does, and returns. The session file the hook
was told about is not lost meanwhile: the hook leaves a small file that
names it in the project directory, and the migration registers it. An
entry the earlier layout kept for the same file stays as it is, so the
file is not read from its start again. The finish of an upgrade
starts that process too: the version that installed this one stops the
finish after thirty seconds, and a migration writes every entry,
however long that takes. A migration that is interrupted is finished
by the next process that needs the project. An entry can also name
what a version must know to read it; a version that does not know it
leaves that one entry alone, with the agent files of its session, and
reads the rest. A file is gone for good when it is not there and the
directory that held its session still is. An entry whose file is gone
for good, in a session that is not running, is not carried over by a
migration, and such entries are removed when an upgrade finishes and
when `trajector doctor` runs; a read that finds its own file gone for
good removes the entry at once. None of these removes an entry whose
file is still there, or one whose directory is out of reach with it,
as on a volume that is not mounted: what the device keeps of an entry
it removed lasts 30 days, and registering the file after that would
read it from its start. An entry whose file is still there leaves with
the registry of its project when the project is disabled. It also
leaves when a project enabled below its own has an entry for the same
file: the finish of an upgrade and `trajector doctor` remove the entry
of the project above, and the one that stays goes on from whichever of
the two has read further.

## Upgrading itself

`selfupdate` is the one module that moves an installation to a newer
published release, and the release index is the only thing that names
which. `trajector upgrade` runs it when the user asks; the background
check runs it on its own.

- **Background check.** `trajector hook ensure-proxy` starts it after
  the proxy is settled, and only when four gates pass: the user config
  leaves `auto_upgrade` on (a file that cannot be read turns it off),
  the release pipeline built this binary (a build from source never
  checks), the agreement the device accepted tells the user about the
  check, and one is due — 24 hours since the last, or one hour while
  the service refuses this version as too old. A gate that fails
  starts nothing. Due-ness compares the clock with the time the last
  check recorded; nothing waits in a process. The hook starts
  `trajector hook upgrade-check`, which starts `trajector hook
  upgrade-check --detached` and exits at once: a hook's timeout stops
  the hook's own children, and a grandchild whose parent is gone
  outlives it. Neither process holds the hook's streams.
- **One at a time.** An upgrade lock in the state directory covers
  every run, manual or background; a background check that finds it
  held exits, a manual upgrade waits two seconds and says so. Under the
  lock the check judges again whether it is due, then comes to one of
  four results: newest; managed (a package manager owns the binary,
  which is never replaced; the user is told once per release to run
  the manager's command); upgraded; or failed (silent, recorded,
  retried in the next window). A release found not to start on this
  machine is not tried in the background until a newer one is
  published; `trajector upgrade` tries it again.
- **The install transaction.** Fetch the archive and the checksum file,
  verify, stage the binary beside the installed one, and run it once
  as `version` — it must name the release. Then swap it in, keeping
  the previous binary beside it, and have the new build accept the
  install by serving a proxy in a directory and on a port of its own
  (`trajector hook upgrade-verify`). If it does not, the previous
  binary goes back and the release is recorded as unusable here. If it
  does, the install is committed and the new build runs `trajector
  hook upgrade-finish`. Finish adds the session hooks of the new
  release that an enabled project's injection lacks to that project's
  `.claude/settings.local.json`, in the shape the injection already
  has, for each enabled project whose directory is still there. It
  grants nothing: a settings file with no injection of trajector's is
  left as it is, and finish writes only the hooks, never `env`, the
  base URL, a requested setting or `.gitignore`. It then leaves the
  user's next command its lines, and it never takes over the proxy:
  the next session's `ensure-proxy` does that, as for any older proxy.
  An interrupted transaction is undone by the next run that takes the
  lock. The build being installed is the one that accepts it, so these
  three `hook upgrade-*` command lines are a contract between builds
  and never change.
- **The state file** (`upgrade.json` in the state directory), written
  only under the lock: when the background check last ran and its
  result, the error of the last failure on one line with no URL query,
  the version installed, the releases that do not start here and why,
  the release a managed installation was last told about, and a
  committed version whose finish has not succeeded — the new build runs
  it again on its next check, and after a second failure in a row stops
  and points the user at `trajector doctor --all`. `status` and
  `doctor` render it as one line about automatic upgrades.

## Capture

Only `POST /v1/messages` with a 2xx response is eligible. SSE responses are
reassembled client-side into the equivalent non-streaming JSON object,
preserving thinking signatures verbatim. A stream that cannot be reassembled
— unknown event types, malformed frames, truncation — degrades to the raw
stream text with a `garbled` mark; an interrupted response is kept as far as
it got. Records are never repaired or rewritten: model, signatures, and
usage are observed truth.

Each record is wrapped in a versioned envelope (schema_version 3) carrying
the request id, timestamps, project hash, upstream origin
(official/third-party), and format hints, then written atomically into a
day-partitioned spool with owner-only permissions, a sidecar index, and a
bounded quota. A full spool stops recording — loudly, via status and doctor —
and never evicts. A call that arrives while it is full is not recorded.
The proxy counts every capture it gives up on, by reason — a full spool is
one of them — in `dropped-captures.json` in the state directory, which
outlives the proxy process; status and doctor show the full-spool count,
and the doctor bundle carries all of it. Where the device's own proxy is
uploading with nothing holding it back, status and doctor say that
captures arrive faster than uploads leave instead of naming
`trajector upload --force`.

## Redaction, batching, upload

The uploader lives inside the resident process, which a session hook
brings up under either injection shape — the one that routes the
project's traffic through the proxy and the one that routes none. Where
it routes none it forwards nothing; it is then only the one process that
flushes what the readers stored. A flush runs on thresholds (10 MiB or
24 hours, adjustable by the service handshake), and once more when the
process stops, for whatever the spool holds. Each flush redacts the
records (secret masking that preserves JSON structure, ordering,
tool-call pairing, and signatures), packs them with same-session records
adjacent for compression, zstd-compresses the batch, and uploads it with
a client-generated idempotency key. A batch takes the calls of the
session with the oldest one waiting, oldest first, then of the next such
session, until what it uploads reaches the size threshold. That size is
taken after redaction and the rewrite below, because a call that repeats
the images of its session is stored many times larger than it uploads.
A batch also ends at 30 MiB counted as if it had to carry each of its
images once itself: sent again under another sign-in, it can no longer
refer to what earlier batches carried, and it must still fit one
request. A record that would take a batch past 96 MiB, counted the same
way, waits for the next batch, unless it is the first. Each call is
read, rewritten and let go before the next is read.

Image and document content is not text, so redaction cannot look into
it. Before redaction, one pass that every kind of record goes through
rewrites only the `source` of such a block, and the content that a
Read result keeps on a session line. When the user turns their upload
off in `config.json`, every copy becomes a placeholder that states a
digest, the media type, the size and, for a PNG, JPEG or GIF image, the
width and height — except the images that older versions of Claude Code
keep from a notebook's cell outputs, which the pass does not rewrite.
Otherwise, when the
service has said in its last acknowledgement that it restores them, a
copy that the service already holds becomes a reference to it; the
record of which copies the service holds grows only on an
acknowledgement, so a lost record costs a copy sent again, never a
reference that cannot be resolved. A reference is only to a copy of
the same session as the service groups records, or of a part of that
session: a rawcall refers within its session identity, project and
UTC date, and a rawcall that states no session identity refers to
nothing. Within one batch a copy may refer to an earlier one whichever
account takes it, because the service takes a batch whole. The record is
only read for the service address and the device token it was written
under, and signing out, pairing again, a request to delete uploaded
data, and a new epoch that the service states after it deleted data on
its own side make it useless. An acknowledgement that withholds its word
on references is not taken to hold what its batch carried. Each of them
costs copies sent again and never a reference to content the service no
longer holds.

The key rules are strict because they guard against double counting and
data loss:

- The batch id is persisted before the first network attempt and reused
  until acknowledged, so a retry is recognizable as a retry and can never
  be ingested as new data.
- Only a 2xx that **echoes the batch id** deletes local records. Anything
  else keeps them: auth failures retry, server errors and network errors
  retry under the same id after a growing pause (one minute after the
  first failure, doubling to fifteen), a timed-out upload retries under
  the same id with a longer time budget after the same growing pause
  (the budget scales with the batch's size, so a slow link
  gets more time instead of the same failure), a version gate
  (426) pauses automatic uploads until upgrade, a data-authorization
  gate (451) pauses them until the account's authorization is complete
  and sets nothing aside, rate limiting honors Retry-After (capped at
  one hour). Any other 4xx quarantines the batch locally. A batch that
  comes to more than 96 MiB before compression is quarantined without
  being sent: a retry can grow to that when it has to carry its images
  itself, because between the attempts the service address changed, the
  stored handshake was lost, or image upload was turned on, and a
  single record can be that large. Both are visible in status and
  doctor, can be put back with
  `trajector doctor requeue`, and are deleted only when the user says so:
  `trajector doctor discard` or consent withdrawal.

## Self-healing and observability

The three surfaces render one diagnosis of the device, resolved in a
single pass; they differ only in what they do with it.

- `trajector status` is the read-only dashboard: pairing, project consent,
  proxy health, capture counters, spool watermark, uploads, quarantine, and
  service notices. A service notice is the service's own standing words,
  shown on stdout until the service withdraws it. It is not the
  one-time line a build leaves for the user's next command (package
  `notice`: an upgrade done in the background, a release that does not
  start here), which every user command prints on stderr and clears.
- `trajector doctor` diagnoses and repairs what is safely trajector's own:
  injected settings, session hooks, the discovery hint, a moved upstream.
  Consent disagreements and foreign port holders are reported with the
  command that resolves them, never guessed at.
- A quarantined batch has exactly two exits, both the user's to choose:
  `trajector doctor requeue <batch-id>|--all` puts its records back in
  the spool for another upload, and `trajector doctor discard
  <batch-id>|--all` deletes them from the machine for good after
  confirming (`--yes` answers ahead of time). Discard is the way out for
  records set aside because they no longer read back as rawcalls: those
  cannot re-enter the spool, so requeue refuses them.
- `trajector doctor bundle` archives the diagnosis as it stands — it
  repairs nothing, so a report always describes the state that was
  diagnosed. The archive is the only diagnostic artifact, generated and
  sent by the user.
- The proxy serves `/trajector/healthz` (identity, uptime, counters) and a
  per-token selfcheck used by enable.

## Platform

One codebase serves macOS, Linux (including WSL2, no systemd required), and
Windows. Platform differences converge in two leaf packages: user-directory
layout and the token store (OS keyring with an owner-only file fallback for
headless machines). Claude Code and trajector must run on the same side of a
WSL boundary; doctor points this out.

## Invariants worth naming

- Recording failures never interrupt forwarding.
- Observed truth is never rewritten.
- Credential headers are never written to disk.
- Every record passes redaction before it leaves the machine; redaction
  masks text, and what it cannot read is stated in [PRIVACY.md](PRIVACY.md).
- An injected base URL implies an active token and every session
  hook; enable either reaches that state or undoes what it wrote. Files
  shared with other writers — the routing table, the consent file, the
  project's .gitignore — are undone entry by entry through their own
  writers, so a rollback never hands a concurrent writer's work back to
  the past.
  An injection can also carry no base URL: the hooks still stand,
  marked `--no-proxy`, and the project's traffic is not routed through
  the proxy.
- Acknowledgement is the only deletion trigger; a batch id is never reused
  for different content after an ack.
- The proxy binds loopback only and forwards only to configured upstreams.
- At any moment one host runs exactly one flusher; binding port 41100 is
  the mutual exclusion, and any process that wants to flush must hold it
  first. A host is one operating-system environment, not one piece of
  hardware: WSL2 and Windows are two.
