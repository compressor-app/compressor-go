package compressor

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"time"
)

// The statuses of a job.
const (
	StatusEnqueued   = "enqueued"
	StatusProcessing = "processing"
	StatusCompleted  = "completed"
	StatusFailed     = "failed"
)

// File describes a file, before or after processing.
type File struct {
	Name string `json:"name"`
	// Type is the kind of file, detected from its content: "image", "video",
	// "audio", "document", "webfile", "archive", "app" or "ebook".
	Type string `json:"type"`
	// Format is the detected format in lower case, such as "jpeg" or "pdf".
	Format string `json:"format"`
	MIME   string `json:"mime"`
	// Size in bytes.
	Size int64 `json:"size"`
	// SHA1 is the hash of the content, hex-encoded.
	SHA1 string `json:"sha1"`
}

// JobError says why a job failed.
type JobError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Job is a processing job: the result of Upload, Fetch, Jobs.Get and Jobs.Wait.
type Job struct {
	ID string `json:"id"`
	// Status is "enqueued", "processing", "completed" or "failed".
	Status string `json:"status"`
	// URL is where the processed file can be downloaded. Empty until the job
	// is completed. Unless a storage connector is used, it works for 2 hours.
	URL string `json:"url"`
	// Input and Output describe the file before and after. Nil until completed.
	Input  *File `json:"input"`
	Output *File `json:"output"`
	// Error is set when the status is "failed".
	Error *JobError `json:"error"`

	client *http.Client
}

// A synchronous result has no status: it is a finished job.
func (j *Job) normalize() {
	if j.Status == "" {
		j.Status = StatusCompleted
	}
}

// SavedBytes is the input size minus the output size. Zero until completed.
func (j *Job) SavedBytes() int64 {
	if j.Status != StatusCompleted || j.Input == nil || j.Output == nil {
		return 0
	}

	return j.Input.Size - j.Output.Size
}

// SavedPercent is the share of the input size that was saved, in percent with
// one decimal. Zero until completed.
func (j *Job) SavedPercent() float64 {
	if j.Status != StatusCompleted || j.Input == nil || j.Output == nil || j.Input.Size <= 0 {
		return 0
	}

	return math.Round(float64(j.SavedBytes())/float64(j.Input.Size)*1000) / 10
}

// Open starts the download of the processed file. The caller closes it.
// The URL is a signed storage link, so the API key is not sent.
func (j *Job) Open(ctx context.Context) (io.ReadCloser, error) {
	if j.Status != StatusCompleted || j.URL == "" {
		return nil, fmt.Errorf("compressor: job %s has no file to download: its status is %q, not %q", j.ID, j.Status, StatusCompleted)
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, j.URL, nil)
	if err != nil {
		return nil, err
	}

	request.Header.Set("User-Agent", userAgent)

	client := j.client

	if client == nil {
		client = http.DefaultClient
	}

	response, err := client.Do(request)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}

		// Without the URL, which is a signed link.
		var urlError *url.Error

		if errors.As(err, &urlError) {
			err = urlError.Err
		}

		return nil, &ConnectionError{Err: err}
	}

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		defer response.Body.Close()

		body, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))

		return nil, newAPIError(response.StatusCode, response.Header, body)
	}

	return response.Body, nil
}

// Download saves the processed file to path. The file appears under that
// name only once it is complete.
func (j *Job) Download(ctx context.Context, path string) error {
	if path == "" {
		return errors.New("compressor: Download: the path is empty")
	}

	body, err := j.Open(ctx)
	if err != nil {
		return err
	}

	defer body.Close()

	suffix, err := uuid()
	if err != nil {
		return err
	}

	partial := path + "." + suffix[:8] + ".part"

	file, err := os.Create(partial)
	if err != nil {
		return err
	}

	_, err = io.Copy(file, body)

	if closeErr := file.Close(); err == nil {
		err = closeErr
	}

	if err == nil {
		err = os.Rename(partial, path)
	}

	if err != nil {
		os.Remove(partial)

		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}

		return err
	}

	return nil
}

// Bytes downloads the processed file into memory.
func (j *Job) Bytes(ctx context.Context) ([]byte, error) {
	body, err := j.Open(ctx)
	if err != nil {
		return nil, err
	}

	defer body.Close()

	data, err := io.ReadAll(body)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}

		return nil, &ConnectionError{Err: err}
	}

	return data, nil
}

