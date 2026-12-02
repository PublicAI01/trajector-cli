package lifecycle

import (
	"errors"
	"fmt"

	"github.com/PublicAI01/trajector-cli/internal/capture"
	"github.com/PublicAI01/trajector-cli/internal/claudesettings"
	"github.com/PublicAI01/trajector-cli/internal/consent"
	"github.com/PublicAI01/trajector-cli/internal/report"
	"github.com/PublicAI01/trajector-cli/internal/upload"
)

// withdrawal is what one disable did: the project identity a purge
// request is scoped by, whether a grant actually stood, and how much
// local unuploaded data left with it.
type withdrawal struct {
	hash       string
	wasEnabled bool
	spooled    int
	rejected   int
}

// disableProject withdraws the consent of a project: injection removed,
// token revoked, its session files withdrawn from reading, consent
// recorded as denied, and the project's unuploaded records deleted.
// The project is the one whose root is nearest at or above projectDir
// among the roots this device ever enabled, standing or disabled: a
// disable cut short is completed where it was run, and never reaches
// the project above it. It is named when projectDir is below its root,
// and an enabled project above it is named as well: that one records
// the directory from now on. With no root at all, projectDir is the
// project, which is not enabled.
// Steps run in the order that fails safe: a partial disable can only
// under-collect, never keep routing traffic while looking disabled, and
// rerunning completes the remainder. The session files themselves are
// Claude Code's and the user's: withdrawing drops what this tool keeps
// about them and touches none of them.
func (m *Machine) disableProject(projectDir string, streams IO) (withdrawal, error) {
	root := projectDir
	if g, ok, err := m.routes.NearestEver(projectDir); err == nil && ok {
		root = g.RootPath
	}
	st, err := m.projectAt(root)
	if err != nil {
		return withdrawal{}, err
	}
	w := withdrawal{hash: st.Hash, wasEnabled: st.Enabled}

	// A project that looks untouched here may still be mid-withdrawal:
	// the steps below stop traffic before they delete records, so a
	// disable interrupted in between — Ctrl-C, an unremovable file, a
	// lock that timed out — leaves exactly this state with the project's
	// rawcalls still spooled. The uploader holds back only what the
	// consent store calls withdrawn, and an interrupted disable may not
	// have written that yet, so the next flush could ship data already
	// withdrawn, and until 2026-08-14 this returned early past the
	// purge, which made rerunning a no-op. Only the consent-changing
	// steps are skipped now; the purge runs either way and stays silent
	// when there is nothing to delete.
	if named, ok := partOfProject(projectDir, st); ok {
		fmt.Fprintln(streams.Out, named)
	}
	if !st.Injected && !st.Enabled {
		// A recorded setting write can outlive the rest of a withdrawal the
		// same way spooled rawcalls can — an earlier disable that failed to
		// restore kept the record — so the rerun reaches for it here too.
		undone, failures := m.restoreRecordedSettings(st.Root, st.Hash, claudesettings.RequestedSettings)
		reportRestoredSettings(streams, "", undone, failures)
		if err := m.unregisterSessionFiles(st.Hash); err != nil {
			return w, err
		}
		if err := m.purgeProjectRecords(st.Hash, &w); err != nil {
			return w, fmt.Errorf("deleting local unuploaded data: %w", err)
		}
		if w.spooled+w.rejected == 0 && len(undone)+len(failures) == 0 {
			fmt.Fprintln(streams.Out, "This project is not enabled; nothing to do.")
		} else {
			reportPurge(streams, w)
			fmt.Fprintln(streams.Out, "This project no longer contributes data.")
		}
		m.nameOuterProject(st, streams)
		return w, nil
	}

	settingsPath := st.SettingsPath()
	restored, unrestored, err := m.removeInjection(st.Root)
	if err != nil {
		return w, err
	}
	fmt.Fprintf(streams.Out, "Removed injection from %s\n", settingsPath)
	if restored != "" {
		fmt.Fprintf(streams.Out, "Restored your own base URL in %s: %s\n", settingsPath, restored)
	}
	if unrestored != "" {
		fmt.Fprintf(streams.Err, "trajector: WARNING: %s\n", unrestoredBaseURLWarning(settingsPath, unrestored))
	}
	undoneSettings, settingFailures := m.restoreRecordedSettings(st.Root, st.Hash, claudesettings.RequestedSettings)
	reportRestoredSettings(streams, "", undoneSettings, settingFailures)

	now := m.now()
	if err := m.routes.Revoke(st.Root, now); err != nil {
		return w, fmt.Errorf("revoking the project token: %w", err)
	}
	fmt.Fprintln(streams.Out, "Project token revoked; recording for this project is off.")
	if err := m.unregisterSessionFiles(st.Hash); err != nil {
		return w, err
	}

	if err := m.consent.SetProjectState(st.Hash, st.Root, consent.StateDenied, now); err != nil {
		return w, fmt.Errorf("recording withdrawal: %w", err)
	}

	if err := m.purgeProjectRecords(st.Hash, &w); err != nil {
		return w, fmt.Errorf("deleting local unuploaded data: %w", err)
	}
	reportPurge(streams, w)
	fmt.Fprintln(streams.Out, "This project no longer contributes data.")
	m.nameOuterProject(st, streams)
	return w, nil
}

