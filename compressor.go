// Package compressor is the official Go SDK for the Compressor API
// (https://compressor.app): compress, convert and resize images, video,
// audio, documents and other files.
//
//	client, err := compressor.New("your-api-key")
//	if err != nil {
//		log.Fatal(err)
//	}
//
//	job, err := client.Upload(ctx, "photo.jpg", &compressor.Params{
//		Image: &compressor.ImageParams{Compression: compressor.CompressionUltra},
//	})
//	if err != nil {
//		log.Fatal(err)
//	}
//
//	err = job.Download(ctx, "photo.min.jpg")
package compressor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"
)

// Version of this SDK.
const Version = "0.1.0" // x-release-please-version

const (
	defaultBaseURL    = "https://api.compressor.app"
	defaultMaxRetries = 2

	// The API can hold a synchronous upload or fetch for 10 minutes.
	processingTimeout = 630 * time.Second
	defaultTimeout    = 30 * time.Second

	baseDelay = 500 * time.Millisecond
	maxDelay  = 8 * time.Second

	// A 409 or 429 that asks for a longer wait than this is returned, not retried.
	maxRetryAfter = 60 * time.Second
)

var userAgent = fmt.Sprintf("compressor-go/%s (%s)", Version, runtime.Version())

// Client talks to the Compressor API. It is safe for concurrent use.
type Client struct {
	// Jobs reads the status and result of jobs.
	Jobs *JobsService
	// Account checks an API key and the quota of its account.
	Account *AccountService

	apiKey     string
	baseURL    string
	httpClient *http.Client
	maxRetries int
	// Zero means: the default of each kind of call.
	timeout time.Duration

	// Replaced in tests.
	sleep func(ctx context.Context, d time.Duration) error
}

// Option configures a Client.
type Option func(*Client) error

// WithBaseURL sets the address of the API. The default is https://api.compressor.app
func WithBaseURL(url string) Option {
	return func(c *Client) error {
		c.baseURL = strings.TrimRight(url, "/")

		return nil
	}
}

// WithHTTPClient sets the HTTP client requests are sent with. The SDK applies
// its own timeouts, so the client should have none.
func WithHTTPClient(client *http.Client) Option {
	return func(c *Client) error {
		if client == nil {
			return errors.New("compressor: WithHTTPClient: the client is nil")
		}

		c.httpClient = client

		return nil
	}
}

// WithMaxRetries sets how many times a failed request is retried. The default is 2.
func WithMaxRetries(n int) Option {
	return func(c *Client) error {
		if n < 0 {
			return errors.New("compressor: WithMaxRetries: the number of retries cannot be negative")
		}

		c.maxRetries = n

		return nil
	}
}

// WithTimeout sets the timeout of every request. By default Upload and Fetch
// wait up to 10.5 minutes and every other call 30 seconds; a value here
// replaces both. The timeout applies to each attempt.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) error {
		if d <= 0 {
			return errors.New("compressor: WithTimeout: the timeout must be positive")
		}

		c.timeout = d

		return nil
	}
}

// New returns a client. With an empty apiKey the key is read from the
// environment variable COMPRESSOR_API_KEY.
func New(apiKey string, options ...Option) (*Client, error) {
	apiKey = strings.TrimSpace(apiKey)

	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("COMPRESSOR_API_KEY"))
	}

	if apiKey == "" {
		return nil, ErrNoAPIKey
	}

	client := &Client{
		apiKey:     apiKey,
		baseURL:    defaultBaseURL,
		httpClient: &http.Client{},
		maxRetries: defaultMaxRetries,
		sleep:      sleep,
	}

	for _, option := range options {
		if err := option(client); err != nil {
			return nil, err
		}
	}

	if client.baseURL == "" {
		client.baseURL = defaultBaseURL
	}

	client.Jobs = &JobsService{client: client}
	client.Account = &AccountService{client: client}

	return client, nil
}

// RequestOption changes one call.
type RequestOption func(*requestConfig)

type requestConfig struct {
	timeout        time.Duration
	maxRetries     int
	idempotencyKey string
}

