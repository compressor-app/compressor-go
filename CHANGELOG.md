# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.1.0] - Unreleased

### Added

- `Client` with `Upload`, `UploadReader`, `Fetch`, `Jobs.Get`, `Jobs.Wait` and `Account.Get`.
- `Job` with `Download`, `Bytes`, `Open`, `SavedBytes` and `SavedPercent`.
- Webhook signature verification: `VerifyWebhook` and `VerifyWebhookWithTolerance`.
- Typed processing parameters, with `Params.Extra` for options without a field.
- `APIError` matched by kind with `errors.Is`, and typed errors for connections, failed jobs and timeouts.
- Automatic retries with backoff (honouring `Retry-After` on 409 and 429), idempotency keys, request timeouts and context cancellation.
