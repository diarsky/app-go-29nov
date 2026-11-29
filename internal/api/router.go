package api

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/diarsky/app-go-29nov/internal/whatsapp"
)

type RouterConfig struct {
	APIKey  string
	Manager *whatsapp.Manager
	Logger  *slog.Logger
}

func NewRouter(config RouterConfig) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/api/v1/", APIKeyAuth(config.APIKey, http.NotFoundHandler()))
	mux.Handle("/api/v1", APIKeyAuth(config.APIKey, http.NotFoundHandler()))
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		snapshot := config.Manager.Snapshot()
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "ok", "wa_connected": snapshot.Status == whatsapp.StatusConnected,
		})
	})
	mux.Handle("GET /api/v1/status", APIKeyAuth(config.APIKey, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		snapshot := config.Manager.Snapshot()
		writeJSON(w, http.StatusOK, map[string]any{
			"status": snapshot.Status, "phone_number": snapshot.PhoneNumber,
			"uptime_seconds": int64(snapshot.Uptime.Seconds()),
		})
	})))
	mux.Handle("GET /api/v1/auth/qr", APIKeyAuth(config.APIKey, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		qrString, qrPNG, ok := config.Manager.QR()
		if !ok {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "QR code is not pending"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"qr_string": qrString, "qr_base64_png": qrPNG})
	})))
	mux.Handle("POST /api/v1/auth/logout", APIKeyAuth(config.APIKey, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := config.Manager.Logout(r.Context()); err != nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "logging_out"})
	})))
	mux.Handle("POST /api/v1/messages/send", APIKeyAuth(config.APIKey, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request sendRequest
		if err := decodeJSON(w, r, &request); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		recipient, err := normalizeRecipient(request.To)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if strings.TrimSpace(request.Text) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "text is required"})
			return
		}
		if err := config.Manager.SendText(r.Context(), recipient, request.Text); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "sent"})
	})))
	return RequestLogger(config.Logger, Recovery(config.Logger, mux))
}
