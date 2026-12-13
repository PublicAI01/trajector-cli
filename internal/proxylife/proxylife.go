// Package proxylife is the capture proxy as seen from outside the
// process that serves it: starting one when traffic needs it, asking
// it about itself, telling it to flush or stop. It is the only place
// that knows how to invoke this binary as a proxy, so no caller has to
// spell the argv, the endpoints, or the takeover dance itself.
// Assembling the served proxy is the composition root's job, not this
// package's.
package proxylife

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/apiproxy"
	"github.com/PublicAI01/trajector-cli/internal/fsatomic"
	"github.com/PublicAI01/trajector-cli/internal/upload"
	"github.com/PublicAI01/trajector-cli/internal/userdirs"
)

// The proxy is reached through this binary, under one fixed argv. Every
// construction and every parse of it lives in this file.
const (
	// Command is the subcommand that hosts the proxy.
	Command = "proxy"
	// Supervise runs the watchdog that keeps a proxy child alive.
	Supervise = "run"
	// Serve runs the proxy itself.
	Serve = "serve"

	addrFlag = "--addr"
	idleFlag = "--idle-timeout"
)

// Addr is the address a production proxy listens on; apiproxy.Addr
// explains why the port is fixed.
const Addr = apiproxy.Addr

// ErrPortOccupied reports that the proxy's port is held by something
// that is not a trajector proxy. Spawning would fight the foreign
// process for the port and injected credentials would be sent to it, so
// callers must surface this loudly instead of retrying.
var ErrPortOccupied = errors.New("port occupied by a process that is not the trajector proxy")

// ErrPortSilent reports a port holder that accepts a connection and
// then answers nothing within the time one management exchange is
// given, or that accepts no connection while the port is in use. A
// proxy of ours too busy to accept looks the same for as long as it is
// busy. It is held apart from ErrPortOccupied because what was
// observed is different — a holder that said nothing at all, which a
// forwarded port and a hung process both produce — while what it
// costs the user is the same: the port is held by something this
// build may not use.
var ErrPortSilent = errors.New("the holder of the proxy port did not answer a probe")

// PortIsHeld reports that err is a verdict about a port held by
// something this build may not use: a holder that answered without
// proof, and one that answered nothing at all. The two sentinels above
// are observed differently and cost the user the same, so this is the
// one judgement every surface asks for, and no surface spells the pair
// out a second time.
//
// A holder that engaged the admin-token challenge without proving a
// token is not one of them. It is most often this user's own proxy
// whose published token went missing, so nothing may treat it as a
// process to hunt: no advice to stop it, and no process id or program
// name read off the port and recorded about it.
func PortIsHeld(err error) bool {
	return errors.Is(err, ErrPortOccupied) || errors.Is(err, ErrPortSilent)
}

// PortHeldError is one reading of a port this build may not take. It
// carries the address, so a surface can name the command that finds
// the holder without reading it out of a sentence, and it wraps the
// sentinel that says how the holder failed to prove itself.
type PortHeldError struct {
	// Addr is the address the holder was probed at.
	Addr string
	// Why is ErrPortSilent or ErrPortOccupied.
	Why error
	// Observed is what the probe saw, empty where the sentinel says
	// the whole of it.
	Observed string
}

func (p *PortHeldError) Error() string {
	if p.Observed == "" {
		return fmt.Sprintf("%v: %s", p.Why, p.Addr)
	}
	return fmt.Sprintf("%v: %s (%s)", p.Why, p.Addr, p.Observed)
}

func (p *PortHeldError) Unwrap() error { return p.Why }

// HeldPort reports the address a port-holder error is about, and
// whether err is one. A surface asks here rather than parsing the
// sentence it prints.
func HeldPort(err error) (string, bool) {
	if held, ok := errors.AsType[*PortHeldError](err); ok {
		return held.Addr, true
	}
	return "", false
}

// ErrProxyUnverified reports a port holder that engages the admin-token
// challenge without proving it knows a token published on this machine.
// A missing or stale publication produces exactly this while the holder
// is the user's own proxy, so surfaces present an authentication
// problem, never advice to hunt the process down. The holder stays
// untrusted either way: no credential is routed at it.
var ErrProxyUnverified = errors.New("could not verify the proxy")

