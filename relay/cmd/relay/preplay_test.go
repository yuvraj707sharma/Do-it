package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"duit.company/relay/internal/config"
	"duit.company/relay/internal/guard"
	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/session"
	"duit.company/relay/internal/store"
)

func setupPrePlayTestMux(t *testing.T, demoEnabled bool) (*http.ServeMux, *config.Config, *store.Store, *sentinel.Vault) {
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
		DemoEnabled:          demoEnabled,
		DemoCode:             "REVIEW-DUIT-2026",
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
		_, _ = w.Write([]byte(`{"output":[{"type":"message","content":[{"type":"output_text","text":"All set! [REACT:👍]"}]}]}`))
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

	return SetupMux(cfg, userStore, bot, vault, rl), cfg, userStore, vault
}

func TestPrePlay_DemoReviewerLoginAndIsolation(t *testing.T) {
	muxDisabled, _, _, _ := setupPrePlayTestMux(t, false)
	demoBody, _ := json.Marshal(map[string]string{
		"code":  "REVIEW-DUIT-2026",
		"phone": "9876543210",
	})
	recDisabled := httptest.NewRecorder()
	muxDisabled.ServeHTTP(recDisabled, httptest.NewRequest(http.MethodPost, "/api/mobile/auth/login", bytes.NewReader(demoBody)))
	if recDisabled.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when DemoEnabled=false, got %d", recDisabled.Code)
	}

	mux, _, st, _ := setupPrePlayTestMux(t, true)
	recLogin := httptest.NewRecorder()
	mux.ServeHTTP(recLogin, httptest.NewRequest(http.MethodPost, "/api/mobile/auth/login", bytes.NewReader(demoBody)))
	if recLogin.Code != http.StatusOK {
		t.Fatalf("expected 200 on demo login, got %d: %s", recLogin.Code, recLogin.Body.String())
	}
	var loginResp struct {
		Token  string `json:"token"`
		UserID string `json:"user_id"`
	}
	if err := json.Unmarshal(recLogin.Body.Bytes(), &loginResp); err != nil {
		t.Fatalf("decode login response: %v", err)
	}
	if loginResp.UserID != store.DemoReviewerUserID || loginResp.Token == "" {
		t.Fatalf("unexpected demo login response: %+v", loginResp)
	}

	// Verify seeded state exists
	prof, _ := st.GetUserProfile(t.Context(), store.DemoReviewerUserID)
	if prof == nil || prof.Name != "Demo Reviewer" {
		t.Fatalf("expected seeded profile 'Demo Reviewer', got %+v", prof)
	}
	mems, _ := st.RetrieveActiveMemories(t.Context(), store.DemoReviewerUserID, 10)
	if len(mems) != 3 {
		t.Fatalf("expected 3 seeded demo memories, got %d", len(mems))
	}
	comms, _ := st.ListCommitments(t.Context(), store.DemoReviewerUserID)
	if len(comms) != 1 {
		t.Fatalf("expected 1 seeded demo commitment, got %d", len(comms))
	}
	ledger, _ := st.ListActionLedger(t.Context(), store.DemoReviewerUserID, time.Now().Add(-24*time.Hour), 10)
	if len(ledger) != 1 {
		t.Fatalf("expected 1 seeded action ledger entry, got %d", len(ledger))
	}

	// Verify /state shows connectors disabled
	reqState := httptest.NewRequest(http.MethodGet, "/api/mobile/state", nil)
	reqState.Header.Set("Authorization", "Bearer "+loginResp.Token)
	recState := httptest.NewRecorder()
	mux.ServeHTTP(recState, reqState)
	if recState.Code != http.StatusOK {
		t.Fatalf("expected 200 from /state, got %d: %s", recState.Code, recState.Body.String())
	}
	var stateResp struct {
		Connections []mobileConnectionDTO `json:"connections"`
	}
	if err := json.Unmarshal(recState.Body.Bytes(), &stateResp); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	for _, c := range stateResp.Connections {
		if c.Enabled || c.Connected {
			t.Fatalf("expected connector %s disabled for demo_reviewer, got %+v", c.Provider, c)
		}
	}

	// Verify /connect and /connect/secret blocked with 403
	connBody, _ := json.Marshal(map[string]string{"provider": "google"})
	reqConn := httptest.NewRequest(http.MethodPost, "/api/mobile/connect", bytes.NewReader(connBody))
	reqConn.Header.Set("Authorization", "Bearer "+loginResp.Token)
	recConn := httptest.NewRecorder()
	mux.ServeHTTP(recConn, reqConn)
	if recConn.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on /connect for demo_reviewer, got %d", recConn.Code)
	}

	secBody, _ := json.Marshal(map[string]string{"provider": "claude", "secret": "sk-ant-test"})
	reqSec := httptest.NewRequest(http.MethodPost, "/api/mobile/connect/secret", bytes.NewReader(secBody))
	reqSec.Header.Set("Authorization", "Bearer "+loginResp.Token)
	recSec := httptest.NewRecorder()
	mux.ServeHTTP(recSec, reqSec)
	if recSec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on /connect/secret for demo_reviewer, got %d", recSec.Code)
	}
}

