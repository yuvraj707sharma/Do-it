package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"duit.company/relay/internal/config"
	"duit.company/relay/internal/guard"
	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/session"
	"duit.company/relay/internal/store"
)

func setupTestMux(t *testing.T) (*http.ServeMux, *config.Config, *store.Store, *sentinel.Vault) {
	cfg := &config.Config{
		GatewaySharedSecret:  "test_gateway_secret_12345",
		PrimaryUserPhone:     "15550000000",
		AdminPhone:           "15550000000",
		AdminDashboardSecret: "test_admin_dashboard_secret_32bytes_12345678",
		PortRelay:            5122,
		GoogleClientID:       "test-google-id",
		GoogleClientSecret:   "test-google-secret",
		LinkedInClientID:     "test-linkedin-id",
		LinkedInClientSecret: "test-linkedin-secret",
		BaseURL:              "https://example.test",
	}

	userStore := store.NewInMemoryStore()
	userStore.SetPrimaryPhone(cfg.PrimaryUserPhone)
	_ = userStore.BootstrapAdminUser(context.Background(), cfg.AdminPhone)

	botSession := session.NewDefaultBotSession(nil, nil, userStore)
	botSession.SetBaseURL(cfg.BaseURL)
	botSession.SetAdminPhone(cfg.AdminPhone)

	key := make([]byte, 32)
	vault, err := sentinel.NewVault(key)
	if err != nil {
		t.Fatalf("failed to create vault: %v", err)
	}
	vault.SetStore(userStore)
	botSession.SetVault(vault)

	rateLimiter := guard.NewSlidingWindowLimiter(10, 1*time.Minute, false)

	mux := SetupMux(cfg, userStore, botSession, vault, rateLimiter)
	return mux, cfg, userStore, vault
}

func TestIngressHardening_BlocksCloudflareHeaders(t *testing.T) {
	mux, cfg, _, _ := setupTestMux(t)

	// 1. External request with CF-Connecting-IP must be blocked with 403 Forbidden
	req := httptest.NewRequest(http.MethodPost, "/internal/inbound", strings.NewReader(`{"content":"hi"}`))
	req.Header.Set("X-Gateway-Secret", cfg.GatewaySharedSecret)
	req.Header.Set("CF-Connecting-IP", "203.0.113.195")
	req.Header.Set("Content-Type", "application/json")

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for CF-Connecting-IP on /internal/inbound, got: %d", rec.Code)
	}

	// 2. External request with CF-Ray header must also be blocked
	reqRay := httptest.NewRequest(http.MethodPost, "/internal/send", strings.NewReader(`{"recipient":"15550000000","content":"test"}`))
	reqRay.Header.Set("X-Gateway-Secret", cfg.GatewaySharedSecret)
	reqRay.Header.Set("CF-Ray", "8e543bca9810-BOM")
	reqRay.Header.Set("Content-Type", "application/json")

	recRay := httptest.NewRecorder()
	mux.ServeHTTP(recRay, reqRay)

	if recRay.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for CF-Ray on /internal/send, got: %d", recRay.Code)
	}

	// 3. Localhost internal request without Cloudflare headers succeeds (200 OK)
	reqLocal := httptest.NewRequest(http.MethodPost, "/internal/inbound", strings.NewReader(`{"content":"hi"}`))
	reqLocal.Header.Set("X-Gateway-Secret", cfg.GatewaySharedSecret)
	reqLocal.Header.Set("Content-Type", "application/json")

	recLocal := httptest.NewRecorder()
	mux.ServeHTTP(recLocal, reqLocal)

	if recLocal.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for local /internal/inbound without CF headers, got: %d", recLocal.Code)
	}
}