// CannotStartError reports that this build could not bring its own
// proxy up after it had sent an older one away, or that it is already
// on record as unable to. The older proxy is gone by then, so nothing
// serves the port until the build is reinstalled: a build that passed
// its sandboxed self-check and breaks only on this machine's real
// state ends up exactly here. Surfaces say one sentence about it,
// naming Version; Cause is what the last start attempt observed.
type CannotStartError struct {
	// Version is the build that could not start its proxy.
	Version string
	// Cause is why the last start attempt did not come up.
	Cause error
}

func (e *CannotStartError) Error() string {
	return fmt.Sprintf("this build (%s) cannot start its proxy: %v", e.Version, e.Cause)
}

func (e *CannotStartError) Unwrap() error { return e.Cause }

// Timeouts for the lazy lifecycle.
const (
	probeTimeout = 500 * time.Millisecond
	// adminTimeout bounds one management exchange end to end, so a
	// holder that accepts a connection and then answers nothing costs a
	// command one wait rather than hanging it.
	adminTimeout = 5 * time.Second
	startTimeout = 10 * time.Second
	drainTimeout = 20 * time.Second
	// foreignSettle is how long a bound port that cannot yet prove
	// itself is given to turn out to be a proxy still coming up, before
	// it is called foreign. It only has to outlast the gap between the
	// bind and the published admin token.
	//
	// The two budgets answer different questions and are deliberately
	// left unaligned: adminTimeout bounds one exchange, foreignSettle
	// bounds the retrying of a holder that answers but cannot prove
	// itself yet. Because one exchange outlasts the whole retry window,
	// a holder that answers nothing is probed once and never retried;
	// the two compose additively at worst, when an attempt starts just
	// inside the window and then wedges.
	foreignSettle = 2 * time.Second
)

// flushTimeout bounds one requested flush as seen by the CLI. A drain
// of a long offline backlog uploads many batches in one call.
const flushTimeout = 10 * time.Minute

// Health is the proxy's self-report. The proxy that writes it and the
// callers that read it share this type, so the wire contract is checked
// by the compiler.
type Health = apiproxy.Health

// Holder names what, if anything, holds the proxy port. The
// discrimination lives here — misreading it touches the invariant that
// credentials are only ever routed at our own proxy, so no caller
// re-derives it from the health payload. A holder is ours only after it
// answers a challenge that proves it knows this user's published admin
// token; what it says about itself is never the verdict.
type Holder int

const (
	// HolderNone: nothing accepted the connection.
	HolderNone Holder = iota
	// HolderForeign: something answered, but could not prove it is this
	// user's trajector proxy. Injected credentials must never be routed
	// at it and the admin token must never be sent to it.
	HolderForeign
	// HolderOurs: a trajector proxy proved itself and Health carries its
	// self-report.
	HolderOurs
)

// String names the holder for diagnostics.
func (h Holder) String() string {
	switch h {
	case HolderForeign:
		return "foreign"
	case HolderOurs:
		return "ours"
	default:
		return "none"
	}
}

// Verdict is one reading of the proxy port: who holds it, what a
// holder proven ours says about itself, and why an unproven one could
// not be trusted. It carries no credential, so a surface may render or
// serialize it whole. Whether this build may take the port over is not
// a field to re-derive but the two predicates below.
type Verdict struct {
	// Addr is the address this verdict is about.
	Addr string
	// Holder is the proven answer to who holds the port.
	Holder Holder
	// Health is the holder's self-report, zero unless Holder is
	// HolderOurs.
	Health Health
	// Reason explains a HolderForeign verdict: which way the holder's
	// proof failed — no proof offered, unverifiable for want of a
	// matching admin token, silent, or unintelligible. It is what
	// separates an authentication problem from a genuine stranger, so
	// surfaces render it instead of reaching a verdict of their own. It
	// is non-nil for every HolderForeign verdict and nil otherwise.
	Reason error
}

// Replaceable reports that a proxy of ours holds the port and this
// build may take it over: only a strictly older release is replaced,
// which is the one spelling of that decision — see ReuseReason for the
// sentence surfaces print and supersedes for the ordering rule.
func (v Verdict) Replaceable(ourVersion string) bool {
	return v.Holder == HolderOurs && supersedes(ourVersion, v.Health.Version)
}

// Serving reports that a proxy of ours holds the port and this build
// leaves it alone: an equal, newer, or unordered version keeps
// serving. Ensure is a no-op against such a holder, and a proxy just
// started is up once this is true of it.
func (v Verdict) Serving(ourVersion string) bool {
	return v.Holder == HolderOurs && !v.Replaceable(ourVersion)
}

