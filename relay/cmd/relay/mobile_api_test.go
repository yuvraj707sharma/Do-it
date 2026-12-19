package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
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

func setupMobileTestMux(t *testing.T) (*http.ServeMux, *config.Config, *session.DefaultBotSession) {
	t.Helper()
	cfg := &config.Config{
		AdminDashboardSecret: "admin-mobile-secret-123",
		GatewaySharedSecret:  "gw-mobile-secret-456",
		SessionEncryptionKey: "0123456789abcdef0123456789abcdef",
		BaseURL:              "https://example.test",
		AdminPhone:           "15550000000",
		PrimaryUserPhone:     "15550000000",
		GoogleClientID:       "test-google-client",
		GoogleClientSecret:   "test-google-secret",
	}
	userStore := store.NewInMemoryStore()
	userStore.SetPrimaryPhone("15550000000")
	_ = userStore.BootstrapAdminUser(t.Context(), "15550000000")

	key := make([]byte, 32)
	vault, err := sentinel.NewVault(key)
	if err != nil {
		t.Fatalf("vault init failed: %v", err)
	}
	vault.SetStore(userStore)

	metaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"output":[{"type":"message","content":[{"type":"output_text","text":"Hello from DUIT mobile! ||| Ready to help. [REACT:👋]"}]}]}`))
	}))
	t.Cleanup(metaSrv.Close)

	metaClient := session.NewMetaChatClient("mock-key", metaSrv.URL)
	bot := session.NewDefaultBotSession(nil, nil, userStore)
	bot.SetMetaClient(metaClient)
	bot.SetBaseURL(cfg.BaseURL)
	bot.SetAdminPhone("15550000000")
	bot.SetVault(vault)

	rl := guard.NewSlidingWindowLimiter(guard.DefaultRateLimit, guard.DefaultWindow, false)
	t.Cleanup(func() { rl.Close() })

	return SetupMux(cfg, userStore, bot, vault, rl), cfg, bot
}

func TestMobileAPI_AuthChatConfirmConnectState(t *testing.T) {
	mux, _, bot := setupMobileTestMux(t)

	// 1. Protected routes reject unauthenticated calls fail-closed
	reqUnauth := httptest.NewRequest(http.MethodGet, "/api/mobile/state", nil)
	recUnauth := httptest.NewRecorder()
	mux.ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without bearer token, got %d", recUnauth.Code)
	}

	// 2. Wrong secret rejected
	badBody, _ := json.Marshal(map[string]string{"secret": "wrong-key"})
	reqBad := httptest.NewRequest(http.MethodPost, "/api/mobile/auth/login", bytes.NewReader(badBody))
	recBad := httptest.NewRecorder()
	mux.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong secret, got %d", recBad.Code)
	}

	// 3. Valid login returns signed Bearer token
	loginBody, _ := json.Marshal(map[string]string{"secret": "admin-mobile-secret-123", "phone": "+1 555-000-0000"})
	reqLogin := httptest.NewRequest(http.MethodPost, "/api/mobile/auth/login", bytes.NewReader(loginBody))
	recLogin := httptest.NewRecorder()
	mux.ServeHTTP(recLogin, reqLogin)
	if recLogin.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid login, got %d: %s", recLogin.Code, recLogin.Body.String())
	}
	var loginResp struct {
		Token  string `json:"token"`
		UserID string `json:"user_id"`
	}
	if err := json.Unmarshal(recLogin.Body.Bytes(), &loginResp); err != nil || loginResp.Token == "" || loginResp.UserID != "15550000000" {
		t.Fatalf("unexpected login response: err=%v body=%s", err, recLogin.Body.String())
	}

	// 4. Connect Google generates single-use /auth/google/start?t=... URL
	connBody, _ := json.Marshal(map[string]string{"provider": "google"})
	reqConn := httptest.NewRequest(http.MethodPost, "/api/mobile/connect", bytes.NewReader(connBody))
	reqConn.Header.Set("Authorization", "Bearer "+loginResp.Token)
	recConn := httptest.NewRecorder()
	mux.ServeHTTP(recConn, reqConn)
	if recConn.Code != http.StatusOK || !strings.Contains(recConn.Body.String(), "/auth/google/start?t=") {
		t.Fatalf("unexpected /api/mobile/connect output (%d): %s", recConn.Code, recConn.Body.String())
	}

	// 5. Chat creates pending Sentinel card and /state exposes it cleanly; /confirm cancels it cleanly
	_, _, err := bot.GetConfirmationManager().CreatePendingWithTaint("15550000000", "workspace_docs", map[string]interface{}{
		"action": "create",
		"title":  "Mobile Roadmap",
	}, false)
	if err != nil {
		t.Fatalf("CreatePending failed: %v", err)
	}

	reqState := httptest.NewRequest(http.MethodGet, "/api/mobile/state", nil)
	reqState.Header.Set("Authorization", "Bearer "+loginResp.Token)
	recState := httptest.NewRecorder()
	mux.ServeHTTP(recState, reqState)
	if recState.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/mobile/state, got %d: %s", recState.Code, recState.Body.String())
	}
	var stateResp struct {
		PendingActions []mobilePendingCard   `json:"pending_actions"`
		Connections    []mobileConnectionDTO `json:"connections"`
	}
	if err := json.Unmarshal(recState.Body.Bytes(), &stateResp); err != nil {
		t.Fatalf("state parse failed: %v", err)
	}
	if len(stateResp.PendingActions) != 1 || stateResp.PendingActions[0].ShortCode == "" {
		t.Fatalf("expected 1 pending card in /api/mobile/state, got %+v", stateResp.PendingActions)
	}

	cancelBody, _ := json.Marshal(map[string]string{
		"short_code": stateResp.PendingActions[0].ShortCode,
		"decision":   "cancel",
	})
	reqCancel := httptest.NewRequest(http.MethodPost, "/api/mobile/confirm", bytes.NewReader(cancelBody))
	reqCancel.Header.Set("Authorization", "Bearer "+loginResp.Token)
	recCancel := httptest.NewRecorder()
	mux.ServeHTTP(recCancel, reqCancel)
	if recCancel.Code != http.StatusOK || !strings.Contains(recCancel.Body.String(), "cancelled") {
		t.Fatalf("expected cancel reply (%d): %s", recCancel.Code, recCancel.Body.String())
	}

	// 6. Chat turn executes smoothly
	chatBody, _ := json.Marshal(map[string]string{"message": "help"})
	reqChat := httptest.NewRequest(http.MethodPost, "/api/mobile/chat", bytes.NewReader(chatBody))
	reqChat.Header.Set("Authorization", "Bearer "+loginResp.Token)
	recChat := httptest.NewRecorder()
	mux.ServeHTTP(recChat, reqChat)
	if recChat.Code != http.StatusOK || !strings.Contains(recChat.Body.String(), `"handled":true`) {
		t.Fatalf("unexpected /api/mobile/chat output (%d): %s", recChat.Code, recChat.Body.String())
	}
}

func TestMobileToken_RejectsExpiredAndTampered(t *testing.T) {
	cfg := &config.Config{SessionEncryptionKey: "secret-key-xyz"}
	tok, err := signMobileToken(cfg, mobileSessionClaims{UserID: "15550000000", Exp: time.Now().Add(-time.Minute).Unix()})
	if err != nil {
		t.Fatalf("signMobileToken failed: %v", err)
	}
	if _, err := verifyMobileToken(cfg, tok, time.Now()); err == nil {
		t.Fatalf("expected expired token to be rejected")
	}
	if _, err := verifyMobileToken(cfg, tok+"tamper", time.Now()); err == nil {
		t.Fatalf("expected tampered token to be rejected")
	}
}

func TestMobileAPI_WhatsAppAppCodePairing(t *testing.T) {
	mux, _, bot := setupMobileTestMux(t)

	// Active user asks /app-code in WhatsApp -> gets single-use XXXX-XXXX code
	reply, handled := bot.ProcessInboundMessage(t.Context(), "15550000000", "/app-code")
	if !handled || !strings.Contains(reply, "DUIT Android") {
		t.Fatalf("expected /app-code pairing reply, got handled=%v reply=%q", handled, reply)
	}
	// Extract code between *...* after "login code:"
	lines := strings.Split(reply, "\n")
	var pairCode string
	for _, ln := range lines {
		trim := strings.Trim(strings.TrimSpace(ln), "*")
		if len(trim) == 9 && trim[4] == '-' {
			pairCode = trim
			break
		}
	}
	if pairCode == "" {
		t.Fatalf("could not extract 8-char XXXX-XXXX code from reply: %q", reply)
	}

	// App signs in with that pairing code inside the existing "secret" field
	loginBody, _ := json.Marshal(map[string]string{"secret": pairCode, "phone": "15550000000"})
	req := httptest.NewRequest(http.MethodPost, "/api/mobile/auth/login", bytes.NewReader(loginBody))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"user_id":"15550000000"`) {
		t.Fatalf("expected pairing login 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Reusing the same pairing code must fail closed (single-use)
	reqReuse := httptest.NewRequest(http.MethodPost, "/api/mobile/auth/login", bytes.NewReader(loginBody))
	recReuse := httptest.NewRecorder()
	mux.ServeHTTP(recReuse, reqReuse)
	if recReuse.Code != http.StatusUnauthorized {
		t.Fatalf("expected reused pairing code to be rejected (401), got %d", recReuse.Code)
	}
}

func TestMobileAPI_ChatStreamSSE(t *testing.T) {
	mux, cfg, _ := setupMobileTestMux(t)
	tok, err := signMobileToken(cfg, mobileSessionClaims{
		UserID: "15550000000",
		Exp:    time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatalf("signMobileToken failed: %v", err)
	}

	body, _ := json.Marshal(map[string]string{"message": "help"})
	req := httptest.NewRequest(http.MethodPost, "/api/mobile/chat/stream", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/mobile/chat/stream, got %d: %s", rec.Code, rec.Body.String())
	}
	ct := rec.Header().Get("Content-Type")
	if !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}
	raw := rec.Body.String()
	if !strings.Contains(raw, "event: status") || !strings.Contains(raw, "event: done") || !strings.Contains(raw, `"handled":true`) {
		t.Fatalf("expected SSE status + done frames, got: %s", raw)
	}
}

func TestMobileAPI_WebAgentStep_HazardPause(t *testing.T) {
	mux, cfg, _ := setupMobileTestMux(t)
	tok, err := signMobileToken(cfg, mobileSessionClaims{
		UserID: "15550000000",
		Exp:    time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatalf("signMobileToken failed: %v", err)
	}

	body := `{"goal":"Check PNR status","step":0,"url":"https://example.com","hazards":["captcha"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/mobile/web/step", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/mobile/web/step, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"action":"pause_hitl"`) {
		t.Fatalf("expected pause_hitl on captcha hazard, got: %s", rec.Body.String())
	}
}

func TestMobileAPI_DocumentAttachmentAndCatalogMetadata(t *testing.T) {
	mux, cfg, _ := setupMobileTestMux(t)
	tok, err := signMobileToken(cfg, mobileSessionClaims{
		UserID: "15550000000",
		Exp:    time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatalf("signMobileToken failed: %v", err)
	}

	// Verify /api/mobile/state returns category + accent_hex + description metadata for connectors
	reqState := httptest.NewRequest(http.MethodGet, "/api/mobile/state", nil)
	reqState.Header.Set("Authorization", "Bearer "+tok)
	recState := httptest.NewRecorder()
	mux.ServeHTTP(recState, reqState)
	if recState.Code != http.StatusOK || !strings.Contains(recState.Body.String(), `"category":"Workspace"`) {
		t.Fatalf("expected connector category metadata, got %d: %s", recState.Code, recState.Body.String())
	}

	// Verify /api/mobile/chat extracts attached TXT document seamlessly
	docB64 := base64.StdEncoding.EncodeToString([]byte("Invoice #404 Total: INR 1500 due Friday."))
	chatBody, _ := json.Marshal(map[string]interface{}{
		"message": "Summarize this file",
		"documents": []map[string]string{
			{"name": "invoice.txt", "data_b64": docB64},
		},
	})
	reqChat := httptest.NewRequest(http.MethodPost, "/api/mobile/chat", bytes.NewReader(chatBody))
	reqChat.Header.Set("Authorization", "Bearer "+tok)
	recChat := httptest.NewRecorder()
	mux.ServeHTTP(recChat, reqChat)
	if recChat.Code != http.StatusOK || !strings.Contains(recChat.Body.String(), `"handled":true`) {
		t.Fatalf("expected 200 handled=true for document chat, got %d: %s", recChat.Code, recChat.Body.String())
	}
}

type mobileMockTransport func(*http.Request) (*http.Response, error)

func (fn mobileMockTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func TestMobileAPI_ConnectSecretAndDisconnect(t *testing.T) {
	mux, cfg, bot := setupMobileTestMux(t)
	if tm := bot.GetToolManager(); tm != nil {
		tm.SetHTTPClient(&http.Client{
			Transport: mobileMockTransport(func(req *http.Request) (*http.Response, error) {
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"claude-haiku-4-5-20251001"}]}`)),
				}
				resp.Header.Set("Content-Type", "application/json")
				return resp, nil
			}),
		})
	}
	tok, err := signMobileToken(cfg, mobileSessionClaims{
		UserID: "15550000000",
		Exp:    time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatalf("signMobileToken failed: %v", err)
	}

	// Verify state lists Claude, Codex, Antigravity, and GitHub as enabled integrations
	reqState := httptest.NewRequest(http.MethodGet, "/api/mobile/state", nil)
	reqState.Header.Set("Authorization", "Bearer "+tok)
	recState := httptest.NewRecorder()
	mux.ServeHTTP(recState, reqState)
	stateBody := recState.Body.String()
	for _, want := range []string{`"provider":"claude"`, `"provider":"codex"`, `"provider":"antigravity"`, `"provider":"github"`} {
		if !strings.Contains(stateBody, want) {
			t.Fatalf("expected %s in /api/mobile/state, got: %s", want, stateBody)
		}
	}

	// Save Claude secret with economy tier (botSession.GetToolManager() is nil in test harness)
	saveBody := `{"provider":"claude","secret":"sk-ant-demo-123","tier":"economy"}`
	reqSave := httptest.NewRequest(http.MethodPost, "/api/mobile/connect/secret", strings.NewReader(saveBody))
	reqSave.Header.Set("Authorization", "Bearer "+tok)
	recSave := httptest.NewRecorder()
	mux.ServeHTTP(recSave, reqSave)
	if recSave.Code != http.StatusOK || !strings.Contains(recSave.Body.String(), `"connected":true`) {
		t.Fatalf("expected 200 connected=true on /api/mobile/connect/secret, got %d: %s", recSave.Code, recSave.Body.String())
	}

	// Confirm state now marks claude as connected:true
	reqAfter := httptest.NewRequest(http.MethodGet, "/api/mobile/state", nil)
	reqAfter.Header.Set("Authorization", "Bearer "+tok)
	recAfter := httptest.NewRecorder()
	mux.ServeHTTP(recAfter, reqAfter)
	if !strings.Contains(recAfter.Body.String(), `"provider":"claude","label":"Claude"`) || !strings.Contains(recAfter.Body.String(), `"connected":true`) {
		t.Fatalf("expected claude connected:true in state, got: %s", recAfter.Body.String())
	}

	// Disconnect clears access token
	reqDisc := httptest.NewRequest(http.MethodPost, "/api/mobile/disconnect", strings.NewReader(`{"provider":"claude"}`))
	reqDisc.Header.Set("Authorization", "Bearer "+tok)
	recDisc := httptest.NewRecorder()
	mux.ServeHTTP(recDisc, reqDisc)
	if recDisc.Code != http.StatusOK || !strings.Contains(recDisc.Body.String(), `"connected":false`) {
		t.Fatalf("expected 200 connected=false on disconnect, got %d: %s", recDisc.Code, recDisc.Body.String())
	}
}

func TestMobileAPI_NotificationsAndDynamicConnectors(t *testing.T) {
	mux, cfg, bot := setupMobileTestMux(t)
	tok, err := signMobileToken(cfg, mobileSessionClaims{
		UserID: "15550000000",
		Exp:    time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatalf("signMobileToken failed: %v", err)
	}

	// Proactive outbound DM without replyToMsgID records an important notification cleanly
	_, _ = bot.SendMessage(t.Context(), "15550000000", "Urgent: Your investor call starts in 15 mins.", "")

	reqNotifs := httptest.NewRequest(http.MethodGet, "/api/mobile/notifications?unread=true", nil)
	reqNotifs.Header.Set("Authorization", "Bearer "+tok)
	recNotifs := httptest.NewRecorder()
	mux.ServeHTTP(recNotifs, reqNotifs)
	if recNotifs.Code != http.StatusOK || !strings.Contains(recNotifs.Body.String(), "investor call starts") {
		t.Fatalf("expected recorded mobile notification, got (%d): %s", recNotifs.Code, recNotifs.Body.String())
	}

	// Register a dynamic connector and confirm /state renders it plus Zoho & Stripe templates
	_, err = bot.GetToolManager().ManageCustomConnector(t.Context(), "15550000000", map[string]interface{}{
		"action":       "register",
		"connector_id": "acme_erp",
		"name":         "Acme ERP",
		"description":  "Track shipments",
		"base_url":     "https://93.184.216.34",
		"auth_type":    "bearer",
	})
	if err != nil {
		t.Fatalf("ManageCustomConnector register failed: %v", err)
	}

	reqState := httptest.NewRequest(http.MethodGet, "/api/mobile/state", nil)
	reqState.Header.Set("Authorization", "Bearer "+tok)
	recState := httptest.NewRecorder()
	mux.ServeHTTP(recState, reqState)
	stateBody := recState.Body.String()
	for _, want := range []string{`"provider":"zoho"`, `"provider":"stripe"`, `"provider":"discord"`, `"provider":"acme_erp"`} {
		if !strings.Contains(stateBody, want) {
			t.Fatalf("expected %s in /api/mobile/state, got: %s", want, stateBody)
		}
	}

	// Acknowledge all notifications cleanly
	reqAck := httptest.NewRequest(http.MethodPost, "/api/mobile/notifications/ack", strings.NewReader(`{"ids":[]}`))
	reqAck.Header.Set("Authorization", "Bearer "+tok)
	recAck := httptest.NewRecorder()
	mux.ServeHTTP(recAck, reqAck)
	if recAck.Code != http.StatusOK || !strings.Contains(recAck.Body.String(), `"acked":true`) {
		t.Fatalf("expected 200 acked=true, got %d: %s", recAck.Code, recAck.Body.String())
	}
}
