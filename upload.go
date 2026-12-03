package compressor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Upload sends the file at path and processes it. The file is read from disk
// as it is sent, not loaded into memory.
//
// It returns the completed job, waiting for it when the API handles the file
// asynchronously. With Async or a Webhook in the params the enqueued job is
// returned at once. A nil params compresses the file with the defaults.
func (c *Client) Upload(ctx context.Context, path string, params *Params, options ...RequestOption) (*Job, error) {
	if path == "" {
		return nil, errors.New("compressor: Upload: the path is empty")
	}

	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}

	if info.IsDir() {
		return nil, fmt.Errorf("compressor: Upload: %s is a directory", path)
	}

	// Opened anew for every attempt.
	open := func() (io.ReadCloser, error) { return os.Open(path) }

	return c.upload(ctx, open, info.Size(), filepath.Base(path), params, options)
}

// UploadReader sends a file read from r under the given file name, and
// otherwise works like Upload.
//
// A reader that can seek (an *os.File, a *bytes.Reader) is streamed and read
// again on a retry. Any other reader is read into memory first.
func (c *Client) UploadReader(ctx context.Context, r io.Reader, filename string, params *Params, options ...RequestOption) (*Job, error) {
	if r == nil {
		return nil, errors.New("compressor: UploadReader: the reader is nil")
	}

	if filename == "" {
		filename = "file"
	}

	if seeker, ok := r.(io.ReadSeeker); ok {
		start, err := seeker.Seek(0, io.SeekCurrent)

		if err == nil {
			end, err := seeker.Seek(0, io.SeekEnd)

			if err == nil {
				open := func() (io.ReadCloser, error) {
					if _, err := seeker.Seek(start, io.SeekStart); err != nil {
						return nil, err
					}

					// The reader belongs to the caller: it is not closed.
					return io.NopCloser(seeker), nil
				}

				return c.upload(ctx, open, end-start, filename, params, options)
			}
		}
	}

	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}

	open := func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }

	return c.upload(ctx, open, int64(len(data)), filename, params, options)
}

func (c *Client) upload(ctx context.Context, open func() (io.ReadCloser, error), size int64, filename string, params *Params, options []RequestOption) (*Job, error) {
	if params != nil && len(params.Headers) > 0 {
		return nil, errors.New("compressor: Upload: Headers are for Fetch, where the API downloads the file")
	}

	object, err := params.object()
	if err != nil {
		return nil, fmt.Errorf("compressor: Upload: the params cannot be encoded: %w", err)
	}

	boundary, err := uuid()
	if err != nil {
		return nil, err
	}

	boundary = "compressor-" + strings.ReplaceAll(boundary, "-", "")

	// The options first, as a JSON part named "data", then the file.
	var head bytes.Buffer

	if len(object) > 0 {
		encoded, err := json.Marshal(object)
		if err != nil {
			return nil, fmt.Errorf("compressor: Upload: the params cannot be encoded: %w", err)
		}

		fmt.Fprintf(&head, "--%s\r\nContent-Disposition: form-data; name=\"data\"\r\nContent-Type: application/json\r\n\r\n%s\r\n", boundary, encoded)
	}

	fmt.Fprintf(&head, "--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\nContent-Type: application/octet-stream\r\n\r\n", boundary, escapeFilename(filename))

	prefix := head.Bytes()
	suffix := []byte("\r\n--" + boundary + "--\r\n")

	return c.submit(ctx, &request{
		method:      http.MethodPost,
		path:        "/v1/upload",
		contentType: "multipart/form-data; boundary=" + boundary,
		body: func() (io.ReadCloser, int64, error) {
			file, err := open()
			if err != nil {
				return nil, 0, err
			}

			return &multipartBody{
				Reader: io.MultiReader(bytes.NewReader(prefix), io.LimitReader(file, size), bytes.NewReader(suffix)),
				file:   file,
			}, int64(len(prefix)) + size + int64(len(suffix)), nil
		},
	}, params, options)
}

type multipartBody struct {
	io.Reader
	file io.Closer
}

func (b *multipartBody) Close() error { return b.file.Close() }

// escapeFilename makes a name safe inside a quoted header value, the way
// browsers do.
func escapeFilename(name string) string {
	return strings.NewReplacer("\"", "%22", "\r", "%0D", "\n", "%0A").Replace(name)
}
