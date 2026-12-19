package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"duit.company/relay/internal/admin"
	"duit.company/relay/internal/bridge"
	"duit.company/relay/internal/config"
	"duit.company/relay/internal/daemon"
	"duit.company/relay/internal/guard"
	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/session"
	"duit.company/relay/internal/store"
	"duit.company/relay/internal/tools"
)

func TestTier1_Feature8_GitHubConnector(t *testing.T) {
	ctx := context.Background()

	t.Run("search_repositories", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "github_action", map[string]interface{}{
			"action": "search_repositories",
			"query":  "duit",
		})
		if err != nil {
			t.Fatalf("github search_repositories failed: %v", err)
		}
		if !strings.Contains(res, "duit/relay") || !strings.Contains(res, "<untrusted_workspace>") {
			t.Fatalf("unexpected github search output: %s", res)
		}
	})

	t.Run("list_issues", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "github_action", map[string]interface{}{
			"action": "list_issues",
			"repo":   "duit/relay",
		})
		if err != nil {
			t.Fatalf("github list_issues failed: %v", err)
		}
		if !strings.Contains(res, "#12 Fix OAuth state") || !strings.Contains(res, "<untrusted_workspace>") {
			t.Fatalf("unexpected github list_issues output: %s", res)
		}
	})

	t.Run("create_issue", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "github_action", map[string]interface{}{
			"action": "create_issue",
			"repo":   "duit/relay",
			"title":  "Add E2E coverage",
			"body":   "Tier 1-4 tests",
		})
		if err != nil {
			t.Fatalf("github create_issue failed: %v", err)
		}
		if !strings.Contains(res, "#42") || !strings.Contains(res, "https://github.com/duit/relay/issues/42") {
			t.Fatalf("unexpected github create_issue output: %s", res)
		}
	})

	t.Run("github_headers_sent", func(t *testing.T) {
		env := newE2EEnv(t)
		_, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "github_action", map[string]interface{}{
			"action": "list_issues",
			"repo":   "duit/relay",
		})
		if err != nil {
			t.Fatalf("github list_issues failed: %v", err)
		}
		reqs := env.router.RequestsForHost("api.github.com")
		if len(reqs) != 1 {
			t.Fatalf("expected 1 GitHub request, got %d", len(reqs))
		}
		if reqs[0].Headers.Get("X-GitHub-Api-Version") != "2022-11-28" || reqs[0].Headers.Get("Accept") != "application/vnd.github+json" {
			t.Fatalf("missing required GitHub headers: %+v", reqs[0].Headers)
		}
	})

	t.Run("oauth_start_redirect_subprocess", func(t *testing.T) {
		baseURL := startRelaySubprocess(t, nil)
		link := triggerConnectLinkViaSubprocess(t, baseURL, "connect github")
		noFollow := &http.Client{
			CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse },
		}
		resp, err := noFollow.Get(link)
		if err != nil {
			t.Fatalf("GET oauth start failed: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("expected 302 redirect, got %d", resp.StatusCode)
		}
		loc := resp.Header.Get("Location")
		if !strings.HasPrefix(loc, "https://github.com/login/oauth/authorize") || !strings.Contains(loc, "client_id=test-github-cid") {
			t.Fatalf("unexpected GitHub authorize redirect: %s", loc)
		}
	})
}