// WithRequestTimeout sets the timeout of each attempt of one call.
func WithRequestTimeout(d time.Duration) RequestOption {
	return func(c *requestConfig) { c.timeout = d }
}

// WithRequestMaxRetries sets how many times one call is retried.
func WithRequestMaxRetries(n int) RequestOption {
	return func(c *requestConfig) { c.maxRetries = n }
}

// WithIdempotencyKey sets the Idempotency-Key of an Upload or Fetch, 1 to 255
// characters. By default a UUID is generated for each call and reused on its
// retries; pass your own to make your own repeats of a call safe as well.
func WithIdempotencyKey(key string) RequestOption {
	return func(c *requestConfig) { c.idempotencyKey = key }
}

func (c *Client) config(processing bool, options []RequestOption) (*requestConfig, error) {
	config := &requestConfig{timeout: c.timeout, maxRetries: c.maxRetries}

	if config.timeout == 0 {
		config.timeout = defaultTimeout

		if processing {
			config.timeout = processingTimeout
		}
	}

	for _, option := range options {
		option(config)
	}

	if config.timeout <= 0 {
		return nil, errors.New("compressor: the timeout must be positive")
	}

	if config.maxRetries < 0 {
		return nil, errors.New("compressor: the number of retries cannot be negative")
	}

	if len(config.idempotencyKey) > 255 || (config.idempotencyKey != "" && strings.TrimSpace(config.idempotencyKey) == "") {
		return nil, errors.New("compressor: the idempotency key must be 1 to 255 characters")
	}

	return config, nil
}

// request describes one call to the API. Its body is opened anew for every
// attempt, so a retry sends it again from the start.
type request struct {
	method      string
	path        string
	contentType string
	headers     map[string]string
	// body returns the bytes to send and how many there are.
	body func() (io.ReadCloser, int64, error)
}

// do sends a request, with retries, and decodes a 2xx answer into out.
func (c *Client) do(ctx context.Context, req *request, config *requestConfig, out interface{}) error {
	for attempt := 0; ; attempt++ {
		canRetry := attempt < config.maxRetries

		status, header, body, err := c.send(ctx, req, config.timeout)

		if err != nil {
			var connection *ConnectionError

			if !errors.As(err, &connection) || !canRetry {
				return err
			}

			if err := c.sleep(ctx, backoff(attempt)); err != nil {
				return err
			}

			continue
		}

		if status >= 200 && status < 300 {
			if err := json.Unmarshal(body, out); err != nil {
				return &APIError{Status: status, Message: "the API returned a response that is not JSON", RequestID: header.Get("X-Request-Id"), Body: body}
			}

			return nil
		}

		apiError := newAPIError(status, header, body)

		if !canRetry || !retryable(status) {
			return apiError
		}

		delay := backoff(attempt)

		// A 409 or 429 says how long to wait.
		if _, ok := parseRetryAfter(header.Get("Retry-After")); ok && (status == 409 || status == 429) {
			if apiError.RetryAfter > maxRetryAfter {
				return apiError
			}

			delay = apiError.RetryAfter
		}

		if err := c.sleep(ctx, delay); err != nil {
			return err
		}
	}
}

func retryable(status int) bool {
	switch status {
	case 408, 409, 429, 500, 502, 503:
		return true
	}

	return false
}

