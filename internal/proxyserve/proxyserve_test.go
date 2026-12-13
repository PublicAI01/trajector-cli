package proxyserve_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/apiproxy"
	"github.com/PublicAI01/trajector-cli/internal/envelope"
	"github.com/PublicAI01/trajector-cli/internal/harness/fakeplatform"
	"github.com/PublicAI01/trajector-cli/internal/harness/fakeupstream"
	"github.com/PublicAI01/trajector-cli/internal/harness/proxytest"
	"github.com/PublicAI01/trajector-cli/internal/platform"
	"github.com/PublicAI01/trajector-cli/internal/proxylife"
	"github.com/PublicAI01/trajector-cli/internal/proxyserve"
)

// serve runs one serving process in the background and reports what it
// returned when it ends.
func (e *env) serve(stdout, stderr io.Writer) <-chan error {
	done := make(chan error, 1)
	go func() {
		done <- proxyserve.Serve(context.Background(), e.assembly, time.Hour, stdout, stderr)
	}()
	return done
}

func (e *env) waitExit(done <-chan error, within time.Duration) {
	e.t.Helper()
	select {
	case err := <-done:
		if err != nil {
			e.t.Fatalf("Serve = %v after a drain, want nil", err)
		}
	case <-time.After(within):
		e.t.Fatal("served proxy did not exit after a drain")
	}
}

func TestServeHostsCaptureAndTheFlushEndpoint(t *testing.T) {
	e := newEnv(t)
	e.sandbox.SeedRawcall("req-1", "hash-p1", time.Now().UTC())
	e.service.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))

	served := e.serve(io.Discard, io.Discard)
	e.waitHealthy()

	reply := e.flush()
	if reply.Service != apiproxy.ServiceName || reply.Outcome != proxytest.Uploaded || reply.Records != 1 {
		t.Errorf("flush reply = %+v, want the seeded rawcall uploaded", reply)
	}

	if err := proxyserve.Serve(context.Background(), e.assembly, time.Hour, io.Discard, io.Discard); err != nil {
		t.Errorf("second Serve = %v, want quiet deferral to the healthy proxy", err)
	}

	e.drain()
	e.waitExit(served, 10*time.Second)
}

func TestServeRefusesAForeignPortHolder(t *testing.T) {
	e := newEnv(t)
	e.occupyPort()

	err := proxyserve.Serve(context.Background(), e.assembly, time.Hour, io.Discard, io.Discard)
	if !errors.Is(err, proxylife.ErrPortOccupied) {
		t.Errorf("Serve = %v, want ErrPortOccupied", err)
	}
}

func TestServeDefersToASiblingStillPublishingItsToken(t *testing.T) {
	e := newEnv(t)
	e.occupyPortStillPublishing()

	var stdout bytes.Buffer
	if err := proxyserve.Serve(context.Background(), e.assembly, time.Hour, &stdout, io.Discard); err != nil {
		t.Fatalf("Serve = %v, want a quiet deferral once the sibling proves itself", err)
	}
	if !strings.Contains(stdout.String(), "already running") {
		t.Errorf("stdout = %q, want the deferral to name the running proxy", stdout.String())
	}
}

func TestServeBindsAPortThatWasHeldOnlyForAMoment(t *testing.T) {
	e := newEnv(t)
	holder, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", e.assembly.Addr)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(300*time.Millisecond, func() { holder.Close() })

	served := e.serve(io.Discard, io.Discard)
	e.waitHealthy()
	e.drain()
	e.waitExit(served, 10*time.Second)
}

func TestServeReportsAnUncontestedBindFailureAsItsOwnCause(t *testing.T) {
	e := newEnv(t)
	e.assembly.Addr = "127.0.0.1:99999"

	err := proxyserve.Serve(context.Background(), e.assembly, time.Hour, io.Discard, io.Discard)
	if err == nil || errors.Is(err, proxylife.ErrPortOccupied) {
		t.Fatalf("Serve = %v, want the listen failure itself, not an occupancy verdict", err)
	}
	if !strings.Contains(err.Error(), "invalid port") {
		t.Errorf("Serve = %v, want the original listen error preserved", err)
	}
}