func TestTier1_Feature9_NotionConnector(t *testing.T) {
	ctx := context.Background()

	t.Run("search_pages", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "notion_action", map[string]interface{}{
			"action": "search",
			"query":  "Roadmap",
		})
		if err != nil {
			t.Fatalf("notion search failed: %v", err)
		}
		if !strings.Contains(res, "Engineering Roadmap") || !strings.Contains(res, "<untrusted_workspace>") {
			t.Fatalf("unexpected notion search output: %s", res)
		}
	})

	t.Run("read_page", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "notion_action", map[string]interface{}{
			"action":  "read_page",
			"page_id": "11111111-2222-3333-4444-555555555555",
		})
		if err != nil {
			t.Fatalf("notion read_page failed: %v", err)
		}
		if !strings.Contains(res, "Sprint 4 priorities") || !strings.Contains(res, "https://www.notion.so/") {
			t.Fatalf("unexpected notion read_page output: %s", res)
		}
	})

	t.Run("create_page_under_page", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "notion_action", map[string]interface{}{
			"action":    "create_page",
			"parent_id": "page-parent-1",
			"title":     "Design Doc",
		})
		if err != nil {
			t.Fatalf("notion create_page failed: %v", err)
		}
		if !strings.Contains(res, "https://www.notion.so/new-page-1") {
			t.Fatalf("unexpected notion create_page output: %s", res)
		}
	})

	t.Run("create_page_under_database", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "notion_action", map[string]interface{}{
			"action":      "create_page",
			"database_id": "db-123",
			"title":       "Triage Item",
		})
		if err != nil {
			t.Fatalf("notion create_page under database failed: %v", err)
		}
		if !strings.Contains(res, "https://www.notion.so/new-page-1") {
			t.Fatalf("unexpected notion create_page db output: %s", res)
		}
	})

	t.Run("notion_version_header_and_oauth_start", func(t *testing.T) {
		env := newE2EEnv(t)
		_, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "notion_action", map[string]interface{}{
			"action": "search",
			"query":  "Ops",
		})
		if err != nil {
			t.Fatalf("notion search failed: %v", err)
		}
		reqs := env.router.RequestsForHost("api.notion.com")
		if len(reqs) == 0 || reqs[0].Headers.Get("Notion-Version") != "2022-06-28" {
			t.Fatalf("expected Notion-Version header, got: %+v", reqs)
		}

		baseURL := startRelaySubprocess(t, nil)
		link := triggerConnectLinkViaSubprocess(t, baseURL, "connect notion")
		noFollow := &http.Client{
			CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse },
		}
		resp, err := noFollow.Get(link)
		if err != nil {
			t.Fatalf("GET notion oauth start failed: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "https://api.notion.com/v1/oauth/authorize") {
			t.Fatalf("unexpected Notion authorize redirect: status=%d loc=%s", resp.StatusCode, resp.Header.Get("Location"))
		}
	})
}

func TestTier1_Feature10_SlackConnector(t *testing.T) {
	ctx := context.Background()

	t.Run("search_messages", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "slack_action", map[string]interface{}{
			"action": "search_messages",
			"query":  "Deploy",
		})
		if err != nil {
			t.Fatalf("slack search_messages failed: %v", err)
		}
		if !strings.Contains(res, "Deploy completed cleanly") || !strings.Contains(res, "#eng") {
			t.Fatalf("unexpected slack search output: %s", res)
		}
		reqs := env.router.RequestsForHost("slack.com")
		if reqs[0].Headers.Get("Authorization") != "Bearer xoxp-user-tok" {
			t.Fatalf("expected UserAccessToken for slack search, got: %s", reqs[0].Headers.Get("Authorization"))
		}
	})

	t.Run("post_message_channel_id", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "slack_action", map[string]interface{}{
			"action":  "post_message",
			"channel": "C01ENG",
			"text":    "Build green",
		})
		if err != nil {
			t.Fatalf("slack post_message failed: %v", err)
		}
		if !strings.Contains(res, "C01ENG") {
			t.Fatalf("unexpected slack post_message output: %s", res)
		}
	})

	t.Run("token_refresh_on_expiry", func(t *testing.T) {
		env := newE2EEnv(t)
		_ = env.vault.StoreOAuthToken(ctx, testAdminPhone, "slack", &sentinel.OAuthTokenData{
			AccessToken:     "xoxb-expired",
			RefreshToken:    "xoxe-refresh",
			UserAccessToken: "xoxp-user",
			ExpiresAt:       time.Now().Add(-5 * time.Minute),
		})
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "slack_action", map[string]interface{}{
			"action":  "post_message",
			"channel": "C01ENG",
			"text":    "After refresh",
		})
		if err != nil {
			t.Fatalf("slack post after refresh failed: %v", err)
		}
		if !strings.Contains(res, "C01ENG") {
			t.Fatalf("unexpected post output: %s", res)
		}
		tok, _ := env.vault.RetrieveOAuthToken(ctx, testAdminPhone, "slack")
		if tok == nil || tok.AccessToken != "xoxb-refreshed-bot-token" {
			t.Fatalf("expected refreshed bot token saved in vault, got: %+v", tok)
		}
	})

	t.Run("read_vs_write_untrusted_wrapping", func(t *testing.T) {
		env := newE2EEnv(t)
		readRes, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "slack_action", map[string]interface{}{
			"action": "search_messages",
			"query":  "Deploy",
		})
		if err != nil || !strings.Contains(readRes, "<untrusted_workspace>") {
			t.Fatalf("expected <untrusted_workspace> wrapper on slack read, got err=%v res=%s", err, readRes)
		}
		writeRes, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "slack_action", map[string]interface{}{
			"action":  "post_message",
			"channel": "C01ENG",
			"text":    "Hello",
		})
		if err != nil || strings.Contains(writeRes, "<untrusted_workspace>") {
			t.Fatalf("did not expect untrusted wrapper on slack write, got err=%v res=%s", err, writeRes)
		}
	})

	t.Run("oauth_start_redirect_subprocess", func(t *testing.T) {
		baseURL := startRelaySubprocess(t, nil)
		link := triggerConnectLinkViaSubprocess(t, baseURL, "connect slack")
		noFollow := &http.Client{
			CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse },
		}
		resp, err := noFollow.Get(link)
		if err != nil {
			t.Fatalf("GET slack oauth start failed: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "https://slack.com/oauth/v2/authorize") {
			t.Fatalf("unexpected Slack authorize redirect: status=%d loc=%s", resp.StatusCode, resp.Header.Get("Location"))
		}
	})
}

