package upload_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/batch"
	"github.com/PublicAI01/trajector-cli/internal/envelope"
	"github.com/PublicAI01/trajector-cli/internal/harness/fakeplatform"
	"github.com/PublicAI01/trajector-cli/internal/platform"
	"github.com/PublicAI01/trajector-cli/internal/spool"
	"github.com/PublicAI01/trajector-cli/internal/upload"
)

type fixture struct {
	spool    *spool.Spool
	spoolDir string
	server   *fakeplatform.Server
	uploader *upload.Uploader
	dir      string
	rejected string
	// handshakeBytes is the stored handshake takesNoWrites hid and
	// takesWritesAgain puts back.
	handshakeBytes []byte
	token          string
	// readingToken, when set, runs each time the uploader reads the
	// device token, which every flush does first.
	readingToken func()
	// logs collects what the uploader reports through its Logf seam.
	logs strings.Builder
	// now is the uploader's clock; tests advance it to cross gates.
	now time.Time
	// withdrawn stands in for the consent store: project hashes the user
	// has since disabled.
	withdrawn map[string]bool
	// unmaskable counts the times the uploader reported a record it
	// could not mask.
	unmaskable int
	// omitImages stands in for the user config file: whether image and
	// document upload is turned off.
	omitImages bool
	// serviceURL, when set, is where the next uploader built over these
	// files finds the service instead of the fake platform.
	serviceURL string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		server:    fakeplatform.New(t),
		dir:       filepath.Join(t.TempDir(), "upload"),
		rejected:  filepath.Join(t.TempDir(), "rawcalls-rejected"),
		spoolDir:  filepath.Join(t.TempDir(), "rawcalls"),
		token:     "dev-tok-fake",
		now:       time.Now().UTC(),
		withdrawn: map[string]bool{},
	}
	sp, err := spool.Create(f.spoolDir, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.spool = sp
	f.uploader = f.newUploader(t)
	return f
}

// newUploader builds another uploader over the same files, which is
// what a restarted proxy amounts to: nothing carries over but what is
// on disk.
func (f *fixture) newUploader(t *testing.T) *upload.Uploader {
	t.Helper()
	sp := f.spool
	u, err := upload.New(upload.Deps{
		Spool:   sp,
		Service: platform.New(cmp.Or(f.serviceURL, f.server.URL()), "test"),
		DeviceToken: func() (string, error) {
			if f.readingToken != nil {
				f.readingToken()
			}
			return f.token, nil
		},
		Withdrawn:   func(hash string) bool { return f.withdrawn[hash] },
		Version:     "1.0.0",
		Dir:         f.dir,
		RejectedDir: f.rejected,
		Run: func() batch.Run {
			return batch.Run{RecordedToday: 5, SpoolUsageBytes: sp.Usage(), SpoolQuotaBytes: sp.Quota()}
		},
		Logf:                   func(format string, args ...any) { fmt.Fprintf(&f.logs, format+"\n", args...) },
		Now:                    func() time.Time { return f.now },
		OnUnmaskableRecord:     func() { f.unmaskable++ },
		OmitImagesAndDocuments: func() bool { return f.omitImages },
	})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// standing is the reason the uploader's own files give for holding
// uploads back, zero when they give none of that kind. Package tests
// drive the uploader's documented disk contract directly.
func (f *fixture) standing(reason upload.Reason) upload.Standing {
	for _, s := range upload.LoadStandings(f.dir, "1.0.0", f.now) {
		if s.Reason == reason {
			return s
		}
	}
	return upload.Standing{}
}

// tearStoredRawcall truncates a stored rawcall's file to its front
// half, leaving what a write torn by a crash leaves, and returns the
// bytes that remain on disk.
func (f *fixture) tearStoredRawcall(t *testing.T, id string) []byte {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(f.spoolDir, "*", id+".json"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("locating the stored rawcall %s: %v (matches: %v)", id, err, matches)
	}
	data, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	torn := data[:len(data)/2]
	if err := os.WriteFile(matches[0], torn, 0o600); err != nil {
		t.Fatal(err)
	}
	return torn
}

func (f *fixture) storeRawcall(t *testing.T, id string, at time.Time) {
	t.Helper()
	f.storeRawcallFor(t, id, "hash-p1", at)
}

func (f *fixture) storeRawcallFor(t *testing.T, id, projectIDHash string, at time.Time) {
	t.Helper()
	env, err := envelope.Record(envelope.Observation{
		Provider:          "anthropic",
		Endpoint:          "/v1/messages",
		HTTPStatus:        200,
		ClientVersion:     "test",
		ProjectIDHash:     projectIDHash,
		At:                at,
		Upstream:          "https://api.anthropic.com",
		OfficialUpstream:  "https://api.anthropic.com",
		Request:           []byte(`{"model":"m","metadata":{"user_id":"sess-1"},"messages":[{"role":"user","content":"hello"}]}`),
		RequestComplete:   true,
		Response:          []byte(`{"id":"` + id + `","type":"message"}`),
		ResponseComplete:  true,
		ContentType:       "application/json",
		UpstreamRequestID: id,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.spool.Write(env); err != nil {
		t.Fatal(err)
	}
}

// writePendingBytes puts bytes where the pending file goes, for the
// cases that state what no current build writes: the shape an earlier
// build left behind, or bytes that cannot be read back at all.
func writePendingBytes(t *testing.T, dir string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pending.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func uploadedBatchID(t *testing.T, r fakeplatform.Request) string {
	t.Helper()
	return uploadedIndex(t, r).BatchID
}

func TestUnforcedFlushBelowThresholdsLeavesTheSpoolAlone(t *testing.T) {
	f := newFixture(t)
	f.storeRawcall(t, "req-1", time.Now().UTC())

	res, err := f.uploader.Flush(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != upload.BelowThreshold {
		t.Fatalf("outcome = %q, want %q", res.Outcome, upload.BelowThreshold)
	}
	if got := len(f.server.Requests()); got != 0 {
		t.Errorf("service saw %d requests, want 0", got)
	}
	if f.spool.Usage() == 0 {
		t.Error("spool was drained below threshold")
	}
}

func TestForcedFlushUploadsAndDeletesAcknowledgedRecords(t *testing.T) {
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC())
	f.storeRawcall(t, "req-2", time.Now().UTC())

	res, err := f.uploader.Flush(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != upload.Uploaded || res.Batches != 1 || res.Records != 2 {
		t.Fatalf("result = %+v", res)
	}
	if res.Disposition != upload.Ack {
		t.Errorf("disposition = %q, want %q", res.Disposition, upload.Ack)
	}
	if usage := f.spool.Usage(); usage != 0 {
		t.Errorf("spool usage after acknowledgement = %d, want 0", usage)
	}
	reqs := f.server.Requests()
	if len(reqs) != 1 {
		t.Fatalf("service saw %d requests", len(reqs))
	}
	if got := reqs[0].Header.Get("Authorization"); got != "Bearer dev-tok-fake" {
		t.Errorf("authorization = %q", got)
	}
	st := upload.LoadState(f.dir)
	if st.LastUpload == nil || st.LastUpload.Records != 2 {
		t.Errorf("state after upload = %+v", st)
	}
	if st.LastError != "" {
		t.Errorf("state carries an error after success: %q", st.LastError)
	}
}

func TestFlushWithoutADeviceTokenPauses(t *testing.T) {
	f := newFixture(t)
	f.token = ""
	f.storeRawcall(t, "req-1", time.Now().UTC())

	res, err := f.uploader.Flush(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != upload.Paused {
		t.Fatalf("outcome = %q, want %q", res.Outcome, upload.Paused)
	}
	if got := len(f.server.Requests()); got != 0 {
		t.Errorf("service saw %d requests while signed out", got)
	}
	if f.spool.Usage() == 0 {
		t.Error("spool was drained while signed out")
	}
}

func TestEmptySpoolFlushesToNothing(t *testing.T) {
	f := newFixture(t)
	res, err := f.uploader.Flush(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != upload.Empty || len(f.server.Requests()) != 0 {
		t.Fatalf("result = %+v with %d requests", res, len(f.server.Requests()))
	}
}

func TestAgedRecordsTriggerAnUnforcedFlush(t *testing.T) {
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC().Add(-25*time.Hour))

	res, err := f.uploader.Flush(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != upload.Uploaded {
		t.Fatalf("outcome = %q, want %q", res.Outcome, upload.Uploaded)
	}
}

func TestFailedUploadKeepsRecordsAndRetriesUnderTheSameBatchID(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.JSON(503, map[string]any{"error": "down"}))
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC())
	usageBefore := f.spool.Usage()

	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("first flush against a failing service did not error")
	}
	if f.spool.Usage() != usageBefore {
		t.Fatal("failed upload changed the spool")
	}
	if st := upload.LoadState(f.dir); st.LastError == "" {
		t.Error("failed attempt left no error in state")
	}

	res, err := f.uploader.Flush(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != upload.Uploaded {
		t.Fatalf("second flush = %+v", res)
	}
	reqs := f.server.Requests()
	if len(reqs) != 2 {
		t.Fatalf("service saw %d requests, want 2", len(reqs))
	}
	first, second := uploadedBatchID(t, reqs[0]), uploadedBatchID(t, reqs[1])
	if first == "" || first != second {
		t.Fatalf("retry batch id = %q, first attempt used %q; they must match", second, first)
	}
	if f.spool.Usage() != 0 {
		t.Error("acknowledged records were not deleted")
	}
}

func TestAnAckNamingAnotherBatchIsNotTrusted(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.JSON(200, map[string]any{"batch_id": "b-not-ours"}))
	f.storeRawcall(t, "req-1", time.Now().UTC())
	usageBefore := f.spool.Usage()

	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("mismatched acknowledgement was accepted")
	}
	if f.spool.Usage() != usageBefore {
		t.Error("mismatched acknowledgement cost spool records")
	}
}

func TestHandshakeTunesThresholdsQuotaAndSurfaces(t *testing.T) {
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{
		MinClientVersion: "2.0.0",
		FlushBytes:       1,
		FlushAgeSeconds:  86400,
		SpoolQuotaBytes:  1 << 20,
		Notice:           "an upgrade is available",
	}))
	f.storeRawcall(t, "req-1", time.Now().UTC())
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}

	h := upload.LoadHandshake(f.dir)
	if h.MinClientVersion != "2.0.0" || h.Notice != "an upgrade is available" {
		t.Errorf("persisted handshake = %+v", h)
	}
	if got := f.spool.Quota(); got != 1<<20 {
		t.Errorf("spool quota after handshake = %d, want %d", got, 1<<20)
	}

	// The one-byte flush threshold now makes any fresh record enough for
	// an unforced flush.
	f.storeRawcall(t, "req-2", time.Now().UTC())
	res, err := f.uploader.Flush(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != upload.Uploaded {
		t.Fatalf("unforced flush under handshake thresholds = %+v", res)
	}
}

func TestADrainSplitsIntoBoundedBatches(t *testing.T) {
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{FlushBytes: 1}))
	f.storeRawcall(t, "req-1", time.Now().UTC())
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"req-2", "req-3", "req-4"} {
		f.storeRawcall(t, id, time.Now().UTC())
	}
	res, err := f.uploader.Flush(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Batches != 3 || res.Records != 3 {
		t.Fatalf("result = %+v, want one record per one-byte-capped batch", res)
	}
	if f.spool.Usage() != 0 {
		t.Error("drain left records behind")
	}
}

