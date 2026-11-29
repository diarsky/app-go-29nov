package api

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/diarsky/app-go-29nov/internal/whatsapp"
)

//go:embed static/*
var dashboardFiles embed.FS

const (
	dashboardSessionCookie = "gateway_dashboard_session"
	dashboardSessionTTL    = 12 * time.Hour
	dashboardLoginWindow   = 5 * time.Minute
	dashboardLoginLimit    = 5
	maxDashboardSessions   = 1000
)

type dashboardSession struct {
	csrfToken string
	expiresAt time.Time
}

type dashboardLoginWindowState struct {
	startedAt time.Time
	failures  int
}

type Dashboard struct {
	apiKey    string
	manager   *whatsapp.Manager
	logger    *slog.Logger
	handler   http.Handler
	sessions  map[string]dashboardSession
	sessionMu sync.Mutex
	loginMu   sync.Mutex
	loginByIP map[string]dashboardLoginWindowState
}

func NewDashboard(apiKey string, manager *whatsapp.Manager, logger *slog.Logger) *Dashboard {
	if logger == nil {
		logger = slog.Default()
	}
	dashboard := &Dashboard{
		apiKey: apiKey, manager: manager, logger: logger,
		sessions:  make(map[string]dashboardSession),
		loginByIP: make(map[string]dashboardLoginWindowState),
	}
	dashboard.handler = dashboardSecurityHeaders(dashboard.routes())
	return dashboard
}

func (d *Dashboard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.handler.ServeHTTP(w, r)
}

func (d *Dashboard) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /dashboard", d.serveIndex)
	mux.HandleFunc("GET /dashboard/{$}", d.serveIndex)
	mux.Handle("GET /dashboard/assets/", http.StripPrefix("/dashboard/assets/", http.FileServer(http.FS(dashboardAssetFS()))))
	mux.HandleFunc("POST /dashboard/session", d.login)
	mux.HandleFunc("GET /dashboard/session", d.sessionInfo)
	mux.Handle("POST /dashboard/session/logout", d.requireSession(true, http.HandlerFunc(d.logoutSession)))
	mux.Handle("GET /dashboard/api/health", d.requireSession(false, http.HandlerFunc(healthHandler(d.manager))))
	mux.Handle("GET /dashboard/api/status", d.requireSession(false, http.HandlerFunc(statusHandler(d.manager))))
	mux.Handle("GET /dashboard/api/auth/qr", d.requireSession(false, http.HandlerFunc(qrHandler(d.manager))))
	mux.Handle("POST /dashboard/api/auth/logout", d.requireSession(true, http.HandlerFunc(whatsappLogoutHandler(d.manager))))
	mux.Handle("POST /dashboard/api/messages/send", d.requireSession(true, http.HandlerFunc(sendMessageHandler(d.manager))))
	mux.Handle("/dashboard/api/", d.requireSession(false, http.NotFoundHandler()))
	return mux
}

func dashboardAssetFS() fs.FS {
	assets, err := fs.Sub(dashboardFiles, "static")
	if err != nil {
		panic(fmt.Errorf("open embedded dashboard assets: %w", err))
	}
	return assets
}

func (d *Dashboard) serveIndex(w http.ResponseWriter, _ *http.Request) {
	data, err := dashboardFiles.ReadFile("static/index.html")
	if err != nil {
		d.logger.Error("read embedded dashboard page", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "dashboard is unavailable"})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(data); err != nil {
		d.logger.Error("write dashboard page", "error", err)
	}
}

