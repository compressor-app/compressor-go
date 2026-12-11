# Compressor Go SDK

[![Go Reference](https://pkg.go.dev/badge/github.com/compressor-app/compressor-go.svg)](https://pkg.go.dev/github.com/compressor-app/compressor-go) [![CI](https://github.com/compressor-app/compressor-go/actions/workflows/ci.yml/badge.svg)](https://github.com/compressor-app/compressor-go/actions/workflows/ci.yml) [![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

The official Go SDK for the [Compressor API](https://compressor.app/docs/api/getting-started).
Compress, convert and resize images, video, audio, documents and other files.

[Overview and recipes](https://compressor.app/integrations/go) · [Documentation](https://compressor.app/docs/api/getting-started) · [SDK guide](https://compressor.app/docs/api/sdks) · [OpenAPI description](https://compressor.app/openapi.yaml) · [API keys](https://app.compressor.app) · [Help](https://compressor.app/help)

## Install

```sh
go get github.com/compressor-app/compressor-go
```

## Quick start

```go
package main

import (
	"context"
	"fmt"
	"log"

	compressor "github.com/compressor-app/compressor-go"
)

func main() {
	ctx := context.Background()

	client, err := compressor.New("your-api-key")
	if err != nil {
		log.Fatal(err)
	}

	job, err := client.Upload(ctx, "photo.jpg", &compressor.Params{
		Image: &compressor.ImageParams{Compression: compressor.CompressionUltra},
	})
	if err != nil {
		log.Fatal(err)
	}

	if err := job.Download(ctx, "photo.min.jpg"); err != nil {
		log.Fatal(err)
	}

	fmt.Printf("Saved %d bytes (%.1f%%)\n", job.SavedBytes(), job.SavedPercent())
}
```

With an empty key, `New` reads the environment variable `COMPRESSOR_API_KEY`:

```go
client, err := compressor.New("")
```

A `Client` is safe for concurrent use. Create one and share it.

## Upload a file

`Upload(ctx, path, params, options...)` sends a file from disk and returns the
finished job. The file is read as it is sent, not loaded into memory.

```go
// Resized to cover 640×480 and converted to WebP
job, err := client.Upload(ctx, "photo.jpg", &compressor.Params{
	Image: &compressor.ImageParams{
		Resize: &compressor.ImageResize{Mode: "cover", Width: 640, Height: 480},
		Output: &compressor.ImageOutput{Format: "webp"},
	},
})
```

`UploadReader(ctx, reader, filename, params, options...)` sends a file from any
`io.Reader`:

```go
job, err := client.UploadReader(ctx, bytes.NewReader(data), "report.pdf", &compressor.Params{
	Document: &compressor.DocumentParams{Compression: compressor.CompressionHigh},
})
```

A reader that is also an `io.Seeker` (an `*os.File`, a `*bytes.Reader`) is sent
from its current position without being copied. Any other reader is read into
memory first, so that the request can be retried.

`params` may be `nil`. It holds the settings of the API under the same names:
`Image`, `Video`, `Audio`, `Document`, `Store`, `Webhook` and `Async`. See the
[API documentation](https://compressor.app/docs/api/getting-started) for every setting.

### Options this version has no field for

`Params.Extra` is merged over the typed fields before the request is sent, so a
new option of the API can be used without waiting for a release of the SDK:

```go
&compressor.Params{
	Image: &compressor.ImageParams{Compression: compressor.CompressionHigh},
	Extra: map[string]interface{}{
		"image": map[string]interface{}{"new_option": true},
	},
}
```

## Fetch a file from a URL

`Fetch(ctx, url, params, options...)` asks the API to download a file from a
public URL and process it.

```go
job, err := client.Fetch(ctx, "https://www.example.com/video.mp4", &compressor.Params{
	Video: &compressor.VideoParams{
		Resize: &compressor.VideoResize{Mode: "cover", Width: 1280, Height: 720},
		Output: &compressor.VideoOutput{Format: "webm", Codec: "vp9"},
	},
})
```

Headers the API should send to the origin go in `Params.Headers`:

```go
job, err := client.Fetch(ctx, "https://www.example.com/private/asset.jpg", &compressor.Params{
	Headers: map[string]string{"x-api-token": "abc123"},
})
```

## The job

`Upload`, `UploadReader`, `Fetch`, `Jobs.Get` and `Jobs.Wait` return a `*Job`:

| Field | |
| --- | --- |
| `ID` | The job ID. |
| `Status` | `enqueued`, `processing`, `completed` or `failed` (`compressor.StatusCompleted` and so on). |
| `URL` | Where the processed file can be downloaded. Empty until completed. |
| `Input`, `Output` | The file before and after: `Name`, `Type`, `Format`, `MIME`, `Size`, `SHA1`. `nil` until completed. |
| `Error` | `Code` and `Message` of a failed job, otherwise `nil`. |

| Method | |
| --- | --- |
| `SavedBytes()` | `Input.Size - Output.Size`. Zero until completed. |
| `SavedPercent()` | The same in percent, with one decimal. Zero until completed. |
| `Download(ctx, path)` | Saves the processed file to `path`. The file appears under that name only once it is complete. |
| `Bytes(ctx)` | Downloads the processed file into memory. |
| `Open(ctx)` | Returns the processed file as an `io.ReadCloser`, for streaming it elsewhere. |

The three download methods need a completed job and return an error otherwise.
Unless you use a storage connector (`Store`), the `URL` works for 2 hours.

## When `Upload` and `Fetch` wait

By default both return a completed job. The API answers small files directly.
For a file larger than 32 MB, or a job that takes longer than the API holds the
connection, the SDK polls the job for you and returns it once it is completed.

If you set `Async: true` or a `Webhook`, they return at once with an `enqueued`
job and never poll.

## Asynchronous jobs

```go
job, err := client.Upload(ctx, "video.mov", &compressor.Params{Async: true})

fmt.Println(job.ID, job.Status) // "38a8bb5e-…", "enqueued"

// Later, or in another process:
current, err := client.Jobs.Get(ctx, job.ID)    // any status; a failed job is not an error here
done, err := client.Jobs.Wait(ctx, job.ID, nil) // polls until completed

err = done.Download(ctx, "video.mp4")
```

`Jobs.Wait(ctx, id, &compressor.WaitOptions{Interval: …, Timeout: …})` polls
first after 1 second, then backs off to at most 5 seconds. After 15 minutes it
returns a `*WaitTimeoutError`; the job keeps running and can be waited for
again. A job that failed is a `*JobFailedError`. Cancel the context to stop
waiting earlier.

## Webhooks

Give the request a `Webhook` and the API posts the result to your URL when the
job is finished:

```go
job, err := client.Fetch(ctx, "https://www.example.com/image.png", &compressor.Params{
	Image:   &compressor.ImageParams{Output: &compressor.ImageOutput{Format: "avif"}},
	Webhook: &compressor.Webhook{URL: "https://example.com/webhooks/compressor"},
})
```

Verify every delivery with the webhook signing secret of your account (on the
API Keys page of the dashboard). Verification needs the raw request body,
exactly as received, and neither a client nor an API key:

```go
http.HandleFunc("/webhooks/compressor", func(w http.ResponseWriter, r *http.Request) {
	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	job, err := compressor.VerifyWebhook(payload, r.Header.Get("Compressor-Signature"), os.Getenv("COMPRESSOR_WEBHOOK_SECRET"))
	if err != nil {
		http.Error(w, "Invalid signature", http.StatusBadRequest)
		return
	}

	if job.Status == compressor.StatusCompleted {
		log.Println("Finished", job.ID, job.URL)
	} else {
		log.Println("Failed", job.ID, job.Error.Code)
	}

	w.WriteHeader(http.StatusNoContent)
})
```

`VerifyWebhook(payload, signatureHeader, secret)` returns the payload as a
`*Job`. It returns a `*WebhookVerificationError` when the header is malformed,
the signature does not match, or the timestamp is more than 5 minutes away
from now. `VerifyWebhookWithTolerance` takes another tolerance; zero accepts
a delivery of any age.

A delivery can arrive more than once. Use the `Compressor-Delivery` header or
the job `ID` to ignore duplicates.

## Account

```go
account, err := client.Account.Get(ctx)

fmt.Println(account.Key.Name, account.Quota.Remaining)
```

`Quota` is `nil` for accounts billed by usage.

## Errors

Every call returns an error value. An answer of the API with an error status is
an `*APIError`, with `Status`, `Code`, `Message`, `RequestID`, `Errors`,
`RetryAfter` and `Body`. Its kind is matched with `errors.Is`:

| Kind | When |
| --- | --- |
| `ErrBadRequest` | 400 |
| `ErrAuthentication` | 401 |
| `ErrQuotaExceeded` | 402: the monthly quota is used up |
| `ErrPermissionDenied` | 403 |
| `ErrNotFound` | 404 |
| `ErrConflict` | 409 |
| `ErrFileTooLarge` | 413 |
| `ErrUnsupportedMedia` | 415 |
| `ErrUnprocessable` | 422 |
| `ErrValidation` | 422 with the code `validation_failed`. `Errors` lists each `Field` and `Message`. Also matches `ErrUnprocessable`. |
| `ErrRateLimit` | 429. `RetryAfter` says how long to wait. |
| `ErrServer` | 500 and above |

The other errors are types, matched with `errors.As`:

| Type | When |
| --- | --- |
| `*ConnectionError` | The request got no response. `Timeout()` reports whether it ran into its timeout. |
| `*JobFailedError` | A job that was polled ended as failed. Has `Job` and `Code`. |
| `*WaitTimeoutError` | `Jobs.Wait` gave up. Has `JobID`. |
| `*WebhookVerificationError` | A webhook delivery could not be verified. |

```go
job, err := client.Upload(ctx, "photo.jpg", params)

var apiError *compressor.APIError

switch {
case err == nil:
	// use the job
case errors.Is(err, compressor.ErrValidation) && errors.As(err, &apiError):
	for _, field := range apiError.Errors {
		log.Printf("%s: %s", field.Field, field.Message)
	}
case errors.Is(err, compressor.ErrQuotaExceeded):
	log.Print("The monthly quota is used up")
case errors.As(err, &apiError):
	log.Print(apiError.Status, apiError.Code, apiError.Message, apiError.RequestID)
default:
	log.Print(err)
}
```

Branch on `Code`, not on `Message`: codes are stable, messages may change.

A file the API could not process while it held the connection is an
`*APIError` with the status 422 and a code such as `processing_failed`. A
`*JobFailedError` is the same outcome for a job that ran in the background.

A cancelled context returns the error of the context (`context.Canceled` or
`context.DeadlineExceeded`). A path that cannot be read returns the error of
`os.Open`.

## Retries

Requests are retried up to 2 times on network errors, timeouts and the HTTP
statuses 408, 409, 429, 500, 502 and 503. The delay starts at 0.5 seconds and
doubles with every attempt, with jitter, up to 8 seconds. After a 409 or 429
with a `Retry-After` header the SDK waits that long instead; if it is more than
60 seconds the error is returned without a retry.

Other 4xx statuses are not retried. A `504 job_timeout` is not retried either:
the job is still running, so the SDK polls it.

```go
client, err := compressor.New("your-api-key", compressor.WithMaxRetries(5))

job, err := client.Upload(ctx, "photo.jpg", nil, compressor.WithRequestMaxRetries(0)) // for one call
```

## Idempotency

Every upload and fetch carries an `Idempotency-Key` header. The SDK generates a
UUID for each call and sends the same one on every retry of that call, so a
retry never runs or bills a second job. To make your own repeats of a call safe
as well, pass a key:

```go
job, err := client.Fetch(ctx, "https://www.example.com/image.png", nil, compressor.WithIdempotencyKey("order-1234"))
```

A key is 1 to 255 characters. The API remembers it for 24 hours.

## Timeouts and cancellation

Uploads and fetches wait up to 10.5 minutes for a response, because the API can
hold a synchronous request for 10 minutes. Every other call waits up to 30
seconds. The timeout applies to each attempt.

```go
client, err := compressor.New("your-api-key", compressor.WithTimeout(time.Minute)) // replaces both defaults

job, err := client.Upload(ctx, "video.mov", nil, compressor.WithRequestTimeout(2*time.Minute)) // for one call
```

The context bounds the whole call, including retries and the polling that may
follow:

```go
ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
defer cancel()

job, err := client.Upload(ctx, "video.mov", nil)
```

## Configuration

```go
client, err := compressor.New(
	"your-api-key",                                    // "" reads COMPRESSOR_API_KEY
	compressor.WithBaseURL("https://api.compressor.app"), // the default
	compressor.WithTimeout(time.Minute),               // default: 10.5 minutes for uploads and fetches, 30 seconds otherwise
	compressor.WithMaxRetries(2),                      // the default
	compressor.WithHTTPClient(httpClient),             // default: a client of its own
)
```

Options for one call are passed after the parameters:

| Option | |
| --- | --- |
| `WithRequestTimeout(d)` | |
| `WithRequestMaxRetries(n)` | |
| `WithIdempotencyKey(key)` | Uploads and fetches only. |

## Requirements

- Go 1.18 or later.
- No dependencies outside the standard library.

## API documentation

The SDK follows the API one to one, so the API documentation is also the reference for every option:

| Topic | Page |
| --- | --- |
| Uploading a file | [File Upload](https://compressor.app/docs/api/requests/file-upload) |
| Processing a file from a URL | [File Fetch](https://compressor.app/docs/api/requests/file-fetch) |
| Results and errors | [Response Format](https://compressor.app/docs/api/responses/response-format) |
| Background jobs | [Async Processing](https://compressor.app/docs/api/async-workflows/async-processing), [Polling](https://compressor.app/docs/api/async-workflows/polling) |
| Webhooks and signatures | [Webhooks](https://compressor.app/docs/api/async-workflows/webhooks) |
| Images, video, audio, documents | [Images](https://compressor.app/docs/api/processing/images), [Video](https://compressor.app/docs/api/processing/video), [Audio](https://compressor.app/docs/api/processing/audio), [Documents](https://compressor.app/docs/api/processing/documents) |
| Saving results to your own bucket | [External Storage](https://compressor.app/docs/api/storage) |

## Other SDKs

- [Node.js](https://github.com/compressor-app/compressor-node)
- [Python](https://github.com/compressor-app/compressor-python)
- [PHP](https://github.com/compressor-app/compressor-php)
- [Ruby](https://github.com/compressor-app/compressor-ruby)

Any other language can call the API directly; see the [documentation](https://compressor.app/docs/api/getting-started) or generate a client from the [OpenAPI description](https://compressor.app/openapi.yaml).

## Support

Questions and bug reports are welcome in this repository's issues, or through the [Help Center](https://compressor.app/help). When reporting a failed request, include the request ID from the error.

## License

MIT. See [LICENSE](LICENSE).