func TestAPendingBatchWhoseRecordsWereWithdrawnIsReleased(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.JSON(503, map[string]any{"error": "down"}))
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC())

	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("first flush against a failing service did not error")
	}
	if _, err := f.spool.DeleteWhere(func(string) bool { return true }); err != nil {
		t.Fatal(err)
	}

	res, err := f.uploader.Flush(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != upload.Empty {
		t.Fatalf("flush after withdrawal = %+v", res)
	}
	if got := len(f.server.Requests()); got != 1 {
		t.Errorf("service saw %d requests, want only the failed attempt", got)
	}
}

func TestBatchesCarryRunMetadata(t *testing.T) {
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC())
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}

	parts, err := fakeplatform.Parts(f.server.Requests()[0])
	if err != nil {
		t.Fatal(err)
	}
	var env struct {
		Run struct {
			RecordedToday int `json:"recorded_today"`
		} `json:"run"`
	}
	if err := json.Unmarshal(parts["batch"], &env); err != nil {
		t.Fatal(err)
	}
	if env.Run.RecordedToday != 5 {
		t.Errorf("run metadata = %+v", env.Run)
	}
}

func TestATokenSourceFailureStopsTheFlush(t *testing.T) {
	f := newFixture(t)
	broken, err := upload.New(upload.Deps{
		Spool:       f.spool,
		Service:     platform.New(f.server.URL(), "test"),
		DeviceToken: func() (string, error) { return "", errors.New("keyring unavailable") },
		Version:     "1.0.0",
		Dir:         f.dir,
		RejectedDir: f.rejected,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.storeRawcall(t, "req-1", time.Now().UTC())
	if _, err := broken.Flush(t.Context(), true); err == nil || !strings.Contains(err.Error(), "keyring unavailable") {
		t.Fatalf("flush error = %v, want the token source failure", err)
	}
}

func TestNewRejectsMissingWiring(t *testing.T) {
	if _, err := upload.New(upload.Deps{}); err == nil {
		t.Fatal("an uploader without wiring was built")
	}
}

func TestCloseRunsAFinalFlushAndThenRefusesToFlush(t *testing.T) {
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC().Add(-25*time.Hour))

	if err := f.uploader.Close(t.Context(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if f.spool.Usage() != 0 {
		t.Error("the final flush left aged records in the spool")
	}
	if f.uploadCount() != 1 {
		t.Fatalf("service saw %d requests, want 1", f.uploadCount())
	}

	f.storeRawcall(t, "req-2", time.Now().UTC())
	if _, err := f.uploader.Flush(t.Context(), true); !errors.Is(err, upload.ErrClosed) {
		t.Fatalf("flush after close = %v, want ErrClosed", err)
	}
	if err := f.uploader.Close(t.Context(), time.Minute); err != nil {
		t.Errorf("second close = %v, want nil", err)
	}
	if f.uploadCount() != 1 {
		t.Errorf("service saw %d requests after close, want still 1", f.uploadCount())
	}
	if f.spool.Usage() == 0 {
		t.Error("a record stored after close was deleted")
	}
}

func TestCloseUploadsRecordsBelowTheUploadThresholds(t *testing.T) {
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC())

	if err := f.uploader.Close(t.Context(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if f.uploadCount() != 1 {
		t.Fatalf("service saw %d requests, want 1", f.uploadCount())
	}
	if f.spool.Usage() != 0 {
		t.Error("the final flush left a below-threshold record in the spool")
	}
}

func TestCloseDoesNotUploadPastARefusal(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.JSON(401, map[string]any{"error": "token revoked"}))
	f.storeRawcall(t, "req-1", time.Now().UTC())

	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("the refusal did not surface as an error")
	}
	before := f.uploadCount()

	if err := f.uploader.Close(t.Context(), time.Minute); err != nil {
		t.Fatalf("close after a refusal = %v", err)
	}
	if got := f.uploadCount(); got != before {
		t.Errorf("close made %d more attempts at a service that refused this device's credential, want 0", got-before)
	}
	if f.spool.Usage() == 0 {
		t.Error("close deleted records the service never acknowledged")
	}
}

func TestCloseAbandonsAnUploadThatOutlastsItsBudget(t *testing.T) {
	f := newFixture(t)
	released := make(chan struct{})
	t.Cleanup(func() { close(released) })
	f.server.StubFunc("POST", "/v1/batches", func(fakeplatform.Request) fakeplatform.Response {
		select {
		case <-released:
		case <-time.After(10 * time.Second):
		}
		return fakeplatform.JSON(200, map[string]any{"batch_id": "never-acknowledged"})
	})
	f.storeRawcall(t, "req-1", time.Now().UTC().Add(-25*time.Hour))

	const budget = 200 * time.Millisecond
	start := time.Now()
	err := f.uploader.Close(t.Context(), budget)
	spent := time.Since(start)

	if spent > 30*budget {
		t.Errorf("close ran %s on a %s budget, want the upload abandoned when the budget ran out", spent, budget)
	}
	if err == nil {
		t.Error("close = nil, want the abandoned upload reported")
	}
	if f.spool.Usage() == 0 {
		t.Error("the abandoned upload's records left the spool")
	}
	if _, err := os.Stat(filepath.Join(f.dir, "pending.json")); err != nil {
		t.Errorf("the abandoned batch left no pending record for the next flusher: %v", err)
	}
}

func TestCloseStopsARunningFlushAtItsNextBatchBoundary(t *testing.T) {
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{FlushBytes: 1}))
	f.storeRawcall(t, "req-seed", time.Now().UTC())
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}

	const backlog = 12
	var answered atomic.Int32
	f.server.StubFunc("POST", "/v1/batches", func(r fakeplatform.Request) fakeplatform.Response {
		if answered.Add(1) <= 2 {
			time.Sleep(300 * time.Millisecond)
		}
		return fakeplatform.Acknowledges(platform.Handshake{FlushBytes: 1})(r)
	})
	for i := range backlog {
		f.storeRawcall(t, fmt.Sprintf("req-%02d", i), time.Now().UTC().Add(-25*time.Hour))
	}
	running := f.flushInBackground(t)
	f.waitForUploads(t, 2)

	start := time.Now()
	err := f.uploader.Close(t.Context(), 10*time.Second)
	spent := time.Since(start)
	if err != nil {
		t.Fatalf("close = %v", err)
	}
	got := running.wait(t)
	if got.err != nil {
		t.Errorf("the flush that was running = %v, want it ended as a regular flush", got.err)
	}
	if got.res.Outcome != upload.Uploaded || got.res.Batches == 0 {
		t.Errorf("the flush that was running = %+v, want the batches it acknowledged reported", got.res)
	}
	if got.res.Batches >= backlog {
		t.Errorf("the flush that was running acknowledged %d of %d batches, want it stopped at a batch boundary once Close was asked", got.res.Batches, backlog)
	}
	if spent > 5*time.Second {
		t.Errorf("close ran %s, want the running flush to yield at its next batch", spent)
	}
	if f.spool.Usage() != 0 {
		t.Error("the final flush left records in the spool")
	}
	if f.uploadCount() != backlog+1 {
		t.Errorf("service saw %d requests, want %d", f.uploadCount(), backlog+1)
	}
	if held := upload.LoadStandings(f.dir, "1.0.0", f.now); len(held) != 0 {
		t.Errorf("standings after close = %+v, want none", held)
	}
}

