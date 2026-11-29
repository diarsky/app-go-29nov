package api

import (
	"log/slog"
	"net/http"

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
	mux.HandleFunc("GET /health", healthHandler(config.Manager))
	mux.Handle("GET /api/v1/status", APIKeyAuth(config.APIKey, http.HandlerFunc(statusHandler(config.Manager))))
	mux.Handle("GET /api/v1/auth/qr", APIKeyAuth(config.APIKey, http.HandlerFunc(qrHandler(config.Manager))))
	mux.Handle("POST /api/v1/auth/logout", APIKeyAuth(config.APIKey, http.HandlerFunc(whatsappLogoutHandler(config.Manager))))
	mux.Handle("POST /api/v1/messages/send", APIKeyAuth(config.APIKey, http.HandlerFunc(sendMessageHandler(config.Manager))))

	dashboard := NewDashboard(config.APIKey, config.Manager, config.Logger)
	mux.Handle("/dashboard", dashboard)
	mux.Handle("/dashboard/", dashboard)
	return RequestLogger(config.Logger, Recovery(config.Logger, mux))
}