func TestServeReportsAPermissionRefusedBindAsItsOwnCause(t *testing.T) {
	probe, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:1")
	if err == nil {
		probe.Close()
		t.Skip("this environment allows binding low ports without privilege")
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Skipf("a low-port bind fails with %v here, not a permission refusal", err)
	}

	e := newEnv(t)
	e.assembly.Addr = "127.0.0.1:1"
	serveErr := proxyserve.Serve(context.Background(), e.assembly, time.Hour, io.Discard, io.Discard)
	if errors.Is(serveErr, proxylife.ErrPortOccupied) {
		t.Fatalf("Serve = %v, want the permission refusal, not an occupancy verdict", serveErr)
	}
	if !errors.Is(serveErr, os.ErrPermission) {
		t.Errorf("Serve = %v, want the permission refusal preserved", serveErr)
	}
}

// recordedExchange sends one exchange the served proxy records through
// it, against a fake upstream the grant names.
func (e *env) recordedExchange(upstream *fakeupstream.Server) {
	e.t.Helper()
	upstream.Enqueue(fakeupstream.Response{Body: []byte(`{"id":"msg_1"}`)})
	req, err := http.NewRequestWithContext(e.t.Context(), http.MethodPost, "http://"+e.assembly.Addr+"/t/tok-proj/v1/messages", strings.NewReader(`{"m":1}`))
	if err != nil {
		e.t.Fatal(err)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("exchange through the served proxy = %d, want 200", resp.StatusCode)
	}
}

