// Package fakeplatform is a scripted stand-in for the trajector service
// API. Upload and pairing seam tests stub endpoints per method and path
// and assert against the recorded requests; a repository assessment is
// stubbed with StoresRepoAssessment or AnswersRepoAssessment and read
// back with RepoAssessmentBody. An accepted upload is
// answered by Acknowledges, from a Handshake in the client's own wire
// struct, or by Echoes, from a body a shared fixture gives verbatim;
// both echo the batch id the upload carried.
package fakeplatform

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/PublicAI01/trajector-cli/internal/batch"
	"github.com/PublicAI01/trajector-cli/internal/platform"
)

// Request is one HTTP request the fake service received.
type Request struct {
	Method string
	// URL is the full request URI including any query string.
	URL    string
	Header http.Header
	Body   []byte
}

// Response is one scripted response for a stubbed endpoint.
type Response struct {
	// Status defaults to 200.
	Status int
	Header http.Header
	Body   []byte
}

// PairableAs scripts a complete pairing flow that ends paired as
// deviceToken. The bodies are the client's own wire structs, so a
// renamed field breaks here at compile time instead of at decode time
// in every test that spelled the shape by hand.
func (s *Server) PairableAs(pairingID, deviceToken string) {
	s.stubPairingStart(pairingID)
	s.stubPaired(pairingID, deviceToken)
}

// PairableAsAfterOutage scripts a pairing whose first status check
// fails with a service-side error before ending paired as deviceToken.
func (s *Server) PairableAsAfterOutage(pairingID, deviceToken string) {
	s.stubPairingStart(pairingID)
	s.stubPairingOutage(pairingID)
	s.stubPaired(pairingID, deviceToken)
}

// PairingOutage scripts a pairing whose every status check fails with a
// service-side error.
func (s *Server) PairingOutage(pairingID string) {
	s.stubPairingStart(pairingID)
	s.stubPairingOutage(pairingID)
}

// PairingVanishes scripts a pairing the service no longer recognizes.
func (s *Server) PairingVanishes(pairingID string) {
	s.stubPairingStart(pairingID)
	s.Stub("GET", "/v1/pairings/"+pairingID, JSON(404, map[string]any{"error": "unknown pairing"}))
}

// PairingExpires scripts a pairing whose link expires before approval.
func (s *Server) PairingExpires(pairingID string) {
	s.stubPairingStart(pairingID)
	s.Stub("GET", "/v1/pairings/"+pairingID, JSON(200, platform.PairingResult{
		Status: platform.PairingExpired,
	}))
}

func (s *Server) stubPairingStart(pairingID string) {
	s.Stub("POST", "/v1/pairings", JSON(200, platform.Pairing{
		PairingID:       pairingID,
		VerificationURL: "https://example.com/pair/" + pairingID,
		UserCode:        "ABCD-1234",
		PollIntervalMS:  1,
	}))
}

func (s *Server) stubPaired(pairingID, deviceToken string) {
	s.Stub("GET", "/v1/pairings/"+pairingID, JSON(200, platform.PairingResult{
		Status:      platform.PairingPaired,
		DeviceToken: deviceToken,
	}))
}

func (s *Server) stubPairingOutage(pairingID string) {
	s.Stub("GET", "/v1/pairings/"+pairingID, JSON(502, map[string]any{"error": "bad gateway"}))
}

// upgradeRefusal is the body of a version refusal. The minimum version
// travels in the handshake's own field, so the one spelling of that
// field is the client's; the rest of the body is spelled here because
// no client type declares it.
type upgradeRefusal struct {
	platform.Handshake
	Error   string `json:"error"`
	Message string `json:"message,omitempty"`
}

// authorizationRefusal is the body of a data-authorization refusal.
type authorizationRefusal struct {
	Error        string `json:"error"`
	AuthorizeURL string `json:"authorize_url,omitempty"`
	Message      string `json:"message,omitempty"`
}

// Refuses426 is the service refusing uploads from this client version.
// Both details are optional: the service may name the minimum it will
// keep accepting, wording for the user, or neither — the refusal stands
// either way, which is what makes this one stimulus rather than three.
func Refuses426(minClientVersion, message string) Response {
	return JSON(http.StatusUpgradeRequired, upgradeRefusal{
		MinClientVersion: minClientVersion,
		Error:            "cli_upgrade_required",
		Message:          message,
	})
}

// Refuses451 is the service refusing this account's uploads until its
// data authorization is complete. Like Refuses426 both details are
// optional and the refusal stands without them.
func Refuses451(authorizeURL, message string) Response {
	return JSON(http.StatusUnavailableForLegalReasons, authorizationRefusal{
		Error:        "data_authorization_required",
		AuthorizeURL: authorizeURL,
		Message:      message,
	})
}

// accountRefusal is the body of a 403 that refuses this account.
type accountRefusal struct {
	Error   string `json:"error"`
	Message string `json:"message,omitempty"`
}