// Selfcheck is what the proxy reports about one project token.
type Selfcheck = apiproxy.Selfcheck

// Proxy is the capture proxy as seen from outside the process that runs
// it: something to ensure is up, ask about, and stop.
type Proxy struct {
	layout   userdirs.Layout
	version  string
	execPath string
	addr     string
	start    Starter
}

// For describes the proxy this binary would start on this machine.
// start is how the process is brought up; a nil one detaches, so a
// composition root can pass on what it was given without a branch of
// its own.
func For(layout userdirs.Layout, version, execPath, addr string, start Starter) *Proxy {
	if addr == "" {
		addr = apiproxy.Addr
	}
	return &Proxy{layout: layout, version: version, execPath: execPath, addr: addr, start: start.OrDetached()}
}

// BaseURL is the base URL injected into a project enabled with token.
func (p *Proxy) BaseURL(token string) string { return "http://" + p.addr + "/t/" + token }

// Ensure makes sure the proxy is up: a holder this build leaves
// serving is a no-op, a replaceable one is asked to drain and its port
// is taken, by this caller or by a concurrent one, and nothing
// listening is started. Up means listening, or
// recorded as started — a starter that starts no process puts nothing
// on the port, and Ensure then answers on the record alone. A
// differing-version reuse is noted in the proxy log. Concurrent
// callers converge because the port bind is the single-instance lock
// and losers defer to the winner.
//
// A takeover whose new proxy never comes up is a *CannotStartError,
// and so is every later start of a build on record for one: the older
// proxy is gone, and each session of every project is failing until
// the build is reinstalled. Every other failure keeps its own words.
func (p *Proxy) Ensure(ctx context.Context) error {
	v, token := p.settled(ctx)
	tookOver := false
	switch {
	case v.Holder == HolderForeign:
		// A holder that answers nothing may be a proxy of ours that
		// hung: it holds the port, so nothing of ours can serve, and
		// it will never hand the port over on a request it does not
		// read. Replacing it is this build's to do only where the
		// process is provably the binary this build starts itself.
		if err := p.replaceHungProxy(ctx, v); err != nil {
			return err
		}
	case v.Serving(p.version):
		p.leaveServing(v)
		return nil
	case v.Replaceable(p.version):
		// A strictly older release holds the port. Left alone it could
		// live until its next idle exit, so ask it to drain and take
		// over. The drain says it is a handover, so the older proxy lets
		// replies still streaming through it finish rather than cutting
		// them for the client to resend; it still closes its listener at
		// once, so the port does not wait for them.
		winner, won, err := p.takeOver(ctx, token)
		if err != nil {
			return err
		}
		if won {
			p.leaveServing(winner)
			return nil
		}
		tookOver = true
	}

	argv := []string{Command, Supervise, addrFlag, p.addr}
	pid, err := p.start(ctx, p.execPath, argv, p.layout.ProxyLog())
	if err != nil {
		return fmt.Errorf("starting proxy: %w", err)
	}
	if pid == noProcess {
		// The starter reported that it started nothing. No process is
		// on its way up, so there is nothing to wait for: waiting would
		// only spend the whole startup budget before failing.
		return nil
	}
	if err := p.waitHealthy(ctx); err != nil {
		if tookOver || p.CannotStart() {
			p.recordCannotStart()
			return &CannotStartError{Version: p.version, Cause: err}
		}
		return err
	}
	p.clearCannotStart()
	return nil
}

// leaveServing is what Ensure does about a holder this build leaves
// serving: a proxy of another version is noted in the proxy log, and
// one of this version withdraws the record that the build cannot start.
func (p *Proxy) leaveServing(v Verdict) {
	if v.Health.Version != p.version {
		p.noteReuse(v.Health.Version)
		return
	}
	p.clearCannotStart()
}

// CannotStart reports that this build is on record as unable to start
// its proxy: a takeover by it ended without a healthy proxy, and no
// proxy of its version has been seen serving since. The record holds
// the version that wrote it, so a record a build of another version
// left says nothing about this one. It reads one small file and
// nothing else, so a report-only surface may ask it.
func (p *Proxy) CannotStart() bool {
	recorded, err := fsatomic.ReadFile(p.layout.ProxyCannotStart())
	return err == nil && string(recorded) == p.version
}

