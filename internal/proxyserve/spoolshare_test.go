package proxyserve_test

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/apiproxy"
	"github.com/PublicAI01/trajector-cli/internal/harness/fakeplatform"
	"github.com/PublicAI01/trajector-cli/internal/harness/fakeupstream"
	"github.com/PublicAI01/trajector-cli/internal/harness/proxytest"
	"github.com/PublicAI01/trajector-cli/internal/platform"
)

var earlierSessionSizes = []int{22916, 32488, 41948, 51992, 64700, 78696, 95052, 126840, 177212, 348116}

func earlierSession(i int) string {
	size := earlierSessionSizes[i%len(earlierSessionSizes)]
	var b strings.Builder
	for n := 0; b.Len() < size; n++ {
		fmt.Fprintf(&b, `{"type":"assistant","message":{"id":"msg_fake_%d_%d","role":"assistant","content":[{"type":"text","text":"%s"}]}}`+"\n", i, n, strings.Repeat("fake filler text ", 50))
	}
	return b.String()
}

type arrivals struct {
	mu       sync.Mutex
	rawcalls map[string]int
	segments map[string]int
}

func (a *arrivals) note(r fakeplatform.Request) {
	ix, err := fakeplatform.UploadedIndex(r)
	if err != nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, it := range ix.Records {
		if it.Endpoint != "" {
			a.rawcalls[it.RecordID]++
			continue
		}
		a.segments[it.RecordID]++
	}
}

func (e *env) exchange(upstream *fakeupstream.Server, id string, body []byte) {
	e.t.Helper()
	upstream.Enqueue(fakeupstream.Response{Body: fmt.Appendf(nil, `{"id":%q,"pad":%q}`, id, body)})
	req, err := http.NewRequestWithContext(e.t.Context(), http.MethodPost, "http://"+e.assembly.Addr+"/t/tok-proj/v1/messages", strings.NewReader(`{"m":1}`))
	if err != nil {
		e.t.Fatal(err)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
}

func TestAFirstReadOfEarlierSessionsLeavesRoomForRawcallsWhileUploadsWait(t *testing.T) {
	proxytest.RequireSessionSources(t)
	e := newEnv(t)
	e.sandbox.SeedHandshake(proxytest.Handshake{SpoolQuotaBytes: 8 << 20, FlushBytes: 1 << 20})
	upstream := fakeupstream.New(t)
	root := t.TempDir()
	hash := proxytest.ProjectIDHash(root)
	e.sandbox.GrantProject(proxytest.Grant{Token: "tok-proj", ProjectIDHash: hash, RootPath: root, Upstream: upstream.URL()})

	got := &arrivals{rawcalls: map[string]int{}, segments: map[string]int{}}
	uploading := make(chan struct{})
	ack := fakeplatform.Acknowledges(platform.Handshake{})
	e.service.StubFunc("POST", "/v1/batches", func(r fakeplatform.Request) fakeplatform.Response {
		<-uploading
		got.note(r)
		return ack(r)
	})

	const sessions, rawcalls = 100, 60
	dir := filepath.Join(t.TempDir(), "-work-sample")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for i := range sessions {
		path := filepath.Join(dir, fmt.Sprintf("00000000-0000-4000-8000-%012d.jsonl", i))
		if err := os.WriteFile(path, []byte(earlierSession(i)), 0o600); err != nil {
			t.Fatal(err)
		}
		e.sandbox.RegisterSessionFile(hash, path, "")
		paths = append(paths, path)
	}

	served := e.serve(io.Discard, io.Discard)
	e.waitHealthy()
	defer e.stopServed(served)
	resume := sync.OnceFunc(func() { close(uploading) })
	defer resume()

	now := time.Now()
	for _, path := range paths {
		if err := e.registry().Warm(hash, path, 0, now); err != nil {
			t.Fatal(err)
		}
	}
	unread := func() []string {
		files, err := e.registry().Files(hash)
		if err != nil {
			t.Fatal(err)
		}
		var left []string
		for _, f := range files {
			if st, err := os.Stat(f.Path); err != nil || f.Offset < st.Size() {
				left = append(left, f.Path)
			}
		}
		return left
	}
	for _, path := range paths {
		if status := e.progress(apiproxy.Progress{ProjectIDHash: hash, Path: path, End: true}); status != http.StatusAccepted {
			t.Fatalf("progress for %s answered %d, want %d", path, status, http.StatusAccepted)
		}
	}
	if len(unread()) == 0 {
		t.Fatal("every session file was read to its end, want more of them than the spool takes while uploads wait")
	}

	body := []byte(strings.Repeat("r", 16<<10))
	for i := range rawcalls {
		e.exchange(upstream, fmt.Sprintf("msg_fake_%03d", i), body)
	}
	var refused apiproxy.DroppedReason
	if !eventually(t, 10*time.Second, func() bool {
		dropped, err := apiproxy.ReadDropped(e.assembly.Layout.DroppedCaptures())
		if err != nil {
			t.Fatal(err)
		}
		refused = dropped.SpoolFull()
		return len(e.sandbox.Rawcalls())+refused.Count == rawcalls
	}) {
		t.Fatalf("rawcalls stored %d and refused %d, want all %d accounted for", len(e.sandbox.Rawcalls()), refused.Count, rawcalls)
	}
	if refused.Count != 0 {
		t.Errorf("a full spool refused %d rawcalls (%d bytes) while session files were read, want none", refused.Count, refused.Bytes)
	}

	resume()
	if !eventually(t, 5*time.Minute, func() bool {
		left := unread()
		for _, path := range left {
			e.progress(apiproxy.Progress{ProjectIDHash: hash, Path: path, End: true})
		}
		e.flush()
		if len(left) > 0 {
			return false
		}
		return len(e.sandbox.Records()) == 0 && len(e.sandbox.Rawcalls()) == 0
	}) {
		t.Fatal("the session files were not all read and sent once uploads resumed")
	}
	got.mu.Lock()
	defer got.mu.Unlock()
	if len(got.segments) != sessions {
		t.Errorf("segments arrived %d, want one for each of the %d session files", len(got.segments), sessions)
	}
	for id, n := range got.segments {
		if n != 1 {
			t.Errorf("segment %s arrived %d times, want once", id, n)
		}
	}
	if len(got.rawcalls) != rawcalls {
		t.Errorf("rawcalls arrived %d, want %d", len(got.rawcalls), rawcalls)
	}
}
