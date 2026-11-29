package whatsapp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"github.com/skip2/go-qrcode"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"

	"github.com/diarsky/app-go-29nov/internal/store/redis"
	"github.com/diarsky/app-go-29nov/internal/webhook"
)

const (
	StatusDisconnected = "disconnected"
	StatusQRPending    = "qr_pending"
	StatusConnected    = "connected"
)

type Snapshot struct {
	Status      string
	PhoneNumber string
	QRString    string
	QRBase64PNG string
	Uptime      time.Duration
}

type redisStatus struct {
	Status      string    `json:"status"`
	PhoneNumber string    `json:"phone_number,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type restartRequest struct {
	clearSession bool
	backoff      bool
}

type Manager struct {
	store      *redis.Store
	redis      goredis.Cmdable
	dispatcher *webhook.Dispatcher
	logger     *slog.Logger

	mu         sync.RWMutex
	client     *whatsmeow.Client
	status     string
	phone      string
	qrString   string
	qrPNG      string
	startedAt  time.Time
	cancel     context.CancelFunc
	restarts   chan restartRequest
	wg         sync.WaitGroup
	reconnects atomic.Int64
}

func NewManager(deviceStore *redis.Store, redisClient goredis.Cmdable, dispatcher *webhook.Dispatcher, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{
		store: deviceStore, redis: redisClient, dispatcher: dispatcher, logger: logger,
		status: StatusDisconnected, restarts: make(chan restartRequest, 1),
	}
}

func (m *Manager) Start(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	m.mu.Lock()
	m.cancel = cancel
	m.startedAt = time.Now()
	m.mu.Unlock()
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.run(ctx)
	}()
}

func (m *Manager) Stop(ctx context.Context) error {
	m.mu.Lock()
	cancel := m.cancel
	client := m.client
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if client != nil {
		client.Disconnect()
	}
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stop WhatsApp manager: %w", ctx.Err())
	}
}

func (m *Manager) Snapshot() Snapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var uptime time.Duration
	if !m.startedAt.IsZero() {
		uptime = time.Since(m.startedAt)
	}
	return Snapshot{
		Status: m.status, PhoneNumber: m.phone, QRString: m.qrString,
		QRBase64PNG: m.qrPNG, Uptime: uptime,
	}
}

func (m *Manager) run(ctx context.Context) {
	retry := 0
	m.setState(StatusDisconnected, "", "", "")
	for ctx.Err() == nil {
		device, err := m.store.GetFirstDevice(ctx)
		if err != nil {
			m.logger.Error("could not load WhatsApp device", "error", err)
			m.setState(StatusDisconnected, "", "", "")
			if !sleepContext(ctx, reconnectDelay(retry)) {
				return
			}
			retry++
			continue
		}

		clientLogger := &slogWhatsAppLogger{logger: m.logger}
		device.Log = clientLogger.Sub("store")
		client := whatsmeow.NewClient(device, clientLogger)
		client.EnableAutoReconnect = true
		client.InitialAutoReconnect = true
		m.reconnects.Store(0)
		client.AutoReconnectHook = func(err error) bool {
			m.logger.Warn("WhatsApp reconnect attempt failed", "error", err)
			attempt := m.reconnects.Add(1) - 1
			client.AutoReconnectErrors = 0
			delay := reconnectDelay(int(attempt))
			m.logger.Info("waiting before WhatsApp reconnect", "delay", delay)
			return sleepContext(ctx, delay)
		}
		client.AddEventHandler(func(evt any) {
			m.handleEvent(client, evt)
		})
		m.mu.Lock()
		m.client = client
		m.mu.Unlock()

		var qrChannel <-chan whatsmeow.QRChannelItem
		if device.ID == nil {
			qrChannel, err = client.GetQRChannel(ctx)
			if err != nil {
				m.logger.Error("could not open WhatsApp QR channel", "error", err)
				client.Disconnect()
				if !sleepContext(ctx, reconnectDelay(retry)) {
					return
				}
				retry++
				continue
			}
		}

		if err := client.ConnectContext(ctx); err != nil {
			m.logger.Error("could not connect WhatsApp client", "error", err)
			client.Disconnect()
			m.setState(StatusDisconnected, "", "", "")
			if !sleepContext(ctx, reconnectDelay(retry)) {
				return
			}
			retry++
			continue
		}
		retry = 0

		restart, shouldRestart := m.waitForClient(ctx, qrChannel)
		client.Disconnect()
		if ctx.Err() != nil {
			return
		}
		if shouldRestart {
			if restart.clearSession {
				if err := m.store.DeleteDevice(ctx, device); err != nil {
					m.logger.Error("could not clear logged-out WhatsApp session", "error", err)
				}
			}
			m.setState(StatusDisconnected, "", "", "")
			if restart.backoff {
				if !sleepContext(ctx, reconnectDelay(retry)) {
					return
				}
				retry++
			}
			continue
		}
		if qrChannel != nil {
			if !sleepContext(ctx, reconnectDelay(retry)) {
				return
			}
			retry++
		}
	}
}

func (m *Manager) waitForClient(ctx context.Context, qrChannel <-chan whatsmeow.QRChannelItem) (restartRequest, bool) {
	for {
		select {
		case <-ctx.Done():
			return restartRequest{}, false
		case restart := <-m.restarts:
			return restart, true
		case item, ok := <-qrChannel:
			if !ok {
				qrChannel = nil
				continue
			}
			switch item.Event {
			case whatsmeow.QRChannelEventCode:
				png, err := qrcode.Encode(item.Code, qrcode.Medium, 256)
				if err != nil {
					m.logger.Error("could not render WhatsApp QR code", "error", err)
					continue
				}
				m.setState(StatusQRPending, "", item.Code, base64.StdEncoding.EncodeToString(png))
			case "success":
				m.setState(StatusDisconnected, "", "", "")
			case "timeout":
				m.logger.Info("WhatsApp QR code expired")
				m.setState(StatusDisconnected, "", "", "")
				return restartRequest{}, false
			case whatsmeow.QRChannelEventError:
				m.logger.Error("WhatsApp QR pairing failed", "error", item.Error)
				m.setState(StatusDisconnected, "", "", "")
				return restartRequest{}, false
			default:
				if strings.HasPrefix(item.Event, "err-") {
					m.logger.Error("WhatsApp pairing requires attention", "event", item.Event)
					m.setState(StatusDisconnected, "", "", "")
					return restartRequest{}, false
				}
			}
		}
	}
}

func (m *Manager) handleEvent(client *whatsmeow.Client, event any) {
	m.mu.RLock()
	isCurrent := m.client == client
	m.mu.RUnlock()
	if !isCurrent {
		return
	}
	switch evt := event.(type) {
	case *events.Connected:
		m.reconnects.Store(0)
		phone := ""
		if client.Store.ID != nil {
			phone = strings.Split(client.Store.ID.User, ":")[0]
		}
		m.setState(StatusConnected, phone, "", "")
		m.logger.Info("WhatsApp connected", "phone", phone)
	case *events.Disconnected:
		m.setState(StatusDisconnected, "", "", "")
		m.logger.Warn("WhatsApp disconnected")
	case *events.LoggedOut:
		m.logger.Warn("WhatsApp session logged out", "reason", evt.Reason.String())
		m.setState(StatusDisconnected, "", "", "")
		select {
		case m.restarts <- restartRequest{clearSession: true}:
		default:
		}
	case *events.StreamReplaced:
		m.logger.Error("WhatsApp session was replaced by another connection")
		m.setState(StatusDisconnected, "", "", "")
		select {
		case m.restarts <- restartRequest{backoff: true}:
		default:
		}
	case *events.Message:
		message, ok := FilterMessage(evt)
		if !ok {
			return
		}
		if m.dispatcher == nil {
			m.logger.Error("incoming personal message was not dispatched: WEBHOOK_URL is not configured", "message_id", message.MessageID)
			return
		}
		err := m.dispatcher.Enqueue(webhook.Message{
			MessageID: message.MessageID, From: message.From, JID: message.JID,
			PushName: message.PushName, Type: message.Type, Text: message.Text,
			IsForwarded: message.IsForwarded, Timestamp: message.Timestamp,
		})
		if err != nil {
			m.logger.Error("could not queue incoming personal message", "message_id", message.MessageID, "error", err)
		}
	}
}

func (m *Manager) setState(status, phone, qr, png string) {
	m.mu.Lock()
	m.status, m.phone, m.qrString, m.qrPNG = status, phone, qr, png
	m.mu.Unlock()
	data, err := json.Marshal(redisStatus{Status: status, PhoneNumber: phone, UpdatedAt: time.Now().UTC()})
	if err != nil {
		m.logger.Error("could not encode WhatsApp state", "error", err)
		return
	}
	if err := m.redis.Set(context.Background(), "wa:status", data, 0).Err(); err != nil {
		m.logger.Error("could not sync WhatsApp state to Redis", "error", err)
	}
}

func (m *Manager) SendText(ctx context.Context, recipient, text string) error {
	m.mu.RLock()
	client := m.client
	status := m.status
	m.mu.RUnlock()
	if client == nil || status != StatusConnected || !client.IsConnected() {
		return errors.New("WhatsApp client is not connected")
	}
	jid := types.NewJID(recipient, types.DefaultUserServer)
	_, err := client.SendMessage(ctx, jid, &waE2E.Message{Conversation: stringPointer(text)})
	if err != nil {
		return fmt.Errorf("send WhatsApp message: %w", err)
	}
	return nil
}

func (m *Manager) Logout(ctx context.Context) error {
	m.mu.RLock()
	client := m.client
	m.mu.RUnlock()
	if client == nil || client.Store.ID == nil {
		return errors.New("WhatsApp device is not paired")
	}
	if err := client.Logout(ctx); err != nil {
		return fmt.Errorf("WhatsApp logout: %w", err)
	}
	if err := m.store.DeleteDevice(ctx, client.Store); err != nil {
		return fmt.Errorf("clear WhatsApp session from Redis: %w", err)
	}
	select {
	case m.restarts <- restartRequest{}:
	default:
	}
	return nil
}

func (m *Manager) QR() (string, string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.status != StatusQRPending || m.qrString == "" {
		return "", "", false
	}
	return m.qrString, m.qrPNG, true
}

func reconnectDelay(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	if attempt > 6 {
		return 60 * time.Second
	}
	return time.Duration(1<<attempt) * time.Second
}

func sleepContext(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func stringPointer(value string) *string {
	return &value
}

type slogWhatsAppLogger struct {
	logger *slog.Logger
}

func (l *slogWhatsAppLogger) Warnf(message string, args ...any) {
	l.logger.Warn(fmt.Sprintf(message, args...))
}

func (l *slogWhatsAppLogger) Errorf(message string, args ...any) {
	l.logger.Error(fmt.Sprintf(message, args...))
}

func (l *slogWhatsAppLogger) Infof(message string, args ...any) {
	l.logger.Info(fmt.Sprintf(message, args...))
}

func (l *slogWhatsAppLogger) Debugf(message string, args ...any) {
	l.logger.Debug(fmt.Sprintf(message, args...))
}

func (l *slogWhatsAppLogger) Sub(module string) waLog.Logger {
	return &slogWhatsAppLogger{logger: l.logger.With("module", module)}
}
