# CLAUDE.md — Lightweight WhatsApp Personal Gateway (Go + Redis + Railway)

## 1. Gambaran Umum Proyek (Project Overview)
Proyek ini adalah layanan **Unofficial WhatsApp API Gateway** berbasis **Golang** yang dirancang secara ekstrem untuk efisiensi memori, stabilitas koneksi 24/7, dan kemudahan deployment di **Railway** menggunakan **Redis** sebagai satu-satunya penyimpanan (*single source of truth*).

### Tujuan Utama
1. **Ultra-Lightweight (Single Purpose):** Hanya menangani **pesan personal (1-on-1 private chat)**. Semua fitur lain (grup, status/story, channel/newsletter, panggilan suara/video, sinkronisasi riwayat massal, auto-download media berat) **diabaikan total** sejak level *event filtering* agar konsumsi RAM tetap minimal (< 40 MB).
2. **Koneksi Persisten 24/7 (Headless Worker):** Koneksi WhatsApp berjalan sebagai *background service* independen di server. Browser/klien hanya dibutuhkan sekali saat proses *pairing* (scan QR Code). Setelah terhubung, browser dapat ditutup dan koneksi tetap hidup 24/7 dengan mekanisme *auto-reconnect*.
3. **Stateless Container + Redis Persistence:** Seluruh kredensial sesi perangkat (*device keys*, *pre-keys*, *identity keys*, *app state*) disimpan di **Redis**, sehingga kontainer di Railway dapat di-restart atau di-redeploy tanpa kehilangan sesi login (tidak perlu scan QR ulang).
4. **Webhook-Driven:** Setiap pesan personal masuk langsung diteruskan secara *asynchronous* ke endpoint eksternal (`WEBHOOK_URL`) dengan tanda tangan keamanan (`HMAC-SHA256`) dan mekanisme *retry*.

---

## 2. Tech Stack & Dependensi Utama
- **Bahasa:** Go `1.26+` (memanfaatkan `net/http` routing standar yang cepat & ringan, serta `log/slog` untuk *structured JSON logging*; versi ini mengikuti persyaratan dependensi `whatsmeow` saat ini).
- **WhatsApp Protocol Library:** `go.mau.fi/whatsmeow` (implementasi protokol WhatsApp Multi-Device berbasis WebSocket tanpa browser/Puppeteer).
- **Database / State Store:** Redis via `github.com/redis/go-redis/v9`.
- **QR Code Generator:** `github.com/skip2/go-qrcode` (untuk merender QR Code dalam bentuk Base64 PNG / terminal string saat *pairing*).
- **Deployment Target:** Railway (Docker multi-stage build, `CGO_ENABLED=0`).

---

## 3. Batasan Ketat & Aturan Filtering (Strict Scope)
Untuk menjaga performa tinggi dan mencegah pemborosan resource, implementasi **WAJIB** mematuhi aturan berikut:

1. **Hanya Pesan Personal Masuk (Incoming Personal Messages):**
   - Proses event hanya jika `evt.Info.Chat.Server == types.DefaultUserServer` (`@s.whatsapp.net`) dan `!evt.Info.IsGroup`.
   - Abaikan pesan dari diri sendiri (`evt.Info.IsFromMe == true`) kecuali dikonfigurasi lain, serta abaikan pesan sistem/protokol (`ProtocolMessage`, `SenderKeyDistributionMessage`, dll).
   - Abaikan total chat dari `status@broadcast`, `@g.us` (grup), dan `@newsletter` (saluran).
2. **Tanpa Unduhan Media Otomatis (Zero Media Download):**
   - Jangan memanggil `client.Download()` untuk gambar, video, dokumen, atau audio.
   - Ekstrak hanya teks pesan (`Conversation`, `ExtendedTextMessage.Text`) atau metadata dasar (tipe pesan seperti `image`, `document`, `audio`, serta `caption` jika ada).
3. **Kirim Pesan Minimalis (Opsional/Ringan):**
   - Sediakan satu endpoint REST `POST /api/v1/messages/send` khusus untuk mengirim pesan teks personal (`recipient` + `text`) guna melengkapi kebutuhan balasan otomatis dari sistem webhook.

---

## 4. Arsitektur Penyimpanan Redis (`internal/store/redis`)
Karena Railway menggunakan *ephemeral filesystem* dan proyek ini menetapkan **Redis** sebagai satu-satunya database, jangan gunakan SQLite atau PostgreSQL.

