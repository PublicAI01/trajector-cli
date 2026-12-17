package upload_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/envelope"
	"github.com/PublicAI01/trajector-cli/internal/harness/fakeplatform"
	"github.com/PublicAI01/trajector-cli/internal/platform"
	"github.com/PublicAI01/trajector-cli/internal/upload"
)

// sessionCall is a recorded call of one session whose request carries
// the given images and some text of its own.
func sessionCall(t *testing.T, id, session string, at time.Time, images ...string) envelope.Envelope {
	t.Helper()
	var content strings.Builder
	fmt.Fprintf(&content, `{"type":"text","text":%q}`, strings.Repeat("word ", 800))
	for _, image := range images {
		content.WriteString(`,{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + image + `"}}`)
	}
	env, err := envelope.Record(envelope.Observation{
		Provider: "anthropic", Endpoint: "/v1/messages", HTTPStatus: 200, ClientVersion: "test",
		ProjectIDHash: "hash-p1", At: at,
		Upstream: "https://api.anthropic.com", OfficialUpstream: "https://api.anthropic.com",
		Request:          []byte(`{"model":"m","metadata":{"user_id":"` + session + `"},"messages":[{"role":"user","content":[` + content.String() + `]}]}`),
		RequestComplete:  true,
		Response:         []byte(`{"id":"` + id + `","type":"message"}`),
		ResponseComplete: true,
		ContentType:      "application/json",

		UpstreamRequestID: id,
	})
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func (f *fixture) storeSessionCall(t *testing.T, id, session string, at time.Time, images ...string) {
	t.Helper()
	if err := f.spool.Write(sessionCall(t, id, session, at, images...)); err != nil {
		t.Fatal(err)
	}
}

// sendEarlierCalls uploads two batches of session a, so the service has
// said that it resolves references and then taken image.
func (f *fixture) sendEarlierCalls(t *testing.T, image string) {
	t.Helper()
	for i, images := range [][]string{nil, {image}} {
		f.storeSessionCall(t, fmt.Sprintf("a-earlier%d", i), "a", f.now, images...)
		if _, err := f.uploader.Flush(t.Context(), true); err != nil {
			t.Fatal(err)
		}
	}
}

// imageText is the base64 text of an image of size bytes, different for
// each letter.
func imageText(letter string, size int) string { return strings.Repeat(letter, size) }

// uploadedBatch is what one request carried: its batch id, its records
// in stream order, and the size of its stream before compression.
type uploadedBatch struct {
	id      string
	records []string
	size    int
}

func (f *fixture) uploadedSince(t *testing.T, skip int) []uploadedBatch {
	t.Helper()
	var out []uploadedBatch
	for _, r := range f.server.Requests()[skip:] {
		ix := uploadedIndex(t, r)
		out = append(out, uploadedBatch{id: ix.BatchID, records: indexedRecordIDs(ix), size: len(uploadedStream(t, r))})
	}
	return out
}

func sessionsIn(b uploadedBatch) []string {
	var out []string
	for _, id := range b.records {
		session, _, _ := strings.Cut(id, "-")
		out = append(out, session)
	}
	return slices.Compact(out)
}

func wantEachSentOnce(t *testing.T, batches []uploadedBatch, want []string) {
	t.Helper()
	var got []string
	for _, b := range batches {
		got = append(got, b.records...)
	}
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		t.Errorf("uploaded records %v, want each of %v once", got, want)
	}
}

func TestFlush_FillsABatchFromOneSessionByTheSizeOfWhatItUploads(t *testing.T) {
	const flushBytes = 20_000
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{BlockRefs: true, FlushBytes: flushBytes}))
	start := f.now
	images := map[string]string{"a": imageText("A", 64_000), "b": imageText("B", 64_000)}
	f.storeSessionCall(t, "warm-0", "warm", start)
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"a", "b"} {
		f.storeSessionCall(t, s+"-0", s, start, images[s])
	}
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}

	known := len(f.server.Requests())
	var stored []string
	for i := range 8 {
		for j, s := range []string{"a", "b"} {
			id := fmt.Sprintf("%s-%d", s, i+1)
			f.storeSessionCall(t, id, s, start.Add(time.Duration(2*i+j+1)*time.Second), images[s])
			stored = append(stored, id)
		}
	}
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}

	batches := f.uploadedSince(t, known)
	wantEachSentOnce(t, batches, stored)
	for i, b := range batches[:len(batches)-1] {
		if b.size < flushBytes {
			t.Errorf("batch %d uploaded %d bytes before compression, want it filled to %d", i, b.size, flushBytes)
		}
	}
	for i, b := range batches[:2] {
		if got := sessionsIn(b); len(got) != 1 || len(b.records) < 2 {
			t.Errorf("batch %d carried %v, want several records of one session", i, b.records)
		}
	}
}

