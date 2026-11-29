# WhatsApp Personal Gateway

Unofficial personal-chat gateway built with Go, whatsmeow, and Redis. It forwards incoming one-to-one messages to a signed webhook and exposes a small authenticated REST API.

## Requirements

- Go 1.26 or newer (required by the resolved whatsmeow release)
- Redis 6 or newer
- A WhatsApp account with linked-device support

The service handles only incoming one-to-one chats. Groups, status broadcasts, channels, messages sent by this device, and protocol events are ignored. It never downloads media; supported messages include text and basic media type/caption metadata.

## Configuration

Set these variables in the environment (the example file can be copied to `.env` for local runs):

| Variable | Required | Description |
| --- | --- | --- |
| `PORT` | No | HTTP port; defaults to `8080`. |
| `REDIS_URL` | Yes | Redis URL, for example `redis://default:password@host:6379`. |
| `API_KEY` | Yes | Secret used by all `/api/v1/*` endpoints. |
| `WEBHOOK_URL` | Yes | HTTP(S) endpoint for incoming personal messages. |
| `WEBHOOK_SECRET` | Yes | HMAC-SHA256 signing secret. |
| `LOG_LEVEL` | No | `debug`, `info`, `warn`, or `error`; defaults to `info`. |

Redis is the persistent source for the WhatsApp device keys, Signal sessions, prekeys, app state, contacts, deduplication claims, and connection status. Protect Redis with authentication and TLS in production.

## Run locally

```sh
cp .env.example .env
# Edit .env, then export its values into the current shell:
set -a
. ./.env
set +a
go mod download
go run ./cmd/server
```

The service starts the WhatsApp connection in the background. On first run, fetch and scan the QR code:

```sh
curl -H "Authorization: Bearer $API_KEY" http://localhost:8080/api/v1/auth/qr
```

The response contains the raw `qr_string` and a Base64-encoded PNG in `qr_base64_png`. The QR endpoint returns HTTP 409 until a QR code is pending. Once paired, the session is retained in Redis across restarts.

## API

All `/api/v1/*` routes accept either `Authorization: Bearer <API_KEY>` or `X-API-Key: <API_KEY>`. `/health` is public for Railway health checks.

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/health` | Service health and `wa_connected`. |
| `GET` | `/api/v1/status` | WhatsApp connection status, phone number, and service uptime. |
| `GET` | `/api/v1/auth/qr` | Current QR string and Base64 PNG while pairing. |
| `POST` | `/api/v1/auth/logout` | Log out and remove the saved WhatsApp session. |
| `POST` | `/api/v1/messages/send` | Send a text message to a personal phone number. |

Send a message:

```sh
curl -X POST http://localhost:8080/api/v1/messages/send \
  -H "Authorization: Bearer $API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"to":"628123456789","text":"Halo"}'
```

Check status:

```sh
curl -H "X-API-Key: $API_KEY" http://localhost:8080/api/v1/status
```

## Dashboard

Open `https://<your-domain>/dashboard` and sign in with the configured `API_KEY`. The dashboard provides:

- Connection health, WhatsApp status, phone number, uptime, and pairing QR code.
- A confirmed send-message form and confirmed WhatsApp device logout action.
- An API test console for the gateway's health, status, QR, send, and logout endpoints.

The dashboard only calls fixed, allowlisted gateway routes; it does not accept arbitrary URLs or expose the API key to page scripts. Sign-in exchanges the API key for a 12-hour, `HttpOnly`, `SameSite=Strict` session cookie. State-changing dashboard requests require a CSRF token. Sessions are held in server memory, so a process restart signs dashboard users out; the WhatsApp device session remains stored in Redis. Login attempts are rate limited per client IP.

Serve the dashboard over HTTPS in production. When TLS terminates at a reverse proxy, configure it to set `X-Forwarded-Proto: https` and to overwrite any client-supplied value. Restrict access to the dashboard at the proxy/network layer if it should be private to operators.

## Webhook

Incoming one-to-one messages are queued to a small worker pool. The gateway sends an HTTP POST with:

- `Content-Type: application/json`
- `X-Webhook-Event: message.personal`
- `X-Webhook-Signature: sha256=<hex HMAC-SHA256 of the exact request body>`

Example payload:

```json
{
  "event": "message.personal",
  "timestamp": "2026-11-29T10:30:00Z",
  "data": {
    "message_id": "3EB0C767D097B7C7C030",
    "from": "628123456789",
    "jid": "628123456789@s.whatsapp.net",
    "push_name": "Budi",
    "type": "text",
    "text": "Halo",
    "is_forwarded": false
  }
}
```

Non-2xx responses and network errors are retried up to three times after the initial attempt, with delays of 2, 5, and 15 seconds. The message ID is claimed in Redis for 24 hours to suppress duplicate delivery after reconnects. If webhook delivery exhausts retries, the claim is released so a subsequent WhatsApp redelivery can be attempted.
Webhook redirects are not followed; configure the final HTTP(S) endpoint directly.

## Deploy to Railway

1. Create a Railway project and add a Redis service.
2. Deploy this repository; Railway builds the included Dockerfile.
3. Configure `REDIS_URL` from the Redis service, and set a strong `API_KEY`.
4. Set `WEBHOOK_URL` and `WEBHOOK_SECRET` if webhook delivery is required.
5. Generate a public domain, open `/dashboard` over HTTPS, and sign in with `API_KEY`. Use the dashboard to scan the QR code and operate the gateway; the API remains available for integrations.

`railway.toml` configures `/health` as the health check and enables restart-on-failure. Railway sends `SIGTERM` during redeploy; the service disconnects without logging out and drains queued webhook work before exit.

## Verify

```sh
gofmt -w ./cmd ./internal
go test ./...
go build ./...
go vet ./...
```
