package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"duit.company/relay/internal/config"
	"duit.company/relay/internal/session"
	"duit.company/relay/internal/store"
)

func setupTestAdmin(t *testing.T) (*AdminHandler, *config.Config, *store.Store, *session.DefaultBotSession) {
	cfg := &config.Config{
		AdminPhone:           "15550000000",
		PrimaryUserPhone:     "15550000000",
		AdminDashboardSecret: "super_secret_dashboard_key_32chars_long",
		BaseURL:              "https://example.test",
	}

	userStore := store.NewInMemoryStore()
	userStore.SetPrimaryPhone(cfg.AdminPhone)
	_ = userStore.BootstrapAdminUser(context.Background(), cfg.AdminPhone)

	botSession := session.NewDefaultBotSession(nil, nil, userStore)
	botSession.SetAdminPhone(cfg.AdminPhone)

	handler := NewAdminHandler(cfg, userStore, botSession)
	return handler, cfg, userStore, botSession
}

func TestAdminDashboard_LoginFlow(t *testing.T) {
	handler, cfg, _, _ := setupTestAdmin(t)

	// 1. Unauthenticated GET /admin -> returns login page
	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for login page, got: %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Admin Authentication") {
		t.Fatalf("expected login page content, got: %s", rec.Body.String())
	}

	// 2. Login with invalid secret -> redirects to /admin?error=invalid_secret
	formBad := url.Values{"secret": {"wrong_secret"}}
	reqBad := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(formBad.Encode()))
	reqBad.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqBad.Header.Set("Origin", "https://example.test")
	recBad := httptest.NewRecorder()
	handler.ServeHTTP(recBad, reqBad)

	if recBad.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect on bad login, got: %d", recBad.Code)
	}
	if !strings.Contains(recBad.Header().Get("Location"), "error=invalid_secret") {
		t.Fatalf("expected redirect to error=invalid_secret, got: %s", recBad.Header().Get("Location"))
	}

	// 3. Login with valid secret -> sets session cookie and redirects to /admin
	formGood := url.Values{"secret": {cfg.AdminDashboardSecret}}
	reqGood := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(formGood.Encode()))
	reqGood.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqGood.Header.Set("Origin", "https://example.test")
	recGood := httptest.NewRecorder()
	handler.ServeHTTP(recGood, reqGood)

	if recGood.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect on valid login, got: %d", recGood.Code)
	}
	cookie := recGood.Result().Cookies()
	var sessionCookie *http.Cookie
	for _, c := range cookie {
		if c.Name == SessionCookieName {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" {
		t.Fatalf("expected SessionCookie to be set")
	}

	// 4. Authenticated GET /admin with session cookie -> returns dashboard HTML
	reqDash := httptest.NewRequest(http.MethodGet, "/admin", nil)
	reqDash.AddCookie(sessionCookie)
	recDash := httptest.NewRecorder()
	handler.ServeHTTP(recDash, reqDash)

	if recDash.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for dashboard, got: %d", recDash.Code)
	}
	if !strings.Contains(recDash.Body.String(), "DUIT Admin") || !strings.Contains(recDash.Body.String(), "Live Beta Node") {
		t.Fatalf("expected dashboard HTML content, got: %s", recDash.Body.String())
	}

	// 5. Logout POST /admin/logout -> clears session cookie
	reqLogout := httptest.NewRequest(http.MethodPost, "/admin/logout", nil)
	reqLogout.Header.Set("Origin", "https://example.test")
	reqLogout.AddCookie(sessionCookie)
	recLogout := httptest.NewRecorder()
	handler.ServeHTTP(recLogout, reqLogout)

	if recLogout.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect on logout, got: %d", recLogout.Code)
	}
}