func TestFlush_RecordsWithNewImagesNeverOverfillABatchByMoreThanOne(t *testing.T) {
	const flushBytes, imageBytes = 100_000, 64_000
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{BlockRefs: true, FlushBytes: flushBytes}))
	start := f.now
	f.storeSessionCall(t, "a-0", "a", start)
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}

	var stored, history []string
	for i := range 6 {
		history = append(history, imageText(string(rune('A'+i)), imageBytes))
		id := fmt.Sprintf("a-%d", i+1)
		f.storeSessionCall(t, id, "a", start.Add(time.Duration(i+1)*time.Second), history...)
		stored = append(stored, id)
	}
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}

	batches := f.uploadedSince(t, 1)
	wantEachSentOnce(t, batches, stored)
	const largestRecord = imageBytes + 10_000
	for i, b := range batches {
		if b.size > flushBytes+largestRecord {
			t.Errorf("batch %d uploaded %d bytes before compression, want at most %d and one record", i, b.size, flushBytes)
		}
	}
}

func TestFlush_ASessionThatKeepsRecordingDoesNotHoldBackAnother(t *testing.T) {
	f := newFixture(t)
	start := f.now
	ack := fakeplatform.Acknowledges(platform.Handshake{FlushBytes: 1})
	var recording []envelope.Envelope
	f.server.StubFunc("POST", "/v1/batches", func(r fakeplatform.Request) fakeplatform.Response {
		if len(recording) > 0 {
			if err := f.spool.Write(recording[0]); err != nil {
				t.Error(err)
			}
			recording = recording[1:]
		}
		return ack(r)
	})
	f.storeSessionCall(t, "warm-0", "warm", start)
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}

	for i := range 8 {
		recording = append(recording, sessionCall(t, fmt.Sprintf("busy-later%d", i), "busy", start.Add(time.Duration(i+10)*time.Second)))
	}
	for i := range 3 {
		f.storeSessionCall(t, fmt.Sprintf("busy-%d", i), "busy", start.Add(time.Duration(2*i)*time.Second))
	}
	f.storeSessionCall(t, "quiet-0", "quiet", start.Add(3*time.Second))
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}

	at := slices.IndexFunc(f.uploadedSince(t, 1), func(b uploadedBatch) bool { return slices.Contains(b.records, "quiet-0") })
	if at != 2 {
		t.Errorf("the quiet session's record rode in batch %d, want it right after the two older records of the busy session", at)
	}
}

func TestFlush_AFilledBatchIsRetriedWithItsOwnRecordsUnderItsOwnID(t *testing.T) {
	const flushBytes = 20_000
	f := newFixture(t)
	ack := fakeplatform.Acknowledges(platform.Handshake{BlockRefs: true, FlushBytes: flushBytes})
	f.server.StubFunc("POST", "/v1/batches", ack)
	f.server.StubFunc("POST", "/v1/batches", ack)
	f.server.Stub("POST", "/v1/batches", fakeplatform.JSON(503, map[string]any{"error": "down"}))
	f.server.StubFunc("POST", "/v1/batches", ack)
	start := f.now
	x := imageText("A", 64_000)
	f.sendEarlierCalls(t, x)

	stored := []string{"b-1"}
	for i := range 8 {
		id := fmt.Sprintf("a-%d", i+1)
		f.storeSessionCall(t, id, "a", start.Add(time.Duration(i+1)*time.Second), x)
		stored = append(stored, id)
	}
	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("the flush against a failing service did not fail")
	}
	f.storeSessionCall(t, "b-1", "b", start.Add(-time.Minute))
	if _, err := f.newUploader(t).Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}

	batches := f.uploadedSince(t, 2)
	failed, retried, rest := batches[0], batches[1], batches[2:]
	if len(failed.records) < 2 || retried.id != failed.id || !slices.Equal(retried.records, failed.records) {
		t.Errorf("retry = %+v, want the failed batch %+v again", retried, failed)
	}
	wantEachSentOnce(t, batches[1:], stored)
	for _, b := range rest {
		if b.id == failed.id {
			t.Errorf("batch %+v reused the id of the retried batch", b)
		}
	}
}