func TestCloseCutsOffTheAttemptOfARunningFlushWhenItsBudgetRunsOut(t *testing.T) {
	f := newFixture(t)
	released := make(chan struct{})
	t.Cleanup(func() { close(released) })
	f.server.StubFunc("POST", "/v1/batches", func(fakeplatform.Request) fakeplatform.Response {
		select {
		case <-released:
		case <-time.After(10 * time.Second):
		}
		return fakeplatform.JSON(200, map[string]any{"batch_id": "never-acknowledged"})
	})
	f.storeRawcall(t, "req-1", time.Now().UTC().Add(-25*time.Hour))
	running := f.flushInBackground(t)
	f.waitForUploads(t, 1)

	const budget = 200 * time.Millisecond
	start := time.Now()
	err := f.uploader.Close(t.Context(), budget)
	spent := time.Since(start)

	if spent > 30*budget {
		t.Errorf("close ran %s on a %s budget, want the attempt in flight cut off when the budget ran out", spent, budget)
	}
	if err == nil {
		t.Error("close = nil, want the spent budget reported")
	}
	got := running.wait(t)
	if got.err == nil {
		t.Error("the flush that was running = nil, want its cut-off attempt reported")
	}
	if got.res.Outcome != "" {
		t.Errorf("the flush that was running reported outcome %q, want none for an attempt that was cut off", got.res.Outcome)
	}
	if f.uploadCount() != 1 {
		t.Errorf("service saw %d requests, want the one attempt that was cut off and no attempt on the way out", f.uploadCount())
	}
	if f.spool.Usage() == 0 {
		t.Error("the cut-off attempt's records left the spool")
	}
	if _, err := os.Stat(filepath.Join(f.dir, "pending.json")); err != nil {
		t.Errorf("the cut-off batch left no pending record for the next flusher: %v", err)
	}
	if held := upload.LoadStandings(f.dir, "1.0.0", f.now); len(held) != 0 {
		t.Errorf("standings after close = %+v, want a cut-off attempt recorded as no failure", held)
	}
	if st := upload.LoadState(f.dir); st.LastError != "" {
		t.Errorf("state.LastError = %q, want a cut-off attempt recorded as no failure", st.LastError)
	}
}

func TestAFlushCloseStopsBeforeItsFirstBatchReportsTheUploaderClosed(t *testing.T) {
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC())
	reading := make(chan struct{})
	release := make(chan struct{})
	f.readingToken = sync.OnceFunc(func() {
		close(reading)
		<-release
	})

	running := f.flushInBackground(t)
	select {
	case <-reading:
	case <-time.After(10 * time.Second):
		t.Fatal("the flush never read the device token")
	}
	closed := make(chan error, 1)
	go func() { closed <- f.uploader.Close(context.WithoutCancel(t.Context()), 10*time.Second) }()
	waitForClosing(t, f.uploader)
	close(release)

	got := running.wait(t)
	if !errors.Is(got.err, upload.ErrClosed) {
		t.Errorf("the flush Close stopped = %+v, %v, want ErrClosed rather than a report of an empty spool", got.res, got.err)
	}
	if err := <-closed; err != nil {
		t.Fatalf("close = %v", err)
	}
	if f.uploadCount() != 1 {
		t.Errorf("service saw %d requests, want the one batch of the final flush", f.uploadCount())
	}
	if f.spool.Usage() != 0 {
		t.Error("the final flush left records in the spool")
	}
}

