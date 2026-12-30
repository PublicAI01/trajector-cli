package fakeplatform_test

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/PublicAI01/trajector-cli/internal/batch"
	"github.com/PublicAI01/trajector-cli/internal/envelope"
	"github.com/PublicAI01/trajector-cli/internal/harness/conformance"
	"github.com/PublicAI01/trajector-cli/internal/harness/fakeplatform"
	"github.com/PublicAI01/trajector-cli/internal/platform"
)

func TestUploadWhoseRecordsShareBytesIsNotAcknowledged(t *testing.T) {
	dir, tried := conformance.Find()
	if dir == "" {
		if os.Getenv(conformance.StrictEnv) == "1" {
			t.Fatalf("shared contract fixtures not found; looked in:\n  %s", strings.Join(tried, "\n  "))
		}
		t.Skipf("shared contract fixtures not found; looked in:\n  %s", strings.Join(tried, "\n  "))
	}
	cases, err := conformance.LoadIndexOverlaps(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no index-overlap fixtures: nothing was checked")
	}
	for _, c := range cases {
		t.Run(c.ID, func(t *testing.T) {
			want := http.StatusOK
			if c.Overlap {
				want = 590
			}
			upload := uploadOf(t, c.Items)
			if got := fakeplatform.Acknowledges(platform.Handshake{})(upload).Status; got != want {
				t.Errorf("Acknowledges = %d, want %d", got, want)
			}
			if got := fakeplatform.Echoes(http.StatusOK, nil)(upload).Status; got != want {
				t.Errorf("Echoes = %d, want %d", got, want)
			}
		})
	}
}

func uploadOf(t *testing.T, items []batch.IndexItem) fakeplatform.Request {
	t.Helper()
	index, err := json.Marshal(batch.Index{SchemaVersion: envelope.SchemaVersion, BatchID: "b-overlap", Records: items})
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	part, err := w.CreateFormField("batch")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(index); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return fakeplatform.Request{Header: http.Header{"Content-Type": {w.FormDataContentType()}}, Body: body.Bytes()}
}
