package proxyserve_test

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PublicAI01/trajector-cli/internal/apiproxy"
	"github.com/PublicAI01/trajector-cli/internal/follow"
	"github.com/PublicAI01/trajector-cli/internal/harness/fakeplatform"
	"github.com/PublicAI01/trajector-cli/internal/harness/proxytest"
	"github.com/PublicAI01/trajector-cli/internal/platform"
	"github.com/PublicAI01/trajector-cli/internal/proxyserve"
	"github.com/PublicAI01/trajector-cli/internal/sessionread"
)

type heldReads struct {
	*env
	hash   string
	paths  []string
	got    *arrivals
	resume func()
}

func newHeldReads(t *testing.T, sessions int) *heldReads {
	t.Helper()
	proxytest.RequireSessionSources(t)
	e := newEnv(t)
	e.sandbox.SeedHandshake(proxytest.Handshake{SpoolQuotaBytes: 1 << 20, FlushBytes: 128 << 10})
	root := t.TempDir()
	hash := proxytest.ProjectIDHash(root)
	e.sandbox.GrantProject(proxytest.Grant{Token: "tok-proj", ProjectIDHash: hash, RootPath: root, Upstream: "https://api.anthropic.com"})

	got := &arrivals{rawcalls: map[string]int{}, segments: map[string]int{}}
	var uploading atomic.Bool
	ack := fakeplatform.Acknowledges(platform.Handshake{})
	e.service.StubFunc("POST", "/v1/batches", func(r fakeplatform.Request) fakeplatform.Response {
		if !uploading.Load() {
			return fakeplatform.Response{Status: http.StatusServiceUnavailable}
		}
		got.note(r)
		return ack(r)
	})

	dir := filepath.Join(t.TempDir(), "-work-sample")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	h := &heldReads{env: e, hash: hash, got: got, resume: func() { uploading.Store(true) }}
	for i := range sessions {
		path := filepath.Join(dir, fmt.Sprintf("00000000-0000-4000-8000-%012d.jsonl", i))
		if err := os.WriteFile(path, []byte(earlierSession(i)), 0o600); err != nil {
			t.Fatal(err)
		}
		e.sandbox.RegisterSessionFile(hash, path, "")
		h.paths = append(h.paths, path)
	}
	return h
}

func (h *heldReads) unread() []string {
	h.t.Helper()
	files, err := h.registry().Files(h.hash)
	if err != nil {
		h.t.Fatal(err)
	}
	var left []string
	for _, f := range files {
		if st, err := os.Stat(f.Path); err != nil || f.Offset < st.Size() {
			left = append(left, f.Path)
		}
	}
	return left
}

func (h *heldReads) readEach() {
	h.t.Helper()
	for _, path := range h.paths {
		if status := h.progress(apiproxy.Progress{ProjectIDHash: h.hash, Path: path, End: true}); status != http.StatusAccepted {
			h.t.Fatalf("progress for %s answered %d, want %d", path, status, http.StatusAccepted)
		}
	}
	if len(h.unread()) == 0 {
		h.t.Fatal("every session file was read to its end, want more of them than the spool takes while uploads wait")
	}
}

func (h *heldReads) makeRoom() {
	h.t.Helper()
	h.resume()
	if !eventually(h.t, 20*time.Second, func() bool {
		h.flush()
		return len(h.sandbox.Records()) == 0
	}) {
		h.t.Fatalf("spool holds %d records once uploads resumed, want room again", len(h.sandbox.Records()))
	}
}

