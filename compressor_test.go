package compressor

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// recorded is one request the stand-in API received.
type recorded struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

type reply struct {
	status int
	body   string
	header map[string]string
	delay  time.Duration
}

// stub is a local server that answers from a queue and records what it was sent.
type stub struct {
	*httptest.Server

	mu       sync.Mutex
	requests []recorded
	queue    []reply
}

func newStub(t *testing.T, replies ...reply) *stub {
	t.Helper()

	s := &stub{queue: replies}

	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		s.mu.Lock()
		s.requests = append(s.requests, recorded{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Body: body})

		if r.URL.Path == "/download" {
			s.mu.Unlock()
			io.WriteString(w, "smaller")

			return
		}

		if len(s.queue) == 0 {
			s.mu.Unlock()
			w.WriteHeader(599)
			io.WriteString(w, `{"code":"unexpected_request","message":"Nothing queued"}`)

			return
		}

		next := s.queue[0]
		s.queue = s.queue[1:]
		s.mu.Unlock()

		if next.delay > 0 {
			select {
			case <-time.After(next.delay):
			case <-r.Context().Done():
				return
			}
		}

		for name, value := range next.header {
			w.Header().Set(name, value)
		}

		if next.status == 0 {
			next.status = 200
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(next.status)
		io.WriteString(w, strings.ReplaceAll(next.body, "{base}", s.URL))
	}))

	t.Cleanup(s.Close)

	return s
}

func (s *stub) seen() []recorded {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]recorded(nil), s.requests...)
}

// client returns a client for the stub that does not really sleep, and the
// pauses it asked for.
func (s *stub) client(t *testing.T, options ...Option) (*Client, *[]time.Duration) {
	t.Helper()

	client, err := New("test-key", append([]Option{WithBaseURL(s.URL)}, options...)...)
	if err != nil {
		t.Fatal(err)
	}

	pauses := &[]time.Duration{}

	client.sleep = func(ctx context.Context, d time.Duration) error {
		*pauses = append(*pauses, d)

		return ctx.Err()
	}

	return client, pauses
}

const completed = `{"success":true,"id":"job_1","url":"{base}/download","input":{"name":"photo.png","type":"image","format":"png","mime":"image/png","size":1000,"sha1":"aa"},"output":{"name":"photo.png","type":"image","format":"png","mime":"image/png","size":250,"sha1":"bb"}}`

var ctx = context.Background()

func tempFile(t *testing.T, name, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

// parts reads a multipart request into its "data" JSON and its file.
func parts(t *testing.T, r recorded) (data string, filename string, file string) {
	t.Helper()

	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}

	reader := multipart.NewReader(bytes.NewReader(r.Body), params["boundary"])

	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		content, _ := io.ReadAll(part)

		switch part.FormName() {
		case "data":
			if part.FileName() != "" || part.Header.Get("Content-Type") != "application/json" {
				t.Errorf("the data part must be JSON without a file name, got %v", part.Header)
			}

			data = string(content)
		case "file":
			filename, file = part.FileName(), string(content)
		}
	}

	return data, filename, file
}

func TestNew(t *testing.T) {
	os.Unsetenv("COMPRESSOR_API_KEY")

	if _, err := New("  "); !errors.Is(err, ErrNoAPIKey) {
		t.Fatalf("want ErrNoAPIKey, got %v", err)
	}

	os.Setenv("COMPRESSOR_API_KEY", "from-env")
	defer os.Unsetenv("COMPRESSOR_API_KEY")

	client, err := New("")
	if err != nil || client.apiKey != "from-env" || client.baseURL != defaultBaseURL {
		t.Fatalf("got %+v, %v", client, err)
	}

	for _, option := range []Option{WithMaxRetries(-1), WithTimeout(0), WithHTTPClient(nil)} {
		if _, err := New("key", option); err == nil {
			t.Error("an invalid option was accepted")
		}
	}
}