// send makes one attempt and returns the whole answer.
func (c *Client) send(ctx context.Context, req *request, timeout time.Duration) (int, http.Header, []byte, error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, nil, err
	}

	attempt, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Why an attempt failed: the caller's context first, then our timeout.
	fail := func(err error) (int, http.Header, []byte, error) {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, nil, nil, ctxErr
		}

		if attempt.Err() != nil {
			return 0, nil, nil, &ConnectionError{Err: err, timeout: true, after: timeout}
		}

		return 0, nil, nil, &ConnectionError{Err: err}
	}

	var body io.ReadCloser
	var length int64

	if req.body != nil {
		var err error

		// A file that cannot be opened is the caller's error, not the network's.
		if body, length, err = req.body(); err != nil {
			return 0, nil, nil, err
		}
	}

	httpRequest, err := http.NewRequestWithContext(attempt, req.method, c.baseURL+req.path, body)
	if err != nil {
		if body != nil {
			body.Close()
		}

		return 0, nil, nil, err
	}

	if body != nil {
		httpRequest.ContentLength = length

		// For redirects that keep the method and body.
		httpRequest.GetBody = func() (io.ReadCloser, error) {
			again, _, err := req.body()

			return again, err
		}
	}

	httpRequest.Header.Set("Accept", "application/json")
	httpRequest.Header.Set("Authorization", "Bearer "+c.apiKey)
	httpRequest.Header.Set("User-Agent", userAgent)

	if req.contentType != "" {
		httpRequest.Header.Set("Content-Type", req.contentType)
	}

	for name, value := range req.headers {
		httpRequest.Header.Set(name, value)
	}

	response, err := c.httpClient.Do(httpRequest)
	if err != nil {
		return fail(err)
	}

	defer response.Body.Close()

	// The timeout covers reading the body too.
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return fail(err)
	}

	return response.StatusCode, response.Header, data, nil
}

// backoff is 0.5 s doubled on every attempt, capped at 8 s, minus up to a
// quarter of jitter.
func backoff(attempt int) time.Duration {
	delay := maxDelay

	if attempt < 5 {
		delay = baseDelay << uint(attempt)

		if delay > maxDelay {
			delay = maxDelay
		}
	}

	return delay - time.Duration(rand.Float64()*0.25*float64(delay))
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}

	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Fetch processes a file the API downloads from a public URL.
//
// It returns the completed job, waiting for it when the API handles the file
// asynchronously. With Async or a Webhook in the params the enqueued job is
// returned at once. A nil params compresses the file with the defaults.
func (c *Client) Fetch(ctx context.Context, url string, params *Params, options ...RequestOption) (*Job, error) {
	if strings.TrimSpace(url) == "" {
		return nil, errors.New("compressor: Fetch: the URL is empty")
	}

	object, err := params.object()
	if err != nil {
		return nil, fmt.Errorf("compressor: Fetch: the params cannot be encoded: %w", err)
	}

	object["url"] = url

	encoded, err := json.Marshal(object)
	if err != nil {
		return nil, fmt.Errorf("compressor: Fetch: the params cannot be encoded: %w", err)
	}

	return c.submit(ctx, &request{
		method:      http.MethodPost,
		path:        "/v1/fetch",
		contentType: "application/json",
		body: func() (io.ReadCloser, int64, error) {
			return io.NopCloser(bytes.NewReader(encoded)), int64(len(encoded)), nil
		},
	}, params, options)
}

// submit sends an upload or a fetch and follows the job to its end, unless
// the caller asked for an asynchronous one.
func (c *Client) submit(ctx context.Context, req *request, params *Params, options []RequestOption) (*Job, error) {
	config, err := c.config(true, options)
	if err != nil {
		return nil, err
	}

	// One key per call, sent again on every retry of it.
	key := config.idempotencyKey

	if key == "" {
		if key, err = uuid(); err != nil {
			return nil, err
		}
	}

	req.headers = map[string]string{"Idempotency-Key": key}

	detached := params.detached()
	job := &Job{client: c.httpClient}

	if err := c.do(ctx, req, config, job); err != nil {
		var apiError *APIError

		// The synchronous wait ran out but the job goes on: its ID is the ID
		// of the error.
		if !detached && errors.As(err, &apiError) && apiError.Status == 504 && apiError.Code == "job_timeout" && apiError.RequestID != "" {
			return c.Jobs.Wait(ctx, apiError.RequestID, nil)
		}

		return nil, err
	}

	job.normalize()

	if detached || job.Status == StatusCompleted {
		return job, nil
	}

	if job.Status == StatusFailed {
		return nil, newJobFailedError(job)
	}

	return c.Jobs.Wait(ctx, job.ID, nil)
}
