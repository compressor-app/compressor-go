package compressor

import "encoding/json"

// How aggressively a file is compressed. High is the default of the API.
const (
	CompressionMedium = "medium"
	CompressionHigh   = "high"
	CompressionUltra  = "ultra"
)

// Params says what to do with a file. Every field is optional, and only the
// part that matches the detected type of the file is used. The names and
// values are those of the API; see https://compressor.app/docs/api/getting-started
type Params struct {
	Image    *ImageParams    `json:"image,omitempty"`
	Video    *VideoParams    `json:"video,omitempty"`
	Audio    *AudioParams    `json:"audio,omitempty"`
	Document *DocumentParams `json:"document,omitempty"`

	// Store writes the result to your own storage through a storage connector.
	Store *Store `json:"store,omitempty"`

	// Webhook is where the API posts the result. A request with a webhook is
	// always asynchronous.
	Webhook *Webhook `json:"webhook,omitempty"`

	// Async queues the job: the call returns an enqueued job at once.
	Async bool `json:"async,omitempty"`

	// Headers are HTTP headers the API sends when it downloads the file.
	// Fetch only.
	Headers map[string]string `json:"headers,omitempty"`

	// Extra is merged over the fields above before the request is sent. Use
	// it for an option of the API this version of the SDK has no field for:
	//
	//	Extra: map[string]interface{}{"image": map[string]interface{}{"new_option": true}}
	Extra map[string]interface{} `json:"-"`
}

// ImageParams are the options for image inputs.
type ImageParams struct {
	// Compression is "medium", "high" (default) or "ultra".
	Compression string       `json:"compression,omitempty"`
	Resize      *ImageResize `json:"resize,omitempty"`
	Output      *ImageOutput `json:"output,omitempty"`
}

// ImageResize resizes an image.
type ImageResize struct {
	// Mode is "auto" (default, fits within the frame), "cover" (crops) or
	// "contain" (pads).
	Mode string `json:"mode,omitempty"`
	// Width in pixels, 1 to 3840.
	Width int `json:"width,omitempty"`
	// Height in pixels, 1 to 2160.
	Height int `json:"height,omitempty"`
	// Gravity is the part of the image kept when cropping, such as "center",
	// "top" or "bottom-right". Only in cover mode.
	Gravity string `json:"gravity,omitempty"`
	// Background is a hex color, "auto" or "blur". Only in contain mode.
	Background string `json:"background,omitempty"`
}

// ImageOutput converts an image.
type ImageOutput struct {
	// Format is "jpeg", "png", "webp" or "avif".
	Format string `json:"format,omitempty"`
}

// VideoParams are the options for video inputs.
type VideoParams struct {
	Compression string       `json:"compression,omitempty"`
	Resize      *VideoResize `json:"resize,omitempty"`
	Output      *VideoOutput `json:"output,omitempty"`
}

// VideoResize resizes a video.
type VideoResize struct {
	// Mode is "auto" (default), "cover", "contain" or "exact".
	Mode   string `json:"mode,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	// Background is the padding color as a hex value. Only in contain mode.
	Background string `json:"background,omitempty"`
	// Upscale allows the video to be enlarged beyond its source resolution.
	Upscale bool `json:"upscale,omitempty"`
}

// VideoOutput converts a video. The format "mp4" takes the codecs "h264" and
// "av1"; "webm" takes "vp8" and "vp9".
type VideoOutput struct {
	Format string `json:"format,omitempty"`
	Codec  string `json:"codec,omitempty"`
}

// AudioParams are the options for audio inputs.
type AudioParams struct {
	Compression string       `json:"compression,omitempty"`
	Output      *AudioOutput `json:"output,omitempty"`
}

// AudioOutput converts audio. Format is "mp3" or "opus".
type AudioOutput struct {
	Format string `json:"format,omitempty"`
}

// DocumentParams are the options for document inputs.
type DocumentParams struct {
	Compression string          `json:"compression,omitempty"`
	Output      *DocumentOutput `json:"output,omitempty"`
}

// DocumentOutput converts a document. Format is "pdf".
type DocumentOutput struct {
	Format string `json:"format,omitempty"`
}

// Webhook is where the API posts the result of a job.
type Webhook struct {
	// URL is a public https address.
	URL string `json:"url"`
}

// Store writes the result to your own storage through a storage connector.
type Store struct {
	// ID of the storage connector, exactly 10 characters.
	ID string `json:"id"`
	// Bucket is the target bucket. For Azure Blob Storage, the container.
	Bucket string `json:"bucket"`
	// Path of the object, without a leading slash.
	Path string `json:"path,omitempty"`
	// Region of the bucket (Amazon S3, DigitalOcean Spaces, Backblaze B2).
	Region string `json:"region,omitempty"`
	// ACL holds the access permissions of the object. The values depend on
	// the provider.
	ACL string `json:"acl,omitempty"`
	// Class is the storage class, such as "standard" or "glacier". Amazon S3 only.
	Class string `json:"class,omitempty"`
	// Headers are HTTP headers stored with the object, such as Cache-Control.
	Headers map[string]string `json:"headers,omitempty"`
	// Metadata is custom metadata stored with the object.
	Metadata map[string]string `json:"metadata,omitempty"`
	// Tags are object tags. Amazon S3 only.
	Tags map[string]string `json:"tags,omitempty"`
}

// detached reports whether the caller asked for a job that is not waited for.
func (p *Params) detached() bool {
	if p == nil {
		return false
	}

	if p.Async || p.Webhook != nil {
		return true
	}

	if async, ok := p.Extra["async"].(bool); ok && async {
		return true
	}

	_, hasWebhook := p.Extra["webhook"]

	return hasWebhook
}

// object is the JSON object sent to the API: the typed fields with Extra
// merged over them.
func (p *Params) object() (map[string]interface{}, error) {
	out := map[string]interface{}{}

	if p == nil {
		return out, nil
	}

	// Through JSON, so the field tags decide the names.
	type plain Params

	encoded, err := json.Marshal((*plain)(p))
	if err != nil {
		return nil, err
	}

	if err := json.Unmarshal(encoded, &out); err != nil {
		return nil, err
	}

	// The same for Extra, so it holds plain maps whatever it was built from.
	if len(p.Extra) > 0 {
		var extra map[string]interface{}

		encoded, err := json.Marshal(p.Extra)
		if err != nil {
			return nil, err
		}

		if err := json.Unmarshal(encoded, &extra); err != nil {
			return nil, err
		}

		merge(out, extra)
	}

	return out, nil
}

func merge(into, from map[string]interface{}) {
	for key, value := range from {
		child, isObject := value.(map[string]interface{})
		existing, hasObject := into[key].(map[string]interface{})

		if isObject && hasObject {
			merge(existing, child)
		} else {
			into[key] = value
		}
	}
}
