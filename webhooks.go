package compressor

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"
)

// DefaultWebhookTolerance is how far the timestamp of a delivery may be from now.
const DefaultWebhookTolerance = 5 * time.Minute

// VerifyWebhook checks the signature of a webhook delivery and returns its
// payload as a Job. It needs no client and no API key.
//
// payload is the raw request body, exactly as received: do not parse and
// re-encode it, because the signature is computed over the original bytes.
// signatureHeader is the value of the Compressor-Signature header, and secret
// is the webhook signing secret of the account.
//
// The error is a *WebhookVerificationError when the header is malformed, the
// signature does not match, or the timestamp is more than
// DefaultWebhookTolerance away from now.
func VerifyWebhook(payload []byte, signatureHeader, secret string) (*Job, error) {
	return VerifyWebhookWithTolerance(payload, signatureHeader, secret, DefaultWebhookTolerance)
}

// VerifyWebhookWithTolerance is VerifyWebhook with a tolerance of your own.
// A tolerance of zero or less accepts a delivery of any age.
func VerifyWebhookWithTolerance(payload []byte, signatureHeader, secret string, tolerance time.Duration) (*Job, error) {
	if secret == "" {
		return nil, &WebhookVerificationError{Reason: "the webhook signing secret is empty"}
	}

	timestamp, signatures, err := parseSignatureHeader(signatureHeader)
	if err != nil {
		return nil, err
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(timestamp, 10) + "."))
	mac.Write(payload)

	expected := mac.Sum(nil)
	matches := false

	for _, signature := range signatures {
		// Every candidate is compared, in constant time each.
		if given, err := hex.DecodeString(signature); err == nil && hmac.Equal(given, expected) {
			matches = true
		}
	}

	if !matches {
		return nil, &WebhookVerificationError{Reason: "the webhook signature does not match the payload"}
	}

	if tolerance > 0 {
		age := math.Abs(float64(time.Now().Unix() - timestamp))

		if age > tolerance.Seconds() {
			return nil, &WebhookVerificationError{Reason: "the webhook timestamp is outside the tolerance of " + tolerance.String()}
		}
	}

	job := &Job{}

	if err := json.Unmarshal(payload, job); err != nil {
		return nil, &WebhookVerificationError{Reason: "the webhook payload is not valid JSON"}
	}

	if job.ID == "" {
		return nil, &WebhookVerificationError{Reason: "the webhook payload is not a job"}
	}

	job.normalize()

	return job, nil
}

// parseSignatureHeader reads "t=<unix seconds>,v1=<hex signature>[,v1=…]".
func parseSignatureHeader(header string) (int64, []string, error) {
	if strings.TrimSpace(header) == "" {
		return 0, nil, &WebhookVerificationError{Reason: "the Compressor-Signature header is missing"}
	}

	var timestamp int64 = -1
	var signatures []string

	for _, item := range strings.Split(header, ",") {
		separator := strings.Index(item, "=")

		if separator == -1 {
			continue
		}

		key := strings.TrimSpace(item[:separator])
		value := strings.TrimSpace(item[separator+1:])

		switch {
		case key == "t" && isDigits(value):
			if parsed, err := strconv.ParseInt(value, 10, 64); err == nil {
				timestamp = parsed
			}
		case key == "v1" && len(value) == 64:
			signatures = append(signatures, value)
		}
	}

	if timestamp < 0 || len(signatures) == 0 {
		return 0, nil, &WebhookVerificationError{Reason: "the Compressor-Signature header is malformed: expected t=<unix seconds>,v1=<hex signature>"}
	}

	return timestamp, signatures, nil
}

func isDigits(value string) bool {
	if value == "" {
		return false
	}

	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}

	return true
}