func (d *Dashboard) login(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r.RemoteAddr)
	if allowed, wait := d.allowLogin(ip); !allowed {
		w.Header().Set("Retry-After", fmt.Sprintf("%d", max(1, int(wait.Seconds()))))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many login attempts"})
		return
	}

	var request struct {
		APIKey string `json:"api_key"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		d.recordLoginFailure(ip)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid login request"})
		return
	}
	if request.APIKey == "" || subtle.ConstantTimeCompare([]byte(request.APIKey), []byte(d.apiKey)) != 1 {
		d.recordLoginFailure(ip)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		return
	}
	d.clearLoginFailures(ip)

	sessionID, session, err := d.createSession()
	if err != nil {
		d.logger.Error("create dashboard session", "error", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "could not create dashboard session"})
		return
	}
	http.SetCookie(w, d.sessionCookie(r, sessionID, session.expiresAt))
	writeJSON(w, http.StatusOK, map[string]string{"csrf_token": session.csrfToken})
}

func (d *Dashboard) sessionInfo(w http.ResponseWriter, r *http.Request) {
	session, ok := d.lookupRequestSession(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"csrf_token": session.csrfToken})
}

func (d *Dashboard) logoutSession(w http.ResponseWriter, r *http.Request) {
	sessionID, _ := r.Cookie(dashboardSessionCookie)
	d.sessionMu.Lock()
	delete(d.sessions, sessionID.Value)
	d.sessionMu.Unlock()
	http.SetCookie(w, d.expiredSessionCookie(r))
	writeJSON(w, http.StatusOK, map[string]string{"status": "logged_out"})
}

func (d *Dashboard) requireSession(requireCSRF bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, ok := d.lookupRequestSession(w, r)
		if !ok {
			return
		}
		if requireCSRF && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(session.csrfToken)) != 1 {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "invalid CSRF token"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (d *Dashboard) lookupRequestSession(w http.ResponseWriter, r *http.Request) (dashboardSession, bool) {
	cookie, err := r.Cookie(dashboardSessionCookie)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "dashboard login required"})
		return dashboardSession{}, false
	}
	d.sessionMu.Lock()
	session, ok := d.sessions[cookie.Value]
	if ok && time.Now().After(session.expiresAt) {
		delete(d.sessions, cookie.Value)
		ok = false
	}
	d.sessionMu.Unlock()
	if !ok {
		http.SetCookie(w, d.expiredSessionCookie(r))
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "dashboard session expired"})
		return dashboardSession{}, false
	}
	return session, true
}

func (d *Dashboard) createSession() (string, dashboardSession, error) {
	sessionID, err := randomToken()
	if err != nil {
		return "", dashboardSession{}, err
	}
	csrfToken, err := randomToken()
	if err != nil {
		return "", dashboardSession{}, err
	}
	now := time.Now()
	session := dashboardSession{csrfToken: csrfToken, expiresAt: now.Add(dashboardSessionTTL)}
	d.sessionMu.Lock()
	defer d.sessionMu.Unlock()
	for id, existing := range d.sessions {
		if now.After(existing.expiresAt) {
			delete(d.sessions, id)
		}
	}
	if len(d.sessions) >= maxDashboardSessions {
		return "", dashboardSession{}, errors.New("dashboard session limit reached")
	}
	d.sessions[sessionID] = session
	return sessionID, session, nil
}

func randomToken() (string, error) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", fmt.Errorf("generate random session token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

func (d *Dashboard) sessionCookie(r *http.Request, id string, expiresAt time.Time) *http.Cookie {
	return &http.Cookie{
		Name: dashboardSessionCookie, Value: id, Path: "/dashboard",
		Expires: expiresAt, MaxAge: int(time.Until(expiresAt).Seconds()),
		HttpOnly: true, Secure: requestIsSecure(r), SameSite: http.SameSiteStrictMode,
	}
}

func (d *Dashboard) expiredSessionCookie(r *http.Request) *http.Cookie {
	return &http.Cookie{
		Name: dashboardSessionCookie, Value: "", Path: "/dashboard", MaxAge: -1,
		HttpOnly: true, Secure: requestIsSecure(r), SameSite: http.SameSiteStrictMode,
	}
}

func requestIsSecure(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func (d *Dashboard) allowLogin(ip string) (bool, time.Duration) {
	now := time.Now()
	d.loginMu.Lock()
	defer d.loginMu.Unlock()
	for address, state := range d.loginByIP {
		if now.Sub(state.startedAt) >= dashboardLoginWindow {
			delete(d.loginByIP, address)
		}
	}
	state, exists := d.loginByIP[ip]
	if !exists {
		if len(d.loginByIP) >= 10000 {
			return false, dashboardLoginWindow
		}
		return true, 0
	}
	if state.failures < dashboardLoginLimit {
		return true, 0
	}
	return false, dashboardLoginWindow - now.Sub(state.startedAt)
}

func (d *Dashboard) recordLoginFailure(ip string) {
	now := time.Now()
	d.loginMu.Lock()
	state := d.loginByIP[ip]
	if state.startedAt.IsZero() || now.Sub(state.startedAt) >= dashboardLoginWindow {
		state = dashboardLoginWindowState{startedAt: now}
	}
	state.failures++
	d.loginByIP[ip] = state
	d.loginMu.Unlock()
}

func (d *Dashboard) clearLoginFailures(ip string) {
	d.loginMu.Lock()
	delete(d.loginByIP, ip)
	d.loginMu.Unlock()
}

func clientIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err == nil {
		return host
	}
	return remoteAddr
}

func dashboardSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; object-src 'none'")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}
