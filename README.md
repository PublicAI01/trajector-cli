# Trajector CLI

Trajector is an open-source command-line tool that turns your own Claude Code
coding sessions into compensated data contributions.

With your explicit per-project consent, it routes that project's Claude Code
API traffic through a local proxy (`127.0.0.1` only), records the raw
request/response data, masks secrets on your machine, and uploads the result.
Contributed data is sold to third-party buyers and contributors are
compensated — that fact is public by design; what stays confidential is buyer
identity and commercial terms, not the sale itself.

**Status: beta.** Functional end to end; interfaces and the data agreement
may still change before 1.0.

## How it works

`trajector enable` writes project-local Claude Code settings that route the
project's API traffic through a local reverse proxy bound to
`127.0.0.1:41100`. The proxy forwards requests verbatim to the configured
upstream and records them as a best-effort sidecar: any failure on the
recording side — disk full, malformed stream, internal error — never
interrupts forwarding, and streaming responses pass through unbuffered.

A per-project token is the consent boundary. Requests without a valid token
are forwarded but never recorded, so projects you have not enabled are
structurally incapable of being captured. Recorded calls wait in a local
spool with a bounded disk quota, secrets are masked on your machine, and
only redacted batches are uploaded. The proxy starts on demand, exits when
idle, and never runs as a permanent daemon.