func TestAccount(t *testing.T) {
	s := newStub(t, reply{body: `{"id":"req_1","account":{"id":"acc_1","max_file_size":128000000},"key":{"name":"Server","prefix":"abcd1234"},"quota":{"limit":5000,"used":1200,"remaining":3800,"resets_at":null}}`})
	client, _ := s.client(t)

	account, err := client.Account.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if account.Account.ID != "acc_1" || *account.Account.MaxFileSize != 128000000 || account.Key.Prefix != "abcd1234" || account.Quota.Remaining != 3800 || account.Quota.ResetsAt != nil {
		t.Errorf("got %+v", account)
	}

	request := s.seen()[0]

	if request.Method != "GET" || request.Path != "/v1/account" || request.Header.Get("Authorization") != "Bearer test-key" || !strings.HasPrefix(request.Header.Get("User-Agent"), "compressor-go/"+Version) {
		t.Errorf("got %+v", request)
	}
}

func TestUpload(t *testing.T) {
	s := newStub(t, reply{body: completed})
	client, _ := s.client(t)
	path := tempFile(t, `my "photo".png`, strings.Repeat("x", 1000))

	job, err := client.Upload(ctx, path, &Params{
		Image: &ImageParams{Compression: CompressionUltra, Resize: &ImageResize{Mode: "cover", Width: 640, Height: 480}, Output: &ImageOutput{Format: "webp"}},
		Extra: map[string]interface{}{"image": map[string]interface{}{"resize": map[string]interface{}{"gravity": "top"}}, "future": 1},
	})
	if err != nil {
		t.Fatal(err)
	}

	if job.ID != "job_1" || job.Status != StatusCompleted || job.SavedBytes() != 750 || job.SavedPercent() != 75 || job.Output.Size != 250 {
		t.Errorf("got %+v", job)
	}

	request := s.seen()[0]
	data, filename, file := parts(t, request)

	if request.Path != "/v1/upload" || filename != `my %22photo%22.png` || len(file) != 1000 {
		t.Errorf("got %s %q, %d bytes", request.Path, filename, len(file))
	}

	if want := `{"future":1,"image":{"compression":"ultra","output":{"format":"webp"},"resize":{"gravity":"top","height":480,"mode":"cover","width":640}}}`; data != want {
		t.Errorf("data part:\n got %s\nwant %s", data, want)
	}

	if key := request.Header.Get("Idempotency-Key"); len(key) != 36 || key[14] != '4' {
		t.Errorf("idempotency key %q is not a UUID v4", key)
	}

	if request.Header.Get("Content-Length") != fmt.Sprint(len(request.Body)) {
		t.Errorf("Content-Length %s for a body of %d bytes", request.Header.Get("Content-Length"), len(request.Body))
	}
}

func TestUploadWithoutParamsSendsOnlyTheFile(t *testing.T) {
	s := newStub(t, reply{body: completed})
	client, _ := s.client(t)

	if _, err := client.Upload(ctx, tempFile(t, "a.png", "abc"), nil); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(s.seen()[0].Body), `name="data"`) {
		t.Error("a data part was sent without params")
	}
}

func TestUploadErrors(t *testing.T) {
	s := newStub(t)
	client, _ := s.client(t)

	if _, err := client.Upload(ctx, filepath.Join(t.TempDir(), "missing.png"), nil); !os.IsNotExist(err) {
		t.Errorf("a missing file: got %v", err)
	}

	if _, err := client.Upload(ctx, t.TempDir(), nil); err == nil {
		t.Error("a directory was accepted")
	}

	if _, err := client.Upload(ctx, tempFile(t, "a.png", "x"), &Params{Headers: map[string]string{"a": "b"}}); err == nil {
		t.Error("Headers were accepted for an upload")
	}

	if _, err := client.Upload(ctx, tempFile(t, "a.png", "x"), nil, WithIdempotencyKey(strings.Repeat("k", 256))); err == nil {
		t.Error("a key of 256 characters was accepted")
	}

	if len(s.seen()) != 0 {
		t.Errorf("%d requests were sent", len(s.seen()))
	}
}