Implementasikan custom `whatsmeow/store` berbasis Redis menggunakan `go-redis/v9`:
1. **Device & Cryptographic Store:**
   - Implementasikan interface `store.DeviceContainer` dan sub-store yang dibutuhkan `whatsmeow` (`IdentityStore`, `SessionStore`, `PreKeyStore`, `AppStateSyncKeyStore`, `AppStateStore`, `ContactStore`) ke dalam struktur key Redis dengan prefix terorganisir:
     - `wa:device:info` (Hash/JSON data JID, RegistrationID, NoiseKey, IdentityKey, AdvSecretKey)
     - `wa:sessions:{address}` (Byte slice sesi Signal)
     - `wa:prekeys:{id}` (Hash/String PreKeys)
     - `wa:identities:{address}` (Identity keys lawan bicara)
     - `wa:appstate:{name}:{id}` (App state sync keys & versions)
   - *Catatan:* Untuk `SenderKeyStore` (khusus enkripsi grup), cukup gunakan implementasi *no-op* karena pesan grup tidak diproses.
2. **Message Deduplication (Idempotency):**
   - Simpan `message_id` yang sudah diproses ke Redis menggunakan `SET wa:dedup:{message_id} 1 EX 86400` (`SETNX` dengan TTL 24 jam) untuk mencegah *duplicate webhook delivery* saat terjadi *reconnect*.
3. **Connection & QR State Cache:**
   - Simpan status koneksi terkini (`disconnected`, `qr_pending`, `connected`) dan string QR terbaru di memori (dilindungi `sync.RWMutex`) serta sinkronkan status dasar ke Redis.

---

## 5. Manajemen Koneksi 24/7 & Graceful Shutdown
1. **Background Lifecycle:**
   - Goroutine WhatsApp client dimulai saat aplikasi *booting* (`main.go`), berjalan independen dari siklus HTTP request.
   - Jika sesi valid sudah ada di Redis, client otomatis memanggil `client.Connect()` tanpa menunggu interaksi user.
   - Jika belum ada sesi di Redis, client menghasilkan channel QR code (`GetQRChannel`) dan menyimpannya agar dapat diambil melalui endpoint `GET /api/v1/auth/qr`.
2. **Auto-Reconnect & Keep-Alive:**
   - Aktifkan `client.EnableAutoReconnect = true`.
   - Tangani event `events.Disconnected`, `events.StreamReplaced`, dan `events.LoggedOut`:
     - Jika `events.LoggedOut`: bersihkan seluruh key sesi `wa:*` di Redis dan reset state ke `disconnected`.
     - Jika terputus karena jaringan: lakukan *reconnect* dengan *exponential backoff* (1s, 2s, 4s, ..., maksimal 60s).
3. **Graceful Shutdown (Krusial untuk Railway):**
   - Saat Railway melakukan redeploy, sistem mengirim sinyal `SIGTERM`.
   - Aplikasi **WAJIB** menangkap `SIGTERM`/`SIGINT`, lalu memanggil `client.Disconnect()` (bukan `Logout()`!) dan menyelesaikan antrean webhook yang sedang berjalan sebelum proses keluar. Hal ini mencegah konflik sesi ganda (*stream conflict*) saat kontainer baru menyala.

---

## 6. Spesifikasi API & Webhook

### A. Keamanan Endpoint
- Semua endpoint `/api/v1/*` wajib dilindungi middleware autentikasi header:
  `Authorization: Bearer <API_KEY>` atau `X-API-Key: <API_KEY>`.
- Endpoint `GET /health` terbuka tanpa auth khusus untuk *Railway Healthcheck*.

### B. Daftar Endpoint HTTP
| Method | Path | Deskripsi |
| :--- | :--- | :--- |
| `GET` | `/health` | Mengembalikan status HTTP `200 OK` (`{"status":"ok","wa_connected":true}`). |
| `GET` | `/api/v1/status` | Mengecek status koneksi WhatsApp (`disconnected`, `qr_pending`, `connected`), nomor HP terhubung, dan uptime. |
| `GET` | `/api/v1/auth/qr` | Mengembalikan QR Code dalam format JSON (`qr_string` & `qr_base64_png`) jika status `qr_pending`. |
| `POST` | `/api/v1/auth/logout` | Melakukan logout perangkat dari WhatsApp dan menghapus seluruh data sesi di Redis. |
| `POST` | `/api/v1/messages/send` | Mengirim pesan teks personal. Body: `{"to": "628123456789", "text": "Halo"}`. |

### C. Outbound Webhook (Pesan Personal Masuk)
Ketika pesan personal diterima, kirim HTTP `POST` ke `WEBHOOK_URL` dengan header:
- `Content-Type: application/json`
- `X-Webhook-Event: message.personal`
- `X-Webhook-Signature: sha256=<HMAC_SHA256(body, WEBHOOK_SECRET)>`