func TestHealthEndpoints(t *testing.T) {
	mux, _, _, _ := setupTestMux(t)

	// GET /health
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from /health, got: %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"status":"ok"`) {
		t.Fatalf("unexpected /health response: %s", rec.Body.String())
	}

	// GET /healthz
	reqZ := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	recZ := httptest.NewRecorder()
	mux.ServeHTTP(recZ, reqZ)

	if recZ.Code != http.StatusOK {
		t.Fatalf("expected 200 from /healthz, got: %d", recZ.Code)
	}
}

func TestOAuthEndpoints_SecurityFixationDefenseAndTokenValidation(t *testing.T) {
	mux, _, userStore, _ := setupTestMux(t)
	ctx := context.Background()

	// 1. Account Fixation Defense: Raw ?user= parameter is strictly rejected with 400 Bad Request
	reqTampered := httptest.NewRequest(http.MethodGet, "/auth/google/start?user=15550000000", nil)
	recTampered := httptest.NewRecorder()
	mux.ServeHTTP(recTampered, reqTampered)
	if recTampered.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for raw ?user= parameter tampering, got: %d", recTampered.Code)
	}

	// 2. Missing token (?t=) is rejected with 400 Bad Request
	reqMissing := httptest.NewRequest(http.MethodGet, "/auth/google/start", nil)
	recMissing := httptest.NewRecorder()
	mux.ServeHTTP(recMissing, reqMissing)
	if recMissing.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for missing ?t=, got: %d", recMissing.Code)
	}

	// 3. Valid Link Token for Core Google: Generates 302 Redirect with include_granted_scopes=true
	linkToken, err := userStore.CreateOAuthLink(ctx, "15550000000", "google", "core")
	if err != nil {
		t.Fatalf("failed to create oauth link: %v", err)
	}

	reqGoogle := httptest.NewRequest(http.MethodGet, "/auth/google/start?t="+linkToken, nil)
	recGoogle := httptest.NewRecorder()
	mux.ServeHTTP(recGoogle, reqGoogle)

	if recGoogle.Code != http.StatusFound {
		t.Fatalf("expected 302 redirect from /auth/google/start, got: %d", recGoogle.Code)
	}
	loc := recGoogle.Header().Get("Location")
	if !strings.Contains(loc, "accounts.google.com/o/oauth2/v2/auth") {
		t.Fatalf("unexpected location: %s", loc)
	}
	if !strings.Contains(loc, "include_granted_scopes=true") {
		t.Fatalf("expected include_granted_scopes=true in Google auth URL: %s", loc)
	}
	if !strings.Contains(loc, "state=") {
		t.Fatalf("expected state parameter in redirect location: %s", loc)
	}
	if !strings.Contains(loc, "calendar") || !strings.Contains(loc, "drive") {
		t.Fatalf("expected core scopes in redirect location: %s", loc)
	}

	// 4. Repeated requests within 10m TTL succeed (preventing crawler prefetch / Open in Chrome from breaking the link)
	recGoogleReplay := httptest.NewRecorder()
	mux.ServeHTTP(recGoogleReplay, reqGoogle)
	if recGoogleReplay.Code != http.StatusFound {
		t.Fatalf("expected 302 redirect for re-clicked link within validity window, got: %d", recGoogleReplay.Code)
	}

	// 4b. Invalid / fake link token must fail with 400 Bad Request
	reqInvalid := httptest.NewRequest(http.MethodGet, "/auth/google/start?t=invalid_token_12345", nil)
	recInvalid := httptest.NewRecorder()
	mux.ServeHTTP(recInvalid, reqInvalid)
	if recInvalid.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for invalid link token, got: %d", recInvalid.Code)
	}

	// 5. Full Workspace Scope Tier includes Docs, Sheets, Slides, and Forms
	fullLinkToken, err := userStore.CreateOAuthLink(ctx, "15550000000", "google", "full")
	if err != nil {
		t.Fatalf("failed to create full workspace oauth link: %v", err)
	}
	reqFull := httptest.NewRequest(http.MethodGet, "/auth/google/start?t="+fullLinkToken, nil)
	recFull := httptest.NewRecorder()
	mux.ServeHTTP(recFull, reqFull)

	if recFull.Code != http.StatusFound {
		t.Fatalf("expected 302 redirect for full workspace, got: %d", recFull.Code)
	}
	fullLoc := recFull.Header().Get("Location")
	for _, expectedScope := range []string{"documents", "spreadsheets", "presentations", "forms.body", "forms.responses.readonly"} {
		if !strings.Contains(fullLoc, expectedScope) {
			t.Fatalf("expected scope %s in full workspace auth URL: %s", expectedScope, fullLoc)
		}
	}
	for _, removedScope := range []string{"contacts", "script.projects", "script.deployments"} {
		if strings.Contains(fullLoc, removedScope) || strings.Contains(loc, removedScope) {
			t.Fatalf("removed Google scope %s must not be requested: full=%s core=%s", removedScope, fullLoc, loc)
		}
	}

	// 6. LinkedIn Start: Token-based 302 Redirect
	liToken, err := userStore.CreateOAuthLink(ctx, "15550000000", "linkedin", "core")
	if err != nil {
		t.Fatalf("failed to create linkedin link token: %v", err)
	}
	reqLI := httptest.NewRequest(http.MethodGet, "/auth/linkedin/start?t="+liToken, nil)
	recLI := httptest.NewRecorder()
	mux.ServeHTTP(recLI, reqLI)

	if recLI.Code != http.StatusFound {
		t.Fatalf("expected 302 redirect from /auth/linkedin/start, got: %d", recLI.Code)
	}
	locLI := recLI.Header().Get("Location")
	if !strings.Contains(locLI, "linkedin.com/oauth/v2/authorization") {
		t.Fatalf("unexpected LinkedIn auth location: %s", locLI)
	}

	// 7. Google Callback with invalid state fails (400 Bad Request)
	reqBadCallback := httptest.NewRequest(http.MethodGet, "/auth/google/callback?code=mock_code&state=invalid_or_expired_state", nil)
	recBadCallback := httptest.NewRecorder()
	mux.ServeHTTP(recBadCallback, reqBadCallback)

	if recBadCallback.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request on invalid callback state, got: %d", recBadCallback.Code)
	}

	// 8. State Single-Use Consumption:
	rawState, err := userStore.CreateOAuthState(ctx, "15550000000", "google", "core")
	if err != nil {
		t.Fatalf("failed to create oauth state: %v", err)
	}
	user, _, err := userStore.ValidateAndConsumeOAuthState(ctx, rawState, "google")
	if err != nil || user != "15550000000" {
		t.Fatalf("failed to validate state: %v", err)
	}
	// Replay must fail
	_, _, err = userStore.ValidateAndConsumeOAuthState(ctx, rawState, "google")
	if err != store.ErrOAuthStateUsed {
		t.Fatalf("expected ErrOAuthStateUsed on replay, got: %v", err)
	}

	// 9. WhatsApp crawler / prefetch does NOT consume link token
	crawlerToken, err := userStore.CreateOAuthLink(ctx, "15550000000", "google", "core")
	if err != nil {
		t.Fatalf("failed to create crawler test token: %v", err)
	}
	reqCrawler := httptest.NewRequest(http.MethodGet, "/auth/google/start?t="+crawlerToken, nil)
	reqCrawler.Header.Set("User-Agent", "WhatsApp/2.24.12.78 A")
	recCrawler := httptest.NewRecorder()
	mux.ServeHTTP(recCrawler, reqCrawler)
	if recCrawler.Code != http.StatusOK || !strings.Contains(recCrawler.Body.String(), "Connect Google Workspace | DUIT") {
		t.Fatalf("expected crawler to get 200 OK preview, got: %d", recCrawler.Code)
	}

	// Now real human click must STILL succeed with 302 redirect
	reqHuman := httptest.NewRequest(http.MethodGet, "/auth/google/start?t="+crawlerToken, nil)
	reqHuman.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 10; SM-G975F) AppleWebKit/537.36")
	recHuman := httptest.NewRecorder()
	mux.ServeHTTP(recHuman, reqHuman)
	if recHuman.Code != http.StatusFound || !strings.Contains(recHuman.Header().Get("Location"), "accounts.google.com") {
		t.Fatalf("expected real user to get 302 redirect after crawler preview, got: %d", recHuman.Code)
	}
}

func TestWaitlistAPI_ValidAndDuplicate(t *testing.T) {
	mux, _, userStore, _ := setupTestMux(t)
	ctx := context.Background()

	// 1. Valid registration
	payload := `{"name":"Jane Doe","email":"jane@example.com","phone":"+919876543210","persona":"Solo Founder","use_case":"WhatsApp chief of staff","website_url_trap":""}`
	req := httptest.NewRequest(http.MethodPost, "/api/waitlist", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("CF-Connecting-IP", "198.51.100.1")

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got: %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"status":"success"`) {
		t.Fatalf("expected success status, got: %s", rec.Body.String())
	}

	// Verify status in store
	status, err := userStore.GetUserStatus(ctx, "919876543210")
	if err != nil || status != store.UserStatusWaitlist {
		t.Fatalf("expected UserStatusWaitlist, got %v (err: %v)", status, err)
	}

	// 2. Duplicate registration -> already_registered
	reqDup := httptest.NewRequest(http.MethodPost, "/api/waitlist", strings.NewReader(payload))
	reqDup.Header.Set("Content-Type", "application/json")
	reqDup.Header.Set("CF-Connecting-IP", "198.51.100.2")

	recDup := httptest.NewRecorder()
	mux.ServeHTTP(recDup, reqDup)

	if recDup.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on duplicate, got: %d", recDup.Code)
	}
	if !strings.Contains(recDup.Body.String(), `"status":"already_registered"`) {
		t.Fatalf("expected already_registered status, got: %s", recDup.Body.String())
	}

	// 3. User is approved -> ACTIVE
	_ = userStore.ApproveUser(ctx, "919876543210")
	status, _ = userStore.GetUserStatus(ctx, "919876543210")
	if status != store.UserStatusActive {
		t.Fatalf("expected UserStatusActive, got %v", status)
	}

	// 4. Duplicate submission for ACTIVE user must not downgrade to WAITLIST
	reqActive := httptest.NewRequest(http.MethodPost, "/api/waitlist", strings.NewReader(payload))
	reqActive.Header.Set("Content-Type", "application/json")
	reqActive.Header.Set("CF-Connecting-IP", "198.51.100.3")

	recActive := httptest.NewRecorder()
	mux.ServeHTTP(recActive, reqActive)

	if recActive.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got: %d", recActive.Code)
	}
	status, _ = userStore.GetUserStatus(ctx, "919876543210")
	if status != store.UserStatusActive {
		t.Fatalf("expected UserStatusActive preserved, got %v", status)
	}
}