// onlyReader hides Seek, like a network stream.
type onlyReader struct{ io.Reader }

func TestUploadReader(t *testing.T) {
	s := newStub(t, reply{status: 503, body: `{"code":"unavailable","message":"Try again"}`}, reply{body: completed}, reply{body: completed})
	client, _ := s.client(t)

	// A seekable reader, part of it already read, is sent from where it stands
	// and again on the retry.
	seekable := strings.NewReader("skipped:file content")
	io.CopyN(io.Discard, seekable, 8)

	if _, err := client.UploadReader(ctx, seekable, "report.pdf", nil); err != nil {
		t.Fatal(err)
	}

	if _, err := client.UploadReader(ctx, onlyReader{strings.NewReader("streamed")}, "", nil); err != nil {
		t.Fatal(err)
	}

	requests := s.seen()

	for index, want := range []struct{ name, content string }{{"report.pdf", "file content"}, {"report.pdf", "file content"}, {"file", "streamed"}} {
		if _, filename, file := parts(t, requests[index]); filename != want.name || file != want.content {
			t.Errorf("request %d: got %q %q", index, filename, file)
		}
	}
}

func TestFetch(t *testing.T) {
	s := newStub(t, reply{body: completed})
	client, _ := s.client(t)

	_, err := client.Fetch(ctx, "https://example.com/video.mp4", &Params{
		Video:   &VideoParams{Output: &VideoOutput{Format: "webm", Codec: "vp9"}, Resize: &VideoResize{Width: 1280, Upscale: true}},
		Store:   &Store{ID: "abcdefghij", Bucket: "media", Path: "out/", Headers: map[string]string{"Cache-Control": "max-age=60"}},
		Headers: map[string]string{"x-api-token": "abc123"},
	}, WithIdempotencyKey("order-1234"))
	if err != nil {
		t.Fatal(err)
	}

	request := s.seen()[0]
	want := `{"headers":{"x-api-token":"abc123"},"store":{"bucket":"media","headers":{"Cache-Control":"max-age=60"},"id":"abcdefghij","path":"out/"},"url":"https://example.com/video.mp4","video":{"output":{"codec":"vp9","format":"webm"},"resize":{"upscale":true,"width":1280}}}`

	if request.Path != "/v1/fetch" || request.Header.Get("Content-Type") != "application/json" || request.Header.Get("Idempotency-Key") != "order-1234" || string(request.Body) != want {
		t.Errorf("got %s %v\n%s", request.Path, request.Header, request.Body)
	}

	if _, err := client.Fetch(ctx, " ", nil); err == nil {
		t.Error("an empty URL was accepted")
	}
}

func TestAsyncReturnsAtOnce(t *testing.T) {
	enqueued := reply{status: 202, body: `{"id":"job_2","status":"enqueued"}`}
	s := newStub(t, enqueued, enqueued, enqueued)
	client, pauses := s.client(t)

	for _, params := range []*Params{{Async: true}, {Webhook: &Webhook{URL: "https://example.com/hook"}}, {Extra: map[string]interface{}{"async": true}}} {
		job, err := client.Fetch(ctx, "https://example.com/a.png", params)
		if err != nil {
			t.Fatal(err)
		}

		if job.ID != "job_2" || job.Status != StatusEnqueued || job.URL != "" || job.SavedBytes() != 0 {
			t.Errorf("got %+v", job)
		}
	}

	if len(*pauses) != 0 || len(s.seen()) != 3 {
		t.Errorf("it polled: %v, %d requests", *pauses, len(s.seen()))
	}

	if _, err := (&Job{ID: "job_2", Status: StatusEnqueued}).Bytes(ctx); err == nil {
		t.Error("an enqueued job was downloaded")
	}
}

