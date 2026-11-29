package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/diarsky/app-go-29nov/internal/whatsapp"
)

func TestNormalizeRecipient(t *testing.T) {
	tests := []struct {
		input string
		want  string
		ok    bool
	}{
		{input: "+628123456789", want: "628123456789", ok: true},
		{input: "12345", want: "12345", ok: true},
		{input: "1234", ok: false},
		{input: "1234567890123456", ok: false},
		{input: "62812abc", ok: false},
		{input: "++628123456789", ok: false},
	}
	for _, test := range tests {
		got, err := normalizeRecipient(test.input)
		if (err == nil) != test.ok {
			t.Errorf("normalizeRecipient(%q) error = %v, want success %t", test.input, err, test.ok)
		}
		if err == nil && got != test.want {
			t.Errorf("normalizeRecipient(%q) = %q, want %q", test.input, got, test.want)
		}
	}
}

func TestDecodeJSONRejectsUnknownAndMultipleValues(t *testing.T) {
	for _, body := range []string{
		`{"to":"628123456789","text":"hi","extra":true}`,
		`{"to":"628123456789","text":"hi"} {}`,
	} {
		request := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(body))
		if err := decodeJSON(httptest.NewRecorder(), request, &sendRequest{}); err == nil {
			t.Errorf("decodeJSON accepted invalid body %s", body)
		}
	}
}

func TestHealthIsPublicAndReportsConnection(t *testing.T) {
	manager := whatsapp.NewManager(nil, nil, nil, nil)
	handler := NewRouter(RouterConfig{APIKey: "secret", Manager: manager})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/health", nil))

	if response.Code != http.StatusOK {
		t.Fatalf("health status = %d, want %d", response.Code, http.StatusOK)
	}
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["status"] != "ok" || body["wa_connected"] != false {
		t.Fatalf("unexpected health response: %#v", body)
	}
}

func TestAPIStatusRequiresKey(t *testing.T) {
	manager := whatsapp.NewManager(nil, nil, nil, nil)
	handler := NewRouter(RouterConfig{APIKey: "secret", Manager: manager})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/status", nil))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status code = %d, want %d", response.Code, http.StatusUnauthorized)
	}

	request := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	request.Header.Set("X-API-Key", "secret")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("authenticated status code = %d, want %d", response.Code, http.StatusOK)
	}
}