func TestTier1_Feature11_OAuthGatewayAdminSecurity(t *testing.T) {
	ctx := context.Background()

	t.Run("config_load_from_env_valid", func(t *testing.T) {
		origDir, _ := os.Getwd()
		tmpDir := t.TempDir()
		_ = os.Chdir(tmpDir)
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		t.Setenv("SESSION_ENCRYPTION_KEY", testEncKey)
		t.Setenv("GATEWAY_SHARED_SECRET", testGatewayKey)
		t.Setenv("ADMIN_DASHBOARD_SECRET", testAdminSecret)

		cfg, err := config.LoadFromEnv()
		if err != nil {
			t.Fatalf("LoadFromEnv failed: %v", err)
		}
		if cfg.GatewaySharedSecret != testGatewayKey || cfg.PortRelay == 0 {
			t.Fatalf("unexpected config loaded: %+v", cfg)
		}
	})

	t.Run("admin_bearer_auth_and_users_list", func(t *testing.T) {
		env := newE2EEnv(t)
		cfg := &config.Config{AdminDashboardSecret: testAdminSecret}
		h := admin.NewAdminHandler(cfg, env.st, session.NewDefaultBotSession(nil, nil, env.st))

		req := httptest.NewRequest(http.MethodGet, "/admin/api/users", nil)
		req.Header.Set("Authorization", "Bearer "+testAdminSecret)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), testAdminPhone) {
			t.Fatalf("expected 200 with admin user in list, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("admin_login_cookie_and_approve_revoke", func(t *testing.T) {
		env := newE2EEnv(t)
		_, _, _ = env.st.UpsertWaitlistUser(ctx, testUserPhone, "Waitlist Bob", "bob@example.com", "PM", "web_form")
		cfg := &config.Config{AdminDashboardSecret: testAdminSecret}
		h := admin.NewAdminHandler(cfg, env.st, session.NewDefaultBotSession(nil, nil, env.st))

		form := url.Values{"secret": {testAdminSecret}}
		loginReq := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
		loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		loginRec := httptest.NewRecorder()
		h.ServeHTTP(loginRec, loginReq)
		if loginRec.Code != http.StatusSeeOther || len(loginRec.Result().Cookies()) == 0 {
			t.Fatalf("expected login redirect with cookie, got code=%d", loginRec.Code)
		}
		cookie := loginRec.Result().Cookies()[0]

		approveReq := httptest.NewRequest(http.MethodPost, "/admin/api/approve", strings.NewReader(`{"phone":"`+testUserPhone+`"}`))
		approveReq.Header.Set("Content-Type", "application/json")
		approveReq.AddCookie(cookie)
		approveRec := httptest.NewRecorder()
		h.ServeHTTP(approveRec, approveReq)
		if approveRec.Code != http.StatusOK {
			t.Fatalf("approve failed: %d %s", approveRec.Code, approveRec.Body.String())
		}
		st, _ := env.st.GetUserStatus(ctx, testUserPhone)
		if st != store.UserStatusActive {
			t.Fatalf("expected ACTIVE after approve, got %s", st)
		}
	})

	t.Run("subprocess_health_and_healthz", func(t *testing.T) {
		baseURL := startRelaySubprocess(t, nil)
		resp, err := http.Get(baseURL + "/healthz")
		if err != nil {
			t.Fatalf("GET /healthz failed: %v", err)
		}
		defer resp.Body.Close()
		var h bridge.HealthResponse
		if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
			t.Fatalf("decode healthz failed: %v", err)
		}
		if resp.StatusCode != http.StatusOK || h.Service != "duit" {
			t.Fatalf("unexpected /healthz response: code=%d body=%+v", resp.StatusCode, h)
		}
	})

	t.Run("subprocess_waitlist_registration", func(t *testing.T) {
		baseURL := startRelaySubprocess(t, nil)
		payload := `{"name":"Maya","email":"maya@example.com","phone":"+919811122233","persona":"Founder"}`
		resp1, err := http.Post(baseURL+"/api/waitlist", "application/json", strings.NewReader(payload))
		if err != nil {
			t.Fatalf("POST /api/waitlist failed: %v", err)
		}
		defer resp1.Body.Close()
		var out1 map[string]string
		_ = json.NewDecoder(resp1.Body).Decode(&out1)
		if resp1.StatusCode != http.StatusOK || out1["status"] != "success" {
			t.Fatalf("expected waitlist success, got code=%d out=%+v", resp1.StatusCode, out1)
		}

		resp2, err := http.Post(baseURL+"/api/waitlist", "application/json", strings.NewReader(payload))
		if err != nil {
			t.Fatalf("second POST /api/waitlist failed: %v", err)
		}
		defer resp2.Body.Close()
		var out2 map[string]string
		_ = json.NewDecoder(resp2.Body).Decode(&out2)
		if resp2.StatusCode != http.StatusOK || out2["status"] != "already_registered" {
			t.Fatalf("expected already_registered on duplicate waitlist submit, got code=%d out=%+v", resp2.StatusCode, out2)
		}
	})

	t.Run("subprocess_internal_inbound_authorized", func(t *testing.T) {
		baseURL := startRelaySubprocess(t, nil)
		req, _ := http.NewRequest(http.MethodPost, baseURL+"/internal/inbound", strings.NewReader(`{"sender_phone":"`+testAdminPhone+`","content":"/admin list"}`))
		req.Header.Set(bridge.HeaderGatewaySecret, testGatewayKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /internal/inbound failed: %v", err)
		}
		defer resp.Body.Close()
		var out map[string]interface{}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if resp.StatusCode != http.StatusOK || out["handled"] != true {
			t.Fatalf("expected handled=true from /internal/inbound, got code=%d out=%+v", resp.StatusCode, out)
		}
	})
}