Not every call is witnessed by the proxy. A call is witnessed when the proxy
handled its request and its response on your machine, so the sessions a
project had before you enabled it, and any session that runs while the proxy
does not — a project enabled with `--no-proxy` records from its session
files alone — are not witnessed. Calls the proxy did not witness are
rewarded at a lower rate than witnessed ones; the tokens are counted in full
either way, and only the amount is reduced. The current rates are published
at
[docs.publicai.io](https://docs.publicai.io/publicai-documentation/publicai-trajector-cli/rewards)
rather than fixed by the client, and `trajector enable` says the same thing,
with the same link, before anything of yours is recorded.

Design commitments:

- Forwarding is sacred: capture failures never break your Claude Code session.
- Recording is unobservable: what the proxy sends upstream does not depend on
  whether the exchange is being recorded.
- Only projects you explicitly enable are captured; everything else connects
  straight to the upstream.
- Credential headers are never written to disk.
- **Redaction is best-effort.** We mask secrets and personal data on your
  machine before upload, and again on our servers before delivery to buyers.
  Both passes can miss some, and what they miss may be in the data we sell.
  Do not enable trajector in projects with secrets you cannot expose.
- Redaction cannot see what an image or a PDF shows, so images and documents
  are uploaded unless you turn their upload off (see
  [PRIVACY.md](PRIVACY.md)).
- Consent is revocable at any time (`disable`, `logout`, `uninstall`).
- The client is fully open source, so everything it does on your machine can
  be audited in this repository.

The full behavior description lives in [PRIVACY.md](PRIVACY.md) (what data,
when, what processing, where it goes) and [ARCHITECTURE.md](ARCHITECTURE.md)
(how the pieces fit); vulnerabilities go through [SECURITY.md](SECURITY.md).

## Installation

On macOS and Linux:

```sh
curl -fsSL https://raw.githubusercontent.com/PublicAI01/trajector-cli/main/install.sh | sh
```

The script picks the archive for your platform, verifies it against the
release's checksum file — refusing to install anything that does not match —
and puts `trajector` in `~/.local/bin`. Set `TRAJECTOR_INSTALL_DIR` to
install elsewhere, or `TRAJECTOR_VERSION` to a release's tag (as listed on the
[releases page](https://github.com/PublicAI01/trajector-cli/releases)) to
install that release instead of the newest. The service accepts uploads only
from recent releases, so a pinned version falls out of use over time.

**On macOS, install with the command above rather than downloading the
archive in a browser.** Releases are not yet code-signed, and macOS marks
anything a browser downloaded; unpacking such an archive in Finder passes
that mark to the binary, and Gatekeeper then refuses to run it. A download
made by `curl` carries no mark.

**Windows has no published build.** The client compiles and is tested for
it, but the end-to-end pass against the service has only been run on macOS
and Linux, and an archive on the releases page would read as a platform we
support. On Windows, run trajector under
[WSL](https://learn.microsoft.com/windows/wsl/install): install a Linux
distribution and use the command above inside it. The v0.1.0 Windows
archives are still on the releases page — they are what they were, a
release behind and untested. Scoop is not available.

On macOS, Homebrew works too:

```sh
brew install publicai01/tap/trajector
```

A Homebrew install is updated by `brew upgrade trajector`; `trajector
upgrade` says so rather than replacing a binary Homebrew manages.

Then pair the device and enable a project:

```sh
trajector login
cd your-project && trajector enable
```

A project is the directory you enable and every directory below it, such
as a worktree that Claude Code makes there. A session belongs to the
project it was started in, until Claude Code moves it into a worktree of
another enabled project. `trajector status` and `trajector doctor` act
on the project of the directory you run them in, and name that project
when you run them below its root. `trajector disable` acts on the
nearest project root at or above the directory you run it in, also one
you disabled before, and names it. If you enable a directory inside
another enabled project, it becomes a project of its own: sessions
started there from then on belong to it, and not to the outer project.

### Updating

```sh
trajector upgrade
```

`upgrade` moves to the newest published release, verifying its checksum
before replacing anything: a download that fails verification leaves the
binary you have exactly as it was. Releases before 1.0.0 are published as
pre-releases and `upgrade` moves to them, which is what a beta wants. An
installation a package manager owns is handed back to that manager rather
than overwritten.

trajector also checks for a newer release on its own. What that check
sends, and how to turn it off, is in
[PRIVACY.md](PRIVACY.md#what-leaves-your-machine) under "What leaves your
machine".

### Assessing a repository

```sh
trajector repo assess [<path>] [--json]
trajector repo assess [<path>] --submit --preview=<file>
```

`repo assess` prints counts read from one git repository's history and file
paths: commits, authors, commits that change tests and implementation
together, languages, CI, manifests and lockfiles. It needs no enabled
project and sends nothing. `--submit` sends that repository's readout,
each commit's message and changed paths (masked on your machine; message
lines that name a person are left out), and your
answers to four questions to the trajector service, after it writes all of
it to the preview file, shows its own terms, and asks you to confirm. The
answers can also be given as flags (`--ownership=`, `--ever-public=`,
`--in-production=`, `--ai-share=`), and `--yes` skips the confirmation once
you have agreed to the terms. What it reads and sends is listed field by
field in [PRIVACY.md](PRIVACY.md#repository-assessment).

## Releases and verification

Every release is built by GitHub Actions from this repository and ships with
a checksum file and a build provenance attestation, so you can verify a
downloaded binary was produced from this source before running it:

```sh
shasum -a 256 -c --ignore-missing trajector_checksums.txt
gh attestation verify trajector_* --repo PublicAI01/trajector-cli
```

To uninstall, run `trajector uninstall` **before** deleting the binary:
deleting the binary alone leaves the settings injections behind.

## Layout

| Package | Responsibility |
|---|---|
| `internal/apiproxy` | The local proxy: forwards traffic, and records eligible calls inside one guarded region |
| `internal/proxylife` | The proxy as seen from outside its process: start, probe, flush, stop |
| `internal/lifecycle` | Device and project consent, and the composition root a command is assembled from: pairing, enable, disable, uninstall, session hooks, and the diagnosis every surface reads |
| `internal/proxyserve` | What a serving proxy process is assembled from: the spool, the routing table, and its resident uploader |
| `internal/report` | The device's state as one value, and the three ways it is shown: status, doctor, and the diagnostic bundle |
| `internal/routing` | Which token routes where, the shape a project records in, and whether recording may happen at all |
| `internal/consent` | The durable record of what the user agreed to |
| `internal/capture` | Which calls are eligible, and reassembly of streamed responses |
| `internal/envelope` | What a stored record is: written, classified, and read back |
| `internal/spool` | The bounded on-disk store between capture and upload |
| `internal/follow` | Which session files an enabled project reads, how far each has been read, and the one-time search for the files it already had |
| `internal/sessionread` | Reading a project's session files into the spool: the one rule shared by the one-shot read a hook starts and the resident proxy's, so neither can store what the other would hold back |
| `internal/gitsnapshot` | Observing an enabled project's git repository — commits, branch, and changed paths, never file content — and the commit it was last observed at |
| `internal/sessionline` | What one line of a session file is, and the facts the format states in it |
| `internal/drift` | What the lines no longer match about the shape this build was written against |
| `internal/redact` | Masking secrets on this machine before anything is uploaded |
| `internal/mediablock` | Image and document content on its way into a batch: a repeated copy becomes a reference, and every copy a placeholder when their upload is off |
| `internal/batch` | A set of records prepared for one upload |
| `internal/upload` | Draining the spool to the service in acknowledged batches |
| `internal/claudesettings` | Reading and writing Claude Code's own settings files |
| `internal/userdirs` | Where trajector's files live on this machine |
| `internal/userconfig` | The options a user sets by hand in `config.json` |
| `internal/platform` | The client for the trajector service API |
| `internal/tokenstore` | The device pairing secret, in the OS keyring or owner-only files |
| `internal/fsatomic` | Atomic file writes, and updates serialized across processes |
| `internal/selfupdate` | Finding, verifying, and installing a newer published release over this one |
| `internal/notice` | The lines this device leaves for its user's next command, each shown once |
| `internal/semver` | The one version comparison: which release is newer, and which proxy a newer one may replace |
| `internal/repoassess` | The readout of one git repository the user names, and the submission `repo assess --submit` sends about it |
| `internal/cli` | argv, exit codes, and what the user reads |
| `internal/harness` | Test doubles and sandboxes: a fake upstream, a fake service, a real proxy in a temp directory |
| `internal/installscript` | Where `install.sh` is run end to end against a local release source |
