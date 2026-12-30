package consent

// AgreementVersion identifies the agreement text below. enable shows
// the text to a user who accepted any other version. Bumping it alone
// stops nothing: MinimumAgreementVersion says which acceptances
// recording goes on under.
const AgreementVersion = "2026-12-31"

// MinimumAgreementVersion is the oldest agreement version whose
// acceptance still covers what this build records without asking again.
// A change to what is recorded in a project already enabled, or to what
// it is used for, moves it to AgreementVersion. A change to what masking
// can miss does not: a finished upgrade tells the user of it.
const MinimumAgreementVersion = "2026-11-18"

// UpdatesSince is the AgreementVersion that first carried the section
// on updates: the one that tells the user this device asks for newer
// releases on its own, and how to stop it. An acceptance of that
// version or a later one covers the automatic upgrade check; a later
// revision that leaves the section alone does not move it, and one that
// changes the section moves it to its own day.
const UpdatesSince = "2026-10-13"

// AgreementText is shown in full before the explicit yes/no prompt.
// It states the actual client behavior and must be kept truthful to
// it. The text, AgreementVersion, and PRIVACY.md describe the same
// terms and change together; a test pins the three to each other.
const AgreementText = `Trajector Data Contribution Agreement (` + AgreementVersion + `)

This agreement describes what the trajector client does on your
machine.

1. What is collected. After you enable a project, coding data from
   that project is collected from three sources: (a) the API requests
   your coding agent sends from that project, forwarded through a
   local proxy and recorded verbatim — the full request (system
   prompt, tools, messages, thinking configuration) and the full
   response (including usage details); (b) the session files
   Claude Code writes on your machine for that project. The session
   files contain things the proxy cannot see: your tool results,
   including the contents of the files that were read and the changes
   that were written, your working directory and git branch, and the
   full conversations of subagents; and (c) the state of that
   project's git repository, read with git when a session starts,
   when it ends, and after a shell command that makes a commit. What
   is recorded there is the commit that is checked out, the commit
   before it, the branch name, and the list of paths that changed
   between two commits with the identifiers git prints beside them.
   Only paths and identifiers are recorded from git, never the
   content of any file, and trajector never writes to your
   repository.

   When you enable a project, trajector also collects, once, the
   session files that project had already written before you enabled
   it, and starts reading them right away. Enable tells you how many
   there are and how old the oldest one is. Enabling with --no-earlier
   leaves those files alone: they are never registered and never
   read. After that it does not scan backwards again unless you ask
   it to.

   Only enabled projects are collected. Traffic from other projects
   never reaches the proxy, and the paths to their session files are
   never constructed, so those files are never opened.

   Each upload also carries a block of counters about the client
   itself: how many calls the proxy recorded today, how many it did
   not record and why, how much is waiting on disk and for how long,
   how long the proxy has run, how many uploads failed since the last
   one the service acknowledged and how, this machine's operating
   system and processor family, and whether this build was made from
   source with changes not committed. They hold no content and no
   path. There is no other reporting channel: no upload, no counters.

2. What is masked before upload. Credential headers (Authorization,
   x-api-key) are never written to disk. Before upload, every record
   is masked locally for secrets such as API keys, tokens, passwords,
   and personal data. The branch name read from git passes the same
   masking. In the records that come from the session
   files, the few fields whose value is, by construction, the
   directory the session ran in are replaced with a placeholder: the
   field stays, its value goes. Tool results, however, are kept as
   observed: their text may contain file paths from your machine, and
   trajector does not rewrite it, because rewriting it would destroy
   the data itself. Every other path a record holds is uploaded the
   same way, as observed. Masking reads text only: it cannot see
   what an image or a PDF shows, so a key or a password in a
   screenshot you paste, or in a PDF a tool opens, goes up with it.
   Setting "upload_images_and_documents" to false in config.json in
   your user config directory uploads each image, and each PDF or
   other document sent as base64, as a placeholder instead: its
   digest, its type, its size and, for a PNG, JPEG or GIF image, its
   width and height. Images that older versions of Claude Code keep
   from a notebook's cell outputs are uploaded whatever this setting
   says.

   Masking is best-effort. It can miss a secret or personal data, and
   what it misses is uploaded and may be in the data that is sold. Do
   not enable trajector in projects with secrets you cannot expose.
   PRIVACY.md in the trajector repository lists the known limits:
   https://github.com/PublicAI01/trajector-cli/blob/main/PRIVACY.md

3. What the data is used for. Uploaded records are combined into
   datasets that are sold or licensed to third parties. You receive
   rewards for contributions that are delivered. What a record is
   worth depends on what it contains: a record that came from only
   one of the sources above may be rewarded less than one that came
   from more of them. It also depends on whether the local proxy
   witnessed the call the record is of. A call is witnessed when the
   proxy handled its request and its response on your machine. A
   call trajector read from the session file while the session was
   running, as it does for a project enabled without the proxy, may
   also count as witnessed; a call not witnessed — every session a
   project had before you enabled it, and every session whose file
   was read only after it ended — is rewarded at a lower rate than a
   witnessed one. The tokens are counted in full either way; only
   the amount is reduced. The rates themselves are set by trajector
   and are not fixed by this agreement.

4. Third-party relays. If this project routes traffic through a
   non-official base URL, its records are marked as third-party
   origin. Reward terms are the same regardless of origin.

5. Client settings. During enable, trajector may offer Claude Code
   settings. One of them, showThinkingSummaries, is required:
   sessions recorded without reasoning summaries are not rewarded;
   the current rule is published at
   https://docs.publicai.io/publicai-documentation/publicai-trajector-cli/reasoning-summaries.
   If you accept a setting, trajector writes it to the project's
   local Claude Code configuration, records what was there before,
   and restores it exactly when you disable the project or
   uninstall. Declining an optional setting changes nothing else.

6. Updates. At most once a day, trajector asks GitHub for the list of
   trajector releases. If the trajector service answers that this
   version is too old, it asks at most once an hour. The request
   carries the trajector version and nothing else: no token, no
   project data, and no identifier of this device. GitHub sees the
   network address the request comes from. If a newer release exists,
   trajector downloads it from GitHub, checks it against the
   published checksum, and replaces itself. If a package manager
   installed trajector, trajector does not replace itself; it tells
   you the next time you run a trajector command. To stop these
   checks, set auto_upgrade to false in config.json in your user
   config directory. The trajector upgrade command sends the same
   request when you run it.

7. Revocation. Disabling a project stops collection immediately,
   revokes its token, and deletes its local unuploaded data. You may
   additionally request deletion of uploaded data. Deletion cannot
   reach copies already delivered to third parties, which stay under
   the license you granted, or anything already published in an open
   dataset; it reaches everything else. Trajector deletes only its
   own copies: the session files Claude Code writes on your machine
   are yours, and trajector never modifies or deletes them — not on
   disable, not on uninstall.

By answering yes you accept these terms for this device.`