func TestTier1_Feature12_DedupAndConfirmation(t *testing.T) {
	ctx := context.Background()

	t.Run("create_and_consume_confirmation", func(t *testing.T) {
		cm := sentinel.NewConfirmationManager()
		act, code, err := cm.CreatePending(testAdminPhone, "send_email", map[string]interface{}{"to": "a@b.com"})
		if err != nil || act == nil || code == "" {
			t.Fatalf("CreatePending failed: err=%v act=%v", err, act)
		}
		isConf, isYes, acts, _ := cm.ResolveConfirmationBatch(testAdminPhone, "yes", "", "")
		if !isConf || !isYes || len(acts) != 1 {
			t.Fatalf("expected confirmation match, got isConf=%v isYes=%v len=%d", isConf, isYes, len(acts))
		}
		consumed, err := cm.ConsumeConfirmation(testAdminPhone, acts[0].ShortCode)
		if err != nil || consumed.ToolName != "send_email" {
			t.Fatalf("ConsumeConfirmation failed: err=%v consumed=%+v", err, consumed)
		}
		if _, err := cm.ConsumeConfirmation(testAdminPhone, acts[0].ShortCode); err != sentinel.ErrConfirmationNotFound {
			t.Fatalf("expected ErrConfirmationNotFound on replay, got: %v", err)
		}
	})

	t.Run("numbered_and_batch_confirmation", func(t *testing.T) {
		cm := sentinel.NewConfirmationManager()
		_, _, _ = cm.CreatePending(testAdminPhone, "send_email", map[string]interface{}{"to": "one@example.com"})
		_, _, _ = cm.CreatePending(testAdminPhone, "create_calendar_event", map[string]interface{}{"title": "Sync"})

		isConf, isYes, picked, _ := cm.ResolveConfirmationBatch(testAdminPhone, "yes 1", "", "")
		if !isConf || !isYes || len(picked) != 1 || picked[0].ToolName != "send_email" {
			t.Fatalf("expected yes 1 to pick send_email, got isConf=%v isYes=%v picked=%+v", isConf, isYes, picked)
		}
		isConf, isYes, all, _ := cm.ResolveConfirmationBatch(testAdminPhone, "for both", "", "")
		if !isConf || !isYes || len(all) != 2 {
			t.Fatalf("expected 'for both' to select 2 items, got len=%d", len(all))
		}
	})

	t.Run("swipe_reply_confirmation", func(t *testing.T) {
		cm := sentinel.NewConfirmationManager()
		act1, _, _ := cm.CreatePending(testAdminPhone, "send_email", map[string]interface{}{"to": "first@example.com"})
		act2, _, _ := cm.CreatePending(testAdminPhone, "create_calendar_event", map[string]interface{}{"title": "Second"})
		cm.BindOutboundMsgID(act1.ShortCode, "wa-msg-1")
		cm.BindOutboundMsgID(act2.ShortCode, "wa-msg-2")

		isConf, isYes, acts, _ := cm.ResolveConfirmationBatch(testAdminPhone, "yes", "wa-msg-2", "")
		if !isConf || !isYes || len(acts) != 1 || acts[0].ShortCode != act2.ShortCode {
			t.Fatalf("expected swipe reply to select %s, got %+v", act2.ShortCode, acts)
		}
	})

	t.Run("cancel_confirmation_and_cancel_all", func(t *testing.T) {
		cm := sentinel.NewConfirmationManager()
		act1, _, _ := cm.CreatePending(testAdminPhone, "send_email", map[string]interface{}{"to": "a@b.com"})
		_, _, _ = cm.CreatePending(testAdminPhone, "post_linkedin_update", map[string]interface{}{"text": "hi"})
		if !cm.CancelConfirmation(testAdminPhone, act1.ShortCode) {
			t.Fatalf("CancelConfirmation returned false for %s", act1.ShortCode)
		}
		if n := cm.CancelUserPending(testAdminPhone); n != 1 {
			t.Fatalf("expected 1 remaining cancelled, got %d", n)
		}
	})

	t.Run("lane_manager_coalesces_burst", func(t *testing.T) {
		var mu sync.Mutex
		var coalesced []session.CoalescedTurn
		done := make(chan struct{}, 1)

		lm := session.NewUserLaneManager(40*time.Millisecond, time.Minute, func(ctx context.Context, turn session.CoalescedTurn) {
			mu.Lock()
			coalesced = append(coalesced, turn)
			mu.Unlock()
			select {
			case done <- struct{}{}:
			default:
			}
		})
		defer lm.Stop()

		now := time.Now()
		lm.Enqueue(session.InboundTurn{MessageID: "m1", ChatJID: testAdminPhone + "@s.whatsapp.net", SenderPhone: testAdminPhone, Content: "Create a form", Timestamp: now})
		lm.Enqueue(session.InboundTurn{MessageID: "m2", ChatJID: testAdminPhone + "@s.whatsapp.net", SenderPhone: testAdminPhone, Content: "with 3 questions", Timestamp: now.Add(5 * time.Millisecond)})

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for UserLaneManager coalesced callback")
		}
		mu.Lock()
		defer mu.Unlock()
		if len(coalesced) != 1 || !strings.Contains(coalesced[0].Content, "Create a form") || !strings.Contains(coalesced[0].Content, "with 3 questions") {
			t.Fatalf("expected 1 coalesced turn with both messages, got: %+v", coalesced)
		}
	})

	t.Run("bot_react_draft_and_confirm_flow", func(t *testing.T) {
		metaSrv := newMockMetaServer(t, func(step int, req recordedMetaRequest) map[string]interface{} {
			return metaFunctionCallResponse("call-1", "gmail:send_email", `{"to":"cto@example.com","subject":"Status","body":"All green"}`)
		})
		bot, env := newE2EBot(t, metaSrv)

		reply1, handled1 := bot.ProcessInboundMessage(ctx, testAdminPhone, "Email cto@example.com about status")
		if !handled1 || !strings.Contains(reply1, "cto@example.com") {
			t.Fatalf("expected confirmation card, got handled=%v reply=%s", handled1, reply1)
		}
		if reqs := env.router.RequestsForHost("gmail.googleapis.com"); len(reqs) != 0 {
			t.Fatalf("expected zero Gmail sends before confirmation, got %d", len(reqs))
		}

		reply2, handled2 := bot.ProcessInboundMessage(ctx, testAdminPhone, "yes")
		if !handled2 || !strings.Contains(reply2, "cto@example.com") {
			t.Fatalf("expected execution reply, got handled=%v reply=%s", handled2, reply2)
		}
		if reqs := env.router.RequestsForHost("gmail.googleapis.com"); len(reqs) != 1 {
			t.Fatalf("expected exactly 1 Gmail send after confirmation, got %d", len(reqs))
		}
	})
}

