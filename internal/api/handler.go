package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/diarsky/app-go-29nov/internal/whatsapp"
)

type sendRequest struct {
	To   string `json:"to"`
	Text string `json:"text"`
}

func decodeJSON(w http.ResponseWriter, r *http.Request, destination any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("request body must contain a single JSON object")
		}
		return fmt.Errorf("invalid trailing JSON data: %w", err)
	}
	return nil
}

func normalizeRecipient(recipient string) (string, error) {
	recipient = strings.TrimSpace(recipient)
	recipient = strings.TrimPrefix(recipient, "+")
	if len(recipient) < 5 || len(recipient) > 15 {
		return "", errors.New("to must be a phone number containing 5 to 15 digits")
	}
	for _, digit := range recipient {
		if digit < '0' || digit > '9' {
			return "", errors.New("to must contain only digits and an optional leading +")
		}
	}
	return recipient, nil
}

func healthHandler(manager *whatsapp.Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		snapshot := manager.Snapshot()
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "ok", "wa_connected": snapshot.Status == whatsapp.StatusConnected,
		})
	}
}

func statusHandler(manager *whatsapp.Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		snapshot := manager.Snapshot()
		writeJSON(w, http.StatusOK, map[string]any{
			"status": snapshot.Status, "phone_number": snapshot.PhoneNumber,
			"uptime_seconds": int64(snapshot.Uptime.Seconds()),
		})
	}
}

func qrHandler(manager *whatsapp.Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		qrString, qrPNG, ok := manager.QR()
		if !ok {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "QR code is not pending"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"qr_string": qrString, "qr_base64_png": qrPNG})
	}
}

func sendMessageHandler(manager *whatsapp.Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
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
		if err := manager.SendText(r.Context(), recipient, request.Text); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "sent"})
	}
}

func whatsappLogoutHandler(manager *whatsapp.Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := manager.Logout(r.Context()); err != nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "logging_out"})
	}
}
