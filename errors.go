package compressor

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// The kinds of API error. An *APIError matches one of them with errors.Is:
//
//	if errors.Is(err, compressor.ErrQuotaExceeded) { … }
var (
	ErrBadRequest       = errors.New("compressor: bad request")           // 400
	ErrAuthentication   = errors.New("compressor: authentication failed") // 401
	ErrQuotaExceeded    = errors.New("compressor: quota exceeded")        // 402
	ErrPermissionDenied = errors.New("compressor: permission denied")     // 403
	ErrNotFound         = errors.New("compressor: not found")             // 404
	ErrConflict         = errors.New("compressor: conflict")              // 409
	ErrFileTooLarge     = errors.New("compressor: file too large")        // 413
	ErrUnsupportedMedia = errors.New("compressor: unsupported media")     // 415
	ErrUnprocessable    = errors.New("compressor: unprocessable")         // 422
	ErrValidation       = errors.New("compressor: validation failed")     // 422 with the code validation_failed
	ErrRateLimit        = errors.New("compressor: rate limited")          // 429
	ErrServer           = errors.New("compressor: server error")          // 500 and above
)

// ErrNoAPIKey is returned by New when no API key was given or found.
var ErrNoAPIKey = errors.New("compressor: no API key: pass one to New or set the COMPRESSOR_API_KEY environment variable")

// FieldError is one invalid or unknown parameter of a validation error.
type FieldError struct {
	// Field is the path of the parameter, with dots between levels.
	Field   string `json:"field"`
	Message string `json:"message"`
}

// APIError is an error answer of the API.
type APIError struct {
	// Status is the HTTP status code.
	Status int
	// Code is the stable, machine-readable error code, such as
	// "validation_failed". Branch on it, not on Message.
	Code string
	// Message is meant for people and may change.
	Message string
	// RequestID identifies the request. Quote it when contacting support.
	RequestID string
	// Errors lists the invalid parameters of a validation error.
	Errors []FieldError
	// RetryAfter is how long the API asked to wait, from the Retry-After
	// header of a 409 or 429. Zero without one.
	RetryAfter time.Duration
	// Body is the response body as it was received.
	Body []byte
}

func (e *APIError) Error() string {
	text := fmt.Sprintf("compressor: %s (HTTP %d", e.Message, e.Status)

	if e.Code != "" {
		text += ", " + e.Code
	}

	if e.RequestID != "" {
		text += ", request " + e.RequestID
	}

	return text + ")"
}

// Is makes errors.Is match the kind of the error.
func (e *APIError) Is(target error) bool {
	switch target {
	case ErrBadRequest:
		return e.Status == 400
	case ErrAuthentication:
		return e.Status == 401
	case ErrQuotaExceeded:
		return e.Status == 402
	case ErrPermissionDenied:
		return e.Status == 403
	case ErrNotFound:
		return e.Status == 404
	case ErrConflict:
		return e.Status == 409
	case ErrFileTooLarge:
		return e.Status == 413
	case ErrUnsupportedMedia:
		return e.Status == 415
	case ErrUnprocessable:
		return e.Status == 422
	case ErrValidation:
		return e.Status == 422 && e.Code == "validation_failed"
	case ErrRateLimit:
		return e.Status == 429
	case ErrServer:
		return e.Status >= 500
	}

	return false
}

func newAPIError(status int, header http.Header, body []byte) *APIError {
	err := &APIError{Status: status, Body: body, RequestID: header.Get("X-Request-Id")}

	var fields struct {
		ID      string       `json:"id"`
		Code    string       `json:"code"`
		Message string       `json:"message"`
		Errors  []FieldError `json:"errors"`
	}

	if json.Unmarshal(body, &fields) == nil {
		err.Code = fields.Code
		err.Message = fields.Message
		err.Errors = fields.Errors

		if fields.ID != "" {
			err.RequestID = fields.ID
		}
	}

	if err.Message == "" {
		err.Message = fmt.Sprintf("HTTP %d", status)
	}

	if status == 409 || status == 429 {
		if seconds, ok := parseRetryAfter(header.Get("Retry-After")); ok {
			err.RetryAfter = time.Duration(seconds * float64(time.Second))
		}
	}

	return err
}

// parseRetryAfter reads a Retry-After header: seconds, or an HTTP date.
func parseRetryAfter(value string) (float64, bool) {
	value = strings.TrimSpace(value)

	if value == "" {
		return 0, false
	}

	if seconds, err := strconv.ParseFloat(value, 64); err == nil {
		if seconds < 0 {
			seconds = 0
		}

		return seconds, true
	}

	if date, err := http.ParseTime(value); err == nil {
		seconds := time.Until(date).Seconds()

		if seconds < 0 {
			seconds = 0
		}

		return seconds, true
	}

	return 0, false
}

// ConnectionError means a request got no response: DNS, connection or another
// network failure, or the request ran into its timeout.
type ConnectionError struct {
	// Err is the underlying error.
	Err error

	timeout bool
	after   time.Duration
}

func (e *ConnectionError) Error() string {
	if e.timeout {
		return fmt.Sprintf("compressor: request timed out after %s", e.after)
	}

	return "compressor: connection error: " + e.Err.Error()
}

func (e *ConnectionError) Unwrap() error { return e.Err }

// Timeout reports whether the request ran into its timeout.
func (e *ConnectionError) Timeout() bool { return e.timeout }

// JobFailedError means the job ended with the status "failed".
type JobFailedError struct {
	Job *Job
	// Code is the error code of the job, such as "processing_failed".
	Code string
}

func (e *JobFailedError) Error() string {
	message := fmt.Sprintf("job %s failed", e.Job.ID)

	if e.Job.Error != nil && e.Job.Error.Message != "" {
		message = e.Job.Error.Message
	}

	return fmt.Sprintf("compressor: %s (%s, job %s)", message, e.Code, e.Job.ID)
}

func newJobFailedError(job *Job) *JobFailedError {
	code := "processing_failed"

	if job.Error != nil && job.Error.Code != "" {
		code = job.Error.Code
	}

	return &JobFailedError{Job: job, Code: code}
}

// WaitTimeoutError means Jobs.Wait gave up before the job finished. The job
// keeps running and can be waited for again.
type WaitTimeoutError struct {
	JobID   string
	Timeout time.Duration
}

func (e *WaitTimeoutError) Error() string {
	return fmt.Sprintf("compressor: job %s did not finish within %s", e.JobID, e.Timeout)
}

// WebhookVerificationError means a webhook delivery could not be verified.
type WebhookVerificationError struct {
	Reason string
}

func (e *WebhookVerificationError) Error() string {
	return "compressor: " + e.Reason
}