**Format Payload JSON:**
```json
{
  "event": "message.personal",
  "timestamp": "2026-11-29T10:30:00Z",
  "data": {
    "message_id": "3EB0C767D097B7C7C030",
    "from": "628123456789",
    "jid": "628123456789@s.whatsapp.net",
    "push_name": "Budi Santoso",
    "type": "text",
    "text": "Halo, apakah layanan aktif?",
    "is_forwarded": false
  }
}
```
- **Mekanisme Retry:** Gunakan *worker pool* ringan (misal 5 goroutine) dengan *timeout* HTTP 10 detik dan maksimal 3x percobaan ulang (*exponential backoff*: 2s, 5s, 15s) jika endpoint webhook mengembalikan status non-2xx.

---

## 7. Struktur Repositori Target (Production-Ready)
Hasil akhir yang harus dihasilkan dalam repositori GitHub:

```text
whatsapp-personal-gateway/
├── cmd/
│   └── server/
│       └── main.go                 # Entry point, DI, lifecycle & graceful shutdown
├── internal/
│   ├── api/
│   │   ├── handler.go              # HTTP handlers (/health, /status, /qr, /logout, /send)
│   │   ├── middleware.go           # API Key auth, recovery, request logger
│   │   └── router.go               # Definisi routing net/http
│   ├── config/
│   │   └── config.go               # Parsing & validasi environment variables
│   ├── store/
│   │   └── redis/
│   │       ├── client.go           # Inisialisasi go-redis (parsing REDIS_URL)
│   │       ├── device_store.go     # Implementasi interface whatsmeow/store di Redis
│   │       └── dedup.go            # Deduplikasi message_id dengan TTL
│   ├── webhook/
│   │   └── dispatcher.go           # Async HTTP sender, HMAC signer, retry logic
│   └── whatsapp/
│       ├── manager.go              # Koneksi 24/7, QR handling, auto-reconnect
│       └── filter.go               # Filtering ketat khusus pesan personal & ekstraksi teks
├── .env.example                    # Template konfigurasi environment
├── .gitignore                      # Ignore binary, .env, IDE files
├── Dockerfile                      # Multi-stage build (golang:1.26-alpine -> alpine)
├── railway.toml                    # Konfigurasi deploy, healthcheck & restart policy Railway
├── go.mod
├── go.sum
└── README.md                       # Dokumentasi instalasi, API docs, & panduan deploy Railway
```

---

## 8. Konfigurasi Environment & Railway (`railway.toml` & `Dockerfile`)

### Environment Variables (`.env.example`)
```env
PORT=8080
REDIS_URL=redis://default:password@localhost:6379
API_KEY=ganti-dengan-secret-api-key-yang-kuat
WEBHOOK_URL=https://domain-anda.com/webhook/whatsapp
WEBHOOK_SECRET=ganti-dengan-webhook-hmac-secret
LOG_LEVEL=info
```

### Spesifikasi `railway.toml`
```toml
[build]
builder = "DOCKERFILE"
dockerfilePath = "Dockerfile"

[deploy]
healthcheckPath = "/health"
healthcheckTimeout = 30
restartPolicyType = "ALWAYS"
restartPolicyMaxRetries = 10
```

### Spesifikasi `Dockerfile`
- **Stage 1 (Builder):** `golang:1.26-alpine`, install `ca-certificates` & `tzdata`, build binary statis dengan `CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /app/server ./cmd/server`.
- **Stage 2 (Runner):** `alpine:3.22` (atau `gcr.io/distroless/static-debian12`), salin sertifikat SSL (`ca-certificates.crt`), binary `/app/server`, jalankan sebagai non-root user.

---

## 9. Instruksi Eksekusi untuk AI Agent (Claude)
Saat diminta membangun repositori ini berdasarkan `CLAUDE.md`, ikuti langkah berikut secara berurutan:
1. Inisialisasi `go.mod` dan pastikan semua dependensi kompatibel (`whatsmeow`, `go-redis/v9`, `go-qrcode`).
2. Bangun layer `internal/config` dan `internal/store/redis` terlebih dahulu dengan perhatian penuh pada serialisasi byte/JSON untuk seluruh interface `whatsmeow/store`.
3. Bangun `internal/webhook` dengan jaminan *non-blocking* agar latensi pengiriman webhook tidak pernah memblokir *event loop* `whatsmeow`.
4. Bangun `internal/whatsapp` dengan *mutex locking* yang aman (*thread-safe*) saat transisi status QR code dan koneksi ulang.
5. Bangun `internal/api` dan `cmd/server/main.go` dengan penanganan `SIGTERM` yang bersih.
6. Sertakan `Dockerfile`, `railway.toml`, `.env.example`, dan `README.md` lengkap dengan contoh `curl` dan langkah deploy 1-klik ke Railway.
7. Verifikasi bahwa seluruh kode dapat di-compile tanpa error (`go build ./...` dan `go vet ./...`).