// waitRefused waits until the durable account counts n rawcalls refused
// by a full spool and returns it.
func (e *env) waitRefused(n int) apiproxy.DroppedRecord {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		rec, err := apiproxy.ReadDropped(e.assembly.Layout.DroppedCaptures())
		if err != nil {
			e.t.Fatal(err)
		}
		if rec.SpoolFull().Count >= n {
			return rec
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("dropped captures = %+v, want %d refused by the full spool", rec, n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestServeKeepsTheCountOfRawcallsAFullSpoolRefusedAcrossRestarts(t *testing.T) {
	e := newEnv(t)
	e.sandbox.SeedHandshake(proxytest.Handshake{SpoolQuotaBytes: 1})
	upstream := fakeupstream.New(t)
	root := t.TempDir()
	e.sandbox.GrantProject(proxytest.Grant{
		Token:         "tok-proj",
		ProjectIDHash: proxytest.ProjectIDHash(root),
		RootPath:      root,
		Upstream:      upstream.URL(),
	})

	served := e.serve(io.Discard, io.Discard)
	e.waitHealthy()
	e.recordedExchange(upstream)
	first := e.waitRefused(1)
	e.drain()
	e.waitExit(served, 10*time.Second)

	served = e.serve(io.Discard, io.Discard)
	e.waitHealthy()
	e.recordedExchange(upstream)
	second := e.waitRefused(2)
	e.drain()
	e.waitExit(served, 10*time.Second)

	got, want := second.SpoolFull(), first.SpoolFull()
	if got.Count != 2 || !got.FirstAt.Equal(want.FirstAt) || got.LastAt.Before(want.LastAt) || got.Bytes <= want.Bytes {
		t.Errorf("after a restart the account reads %+v, want the count and bytes to carry on from %+v with the same first refusal", got, want)
	}
	if n := len(e.sandbox.Rawcalls()); n != 0 {
		t.Errorf("rawcalls = %d, want the full spool to hold none of them", n)
	}
}

func TestServeSurfacesASpoolFailure(t *testing.T) {
	e := newEnv(t)
	spoolDir := e.assembly.Layout.SpoolDir()
	if err := os.MkdirAll(filepath.Dir(spoolDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(spoolDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := proxyserve.Serve(context.Background(), e.assembly, time.Hour, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "spool") {
		t.Errorf("Serve with a blocked spool = %v, want a spool error", err)
	}
}

func TestServeFinishesItsExitFlushBeforeReleasingThePort(t *testing.T) {
	e := newEnv(t)
	e.sandbox.SeedRawcall("req-1", "hash-p1", aged())

	portHeldDuringUpload := make(chan bool, 1)
	e.service.StubFunc("POST", "/v1/batches", func(r fakeplatform.Request) fakeplatform.Response {
		conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "tcp", e.assembly.Addr)
		if err == nil {
			conn.Close()
		}
		portHeldDuringUpload <- err == nil
		return fakeplatform.Acknowledges(platform.Handshake{})(r)
	})

	served := e.serve(io.Discard, io.Discard)
	e.waitHealthy()

	e.drain()
	e.waitExit(served, 10*time.Second)

	select {
	case held := <-portHeldDuringUpload:
		if !held {
			t.Error("the exit flush uploaded after the listen port was released")
		}
	default:
		t.Fatal("the drain exit never flushed the aged spool record")
	}
	if got := len(e.service.Requests()); got != 1 {
		t.Errorf("service saw %d requests, want the one exit-flush batch", got)
	}
	if n := len(e.sandbox.Rawcalls()); n != 0 {
		t.Errorf("spool holds %d rawcalls after the exit flush", n)
	}
}

func TestASlowExitFlushReleasesThePortAndLeavesItsRecordsToTheSuccessor(t *testing.T) {
	e := newEnv(t)
	e.assembly.Version = "1.0.0"
	e.sandbox.SeedRawcall("req-old", "hash-p1", aged())

	// The exit flush meets a link too slow to finish inside any window
	// the successor is willing to wait; every later upload is answered
	// at once.
	released := make(chan struct{})
	t.Cleanup(func() { close(released) })
	slow := make(chan struct{}, 1)
	slow <- struct{}{}
	e.service.StubFunc("POST", "/v1/batches", func(r fakeplatform.Request) fakeplatform.Response {
		select {
		case <-slow:
			select {
			case <-released:
			case <-time.After(time.Minute):
			}
		default:
		}
		return fakeplatform.Acknowledges(platform.Handshake{})(r)
	})

	predecessor := e.serve(io.Discard, io.Discard)
	e.waitHealthy()

	takeover := proxylife.For(e.assembly.Layout, "2.0.0", "unspawnable", e.assembly.Addr, nil).Ensure(t.Context())
	if takeover == nil || !strings.Contains(takeover.Error(), "starting proxy") {
		t.Fatalf("takeover = %v, want it to have reached the point of starting the replacement", takeover)
	}
	if strings.Contains(takeover.Error(), "did not release the port") {
		t.Errorf("takeover = %v, want the exit flush to give up the port inside the successor's wait", takeover)
	}
	e.waitExit(predecessor, 20*time.Second)
	if n := len(e.sandbox.Rawcalls()); n != 1 {
		t.Fatalf("spool holds %d rawcalls after the abandoned exit flush, want the record kept for the successor", n)
	}

	successor := e.serve(io.Discard, io.Discard)
	e.waitHealthy()
	reply := e.flush()
	if reply.Outcome != proxytest.Uploaded || reply.Records != 1 {
		t.Errorf("successor flush = %+v, want the record the predecessor abandoned uploaded", reply)
	}

	e.drain()
	e.waitExit(successor, 20*time.Second)

	batchIDs := map[string]bool{}
	for _, r := range e.service.Requests() {
		b, err := parseBatch(r)
		if err != nil {
			t.Fatalf("unreadable upload request: %v", err)
		}
		if slices.Contains(b.RecordIDs, "req-old") {
			batchIDs[b.BatchID] = true
		}
	}
	if len(batchIDs) != 1 {
		t.Errorf("the abandoned record was offered under %d batch ids, want the pending id reused", len(batchIDs))
	}
	if n := len(e.sandbox.Rawcalls()); n != 0 {
		t.Errorf("spool holds %d rawcalls after the successor flushed, want 0", n)
	}
}

func TestATakeoverDuringABacklogDrainReleasesThePortInsideTheExitBudget(t *testing.T) {
	e := newEnv(t)
	e.assembly.Version = "1.0.0"

	// Every record is a batch of its own, and each upload takes a second
	// while the predecessor serves: a backlog whose drain outlasts the
	// wait a successor gives the port. The successor's own uploads are
	// answered at once.
	e.sandbox.SeedHandshake(proxytest.Handshake{FlushBytes: 1})
	const backlog = 40
	for i := range backlog {
		e.sandbox.SeedRawcall(fmt.Sprintf("req-%02d", i), "hash-p1", aged())
	}
	var slow atomic.Bool
	slow.Store(true)
	e.service.StubFunc("POST", "/v1/batches", func(r fakeplatform.Request) fakeplatform.Response {
		if slow.Load() {
			time.Sleep(time.Second)
		}
		return fakeplatform.Acknowledges(platform.Handshake{FlushBytes: 1})(r)
	})

	predecessor := e.serve(io.Discard, io.Discard)
	e.waitHealthy()
	e.flushInBackground()
	if !eventually(t, 10*time.Second, func() bool { return len(e.service.Requests()) >= 2 }) {
		t.Fatal("the drain of the backlog never started")
	}

	start := time.Now()
	takeover := proxylife.For(e.assembly.Layout, "2.0.0", "unspawnable", e.assembly.Addr, nil).Ensure(t.Context())
	spent := time.Since(start)
	if takeover == nil || !strings.Contains(takeover.Error(), "starting proxy") {
		t.Fatalf("takeover = %v, want it to have reached the point of starting the replacement", takeover)
	}
	if strings.Contains(takeover.Error(), "did not release the port") {
		t.Errorf("takeover = %v, want the port released inside the successor's wait while the backlog drains", takeover)
	}
	if limit := proxyserve.ExitFlushBudget + 3*time.Second; spent > limit {
		t.Errorf("the port came free %s after the takeover asked, want inside %s: the exit must not wait for the backlog to drain", spent, limit)
	}
	e.waitExit(predecessor, 20*time.Second)
	slow.Store(false)
	left := len(e.sandbox.Rawcalls())
	if left == 0 {
		t.Fatal("the predecessor drained the whole backlog on its way out, want the rest left to the successor")
	}

	successor := e.serve(io.Discard, io.Discard)
	e.waitHealthy()
	if reply := e.flush(); reply.Outcome != proxytest.Uploaded || reply.Records != left {
		t.Errorf("successor flush = %+v, want the %d records the predecessor left uploaded", reply, left)
	}
	e.drain()
	e.waitExit(successor, 20*time.Second)

	batchIDsByRecord := map[string]map[string]bool{}
	for _, r := range e.service.Requests() {
		b, err := parseBatch(r)
		if err != nil {
			t.Fatalf("unreadable upload request: %v", err)
		}
		for _, id := range b.RecordIDs {
			if batchIDsByRecord[id] == nil {
				batchIDsByRecord[id] = map[string]bool{}
			}
			batchIDsByRecord[id][b.BatchID] = true
		}
	}
	if len(batchIDsByRecord) != backlog {
		t.Errorf("%d records were offered, want all %d", len(batchIDsByRecord), backlog)
	}
	for id, ids := range batchIDsByRecord {
		if len(ids) != 1 {
			t.Errorf("record %s was offered under %d batch ids, want one across the takeover", id, len(ids))
		}
	}
	if n := len(e.sandbox.Rawcalls()); n != 0 {
		t.Errorf("spool holds %d rawcalls after the successor flushed, want 0", n)
	}
}

func TestProxyTakeoverNeverUploadsARecordUnderTwoBatchIDs(t *testing.T) {
	e := newEnv(t)
	addr := e.assembly.Addr
	e.sandbox.SeedRawcall("req-old", "hash-p1", aged())

	// The first upload is held open, standing in for a slow service, so
	// a successor wants the port while the predecessor is still
	// flushing. The first upload carrying req-new fails once, so the
	// batch id minted for it must survive the takeover to be retried.
	uploadStarted := make(chan struct{})
	holdFirst := make(chan struct{}, 1)
	holdFirst <- struct{}{}
	failNewOnce := make(chan struct{}, 1)
	failNewOnce <- struct{}{}
	e.service.StubFunc("POST", "/v1/batches", func(r fakeplatform.Request) fakeplatform.Response {
		b, err := parseBatch(r)
		if err != nil {
			return fakeplatform.JSON(590, map[string]any{"error": err.Error()})
		}
		select {
		case <-holdFirst:
			close(uploadStarted)
			time.Sleep(3 * time.Second)
		default:
		}
		if slices.Contains(b.RecordIDs, "req-new") {
			select {
			case <-failNewOnce:
				return fakeplatform.JSON(503, map[string]any{"error": "temporarily down"})
			default:
			}
		}
		return fakeplatform.Acknowledges(platform.Handshake{})(r)
	})

	predecessor := e.serve(io.Discard, io.Discard)
	e.waitHealthy()

	e.drain()
	select {
	case <-uploadStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("the drain never started an exit flush")
	}

	// A record captured while the predecessor is still flushing: both
	// sides of the takeover now have records waiting to upload.
	e.sandbox.SeedRawcall("req-new", "hash-p1", aged())

	bound := make(chan struct{})
	successor := make(chan error, 1)
	go func() {
		// Take the port the moment it is free, as a newer binary's
		// takeover does after asking the old proxy to drain.
		a := e.assembly
		for {
			l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", addr)
			if err == nil {
				a.Listener = l
				break
			}
			if t.Context().Err() != nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		close(bound)
		successor <- proxyserve.Serve(context.Background(), a, time.Hour, io.Discard, io.Discard)
	}()
	select {
	case <-bound:
	case <-time.After(20 * time.Second):
		t.Fatal("the port never came free for the successor")
	}
	e.waitHealthy()
	e.flush()

	e.waitExit(predecessor, 20*time.Second)

	if reply := e.flush(); reply.Outcome != proxytest.Empty {
		t.Errorf("flush after the takeover settled = %+v, want everything already uploaded", reply)
	}

	e.drain()
	e.waitExit(successor, 20*time.Second)

	batchesByRecord := map[string]map[string]bool{}
	for _, r := range e.service.Requests() {
		b, err := parseBatch(r)
		if err != nil {
			t.Fatalf("unreadable upload request: %v", err)
		}
		for _, rid := range b.RecordIDs {
			if batchesByRecord[rid] == nil {
				batchesByRecord[rid] = map[string]bool{}
			}
			batchesByRecord[rid][b.BatchID] = true
		}
	}
	for _, rid := range []string{"req-old", "req-new"} {
		if got := len(batchesByRecord[rid]); got != 1 {
			t.Errorf("%s was uploaded under %d batch ids, want exactly 1", rid, got)
		}
	}
	if n := len(e.sandbox.Rawcalls()); n != 0 {
		t.Errorf("spool holds %d rawcalls after the takeover, want 0", n)
	}
}

func TestSuperviseReturnsWhenTheContextIsAlreadyDone(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		proxyserve.Supervise(ctx, e.assembly, 0, io.Discard, io.Discard)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Supervise did not return on a dead context")
	}
}

func TestServeRefusesASocketBoundToAnotherAddress(t *testing.T) {
	e := newEnv(t)
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e.assembly.Listener = l

	served := make(chan error, 1)
	go func() {
		served <- proxyserve.Serve(t.Context(), e.assembly, time.Hour, io.Discard, io.Discard)
	}()
	select {
	case err := <-served:
		if err == nil || !strings.Contains(err.Error(), l.Addr().String()) {
			t.Errorf("Serve = %v, want a refusal that names the address the socket is bound to", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("Serve served on a socket bound to %s while its address is %s", l.Addr(), e.assembly.Addr)
	}
}

func TestServeTellsTheDeviceStateInEachBatchAndNoPathWithIt(t *testing.T) {
	e := newEnv(t)
	e.sandbox.SeedRawcall("req-old", "hash-p1", aged())
	e.sandbox.SeedHandshake(proxytest.Handshake{SpoolQuotaBytes: 1})
	upstream := fakeupstream.New(t)
	root := t.TempDir()
	e.sandbox.GrantProject(proxytest.Grant{
		Token:         "tok-proj",
		ProjectIDHash: proxytest.ProjectIDHash(root),
		RootPath:      root,
		Upstream:      upstream.URL(),
	})
	e.service.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))

	served := e.serve(io.Discard, io.Discard)
	e.waitHealthy()
	e.recordedExchange(upstream)
	refused := e.waitRefused(1)
	e.drain()
	e.waitExit(served, 10*time.Second)

	reqs := e.service.Requests()
	if len(reqs) != 1 {
		t.Fatalf("service saw %d requests, want the one exit-flush batch", len(reqs))
	}
	ix, err := fakeplatform.UploadedIndex(reqs[0])
	if err != nil {
		t.Fatal(err)
	}
	run := ix.Run
	if got := run.DroppedCaptures.SpoolFull(); got != refused.SpoolFull() {
		t.Errorf("dropped_captures says the full spool refused %+v, want the account on disk, %+v", got, refused.SpoolFull())
	}
	if run.CapturesDropped != 1 {
		t.Errorf("captures_dropped = %d, want the one rawcall this proxy gave up", run.CapturesDropped)
	}
	if run.SpoolWaiting[envelope.KindRawcall] != 1 || run.SpoolWaiting[envelope.KindSegment] != 0 {
		t.Errorf("spool_waiting = %v, want the one seeded rawcall and nothing else", run.SpoolWaiting)
	}
	if run.SpoolOldestRecordAgeSeconds < 24*60*60 {
		t.Errorf("spool_oldest_record_age_seconds = %d, want the seeded record's day-old age", run.SpoolOldestRecordAgeSeconds)
	}
	if run.SpoolQuotaBytes != 1 || run.SpoolUsageBytes == 0 {
		t.Errorf("spool usage/quota = %d/%d, want the seeded record over the quota of one byte", run.SpoolUsageBytes, run.SpoolQuotaBytes)
	}
	if run.OS != runtime.GOOS || run.Arch != runtime.GOARCH || run.BuildModified {
		t.Errorf("platform = %s/%s modified=%v, want %s/%s and an unmodified build", run.OS, run.Arch, run.BuildModified, runtime.GOOS, runtime.GOARCH)
	}
	if run.UploadFailuresSinceLastAck != 0 || run.UploadLastFailureClass != "" {
		t.Errorf("upload failures = %d %q, want none before the first attempt", run.UploadFailuresSinceLastAck, run.UploadLastFailureClass)
	}

	parts, err := fakeplatform.Parts(reqs[0])
	if err != nil {
		t.Fatal(err)
	}
	var env struct {
		Run map[string]any `json:"run"`
	}
	if err := json.Unmarshal(parts["batch"], &env); err != nil {
		t.Fatal(err)
	}
	pathLike := regexp.MustCompile(`^([/\\]|[A-Za-z]:[\\/])`)
	for _, s := range stringsIn(env.Run) {
		if pathLike.MatchString(s) {
			t.Errorf("run metadata carries %q, which reads as a path; it must carry numbers, names and flags only", s)
		}
	}
}

// stringsIn lists every string a decoded JSON document holds, object
// keys included.
func stringsIn(v any) []string {
	switch v := v.(type) {
	case string:
		return []string{v}
	case map[string]any:
		var out []string
		for key, inner := range v {
			out = append(out, key)
			out = append(out, stringsIn(inner)...)
		}
		return out
	case []any:
		var out []string
		for _, inner := range v {
			out = append(out, stringsIn(inner)...)
		}
		return out
	}
	return nil
}