func TestFlush_ABatchIsOnRecordUnderItsIDBeforeItIsSent(t *testing.T) {
	f := newFixture(t)
	ack := fakeplatform.Acknowledges(platform.Handshake{})
	var onRecord []upload.PendingBatch
	f.server.StubFunc("POST", "/v1/batches", func(r fakeplatform.Request) fakeplatform.Response {
		pending, _ := upload.LoadPendingBatch(f.dir)
		onRecord = append(onRecord, pending)
		return ack(r)
	})
	f.storeSessionCall(t, "a-1", "a", f.now)
	f.storeSessionCall(t, "a-2", "a", f.now.Add(time.Second))
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}

	sent := f.uploadedSince(t, 0)
	if len(sent) != 1 || len(onRecord) != 1 {
		t.Fatalf("sent %d batches with %d on record, want 1 and 1", len(sent), len(onRecord))
	}
	if onRecord[0].BatchID != sent[0].id || !slices.Equal(onRecord[0].Records, sent[0].records) {
		t.Errorf("on record when the request arrived: %+v, want the batch it carried: %+v", onRecord[0], sent[0])
	}
}

// Each record of a batch stands for an image the service holds already.
// Whatever happens before the retry, the retry is the whole batch under
// its own id, and it carries the image no more often than it must.
func TestFlush_ARetryCarriesAnImageAtMostOnceWhileTheServiceResolvesReferences(t *testing.T) {
	const imageBytes = 1 << 20
	unauthorized := fakeplatform.JSON(401, map[string]any{"error": "invalid token"})
	down := fakeplatform.JSON(503, map[string]any{"error": "down"})
	tooOld := fakeplatform.Refuses426("9.9.9", "")
	for name, tc := range map[string]struct {
		refusal                     fakeplatform.Response
		signsIn, deletes, restarted bool
		images                      int
	}{
		"signed in again":              {refusal: unauthorized, signsIn: true, images: 1},
		"uploaded data deleted":        {refusal: down, deletes: true, images: 1},
		"upgraded":                     {refusal: tooOld, restarted: true, images: 0},
		"upgraded and signed in again": {refusal: tooOld, signsIn: true, restarted: true, images: 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			ack := fakeplatform.Acknowledges(platform.Handshake{BlockRefs: true})
			f.server.StubFunc("POST", "/v1/batches", ack)
			f.server.StubFunc("POST", "/v1/batches", ack)
			f.server.Stub("POST", "/v1/batches", tc.refusal)
			f.server.StubFunc("POST", "/v1/batches", ack)
			start := f.now
			x := imageText("A", imageBytes)
			f.sendEarlierCalls(t, x)
			var stored []string
			for i := range 8 {
				id := fmt.Sprintf("a-%d", i+1)
				f.storeSessionCall(t, id, "a", start.Add(time.Duration(i+1)*time.Second), x)
				stored = append(stored, id)
			}
			if _, err := f.uploader.Flush(t.Context(), true); err == nil {
				t.Fatal("the refused flush did not fail")
			}
			if tc.signsIn {
				f.token = "dev-tok-fake-again"
			}
			if tc.deletes {
				if err := upload.ForgetSentBlocks(f.dir); err != nil {
					t.Fatal(err)
				}
			}
			if tc.restarted {
				f.uploader = f.newUploader(t)
			}
			if _, err := f.uploader.Flush(t.Context(), true); err != nil {
				t.Fatal(err)
			}

			batches := f.uploadedSince(t, 2)
			if len(batches) != 2 || batches[1].id != batches[0].id || !slices.Equal(batches[1].records, batches[0].records) {
				t.Fatalf("attempts = %+v, want one batch sent twice under one id", batches)
			}
			wantEachSentOnce(t, batches[1:], stored)
			if got := batches[1].size / imageBytes; got != tc.images {
				t.Errorf("the retry uploaded %d bytes before compression, room for %d images, want %d", batches[1].size, got, tc.images)
			}
		})
	}
}

