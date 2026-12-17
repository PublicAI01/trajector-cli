//go:build !windows

package upload_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/envelope"
	"github.com/PublicAI01/trajector-cli/internal/harness/fakeplatform"
	"github.com/PublicAI01/trajector-cli/internal/platform"
	"github.com/PublicAI01/trajector-cli/internal/spool"
)

// writePending pins a batch id to the records it holds, in the shape
// the uploader writes today: every record by its spool id and the kind
// it declares. The pending file is this package's documented on-disk
// contract, so a test may state the lease it wants rather than stage a
// failed upload to get one.
func writePending(t *testing.T, dir, batchID string, records ...spool.Entry) {
	t.Helper()
	held := make([]map[string]string, 0, len(records))
	for _, e := range records {
		held = append(held, map[string]string{"id": e.ID, "source": e.Kind.Source, "record_kind": e.Kind.RecordKind})
	}
	data, err := json.Marshal(map[string]any{"batch_id": batchID, "records": held})
	if err != nil {
		t.Fatal(err)
	}
	writePendingBytes(t, dir, data)
}

func TestResendPendingReadsOnlyItsOwnBatchsRecords(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file whatever its mode, so an unreadable record cannot be staged")
	}
	f := newFixture(t)
	f.server.StubFunc("POST", "/v1/batches", fakeplatform.Acknowledges(platform.Handshake{}))
	f.storeRawcall(t, "aaa-unrelated", time.Now().UTC())
	f.storeRawcall(t, "req-pending", time.Now().UTC().Add(time.Second))
	writePending(t, f.dir, "b-pinned", spool.Entry{Kind: envelope.KindRawcall, ID: "req-pending"})
	denyRead(t, f.spoolDir, "aaa-unrelated")

	// The flush still fails later, at the unreadable record, in a batch
	// after this one.
	res, _ := f.uploader.Flush(t.Context(), true)

	if res.Batches != 1 {
		t.Fatalf("batches = %d, want the pending batch resent", res.Batches)
	}
	if n := f.uploadCount(); n != 1 {
		t.Fatalf("service saw %d requests, want 1", n)
	}
	parts, err := fakeplatform.Parts(f.server.Requests()[0])
	if err != nil {
		t.Fatal(err)
	}
	env := string(parts["batch"])
	if !strings.Contains(env, `"b-pinned"`) || !strings.Contains(env, "req-pending") {
		t.Errorf("uploaded envelope = %s, want the pinned id carrying req-pending", env)
	}
	if strings.Contains(env, "aaa-unrelated") {
		t.Errorf("uploaded envelope carried a record outside the pending batch: %s", env)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "pending.json")); !os.IsNotExist(err) {
		t.Errorf("the acknowledged lease was not released: %v", err)
	}
}

// denyRead makes one stored rawcall unopenable, standing in for a record
// this machine cannot read — a permission the user changed, a failing
// disk. The file stays listed, so every reader still meets it.
func denyRead(t *testing.T, spoolDir, id string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(spoolDir, "*", id+".json"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("locating the stored rawcall %s: %v (matches: %v)", id, err, matches)
	}
	if err := os.Chmod(matches[0], 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(matches[0], 0o600) })
}