// recordCannotStart puts this build on record as unable to start its
// proxy. Best-effort: the failure is reported either way, and a record
// that could not be written costs only the later surfaces' sentence.
func (p *Proxy) recordCannotStart() {
	_ = fsatomic.WriteFile(p.layout.ProxyCannotStart(), []byte(p.version), 0o600)
}

// clearCannotStart withdraws the record once a proxy of this build's
// version is serving. Best-effort, like the record itself.
func (p *Proxy) clearCannotStart() {
	_ = os.Remove(p.layout.ProxyCannotStart())
}

// replaceHungProxy stops a silent holder that is provably a proxy of
// this build's own, so the caller may start one in its place, and
// returns the verdict's own reason for every holder it must not
// touch. What it asks of the process is what a drain asks of a proxy
// that still reads its port: stop, with the exit path it has. Nothing
// is killed, and nothing that is not proven ours is signalled — the
// port may be held by a program of the user's that this build knows
// nothing about.
func (p *Proxy) replaceHungProxy(ctx context.Context, v Verdict) error {
	if !errors.Is(v.Reason, ErrPortSilent) {
		return v.Reason
	}
	holder, read := HolderOf(ctx, v.Addr)
	if !read || !holder.IsProxyOf(p.execPath) {
		return v.Reason
	}
	// Reading the port and signalling what holds it are two moments,
	// and a pid names the process that was read only while that process
	// lives. The reading by pid alone must prove the same program file
	// and command line again, or the signal would reach whatever holds
	// the pid now.
	if again := describe(ctx, holder.PID); !again.IsProxyOf(p.execPath) {
		return v.Reason
	}
	if err := terminate(holder.PID); err != nil {
		return fmt.Errorf("stopping the proxy that stopped answering at %s: %w", v.Addr, err)
	}
	return p.waitPortFree(ctx, drainTimeout)
}

// Observe reads the port as it stands and pays no startup grace: it is
// what report-only surfaces call, so a diagnosis answers at once. A
// holder that only proves itself a moment from now is reported as it
// is right now. A caller about to act on a holder it could not prove
// wants Settled instead, and the method name is the whole difference;
// a holder proven ours is the same in both.
func (p *Proxy) Observe(ctx context.Context) Verdict {
	v, _ := p.observe(ctx)
	return v
}

// observe is Observe with the admin token a holder proven ours proved
// it knows, empty for every other holder. The token stays inside this
// package: a verdict is rendered and serialized, a credential is not.
func (p *Proxy) observe(ctx context.Context) (Verdict, string) {
	token, holder, why := p.verify(ctx)
	if holder != HolderOurs {
		return Verdict{Addr: p.addr, Holder: holder, Reason: why}, ""
	}
	var h Health
	if err := p.get(ctx, apiproxy.HealthzPath, token, &h, "a health request"); err != nil {
		return Verdict{Addr: p.addr, Holder: HolderForeign, Reason: err}, ""
	}
	if h.Service != apiproxy.ServiceName {
		return Verdict{Addr: p.addr, Holder: HolderForeign, Reason: fmt.Errorf("proxy at %s calls itself %q", p.addr, h.Service)}, ""
	}
	return Verdict{Addr: p.addr, Holder: HolderOurs, Health: h}, token
}