func TestPrePlay_DeleteAccountCascadeRevocationAndDemoReseed(t *testing.T) {
	mux, cfg, st, vault := setupPrePlayTestMux(t, true)
	ctx := t.Context()

	// 1. Throwaway user with data across all major tables + Vault
	const uid = "919876543210"
	_ = st.SetUserStatus(ctx, uid, store.UserStatusActive)
	_ = st.UpsertUserProfile(ctx, &store.UserProfile{UserID: uid, Name: "Throwaway User", Timezone: "Asia/Kolkata", WakeTime: "08:00"})
	_ = st.SaveConversationTurn(ctx, uid, "user", "hello duit")
	_, _ = st.SaveUserMemory(ctx, uid, "likes filter coffee", "preference")
	_, _, _ = st.MergeExtractedMemory(ctx, &store.MemoryRecord{UserID: uid, Kind: "fact", SubjectKey: "pref:coffee", Content: "Drinks black coffee", Confidence: 0.9, Explicit: true})
	_, _ = st.UpsertPerson(ctx, &store.PersonRecord{UserID: uid, CanonicalName: "Rohan", Relation: "colleague"})
	_, _ = st.RecordActionLedger(ctx, &store.ActionLedgerEntry{UserID: uid, ToolName: "calendar", Status: "succeeded", Summary: "Created standup"})
	_ = st.CreateScheduledTask(ctx, &store.ScheduledTask{ID: "t_throw_1", UserID: uid, Title: "Call bank", DueAt: time.Now().Add(2 * time.Hour), Status: "PENDING"})
	_ = st.CreateCommitment(ctx, &store.Commitment{ID: "c_throw_1", UserID: uid, Summary: "Pay rent", DueAt: time.Now().Add(3 * time.Hour), Status: "OPEN"})
	_, _ = st.CreateMobileNotification(ctx, &store.MobileNotification{UserID: uid, Title: "Ping", Body: "Test alert"})
	_, _ = st.UpsertCustomConnector(ctx, &store.CustomConnectorSpec{ID: "my_crm", UserID: uid, Name: "CRM", BaseURL: "https://example.com", Status: "ACTIVE"})
	_ = vault.StoreOAuthToken(ctx, uid, "google", &sentinel.OAuthTokenData{AccessToken: "secret-tok"})

	// Mint token via login
	code, err := st.CreateMobilePairingCode(ctx, uid)
	if err != nil {
		t.Fatalf("create pairing code: %v", err)
	}
	loginBody, _ := json.Marshal(map[string]string{"code": code})
	recLogin := httptest.NewRecorder()
	mux.ServeHTTP(recLogin, httptest.NewRequest(http.MethodPost, "/api/mobile/auth/login", bytes.NewReader(loginBody)))
	if recLogin.Code != http.StatusOK {
		t.Fatalf("throwaway login failed: %d %s", recLogin.Code, recLogin.Body.String())
	}
	var lr struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(recLogin.Body.Bytes(), &lr)

	// Delete account using token
	reqDel := httptest.NewRequest(http.MethodPost, "/api/mobile/account/delete", nil)
	reqDel.Header.Set("Authorization", "Bearer "+lr.Token)
	recDel := httptest.NewRecorder()
	mux.ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusOK {
		t.Fatalf("delete failed: %d %s", recDel.Code, recDel.Body.String())
	}

	// Old token must fail with 401
	reqAfter := httptest.NewRequest(http.MethodGet, "/api/mobile/state", nil)
	reqAfter.Header.Set("Authorization", "Bearer "+lr.Token)
	recAfter := httptest.NewRecorder()
	mux.ServeHTTP(recAfter, reqAfter)
	if recAfter.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for revoked token after delete, got %d", recAfter.Code)
	}

	// Assert 0 rows across all stores + Vault cleared
	if p, _ := st.GetUserProfile(ctx, uid); p != nil {
		t.Fatalf("expected nil profile after delete, got %+v", p)
	}
	if mems, _ := st.RetrieveActiveMemories(ctx, uid, 10); len(mems) != 0 {
		t.Fatalf("expected 0 structured memories after delete, got %d", len(mems))
	}
	if legacy, _ := st.GetUserMemories(ctx, uid, 10); len(legacy) != 0 {
		t.Fatalf("expected 0 legacy memories after delete, got %d", len(legacy))
	}
	if turns, _ := st.GetRecentConversationTurns(ctx, uid, 10); len(turns) != 0 {
		t.Fatalf("expected 0 conversation turns after delete, got %d", len(turns))
	}
	if comms, _ := st.ListCommitments(ctx, uid); len(comms) != 0 {
		t.Fatalf("expected 0 commitments after delete, got %d", len(comms))
	}
	if tasks, _ := st.ListScheduledTasks(ctx, uid); len(tasks) != 0 {
		t.Fatalf("expected 0 tasks after delete, got %d", len(tasks))
	}
	if ledger, _ := st.ListActionLedger(ctx, uid, time.Now().Add(-time.Hour), 10); len(ledger) != 0 {
		t.Fatalf("expected 0 ledger rows after delete, got %d", len(ledger))
	}
	if provs, _ := st.GetConnectedProviders(ctx, uid); len(provs) != 0 {
		t.Fatalf("expected 0 vault tokens after delete, got %+v", provs)
	}
	if notifs, _ := st.ListMobileNotifications(ctx, uid, false, 10); len(notifs) != 0 {
		t.Fatalf("expected 0 notifications after delete, got %d", len(notifs))
	}
	if conns, _ := st.ListCustomConnectors(ctx, uid); len(conns) != 0 {
		t.Fatalf("expected 0 custom connectors after delete, got %d", len(conns))
	}

	// Idempotent second internal delete must succeed without error
	if err := st.DeleteUserAccount(ctx, uid); err != nil {
		t.Fatalf("idempotent DeleteUserAccount failed: %v", err)
	}

	// 2. Demo user Delete Account must revoke old token AND re-seed so next demo login works
	demoLoginBody, _ := json.Marshal(map[string]string{"code": cfg.DemoCode, "phone": "9999999999"})
	recDemo1 := httptest.NewRecorder()
	mux.ServeHTTP(recDemo1, httptest.NewRequest(http.MethodPost, "/api/mobile/auth/login", bytes.NewReader(demoLoginBody)))
	if recDemo1.Code != http.StatusOK {
		t.Fatalf("demo login 1 failed: %d", recDemo1.Code)
	}
	var d1 struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(recDemo1.Body.Bytes(), &d1)

	// Delete demo account
	reqDemoDel := httptest.NewRequest(http.MethodPost, "/api/mobile/account/delete", nil)
	reqDemoDel.Header.Set("Authorization", "Bearer "+d1.Token)
	recDemoDel := httptest.NewRecorder()
	mux.ServeHTTP(recDemoDel, reqDemoDel)
	if recDemoDel.Code != http.StatusOK {
		t.Fatalf("demo delete failed: %d", recDemoDel.Code)
	}

	// Old demo token must return 401
	reqDemoOld := httptest.NewRequest(http.MethodGet, "/api/mobile/state", nil)
	reqDemoOld.Header.Set("Authorization", "Bearer "+d1.Token)
	recDemoOld := httptest.NewRecorder()
	mux.ServeHTTP(recDemoOld, reqDemoOld)
	if recDemoOld.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for old demo token after delete, got %d", recDemoOld.Code)
	}

	// Next demo login still works and has reseeded memories
	recDemo2 := httptest.NewRecorder()
	mux.ServeHTTP(recDemo2, httptest.NewRequest(http.MethodPost, "/api/mobile/auth/login", bytes.NewReader(demoLoginBody)))
	if recDemo2.Code != http.StatusOK {
		t.Fatalf("demo re-login after delete failed: %d: %s", recDemo2.Code, recDemo2.Body.String())
	}
	var d2 struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(recDemo2.Body.Bytes(), &d2)
	reqDemoState := httptest.NewRequest(http.MethodGet, "/api/mobile/state", nil)
	reqDemoState.Header.Set("Authorization", "Bearer "+d2.Token)
	recDemoState := httptest.NewRecorder()
	mux.ServeHTTP(recDemoState, reqDemoState)
	if recDemoState.Code != http.StatusOK {
		t.Fatalf("new demo token should succeed on /state, got %d", recDemoState.Code)
	}
	memsAfter, _ := st.RetrieveActiveMemories(ctx, store.DemoReviewerUserID, 10)
	if len(memsAfter) != 3 {
		t.Fatalf("expected demo_reviewer re-seeded with 3 memories, got %d", len(memsAfter))
	}
}