// JobsService reads the status and result of jobs.
type JobsService struct {
	client *Client
}

// Get returns a job in its current state. A failed job is returned, not
// reported as an error: check its Status.
func (s *JobsService) Get(ctx context.Context, id string, options ...RequestOption) (*Job, error) {
	if id == "" {
		return nil, errors.New("compressor: Jobs.Get: the job ID is empty")
	}

	config, err := s.client.config(false, options)
	if err != nil {
		return nil, err
	}

	job := &Job{client: s.client.httpClient}

	if err := s.client.do(ctx, &request{method: http.MethodGet, path: "/v1/jobs/" + url.PathEscape(id)}, config, job); err != nil {
		return nil, err
	}

	job.normalize()

	return job, nil
}

// WaitOptions changes how Jobs.Wait polls.
type WaitOptions struct {
	// Interval is the time before the first poll. The default is 1 second.
	// Later polls back off to at most 5 seconds (or Interval, when larger).
	Interval time.Duration
	// Timeout is when to give up. The default is 15 minutes.
	Timeout time.Duration
}

// Wait polls a job until it is finished and returns it completed. A failed
// job is a *JobFailedError; a job still running after the timeout is a
// *WaitTimeoutError. Cancel the context to stop waiting. Options may be nil.
func (s *JobsService) Wait(ctx context.Context, id string, options *WaitOptions) (*Job, error) {
	if id == "" {
		return nil, errors.New("compressor: Jobs.Wait: the job ID is empty")
	}

	interval := time.Second
	timeout := 15 * time.Minute

	if options != nil {
		if options.Interval < 0 || options.Timeout < 0 {
			return nil, errors.New("compressor: Jobs.Wait: the interval and the timeout cannot be negative")
		}

		if options.Interval > 0 {
			interval = options.Interval
		}

		if options.Timeout > 0 {
			timeout = options.Timeout
		}
	}

	maxInterval := 5 * time.Second

	if interval > maxInterval {
		maxInterval = interval
	}

	deadline := time.Now().Add(timeout)

	for {
		remaining := time.Until(deadline)

		if remaining <= 0 {
			return nil, &WaitTimeoutError{JobID: id, Timeout: timeout}
		}

		pause := interval

		if pause > remaining {
			pause = remaining
		}

		if err := s.client.sleep(ctx, pause); err != nil {
			return nil, err
		}

		job, err := s.Get(ctx, id)
		if err != nil {
			return nil, err
		}

		switch job.Status {
		case StatusCompleted:
			return job, nil
		case StatusFailed:
			return nil, newJobFailedError(job)
		}

		interval = time.Duration(float64(interval) * 1.5)

		if interval > maxInterval {
			interval = maxInterval
		}
	}
}

// Account is the account and key a request was authenticated with.
type Account struct {
	// ID of the request.
	ID      string `json:"id"`
	Account struct {
		ID string `json:"id"`
		// MaxFileSize is the largest file the plan accepts, in bytes. Nil for
		// the default of the API.
		MaxFileSize *int64 `json:"max_file_size"`
	} `json:"account"`
	Key struct {
		Name string `json:"name"`
		// Prefix is the first 8 characters of the key.
		Prefix string `json:"prefix"`
	} `json:"key"`
	// Quota is this month's quota in bytes of input. Nil for accounts billed
	// by usage.
	Quota *Quota `json:"quota"`
}

// Quota is the monthly allowance of an account, in bytes of input.
type Quota struct {
	Limit     int64 `json:"limit"`
	Used      int64 `json:"used"`
	Remaining int64 `json:"remaining"`
	// ResetsAt is when the quota resets, as a Unix timestamp in seconds.
	// Nil when it has no fixed date.
	ResetsAt *int64 `json:"resets_at"`
}

// AccountService checks an API key and the quota of its account.
type AccountService struct {
	client *Client
}

// Get returns the account and key of the API key, with what is left of the quota.
func (s *AccountService) Get(ctx context.Context, options ...RequestOption) (*Account, error) {
	config, err := s.client.config(false, options)
	if err != nil {
		return nil, err
	}

	account := &Account{}

	if err := s.client.do(ctx, &request{method: http.MethodGet, path: "/v1/account"}, config, account); err != nil {
		return nil, err
	}

	return account, nil
}

// uuid returns a random (version 4) UUID.
func uuid() (string, error) {
	var b [16]byte

	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("compressor: no random bytes for an idempotency key: %w", err)
	}

	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80

	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