func TestFlush_ARetryThatCarriesEveryImageOfManySessionsFitsOneRequest(t *testing.T) {
	const imageBytes, sessions, limit = 12 << 20, 6, 30 << 20
	f := newFixture(t)
	ack := fakeplatform.Acknowledges(platform.Handshake{BlockRefs: true})
	down := false
	f.server.StubFunc("POST", "/v1/batches", func(r fakeplatform.Request) fakeplatform.Response {
		if down {
			return fakeplatform.JSON(503, map[string]any{"error": "down"})
		}
		return ack(r)
	})
	f.storeSessionCall(t, "warm-0", "warm", f.now)
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	var stored []string
	store := func(call string) {
		for i := range sessions {
			session := string(rune('a' + i))
			id := session + "-" + call
			f.storeSessionCall(t, id, session, f.now.Add(time.Duration(i)*time.Second), imageText(strings.ToUpper(session), imageBytes))
			stored = append(stored, id)
		}
	}
	store("1")
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}

	known := len(f.server.Requests())
	stored = nil
	store("2")
	down = true
	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("the flush against a failing service did not fail")
	}
	down = false
	f.token = "dev-tok-fake-again"
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}

	batches := f.uploadedSince(t, known)
	if len(batches) < 2 || batches[1].id != batches[0].id || !slices.Equal(batches[1].records, batches[0].records) {
		t.Fatal("the failed batch was not sent again whole under its own id")
	}
	wantEachSentOnce(t, batches[1:], stored)
	if got := len(batches[0].records); got < 2 {
		t.Errorf("the failed batch carried %d record(s), want several sessions in it", got)
	}
	for i, b := range batches {
		if b.size > limit+imageBytes+10_000 {
			t.Errorf("batch %d uploaded %d bytes before compression, want at most %d and one record", i, b.size, limit)
		}
	}
}

func TestFlush_AFlushSizePastTheMostABatchMayCarryDoesNotRaiseIt(t *testing.T) {
	const imageBytes, limit = 12 << 20, 30 << 20
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{BlockRefs: true, FlushBytes: 64 << 20}))
	f.storeSessionCall(t, "warm-0", "warm", f.now)
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	known := len(f.server.Requests())
	var stored []string
	for i, session := range []string{"a", "b", "c", "d"} {
		id := session + "-1"
		f.storeSessionCall(t, id, session, f.now.Add(time.Duration(i)*time.Second), imageText(strings.ToUpper(session), imageBytes))
		stored = append(stored, id)
	}
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}

	batches := f.uploadedSince(t, known)
	wantEachSentOnce(t, batches, stored)
	for i, b := range batches {
		if b.size > limit+imageBytes+10_000 {
			t.Errorf("batch %d uploaded %d bytes before compression, want at most %d and one record", i, b.size, limit)
		}
	}
}