func TestWaitsForAJobTheAPIMovedToTheBackground(t *testing.T) {
	s := newStub(t,
		reply{status: 202, body: `{"id":"job_3","status":"enqueued"}`},
		reply{body: `{"id":"job_3","status":"processing"}`},
		reply{body: `{"id":"job_3","status":"processing"}`},
		reply{body: strings.Replace(completed, `"id":"job_1"`, `"id":"job_3","status":"completed"`, 1)},
	)
	client, pauses := s.client(t)

	job, err := client.Upload(ctx, tempFile(t, "big.mov", "x"), nil)
	if err != nil {
		t.Fatal(err)
	}

	if job.ID != "job_3" || job.Status != StatusCompleted {
		t.Errorf("got %+v", job)
	}

	if want := []time.Duration{time.Second, 1500 * time.Millisecond, 2250 * time.Millisecond}; fmt.Sprint(*pauses) != fmt.Sprint(want) {
		t.Errorf("pauses %v, want %v", *pauses, want)
	}

	if last := s.seen()[3]; last.Path != "/v1/jobs/job_3" || last.Header.Get("Idempotency-Key") != "" {
		t.Errorf("got %+v", last)
	}
}

func TestPollsAfterAJobTimeout(t *testing.T) {
	s := newStub(t,
		reply{status: 504, body: `{"success":false,"status":504,"code":"job_timeout","id":"job_4","message":"Still processing"}`},
		reply{body: strings.Replace(completed, `"id":"job_1"`, `"id":"job_4","status":"completed"`, 1)},
	)
	client, _ := s.client(t)

	job, err := client.Fetch(ctx, "https://example.com/long.mp4", nil)
	if err != nil || job.ID != "job_4" {
		t.Fatalf("got %+v, %v", job, err)
	}

	if requests := s.seen(); len(requests) != 2 || requests[1].Path != "/v1/jobs/job_4" {
		t.Errorf("got %+v", requests)
	}
}

func TestFailedJob(t *testing.T) {
	failed := `{"id":"job_5","status":"failed","error":{"code":"corrupt_file","message":"The file is damaged"}}`
	s := newStub(t, reply{body: failed}, reply{body: failed}, reply{body: failed})
	client, _ := s.client(t)

	_, err := client.Fetch(ctx, "https://example.com/a.png", nil)

	var jobFailed *JobFailedError

	if !errors.As(err, &jobFailed) || jobFailed.Code != "corrupt_file" || jobFailed.Job.ID != "job_5" || !strings.Contains(err.Error(), "The file is damaged") {
		t.Fatalf("got %v", err)
	}

	// Get returns it; Wait reports it.
	if job, err := client.Jobs.Get(ctx, "job_5"); err != nil || job.Status != StatusFailed || job.Error.Code != "corrupt_file" {
		t.Errorf("Get: got %+v, %v", job, err)
	}

	if _, err := client.Jobs.Wait(ctx, "job_5", nil); !errors.As(err, &jobFailed) {
		t.Errorf("Wait: got %v", err)
	}
}

func TestWaitTimeout(t *testing.T) {
	processing := reply{body: `{"id":"job a/b","status":"processing"}`}
	s := newStub(t, processing, processing)
	client, _ := s.client(t)

	// Time really passes here, so that the deadline is reached.
	client.sleep = sleep

	_, err := client.Jobs.Wait(ctx, "job a/b", &WaitOptions{Interval: 20 * time.Millisecond, Timeout: 30 * time.Millisecond})

	var timeout *WaitTimeoutError

	if !errors.As(err, &timeout) || timeout.JobID != "job a/b" {
		t.Fatalf("got %v", err)
	}

	if s.seen()[0].Path != "/v1/jobs/job a/b" {
		t.Errorf("the job ID was not escaped: %s", s.seen()[0].Path)
	}

	if _, err := client.Jobs.Wait(ctx, "", nil); err == nil {
		t.Error("an empty job ID was accepted")
	}
}

