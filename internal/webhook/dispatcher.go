package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

const (
	workerCount = 5
	queueSize   = 100
)

var retryDelays = [...]time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second}

type Message struct {
	MessageID   string    `json:"message_id"`
	From        string    `json:"from"`
	JID         string    `json:"jid"`
	PushName    string    `json:"push_name"`
	Type        string    `json:"type"`
	Text        string    `json:"text,omitempty"`
	IsForwarded bool      `json:"is_forwarded"`
	Timestamp   time.Time `json:"-"`
}

type payload struct {
	Event     string    `json:"event"`
	Timestamp time.Time `json:"timestamp"`
	Data      Message   `json:"data"`
}

type Dispatcher struct {
	url    string
	secret []byte
	log    *slog.Logger
	client *http.Client
	queue  chan Message
	dedup  Deduplicator
	wg     sync.WaitGroup
	mu     sync.Mutex
	closed bool
}

type Deduplicator interface {
	Claim(context.Context, string) (bool, error)
	Forget(context.Context, string) error
}

func NewDispatcher(endpoint, secret string, logger *slog.Logger, dedup Deduplicator) *Dispatcher {
	if logger == nil {
		logger = slog.Default()
	}
	dispatcher := &Dispatcher{
		url: endpoint, secret: []byte(secret), log: logger,
		client: &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		queue: make(chan Message, queueSize), dedup: dedup,
	}
	for range workerCount {
		dispatcher.wg.Add(1)
		go dispatcher.worker()
	}
	return dispatcher
}

func (d *Dispatcher) Enqueue(message Message) error {
	if message.MessageID == "" {
		return errors.New("webhook message ID cannot be empty")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return errors.New("webhook dispatcher is closed")
	}
	select {
	case d.queue <- message:
		return nil
	default:
		return errors.New("webhook queue is full")
	}
}

func (d *Dispatcher) Close(ctx context.Context) error {
	d.mu.Lock()
	if !d.closed {
		d.closed = true
		close(d.queue)
	}
	d.mu.Unlock()
	done := make(chan struct{})
	go func() {
		d.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for webhook queue to drain: %w", ctx.Err())
	}
}

func (d *Dispatcher) worker() {
	defer d.wg.Done()
	for message := range d.queue {
		if d.dedup != nil {
			claimed, err := d.dedup.Claim(context.Background(), message.MessageID)
			if err != nil {
				d.log.Error("could not claim webhook message", "message_id", message.MessageID, "error", err)
				continue
			}
			if !claimed {
				continue
			}
		}
		if err := d.dispatch(message); err != nil {
			d.log.Error("webhook delivery failed", "message_id", message.MessageID, "error", err)
			if d.dedup != nil {
				if releaseErr := d.dedup.Forget(context.Background(), message.MessageID); releaseErr != nil {
					d.log.Error("could not release failed webhook message", "message_id", message.MessageID, "error", releaseErr)
				}
			}
		}
	}
}

func (d *Dispatcher) dispatch(message Message) error {
	timestamp := message.Timestamp
	if timestamp.IsZero() {
		timestamp = time.Now().UTC()
	}
	body, err := json.Marshal(payload{
		Event: "message.personal", Timestamp: timestamp.UTC(), Data: message,
	})
	if err != nil {
		return fmt.Errorf("encode webhook payload: %w", err)
	}
	signature := Sign(body, d.secret)
	var lastErr error
	for attempt := 0; attempt <= len(retryDelays); attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(retryDelays[attempt-1])
			<-timer.C
		}
		request, err := http.NewRequest(http.MethodPost, d.url, bytes.NewReader(body))
		if err != nil {
			return fmt.Errorf("create webhook request: %w", err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Webhook-Event", "message.personal")
		request.Header.Set("X-Webhook-Signature", "sha256="+signature)
		response, err := d.client.Do(request)
		if err != nil {
			lastErr = err
		} else {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
			_ = response.Body.Close()
			if response.StatusCode >= 200 && response.StatusCode < 300 {
				return nil
			}
			lastErr = fmt.Errorf("webhook returned HTTP %d", response.StatusCode)
		}
		if attempt < len(retryDelays) {
			d.log.Warn("webhook delivery retry", "message_id", message.MessageID, "attempt", attempt+1, "error", lastErr)
		}
	}
	return fmt.Errorf("webhook delivery exhausted retries: %w", lastErr)
}

func Sign(body []byte, secret []byte) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}