func TestWaitlistAPI_Honeypot(t *testing.T) {
	mux, _, userStore, _ := setupTestMux(t)
	ctx := context.Background()

	// Honeypot trap filled
	payload := `{"name":"Bot Spammer","email":"bot@spam.com","phone":"+919999888877","persona":"Bot","website_url_trap":"http://malicious.com"}`
	req := httptest.NewRequest(http.MethodPost, "/api/waitlist", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("CF-Connecting-IP", "198.51.100.10")

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	// Silently returns 200
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for honeypot, got: %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"status":"success"`) {
		t.Fatalf("expected success response, got: %s", rec.Body.String())
	}

	// But user must NOT be created in store!
	users, _, _ := userStore.ListUsersForAdmin(ctx, store.GetISTDate())
	for _, u := range users {
		if u.Phone == "919999888877" {
			t.Fatalf("honeypot submission must NOT be written to store")
		}
	}
}

func TestWaitlistAPI_InvalidPhone(t *testing.T) {
	mux, _, _, _ := setupTestMux(t)

	// Missing country code (10 digits without +)
	payload := `{"name":"Tester","email":"test@example.com","phone":"9876543210","persona":"Tester"}`
	req := httptest.NewRequest(http.MethodPost, "/api/waitlist", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("CF-Connecting-IP", "198.51.100.20")

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request, got: %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "country code") {
		t.Fatalf("expected country code error message, got: %s", rec.Body.String())
	}
}

func TestWaitlistAPI_RateLimiting(t *testing.T) {
	mux, _, _, _ := setupTestMux(t)

	ip := "198.51.100.99"
	payload := `{"name":"Rate Test","email":"rate@example.com","phone":"+919876500001","persona":"Tester"}`

	// First 5 requests from this IP succeed
	for i := 1; i <= 5; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/waitlist", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("CF-Connecting-IP", ip)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d expected 200 OK, got: %d", i, rec.Code)
		}
	}

	// 6th request from same IP must be rate limited with HTTP 429
	req6 := httptest.NewRequest(http.MethodPost, "/api/waitlist", strings.NewReader(payload))
	req6.Header.Set("Content-Type", "application/json")
	req6.Header.Set("CF-Connecting-IP", ip)
	rec6 := httptest.NewRecorder()
	mux.ServeHTTP(rec6, req6)

	if rec6.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 Too Many Requests on 6th request, got: %d (%s)", rec6.Code, rec6.Body.String())
	}
	if !strings.Contains(rec6.Body.String(), "Too many requests") {
		t.Fatalf("unexpected rate limit body: %s", rec6.Body.String())
	}
}

func TestWaitlistAPI_CORS(t *testing.T) {
	t.Setenv("BASE_URL", "https://example.test")
	mux, _, _, _ := setupTestMux(t)

	// OPTIONS preflight with allowed origin
	req := httptest.NewRequest(http.MethodOptions, "/api/waitlist", nil)
	req.Header.Set("Origin", "https://example.test")

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on OPTIONS, got: %d", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "https://example.test" {
		t.Fatalf("expected Access-Control-Allow-Origin to match origin, got: %s", rec.Header().Get("Access-Control-Allow-Origin"))
	}
}

func TestRenderAuthSuccessPage_DuitThemeAndLogo(t *testing.T) {
	rec := httptest.NewRecorder()
	renderAuthSuccessPage(rec, AuthPageConfig{
		Title:       "Google Connected",
		ServiceName: "Google Workspace",
		Description: "Your Google Workspace account is now securely connected to DUIT.",
		BadgeText:   "Gmail · Calendar · Drive · Docs · Tasks",
		BotPhone:    "15550000001",
	})

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got: %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("expected text/html Content-Type, got: %s", rec.Header().Get("Content-Type"))
	}

	body := rec.Body.String()
	if !strings.Contains(body, "DUIT — Google Connected") {
		t.Fatalf("expected title tag with DUIT prefix, got: %s", body)
	}
	if !strings.Contains(body, "data:image/png;base64,") {
		t.Fatalf("expected embedded base64 DUIT logo, got: %s", body)
	}
	if !strings.Contains(body, "Google Workspace Connected") {
		t.Fatalf("expected Google Workspace Connected heading, got: %s", body)
	}
	if !strings.Contains(body, "Return to WhatsApp") || !strings.Contains(body, "https://wa.me/15550000001") {
		t.Fatalf("expected Return to WhatsApp button with deep link, got: %s", body)
	}
	if !strings.Contains(body, "Secured by DUIT Sentinel · 256-bit AES Vault") {
		t.Fatalf("expected security footer, got: %s", body)
	}
}

func TestExternalOAuth_StartAllowsRetriesAndInvalidTokenFails(t *testing.T) {
	userStore := store.NewInMemoryStore()
	cfg := &config.Config{
		BaseURL:            "https://example.test",
		GitHubClientID:     "gh-client",
		GitHubClientSecret: "gh-secret",
		GitHubOAuthScopes:  "public_repo read:user",
	}
	key := make([]byte, 32)
	vault, _ := sentinel.NewVault(key)
	vault.SetStore(userStore)

	mux := http.NewServeMux()
	registerAdditionalOAuthRoutes(mux, cfg, userStore, vault, nil, "15550000001")

	tok, err := userStore.CreateOAuthLink(context.Background(), "15550000000", "github", "core")
	if err != nil {
		t.Fatalf("CreateOAuthLink failed: %v", err)
	}

	// Repeated /start within TTL must succeed (not burn link before browser completes OAuth)
	for attempt := 1; attempt <= 2; attempt++ {
		req := httptest.NewRequest(http.MethodGet, "/auth/github/start?t="+tok, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("attempt %d: expected 302 Found from /auth/github/start, got %d (%s)", attempt, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Header().Get("Location"), "github.com/login/oauth/authorize") {
			t.Fatalf("unexpected location header: %s", rec.Header().Get("Location"))
		}
	}
}

func TestGoogleReviewerOAuthRouteAndCalendarEventsScope(t *testing.T) {
	mux, cfg, _, _ := setupTestMux(t)

	// Unauthorized without valid key
	reqUnauth := httptest.NewRequest(http.MethodGet, "/auth/google/reviewer", nil)
	recUnauth := httptest.NewRecorder()
	mux.ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without key, got %d", recUnauth.Code)
	}

	// Authorized with AdminDashboardSecret issues valid /auth/google/start?t=... redirect
	reqAuth := httptest.NewRequest(http.MethodGet, "/auth/google/reviewer?key="+cfg.AdminDashboardSecret, nil)
	recAuth := httptest.NewRecorder()
	mux.ServeHTTP(recAuth, reqAuth)
	if recAuth.Code != http.StatusFound {
		t.Fatalf("expected 302 redirect, got %d (%s)", recAuth.Code, recAuth.Body.String())
	}
	loc1 := recAuth.Header().Get("Location")
	if !strings.HasPrefix(loc1, "/auth/google/start?t=") {
		t.Fatalf("expected redirect to /auth/google/start?t=..., got %q", loc1)
	}

	// Follow redirect to verify calendar.events scope is requested
	reqStart := httptest.NewRequest(http.MethodGet, loc1, nil)
	recStart := httptest.NewRecorder()
	mux.ServeHTTP(recStart, reqStart)
	if recStart.Code != http.StatusFound {
		t.Fatalf("expected 302 from /auth/google/start, got %d", recStart.Code)
	}
	loc2 := recStart.Header().Get("Location")
	if !strings.Contains(loc2, "calendar.events") {
		t.Fatalf("expected least-privilege calendar.events scope in %q", loc2)
	}
}

func TestLinearAndJiraOAuthStartRoutes(t *testing.T) {
	userStore := store.NewInMemoryStore()
	cfg := &config.Config{
		BaseURL:            "https://example.test",
		LinearClientID:     "lin-cid",
		LinearClientSecret: "lin-csec",
		JiraClientID:       "jira-cid",
		JiraClientSecret:   "jira-csec",
	}
	key := make([]byte, 32)
	vault, _ := sentinel.NewVault(key)
	vault.SetStore(userStore)

	mux := http.NewServeMux()
	registerAdditionalOAuthRoutes(mux, cfg, userStore, vault, nil, "15550000001")

	linTok, err := userStore.CreateOAuthLink(context.Background(), "15550000000", "linear", "core")
	if err != nil {
		t.Fatalf("CreateOAuthLink linear failed: %v", err)
	}
	reqLin := httptest.NewRequest(http.MethodGet, "/auth/linear/start?t="+linTok, nil)
	recLin := httptest.NewRecorder()
	mux.ServeHTTP(recLin, reqLin)
	if recLin.Code != http.StatusFound || !strings.Contains(recLin.Header().Get("Location"), "linear.app/oauth/authorize") || !strings.Contains(recLin.Header().Get("Location"), "code_challenge=") {
		t.Fatalf("unexpected linear start response: code=%d loc=%q", recLin.Code, recLin.Header().Get("Location"))
	}

	jiraTok, err := userStore.CreateOAuthLink(context.Background(), "15550000000", "jira", "core")
	if err != nil {
		t.Fatalf("CreateOAuthLink jira failed: %v", err)
	}
	reqJira := httptest.NewRequest(http.MethodGet, "/auth/jira/start?t="+jiraTok, nil)
	recJira := httptest.NewRecorder()
	mux.ServeHTTP(recJira, reqJira)
	if recJira.Code != http.StatusFound || !strings.Contains(recJira.Header().Get("Location"), "auth.atlassian.com/authorize") || !strings.Contains(recJira.Header().Get("Location"), "audience=api.atlassian.com") {
		t.Fatalf("unexpected jira start response: code=%d loc=%q", recJira.Code, recJira.Header().Get("Location"))
	}
}
