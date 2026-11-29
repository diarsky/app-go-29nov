package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/diarsky/app-go-29nov/internal/whatsapp"
)

func TestDashboardLoginProtectsRoutesAndSignsOut(t *testing.T) {
	dashboard := NewDashboard("secret", whatsapp.NewManager(nil, nil, nil, nil), nil)

	login := httptest.NewRequest(http.MethodPost, "/dashboard/session", bytes.NewBufferString(`{"api_key":"secret"}`))
	login.RemoteAddr = "192.0.2.1:1234"
	login.Header.Set("X-Forwarded-Proto", "https")
	loginResponse := httptest.NewRecorder()
	dashboard.ServeHTTP(loginResponse, login)
	if loginResponse.Code != http.StatusOK {
		t.Fatalf("login status = %d, want %d", loginResponse.Code, http.StatusOK)
	}

	var loginBody struct {
		CSRFToken string `json:"csrf_token"`
	}
	if err := json.Unmarshal(loginResponse.Body.Bytes(), &loginBody); err != nil {
		t.Fatal(err)
	}
	if loginBody.CSRFToken == "" {
		t.Fatal("login response did not contain a CSRF token")
	}
	cookies := loginResponse.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("login returned %d cookies, want 1", len(cookies))
	}
	cookie := cookies[0]
	if cookie.Name != dashboardSessionCookie || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/dashboard" {
		t.Fatalf("unexpected session cookie attributes: %#v", cookie)
	}

	apiRequest := httptest.NewRequest(http.MethodGet, "/dashboard/api/health", nil)
	apiRequest.AddCookie(cookie)
	apiResponse := httptest.NewRecorder()
	dashboard.ServeHTTP(apiResponse, apiRequest)
	if apiResponse.Code != http.StatusOK {
		t.Fatalf("authenticated health status = %d, want %d", apiResponse.Code, http.StatusOK)
	}

	actionRequest := httptest.NewRequest(http.MethodPost, "/dashboard/api/auth/logout", nil)
	actionRequest.AddCookie(cookie)
	actionResponse := httptest.NewRecorder()
	dashboard.ServeHTTP(actionResponse, actionRequest)
	if actionResponse.Code != http.StatusForbidden {
		t.Fatalf("logout without CSRF token status = %d, want %d", actionResponse.Code, http.StatusForbidden)
	}

	signOut := httptest.NewRequest(http.MethodPost, "/dashboard/session/logout", nil)
	signOut.AddCookie(cookie)
	signOut.Header.Set("X-CSRF-Token", loginBody.CSRFToken)
	signOutResponse := httptest.NewRecorder()
	dashboard.ServeHTTP(signOutResponse, signOut)
	if signOutResponse.Code != http.StatusOK {
		t.Fatalf("sign-out status = %d, want %d", signOutResponse.Code, http.StatusOK)
	}

	apiRequest = httptest.NewRequest(http.MethodGet, "/dashboard/api/health", nil)
	apiRequest.AddCookie(cookie)
	apiResponse = httptest.NewRecorder()
	dashboard.ServeHTTP(apiResponse, apiRequest)
	if apiResponse.Code != http.StatusUnauthorized {
		t.Fatalf("health after sign-out status = %d, want %d", apiResponse.Code, http.StatusUnauthorized)
	}
}

func TestDashboardRejectsInvalidLoginAndRateLimits(t *testing.T) {
	dashboard := NewDashboard("secret", whatsapp.NewManager(nil, nil, nil, nil), nil)
	for attempt := 1; attempt <= dashboardLoginLimit; attempt++ {
		request := httptest.NewRequest(http.MethodPost, "/dashboard/session", bytes.NewBufferString(`{"api_key":"wrong"}`))
		request.RemoteAddr = "192.0.2.2:1234"
		response := httptest.NewRecorder()
		dashboard.ServeHTTP(response, request)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("invalid login attempt %d status = %d, want %d", attempt, response.Code, http.StatusUnauthorized)
		}
	}

	request := httptest.NewRequest(http.MethodPost, "/dashboard/session", bytes.NewBufferString(`{"api_key":"secret"}`))
	request.RemoteAddr = "192.0.2.2:5678"
	response := httptest.NewRecorder()
	dashboard.ServeHTTP(response, request)
	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("login after rate limit status = %d, want %d", response.Code, http.StatusTooManyRequests)
	}
	if response.Header().Get("Retry-After") == "" {
		t.Fatal("rate limited response did not include Retry-After")
	}
}

func TestDashboardExpiresSessionsAndServesProtectedAssetsHeaders(t *testing.T) {
	dashboard := NewDashboard("secret", whatsapp.NewManager(nil, nil, nil, nil), nil)

	indexRequest := httptest.NewRequest(http.MethodGet, "/dashboard/", nil)
	indexResponse := httptest.NewRecorder()
	dashboard.ServeHTTP(indexResponse, indexRequest)
	if indexResponse.Code != http.StatusOK {
		t.Fatalf("dashboard index status = %d, want %d", indexResponse.Code, http.StatusOK)
	}
	if indexResponse.Header().Get("Content-Security-Policy") == "" || indexResponse.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("dashboard response missing security headers: %#v", indexResponse.Header())
	}

	assetRequest := httptest.NewRequest(http.MethodGet, "/dashboard/assets/dashboard.js", nil)
	assetResponse := httptest.NewRecorder()
	dashboard.ServeHTTP(assetResponse, assetRequest)
	if assetResponse.Code != http.StatusOK || assetResponse.Body.Len() == 0 {
		t.Fatalf("dashboard asset response status=%d body length=%d", assetResponse.Code, assetResponse.Body.Len())
	}

	sessionID, session, err := dashboard.createSession()
	if err != nil {
		t.Fatal(err)
	}
	session.expiresAt = time.Now().Add(-time.Second)
	dashboard.sessions[sessionID] = session
	request := httptest.NewRequest(http.MethodGet, "/dashboard/session", nil)
	request.AddCookie(&http.Cookie{Name: dashboardSessionCookie, Value: sessionID})
	response := httptest.NewRecorder()
	dashboard.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("expired session status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
}