func TestPrePlay_ScheduleAndOutboxSync(t *testing.T) {
	mux, _, st, _ := setupPrePlayTestMux(t, true)
	ctx := t.Context()

	loginBody, _ := json.Marshal(map[string]string{"secret": "admin-mobile-secret-123", "phone": "15550000000"})
	recLogin := httptest.NewRecorder()
	mux.ServeHTTP(recLogin, httptest.NewRequest(http.MethodPost, "/api/mobile/auth/login", bytes.NewReader(loginBody)))
	var lr struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(recLogin.Body.Bytes(), &lr)

	due := time.Now().UTC().Add(2 * time.Hour)
	_ = st.CreateScheduledTask(ctx, &store.ScheduledTask{
		ID:     "task_sync_1",
		UserID: "15550000000",
		Title:  "Morning medication",
		DueAt:  due,
		Status: "PENDING",
	})
	_ = st.CreateCommitment(ctx, &store.Commitment{
		ID:      "comm_sync_1",
		UserID:  "15550000000",
		Summary: "Submit tax form",
		DueAt:   due.Add(time.Hour),
		Status:  "OPEN",
	})
	notif, _ := st.CreateMobileNotification(ctx, &store.MobileNotification{
		ID:       "notif_sync_1",
		UserID:   "15550000000",
		Title:    "Heads up",
		Body:     "Meeting starts in 15 min",
		Category: "reminder",
		Priority: "high",
	})

	reqNotif := httptest.NewRequest(http.MethodGet, "/api/mobile/notifications?unread=true", nil)
	reqNotif.Header.Set("Authorization", "Bearer "+lr.Token)
	recNotif := httptest.NewRecorder()
	mux.ServeHTTP(recNotif, reqNotif)
	if recNotif.Code != http.StatusOK {
		t.Fatalf("GET /notifications failed: %d", recNotif.Code)
	}
	var notifResp struct {
		Notifications []*store.MobileNotification     `json:"notifications"`
		Outbox        []*store.NotificationOutboxItem `json:"outbox"`
		ScheduleDelta []store.MobileScheduleItem      `json:"schedule_delta"`
		Cursor        string                          `json:"cursor"`
	}
	if err := json.Unmarshal(recNotif.Body.Bytes(), &notifResp); err != nil {
		t.Fatalf("unmarshal notifications: %v", err)
	}
	if len(notifResp.Notifications) != 1 || len(notifResp.Outbox) != 1 {
		t.Fatalf("expected 1 notification and 1 outbox item, got %d / %d", len(notifResp.Notifications), len(notifResp.Outbox))
	}
	if len(notifResp.ScheduleDelta) < 2 {
		t.Fatalf("expected >=2 schedule_delta items (task + commitment), got %d", len(notifResp.ScheduleDelta))
	}

	// Ack notification AND mark offline-done commitment + task
	ackBody, _ := json.Marshal(map[string]interface{}{
		"ids":                 []string{notif.ID},
		"done_commitment_ids": []string{"comm_sync_1"},
		"done_task_ids":       []string{"task_sync_1"},
	})
	reqAck := httptest.NewRequest(http.MethodPost, "/api/mobile/notifications/ack", bytes.NewReader(ackBody))
	reqAck.Header.Set("Authorization", "Bearer "+lr.Token)
	recAck := httptest.NewRecorder()
	mux.ServeHTTP(recAck, reqAck)
	if recAck.Code != http.StatusOK {
		t.Fatalf("POST /notifications/ack failed: %d", recAck.Code)
	}

	// Outbox & open commitments should now be clear
	reqNotif2 := httptest.NewRequest(http.MethodGet, "/api/mobile/notifications?unread=true", nil)
	reqNotif2.Header.Set("Authorization", "Bearer "+lr.Token)
	recNotif2 := httptest.NewRecorder()
	mux.ServeHTTP(recNotif2, reqNotif2)
	var notifResp2 struct {
		Notifications []*store.MobileNotification     `json:"notifications"`
		Outbox        []*store.NotificationOutboxItem `json:"outbox"`
		ScheduleDelta []store.MobileScheduleItem      `json:"schedule_delta"`
	}
	_ = json.Unmarshal(recNotif2.Body.Bytes(), &notifResp2)
	if len(notifResp2.Notifications) != 0 || len(notifResp2.Outbox) != 0 || len(notifResp2.ScheduleDelta) != 0 {
		t.Fatalf("expected all notifications/outbox/schedule cleared after ack+done, got %+v", notifResp2)
	}
}