// waitForClosing returns once Close has been asked of u: the flush it
// stops reads that mark between its first steps and its first batch.
func waitForClosing(t *testing.T, u *upload.Uploader) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !upload.Closing(u) {
		if time.Now().After(deadline) {
			t.Fatal("Close was never asked")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// flushed is what one forced flush, run on a goroutine of its own,
// returned.
type flushed struct {
	res upload.Result
	err error
	ch  <-chan flushed
}

func (f *fixture) flushInBackground(t *testing.T) flushed {
	t.Helper()
	ch := make(chan flushed, 1)
	go func() {
		res, err := f.uploader.Flush(context.WithoutCancel(t.Context()), true)
		ch <- flushed{res: res, err: err}
	}()
	return flushed{ch: ch}
}

func (r flushed) wait(t *testing.T) flushed {
	t.Helper()
	select {
	case got := <-r.ch:
		return got
	case <-time.After(20 * time.Second):
		t.Fatal("the flush that was running never returned")
		return flushed{}
	}
}

func (f *fixture) waitForUploads(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for f.uploadCount() < n {
		if time.Now().After(deadline) {
			t.Fatalf("service saw %d requests, want %d before the test goes on", f.uploadCount(), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func rejectStub(status int, detail string) fakeplatform.Response {
	return fakeplatform.JSON(status, map[string]any{"error": detail})
}

func (f *fixture) uploadCount() int {
	return len(f.server.Requests())
}

func TestARejectedBatchIsQuarantinedAndUnblocksUploads(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", rejectStub(400, "bad multipart"))
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC())

	_, err := f.uploader.Flush(t.Context(), true)
	if err == nil || !strings.Contains(err.Error(), "moved to") {
		t.Fatalf("flush error = %v, want a rejection notice naming the rejected dir", err)
	}
	if f.spool.Usage() != 0 {
		t.Fatal("rejected records were left in the spool")
	}
	if n := rejectedRecords(t, f.rejected); n != 1 {
		t.Fatalf("rejected store holds %d records, want 1", n)
	}
	st := upload.LoadState(f.dir)
	if st.LastRejected == nil || st.LastRejected.Records != 1 || !strings.Contains(st.LastRejected.Details, "bad multipart") {
		t.Fatalf("state.LastRejected = %+v", st.LastRejected)
	}
	batchDir := filepath.Join(f.rejected, st.LastRejected.BatchID)
	if _, err := os.Stat(filepath.Join(batchDir, "req-1.json")); err != nil {
		t.Errorf("quarantined record missing: %v", err)
	}
	var reason upload.Rejection
	raw, err := os.ReadFile(filepath.Join(batchDir, "reason.json"))
	if err != nil {
		t.Fatalf("reason file missing: %v", err)
	}
	if err := json.Unmarshal(raw, &reason); err != nil || reason.BatchID != st.LastRejected.BatchID {
		t.Errorf("reason = %+v (%v)", reason, err)
	}

	f.storeRawcall(t, "req-2", time.Now().UTC())
	res, err := f.uploader.Flush(t.Context(), true)
	if err != nil || res.Outcome != upload.Uploaded {
		t.Fatalf("flush after quarantine = %+v, %v; the queue must be unblocked", res, err)
	}
	if f.uploadCount() != 2 {
		t.Errorf("service saw %d requests, want 2", f.uploadCount())
	}
}

func TestARejectedBatchIsNotRetriedAutomatically(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", rejectStub(422, "unacceptable"))
	f.storeRawcall(t, "req-1", time.Now().UTC())

	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("rejection did not surface")
	}
	res, err := f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.Empty {
		t.Fatalf("flush after quarantine = %+v, %v", res, err)
	}
	if f.uploadCount() != 1 {
		t.Errorf("service saw %d requests, want only the rejected attempt", f.uploadCount())
	}
}

func TestAClassifiedFailureCarriesItsOutcomeAlongsideTheError(t *testing.T) {
	limited := fakeplatform.JSON(429, map[string]any{})
	limited.Header.Set("Retry-After", "120")
	cases := []struct {
		name        string
		stub        fakeplatform.Response
		disposition upload.Disposition
		want        upload.Outcome
	}{
		{"upgrade required", fakeplatform.Refuses426("9.9.9", ""), upload.PauseUploads, upload.UpgradeRequired},
		{"authorization required", fakeplatform.Refuses451("https://dashboard.example.com/authorization", ""), upload.PauseUploadsAuthorize, upload.AuthorizationRequired},
		{"deferred", limited, upload.RetrySameID, upload.Deferred},
		{"rejected", rejectStub(400, "bad multipart"), upload.Quarantine, upload.Rejected},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.server.Stub("POST", "/v1/batches", tc.stub)
			f.storeRawcall(t, "req-1", time.Now().UTC())

			res, err := f.uploader.Flush(t.Context(), true)
			if err == nil {
				t.Fatal("the refusal did not surface as an error")
			}
			if res.Disposition != tc.disposition {
				t.Errorf("disposition = %q, want %q", res.Disposition, tc.disposition)
			}
			if res.Outcome != tc.want {
				t.Errorf("outcome = %q, want %q", res.Outcome, tc.want)
			}
			if tc.want == upload.UpgradeRequired && res.Standing.MinClientVersion != "9.9.9" {
				t.Errorf("min client version = %q, want it carried with the outcome", res.Standing.MinClientVersion)
			}
			if tc.want == upload.AuthorizationRequired && res.Standing.AuthorizeURL != "https://dashboard.example.com/authorization" {
				t.Errorf("authorize URL = %q, want it carried with the outcome", res.Standing.AuthorizeURL)
			}
		})
	}
}

func TestAnUnclassifiedFailureDefersAutomaticFlushesAndRetriesTheSameBatch(t *testing.T) {
	f := newFixture(t)
	fails := func(status int) func(fakeplatform.Request) fakeplatform.Response {
		return func(fakeplatform.Request) fakeplatform.Response {
			return fakeplatform.JSON(status, map[string]any{"error": "down"})
		}
	}
	acknowledges := fakeplatform.Acknowledges(platform.Handshake{})
	answers := []func(fakeplatform.Request) fakeplatform.Response{fails(503), fails(502), acknowledges, fails(503), acknowledges}
	var asked int
	f.server.StubFunc("POST", "/v1/batches", func(r fakeplatform.Request) fakeplatform.Response {
		asked++
		return answers[min(asked, len(answers))-1](r)
	})
	f.storeRawcall(t, "req-1", f.now)

	res, err := f.uploader.Flush(t.Context(), true)
	if err == nil {
		t.Fatal("the failure did not surface as an error")
	}
	if res.Disposition != upload.RetrySameID {
		t.Errorf("disposition = %q, want %q: a failure of no class is kept and offered again", res.Disposition, upload.RetrySameID)
	}
	if res.Outcome != "" {
		t.Errorf("outcome = %q, want none: the failure is this flush's answer, the pause is for the automatic flushes after it", res.Outcome)
	}
	if !strings.Contains(err.Error(), "503") || !strings.Contains(err.Error(), "waits 1m0s") {
		t.Errorf("flush error = %q, want the answer and the wait named", err)
	}

	res, err = f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.Deferred || res.Standing.Reason != upload.AttemptFailed {
		t.Fatalf("automatic flush right after the failure = %+v, %v, want %q", res, err, upload.Deferred)
	}
	if f.uploadCount() != 1 {
		t.Fatalf("service saw %d requests during the pause, want 1", f.uploadCount())
	}

	f.now = f.now.Add(61 * time.Second)
	if _, err := f.uploader.Flush(t.Context(), false); err == nil || !strings.Contains(err.Error(), "waits 2m0s") {
		t.Fatalf("second failed attempt = %v, want it to surface with a doubled wait", err)
	}
	f.now = f.now.Add(61 * time.Second)
	res, err = f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.Deferred {
		t.Fatalf("flush one minute into the doubled pause = %+v, %v, want %q", res, err, upload.Deferred)
	}
	if f.uploadCount() != 2 {
		t.Fatalf("service saw %d requests, want 2", f.uploadCount())
	}

	f.now = f.now.Add(60 * time.Second)
	res, err = f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.Uploaded {
		t.Fatalf("flush after the doubled pause = %+v, %v", res, err)
	}
	reqs := f.server.Requests()
	if len(reqs) != 3 {
		t.Fatalf("service saw %d requests, want 3", len(reqs))
	}
	first := uploadedBatchID(t, reqs[0])
	for i, r := range reqs[1:] {
		if id := uploadedBatchID(t, r); id != first {
			t.Fatalf("attempt %d used batch id %q, first attempt used %q; they must match", i+2, id, first)
		}
	}
	if f.spool.Usage() != 0 {
		t.Error("acknowledged records were not deleted")
	}

	f.storeRawcall(t, "req-2", f.now)
	if _, err := f.uploader.Flush(t.Context(), true); err == nil || !strings.Contains(err.Error(), "waits 1m0s") {
		t.Fatalf("failure after an acknowledgement = %v, want the wait back at its start", err)
	}
}

func TestAnUnreachableServiceDefersAutomaticFlushes(t *testing.T) {
	f := newFixture(t)
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.serviceURL = "http://" + l.Addr().String()
	l.Close()
	f.uploader = f.newUploader(t)
	f.storeRawcall(t, "req-1", f.now)

	res, err := f.uploader.Flush(t.Context(), true)
	if err == nil || !strings.Contains(err.Error(), "waits 1m0s") {
		t.Fatalf("flush against a closed port = %v, want the failure and the wait named", err)
	}
	if res.Outcome != "" {
		t.Fatalf("result = %+v, want no outcome for the flush that failed", res)
	}
	got := f.standing(upload.AttemptFailed)
	if !got.Held() || !got.NotBefore.Equal(f.now.Add(time.Minute)) {
		t.Fatalf("standing on disk = %+v, want the failed attempt recorded until a minute from now", got)
	}
	if f.standing(upload.TimedOut).Held() {
		t.Error("a refused connection was recorded as an attempt that ran out of time")
	}

	res, err = f.newUploader(t).Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.Deferred {
		t.Fatalf("automatic flush from a fresh process inside the pause = %+v, %v, want %q", res, err, upload.Deferred)
	}
	if f.spool.Usage() == 0 {
		t.Error("a failed attempt touched the spool")
	}
}

func TestAnUpgradeGatePausesAutomaticFlushes(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.Refuses426("9.9.9", ""))
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC())

	if _, err := f.uploader.Flush(t.Context(), true); err == nil || !strings.Contains(err.Error(), "9.9.9") {
		t.Fatalf("426 flush error = %v, want the required version", err)
	}
	if f.spool.Usage() == 0 {
		t.Fatal("data was touched by a version refusal")
	}
	if n := rejectedRecords(t, f.rejected); n != 0 {
		t.Fatal("a version refusal quarantined valid data")
	}
	if got := upload.LoadHandshake(f.dir).MinClientVersion; got != "9.9.9" {
		t.Errorf("persisted min client version = %q", got)
	}

	res, err := f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.UpgradeRequired {
		t.Fatalf("automatic flush under the gate = %+v, %v", res, err)
	}
	if f.uploadCount() != 1 {
		t.Fatalf("automatic flush uploaded despite the gate")
	}

	res, err = f.uploader.Flush(t.Context(), true)
	if err != nil || res.Outcome != upload.Uploaded {
		t.Fatalf("forced flush past the gate = %+v, %v", res, err)
	}
	if res2, err := f.uploader.Flush(t.Context(), false); err != nil || res2.Outcome != upload.Empty {
		t.Fatalf("flush after a success = %+v, %v; the gate must have lifted", res2, err)
	}
}

func TestAnAuthorizationGatePausesAutomaticFlushesWithoutTouchingData(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.Refuses451("https://dashboard.example.com/authorization", ""))
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC())

	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("451 did not surface")
	}
	if f.spool.Usage() == 0 {
		t.Fatal("data was touched by an authorization refusal")
	}
	if n := rejectedRecords(t, f.rejected); n != 0 {
		t.Fatal("an authorization refusal quarantined valid data")
	}

	res, err := f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.AuthorizationRequired {
		t.Fatalf("automatic flush under the gate = %+v, %v", res, err)
	}
	if f.uploadCount() != 1 {
		t.Fatal("automatic flush uploaded despite the gate")
	}

	// Forcing is the recovery path: the user authorizes in a browser and
	// nothing on this machine changes, so without it they would wait out
	// a flush cycle for uploads that could go now.
	res, err = f.uploader.Flush(t.Context(), true)
	if err != nil || res.Outcome != upload.Uploaded {
		t.Fatalf("forced flush past the gate = %+v, %v", res, err)
	}
	if res2, err := f.uploader.Flush(t.Context(), false); err != nil || res2.Outcome != upload.Empty {
		t.Fatalf("flush after a success = %+v, %v; the gate must have lifted", res2, err)
	}
	if f.standing(upload.AuthorizationGate).Held() {
		t.Error("the persisted refusal outlived the acknowledgement that answered it")
	}
}