// verify establishes who holds the port before anything is trusted or
// sent to it, and reports the token the holder proved it knows. The
// holder must answer a fresh nonce with proof that it knows a token
// published for this address: a health payload can be copied by any
// listener, the proof cannot. The challenge request itself carries no
// credential, so probing a holder that turns out to be foreign leaks
// nothing to it. A holder that is not proven ours comes back
// HolderForeign with the reason the proof failed; the reason never
// carries a token.
func (p *Proxy) verify(ctx context.Context) (string, Holder, error) {
	if reached, held := p.reach(ctx); !reached {
		if held != nil {
			return "", HolderForeign, held
		}
		return "", HolderNone, nil
	}

	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", HolderForeign, fmt.Errorf("probing %s: %v", p.addr, err)
	}
	challenge := hex.EncodeToString(nonce[:])

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+p.addr+apiproxy.HealthzPath, nil)
	if err != nil {
		return "", HolderForeign, fmt.Errorf("probing %s: %v", p.addr, err)
	}
	req.Header.Set(apiproxy.ChallengeHeader, challenge)
	resp, err := adminClient(adminTimeout).Do(req)
	if err != nil {
		return "", HolderForeign, &PortHeldError{Addr: p.addr, Why: ErrPortSilent, Observed: transportCause(err).Error()}
	}
	resp.Body.Close()
	proof := resp.Header.Get(apiproxy.ProofHeader)
	if proof == "" {
		return "", HolderForeign, &PortHeldError{Addr: p.addr, Why: ErrPortOccupied}
	}

	// The published tokens are read after the answer arrives: a proxy
	// publishes before it serves its first request, so a sibling that
	// just won the bind is never judged against a pre-publish read.
	// Every candidate is tried — a crashed predecessor's leftover or an
	// older proxy's fixed-name publication may sit beside the live one —
	// and a candidate that proves nothing is skipped, never trusted. No
	// match after an answered request means no proxy of ours is serving
	// here.
	readable := 0
	for _, path := range p.layout.AdminTokenCandidates(p.addr) {
		token, err := fsatomic.ReadFile(path)
		if err != nil || len(token) == 0 {
			continue
		}
		readable++
		if hmac.Equal([]byte(proof), []byte(apiproxy.Proof(string(token), challenge, p.addr))) {
			return string(token), HolderOurs, nil
		}
	}
	if readable == 0 {
		return "", HolderForeign, fmt.Errorf("%w at %s: it answered the admin-token challenge, but no admin token for this address could be read", ErrProxyUnverified, p.addr)
	}
	return "", HolderForeign, fmt.Errorf("%w at %s: its challenge answer matches none of the admin tokens published for this address", ErrProxyUnverified, p.addr)
}

// settledVerify is verify with the startup window Settled explains
// allowed for: the management calls that act on the holder go through
// it, so a sibling that has bound the port but not published yet is
// waited out instead of being blamed for the port.
func (p *Proxy) settledVerify(ctx context.Context) (string, Holder, error) {
	return settle(func() (string, Holder, error) { return p.verify(ctx) })
}