func TestAdminAPI_GatingAndActions(t *testing.T) {
	handler, cfg, userStore, _ := setupTestAdmin(t)
	ctx := context.Background()

	testUserPhone := "919876500111"
	_, _, _ = userStore.UpsertWaitlistUser(ctx, testUserPhone, "Test Lead", "lead@test.com", "Testing", "web_form")

	// 1. Unauthenticated API call -> 401 Unauthorized
	reqUnauth := httptest.NewRequest(http.MethodGet, "/admin/api/users", nil)
	recUnauth := httptest.NewRecorder()
	handler.ServeHTTP(recUnauth, reqUnauth)

	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized for unauthenticated API, got: %d", recUnauth.Code)
	}

	// 2. Authenticated API call via Bearer token -> 200 OK
	reqAuth := httptest.NewRequest(http.MethodGet, "/admin/api/users", nil)
	reqAuth.Header.Set("Authorization", "Bearer "+cfg.AdminDashboardSecret)
	recAuth := httptest.NewRecorder()
	handler.ServeHTTP(recAuth, reqAuth)

	if recAuth.Code != http.StatusOK {
		t.Fatalf("expected 200 OK with Bearer token, got: %d", recAuth.Code)
	}
	if !strings.Contains(recAuth.Body.String(), testUserPhone) {
		t.Fatalf("expected user %s in JSON response, got: %s", testUserPhone, recAuth.Body.String())
	}

	// 3. Approve user via API with name
	reqApprove := httptest.NewRequest(http.MethodPost, "/admin/api/approve", strings.NewReader(`{"phone":"+919876500111","name":"Alice Smith"}`))
	reqApprove.Header.Set("Authorization", "Bearer "+cfg.AdminDashboardSecret)
	reqApprove.Header.Set("Content-Type", "application/json")
	recApprove := httptest.NewRecorder()
	handler.ServeHTTP(recApprove, reqApprove)

	if recApprove.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on approve API, got: %d (%s)", recApprove.Code, recApprove.Body.String())
	}
	status, _ := userStore.GetUserStatus(ctx, testUserPhone)
	if status != store.UserStatusActive {
		t.Fatalf("expected UserStatusActive, got %v", status)
	}
	userRec, _ := userStore.GetUserRecord(ctx, testUserPhone)
	if userRec == nil || userRec.Name != "Alice Smith" {
		t.Fatalf("expected user name Alice Smith, got: %+v", userRec)
	}

	// 3.1 Rename user via API
	reqRename := httptest.NewRequest(http.MethodPost, "/admin/api/user/rename", strings.NewReader(`{"phone":"+919876500111","name":"Alice Wonder"}`))
	reqRename.Header.Set("Authorization", "Bearer "+cfg.AdminDashboardSecret)
	reqRename.Header.Set("Content-Type", "application/json")
	recRename := httptest.NewRecorder()
	handler.ServeHTTP(recRename, reqRename)

	if recRename.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on rename API, got: %d (%s)", recRename.Code, recRename.Body.String())
	}
	userRec, _ = userStore.GetUserRecord(ctx, testUserPhone)
	if userRec == nil || userRec.Name != "Alice Wonder" {
		t.Fatalf("expected user name Alice Wonder, got: %+v", userRec)
	}

	// 4. Reset budget via API
	reqReset := httptest.NewRequest(http.MethodPost, "/admin/api/reset-budget", strings.NewReader(`{"phone":"+919876500111"}`))
	reqReset.Header.Set("Authorization", "Bearer "+cfg.AdminDashboardSecret)
	reqReset.Header.Set("Content-Type", "application/json")
	recReset := httptest.NewRecorder()
	handler.ServeHTTP(recReset, reqReset)

	if recReset.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on reset budget API, got: %d", recReset.Code)
	}

	// 4.1 Get user turns via API
	_ = userStore.SaveConversationTurn(ctx, testUserPhone, "user", "Hello DUIT")
	_ = userStore.SaveConversationTurn(ctx, testUserPhone, "assistant", "Hey Alice! How can I help today?")
	reqTurns := httptest.NewRequest(http.MethodGet, "/admin/api/user/turns?phone="+testUserPhone, nil)
	reqTurns.Header.Set("Authorization", "Bearer "+cfg.AdminDashboardSecret)
	recTurns := httptest.NewRecorder()
	handler.ServeHTTP(recTurns, reqTurns)
	if recTurns.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on user turns API, got: %d (%s)", recTurns.Code, recTurns.Body.String())
	}
	if !strings.Contains(recTurns.Body.String(), "Hello DUIT") || !strings.Contains(recTurns.Body.String(), "Hey Alice") {
		t.Fatalf("expected conversation turns in response, got: %s", recTurns.Body.String())
	}

	// 4.2 Set user preference via API
	reqPref := httptest.NewRequest(http.MethodPost, "/admin/api/user/preference", strings.NewReader(`{"phone":"+919876500111","key":"email_push_alerts","value":false}`))
	reqPref.Header.Set("Authorization", "Bearer "+cfg.AdminDashboardSecret)
	reqPref.Header.Set("Content-Type", "application/json")
	recPref := httptest.NewRecorder()
	handler.ServeHTTP(recPref, reqPref)
	if recPref.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on user preference API, got: %d (%s)", recPref.Code, recPref.Body.String())
	}
	if prefVal, err := userStore.GetPreferenceBool(ctx, testUserPhone, store.PrefEmailPushAlerts, true); err != nil || prefVal {
		t.Fatalf("expected email_push_alerts=false after API update, got %v err=%v", prefVal, err)
	}

	// 5. Revoke user via API
	reqRevoke := httptest.NewRequest(http.MethodPost, "/admin/api/revoke", strings.NewReader(`{"phone":"+919876500111"}`))
	reqRevoke.Header.Set("Authorization", "Bearer "+cfg.AdminDashboardSecret)
	reqRevoke.Header.Set("Content-Type", "application/json")
	recRevoke := httptest.NewRecorder()
	handler.ServeHTTP(recRevoke, reqRevoke)

	if recRevoke.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on revoke API, got: %d", recRevoke.Code)
	}
	status, _ = userStore.GetUserStatus(ctx, testUserPhone)
	if status != store.UserStatusBlocked {
		t.Fatalf("expected UserStatusBlocked, got %v", status)
	}
}