func TestAnAuthorizationRefusalIsRememberedAcrossProcesses(t *testing.T) {
	const said = "Your data authorization is not complete."
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.Refuses451("https://dashboard.example.com/authorization", said))
	f.storeRawcall(t, "req-1", f.now)

	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("451 did not surface")
	}
	got := f.standing(upload.AuthorizationGate)
	if !got.Held() || got.AuthorizeURL != "https://dashboard.example.com/authorization" || got.Message != said {
		t.Fatalf("persisted standing = %+v", got)
	}
}

func TestAnAuthorizationRefusalWithNoDetailIsStillRemembered(t *testing.T) {
	// The refusal itself is what status and doctor must report. A service
	// that named neither a URL nor a message has still stopped uploads,
	// and reading that back as "nothing is wrong" would leave the user
	// with a silent uploader and no reason for it.
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.Refuses451("", ""))
	f.storeRawcall(t, "req-1", f.now)

	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("451 did not surface")
	}
	if got := f.standing(upload.AuthorizationGate); !got.Held() {
		t.Fatalf("persisted notice = %+v, want the refusal recorded", got)
	}
}

func TestTheTwoRefusalsDoNotEraseEachOther(t *testing.T) {
	// An old build whose account is also unauthorized holds both at once.
	// Sharing one record would let status and doctor name only the last
	// one seen, sending the user to fix half of what is wrong.
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.Refuses451("https://dashboard.example.com/authorization", ""))
	f.server.Stub("POST", "/v1/batches", fakeplatform.Refuses426("9.9.9", "please upgrade"))
	f.storeRawcall(t, "req-1", f.now)

	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("451 did not surface")
	}
	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("426 did not surface")
	}
	if got := f.standing(upload.VersionGate).Message; got != "please upgrade" {
		t.Errorf("persisted upgrade message = %q", got)
	}
	if got := f.standing(upload.AuthorizationGate); !got.Held() {
		t.Errorf("the authorization refusal = %+v, want it still recorded", got)
	}
	if got := upload.LoadHandshake(f.dir).MinClientVersion; got != "9.9.9" {
		t.Errorf("persisted min client version = %q", got)
	}
}

func TestAVersionRefusalRelaysWhatTheServiceSaid(t *testing.T) {
	// A required version alone tells the user they are behind; the
	// service's own sentence tells them why and by when, which is the
	// part no local wording can supply.
	const said = "Upload format 0.1.x is retired on 2026-09-01."
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.Refuses426("9.9.9", said))
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", f.now)

	res, err := f.uploader.Flush(t.Context(), true)
	if err == nil {
		t.Fatal("426 did not surface")
	}
	if res.Standing.Message != said {
		t.Errorf("upgrade message on the refusal = %q, want %q", res.Standing.Message, said)
	}
	if got := f.standing(upload.VersionGate).Message; got != said {
		t.Errorf("persisted upgrade message = %q, want %q", got, said)
	}

	// A later process — status, doctor — reads the message from disk;
	// so does the gate that answers without asking the service again.
	res, err = f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.UpgradeRequired {
		t.Fatalf("gated flush = %+v, %v", res, err)
	}
	if res.Standing.Message != said {
		t.Errorf("gated flush message = %q, want the service's words repeated", res.Standing.Message)
	}

	// An acknowledged upload is the service accepting this version, so
	// the refusal it once made is no longer true and must stop showing.
	res, err = f.uploader.Flush(t.Context(), true)
	if err != nil || res.Outcome != upload.Uploaded {
		t.Fatalf("forced flush past the gate = %+v, %v", res, err)
	}
	if res.Standing.Message != "" {
		t.Errorf("message after a success = %q, want none", res.Standing.Message)
	}
	if got := f.standing(upload.VersionGate).Message; got != "" {
		t.Errorf("persisted message after a success = %q, want none", got)
	}
}

func TestAVersionRefusalWithoutWordsPersistsNone(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.Refuses426("9.9.9", ""))
	f.storeRawcall(t, "req-1", f.now)

	res, _ := f.uploader.Flush(t.Context(), true)
	if res.Standing.MinClientVersion != "9.9.9" {
		t.Fatalf("refusal = %+v, want the required version", res)
	}
	if res.Standing.Message != "" || f.standing(upload.VersionGate).Message != "" {
		t.Errorf("a silent refusal produced words: %q / %q", res.Standing.Message, f.standing(upload.VersionGate).Message)
	}
}

func TestAServiceMessageOnDiskCannotDrawOnTheTerminal(t *testing.T) {
	// The message is service-controlled text that a later process
	// prints beside our own lines. It is disarmed on the way in and on
	// the way out, so a file edited between the two still cannot forge
	// a line of our output.
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.Refuses426("9.9.9", "upgrade now\rtrajector: everything is fine"))
	f.storeRawcall(t, "req-1", f.now)

	res, _ := f.uploader.Flush(t.Context(), true)
	for _, got := range []string{res.Standing.Message, f.standing(upload.VersionGate).Message} {
		if strings.ContainsAny(got, "\r\n\x1b") {
			t.Errorf("relayed message = %q, want the terminal control runes gone", got)
		}
		if !strings.Contains(got, "upgrade now") {
			t.Errorf("relayed message = %q, want the words kept", got)
		}
	}
}

func TestUpgradeMessageIsAbsentBeforeAnyRefusal(t *testing.T) {
	f := newFixture(t)
	if got := f.standing(upload.VersionGate).Message; got != "" {
		t.Errorf("upgrade message with no handshake on disk = %q, want none", got)
	}
}

func TestRateLimitingDefersAutomaticFlushes(t *testing.T) {
	f := newFixture(t)
	limited := fakeplatform.JSON(429, map[string]any{})
	limited.Header.Set("Retry-After", "120")
	f.server.Stub("POST", "/v1/batches", limited)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC().Add(-25*time.Hour))

	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("429 did not surface")
	}
	res, err := f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.Deferred {
		t.Fatalf("automatic flush during the pause = %+v, %v", res, err)
	}
	if f.uploadCount() != 1 {
		t.Fatal("automatic flush uploaded during the pause")
	}

	f.now = f.now.Add(121 * time.Second)
	res, err = f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.Uploaded {
		t.Fatalf("flush after the pause = %+v, %v", res, err)
	}
}

func TestAForcedFlushIgnoresTheRateLimitPause(t *testing.T) {
	f := newFixture(t)
	limited := fakeplatform.JSON(429, map[string]any{})
	limited.Header.Set("Retry-After", "3600")
	f.server.Stub("POST", "/v1/batches", limited)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC())

	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("429 did not surface")
	}
	res, err := f.uploader.Flush(t.Context(), true)
	if err != nil || res.Outcome != upload.Uploaded {
		t.Fatalf("forced flush during the pause = %+v, %v", res, err)
	}
}

func TestTheRetryAfterPauseIsCapped(t *testing.T) {
	f := newFixture(t)
	limited := fakeplatform.JSON(429, map[string]any{})
	limited.Header.Set("Retry-After", "86400")
	f.server.Stub("POST", "/v1/batches", limited)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC().Add(-25*time.Hour))

	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("429 did not surface")
	}
	f.now = f.now.Add(time.Hour + time.Second)
	res, err := f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.Uploaded {
		t.Fatalf("flush an hour into a day-long pause = %+v, %v; the cap must apply", res, err)
	}
}

func TestARateLimitWithoutRetryAfterDefersAutomaticFlushes(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.JSON(429, map[string]any{}))
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC().Add(-25*time.Hour))

	res, err := f.uploader.Flush(t.Context(), true)
	if err == nil {
		t.Fatal("429 did not surface")
	}
	if res.Outcome != upload.Deferred {
		t.Fatalf("outcome = %q, want %q", res.Outcome, upload.Deferred)
	}
	if !strings.Contains(err.Error(), "wait") {
		t.Errorf("flush error = %q, want the default pause named", err)
	}

	f.now = f.now.Add(4 * time.Minute)
	res, err = f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.Deferred {
		t.Fatalf("automatic flush four minutes into the pause = %+v, %v", res, err)
	}
	if f.uploadCount() != 1 {
		t.Fatalf("service saw %d requests during the pause, want 1", f.uploadCount())
	}

	f.now = f.now.Add(time.Minute + time.Second)
	res, err = f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.Uploaded {
		t.Fatalf("flush after the pause = %+v, %v", res, err)
	}
}