func TestTier1_Feature13_RuntimeSecurityAndLatency(t *testing.T) {
	ctx := context.Background()

	t.Run("vault_encrypt_decrypt_roundtrip", func(t *testing.T) {
		st := store.NewInMemoryStore()
		v, err := sentinel.NewVault(make([]byte, 32))
		if err != nil {
			t.Fatalf("NewVault failed: %v", err)
		}
		v.SetStore(st)

		tok := &sentinel.OAuthTokenData{AccessToken: "secret-access", RefreshToken: "secret-refresh", Scope: "full"}
		if err := v.StoreOAuthToken(ctx, testAdminPhone, "google", tok); err != nil {
			t.Fatalf("StoreOAuthToken failed: %v", err)
		}
		got, err := v.RetrieveOAuthToken(ctx, testAdminPhone, "google")
		if err != nil || got.AccessToken != "secret-access" {
			t.Fatalf("RetrieveOAuthToken mismatch: err=%v got=%+v", err, got)
		}
		if _, err := v.RetrieveOAuthToken(ctx, testUserPhone, "google"); err == nil {
			t.Fatalf("expected cross-user token retrieval to fail")
		}
	})

	t.Run("policy_categorize_and_evaluate", func(t *testing.T) {
		if sentinel.CategorizeToolAction("workspace_drive", "search") != sentinel.ActionReadOnly {
			t.Fatal("expected workspace_drive search to be READ_ONLY")
		}
		if sentinel.CategorizeToolAction("workspace_forms", "create") != sentinel.ActionGatedWrite {
			t.Fatal("expected workspace_forms create to be GATED_WRITE")
		}
		if sentinel.CategorizeToolAction("reminders_manage", "create_task") != sentinel.ActionOwnerLocalWrite {
			t.Fatal("expected reminders_manage create_task to be OWNER_LOCAL_WRITE")
		}
		pol := sentinel.NewSecurityPolicy()
		allowed, _ := pol.EvaluateAccess(true, sentinel.ActionGatedWrite)
		if allowed {
			t.Fatal("expected third-party source to be hard-blocked for GATED_WRITE")
		}
	})

	t.Run("budget_manager_check_and_record", func(t *testing.T) {
		bm := sentinel.NewBudgetManager(0.50)
		if ok, _ := bm.CheckBudget(testAdminPhone, "en"); !ok {
			t.Fatal("expected initial budget check to allow")
		}
		bm.RecordSpend(testAdminPhone, 0.60)
		if ok, notice := bm.CheckBudget(testAdminPhone, "en"); ok || notice == "" {
			t.Fatalf("expected budget exceeded notice, got ok=%v notice=%q", ok, notice)
		}
		bm.ResetBudget(testAdminPhone)
		if ok, _ := bm.CheckBudget(testAdminPhone, "en"); !ok {
			t.Fatal("expected budget check to allow after reset")
		}
	})

	t.Run("scheduler_run_tick_due_task_once", func(t *testing.T) {
		st := store.NewInMemoryStore()
		st.SetPrimaryPhone(testAdminPhone)
		_ = st.BootstrapAdminUser(ctx, testAdminPhone)
		due := time.Now().Add(-1 * time.Minute)
		err := st.CreateScheduledTask(ctx, &store.ScheduledTask{
			UserID: testAdminPhone,
			Title:  "Submit tax filing",
			DueAt:  due,
			Status: "PENDING",
		})
		if err != nil {
			t.Fatalf("CreateScheduledTask failed: %v", err)
		}
		sender := &recordingSender{}
		// Use nil vault (no Google token) so Scheduler.RunTick never polls live googleapis.com.
		sc := daemon.NewScheduler(st, nil, sender, nil, sentinel.NewBudgetManager(1.0))
		sc.RunTick(ctx, time.Now())

		if len(sender.Messages()) != 1 || !strings.Contains(sender.Messages()[0].Text, "Submit tax filing") {
			t.Fatalf("expected 1 reminder sent, got: %+v", sender.Messages())
		}
		sc.RunTick(ctx, time.Now().Add(time.Second))
		if len(sender.Messages()) != 1 {
			t.Fatalf("expected completed task not to fire twice, got %d messages", len(sender.Messages()))
		}
	})

	t.Run("sliding_window_limiter_and_scrubber", func(t *testing.T) {
		lim := guard.NewSlidingWindowLimiter(2, time.Minute, false)
		defer lim.Close()
		if !lim.Allow(testAdminPhone) || !lim.Allow(testAdminPhone) || lim.Allow(testAdminPhone) {
			t.Fatal("expected limiter to allow 2 calls and block 3rd")
		}
		lim.Reset(testAdminPhone)
		if !lim.Allow(testAdminPhone) {
			t.Fatal("expected limiter to allow after Reset")
		}
		scrubbed := guard.Scrub("Your OTP is 482910 and card 4111-1111-1111-1111")
		if strings.Contains(scrubbed, "482910") || strings.Contains(scrubbed, "4111") {
			t.Fatalf("expected OTP and card scrubbed, got: %s", scrubbed)
		}
	})

	t.Run("store_oauth_link_valid_roundtrip", func(t *testing.T) {
		st := store.NewInMemoryStore()
		tok, err := st.CreateOAuthLink(ctx, testAdminPhone, "google", "full")
		if err != nil || tok == "" {
			t.Fatalf("CreateOAuthLink failed: %v", err)
		}
		uid, scope, err := st.ResolveOAuthLink(ctx, tok, "google")
		if err != nil || uid != testAdminPhone || scope != "full" {
			t.Fatalf("ResolveOAuthLink failed: uid=%s scope=%s err=%v", uid, scope, err)
		}
		if _, _, err := st.ConsumeOAuthLink(ctx, tok, "google"); err != nil {
			t.Fatalf("ConsumeOAuthLink failed: %v", err)
		}
	})
}