func TestRetries(t *testing.T) {
	unavailable := reply{status: 503, body: `{"code":"unavailable","message":"Try again"}`}

	t.Run("the same idempotency key on every attempt", func(t *testing.T) {
		s := newStub(t, unavailable, reply{status: 500, body: `oops`}, reply{body: completed})
		client, pauses := s.client(t)

		if _, err := client.Upload(ctx, tempFile(t, "a.png", "abc"), nil); err != nil {
			t.Fatal(err)
		}

		requests := s.seen()

		if len(requests) != 3 || requests[0].Header.Get("Idempotency-Key") != requests[2].Header.Get("Idempotency-Key") || !bytes.Equal(requests[0].Body, requests[2].Body) {
			t.Errorf("%d requests, or the retries differ", len(requests))
		}

		if len(*pauses) != 2 || (*pauses)[0] > 500*time.Millisecond || (*pauses)[0] < 375*time.Millisecond || (*pauses)[1] > time.Second || (*pauses)[1] < 750*time.Millisecond {
			t.Errorf("pauses %v", *pauses)
		}
	})

	t.Run("gives up after the limit", func(t *testing.T) {
		s := newStub(t, unavailable, unavailable, unavailable, unavailable)
		client, _ := s.client(t)

		_, err := client.Account.Get(ctx)

		if !errors.Is(err, ErrServer) || len(s.seen()) != 3 {
			t.Errorf("got %v after %d requests", err, len(s.seen()))
		}

		if _, err := client.Account.Get(ctx, WithRequestMaxRetries(0)); !errors.Is(err, ErrServer) || len(s.seen()) != 4 {
			t.Errorf("got %v after %d requests", err, len(s.seen()))
		}
	})

	t.Run("waits as long as Retry-After says", func(t *testing.T) {
		s := newStub(t, reply{status: 429, body: `{"code":"rate_limit_exceeded","message":"Slow down"}`, header: map[string]string{"Retry-After": "7"}}, reply{body: `{}`})
		client, pauses := s.client(t)

		if _, err := client.Account.Get(ctx); err != nil || fmt.Sprint(*pauses) != fmt.Sprint([]time.Duration{7 * time.Second}) {
			t.Errorf("got %v, pauses %v", err, *pauses)
		}
	})

	t.Run("does not wait longer than a minute", func(t *testing.T) {
		s := newStub(t, reply{status: 429, body: `{"code":"rate_limit_exceeded","message":"Slow down"}`, header: map[string]string{"Retry-After": "120"}})
		client, pauses := s.client(t)

		_, err := client.Account.Get(ctx)

		var apiError *APIError

		if !errors.As(err, &apiError) || !errors.Is(err, ErrRateLimit) || apiError.RetryAfter != 2*time.Minute || len(*pauses) != 0 {
			t.Errorf("got %v, pauses %v", err, *pauses)
		}
	})

	t.Run("does not retry a client error or a job timeout", func(t *testing.T) {
		s := newStub(t, reply{status: 404, body: `{"code":"job_not_found","message":"No such job","id":"req_9"}`})
		client, _ := s.client(t)

		if _, err := client.Jobs.Get(ctx, "nope"); !errors.Is(err, ErrNotFound) || len(s.seen()) != 1 {
			t.Errorf("got %v after %d requests", err, len(s.seen()))
		}
	})

	t.Run("retries a connection error", func(t *testing.T) {
		s := newStub(t)
		client, pauses := s.client(t)

		s.Close()

		_, err := client.Account.Get(ctx)

		var connection *ConnectionError

		if !errors.As(err, &connection) || connection.Timeout() || len(*pauses) != 2 {
			t.Errorf("got %v, pauses %v", err, *pauses)
		}
	})
}

