package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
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