func TestTier1_Feature14_WebFetchAndSSRF(t *testing.T) {
	ctx := context.Background()

	t.Run("check_host_ssrf_allows_public_ipv4", func(t *testing.T) {
		if err := tools.CheckHostSSRF("8.8.8.8"); err != nil {
			t.Fatalf("expected public IPv4 8.8.8.8 allowed, got: %v", err)
		}
	})

	t.Run("check_host_ssrf_allows_public_ipv4_with_port", func(t *testing.T) {
		if err := tools.CheckHostSSRF("1.1.1.1:443"); err != nil {
			t.Fatalf("expected public IPv4 1.1.1.1:443 allowed, got: %v", err)
		}
	})

	t.Run("check_host_ssrf_allows_public_ipv6", func(t *testing.T) {
		if err := tools.CheckHostSSRF("2606:4700:4700::1111"); err != nil {
			t.Fatalf("expected public IPv6 allowed, got: %v", err)
		}
		if err := tools.CheckHostSSRF("[2001:4860:4860::8888]:443"); err != nil {
			t.Fatalf("expected bracketed public IPv6:port allowed, got: %v", err)
		}
	})

	t.Run("wrap_untrusted_web_tags", func(t *testing.T) {
		wrapped := tools.WrapUntrustedWeb("Title: Docs\nContent: Hello")
		if !strings.HasPrefix(wrapped, "<untrusted_web>\n") || !strings.HasSuffix(wrapped, "\n</untrusted_web>") {
			t.Fatalf("unexpected WrapUntrustedWeb output: %q", wrapped)
		}
	})

	t.Run("image_search_service_happy_path", func(t *testing.T) {
		pngBytes := makeTestPNGBytes(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/":
				_, _ = w.Write([]byte(`<html><script>vqd='4-999';</script></html>`))
			case "/i.js":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"results": []map[string]interface{}{
						{"title": "Mountain", "image": "http://" + r.Host + "/img/peak.png", "url": "https://example.com/peak"},
					},
				})
			case "/img/peak.png":
				w.Header().Set("Content-Type", "image/png")
				_, _ = w.Write(pngBytes)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		mgr := tools.NewToolManager(nil)
		mgr.SetHTTPClient(srv.Client())
		mgr.SetBaseURLOverride("image_search", srv.URL)

		res, err := mgr.ExecuteAction(ctx, testAdminPhone, "image_search", map[string]interface{}{
			"query":        "Mountain",
			"count":        1,
			"send_to_chat": true,
		})
		if err != nil {
			t.Fatalf("image_search failed: %v", err)
		}
		if !strings.Contains(res, "/img/peak.png") || !strings.Contains(res, "[IMAGE:") {
			t.Fatalf("unexpected image_search result: %s", res)
		}
	})
}