func (h *heldReads) wantEveryFileReadAndSentOnce(within time.Duration) {
	h.t.Helper()
	if !eventually(h.t, within, func() bool {
		h.flush()
		return len(h.unread()) == 0 && len(h.sandbox.Records()) == 0
	}) {
		h.t.Fatalf("%d of %d session files a full spool left unread are still unread once the spool had room again", len(h.unread()), len(h.paths))
	}
	if !eventually(h.t, 5*time.Second, func() bool {
		c, err := h.registry().Contents(h.hash)
		return err == nil && c.Unfinished == ""
	}) {
		h.t.Error("the project still reads as unfinished after every file was read to its end")
	}
	h.got.mu.Lock()
	defer h.got.mu.Unlock()
	if len(h.got.segments) != len(h.paths) {
		h.t.Errorf("segments arrived %d, want one for each of the %d session files", len(h.got.segments), len(h.paths))
	}
	for id, n := range h.got.segments {
		if n != 1 {
			h.t.Errorf("segment %s arrived %d times, want once", id, n)
		}
	}
}

func (h *heldReads) nameSessions(at time.Time) {
	h.t.Helper()
	for _, path := range h.paths {
		h.cool(h.hash, path)
		if err := h.registry().Warm(h.hash, path, 0, at); err != nil {
			h.t.Fatal(err)
		}
	}
}

func (h *heldReads) wantEveryFileCold() {
	h.t.Helper()
	files, err := h.registry().Files(h.hash)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, f := range files {
		if f.Hot(time.Now(), follow.ProcessAlive) {
			h.t.Fatalf("%s is hot, want every session file cold before the resident process starts", f.Path)
		}
	}
}

func (h *heldReads) readWithNoResidentProcess() bool {
	h.t.Helper()
	sp, err := proxyserve.OpenSpool(h.assembly.Layout)
	if err != nil {
		h.t.Fatal(err)
	}
	grants, err := h.assembly.Routes.All()
	if err != nil || len(grants) != 1 {
		h.t.Fatalf("grants = %+v, %v, want the one project", grants, err)
	}
	reader := sessionread.Reader{
		Registry:  h.registry(),
		Routes:    h.assembly.Routes,
		Spool:     sp,
		Version:   h.assembly.Version,
		ReaderLog: h.assembly.Layout.ReaderLog(),
		Home:      h.assembly.Home,
		Now:       time.Now,
	}
	return reader.Read(sessionread.ProjectOf(grants[0]), h.paths)
}

func TestFilesAFullSpoolLeftUnreadAreReadOnceItHasRoom(t *testing.T) {
	t.Run("after a day with no resident process", func(t *testing.T) {
		h := newHeldReads(t, 100)
		h.nameSessions(time.Now())
		served := h.serve(io.Discard, io.Discard)
		h.waitHealthy()
		h.readEach()
		h.stopServed(served)

		h.nameSessions(time.Now().Add(-25 * time.Hour))
		h.wantEveryFileCold()
		proxyserve.SetSweepInterval(t, 200*time.Millisecond)
		served = h.serve(io.Discard, io.Discard)
		h.waitHealthy()
		defer h.stopServed(served)
		h.makeRoom()
		h.wantEveryFileReadAndSentOnce(15 * time.Second)
	})

	t.Run("after their sessions ended", func(t *testing.T) {
		proxyserve.SetSweepInterval(t, 200*time.Millisecond)
		h := newHeldReads(t, 100)
		served := h.serve(io.Discard, io.Discard)
		h.waitHealthy()
		defer h.stopServed(served)
		for _, path := range h.paths {
			h.cool(h.hash, path)
		}
		h.readEach()
		h.makeRoom()
		h.wantEveryFileReadAndSentOnce(15 * time.Second)
	})

	t.Run("after a reading with no resident process stopped short of them", func(t *testing.T) {
		proxyserve.SetSweepInterval(t, 200*time.Millisecond)
		h := newHeldReads(t, 100)
		h.nameSessions(time.Now())
		if h.readWithNoResidentProcess() {
			t.Fatal("a reading of every session file went to its end, want it stopped by the full spool")
		}
		if len(h.unread()) == 0 {
			t.Fatal("every session file was read to its end, want more of them than the spool takes")
		}

		h.nameSessions(time.Now().Add(-25 * time.Hour))
		served := h.serve(io.Discard, io.Discard)
		h.waitHealthy()
		defer h.stopServed(served)
		h.makeRoom()
		h.wantEveryFileReadAndSentOnce(15 * time.Second)
	})
}