func TestAnAckOmittingASettingLeavesTheStoredValueAlone(t *testing.T) {
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{
		MinClientVersion: "1.5.0",
		FlushBytes:       1,
		FlushAgeSeconds:  3600,
		SpoolQuotaBytes:  1 << 20,
		Notice:           "an upgrade is available",
	}))
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{SpoolQuotaBytes: 2 << 20}))
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	want := platform.Handshake{
		MinClientVersion: "1.5.0",
		FlushBytes:       1,
		FlushAgeSeconds:  3600,
		SpoolQuotaBytes:  2 << 20,
		Notice:           "an upgrade is available",
	}

	f.storeRawcall(t, "req-1", time.Now().UTC())
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	f.storeRawcall(t, "req-2", time.Now().UTC())
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if h := upload.LoadHandshake(f.dir); h != want {
		t.Errorf("handshake after a quota-only ack = %+v, want %+v", h, want)
	}
	if got := f.spool.Quota(); got != 2<<20 {
		t.Errorf("spool quota after a quota-only ack = %d, want %d", got, 2<<20)
	}

	f.storeRawcall(t, "req-3", time.Now().UTC())
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if h := upload.LoadHandshake(f.dir); h != want {
		t.Errorf("handshake after an empty ack = %+v, want %+v", h, want)
	}
	if got := f.spool.Quota(); got != 2<<20 {
		t.Errorf("spool quota after an empty ack = %d, want %d", got, 2<<20)
	}
}

func TestAnAckClearingTheNoticeRemovesOnlyTheStoredNotice(t *testing.T) {
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{
		MinClientVersion: "1.5.0",
		FlushBytes:       1,
		SpoolQuotaBytes:  1 << 20,
		Notice:           "complete the form at https://example.com/form",
	}))
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{ClearsNotice: true}))

	f.storeRawcall(t, "req-1", time.Now().UTC())
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	f.storeRawcall(t, "req-2", time.Now().UTC())
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}

	want := platform.Handshake{
		MinClientVersion: "1.5.0",
		FlushBytes:       1,
		SpoolQuotaBytes:  1 << 20,
	}
	if h := upload.LoadHandshake(f.dir); h != want {
		t.Errorf("handshake after an ack clearing the notice = %+v, want %+v", h, want)
	}
}

func TestAVersionRefusalPreservesTheRestOfTheStoredHandshake(t *testing.T) {
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{
		FlushBytes:      1,
		SpoolQuotaBytes: 1 << 20,
		Notice:          "an upgrade is available",
		BlockRefs:       true,
		BlockRefsEpoch:  "0",
	}))
	f.server.Stub("POST", "/v1/batches", fakeplatform.Refuses426("9.9.9", ""))

	f.storeRawcall(t, "req-1", time.Now().UTC())
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	f.storeRawcall(t, "req-2", time.Now().UTC())
	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("426 did not surface")
	}

	want := platform.Handshake{
		MinClientVersion: "9.9.9",
		FlushBytes:       1,
		SpoolQuotaBytes:  1 << 20,
		Notice:           "an upgrade is available",
		BlockRefs:        true,
		BlockRefsEpoch:   "0",
	}
	if h := upload.LoadHandshake(f.dir); h != want {
		t.Errorf("handshake after the version refusal = %+v, want %+v", h, want)
	}
}

func timeoutStub() fakeplatform.Response {
	return fakeplatform.JSON(408, map[string]any{})
}

func TestConsecutiveTimeoutsBackOffAndRetryTheSameBatch(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", timeoutStub())
	f.server.Stub("POST", "/v1/batches", timeoutStub())
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC())

	_, err := f.uploader.Flush(t.Context(), true)
	if err == nil {
		t.Fatal("timed-out upload did not surface")
	}
	msg := err.Error()
	if !strings.Contains(msg, "B)") || !strings.Contains(msg, "waits") {
		t.Fatalf("flush error = %q, want the batch size and the retry plan", msg)
	}
	if strings.Contains(msg, "context deadline exceeded") {
		t.Fatalf("flush error = %q surfaces a bare deadline", msg)
	}
	if st := upload.LoadState(f.dir); !strings.Contains(st.LastError, "B)") {
		t.Errorf("state.LastError = %q, want the batch size", st.LastError)
	}

	res, err := f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.Deferred {
		t.Fatalf("automatic flush right after a timeout = %+v, %v, want %q", res, err, upload.Deferred)
	}
	if f.uploadCount() != 1 {
		t.Fatalf("service saw %d requests during the pause, want 1", f.uploadCount())
	}

	f.now = f.now.Add(61 * time.Second)
	if _, err := f.uploader.Flush(t.Context(), false); err == nil {
		t.Fatal("second timed-out attempt did not surface")
	}
	if f.uploadCount() != 2 {
		t.Fatalf("service saw %d requests after the pause, want 2", f.uploadCount())
	}

	f.now = f.now.Add(61 * time.Second)
	res, err = f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.Deferred {
		t.Fatalf("flush one minute into a doubled pause = %+v, %v, want %q", res, err, upload.Deferred)
	}

	f.now = f.now.Add(60 * time.Second)
	res, err = f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.Uploaded {
		t.Fatalf("flush after the doubled pause = %+v, %v", res, err)
	}
	reqs := f.server.Requests()
	if len(reqs) != 3 {
		t.Fatalf("service saw %d requests, want 3", len(reqs))
	}
	first := uploadedBatchID(t, reqs[0])
	for i, r := range reqs[1:] {
		if id := uploadedBatchID(t, r); id != first {
			t.Fatalf("attempt %d used batch id %q, first attempt used %q; they must match", i+2, id, first)
		}
	}
	if f.spool.Usage() != 0 {
		t.Error("acknowledged records were not deleted")
	}
}

func TestAnAcknowledgedUploadResetsTheTimeoutEscalation(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", timeoutStub())
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.server.Stub("POST", "/v1/batches", timeoutStub())
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC())

	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("timed-out upload did not surface")
	}
	res, err := f.uploader.Flush(t.Context(), true)
	if err != nil || res.Outcome != upload.Uploaded {
		t.Fatalf("forced flush during the timeout pause = %+v, %v; force must not wait", res, err)
	}

	f.storeRawcall(t, "req-2", time.Now().UTC())
	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("timed-out upload after a success did not surface")
	}
	f.now = f.now.Add(61 * time.Second)
	res, err = f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.Uploaded {
		t.Fatalf("flush a minute after a fresh timeout = %+v, %v; the pause must restart from its base", res, err)
	}
}

func TestPurgeRejectedRemovesOnlyThatProject(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", rejectStub(400, "nope"))
	f.storeRawcall(t, "req-1", time.Now().UTC())
	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("rejection did not surface")
	}

	if n, err := upload.PurgeRejected(f.rejected, "hash-other"); err != nil || n != 0 {
		t.Fatalf("purging another project = %d, %v", n, err)
	}
	if n := rejectedRecords(t, f.rejected); n != 1 {
		t.Fatal("another project's purge touched the record")
	}

	if n, err := upload.PurgeRejected(f.rejected, "hash-p1"); err != nil || n != 1 {
		t.Fatalf("purging the project = %d, %v", n, err)
	}
	if n := rejectedRecords(t, f.rejected); n != 0 {
		t.Fatal("the record survived its project's purge")
	}
	entries, err := os.ReadDir(f.rejected)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("emptied batch directory was kept: %v", entries)
	}
}

func TestARefusedCredentialStopsAutomaticFlushesAndIsNotASignedOutDevice(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.JSON(401, map[string]any{"error": "token revoked"}))
	f.storeRawcall(t, "req-1", time.Now().UTC())

	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("the refusal did not surface as an error")
	}
	if f.spool.Usage() == 0 {
		t.Fatal("a credential refusal touched the data")
	}
	if n := rejectedRecords(t, f.rejected); n != 0 {
		t.Fatal("a credential refusal quarantined valid data")
	}
	before := f.uploadCount()

	res, err := f.uploader.Flush(t.Context(), false)
	if err != nil {
		t.Fatalf("automatic flush after a 401 = %v", err)
	}
	if got := f.uploadCount(); got != before {
		t.Errorf("automatic flush made %d more attempts, want 0", got-before)
	}
	if res.Outcome != upload.Paused || res.Standing.Reason != upload.CredentialRefused {
		t.Errorf("outcome, standing = %q, %q; want %q, %q", res.Outcome, res.Standing.Reason, upload.Paused, upload.CredentialRefused)
	}
	held := upload.LoadStandings(f.dir, "1.0.0", f.now)
	if len(held) != 1 || held[0].Reason != upload.CredentialRefused {
		t.Fatalf("standings on disk = %v, want the refused credential reported", held)
	}
	if held[0].Since.IsZero() {
		t.Error("the recorded credential refusal names no time it started")
	}
}

func TestPairingAgainAfterARefusedCredentialResumesTheNextAutomaticFlush(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.JSON(401, map[string]any{"error": "token revoked"}))
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC())
	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("the refusal did not surface as an error")
	}

	f.token = "dev-tok-fake-2"

	res, err := f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.Uploaded || res.Records != 1 {
		t.Fatalf("automatic flush under the new pairing = %+v, %v; want the waiting record uploaded", res, err)
	}
}