func TestErrors(t *testing.T) {
	cases := []struct {
		status int
		body   string
		kind   error
	}{
		{400, `{"code":"invalid_json","message":"Bad JSON"}`, ErrBadRequest},
		{401, `{"code":"invalid_api_key","message":"Unknown API Key"}`, ErrAuthentication},
		{402, `{"code":"quota_exceeded","message":"Quota used up"}`, ErrQuotaExceeded},
		{403, `{"code":"api_access_not_included","message":"Upgrade"}`, ErrPermissionDenied},
		{404, `{"code":"job_not_found","message":"No such job"}`, ErrNotFound},
		{413, `{"code":"file_too_large","message":"Too large"}`, ErrFileTooLarge},
		{415, `{"code":"unsupported_format","message":"Unsupported"}`, ErrUnsupportedMedia},
		{422, `{"code":"fetch_failed","message":"Could not fetch"}`, ErrUnprocessable},
		{504, `{"code":"gateway_timeout","message":"Timeout"}`, ErrServer},
	}

	for _, test := range cases {
		s := newStub(t, reply{status: test.status, body: test.body, header: map[string]string{"X-Request-Id": "req_header"}})
		client, _ := s.client(t, WithMaxRetries(0))

		_, err := client.Account.Get(ctx)

		var apiError *APIError

		if !errors.As(err, &apiError) || !errors.Is(err, test.kind) || apiError.Status != test.status || apiError.RequestID != "req_header" || apiError.Code == "" {
			t.Errorf("%d: got %v", test.status, err)
		}

		if test.kind != ErrUnprocessable && errors.Is(err, ErrUnprocessable) {
			t.Errorf("%d also matches ErrUnprocessable", test.status)
		}
	}

	s := newStub(t,
		reply{status: 422, body: `{"success":false,"status":422,"code":"validation_failed","id":"req_7","message":"Validation failed","errors":[{"field":"image.resize.width","message":"must be at most 3840"}]}`},
		reply{status: 502, body: `<html>Bad Gateway</html>`},
		reply{body: `not json`},
	)
	client, _ := s.client(t, WithMaxRetries(0))

	_, err := client.Fetch(ctx, "https://example.com/a.png", nil)

	var apiError *APIError

	if !errors.As(err, &apiError) || !errors.Is(err, ErrValidation) || !errors.Is(err, ErrUnprocessable) || apiError.RequestID != "req_7" || len(apiError.Errors) != 1 || apiError.Errors[0].Field != "image.resize.width" {
		t.Errorf("validation: got %v", err)
	}

	if want := "compressor: Validation failed (HTTP 422, validation_failed, request req_7)"; err.Error() != want {
		t.Errorf("got %q, want %q", err.Error(), want)
	}

	if _, err := client.Account.Get(ctx); !errors.As(err, &apiError) || apiError.Message != "HTTP 502" || string(apiError.Body) != "<html>Bad Gateway</html>" {
		t.Errorf("an HTML error: got %v", err)
	}

	if _, err := client.Account.Get(ctx); !errors.As(err, &apiError) || apiError.Status != 200 {
		t.Errorf("a 200 that is not JSON: got %v", err)
	}
}

func TestTimeoutAndCancel(t *testing.T) {
	s := newStub(t, reply{delay: 2 * time.Second, body: `{}`}, reply{delay: 2 * time.Second, body: `{}`})
	client, _ := s.client(t, WithMaxRetries(0))

	_, err := client.Account.Get(ctx, WithRequestTimeout(30*time.Millisecond))

	var connection *ConnectionError

	if !errors.As(err, &connection) || !connection.Timeout() || !strings.Contains(err.Error(), "timed out after 30ms") {
		t.Errorf("timeout: got %v", err)
	}

	cancelled, cancel := context.WithCancel(ctx)

	time.AfterFunc(30*time.Millisecond, cancel)

	if _, err := client.Account.Get(cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("cancel: got %v", err)
	}
}