// nameOuterProject says which enabled project records the directories
// of st once st no longer does, when one does.
func (m *Machine) nameOuterProject(st report.ProjectStatus, streams IO) {
	outer, ok, err := m.routes.Nearest(st.Root)
	if err != nil || !ok {
		return
	}
	fmt.Fprintf(streams.Out, "This directory is still part of the enabled project at %s, which records the sessions here. To disable that project as well, run `trajector disable` in %s.\n", outer.RootPath, outer.RootPath)
}

// removeInjection takes trajector's injection out of a project's
// settings and puts back the base URL of the user's own that enable
// overwrote, reporting what it restored (empty when nothing was
// displaced). Every surface that removes an injection goes through
// here: disable, uninstall, and doctor's stale-injection repair.
//
// Injection writes ANTHROPIC_BASE_URL into the project-local settings
// file, which is also the first link of the configuration chain, so a
// relay kept there was replaced on the way in — and removal, which
// deletes exactly what trajector wrote, took the last copy of it. The
// user's next session then went to the official endpoint carrying relay
// credentials, silently. 2026-08-14.
//
// That restore lived in disable alone until 2026-08-21, so uninstall and
// doctor destroyed the same value the same way; a guarantee only one of
// three removers honours is not a guarantee. Remove and restore are one
// operation here for that reason.
//
// The grant holds what the chain said while the user was watching, so it
// is the copy to restore, and only when the chain now names nothing at
// all: a value still visible elsewhere was never displaced. A removal
// run inside a Claude Code session reads as masked rather than as
// nothing and is left alone, as the session hook leaves a masked
// upstream alone.
//
// A restore additionally needs evidence that this file is where the
// displacement happened, and the only evidence there is is that an
// injection of ours stood in it a moment ago. Inferring it from "the
// grant names a relay and the chain is quiet now" instead was wrong in
// both directions once uninstall and doctor started coming through here
// on 2026-08-21: uninstall walks every root the routing table ever held,
// including long-disabled ones and ones whose directory is gone, so a
// quiet chain — a relay the user exports from a shell this terminal does
// not have, say — made it write a settings file into a project that had
// none, creating .claude/ (and, through MkdirAll, a deleted project tree)
// in a command whose whole job is to take our files out. 2026-08-22.
// The second result, unrestored, is the value removal could not put
// back because the chain read as masked. Refusing to guess there is
// right — see below — but until 2026-08-25 the refusal was silent, which
// made masked reach exactly the outcome the restore exists to prevent: a
// relay kept in the project-local settings file went with the injection
// and was never mentioned, so the user's next session carried their
// relay's credentials to the official endpoint. Masked is no corner
// either — it is what any of these commands look like run from inside a
// Claude Code session, which exported our own injected value to every
// process it spawns. Every remover reports this value.
func (m *Machine) removeInjection(root string) (restored, unrestored string, err error) {
	settingsPath := claudesettings.ProjectLocalPath(root)
	injected, wasInjected := claudesettings.InjectedBaseURL(settingsPath)
	if err := claudesettings.RemoveProject(settingsPath); err != nil {
		return "", "", fmt.Errorf("removing injection from %s: %w", settingsPath, err)
	}
	if !wasInjected {
		// Nothing of ours stood in this file, so nothing of the user's was
		// displaced out of it and there is nothing to put back.
		return "", "", nil
	}
	// The removed injection named a token, and that token names the one
	// grant whose upstream this injection actually routed at.
	injectedToken, _ := claudesettings.TokenFromBaseURL(injected)
	upstream := m.recordedUpstream(root, injectedToken)
	if upstream == "" || upstream == capture.Anthropic.OfficialUpstream {
		return "", "", nil
	}
	switch _, _, res := claudesettings.ExternalBaseURL(root, m.claude(), m.deps.Getenv); res {
	case claudesettings.BaseURLNone:
	case claudesettings.BaseURLMasked:
		// Our own value stands in the shell, hiding whatever the user's
		// exports. Writing the grant's upstream into the file would pin a
		// value they may keep — and change — in that shell, so the restore
		// cannot be made here. It is handed back instead: the grant is the
		// last surviving copy, and saying so is the difference between
		// losing a setting and knowing which one to put back.
		return "", upstream, nil
	default:
		// A value still visible elsewhere was never displaced.
		return "", "", nil
	}
	if err := claudesettings.SetBaseURL(settingsPath, upstream); err != nil {
		return "", "", fmt.Errorf("restoring your own base URL in %s: %w", settingsPath, err)
	}
	return upstream, "", nil
}

