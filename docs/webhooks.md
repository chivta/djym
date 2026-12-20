# Webhooks

The API sends a signed webhook to a Hermes agent every time a workout is
created, through the HTTP API or MCP. Updates and deletes send nothing.

## Config

- `WEBHOOK_WORKOUT_CREATED_URL`: target URL. Empty disables webhooks (local dev).
- `WEBHOOK_SECRET`: HMAC key, required when the URL is set.

For Hermes the URL is `http://<host>:8644/webhooks/<route>`; `{workout_id}` is
usable in the route prompt.

## Payload

```json
{"event":"workout.created","workout_id":123,"user_id":1}
```

The agent reads the workout itself over MCP.

## Signing

POST, `Content-Type: application/json`, with:

- `X-Webhook-Timestamp`: Unix seconds as a decimal string.
- `X-Webhook-Signature-V2`: lowercase hex HMAC-SHA256 of `<timestamp>.<raw body>`
  keyed with `WEBHOOK_SECRET`, no `sha256=` prefix.

## Delivery

Fire-and-forget after the create returns, 10 second timeout. A non-2xx response
or transport error is logged and dropped; there are no retries.