func TestASweepReadsNoFurtherFileOfAProjectOnceTheSpoolHadNoRoomForOne(t *testing.T) {
	proxytest.RequireSessionSources(t)
	e := newEnv(t)
	e.sandbox.SeedHandshake(proxytest.Handshake{SpoolQuotaBytes: 8 << 20, FlushBytes: 1 << 20})
	e.service.StubFunc("POST", "/v1/batches", func(fakeplatform.Request) fakeplatform.Response {
		return fakeplatform.Response{Status: http.StatusServiceUnavailable}
	})
	hash := e.enabledProject()
	tooLarge := e.sessionFile(hash, "a.jsonl", sizedSession(0, 7<<20))
	fits := e.sessionFile(hash, "b.jsonl", sessionLine)
	last := e.sessionFile(hash, "c.jsonl", sessionLine)
	named := time.Now().Add(-10 * time.Minute)
	for _, path := range []string{tooLarge, fits, last} {
		if err := e.registry().Warm(hash, path, 0, named); err != nil {
			t.Fatal(err)
		}
	}

	served := e.serve(io.Discard, io.Discard)
	e.waitHealthy()
	defer e.stopServed(served)

	if !eventually(t, 10*time.Second, func() bool { return e.entry(hash, last).QuietFor(time.Now()) < time.Minute }) {
		t.Fatalf("last file = %+v, want named again by the sweep on the way in", e.entry(hash, last))
	}
	if f := e.entry(hash, tooLarge); f.Offset != 0 {
		t.Fatalf("file larger than the room left = %+v, want it unread", f)
	}
	if f := e.entry(hash, fits); f.Offset != 0 || f.QuietFor(time.Now()) >= time.Minute {
		t.Errorf("file that fits the room left = %+v, want it named again and left unread once the spool had no room for an earlier file", f)
	}
}

func sizedSession(i, size int) string {
	var b strings.Builder
	for n := 0; b.Len() < size; n++ {
		fmt.Fprintf(&b, `{"type":"assistant","message":{"id":"msg_fake_%d_%d","role":"assistant","content":[{"type":"text","text":"%s"}]}}`+"\n", i, n, strings.Repeat("fake filler text ", 50))
	}
	return b.String()
}

func TestASweepThatReadsAProjectThroughCoolsTheQuietSessionsItRead(t *testing.T) {
	h := newHeldReads(t, 80)
	h.nameSessions(time.Now())
	if h.readWithNoResidentProcess() {
		t.Fatal("a reading of every session file went to its end, want it stopped by the full spool")
	}
	h.sandbox.SeedHandshake(proxytest.Handshake{SpoolQuotaBytes: 64 << 20, FlushBytes: 128 << 10})
	h.nameSessions(time.Now().Add(-11 * time.Minute))

	served := h.serve(io.Discard, io.Discard)
	h.waitHealthy()
	defer h.stopServed(served)

	if !eventually(t, 10*time.Second, func() bool {
		c, err := h.registry().Contents(h.hash)
		return err == nil && c.Unfinished == "" && len(h.unread()) == 0
	}) {
		t.Fatalf("%d session files unread after the sweep on the way in, want the project read through", len(h.unread()))
	}
	if !eventually(t, 5*time.Second, func() bool {
		files, err := h.registry().Files(h.hash)
		if err != nil {
			return false
		}
		for _, f := range files {
			if f.Hot(time.Now(), follow.ProcessAlive) {
				return false
			}
		}
		return true
	}) {
		files, _ := h.registry().Files(h.hash)
		hot := 0
		for _, f := range files {
			if f.Hot(time.Now(), follow.ProcessAlive) {
				hot++
			}
		}
		t.Errorf("%d of %d session files quiet for longer than the grace are still hot after the sweep read them through, want them cooled", hot, len(files))
	}
}