func TestPairingAgainAfterARefusedAccountResumesTheNextAutomaticFlush(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.RefusesAccount("participation_ended", ""))
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", f.now)
	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("the refusal did not surface as an error")
	}

	f.token = "dev-tok-fake-2"

	res, err := f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.Uploaded || res.Records != 1 {
		t.Fatalf("automatic flush under the new pairing = %+v, %v; want the waiting record uploaded", res, err)
	}
}

func TestPairingAgainClearsTheRecordedAccountRefusal(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.RefusesAccount("account_suspended", ""))
	f.storeRawcall(t, "req-1", f.now)
	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("the refusal did not surface as an error")
	}

	if err := upload.ClearAccountRefusal(f.dir); err != nil {
		t.Fatalf("clearing the account refusal: %v", err)
	}
	if got := f.standing(upload.AccountRefused); got.Held() {
		t.Errorf("standing after pairing again = %+v, want none", got)
	}
}

func TestARefusedEndpointKeepsTheBatchAndStopsAutomaticFlushes(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.JSON(403, map[string]any{"error": "forbidden"}))
	f.storeRawcall(t, "req-1", time.Now().UTC())

	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("the refusal did not surface as an error")
	}
	if n := rejectedRecords(t, f.rejected); n != 0 {
		t.Fatalf("a refused-access answer quarantined %d valid rawcall(s)", n)
	}
	if f.spool.Usage() == 0 {
		t.Fatal("the batch left the spool over a refusal that said nothing about it")
	}
	before := f.uploadCount()

	res, err := f.uploader.Flush(t.Context(), false)
	if err != nil {
		t.Fatalf("automatic flush after a 403 = %v", err)
	}
	if got := f.uploadCount(); got != before {
		t.Errorf("automatic flush made %d more attempts, want 0", got-before)
	}
	if res.Outcome != upload.Deferred || res.Standing.Reason != upload.AccessRefused {
		t.Errorf("outcome, standing = %q, %q; want %q, %q", res.Outcome, res.Standing.Reason, upload.Deferred, upload.AccessRefused)
	}
	held := upload.LoadStandings(f.dir, "1.0.0", f.now)
	if len(held) != 1 || held[0].Reason != upload.AccessRefused {
		t.Fatalf("standings on disk = %v, want the refused access reported", held)
	}
	if want := f.now.Add(time.Minute); !held[0].NotBefore.Equal(want) {
		t.Errorf("next try at %s, want %s", held[0].NotBefore, want)
	}
}

func TestARefusedAccountPausesAutomaticFlushesWithoutTouchingData(t *testing.T) {
	for _, code := range []string{"account_suspended", "participation_ended", "account_pending_approval"} {
		t.Run(code, func(t *testing.T) {
			const said = "This account does not take part in uploads at the moment."
			f := newFixture(t)
			f.server.Stub("POST", "/v1/batches", fakeplatform.RefusesAccount(code, said))
			f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
			f.storeRawcall(t, "req-1", f.now)

			res, err := f.uploader.Flush(t.Context(), true)
			if err == nil {
				t.Fatal("the refusal did not surface as an error")
			}
			if res.Outcome != upload.Paused || res.Standing.Reason != upload.AccountRefused || res.Standing.Message != said {
				t.Fatalf("refused flush = %+v, want paused on the refused account with the service's words", res)
			}
			if f.spool.Usage() == 0 {
				t.Fatal("the batch left the spool over a refusal that said nothing about it")
			}
			if n := rejectedRecords(t, f.rejected); n != 0 {
				t.Fatalf("an account refusal quarantined %d valid rawcall(s)", n)
			}

			f.now = f.now.Add(24 * time.Hour)
			res, err = f.uploader.Flush(t.Context(), false)
			if err != nil || res.Outcome != upload.Paused || res.Standing.Reason != upload.AccountRefused || res.Standing.Message != said {
				t.Fatalf("automatic flush a day later = %+v, %v; want it still paused on the refused account", res, err)
			}
			if f.uploadCount() != 1 {
				t.Fatalf("automatic flushes made %d more attempts, want 0", f.uploadCount()-1)
			}

			res, err = f.uploader.Flush(t.Context(), true)
			if err != nil || res.Outcome != upload.Uploaded {
				t.Fatalf("forced flush past the gate = %+v, %v", res, err)
			}
			if res, err := f.uploader.Flush(t.Context(), false); err != nil || res.Outcome != upload.Empty {
				t.Fatalf("flush after a success = %+v, %v; the gate must have lifted", res, err)
			}
			if got := f.standing(upload.AccountRefused); got.Held() {
				t.Errorf("the recorded refusal = %+v, want it gone after the acknowledgement", got)
			}
		})
	}
}

func TestARefusedAccountIsRememberedFromItsFirstRefusal(t *testing.T) {
	const said = "This account does not take part in uploads at the moment."
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.RefusesAccount("account_suspended", "first words"))
	f.server.Stub("POST", "/v1/batches", fakeplatform.RefusesAccount("account_suspended", said))
	f.storeRawcall(t, "req-1", f.now)
	first := f.now

	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("the refusal did not surface as an error")
	}
	f.now = f.now.Add(time.Hour)
	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("the second refusal did not surface as an error")
	}

	f.uploader = f.newUploader(t)
	got := f.standing(upload.AccountRefused)
	if !got.Since.Equal(first) || got.Message != said {
		t.Fatalf("standing after a restart = %+v, want it since %s with the latest words %q", got, first, said)
	}
}

func TestARefusedAccountReplacesWhatEarlierRefusalsLeft(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first fakeplatform.Response
		gone  upload.Reason
	}{
		{"a refused endpoint", fakeplatform.JSON(403, map[string]any{"error": "forbidden"}), upload.AccessRefused},
		{"a refused credential", fakeplatform.JSON(401, map[string]any{"error": "token revoked"}), upload.CredentialRefused},
		{"a step to complete", fakeplatform.Refuses451("https://dashboard.example.com/authorization", ""), upload.AuthorizationGate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.server.Stub("POST", "/v1/batches", tc.first)
			f.server.Stub("POST", "/v1/batches", fakeplatform.RefusesAccount("account_suspended", ""))
			f.storeRawcall(t, "req-1", f.now)

			if _, err := f.uploader.Flush(t.Context(), true); err == nil {
				t.Fatal("the first refusal did not surface as an error")
			}
			if _, err := f.uploader.Flush(t.Context(), true); err == nil {
				t.Fatal("the account refusal did not surface as an error")
			}
			if got := f.standing(tc.gone); got.Held() {
				t.Errorf("standing on disk after the account refusal = %+v, want it gone", got)
			}
			res, err := f.uploader.Flush(t.Context(), false)
			if err != nil || res.Standing.Reason != upload.AccountRefused {
				t.Errorf("automatic flush = %+v, %v; want it paused on the refused account", res, err)
			}
		})
	}
}

func TestALaterRefusalReplacesARefusedAccount(t *testing.T) {
	for _, tc := range []struct {
		name     string
		second   fakeplatform.Response
		standing upload.Reason
		outcome  upload.Outcome
	}{
		{"a step to complete", fakeplatform.Refuses451("https://dashboard.example.com/authorization", ""), upload.AuthorizationGate, upload.AuthorizationRequired},
		{"a refused credential", fakeplatform.JSON(401, map[string]any{"error": "token revoked"}), upload.CredentialRefused, upload.Paused},
		{"a refused endpoint", fakeplatform.JSON(403, map[string]any{"error": "forbidden"}), upload.AccessRefused, upload.Deferred},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.server.Stub("POST", "/v1/batches", fakeplatform.RefusesAccount("participation_ended", ""))
			f.server.Stub("POST", "/v1/batches", tc.second)
			f.storeRawcall(t, "req-1", f.now)

			if _, err := f.uploader.Flush(t.Context(), true); err == nil {
				t.Fatal("the account refusal did not surface as an error")
			}
			if _, err := f.uploader.Flush(t.Context(), true); err == nil {
				t.Fatal("the later refusal did not surface as an error")
			}
			res, err := f.uploader.Flush(t.Context(), false)
			if err != nil || res.Outcome != tc.outcome || res.Standing.Reason != tc.standing {
				t.Errorf("automatic flush = %+v, %v; want %q on %q", res, err, tc.outcome, tc.standing)
			}
			if got := f.standing(upload.AccountRefused); got.Held() {
				t.Errorf("the recorded account refusal = %+v, want it replaced by the later refusal", got)
			}
		})
	}
}

func TestAnAcknowledgedForcedFlushEndsTheRefusedEndpointWait(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.JSON(403, map[string]any{"error": "forbidden"}))
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "req-1", time.Now().UTC())
	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("the refusal did not surface as an error")
	}

	if res, err := f.uploader.Flush(t.Context(), true); err != nil || res.Outcome != upload.Uploaded {
		t.Fatalf("forced flush past the gate = %+v, %v", res, err)
	}

	f.storeRawcall(t, "req-2", time.Now().UTC())
	res, err := f.uploader.Flush(t.Context(), false)
	if err != nil || res.Outcome != upload.BelowThreshold {
		t.Fatalf("automatic flush after the acknowledgement = %+v, %v; want %q", res, err, upload.BelowThreshold)
	}
}

