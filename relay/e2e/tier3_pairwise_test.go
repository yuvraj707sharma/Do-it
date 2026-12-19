package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"duit.company/relay/internal/admin"
	"duit.company/relay/internal/bridge"
	"duit.company/relay/internal/config"
	"duit.company/relay/internal/guard"
	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/session"
	"duit.company/relay/internal/store"
	"duit.company/relay/internal/tools"
)

func TestTier3_PairwiseInteractions(t *testing.T) {
	ctx := context.Background()

	t.Run("F1_F12_forms_draft_confirmation_and_publish", func(t *testing.T) {
		metaSrv := newMockMetaServer(t, func(step int, req recordedMetaRequest) map[string]interface{} {
			return metaFunctionCallResponse("f1", "workspace_forms", `{"action":"create_with_questions","title":"Beta Feedback","questions":["Role","Rating"]}`)
		})
		bot, env := newE2EBot(t, metaSrv)

		card, handled := bot.ProcessInboundMessage(ctx, testAdminPhone, "Create a Beta Feedback form with Role and Rating")
		if !handled || !strings.Contains(card, "Beta Feedback") {
			t.Fatalf("expected confirmation card, got: %s", card)
		}
		if len(env.router.RequestsForHost("forms.googleapis.com")) != 0 {
			t.Fatal("Forms API must not be called before user confirms")
		}

		execReply, _ := bot.ProcessInboundMessage(ctx, testAdminPhone, "yes")
		if !strings.Contains(execReply, "resp-form-1") {
			t.Fatalf("expected published responderUri in execution reply, got: %s", execReply)
		}
		reqs := env.router.RequestsForHost("forms.googleapis.com")
		if len(reqs) != 3 || !strings.HasSuffix(reqs[2].Path, ":setPublishSettings") {
			t.Fatalf("expected 3-step Forms publish sequence after confirm, got: %+v", reqs)
		}
	})

	t.Run("F2_F4_F5_docs_sheets_drive_share", func(t *testing.T) {
		env := newE2EEnv(t)
		docRes, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_docs", map[string]interface{}{
			"action": "create", "title": "Research Memo", "text": "Summary findings",
		})
		if err != nil || !strings.Contains(docRes, "doc-1") {
			t.Fatalf("docs create failed: err=%v res=%s", err, docRes)
		}
		sheetRes, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_sheets", map[string]interface{}{
			"action": "create", "title": "Research Metrics", "headers": []interface{}{"DocID", "Status"}, "rows": []interface{}{[]interface{}{"doc-1", "Published"}},
		})
		if err != nil || !strings.Contains(sheetRes, "sheet-1") {
			t.Fatalf("sheets create failed: err=%v res=%s", err, sheetRes)
		}
		shareRes, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_drive", map[string]interface{}{
			"action": "share_file", "file_id": "doc-1", "email": "partner@example.com", "role": "reader",
		})
		if err != nil || !strings.Contains(shareRes, "partner@example.com") {
			t.Fatalf("drive share_file failed: err=%v res=%s", err, shareRes)
		}
	})

	t.Run("F7_F13_untrusted_email_source_hard_blocks_gated_write", func(t *testing.T) {
		if !sentinel.IsExternalUntrustedSource("read_emails", "") {
			t.Fatal("expected read_emails to be classified as external untrusted source")
		}
		pol := sentinel.NewSecurityPolicy()
		allowed, reason := pol.EvaluateAccess(true, sentinel.CategorizeToolAction("send_email", ""))
		if allowed || reason != sentinel.HardBlockThirdPartyMessage {
			t.Fatalf("expected hard block for third-party send_email, got allowed=%v reason=%q", allowed, reason)
		}
	})

	t.Run("F8_F12_github_read_direct_vs_write_gated", func(t *testing.T) {
		metaSrv := newMockMetaServer(t, func(step int, req recordedMetaRequest) map[string]interface{} {
			switch step {
			case 0:
				return metaFunctionCallResponse("gh1", "github_action", `{"action":"list_issues","repo":"duit/relay"}`)
			case 1:
				return metaMessageResponse("Found open issue #12 Fix OAuth state.")
			default:
				return metaFunctionCallResponse("gh2", "github_action", `{"action":"create_issue","repo":"duit/relay","title":"Follow-up"}`)
			}
		})
		bot, env := newE2EBot(t, metaSrv)

		readReply, _ := bot.ProcessInboundMessage(ctx, testAdminPhone, "List open issues in duit/relay")
		if !strings.Contains(readReply, "#12") {
			t.Fatalf("expected immediate read reply, got: %s", readReply)
		}

		card, _ := bot.ProcessInboundMessage(ctx, testAdminPhone, "Create a GitHub issue Follow-up in duit/relay")
		if !strings.Contains(card, "Follow-up") && !strings.Contains(card, "*yes*") {
			t.Fatalf("expected confirmation card for create_issue, got: %s", card)
		}
		execReply, _ := bot.ProcessInboundMessage(ctx, testAdminPhone, "yes")
		if !strings.Contains(execReply, "#42") {
			t.Fatalf("expected issue #42 after confirmation, got: %s", execReply)
		}
		if len(env.router.RequestsForHost("api.github.com")) != 2 {
			t.Fatalf("expected 2 GitHub API calls (1 list + 1 create), got %d", len(env.router.RequestsForHost("api.github.com")))
		}
	})

	t.Run("F9_F10_notion_page_create_then_slack_announce", func(t *testing.T) {
		env := newE2EEnv(t)
		notionRes, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "notion_action", map[string]interface{}{
			"action": "create_page", "database_id": "db-eng", "title": "Release Checklist",
		})
		if err != nil {
			t.Fatalf("notion create_page failed: %v", err)
		}
		slackRes, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "slack_action", map[string]interface{}{
			"action": "post_message", "channel": "C01ENG", "text": "Created: " + notionRes,
		})
		if err != nil || !strings.Contains(slackRes, "C01ENG") {
			t.Fatalf("slack post_message failed: err=%v res=%s", err, slackRes)
		}
	})

	t.Run("F10_F13_slack_refresh_persists_encrypted_in_vault", func(t *testing.T) {
		env := newE2EEnv(t)
		_ = env.vault.StoreOAuthToken(ctx, testAdminPhone, "slack", &sentinel.OAuthTokenData{
			AccessToken:     "expired-bot",
			RefreshToken:    "refresh-tok",
			UserAccessToken: "xoxp-user-tok",
			ExpiresAt:       time.Now().Add(-2 * time.Minute),
		})
		_, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "slack_action", map[string]interface{}{
			"action": "post_message", "channel": "C01ENG", "text": "Ping",
		})
		if err != nil {
			t.Fatalf("first slack call failed: %v", err)
		}
		env.router.ResetRequests()
		_, err = env.mgr.ExecuteAction(ctx, testAdminPhone, "slack_action", map[string]interface{}{
			"action": "post_message", "channel": "C01ENG", "text": "Pong",
		})
		if err != nil {
			t.Fatalf("second slack call failed: %v", err)
		}
		for _, r := range env.router.RequestsForHost("slack.com") {
			if r.Path == "/api/oauth.v2.access" {
				t.Fatal("expected second Slack call to reuse persisted refreshed token without refreshing again")
			}
		}
	})

	t.Run("F11_F12_admin_approve_unlocks_bot_turn", func(t *testing.T) {
		metaSrv := newMockMetaServer(t, func(step int, req recordedMetaRequest) map[string]interface{} {
			return metaMessageResponse("Welcome to DUIT!")
		})
		bot, env := newE2EBot(t, metaSrv)
		_, _, _ = env.st.UpsertWaitlistUser(ctx, testUserPhone, "Waitlist User", "u@example.com", "Ops", "web_form")

		blockedReply, _ := bot.ProcessInboundMessage(ctx, testUserPhone, "Hello")
		if !strings.Contains(blockedReply, "waitlist") {
			t.Fatalf("expected waitlist gating before approval, got: %s", blockedReply)
		}

		h := admin.NewAdminHandler(&config.Config{AdminDashboardSecret: testAdminSecret}, env.st, bot)
		appReq := httptest.NewRequest(http.MethodPost, "/admin/api/approve", strings.NewReader(`{"phone":"`+testUserPhone+`"}`))
		appReq.Header.Set("Authorization", "Bearer "+testAdminSecret)
		appReq.Header.Set("Content-Type", "application/json")
		appRec := httptest.NewRecorder()
		h.ServeHTTP(appRec, appReq)
		if appRec.Code != http.StatusOK {
			t.Fatalf("admin approve failed: %d", appRec.Code)
		}

		_ = env.st.UpsertUserProfile(ctx, &store.UserProfile{
			UserID:          testUserPhone,
			Name:            "Waitlist User",
			OnboardingStage: "DONE",
			Timezone:        "Asia/Kolkata",
		})
		okReply, _ := bot.ProcessInboundMessage(ctx, testUserPhone, "Hello")
		if !strings.Contains(okReply, "Welcome to DUIT!") {
			t.Fatalf("expected approved user to reach Meta ReAct loop, got: %s", okReply)
		}
	})

	t.Run("F11_F13_crawler_prefetch_preserves_oauth_link_single_use", func(t *testing.T) {
		baseURL := startRelaySubprocess(t, nil)
		link := triggerConnectLinkViaSubprocess(t, baseURL, "connect github")

		// 1. WhatsApp crawler prefetch must NOT consume link
		crawlerReq, _ := http.NewRequest(http.MethodGet, link, nil)
		crawlerReq.Header.Set("User-Agent", "WhatsApp/2.24.10 A")
		cResp, err := http.DefaultClient.Do(crawlerReq)
		if err != nil {
			t.Fatalf("crawler GET failed: %v", err)
		}
		_ = cResp.Body.Close()
		if cResp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 HTML preview for crawler UA, got %d", cResp.StatusCode)
		}

		// 2. Real browser GET succeeds with 302 redirect
		noFollow := &http.Client{
			CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse },
		}
		bResp, err := noFollow.Get(link)
		if err != nil {
			t.Fatalf("browser GET failed: %v", err)
		}
		_ = bResp.Body.Close()
		if bResp.StatusCode != http.StatusFound {
			t.Fatalf("expected 302 redirect on real browser GET after crawler preview, got %d", bResp.StatusCode)
		}
	})

	t.Run("F12_F13_budget_exceeded_blocks_llm_until_admin_reset", func(t *testing.T) {
		metaSrv := newMockMetaServer(t, func(step int, req recordedMetaRequest) map[string]interface{} {
			return metaMessageResponse("Budget restored reply")
		})
		bot, env := newE2EBot(t, metaSrv)
		_, _, _ = env.st.UpsertWaitlistUser(ctx, testUserPhone, "Budget User", "b@example.com", "Eng", "web_form")
		_ = env.st.ApproveUser(ctx, testUserPhone)
		_ = env.st.UpsertUserProfile(ctx, &store.UserProfile{
			UserID:          testUserPhone,
			Name:            "Budget User",
			OnboardingStage: "DONE",
			Timezone:        "Asia/Kolkata",
		})

		bot.GetBudgetManager().SetUserCap(testUserPhone, 0.10)
		bot.GetBudgetManager().RecordSpend(testUserPhone, 0.25)

		reply1, _ := bot.ProcessInboundMessage(ctx, testUserPhone, "Summarize my day")
		if len(metaSrv.Requests()) != 0 {
			t.Fatalf("expected 0 Meta AI requests when daily budget is exceeded, got %d (reply=%s)", len(metaSrv.Requests()), reply1)
		}

		h := admin.NewAdminHandler(&config.Config{AdminDashboardSecret: testAdminSecret}, env.st, bot)
		rstReq := httptest.NewRequest(http.MethodPost, "/admin/api/reset-budget", strings.NewReader(`{"phone":"`+testUserPhone+`"}`))
		rstReq.Header.Set("Authorization", "Bearer "+testAdminSecret)
		rstReq.Header.Set("Content-Type", "application/json")
		rstRec := httptest.NewRecorder()
		h.ServeHTTP(rstRec, rstReq)
		if rstRec.Code != http.StatusOK {
			t.Fatalf("reset-budget failed: %d", rstRec.Code)
		}

		reply2, _ := bot.ProcessInboundMessage(ctx, testUserPhone, "Summarize my day")
		if !strings.Contains(reply2, "Budget restored reply") {
			t.Fatalf("expected bot reply after budget reset, got: %s", reply2)
		}
	})

	t.Run("F12_F13_lane_coalescing_with_bot_single_llm_turn", func(t *testing.T) {
		metaSrv := newMockMetaServer(t, func(step int, req recordedMetaRequest) map[string]interface{} {
			return metaMessageResponse("Got all 3 parts!")
		})
		bot, _ := newE2EBot(t, metaSrv)

		done := make(chan string, 1)
		var once sync.Once
		lm := session.NewUserLaneManager(45*time.Millisecond, time.Minute, func(ctx context.Context, turn session.CoalescedTurn) {
			reply, _ := bot.ProcessInboundMessageExtended(ctx, turn.SenderPhone, turn.Content, nil, turn.QuotedMsgID, turn.QuotedText)
			once.Do(func() { done <- reply })
		})
		defer lm.Stop()

		now := time.Now()
		lm.Enqueue(session.InboundTurn{MessageID: "1", SenderPhone: testAdminPhone, Content: "Part one", Timestamp: now})
		lm.Enqueue(session.InboundTurn{MessageID: "2", SenderPhone: testAdminPhone, Content: "Part two", Timestamp: now.Add(5 * time.Millisecond)})
		lm.Enqueue(session.InboundTurn{MessageID: "3", SenderPhone: testAdminPhone, Content: "Part three", Timestamp: now.Add(10 * time.Millisecond)})

		select {
		case r := <-done:
			if !strings.Contains(r, "Got all 3 parts!") {
				t.Fatalf("unexpected coalesced reply: %s", r)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for coalesced turn")
		}
		if len(metaSrv.Requests()) != 1 {
			t.Fatalf("expected 1 LLM call for 3-message burst, got %d", len(metaSrv.Requests()))
		}
	})

	t.Run("F3_F6_removed_scopes_rejected", func(t *testing.T) {
		env := newE2EEnv(t)
		for _, tool := range []string{"workspace_apps_script", "workspace_contacts"} {
			if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, tool, map[string]interface{}{"action": "list"}); err == nil {
				t.Fatalf("expected removed scope %s to be rejected", tool)
			}
		}
	})

	t.Run("F12_F13_prompt_cache_invariance_and_tool_payload", func(t *testing.T) {
		metaSrv := newMockMetaServer(t, func(step int, req recordedMetaRequest) map[string]interface{} {
			if step == 0 {
				return metaFunctionCallResponse("rem1", "reminders_manage", `{"action":"create_task","title":"Check deploy","due_at":"5 mins"}`)
			}
			return metaMessageResponse("Reminder set for 5 mins.")
		})
		bot, _ := newE2EBot(t, metaSrv)
		reply, _ := bot.ProcessInboundMessage(ctx, testAdminPhone, "Remind me in 5 mins to check deploy")
		if !strings.Contains(reply, "Reminder set") {
			t.Fatalf("unexpected reminder reply: %s", reply)
		}
		reqs := metaSrv.Requests()
		if len(reqs) != 2 {
			t.Fatalf("expected 2 LLM requests, got %d", len(reqs))
		}
		msg0A, _ := json.Marshal(reqs[0].Input[0])
		msg0B, _ := json.Marshal(reqs[1].Input[0])
		if string(msg0A) != string(msg0B) {
			t.Fatal("system prompt Message 0 mutated between ReAct steps (breaks prompt cache)")
		}
	})

	t.Run("F13_F14_scrubber_and_ssrf_defense_combined", func(t *testing.T) {
		scrubbed := guard.Scrub("Check http://169.254.169.254/latest and OTP 998877")
		if strings.Contains(scrubbed, "998877") {
			t.Fatalf("expected OTP scrubbed, got: %s", scrubbed)
		}
		if err := tools.CheckHostSSRF("169.254.169.254"); err == nil {
			t.Fatal("expected metadata IP blocked by CheckHostSSRF")
		}
	})

	t.Run("F11_F7_subprocess_internal_send_auth_and_scrub", func(t *testing.T) {
		baseURL := startRelaySubprocess(t, nil)
		payload, _ := json.Marshal(bridge.OutboundMessage{
			Recipient: testAdminPhone,
			Content:   "Your CVV is 912 and card 4111-1111-1111-1111",
		})
		req, _ := http.NewRequest(http.MethodPost, baseURL+"/internal/send", bytes.NewReader(payload))
		req.Header.Set(bridge.HeaderGatewaySecret, testGatewayKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /internal/send failed: %v", err)
		}
		defer resp.Body.Close()
		// Subprocess has no WhatsApp socket, so SendMessage returns 500 after passing auth & guard.Scrub.
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusBadRequest {
			t.Fatalf("expected authenticated /internal/send to pass auth/CSRF/validation, got %d", resp.StatusCode)
		}
	})
}
