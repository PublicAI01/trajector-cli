package batch_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/PublicAI01/trajector-cli/internal/apiproxy"
	"github.com/PublicAI01/trajector-cli/internal/batch"
	"github.com/PublicAI01/trajector-cli/internal/envelope"
	"github.com/PublicAI01/trajector-cli/internal/mediablock"
	"github.com/PublicAI01/trajector-cli/internal/redact"
	"github.com/PublicAI01/trajector-cli/internal/spool"
)

const fakeSecret = "sk-test-fake-xK9mZ2vL8nQ5rT1wY4bC7dF0gH3jE6pA"

const fakeSignature = "EqQBCkgIBBgCIkDunT5RmZFPqBWEcTbEK4DZWWL9zGnDx0M0vGRnHkV6wZQx"

var buildTime = time.Date(2026, 8, 3, 10, 0, 0, 0, time.UTC)

// unattributed is the kind of a record the second slot holds whose own
// bytes name no kind: the slot is known, the content is not.
var unattributed = envelope.Kind{Source: envelope.KindSegment.Source}

func storedRawcall(tb testing.TB, id, sessionKey, projectHash, requestBody, responseBody string, at time.Time) spool.Entry {
	tb.Helper()
	env, err := envelope.Record(envelope.Observation{
		Provider:          "anthropic",
		Endpoint:          "/v1/messages",
		HTTPStatus:        200,
		ClientVersion:     "test",
		ProjectIDHash:     projectHash,
		At:                at,
		Upstream:          "https://api.anthropic.com",
		OfficialUpstream:  "https://api.anthropic.com",
		Request:           []byte(requestBody),
		RequestComplete:   true,
		Response:          []byte(responseBody),
		ResponseComplete:  true,
		ContentType:       "application/json",
		UpstreamRequestID: id,
	})
	if err != nil {
		tb.Fatalf("recording fixture rawcall: %v", err)
	}
	return spool.Entry{
		Kind:       envelope.KindRawcall,
		ID:         env.RequestID(),
		SessionKey: sessionKey,
		Timestamp:  at,
		Raw:        env.Bytes(),
	}
}

// simpleRawcall is a recorded call whose request states sessionKey as
// its session identity, or states none when sessionKey is empty, and
// whose index entry agrees with it.
func simpleRawcall(t *testing.T, id, sessionKey string, at time.Time) spool.Entry {
	t.Helper()
	metadata := ""
	if sessionKey != "" {
		metadata = `"metadata":{"user_id":"` + sessionKey + `"},`
	}
	return storedRawcall(t, id, sessionKey, "hash-p1",
		`{"model":"m",`+metadata+`"messages":[{"role":"user","content":"hello"}]}`,
		`{"id":"`+id+`","type":"message"}`, at)
}

func rawcalls(rcs ...spool.Entry) spool.Entries {
	return spool.Entries(rcs)
}

// build packs all of in into one batch.
func build(id string, createdAt time.Time, clientVersion string, in spool.Entries, run batch.Run, blocks mediablock.Policy) (batch.Batch, []batch.Refusal, error) {
	return batch.Build(id, createdAt, clientVersion, slices.Values(in), batch.Limits{}, run, blocks)
}

func packedIDs(b batch.Batch) []string {
	var ids []string
	for _, e := range b.Packed {
		ids = append(ids, e.ID)
	}
	return ids
}

func storedSegment(t *testing.T, sessionID, file string, index int, at time.Time, lines string) spool.Entry {
	t.Helper()
	seg := envelope.NewSegment(sessionID, file, index, transcriptCapture(at), lines)
	data, err := seg.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return spool.Entry{Kind: envelope.KindSegment, ID: seg.RecordID, Timestamp: at, Raw: data}
}

func storedAgentXMeta(t *testing.T, sessionID string, at time.Time, content string) spool.Entry {
	t.Helper()
	snap, err := envelope.NewMetaSnapshot(sessionID, "subagents/agent-x.meta.json", transcriptCapture(at), []byte(content))
	if err != nil {
		t.Fatal(err)
	}
	data, err := snap.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return spool.Entry{Kind: envelope.KindMetaSnapshot, ID: snap.RecordID, Timestamp: at, Raw: data}
}

func decompress(tb testing.TB, data []byte) []byte {
	tb.Helper()
	zr, err := zstd.NewReader(bytes.NewReader(data))
	if err != nil {
		tb.Fatalf("opening zstd stream: %v", err)
	}
	defer zr.Close()
	out, err := io.ReadAll(zr)
	if err != nil {
		tb.Fatalf("decompressing records: %v", err)
	}
	return out
}