func TestARefusedEndpointWidensItsWaitAndRetriesWhenItExpires(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.JSON(403, map[string]any{"error": "forbidden"}))
	f.storeRawcall(t, "req-1", f.now)

	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("the refusal did not surface as an error")
	}
	for i, want := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute} {
		if got := f.standing(upload.AccessRefused).NotBefore; !got.Equal(f.now.Add(want)) {
			t.Fatalf("refusal %d: next try at %s, want %s after a wait of %s", i+1, got, f.now.Add(want), want)
		}
		before := f.uploadCount()
		if _, err := f.uploader.Flush(t.Context(), false); err != nil {
			t.Fatalf("refusal %d: automatic flush inside the wait = %v", i+1, err)
		}
		if got := f.uploadCount(); got != before {
			t.Fatalf("refusal %d: automatic flush inside the wait made %d more attempts, want 0", i+1, got-before)
		}
		f.now = f.now.Add(want + time.Second)
		if _, err := f.uploader.Flush(t.Context(), false); err == nil {
			t.Fatalf("refusal %d: the automatic flush after the wait did not attempt again", i+1)
		}
		if f.uploadCount() != before+1 {
			t.Fatalf("refusal %d: the wait expired without exactly one new attempt", i+1)
		}
	}
}

func TestARestartWaitsOutTheRecordedRefusalAndThenCountsFromTheStart(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.JSON(403, map[string]any{"error": "forbidden"}))
	f.storeRawcall(t, "req-1", f.now)
	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("the refusal did not surface as an error")
	}
	f.now = f.now.Add(time.Minute + time.Second)
	if _, err := f.uploader.Flush(t.Context(), false); err == nil {
		t.Fatal("the automatic flush after the first wait did not attempt again")
	}
	recorded := f.now.Add(2 * time.Minute)
	if got := f.standing(upload.AccessRefused).NotBefore; !got.Equal(recorded) {
		t.Fatalf("the second refusal waits until %s, want %s", got, recorded)
	}

	f.uploader = f.newUploader(t)
	before := f.uploadCount()
	res, err := f.uploader.Flush(t.Context(), false)
	if err != nil {
		t.Fatalf("automatic flush after a restart = %v", err)
	}
	if got := f.uploadCount(); got != before {
		t.Errorf("the restarted uploader made %d more attempts inside the recorded wait, want 0", got-before)
	}
	if res.Outcome != upload.Deferred || res.Standing.Reason != upload.AccessRefused {
		t.Errorf("outcome, standing = %q, %q; want %q, %q", res.Outcome, res.Standing.Reason, upload.Deferred, upload.AccessRefused)
	}

	f.now = recorded.Add(time.Second)
	if _, err := f.uploader.Flush(t.Context(), false); err == nil {
		t.Fatal("the automatic flush after the recorded wait did not attempt again")
	}
	if got, want := f.standing(upload.AccessRefused).NotBefore, f.now.Add(time.Minute); !got.Equal(want) {
		t.Errorf("the restarted uploader's own first refusal waits until %s, want %s", got, want)
	}
}

func TestARefusedCredentialSurvivesARestartAndIsNeverRetriedOnItsOwn(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.JSON(401, map[string]any{"error": "token revoked"}))
	f.storeRawcall(t, "req-1", f.now)
	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("the refusal did not surface as an error")
	}

	f.uploader = f.newUploader(t)
	f.now = f.now.Add(24 * time.Hour)
	if got := f.standing(upload.CredentialRefused).Reason; got != upload.CredentialRefused {
		t.Errorf("standing after a restart = %q, want the refused credential still reported", got)
	}
}

func TestPairingAgainClearsTheRecordedCredentialRefusal(t *testing.T) {
	f := newFixture(t)
	f.server.Stub("POST", "/v1/batches", fakeplatform.JSON(401, map[string]any{"error": "token revoked"}))
	f.storeRawcall(t, "req-1", f.now)
	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("the refusal did not surface as an error")
	}

	if err := upload.ClearCredentialRefusal(f.dir); err != nil {
		t.Fatalf("clearing the credential refusal: %v", err)
	}
	if got := f.standing(upload.CredentialRefused).Reason; got != upload.Flowing {
		t.Errorf("standing after pairing again = %q, want none", got)
	}
}

func TestAnAcknowledgedUploadClearsBothRecordedAccessRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		reason upload.Reason
	}{
		{"a refused credential", 401, upload.CredentialRefused},
		{"a refused endpoint", 403, upload.AccessRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.server.Stub("POST", "/v1/batches", fakeplatform.JSON(tc.status, map[string]any{"error": "refused"}))
			f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
			f.storeRawcall(t, "req-1", f.now)
			if _, err := f.uploader.Flush(t.Context(), true); err == nil {
				t.Fatal("the refusal did not surface as an error")
			}
			if got := f.standing(tc.reason).Reason; got != tc.reason {
				t.Fatalf("standing after the refusal = %q, want %q", got, tc.reason)
			}

			if _, err := f.uploader.Flush(t.Context(), true); err != nil {
				t.Fatalf("forced flush after the refusal = %v", err)
			}
			if held := upload.LoadStandings(f.dir, "1.0.0", f.now); len(held) != 0 {
				t.Errorf("standings after an acknowledged upload = %v, want none", held)
			}
		})
	}
}

func TestTheLaterRefusalReplacesTheEarlierOne(t *testing.T) {
	for _, tc := range []struct {
		name           string
		first, second  int
		gone, standing upload.Reason
	}{
		{"a refused endpoint after a refused credential", 401, 403, upload.CredentialRefused, upload.AccessRefused},
		{"a refused credential after a refused endpoint", 403, 401, upload.AccessRefused, upload.CredentialRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.server.Stub("POST", "/v1/batches", fakeplatform.JSON(tc.first, map[string]any{"error": "refused"}))
			f.server.Stub("POST", "/v1/batches", fakeplatform.JSON(tc.second, map[string]any{"error": "refused"}))
			f.storeRawcall(t, "req-1", f.now)

			if _, err := f.uploader.Flush(t.Context(), true); err == nil {
				t.Fatal("the first refusal did not surface as an error")
			}
			if got := f.standing(tc.gone).Reason; got != tc.gone {
				t.Fatalf("standing after the first refusal = %q, want %q", got, tc.gone)
			}
			if _, err := f.uploader.Flush(t.Context(), true); err == nil {
				t.Fatal("the second refusal did not surface as an error")
			}

			held := upload.LoadStandings(f.dir, "1.0.0", f.now)
			if len(held) != 1 || held[0].Reason != tc.standing {
				t.Fatalf("standings = %v, want only %q", held, tc.standing)
			}
			if held[0].Since.IsZero() {
				t.Errorf("standing %q names no time it started", held[0].Reason)
			}
		})
	}
}

func TestEachBatchSaysHowManyUploadsFailedSinceTheLastAcknowledgementAndHow(t *testing.T) {
	f := newFixture(t)
	fails := func(status int) func(fakeplatform.Request) fakeplatform.Response {
		return func(fakeplatform.Request) fakeplatform.Response {
			return fakeplatform.JSON(status, map[string]any{"error": "down"})
		}
	}
	acknowledges := fakeplatform.Acknowledges(platform.Handshake{})
	answers := []func(fakeplatform.Request) fakeplatform.Response{fails(503), fails(429), acknowledges, fails(502), acknowledges}
	var asked int
	f.server.StubFunc("POST", "/v1/batches", func(r fakeplatform.Request) fakeplatform.Response {
		asked++
		return answers[min(asked, len(answers))-1](r)
	})

	f.storeRawcall(t, "req-1", f.now)
	for range 3 {
		f.uploader.Flush(t.Context(), true)
	}
	f.storeRawcall(t, "req-2", f.now)
	for range 2 {
		f.uploader.Flush(t.Context(), true)
	}

	reqs := f.server.Requests()
	want := []struct {
		failures int
		class    string
	}{{0, ""}, {1, "attempt_failed"}, {2, "rate_limited"}, {0, ""}, {1, "attempt_failed"}}
	if len(reqs) != len(want) {
		t.Fatalf("service saw %d requests, want %d", len(reqs), len(want))
	}
	for i, r := range reqs {
		run := uploadedIndex(t, r).Run
		if run.UploadFailuresSinceLastAck != want[i].failures || run.UploadLastFailureClass != want[i].class {
			t.Errorf("batch %d says %d failures since the last acknowledgement, the last %q; want %d, %q", i+1, run.UploadFailuresSinceLastAck, run.UploadLastFailureClass, want[i].failures, want[i].class)
		}
	}
}