// RefusesAccount is the service refusing uploads from this account with
// a 403 whose body names why in code. The message is optional.
func RefusesAccount(code, message string) Response {
	return JSON(http.StatusForbidden, accountRefusal{Error: code, Message: message})
}

// acknowledgement is the body of an accepted upload. Its Notice shadows
// the handshake's own field: the handshake leaves an empty notice out,
// and a notice the service clears is sent present and empty.
type acknowledgement struct {
	BatchID string `json:"batch_id"`
	platform.Handshake
	Notice *string `json:"notice,omitempty"`
}

// Acknowledges answers an upload with a 200 that echoes the batch id the
// upload carried and sends handshake in the client's own wire struct. An
// upload whose envelope names no batch id, or whose index gives two
// records the same bytes, is answered with status 590, so a test never
// passes against an acknowledgement of nothing. A
// handshake with ClearsNotice set is sent with the notice key present
// and empty, which is how the service withdraws a notice it gave before.
func Acknowledges(handshake platform.Handshake) func(Request) Response {
	return func(r Request) Response {
		ix, err := acceptedIndex(r)
		if err != nil {
			return JSON(590, map[string]any{"error": err.Error()})
		}
		body := acknowledgement{BatchID: ix.BatchID, Handshake: handshake}
		if handshake.Notice != "" || handshake.ClearsNotice {
			body.Notice = new(handshake.Notice)
		}
		return JSON(http.StatusOK, body)
	}
}

// Echoes answers an upload with status and body as given, except that
// the body's batch_id is the one the upload carried. The body is not
// changed. An upload that Acknowledges refuses is answered with status
// 590 here too.
func Echoes(status int, body map[string]any) func(Request) Response {
	return func(r Request) Response {
		ix, err := acceptedIndex(r)
		if err != nil {
			return JSON(590, map[string]any{"error": err.Error()})
		}
		echoed := maps.Clone(body)
		if echoed == nil {
			echoed = map[string]any{}
		}
		echoed["batch_id"] = ix.BatchID
		return JSON(status, echoed)
	}
}

// acceptedIndex is the index of an upload the service can take record by
// record: it names a batch id, and no two of its records share a byte.
func acceptedIndex(r Request) (batch.Index, error) {
	ix, err := UploadedIndex(r)
	if err != nil {
		return batch.Index{}, err
	}
	if ix.BatchID == "" {
		return batch.Index{}, errors.New("no batch id in envelope")
	}
	items := slices.DeleteFunc(slices.Clone(ix.Records), func(i batch.IndexItem) bool { return i.Size <= 0 })
	slices.SortFunc(items, func(a, b batch.IndexItem) int { return cmp.Compare(a.Offset, b.Offset) })
	for i := 1; i < len(items); i++ {
		if prev := items[i-1]; items[i].Offset < prev.Offset+prev.Size {
			return batch.Index{}, fmt.Errorf("records at offsets %d and %d overlap", prev.Offset, items[i].Offset)
		}
	}
	return ix, nil
}

// JSON builds a response with a JSON-encoded body.
func JSON(status int, v any) Response {
	body, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("fakeplatform: encoding stub body: %v", err))
	}
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	return Response{Status: status, Header: h, Body: body}
}

// Server is the fake service. Requests to endpoints without a stub fail
// loudly with status 590 so tests never pass against an accidental
// default.
type Server struct {
	HTTP *httptest.Server

	mu       sync.Mutex
	stubs    map[string][]func(Request) Response
	requests []Request
}

// New starts the fake service and shuts it down with the test.
func New(t *testing.T) *Server {
	t.Helper()
	s := &Server{stubs: map[string][]func(Request) Response{}}
	s.HTTP = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.HTTP.Close)
	return s
}

// URL returns the service base URL.
func (s *Server) URL() string { return s.HTTP.URL }

// Stub queues a response for the given method and path. Responses for
// the same endpoint are consumed in FIFO order; the last one is sticky
// so steady-state endpoints need a single stub.
func (s *Server) Stub(method, path string, resp Response) {
	s.StubFunc(method, path, func(Request) Response { return resp })
}

// StubFunc queues a response computed from the request, for endpoints
// whose reply must echo request content. Consumption order matches
// Stub.
func (s *Server) StubFunc(method, path string, respond func(Request) Response) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := method + " " + path
	s.stubs[key] = append(s.stubs[key], respond)
}

// Parts decodes a recorded multipart request body by form field name.
func Parts(r Request) (map[string][]byte, error) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return nil, fmt.Errorf("fakeplatform: parsing content type: %w", err)
	}
	if mediaType != "multipart/form-data" {
		return nil, fmt.Errorf("fakeplatform: content type %q is not multipart/form-data", mediaType)
	}
	mr := multipart.NewReader(bytes.NewReader(r.Body), params["boundary"])
	parts := map[string][]byte{}
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return parts, nil
		}
		if err != nil {
			return nil, fmt.Errorf("fakeplatform: reading multipart: %w", err)
		}
		data, err := io.ReadAll(p)
		if err != nil {
			return nil, fmt.Errorf("fakeplatform: reading part %q: %w", p.FormName(), err)
		}
		parts[p.FormName()] = data
	}
}