// settle retries a HolderForeign verdict until the startup grace runs
// out. Every caller about to act on a holder that may be unproven
// reads the verdict through here; nothing else does.
func settle[T any](verdict func() (T, Holder, error)) (T, Holder, error) {
	deadline := time.Now().Add(foreignSettle)
	for {
		v, holder, why := verdict()
		if holder != HolderForeign || time.Now().After(deadline) {
			return v, holder, why
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Settled is Observe with the startup window allowed for, and the name
// says what it costs: up to foreignSettle of waiting. A proxy between
// binding its port and publishing its admin token is indistinguishable
// from a stranger holding the port, and a sibling that won the bind a
// moment ago is by far the likelier of the two: concurrent starts
// converge only because losers defer to the winner, which a loser
// reporting ErrPortOccupied does not do. Only callers about to act on
// the verdict pay it — Ensure, a takeover whose drain request was not
// accepted, a serve process that just lost the bind, the wait for a
// freshly started proxy, and the drain and flush requests aimed at
// whoever holds the port. Report-only surfaces call Observe, and so
// does a wait that acts on nothing but a holder proven ours.
func (p *Proxy) Settled(ctx context.Context) Verdict {
	v, _ := p.settled(ctx)
	return v
}

// settled is Settled with the admin token observe reports.
func (p *Proxy) settled(ctx context.Context) (Verdict, string) {
	type proven struct {
		verdict Verdict
		token   string
	}
	got, _, _ := settle(func() (proven, Holder, error) {
		v, token := p.observe(ctx)
		return proven{v, token}, v.Holder, v.Reason
	})
	return got.verdict, got.token
}

// Selfcheck asks the proxy what it would do with token, over the exact
// injected base-URL shape and without producing an upstream call. The
// request carries no admin credential: it exercises what an injected
// client would send, nothing more.
func (p *Proxy) Selfcheck(ctx context.Context, token string) (Selfcheck, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.BaseURL(token)+apiproxy.SelfcheckPath, nil)
	if err != nil {
		return Selfcheck{}, err
	}
	var reply Selfcheck
	if err := p.doJSON(req, &reply, "a self-check request", adminTimeout); err != nil {
		return Selfcheck{}, err
	}
	return reply, nil
}

// Stop asks a running proxy to drain and exit, and reports why no
// drain was delivered or accepted. Nothing listening is already the
// goal state, so that is a nil return. The drain request carries the
// admin token, so it goes only to a holder that proved it knows that
// token; an unproven holder is not Stop's to fight — its verdict's
// reason comes back for the caller to surface. The drain gives no
// cause, so the holder waits its ordinary budget for in-flight
// requests.
func (p *Proxy) Stop(ctx context.Context) error {
	return p.drain(ctx, "")
}

// drain is Stop with a cause for the holder to choose its in-flight
// budget by; an empty cause sends none.
func (p *Proxy) drain(ctx context.Context, cause string) error {
	token, holder, why := p.settledVerify(ctx)
	switch holder {
	case HolderNone:
		return nil
	case HolderForeign:
		return why
	case HolderOurs:
	}
	return p.sendDrain(ctx, token, cause)
}

// sendDrain sends the drain request under token. The caller has just
// verified that the holder knows token, as authorize requires.
func (p *Proxy) sendDrain(ctx context.Context, token, cause string) error {
	target := "http://" + p.addr + apiproxy.DrainPath
	if cause != "" {
		target += "?" + url.Values{apiproxy.DrainCauseParam: {cause}}.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, nil)
	if err != nil {
		return err
	}
	authorize(req, token)
	resp, err := adminClient(adminTimeout).Do(req)
	if err != nil {
		return fmt.Errorf("proxy at %s: %w", p.addr, transportCause(err))
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return p.answered(resp, "a drain request")
	}
	return nil
}

// errNoProxy reports a progress report with no proxy to deliver it to:
// nothing of ours holds the port right now. The caller falls back to
// reading the file itself.
var errNoProxy = errors.New("no proxy is serving")

// Progress tells a running proxy that a session's file gained lines,
// so it reads the file now. The report carries the admin token, so it
// goes only to a holder that proved it knows that token; nothing
// listening is errNoProxy, and an unproven holder is its verdict's
// reason. Progress pays no startup grace: a session hook is on the
// session's critical path, and a sibling still publishing its token
// is met again at the next hook.
func (p *Proxy) Progress(ctx context.Context, ev apiproxy.Progress) error {
	token, holder, why := p.verify(ctx)
	switch holder {
	case HolderNone:
		return errNoProxy
	case HolderForeign:
		return why
	case HolderOurs:
	}
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+p.addr+apiproxy.ProgressPath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	authorize(req, token)
	resp, err := adminClient(adminTimeout).Do(req)
	if err != nil {
		return fmt.Errorf("proxy at %s: %w", p.addr, transportCause(err))
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return p.answered(resp, "a progress report")
	}
	return nil
}

// StopGone is Stop for a caller that needs the proxy actually gone
// rather than merely told to go. Stop returns on the accepted drain,
// which the holder writes before it begins shutting down: it then
// spends its exit budget flushing the uploader — a network upload — and
// closing its listeners, all after Stop's caller has moved on. Uninstall
// moved on to deleting the data directories, and the exiting proxy's own
// writes create what they need, so the deletion the user was told about
// could be undone by the process it had just stopped. 2026-09-10.
//
// Waiting out the port covers everything the holder does while it still
// serves, but not the record queue it drains after the listener closes:
// a bounded remainder of spool writes, milliseconds against the seconds
// a flush can take.
func (p *Proxy) StopGone(ctx context.Context) error {
	if err := p.Stop(ctx); err != nil {
		return err
	}
	return p.waitPortFree(ctx, drainTimeout)
}

// authorize attaches the admin token the holder proved it knows.
// Every caller runs behind a successful verify of that same token,
// with no other request in between: the raw token must never probe a
// holder that has not proven it already knows it.
func authorize(req *http.Request, token string) {
	req.Header.Set(apiproxy.AdminHeader, token)
}

func (p *Proxy) get(ctx context.Context, path, token string, into any, what string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+p.addr+path, nil)
	if err != nil {
		return err
	}
	authorize(req, token)
	return p.doJSON(req, into, what, adminTimeout)
}

// doJSON performs one management request and decodes its answer. Every
// failure names the proxy, so a truncated or malformed body never
// surfaces as a bare decoding error far from its cause.
func (p *Proxy) doJSON(req *http.Request, into any, what string, timeout time.Duration) error {
	resp, err := adminClient(timeout).Do(req)
	if err != nil {
		return fmt.Errorf("proxy at %s: %w", p.addr, transportCause(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return p.answered(resp, what)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(into); err != nil {
		return fmt.Errorf("proxy at %s sent an unreadable answer to %s: %w", p.addr, what, err)
	}
	return nil
}

// answered turns an unexpected status into an error naming the proxy.
// A 401 means the admin token this CLI sent was not the serving one —
// an authentication failure, never a stranger.
func (p *Proxy) answered(resp *http.Response, what string) error {
	if resp.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("%w at %s: it answered 401 Unauthorized to %s", ErrProxyUnverified, p.addr, what)
	}
	return fmt.Errorf("proxy at %s answered %s to %s", p.addr, resp.Status, what)
}

// adminClient is the one construction of the client a management
// request rides; the timeout bounds the whole exchange. The client
// carries a connection pool of its own, and keeps no connection alive
// past the exchange: on the process-wide pool a connection opened
// before the port changed hands outlives the proxy that answered on
// it, and the next management request — a drain or a flush, which no
// transport may replay — is handed that dead connection and fails with
// an EOF that says nothing about the proxy now listening.
func adminClient(timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	return &http.Client{Timeout: timeout, Transport: transport}
}

// transportCause strips the URL a *url.Error embeds — on the selfcheck
// path it carries the project token, which must never reach an error
// string a caller prints — and keeps the cause.
func transportCause(err error) error {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		return ue.Err
	}
	return err
}

// noteReuse records that a proxy of another version was left serving.
// The line goes to the proxy log, where the serving proxy's own output
// already lands, so coexisting builds leave one combined record of who
// deferred to whom. Best-effort by design: failing to write the line
// never changes the decision.
func (p *Proxy) noteReuse(holder string) {
	f, err := openLogAppend(p.layout.ProxyLog())
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s this build (%s) reuses the version %s proxy at %s: %s\n",
		time.Now().UTC().Format(time.RFC3339), p.version, holder, p.addr, ReuseReason)
}

// reach dials the port. A port that does not take the dial is held
// all the same while it is in use, as by a holder too busy to accept,
// and held is then that verdict; otherwise nobody holds it.
func (p *Proxy) reach(ctx context.Context) (reached bool, held error) {
	dialErr := dial(ctx, p.addr, probeTimeout)
	if dialErr == nil {
		return true, nil
	}
	if inUse := portInUse(ctx, p.addr); inUse != nil {
		return false, &PortHeldError{Addr: p.addr, Why: ErrPortSilent, Observed: fmt.Sprintf("%v; %v", dialErr, inUse)}
	}
	return false, nil
}

func dial(ctx context.Context, addr string, timeout time.Duration) error {
	conn, err := (&net.Dialer{Timeout: timeout}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	return conn.Close()
}

// portInUse is the bind error that shows addr held, or nil. A failed
// dial does not show addr free: a holder too busy to accept fails it
// while it still holds the port. A bind refused for another reason, as
// for want of permission, shows no holder, and neither does one under a
// cancelled ctx.
func portInUse(ctx context.Context, addr string) error {
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err == nil {
		l.Close()
	}
	if ctx.Err() == nil && addrInUse(err) {
		return err
	}
	return nil
}

func (p *Proxy) waitPortFree(ctx context.Context, within time.Duration) error {
	deadline := time.Now().Add(within)
	for {
		if portInUse(ctx, p.addr) == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return p.portKept(within)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// portKept is the failure of every wait for a proxy to leave the port.
func (p *Proxy) portKept(within time.Duration) error {
	return fmt.Errorf("previous proxy at %s did not release the port within %s", p.addr, within)
}

// errHolderChanged reports that the proxy a drain was meant for does
// not hold the port any more, so nothing was sent.
var errHolderChanged = errors.New("the proxy does not hold the port any more")

// takeOver asks the older proxy that proved token to leave, and waits
// for the port. Concurrent callers ask the same proxy, and the first
// request it accepts closes its listener, so a later caller can find
// the port closing, or held already by the proxy the first caller
// started. Neither is a proxy that would not drain.
//
// The request goes only to the proxy it is meant for: the holder
// proves a token again right before, and a holder that proves another
// token, or none, is sent nothing. A request that was not sent or not
// accepted is judged by who holds the port after it. Nobody, and a
// holder this build leaves serving, are the takeover of a concurrent
// caller under way. Another proxy this build replaces — one a
// concurrent caller of an older build started — is asked to leave in
// its turn. A holder that is not proven ours is reported as that. The
// proxy the request was meant for, still there, is what the failure is
// about, and it is reported at once: waiting out the port would bury
// it under a timeout that cannot succeed.
func (p *Proxy) takeOver(ctx context.Context, token string) (winner Verdict, won bool, err error) {
	for {
		failed := p.drainProven(ctx, token)
		if failed == nil {
			return p.waitHandover(ctx, drainTimeout)
		}
		now, proved := p.settled(ctx)
		switch {
		case now.Holder == HolderNone:
			return p.waitHandover(ctx, drainTimeout)
		case now.Serving(p.version):
			return now, true, nil
		case now.Holder == HolderForeign:
			return Verdict{}, false, now.Reason
		case proved == token:
			return Verdict{}, false, fmt.Errorf("asking the previous proxy to drain: %w", failed)
		}
		token = proved
	}
}

// drainProven sends the handover drain to the holder if the holder
// proves token now, and reports errHolderChanged, with nothing sent,
// if it does not. The holder is read as it stands: one that is not
// there to prove token is not waited for.
func (p *Proxy) drainProven(ctx context.Context, token string) error {
	if proved, holder, _ := p.verify(ctx); holder != HolderOurs || proved != token {
		return errHolderChanged
	}
	return p.sendDrain(ctx, token, apiproxy.DrainCauseHandover)
}

// waitHandover waits for the proxy that was asked to drain to leave
// the port. The port may never be seen free: a concurrent caller that
// asked the same proxy to drain starts its own the moment the port
// comes free. A holder this build leaves serving is that caller's
// proxy, and won reports it, with its verdict, for Ensure to defer to.
// The holder is read as it stands: one still publishing its admin
// token proves itself on a later look. No look outlasts the wait, so a
// holder that stopped answering does not stretch it.
func (p *Proxy) waitHandover(ctx context.Context, within time.Duration) (winner Verdict, won bool, err error) {
	deadline := time.Now().Add(within)
	looks, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	for {
		if portInUse(ctx, p.addr) == nil {
			return Verdict{}, false, nil
		}
		if v := p.Observe(looks); v.Serving(p.version) {
			return v, true, nil
		}
		if time.Now().After(deadline) {
			return Verdict{}, false, p.portKept(within)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (p *Proxy) waitHealthy(ctx context.Context) error {
	deadline := time.Now().Add(startTimeout)
	for {
		// The bind may have been won by a sibling rather than this
		// call's own spawn; any holder Ensure would reuse counts as
		// healthy, or a loser would wait out a winner it defers to.
		v := p.Settled(ctx)
		if v.Serving(p.version) {
			return nil
		}
		if time.Now().After(deadline) {
			lastProbe := ""
			if v.Reason != nil {
				lastProbe = fmt.Sprintf(" (last probe: %v)", v.Reason)
			}
			return fmt.Errorf("proxy did not become healthy at %s within %s%s (log: %s)", p.addr, startTimeout, lastProbe, p.layout.ProxyLog())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Supervise runs the watchdog process: it keeps a proxy child alive and
// ends with the child's clean idle exit.
func (p *Proxy) Supervise(ctx context.Context, idle time.Duration, stdout, stderr io.Writer) error {
	argv := []string{p.execPath, Command, Serve, addrFlag, p.addr}
	if idle > 0 {
		argv = append(argv, idleFlag, idle.String())
	}
	return superviseChild(ctx, superviseConfig{
		Command: argv,
		Stdout:  stdout,
		Stderr:  stderr,
		Logf: func(format string, a ...any) {
			fmt.Fprintf(stderr, format+"\n", a...)
		},
	})
}

// Flush asks a running proxy to upload now and reports what it did.
// The flush request carries the admin token, so it goes only to a
// holder that proved it knows that token.
func (p *Proxy) Flush(ctx context.Context, force bool) (upload.FlushReply, error) {
	token, holder, why := p.settledVerify(ctx)
	switch holder {
	case HolderNone:
		return upload.FlushReply{}, fmt.Errorf("no proxy is listening at %s", p.addr)
	case HolderForeign:
		return upload.FlushReply{}, why
	case HolderOurs:
	}
	flushURL := "http://" + p.addr + upload.FlushPath
	if force {
		flushURL += "?" + url.Values{"force": {"1"}}.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, flushURL, nil)
	if err != nil {
		return upload.FlushReply{}, err
	}
	authorize(req, token)
	var reply upload.FlushReply
	if err := p.doJSON(req, &reply, "a flush request", flushTimeout); err != nil {
		return upload.FlushReply{}, err
	}
	return reply, nil
}