type sentReminder struct {
	To   string
	Text string
}

type recordingSender struct {
	mu   sync.Mutex
	msgs []sentReminder
}

func (s *recordingSender) SendMessage(ctx context.Context, to, text, replyToMessageID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.msgs = append(s.msgs, sentReminder{To: to, Text: text})
	return "mock-msg-id", nil
}

func (s *recordingSender) Messages() []sentReminder {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]sentReminder, len(s.msgs))
	copy(out, s.msgs)
	return out
}

func triggerConnectLinkViaSubprocess(t *testing.T, baseURL, cmd string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{
		"sender_phone": testAdminPhone,
		"content":      cmd,
	})
	req, _ := http.NewRequest(http.MethodPost, baseURL+"/internal/inbound", bytes.NewReader(body))
	req.Header.Set(bridge.HeaderGatewaySecret, testGatewayKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /internal/inbound (%s) failed: %v", cmd, err)
	}
	defer resp.Body.Close()
	var out struct {
		Handled bool   `json:"handled"`
		Reply   string `json:"reply"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	for _, tok := range strings.Fields(out.Reply) {
		if strings.HasPrefix(tok, "http://") || strings.HasPrefix(tok, "https://") {
			return strings.TrimRight(tok, ".,!?)")
		}
	}
	t.Fatalf("no connect URL found in reply for %q: %q", cmd, out.Reply)
	return ""
}
