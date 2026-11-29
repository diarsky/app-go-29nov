package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDispatcherSendsSignedPersonalMessage(t *testing.T) {
	const secret = "test-webhook-secret"
	timestamp := time.Date(2026, time.November, 29, 10, 30, 0, 0, time.UTC)
	requests := make(chan *http.Request, 1)
	bodies := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		requests <- r.Clone(context.Background())
		bodies <- body
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	dispatcher := NewDispatcher(server.URL, secret, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	if err := dispatcher.Enqueue(Message{
		MessageID: "message-1", From: "628123456789", JID: "628123456789@s.whatsapp.net",
		PushName: "Budi", Type: "text", Text: "Halo", Timestamp: timestamp,
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := dispatcher.Close(ctx); err != nil {
		t.Fatal(err)
	}

	request := <-requests
	body := <-bodies
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	wantSignature := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if got := request.Header.Get("X-Webhook-Signature"); got != wantSignature {
		t.Fatalf("signature = %q, want %q", got, wantSignature)
	}
	if request.Header.Get("X-Webhook-Event") != "message.personal" {
		t.Fatalf("event header = %q", request.Header.Get("X-Webhook-Event"))
	}
	var payload struct {
		Event     string    `json:"event"`
		Timestamp time.Time `json:"timestamp"`
		Data      Message   `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Event != "message.personal" || payload.Data.MessageID != "message-1" || payload.Data.Text != "Halo" {
		t.Fatalf("unexpected webhook payload: %#v", payload)
	}
	if !payload.Timestamp.Equal(timestamp) {
		t.Fatalf("payload timestamp = %v, want %v", payload.Timestamp, timestamp)
	}
}