// unrestoredBaseURLWarning is the one sentence every surface prints when
// removal could not put back the base URL its injection displaced, so
// disable, uninstall, and doctor cannot describe the same loss
// differently.
func unrestoredBaseURLWarning(settingsPath, upstream string) string {
	return fmt.Sprintf("removed the injection from %s but could not put back a base URL of your own: "+
		"trajector's own value stands in ANTHROPIC_BASE_URL here and hides whatever your shell sets, "+
		"so this cannot tell whether it displaced one. This project was enabled with %s — "+
		"if that setting was yours, put it back, or rerun this command from a terminal outside a Claude Code session.",
		settingsPath, upstream)
}

// recordedUpstream reports what the removed injection's grant says its
// traffic went to. A table that cannot be read yields nothing, so no
// restore is attempted on a guess.
//
// injectedToken is the token the removed injection carried, and it is
// the authoritative answer: it names the single grant that injection
// routed at. Asking by root path alone was the same answer only while a
// root could hold one entry at a time. Since Grant retires rather than
// deletes (see routing.Store.Grant), a root that has been enabled more
// than once holds several, All reads a map, and "the revoked one" would
// mean whichever entry the iteration happened to reach last — a
// coin-flip choosing which base URL gets written back into the user's
// own settings file. 2026-09-18.
//
// The root-path search stays as the fallback for a token no entry
// claims: a hand-edited table, or an injection older than a rollback.
// Revoked entries count there, and only as a fallback, because
// uninstall and doctor remove injections whose grant was revoked long
// ago and that entry is by then the only surviving record of the
// displaced value.
func (m *Machine) recordedUpstream(root, injectedToken string) string {
	grants, err := m.routes.All()
	if err != nil {
		return ""
	}
	active, revoked := "", ""
	for _, g := range grants {
		if injectedToken != "" && g.Token == injectedToken {
			return g.Upstream
		}
		if g.RootPath != root {
			continue
		}
		if g.Revoked {
			revoked = g.Upstream
		} else {
			active = g.Upstream
		}
	}
	if active != "" {
		return active
	}
	return revoked
}

// unregisterSessionFiles drops which files of the project are read, and
// the commit its repository was last observed at. Nothing of the
// project's is read or observed again. How far each file was read is
// kept on this device without its path, so a file read again once the
// project is enabled again is not sent a second time. The files stay
// where Claude Code wrote them.
func (m *Machine) unregisterSessionFiles(projectIDHash string) error {
	if err := m.heads.Forget(projectIDHash); err != nil {
		return fmt.Errorf("forgetting this project's last observed commit: %w", err)
	}
	if err := m.registry.Unregister(projectIDHash); err != nil {
		return fmt.Errorf("withdrawing this project's session files from reading: %w", err)
	}
	return nil
}

// purgeProjectRecords deletes one project's unuploaded records from both
// places they can sit, recording how many left from each. Rejected
// batches are still local unuploaded data, so withdrawal must reach them
// too — and both are attempted even when the first fails, so one
// unremovable file cannot leave the other store untouched.
func (m *Machine) purgeProjectRecords(projectIDHash string, w *withdrawal) error {
	sp, err := m.spool()
	if err != nil {
		return err
	}
	var errs []error
	if w.spooled, err = sp.DeleteProject(projectIDHash); err != nil {
		errs = append(errs, err)
	}
	if w.rejected, err = upload.PurgeRejected(m.deps.Layout.RejectedDir(), projectIDHash); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func reportPurge(streams IO, w withdrawal) {
	if deleted := w.spooled + w.rejected; deleted > 0 {
		fmt.Fprintf(streams.Out, "Deleted %d unuploaded record(s) for this project (%d from the spool, %d from rejected batches).\n",
			deleted, w.spooled, w.rejected)
	}
}