func TestDownload(t *testing.T) {
	s := newStub(t, reply{body: completed})
	client, _ := s.client(t)

	job, err := client.Fetch(ctx, "https://example.com/photo.png", nil)
	if err != nil {
		t.Fatal(err)
	}

	directory := t.TempDir()
	path := filepath.Join(directory, "photo.min.png")

	if err := job.Download(ctx, path); err != nil {
		t.Fatal(err)
	}

	if content, _ := os.ReadFile(path); string(content) != "smaller" {
		t.Errorf("got %q", content)
	}

	if entries, _ := os.ReadDir(directory); len(entries) != 1 {
		t.Errorf("a partial file was left behind: %v", entries)
	}

	if data, err := job.Bytes(ctx); err != nil || string(data) != "smaller" {
		t.Errorf("Bytes: got %q, %v", data, err)
	}

	// The download is a signed link: the API key stays home.
	if download := s.seen()[1]; download.Path != "/download" || download.Header.Get("Authorization") != "" {
		t.Errorf("got %+v", download)
	}

	job.URL = s.URL + "/gone"

	if err := job.Download(ctx, path); !errors.Is(err, ErrServer) {
		t.Errorf("a failed download: got %v", err)
	}
}

func sign(payload string, secret string, timestamp int64) string {
	mac := hmac.New(sha256.New, []byte(secret))

	fmt.Fprintf(mac, "%d.%s", timestamp, payload)

	return fmt.Sprintf("t=%d,v1=%s", timestamp, hex.EncodeToString(mac.Sum(nil)))
}

func TestVerifyWebhook(t *testing.T) {
	const secret = "whsec_test"

	payload := `{"id":"job_9","status":"completed","url":"https://files.example.com/out.webp","input":{"name":"a.png","type":"image","format":"png","mime":"image/png","size":200,"sha1":"aa"},"output":{"name":"a.webp","type":"image","format":"webp","mime":"image/webp","size":50,"sha1":"bb"}}`
	now := time.Now().Unix()

	job, err := VerifyWebhook([]byte(payload), sign(payload, secret, now), secret)
	if err != nil || job.ID != "job_9" || job.SavedPercent() != 75 || job.Output.Format != "webp" {
		t.Fatalf("got %+v, %v", job, err)
	}

	// A rotated secret: several signatures, one of which matches.
	header := "t=" + fmt.Sprint(now) + ",v1=" + strings.Repeat("0", 64) + "," + strings.SplitN(sign(payload, secret, now), ",", 2)[1]

	if _, err := VerifyWebhook([]byte(payload), header, secret); err != nil {
		t.Errorf("two signatures: %v", err)
	}

	old := sign(payload, secret, now-3600)

	if _, err := VerifyWebhookWithTolerance([]byte(payload), old, secret, 0); err != nil {
		t.Errorf("any age: %v", err)
	}

	notAJob := `{"hello":"world"}`

	for name, test := range map[string][3]string{
		"another secret":    {payload, sign(payload, "other", now), secret},
		"a changed payload": {payload + " ", sign(payload, secret, now), secret},
		"an old delivery":   {payload, old, secret},
		"no header":         {payload, "", secret},
		"a malformed one":   {payload, "v1=abc", secret},
		"no secret":         {payload, sign(payload, secret, now), ""},
		"not a job":         {notAJob, sign(notAJob, secret, now), secret},
		"not JSON":          {"nope", sign("nope", secret, now), secret},
	} {
		_, err := VerifyWebhook([]byte(test[0]), test[1], test[2])

		var verification *WebhookVerificationError

		if !errors.As(err, &verification) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestParamsEncoding(t *testing.T) {
	var none *Params

	if object, err := none.object(); err != nil || len(object) != 0 {
		t.Errorf("nil params: got %v, %v", object, err)
	}

	object, _ := (&Params{Audio: &AudioParams{Output: &AudioOutput{Format: "opus"}}, Document: &DocumentParams{Compression: CompressionMedium}}).object()
	encoded, _ := json.Marshal(object)

	if want := `{"audio":{"output":{"format":"opus"}},"document":{"compression":"medium"}}`; string(encoded) != want {
		t.Errorf("got %s", encoded)
	}
}