func TestFlush_ARetryPastTheMostOneBatchMayHoldIsKeptOnTheDeviceAndGoesOutAfterARequeue(t *testing.T) {
	const imageBytes, calls = 12 << 20, 9
	f := newFixture(t)
	ack := fakeplatform.Acknowledges(platform.Handshake{BlockRefs: true})
	f.server.StubFunc("POST", "/v1/batches", ack)
	f.server.StubFunc("POST", "/v1/batches", ack)
	f.server.Stub("POST", "/v1/batches", fakeplatform.JSON(503, map[string]any{"error": "down"}))
	f.server.StubFunc("POST", "/v1/batches", ack)
	x := imageText("A", imageBytes)
	f.sendEarlierCalls(t, x)
	var stored []string
	for i := range calls {
		id := fmt.Sprintf("a-%d", i+1)
		f.storeSessionCall(t, id, "a", f.now.Add(time.Duration(i+1)*time.Second), x)
		stored = append(stored, id)
	}
	if _, err := f.uploader.Flush(t.Context(), true); err == nil {
		t.Fatal("the flush against a failing service did not fail")
	}
	if err := os.Remove(filepath.Join(f.dir, "handshake.json")); err != nil {
		t.Fatal(err)
	}
	known := len(f.server.Requests())

	res, err := f.newUploader(t).Flush(t.Context(), true)
	if err == nil || res.Outcome != upload.Rejected {
		t.Errorf("Flush = %+v, %v; want the batch reported as set aside", res, err)
	}
	if got := len(f.server.Requests()) - known; got != 0 {
		t.Errorf("%d requests went out, want none", got)
	}
	batches, err := upload.ListRejected(f.rejected)
	if err != nil || len(batches) != 1 || batches[0].Records != calls || batches[0].Reason.Cause != upload.CauseTooLarge {
		t.Fatalf("set aside = %+v, %v; want one batch of %d records, too large", batches, err, calls)
	}

	if _, _, err := upload.Requeue(f.rejected, f.spool, batches[0].BatchID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.newUploader(t).Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	wantEachSentOnce(t, f.uploadedSince(t, known), stored)
}

func TestFlush_ACallThatDoesNotFitBesideAnotherGoesInTheNextBatch(t *testing.T) {
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{FlushBytes: 30 << 20}))
	f.storeSessionCall(t, "warm-0", "warm", f.now)
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	known := len(f.server.Requests())
	f.storeSessionCall(t, "a-1", "a", f.now, imageText("A", 25<<20))
	f.storeSessionCall(t, "b-1", "b", f.now.Add(time.Second), imageText("B", 75<<20))
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}

	batches := f.uploadedSince(t, known)
	wantEachSentOnce(t, batches, []string{"a-1", "b-1"})
	if len(batches) != 2 {
		t.Errorf("sent %d batches, want one for each call", len(batches))
	}
}

func TestFlush_SendsRecordsTheDayIndexDoesNotName(t *testing.T) {
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	stored := []string{"a-1", "a-2", "b-1"}
	for i, id := range stored {
		session, _, _ := strings.Cut(id, "-")
		f.storeSessionCall(t, id, session, f.now.Add(time.Duration(i)*time.Second))
	}
	indexes, err := filepath.Glob(filepath.Join(f.spoolDir, "*", "index.jsonl"))
	if err != nil || len(indexes) == 0 {
		t.Fatalf("locating the day index: %v (matches: %v)", err, indexes)
	}
	for _, path := range indexes {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.uploader.Flush(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	wantEachSentOnce(t, f.uploadedSince(t, 0), stored)
}

// A record a refused batch carried is copied from the spool, so what is
// set aside is what was stored and not what was uploaded.
func TestFlush_ARefusedBatchIsSetAsideAsStored(t *testing.T) {
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", func(fakeplatform.Request) fakeplatform.Response { return rejectStub(400, "bad_batch") })
	env := sessionCall(t, "a-1", "a", f.now, imageText("A", 64_000))
	if err := f.spool.Write(env); err != nil {
		t.Fatal(err)
	}
	_, _ = f.uploader.Flush(t.Context(), true)

	kept, err := filepath.Glob(filepath.Join(f.rejected, "*", "a-1.json"))
	if err != nil || len(kept) != 1 {
		t.Fatalf("locating the record set aside: %v (matches: %v)", err, kept)
	}
	got, err := os.ReadFile(kept[0])
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(got) || string(got) != string(env.Bytes()) {
		t.Errorf("the record set aside holds %d bytes, want the %d stored", len(got), len(env.Bytes()))
	}
}