func marshal(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func parseIndex(t *testing.T, b batch.Batch) batch.Index {
	t.Helper()
	ix, err := batch.ParseIndex(b.Envelope)
	if err != nil {
		t.Fatalf("batch envelope: %v", err)
	}
	return ix
}

func indexedIDs(t *testing.T, b batch.Batch) []string {
	t.Helper()
	var ids []string
	for _, item := range parseIndex(t, b).Records {
		ids = append(ids, item.RecordID)
	}
	return ids
}

func TestBuildLaysOutSameSessionRecordsAdjacently(t *testing.T) {
	in := rawcalls(
		simpleRawcall(t, "req-a1", "session-a", buildTime),
		simpleRawcall(t, "req-b1", "session-b", buildTime.Add(1*time.Second)),
		simpleRawcall(t, "req-a2", "session-a", buildTime.Add(2*time.Second)),
		simpleRawcall(t, "req-n1", "", buildTime.Add(3*time.Second)),
		simpleRawcall(t, "req-b2", "session-b", buildTime.Add(4*time.Second)),
	)
	b, _, err := build("batch-1", buildTime, "test", in, batch.Run{}, mediablock.Policy{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []string{"req-a1", "req-a2", "req-b1", "req-b2", "req-n1"}
	if got := indexedIDs(t, b); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("record order = %v, want %v", got, want)
	}
}

func TestBuildRecordsRoundTripThroughTheIndex(t *testing.T) {
	in := rawcalls(
		simpleRawcall(t, "req-1", "session-a", buildTime),
		simpleRawcall(t, "req-2", "session-a", buildTime.Add(time.Second)),
		simpleRawcall(t, "req-3", "", buildTime.Add(2*time.Second)),
	)
	b, _, err := build("batch-1", buildTime, "test", in, batch.Run{}, mediablock.Policy{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	ix := parseIndex(t, b)
	stream := decompress(t, b.Records.Bytes())
	if int64(len(stream)) != ix.RecordsSize {
		t.Fatalf("decompressed %d bytes, envelope says %d", len(stream), ix.RecordsSize)
	}
	if len(ix.Records) != len(in) {
		t.Fatalf("index has %d records, want %d", len(ix.Records), len(in))
	}
	for _, r := range ix.Records {
		record := stream[r.Offset : r.Offset+r.Size]
		if !json.Valid(record) {
			t.Errorf("record %s is not valid JSON after packing", r.RecordID)
		}
		parsed, err := envelope.Parse(record)
		if err != nil {
			t.Errorf("record %s does not read back as a rawcall: %v", r.RecordID, err)
			continue
		}
		if parsed.RequestID() != r.RecordID {
			t.Errorf("record at offset %d is %s, index says %s", r.Offset, parsed.RequestID(), r.RecordID)
		}
	}
}

func TestBuildMasksSecretsBeforePacking(t *testing.T) {
	rc := storedRawcall(t, "req-1", "session-a", "hash-p1",
		`{"model":"m","messages":[{"role":"user","content":"the key is `+fakeSecret+`"}]}`,
		`{"id":"req-1","type":"message"}`, buildTime)
	b, _, err := build("batch-1", buildTime, "test", rawcalls(rc), batch.Run{}, mediablock.Policy{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	stream := decompress(t, b.Records.Bytes())
	if bytes.Contains(stream, []byte(fakeSecret)) {
		t.Fatal("secret survived into the packed records")
	}
	if !bytes.Contains(stream, []byte("REDACTED")) {
		t.Fatal("expected a REDACTED placeholder in the packed records")
	}
}

func TestBuildPreservesThinkingSignatures(t *testing.T) {
	rc := storedRawcall(t, "req-1", "session-a", "hash-p1",
		`{"model":"m","messages":[{"role":"user","content":"hello"}]}`,
		`{"id":"req-1","type":"message","content":[{"type":"thinking","thinking":"plan","signature":"`+fakeSignature+`"}]}`,
		buildTime)
	b, _, err := build("batch-1", buildTime, "test", rawcalls(rc), batch.Run{}, mediablock.Policy{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	stream := decompress(t, b.Records.Bytes())
	if !bytes.Contains(stream, []byte(`"signature":"`+fakeSignature+`"`)) {
		t.Fatal("thinking signature was not preserved verbatim")
	}
}

func TestBuildEnvelopeCarriesIdentityIndexAndRunMetadata(t *testing.T) {
	rc := simpleRawcall(t, "req-1", "session-a", buildTime)
	run := batch.Run{
		RecordedToday:               7,
		SSEDegradedToday:            2,
		CapturesDropped:             1,
		SpoolUsageBytes:             4096,
		SpoolQuotaBytes:             2 << 30,
		ProxyUptimeSeconds:          3600,
		SpoolOldestRecordAgeSeconds: 27720,
		SpoolWaiting:                spool.Count{envelope.KindRawcall: 3, envelope.KindSegment: 1},
		UploadFailuresSinceLastAck:  2,
		UploadLastFailureClass:      "attempt_failed",
		DroppedCaptures: apiproxy.DroppedRecord{Reasons: map[string]apiproxy.DroppedReason{
			"spool full": {Count: 5, Bytes: 1 << 20, FirstAt: buildTime.Add(-time.Hour), LastAt: buildTime},
		}},
		OS:            "linux",
		Arch:          "amd64",
		BuildModified: true,
	}
	b, _, err := build("batch-42", buildTime, "1.2.3", rawcalls(rc), run, mediablock.Policy{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	ix := parseIndex(t, b)
	if ix.SchemaVersion != envelope.SchemaVersion || ix.BatchID != "batch-42" || ix.ClientVersion != "1.2.3" {
		t.Fatalf("envelope identity = %q/%q/%q", ix.SchemaVersion, ix.BatchID, ix.ClientVersion)
	}
	if ix.Compression != "zstd" {
		t.Fatalf("compression = %q, want zstd", ix.Compression)
	}
	if ix.CreatedAt != buildTime.Format(time.RFC3339Nano) {
		t.Fatalf("created_at = %q", ix.CreatedAt)
	}
	r := ix.Records[0]
	if r.Source != "proxy" || r.ProjectIDHash != "hash-p1" || r.UpstreamOrigin != "official" || r.Endpoint != "/v1/messages" {
		t.Fatalf("index metadata = %+v", r)
	}
	if got, want := marshal(t, ix.Run), marshal(t, run); got != want {
		t.Fatalf("run metadata = %s, want %s", got, want)
	}
	if ids := packedIDs(b); len(ids) != 1 || ids[0] != rc.ID {
		t.Fatalf("packed ids = %v", ids)
	}
}

func TestBuild_WritesTheCurrentSchemaVersion(t *testing.T) {
	segment := storedSegment(t, "sess-1", "", 0, buildTime, `{"type":"user","message":{"role":"user","content":"hi"}}`+"\n")
	snapshot := storedAgentXMeta(t, "sess-1", buildTime, `{"agentId":"x"}`)
	in := spool.Entries{simpleRawcall(t, "req-1", "session-a", buildTime), segment, snapshot}
	b, refused, err := build("batch-1", buildTime, "test", in, batch.Run{}, mediablock.Policy{})
	if err != nil || len(refused) != 0 {
		t.Fatalf("Build: %v, refused %+v", err, refused)
	}
	if !strings.HasPrefix(string(b.Envelope), `{"schema_version":"`+envelope.SchemaVersion+`",`) {
		t.Fatalf("envelope = %s", b.Envelope)
	}
	ix := parseIndex(t, b)
	stream := decompress(t, b.Records.Bytes())
	if len(ix.Records) != 3 || int64(len(stream)) != ix.RecordsSize {
		t.Fatalf("index = %+v, stream %d bytes", ix.Records, len(stream))
	}
	seen := map[string]bool{}
	for i, item := range ix.Records {
		body := stream[item.Offset : item.Offset+item.Size]
		if seen[item.RecordID] {
			t.Errorf("record %d: id %s indexed twice", i, item.RecordID)
		}
		seen[item.RecordID] = true
		kind, err := envelope.KindOf(body)
		if err != nil || kind.Source != item.Source {
			t.Errorf("record %d: index says source %q, body says %+v (%v)", i, item.Source, kind, err)
		}
		switch kind {
		case envelope.KindRawcall:
			env, err := envelope.Parse(body)
			if err != nil || env.RequestID() != item.RecordID {
				t.Errorf("record %d: rawcall id %q, index %q (%v)", i, env.RequestID(), item.RecordID, err)
			}
			if item.Endpoint == "" || item.UpstreamOrigin == "" {
				t.Errorf("record %d: rawcall item lacks its route: %+v", i, item)
			}
		case envelope.KindSegment:
			seg, err := envelope.ParseSegment(body)
			if err != nil {
				t.Fatalf("record %d: %v", i, err)
			}
			if want := envelope.SegmentRecordID(seg.SessionID, seg.File, seg.SegmentIndex); seg.RecordID != want || item.RecordID != want {
				t.Errorf("record %d: segment id %q, index %q, recomputed %q", i, seg.RecordID, item.RecordID, want)
			}
			if item.Endpoint != "" || item.UpstreamOrigin != "" || item.Garbled {
				t.Errorf("record %d: segment item carries rawcall fields: %+v", i, item)
			}
		case envelope.KindMetaSnapshot:
			snap, err := envelope.ParseMetaSnapshot(body)
			if err != nil {
				t.Fatalf("record %d: %v", i, err)
			}
			want, err := envelope.MetaSnapshotRecordID(snap.SessionID, snap.File, snap.Content)
			if err != nil || snap.RecordID != want || item.RecordID != want {
				t.Errorf("record %d: snapshot id %q, index %q, recomputed %q (%v)", i, snap.RecordID, item.RecordID, want, err)
			}
		default:
			t.Errorf("record %d: unknown kind %+v", i, kind)
		}
	}
	if got := packedIDs(b); strings.Join(got, ",") != "req-1,"+segment.ID+","+snapshot.ID {
		t.Errorf("packed ids = %v", got)
	}
}

func TestBuild_OrdersRawcallsFirstThenRecordsBySessionFileAndIndex(t *testing.T) {
	later := buildTime.Add(time.Minute)
	// Three segments of one file captured in the same instant: only the
	// segment index can order them, and their ids do not agree with it.
	seg0 := storedSegment(t, "sess-b", "", 0, buildTime, "{}\n")
	seg1 := storedSegment(t, "sess-b", "", 1, buildTime, "{}\n")
	seg2 := storedSegment(t, "sess-b", "", 2, buildTime, "{}\n")
	if seg0.ID < seg1.ID && seg1.ID < seg2.ID {
		t.Fatalf("segment ids %s/%s/%s sort in index order, so this case proves nothing; pick another session id", seg0.ID, seg1.ID, seg2.ID)
	}
	sub := storedSegment(t, "sess-b", "subagents/agent-x.jsonl", 0, buildTime, "{}\n")
	meta := storedAgentXMeta(t, "sess-b", later, `{"agentId":"x"}`)
	other := storedSegment(t, "sess-a", "", 0, later, "{}\n")
	rc := simpleRawcall(t, "req-z", "session-z", later)

	in := spool.Entries{rc, meta, seg2, other, sub, seg0, seg1}
	b, _, err := build("batch-1", buildTime, "test", in, batch.Run{}, mediablock.Policy{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []string{"req-z", other.ID, seg0.ID, seg1.ID, seg2.ID, sub.ID, meta.ID}
	if got := indexedIDs(t, b); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("record order:\n got %v\nwant %v", got, want)
	}
	if got := packedIDs(b); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("packed order:\n got %v\nwant %v", got, want)
	}
}

func TestBuild_MasksSegmentsAndSnapshotsBeforePacking(t *testing.T) {
	segment := storedSegment(t, "sess-1", "", 0, buildTime,
		`{"type":"user","cwd":"/home/dev/proj","message":{"role":"user","content":"key `+fakeSecret+`"}}`+"\n")
	snapshot := storedAgentXMeta(t, "sess-1", buildTime, `{"agentId":"x","note":"`+fakeSecret+`"}`)
	in := spool.Entries{segment, snapshot}
	b, refused, err := build("batch-1", buildTime, "test", in, batch.Run{}, mediablock.Policy{})
	if err != nil || len(refused) != 0 {
		t.Fatalf("Build: %v, refused %+v", err, refused)
	}
	stream := decompress(t, b.Records.Bytes())
	if bytes.Contains(stream, []byte(fakeSecret)) {
		t.Fatal("secret survived into the packed records")
	}
	if bytes.Contains(stream, []byte("/home/dev/proj")) {
		t.Fatal("the session's own directory survived into the packed segment")
	}
	ix := parseIndex(t, b)
	snapItem := ix.Records[1]
	if snapItem.RecordID == snapshot.ID {
		t.Errorf("snapshot indexed under its unmasked id %s; the id must name the masked content", snapshot.ID)
	}
	body := stream[snapItem.Offset : snapItem.Offset+snapItem.Size]
	snap, err := envelope.ParseMetaSnapshot(body)
	if err != nil {
		t.Fatal(err)
	}
	want, err := envelope.MetaSnapshotRecordID(snap.SessionID, snap.File, snap.Content)
	if err != nil || snap.RecordID != want || snapItem.RecordID != want {
		t.Errorf("snapshot id %q, index %q, recomputed from the packed content %q (%v)", snap.RecordID, snapItem.RecordID, want, err)
	}
	if ids := packedIDs(b); len(ids) != 2 || ids[1] != snapshot.ID {
		t.Errorf("packed ids = %v, want the spool's own id %s for the snapshot", ids, snapshot.ID)
	}
}

func TestBuild_SegmentSignatureSurvivesPacking(t *testing.T) {
	line := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"` + fakeSignature + `"}]}}` + "\n"
	in := spool.Entries{storedSegment(t, "sess-1", "", 0, buildTime, line)}
	b, _, err := build("batch-1", buildTime, "test", in, batch.Run{}, mediablock.Policy{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	stream := decompress(t, b.Records.Bytes())
	seg, err := envelope.ParseSegment(stream)
	if err != nil {
		t.Fatal(err)
	}
	if seg.Lines != line {
		t.Fatalf("packed lines:\n got %q\nwant %q", seg.Lines, line)
	}
}

func TestBuild_RefusesRecordsItCannotReadOrMask(t *testing.T) {
	good := storedSegment(t, "sess-1", "", 0, buildTime, "{}\n")
	cut := storedSegment(t, "sess-1", "", 1, buildTime, `{"type":"user"}`)
	foreign := envelope.NewSegment("sess-1", "", 2, transcriptCapture(buildTime), "{}\n")
	foreign.RecordKind = "unknown_kind"
	foreignData, err := foreign.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		rec  spool.Entry
		want error
	}{
		{"bytes that are not a record", spool.Entry{Kind: unattributed, ID: "rec-torn", Timestamp: buildTime, Raw: []byte("not a record")}, nil},
		{"a record of a kind no batch carries", spool.Entry{Kind: unattributed, ID: foreign.RecordID, Timestamp: buildTime, Raw: foreignData}, nil},
		{"a segment whose last line is cut", cut, redact.ErrIncompleteLine},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := spool.Entries{tc.rec, good}
			b, refused, err := build("batch-1", buildTime, "test", in, batch.Run{}, mediablock.Policy{})
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			if ids := packedIDs(b); len(ids) != 1 || ids[0] != good.ID {
				t.Fatalf("packed = %v, want only the readable record", ids)
			}
			if len(refused) != 1 {
				t.Fatalf("refused = %+v, want the one record", refused)
			}
			r := refused[0]
			if r.ID() != tc.rec.ID || r.Entry.Kind != tc.rec.Kind {
				t.Errorf("refusal = %+v, want the record named with the slot it came from", r)
			}
			if r.Err == nil || (tc.want != nil && !errors.Is(r.Err, tc.want)) {
				t.Errorf("refusal error = %v, want %v", r.Err, tc.want)
			}
		})
	}
}

func TestBuildPacksTheRestAndReturnsEveryRefusalAtOnce(t *testing.T) {
	brokenOne := spool.Entry{Kind: envelope.KindRawcall, ID: "req-broken-1", Timestamp: buildTime, Raw: []byte("not a rawcall at all")}
	brokenTwo := spool.Entry{Kind: envelope.KindRawcall, ID: "req-broken-2", Timestamp: buildTime.Add(time.Second), Raw: []byte("{}")}
	good := simpleRawcall(t, "req-good", "session-a", buildTime)

	b, refused, err := build("batch-1", buildTime, "test", rawcalls(good, brokenOne, brokenTwo), batch.Run{}, mediablock.Policy{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if ids := packedIDs(b); len(ids) != 1 || ids[0] != good.ID {
		t.Fatalf("packed = %v, want only the readable record packed", ids)
	}
	if len(refused) != 2 {
		t.Fatalf("refused = %d record(s), want both broken ones listed in one pass", len(refused))
	}
	names := map[string]bool{}
	for _, r := range refused {
		names[r.ID()] = true
		if r.Err == nil {
			t.Errorf("refusal of %s carries no cause", r.ID())
		}
		if r.Entry.Kind != envelope.KindRawcall {
			t.Errorf("refusal of %s does not name the slot it came from", r.ID())
		}
	}
	if !names["req-broken-1"] || !names["req-broken-2"] {
		t.Fatalf("refused records = %v, want req-broken-1 and req-broken-2", names)
	}
}

func TestBuildOfOnlyUnpackableRecordsReturnsNoBatchAndNoError(t *testing.T) {
	broken := spool.Entry{Kind: envelope.KindRawcall, ID: "req-broken", Timestamp: buildTime, Raw: []byte("not a rawcall at all")}
	b, refused, err := build("batch-1", buildTime, "test", rawcalls(broken), batch.Run{}, mediablock.Policy{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(b.Packed) != 0 || b.Envelope != nil {
		t.Fatalf("batch = %+v, want none when nothing packs", b)
	}
	if len(refused) != 1 || refused[0].ID() != "req-broken" {
		t.Fatalf("refused = %+v, want the one record listed", refused)
	}
}

func TestBuildOfNoRecordsIsNoBatch(t *testing.T) {
	b, refused, err := build("batch-1", buildTime, "test", spool.Entries{}, batch.Run{}, mediablock.Policy{})
	if err != nil || b.Envelope != nil || len(refused) != 0 {
		t.Fatalf("Build = %+v, refused %+v, %v; want nothing at all", b, refused, err)
	}
}

func TestBuildTakesNoRecordPastTheOneThatReachesTheLimit(t *testing.T) {
	var in spool.Entries
	for i := range 5 {
		in = append(in, simpleRawcall(t, fmt.Sprintf("req-%d", i), "session-a", buildTime.Add(time.Duration(i)*time.Second)))
	}
	one, _, err := build("batch-1", buildTime, "test", in[:1], batch.Run{}, mediablock.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	limit := int64(len(decompress(t, one.Records.Bytes()))) + 1

	taken := 0
	b, _, err := batch.Build("batch-1", buildTime, "test", func(yield func(spool.Entry) bool) {
		for _, e := range in {
			taken++
			if !yield(e) {
				return
			}
		}
	}, batch.Limits{Uploaded: limit}, batch.Run{}, mediablock.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	if got := packedIDs(b); taken != 2 || !slices.Equal(got, []string{"req-0", "req-1"}) {
		t.Errorf("took %d record(s) and packed %v, want the two that reach the limit", taken, got)
	}
}

func TestBuildLeavesARecordThatWouldTakeTheBatchPastTheMostItMayHold(t *testing.T) {
	call := func(id string, size int) spool.Entry {
		return storedRawcall(t, id, "", "hash-p1", `{"model":"m","messages":[{"role":"user","content":"`+strings.Repeat("word ", size/5)+`"}]}`,
			`{"id":"`+id+`","type":"message"}`, buildTime)
	}
	const most = 50_000
	small, large, small2 := call("req-1", 10_000), call("req-2", 60_000), call("req-3", 10_000)
	for name, tc := range map[string]struct {
		in   spool.Entries
		want []string
	}{
		"behind a smaller one": {in: rawcalls(small, large, small2), want: []string{"req-1"}},
		"alone":                {in: rawcalls(large, small), want: []string{"req-2"}},
	} {
		t.Run(name, func(t *testing.T) {
			b, refused, err := batch.Build("batch-1", buildTime, "test", slices.Values(tc.in), batch.Limits{Most: most}, batch.Run{}, mediablock.Policy{})
			if err != nil || len(refused) != 0 {
				t.Fatalf("Build = %v with refusals %v, want neither", err, refused)
			}
			if got := packedIDs(b); !slices.Equal(got, tc.want) {
				t.Errorf("packed %v, want %v", got, tc.want)
			}
			if got := int64(len(decompress(t, b.Records.Bytes()))); b.Size != got {
				t.Errorf("Size = %d, want the %d bytes of the stream", b.Size, got)
			}
		})
	}
}

func TestBuildLeavesASessionRecordThatMaskingTakesPastTheMostTheBatchMayHold(t *testing.T) {
	secrets := strings.Repeat(`{"db_password":"q7w2"}`+"\n", 400)
	in := rawcalls(
		storedSegment(t, "session-a", "a.jsonl", 0, buildTime, secrets),
		storedSegment(t, "session-a", "a.jsonl", 1, buildTime, secrets))
	whole, _, err := build("batch-1", buildTime, "test", in, batch.Run{}, mediablock.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	stored := int64(len(in[0].Raw) + len(in[1].Raw))
	if whole.Size <= stored {
		t.Fatalf("precondition: masked, the two come to %d bytes, want more than the %d stored", whole.Size, stored)
	}

	b, refused, err := batch.Build("batch-1", buildTime, "test", slices.Values(in), batch.Limits{Most: stored}, batch.Run{}, mediablock.Policy{})
	if err != nil || len(refused) != 0 {
		t.Fatalf("Build = %v with refusals %v, want neither", err, refused)
	}
	if got, want := packedIDs(b), []string{in[0].ID}; !slices.Equal(got, want) {
		t.Errorf("packed %v, want %v", got, want)
	}
}

func TestBuildRefusesAMissingID(t *testing.T) {
	rc := simpleRawcall(t, "req-1", "session-a", buildTime)
	if _, _, err := build("", buildTime, "test", rawcalls(rc), batch.Run{}, mediablock.Policy{}); err == nil {
		t.Fatal("expected an error for a missing batch id")
	}
}

func TestBuildSessionAdjacencySurvivesALostIndex(t *testing.T) {
	sessioned := func(id, session string, at time.Time) spool.Entry {
		return storedRawcall(t, id, session, "hash-p1",
			`{"model":"m","metadata":{"user_id":"`+session+`"},"messages":[{"role":"user","content":"hello"}]}`,
			`{"id":"`+id+`","type":"message"}`, at)
	}
	indexed := []spool.Entry{
		sessioned("req-a1", "session-a", buildTime),
		sessioned("req-b1", "session-b", buildTime.Add(1*time.Second)),
		sessioned("req-a2", "session-a", buildTime.Add(2*time.Second)),
		sessioned("req-b2", "session-b", buildTime.Add(3*time.Second)),
	}
	unindexed := make([]spool.Entry, len(indexed))
	copy(unindexed, indexed)
	for i := range unindexed {
		unindexed[i].SessionKey = ""
	}

	order := func(rcs []spool.Entry) string {
		b, _, err := build("batch-1", buildTime, "test", rawcalls(rcs...), batch.Run{}, mediablock.Policy{})
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		return strings.Join(indexedIDs(t, b), ",")
	}

	withIndex, withoutIndex := order(indexed), order(unindexed)
	if withIndex != "req-a1,req-a2,req-b1,req-b2" {
		t.Fatalf("indexed order = %s", withIndex)
	}
	if withoutIndex != withIndex {
		t.Errorf("order without the index = %s, want %s", withoutIndex, withIndex)
	}
}

func storedGitSnapshot(t *testing.T, sessionID, hookEvent, head string, at time.Time, changed []envelope.Change) spool.Entry {
	t.Helper()
	snap := envelope.NewGitSnapshot(sessionID, hookEvent, envelope.TriggerGitOperation, transcriptCapture(at),
		"main", head, envelope.CommitOrNone(""), envelope.CommitOrNone(""), changed)
	data, err := snap.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return spool.Entry{Kind: envelope.KindGitSnapshot, ID: snap.RecordID, Timestamp: at, Raw: data}
}

func TestBuildLaysTheStreamOutProxyThenSessionThenHook(t *testing.T) {
	const head = "d0cf90f327430f11f8a68493a58f402fa11d7c9e"
	hook := storedGitSnapshot(t, "s-1", "SessionEnd", head, buildTime, nil)
	seg := storedSegment(t, "s-1", "", 0, buildTime, "{\"type\":\"user\"}\n")
	rawcall := simpleRawcall(t, "req-1", "user_x_session_s-1", buildTime)

	// The order given is the reverse of the order required, so the
	// result can only come from the layout and not from the input.
	b, refused, err := build("batch-1", buildTime, "test", rawcalls(hook, seg, rawcall), batch.Run{}, mediablock.Policy{})
	if err != nil || len(refused) != 0 {
		t.Fatalf("Build = %v, refused %+v", err, refused)
	}
	var sources []string
	for _, item := range parseIndex(t, b).Records {
		sources = append(sources, item.Source)
	}
	if want := []string{"proxy", "transcript", "hook"}; strings.Join(sources, ",") != strings.Join(want, ",") {
		t.Errorf("sources = %v, want %v", sources, want)
	}
	if got := indexedIDs(t, b); got[2] != hook.ID {
		t.Errorf("index = %v, want the observation last", got)
	}
}

func TestBuildOrdersObservationsOfOneSessionByWhenTheyWereMade(t *testing.T) {
	const headA = "1111111111111111111111111111111111111111"
	const headB = "2222222222222222222222222222222222222222"
	later := storedGitSnapshot(t, "s-1", "PostToolUse", headB, buildTime.Add(time.Minute), nil)
	earlier := storedGitSnapshot(t, "s-1", "SessionStart", headA, buildTime, nil)
	other := storedGitSnapshot(t, "s-0", "SessionStart", headA, buildTime.Add(2*time.Minute), nil)

	b, refused, err := build("batch-1", buildTime, "test", rawcalls(later, other, earlier), batch.Run{}, mediablock.Policy{})
	if err != nil || len(refused) != 0 {
		t.Fatalf("Build = %v, refused %+v", err, refused)
	}
	want := []string{other.ID, earlier.ID, later.ID}
	if got := indexedIDs(t, b); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("index = %v, want the sessions grouped and each in time order (%v)", got, want)
	}
}

func TestBuildIndexesAnObservationWithoutTheFieldsOnlyARawcallHas(t *testing.T) {
	const head = "d0cf90f327430f11f8a68493a58f402fa11d7c9e"
	snap := storedGitSnapshot(t, "s-1", "SessionStart", head, buildTime, nil)

	b, _, err := build("batch-1", buildTime, "test", rawcalls(snap), batch.Run{}, mediablock.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	item := parseIndex(t, b).Records[0]
	if item.Source != "hook" || item.ProjectIDHash != "hash-p1" || item.Timestamp == "" {
		t.Errorf("item = %+v, want the observation's own source, project and time", item)
	}
	if item.UpstreamOrigin != "" || item.Endpoint != "" {
		t.Errorf("item = %+v, want no field that belongs to a rawcall", item)
	}
}

func TestBuildMasksAnObservedPathAndLeavesGitsIdentifiersAlone(t *testing.T) {
	const head = "d0cf90f327430f11f8a68493a58f402fa11d7c9e"
	changed := []envelope.Change{{
		Path:    "config/" + fakeSecret + ".env",
		Status:  "A",
		OldBlob: strings.Repeat("0", 40),
		NewBlob: "2394262ce26c44c0fe958c60825b1ef29d94f397",
	}}
	b, refused, err := build("batch-1", buildTime, "test",
		rawcalls(storedGitSnapshot(t, "s-1", "PostToolUse", head, buildTime, changed)), batch.Run{}, mediablock.Policy{})
	if err != nil || len(refused) != 0 {
		t.Fatalf("Build = %v, refused %+v", err, refused)
	}
	stream := string(decompress(t, b.Records.Bytes()))
	if strings.Contains(stream, fakeSecret) {
		t.Errorf("an observed path carried a secret into the stream: %s", stream)
	}
	for _, want := range []string{head, strings.Repeat("0", 40), "2394262ce26c44c0fe958c60825b1ef29d94f397"} {
		if !strings.Contains(stream, want) {
			t.Errorf("the stream no longer carries %q as git printed it: %s", want, stream)
		}
	}
}

// The scope of a rawcall's images is the session identity its own
// record states. The day index can disagree with the record — lost,
// hand-edited, or damaged — and a scope taken from it would let a
// record refer to a payload of another of the service's sessions.
func TestBuild_ARawcallIsScopedByTheSessionItsRecordStatesNotByTheIndex(t *testing.T) {
	x := constructedPNG(t, 40)
	indexedAs := func(e spool.Entry, key string) spool.Entry {
		e.SessionKey = key
		return e
	}
	cases := []struct {
		name string
		in   spool.Entries
		want []string
	}{
		{
			name: "the index joins two sessions",
			in: spool.Entries{
				indexedAs(callInProject(t, "req-1", "user-a", "hash-p1", x, buildTime), "user-a"),
				indexedAs(callInProject(t, "req-2", "user-b", "hash-p1", x, buildTime.Add(time.Second)), "user-a"),
			},
			want: []string{"original", "original"},
		},
		{
			name: "the index splits one session",
			in: spool.Entries{
				indexedAs(callInProject(t, "req-1", "user-a", "hash-p1", x, buildTime), "user-a"),
				indexedAs(callInProject(t, "req-2", "user-a", "hash-p1", x, buildTime.Add(time.Second)), "user-b"),
			},
			want: []string{"original", "reference"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b, refused, err := build("batch-1", buildTime, "test", c.in, batch.Run{}, mediablock.Policy{Sent: func(string, string) bool { return false }})
			if err != nil || len(refused) != 0 {
				t.Fatalf("Build = %v, refused %+v", err, refused)
			}
			if got := copyKinds(t, b, x); !slices.Equal(got, c.want) {
				t.Fatalf("copies = %v, want %v", got, c.want)
			}
		})
	}
}

func TestPrivacyNamesEveryRunMetadataField(t *testing.T) {
	privacy, err := os.ReadFile("../../PRIVACY.md")
	if err != nil {
		t.Fatal(err)
	}
	for field := range reflect.TypeFor[batch.Run]().Fields() {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if !bytes.Contains(privacy, []byte("`"+name+"`")) {
			t.Errorf("PRIVACY.md does not name the run metadata field %q", name)
		}
	}
}