// Requests returns a snapshot of everything received so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, fmt.Sprintf("fakeplatform: reading body: %v", err), 590)
		return
	}
	recorded := Request{
		Method: r.Method,
		URL:    r.URL.RequestURI(),
		Header: r.Header.Clone(),
		Body:   body,
	}
	s.mu.Lock()
	s.requests = append(s.requests, recorded)
	key := r.Method + " " + r.URL.Path
	queue := s.stubs[key]
	var respond func(Request) Response
	found := len(queue) > 0
	if found {
		respond = queue[0]
		if len(queue) > 1 {
			s.stubs[key] = queue[1:]
		}
	}
	s.mu.Unlock()

	if !found {
		http.Error(w, fmt.Sprintf("fakeplatform: no stub for %s", key), 590)
		return
	}
	resp := respond(recorded)
	maps.Copy(w.Header(), resp.Header)
	status := resp.Status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	w.Write(resp.Body)
}

// RecordIDsBySource reads the index part of an upload and groups its
// record ids by source, in stream order. Every batch version that names
// a source is read, which is what lets one assertion cover the whole
// parallel period. It is for
// asserting what a receiver could route on without decompressing the
// records; it sends nothing and changes no stub.
func RecordIDsBySource(batchPart []byte) (map[string][]string, error) {
	ix, err := batch.ParseIndex(batchPart)
	if err != nil {
		return nil, fmt.Errorf("fakeplatform: %w", err)
	}
	groups := map[string][]string{}
	for _, item := range ix.Records {
		groups[item.Source] = append(groups[item.Source], item.RecordID)
	}
	return groups, nil
}

// UploadedIndex reads the index part of one recorded upload, for
// asserting which batch id carried which record ids. It sends nothing
// and changes no stub.
func UploadedIndex(r Request) (batch.Index, error) {
	parts, err := Parts(r)
	if err != nil {
		return batch.Index{}, err
	}
	ix, err := batch.ParseIndex(parts["batch"])
	if err != nil {
		return batch.Index{}, fmt.Errorf("fakeplatform: %w", err)
	}
	return ix, nil
}

// UploadedRecords decompresses the record stream of one recorded
// upload. It sends nothing and changes no stub.
func UploadedRecords(r Request) ([]byte, error) {
	parts, err := Parts(r)
	if err != nil {
		return nil, err
	}
	zr, err := zstd.NewReader(bytes.NewReader(parts["records"]))
	if err != nil {
		return nil, fmt.Errorf("fakeplatform: opening the record stream: %w", err)
	}
	defer zr.Close()
	stream, err := io.ReadAll(zr)
	if err != nil {
		return nil, fmt.Errorf("fakeplatform: decompressing the record stream: %w", err)
	}
	return stream, nil
}

// repoAssessmentsPath is the endpoint a repository assessment is sent
// to.
const repoAssessmentsPath = "/v1/repo-assessments"

// StoresRepoAssessment answers every repository assessment with a 200
// that names id, as the service does when it stores one.
func (s *Server) StoresRepoAssessment(id string) {
	s.Stub(http.MethodPost, repoAssessmentsPath, JSON(http.StatusOK, map[string]string{"id": id}))
}

// AnswersRepoAssessment answers every repository assessment with resp.
func (s *Server) AnswersRepoAssessment(resp Response) {
	s.Stub(http.MethodPost, repoAssessmentsPath, resp)
}

// RepoAssessments returns the repository assessments received so far.
func (s *Server) RepoAssessments() []Request {
	var got []Request
	for _, r := range s.Requests() {
		if r.Method == http.MethodPost && r.URL == repoAssessmentsPath {
			got = append(got, r)
		}
	}
	return got
}

// RepoAssessmentBody decompresses the body of one recorded repository
// assessment, which is always sent gzip-compressed. A body sent any
// other way is an error.
func RepoAssessmentBody(r Request) ([]byte, error) {
	if enc := r.Header.Get("Content-Encoding"); enc != "gzip" {
		return nil, fmt.Errorf("fakeplatform: repository assessment Content-Encoding is %q, not gzip", enc)
	}
	zr, err := gzip.NewReader(bytes.NewReader(r.Body))
	if err != nil {
		return nil, fmt.Errorf("fakeplatform: opening the repository assessment: %w", err)
	}
	defer zr.Close()
	body, err := io.ReadAll(zr)
	if err != nil {
		return nil, fmt.Errorf("fakeplatform: decompressing the repository assessment: %w", err)
	}
	return body, nil
}
