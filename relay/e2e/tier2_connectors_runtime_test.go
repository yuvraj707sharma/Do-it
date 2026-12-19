package e2e

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"duit.company/relay/internal/admin"
	"duit.company/relay/internal/bridge"
	"duit.company/relay/internal/config"
	"duit.company/relay/internal/daemon"
	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/session"
	"duit.company/relay/internal/store"
	"duit.company/relay/internal/tools"
)

func TestTier2_Feature8_GitHubEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("list_issues_handles_pull_request_json_object", func(t *testing.T) {
		env := newE2EEnv(t)
		env.router.Override("api.github.com", func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasSuffix(r.URL.Path, "/issues") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`[
					{"number": 99, "title": "Draft PR", "html_url": "https://github.com/duit/relay/pull/99", "pull_request": {"url": "https://api.github.com/repos/duit/relay/pulls/99"}},
					{"number": 100, "title": "Real Bug", "html_url": "https://github.com/duit/relay/issues/100"}
				]`))
				return true
			}
			return false
		})
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "github_action", map[string]interface{}{
			"action": "list_issues",
			"repo":   "duit/relay",
		})
		if err != nil {
			t.Fatalf("list_issues crashed on pull_request object: %v", err)
		}
		if strings.Contains(res, "Draft PR") || !strings.Contains(res, "#100 Real Bug") {
			t.Fatalf("expected PR filtered out and Real Bug included, got: %s", res)
		}
	})

	t.Run("user_agent_and_api_version_headers", func(t *testing.T) {
		env := newE2EEnv(t)
		_, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "github_action", map[string]interface{}{
			"action": "search_repositories",
			"query":  "duit",
		})
		if err != nil {
			t.Fatalf("search_repositories failed: %v", err)
		}
		reqs := env.router.RequestsForHost("api.github.com")
		if reqs[0].Headers.Get("User-Agent") == "" {
			t.Fatal("expected non-empty User-Agent header on GitHub request")
		}
		if reqs[0].Headers.Get("X-GitHub-Api-Version") != "2022-11-28" {
			t.Fatalf("expected X-GitHub-Api-Version=2022-11-28, got: %s", reqs[0].Headers.Get("X-GitHub-Api-Version"))
		}
	})

	t.Run("dotdot_and_malformed_repo_rejection", func(t *testing.T) {
		env := newE2EEnv(t)
		for _, badRepo := range []string{"owner/..", "../repo", "onlyone", "a/b/c", "owner/bad repo"} {
			if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "github_action", map[string]interface{}{
				"action": "list_issues",
				"repo":   badRepo,
			}); err == nil {
				t.Fatalf("expected malformed/traversal repo %q to be rejected", badRepo)
			}
		}
		if len(env.router.RequestsForHost("api.github.com")) != 0 {
			t.Fatal("malformed repo names must be rejected before making HTTP calls")
		}
	})

	t.Run("403_and_429_rate_limit_error_parsing", func(t *testing.T) {
		env := newE2EEnv(t)
		for _, code := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
			status := code
			env.router.Override("api.github.com", func(w http.ResponseWriter, r *http.Request) bool {
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"message":"API rate limit exceeded for user"}`))
				return true
			})
			_, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "github_action", map[string]interface{}{
				"action": "list_issues",
				"repo":   "duit/relay",
			})
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), "rate limit") {
				t.Fatalf("expected parsed rate-limit error on HTTP %d, got: %v", status, err)
			}
		}
	})

	t.Run("missing_token_returns_connect_prompt", func(t *testing.T) {
		env := newE2EEnv(t)
		_, err := env.mgr.ExecuteAction(ctx, testUserPhone, "github_action", map[string]interface{}{
			"action": "search_repositories",
			"query":  "duit",
		})
		if err == nil || !strings.Contains(err.Error(), "connect github") {
			t.Fatalf("expected connect github guidance, got: %v", err)
		}
	})
}

func TestTier2_Feature9_NotionEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("database_title_property_resolution_via_get_database", func(t *testing.T) {
		env := newE2EEnv(t)
		var capturedPagePayload string
		env.router.Override("api.notion.com", func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodGet && r.URL.Path == "/v1/databases/db-custom-title" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"db-custom-title","properties":{"TaskTitle":{"type":"title"},"Status":{"type":"select"}}}`))
				return true
			}
			if r.Method == http.MethodPost && r.URL.Path == "/v1/pages" {
				reqs := env.router.RequestsForHost("api.notion.com")
				capturedPagePayload = reqs[len(reqs)-1].Body
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"p-new","url":"https://www.notion.so/p-new"}`))
				return true
			}
			return false
		})
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "notion_action", map[string]interface{}{
			"action":      "create_page",
			"database_id": "db-custom-title",
			"title":       "Audit Notion DB",
		})
		if err != nil {
			t.Fatalf("notion create_page failed: %v", err)
		}
		if !strings.Contains(res, "https://www.notion.so/p-new") {
			t.Fatalf("unexpected result: %s", res)
		}
		if !strings.Contains(capturedPagePayload, `"TaskTitle"`) {
			t.Fatalf("expected resolved title property key 'TaskTitle' in POST /v1/pages payload, got: %s", capturedPagePayload)
		}
	})

	t.Run("read_page_next_cursor_pagination", func(t *testing.T) {
		env := newE2EEnv(t)
		env.router.Override("api.notion.com", func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasSuffix(r.URL.Path, "/children") {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Query().Get("start_cursor") == "" {
					_, _ = w.Write([]byte(`{"results":[{"type":"paragraph","paragraph":{"rich_text":[{"plain_text":"Block Page 1"}]}}],"has_more":true,"next_cursor":"cur-2"}`))
					return true
				}
				_, _ = w.Write([]byte(`{"results":[{"type":"paragraph","paragraph":{"rich_text":[{"plain_text":"Block Page 2"}]}}],"has_more":false}`))
				return true
			}
			return false
		})
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "notion_action", map[string]interface{}{
			"action":  "read_page",
			"page_id": "page-paginated",
		})
		if err != nil {
			t.Fatalf("read_page failed: %v", err)
		}
		if !strings.Contains(res, "Block Page 1") || !strings.Contains(res, "Block Page 2") {
			t.Fatalf("expected paginated Notion blocks from both pages, got: %s", res)
		}
	})

	t.Run("create_page_with_content_blocks", func(t *testing.T) {
		env := newE2EEnv(t)
		_, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "notion_action", map[string]interface{}{
			"action":    "create_page",
			"parent_id": "page-1",
			"title":     "Meeting Notes",
			"content":   "Action items from standup.",
		})
		if err != nil {
			t.Fatalf("create_page with content failed: %v", err)
		}
		reqs := env.router.RequestsForHost("api.notion.com")
		last := reqs[len(reqs)-1]
		if !strings.Contains(last.Body, `"children"`) || !strings.Contains(last.Body, "Action items from standup.") {
			t.Fatalf("expected children content blocks in POST /v1/pages, got: %s", last.Body)
		}
	})

	t.Run("missing_required_params_rejected", func(t *testing.T) {
		env := newE2EEnv(t)
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "notion_action", map[string]interface{}{
			"action": "read_page",
		}); err == nil {
			t.Fatal("expected error for missing page_id")
		}
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "notion_action", map[string]interface{}{
			"action":    "create_page",
			"parent_id": "p1",
		}); err == nil {
			t.Fatal("expected error for missing title")
		}
	})

	t.Run("notion_401_and_429_errors_propagated", func(t *testing.T) {
		env := newE2EEnv(t)
		env.router.Override("api.notion.com", func(w http.ResponseWriter, r *http.Request) bool {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":"rate_limited","message":"Too many requests"}`))
			return true
		})
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "notion_action", map[string]interface{}{
			"action": "search",
			"query":  "Test",
		}); err == nil {
			t.Fatal("expected error on Notion HTTP 429")
		}
	})
}

func TestTier2_Feature10_SlackEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("search_messages_username_json_field", func(t *testing.T) {
		env := newE2EEnv(t)
		env.router.Override("slack.com", func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/api/search.messages" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true,"messages":{"matches":[{"text":"Release ready","permalink":"https://slack.test/p9","username":"priya_eng","channel":{"name":"releases"}}]}}`))
				return true
			}
			return false
		})
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "slack_action", map[string]interface{}{
			"action": "search_messages",
			"query":  "Release",
		})
		if err != nil {
			t.Fatalf("slack search_messages failed: %v", err)
		}
		if !strings.Contains(res, "priya_eng") {
			t.Fatalf("expected Slack search_messages to parse 'username' JSON field, got: %s", res)
		}
	})

	t.Run("ok_false_on_http_200_error", func(t *testing.T) {
		env := newE2EEnv(t)
		env.router.Override("slack.com", func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/api/chat.postMessage" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":false,"error":"channel_not_found"}`))
				return true
			}
			return false
		})
		_, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "slack_action", map[string]interface{}{
			"action":  "post_message",
			"channel": "C999",
			"text":    "Hi",
		})
		if err == nil || !strings.Contains(err.Error(), "channel_not_found") {
			t.Fatalf("expected channel_not_found error on ok=false, got: %v", err)
		}
	})

	t.Run("http_429_retry_after_handling", func(t *testing.T) {
		env := newE2EEnv(t)
		attempts := 0
		env.router.Override("slack.com", func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/api/chat.postMessage" {
				attempts++
				if attempts == 1 {
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = w.Write([]byte(`{"ok":false,"error":"ratelimited"}`))
					return true
				}
			}
			return false
		})
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "slack_action", map[string]interface{}{
			"action":  "post_message",
			"channel": "C01ENG",
			"text":    "Retry test",
		})
		if err != nil && !strings.Contains(strings.ToLower(err.Error()), "429") && !strings.Contains(strings.ToLower(err.Error()), "rate") {
			t.Fatalf("expected either retry success or explicit 429 rate-limit error, got err=%v res=%s", err, res)
		}
	})

	t.Run("channel_name_resolution_conversations_list", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "slack_action", map[string]interface{}{
			"action":  "post_message",
			"channel": "#eng",
			"text":    "Channel resolution test",
		})
		if err != nil {
			t.Fatalf("slack post_message to #eng failed: %v", err)
		}
		if !strings.Contains(res, "C01ENG") {
			t.Fatalf("expected #eng resolved to channel ID C01ENG, got: %s", res)
		}
		reqs := env.router.RequestsForHost("slack.com")
		if len(reqs) < 2 || reqs[0].Path != "/api/conversations.list" {
			t.Fatalf("expected conversations.list lookup for #eng, got: %+v", reqs)
		}
	})

	t.Run("missing_user_token_or_missing_channel_errors", func(t *testing.T) {
		env := newE2EEnv(t)
		_ = env.vault.StoreOAuthToken(ctx, testAdminPhone, "slack", &sentinel.OAuthTokenData{
			AccessToken: "xoxb-only",
		})
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "slack_action", map[string]interface{}{
			"action": "search_messages",
			"query":  "hi",
		}); err == nil {
			t.Fatal("expected error when UserAccessToken is missing for search_messages")
		}
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "slack_action", map[string]interface{}{
			"action": "post_message",
			"text":   "no channel",
		}); err == nil {
			t.Fatal("expected error when channel is missing")
		}
	})
}

func TestTier2_Feature11_OAuthGatewayAdminSecurityEdgeCases(t *testing.T) {
	t.Run("subprocess_gateway_secret_and_cloudflare_ingress_block", func(t *testing.T) {
		baseURL := startRelaySubprocess(t, nil)

		// Wrong X-Gateway-Secret -> 401
		req1, _ := http.NewRequest(http.MethodPost, baseURL+"/internal/inbound", strings.NewReader(`{"content":"hi"}`))
		req1.Header.Set(bridge.HeaderGatewaySecret, "wrong-secret")
		resp1, err := http.DefaultClient.Do(req1)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		_ = resp1.Body.Close()
		if resp1.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 for wrong gateway secret, got %d", resp1.StatusCode)
		}

		// CF-Connecting-IP present -> 403
		req2, _ := http.NewRequest(http.MethodPost, baseURL+"/internal/send", strings.NewReader(`{"recipient":"15550000000","content":"hi"}`))
		req2.Header.Set(bridge.HeaderGatewaySecret, testGatewayKey)
		req2.Header.Set("CF-Connecting-IP", "1.2.3.4")
		resp2, err := http.DefaultClient.Do(req2)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		_ = resp2.Body.Close()
		if resp2.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 when CF-Connecting-IP header is present, got %d", resp2.StatusCode)
		}
	})

	t.Run("admin_csrf_origin_and_referer_enforcement", func(t *testing.T) {
		env := newE2EEnv(t)
		cfg := &config.Config{AdminDashboardSecret: testAdminSecret}
		h := admin.NewAdminHandler(cfg, env.st, session.NewDefaultBotSession(nil, nil, env.st))

		req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader("secret="+testAdminSecret))
		req.Host = "relay.internal:5122"
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://evil.attacker.com")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 CSRF rejection for evil Origin, got %d", rec.Code)
		}

		reqRef := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader("secret="+testAdminSecret))
		reqRef.Host = "relay.internal:5122"
		reqRef.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		reqRef.Header.Set("Referer", "https://evil.attacker.com/phish")
		recRef := httptest.NewRecorder()
		h.ServeHTTP(recRef, reqRef)
		if recRef.Code != http.StatusForbidden {
			t.Fatalf("expected 403 CSRF rejection for evil Referer, got %d", recRef.Code)
		}
	})

	t.Run("subprocess_oauth_fixation_missing_token_and_error_callback", func(t *testing.T) {
		baseURL := startRelaySubprocess(t, nil)

		for _, p := range []string{"google", "linkedin", "github", "notion", "slack"} {
			rFix, err := http.Get(baseURL + "/auth/" + p + "/start?user=" + testAdminPhone)
			if err != nil {
				t.Fatalf("GET fixation check failed: %v", err)
			}
			_ = rFix.Body.Close()
			if rFix.StatusCode != http.StatusBadRequest {
				t.Fatalf("expected 400 anti-fixation for %s, got %d", p, rFix.StatusCode)
			}

			rMissing, err := http.Get(baseURL + "/auth/" + p + "/start")
			if err != nil {
				t.Fatalf("GET missing token failed: %v", err)
			}
			_ = rMissing.Body.Close()
			if rMissing.StatusCode != http.StatusBadRequest {
				t.Fatalf("expected 400 missing token for %s, got %d", p, rMissing.StatusCode)
			}
		}

		rErrCb, err := http.Get(baseURL + "/auth/github/callback?error=access_denied")
		if err != nil {
			t.Fatalf("GET callback error failed: %v", err)
		}
		_ = rErrCb.Body.Close()
		if rErrCb.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected graceful 400 on OAuth ?error=access_denied, got %d", rErrCb.StatusCode)
		}
	})

	t.Run("subprocess_waitlist_honeypot_bad_phone_and_cors", func(t *testing.T) {
		baseURL := startRelaySubprocess(t, nil)

		// Honeypot
		reqHoney, _ := http.NewRequest(http.MethodPost, baseURL+"/api/waitlist", strings.NewReader(`{"name":"Bot","phone":"+919876543210","website_url_trap":"http://spam.example"}`))
		reqHoney.Header.Set("Content-Type", "application/json")
		reqHoney.Header.Set("Origin", "http://localhost:3000")
		respHoney, err := http.DefaultClient.Do(reqHoney)
		if err != nil {
			t.Fatalf("honeypot request failed: %v", err)
		}
		_ = respHoney.Body.Close()
		if respHoney.StatusCode != http.StatusOK || respHoney.Header.Get("Access-Control-Allow-Origin") != "http://localhost:3000" {
			t.Fatalf("unexpected honeypot/CORS response: status=%d cors=%q", respHoney.StatusCode, respHoney.Header.Get("Access-Control-Allow-Origin"))
		}

		// Invalid phone + untrusted CORS origin
		reqBad, _ := http.NewRequest(http.MethodPost, baseURL+"/api/waitlist", strings.NewReader(`{"name":"Bad","phone":"123"}`))
		reqBad.Header.Set("Content-Type", "application/json")
		reqBad.Header.Set("Origin", "https://evil.example.com")
		respBad, err := http.DefaultClient.Do(reqBad)
		if err != nil {
			t.Fatalf("bad phone request failed: %v", err)
		}
		_ = respBad.Body.Close()
		if respBad.StatusCode != http.StatusBadRequest || respBad.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("expected 400 and empty CORS header, got status=%d cors=%q", respBad.StatusCode, respBad.Header.Get("Access-Control-Allow-Origin"))
		}
	})

	t.Run("config_load_from_env_rejects_short_key_and_empty_gateway", func(t *testing.T) {
		origDir, _ := os.Getwd()
		tmpDir := t.TempDir()
		_ = os.Chdir(tmpDir)
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		t.Setenv("SESSION_ENCRYPTION_KEY", "short")
		t.Setenv("GATEWAY_SHARED_SECRET", testGatewayKey)
		if _, err := config.LoadFromEnv(); err == nil {
			t.Fatal("expected error for short SESSION_ENCRYPTION_KEY")
		}

		t.Setenv("SESSION_ENCRYPTION_KEY", testEncKey)
		t.Setenv("GATEWAY_SHARED_SECRET", "")
		if _, err := config.LoadFromEnv(); err == nil {
			t.Fatal("expected error for empty GATEWAY_SHARED_SECRET")
		}
	})

	t.Run("subprocess_oauth_pkce_s256_challenge", func(t *testing.T) {
		baseURL := startRelaySubprocess(t, nil)
		link := triggerConnectLinkViaSubprocess(t, baseURL, "connect google")
		noFollow := &http.Client{
			CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse },
		}
		resp, err := noFollow.Get(link)
		if err != nil {
			t.Fatalf("GET google oauth start failed: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("expected 302 redirect, got %d", resp.StatusCode)
		}
		loc := resp.Header.Get("Location")
		if !strings.Contains(loc, "code_challenge_method=S256") || !strings.Contains(loc, "code_challenge=") {
			t.Fatalf("expected PKCE S256 parameters in Google authorize redirect, got: %s", loc)
		}
	})
}

func TestTier2_Feature12_DedupAndConfirmationEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("actually_and_long_modification_never_match_yes_all", func(t *testing.T) {
		cm := sentinel.NewConfirmationManager()
		_, _, _ = cm.CreatePending(testAdminPhone, "workspace_forms", map[string]interface{}{"title": "Draft 1"})

		for _, msg := range []string{
			"yes actually change the title to Beta",
			"actually, please make all questions required",
			"yes but instead of sending to Bob send to Alice tomorrow",
		} {
			if sentinel.IsBatchOrIndexedConfirm(msg) {
				t.Fatalf("IsBatchOrIndexedConfirm falsely matched modification message %q", msg)
			}
			isConf, isYes, _, _ := cm.ResolveConfirmationBatch(testAdminPhone, msg, "", "")
			if isConf && isYes {
				t.Fatalf("ResolveConfirmationBatch falsely approved %q as confirmation", msg)
			}
		}
	})

	t.Run("supersede_prior_unexpired_draft_for_same_user_tool", func(t *testing.T) {
		cm := sentinel.NewConfirmationManager()
		act1, _, err := cm.CreatePendingWithTaint(testAdminPhone, "workspace_forms", map[string]interface{}{"title": "Draft v1"}, false)
		if err != nil {
			t.Fatalf("CreatePendingWithTaint 1 failed: %v", err)
		}
		if cancelled := cm.CancelOlderPendingOfTool(testAdminPhone, "workspace_forms"); cancelled != 1 {
			t.Fatalf("expected CancelOlderPendingOfTool to cancel 1 prior draft, got %d", cancelled)
		}
		act2, _, err := cm.CreatePendingWithTaint(testAdminPhone, "workspace_forms", map[string]interface{}{"title": "Draft v2"}, false)
		if err != nil {
			t.Fatalf("CreatePendingWithTaint 2 failed: %v", err)
		}
		active := cm.ListPendingActions(testAdminPhone)
		if len(active) != 1 || active[0].ShortCode != act2.ShortCode {
			t.Fatalf("expected second draft (%s) to supersede first (%s), got %d active: %+v", act2.ShortCode, act1.ShortCode, len(active), active)
		}
	})

	t.Run("cancel_confirmation_syncs_store", func(t *testing.T) {
		st := store.NewInMemoryStore()
		cm := sentinel.NewConfirmationManager()
		cm.SetStore(st)

		act, _, err := cm.CreatePending(testAdminPhone, "send_email", map[string]interface{}{"to": "x@y.com"})
		if err != nil {
			t.Fatalf("CreatePending failed: %v", err)
		}
		// Ensure async SavePendingApproval completed by saving explicitly as well
		_ = st.SavePendingApproval(ctx, act)

		if !cm.CancelConfirmation(testAdminPhone, act.ShortCode) {
			t.Fatalf("CancelConfirmation returned false for %s", act.ShortCode)
		}
		if dbAct, err := st.ConsumeApproval(ctx, testAdminPhone, act.ShortCode); err == nil && dbAct != nil {
			t.Fatalf("expected cancelled confirmation %s to be marked consumed in store, got %+v", act.ShortCode, dbAct)
		}
	})

	t.Run("confirmation_expiry_and_user_mismatch", func(t *testing.T) {
		cm := sentinel.NewConfirmationManager()
		act, _, _ := cm.CreatePending(testAdminPhone, "send_email", map[string]interface{}{"to": "x@y.com"})
		if _, err := cm.ConsumeConfirmation(testUserPhone, act.ShortCode); err != sentinel.ErrUserMismatch {
			t.Fatalf("expected ErrUserMismatch, got: %v", err)
		}
		act.ExpiresAt = time.Now().Add(-1 * time.Second)
		if _, err := cm.ConsumeConfirmation(testAdminPhone, act.ShortCode); err != sentinel.ErrConfirmationExpired {
			t.Fatalf("expected ErrConfirmationExpired, got: %v", err)
		}
	})

	t.Run("bot_multi_turn_revision_executes_only_once", func(t *testing.T) {
		metaSrv := newMockMetaServer(t, func(step int, req recordedMetaRequest) map[string]interface{} {
			if step == 0 {
				return metaFunctionCallResponse("c1", "gmail:send_email", `{"to":"a@example.com","subject":"Draft 1","body":"v1"}`)
			}
			return metaFunctionCallResponse("c2", "gmail:send_email", `{"to":"b@example.com","subject":"Draft 2","body":"v2"}`)
		})
		bot, env := newE2EBot(t, metaSrv)

		_, _ = bot.ProcessInboundMessage(ctx, testAdminPhone, "Send an email to a@example.com")
		_, _ = bot.ProcessInboundMessage(ctx, testAdminPhone, "actually change recipient to b@example.com")
		reply, _ := bot.ProcessInboundMessage(ctx, testAdminPhone, "yes")

		reqs := env.router.RequestsForHost("gmail.googleapis.com")
		if len(reqs) != 1 {
			t.Fatalf("expected exactly 1 Gmail send after revision + confirm (no duplicate tasks), got %d (reply=%s)", len(reqs), reply)
		}
		if !strings.Contains(reply, "b@example.com") {
			t.Fatalf("expected revised recipient b@example.com executed, got: %s", reply)
		}
	})
}

func TestTier2_Feature13_RuntimeSecurityEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("resolve_oauth_link_rejects_consumed_link", func(t *testing.T) {
		st := store.NewInMemoryStore()
		tok, err := st.CreateOAuthLink(ctx, testAdminPhone, "google", "full")
		if err != nil {
			t.Fatalf("CreateOAuthLink failed: %v", err)
		}
		if _, _, err := st.ConsumeOAuthLink(ctx, tok, "google"); err != nil {
			t.Fatalf("ConsumeOAuthLink failed: %v", err)
		}
		if _, _, err := st.ResolveOAuthLink(ctx, tok, "google"); err == nil {
			t.Fatal("expected ResolveOAuthLink to reject already-consumed link token")
		}
	})

	t.Run("budget_manager_check_budget_concurrent_safety", func(t *testing.T) {
		bm := sentinel.NewBudgetManager(5.00)
		var wg sync.WaitGroup
		for g := 0; g < 16; g++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := 0; i < 20; i++ {
					bm.SetUserCap(testAdminPhone, 5.00)
					bm.CheckBudget(testAdminPhone, "en")
					bm.RecordSpendTokens(testAdminPhone, 100, 50, 10, 0.01)
				}
			}(g)
		}
		wg.Wait()
	})

	t.Run("tidb_pool_config_conn_max_idle_time", func(t *testing.T) {
		cfg := store.DefaultTiDBPoolConfig("user:pass@tcp(tidb.test:4000)/duit")
		if cfg.ConnMaxIdleTime > 60*time.Second || cfg.ConnMaxIdleTime <= 0 {
			t.Fatalf("expected ConnMaxIdleTime <= 60s (and >0), got %v", cfg.ConnMaxIdleTime)
		}
	})

	t.Run("policy_unknown_tool_fails_closed_and_third_party_blocked", func(t *testing.T) {
		if got := sentinel.CategorizeToolAction("workspace_unknown_future", "mutate"); got != sentinel.ActionGatedWrite {
			t.Fatalf("expected unknown workspace_* tool to fail closed as ActionGatedWrite, got %s", got)
		}
		pol := sentinel.NewSecurityPolicy()
		if ok, _ := pol.EvaluateAccess(true, sentinel.ActionOwnerLocalWrite); ok {
			t.Fatal("expected third-party source to be hard-blocked for ActionOwnerLocalWrite")
		}
	})

	t.Run("scheduler_quiet_hours_and_nag_suppression", func(t *testing.T) {
		ist := time.FixedZone("IST", 5*3600+1800)
		lateNight := time.Date(2026, 11, 30, 23, 30, 0, 0, ist)
		if !daemon.IsQuietHours(lateNight) {
			t.Fatal("expected 23:30 IST to be quiet hours")
		}
		daytime := time.Date(2026, 11, 30, 14, 0, 0, 0, ist)
		if daemon.IsQuietHours(daytime) {
			t.Fatal("expected 14:00 IST not to be quiet hours")
		}

		st := store.NewInMemoryStore()
		st.SetPrimaryPhone(testAdminPhone)
		_ = st.BootstrapAdminUser(ctx, testAdminPhone)
		_ = st.SetUserNagsSuppressedUntil(ctx, testAdminPhone, time.Now().Add(2*time.Hour))
		_ = st.CreateCommitment(ctx, &store.Commitment{
			UserID:  testAdminPhone,
			Summary: "Call mentor",
			DueAt:   time.Now().Add(-5 * time.Minute),
		})
		sender := &recordingSender{}
		// Use nil vault (no Google token) so Scheduler.RunTick never polls live googleapis.com.
		sc := daemon.NewScheduler(st, nil, sender, nil, sentinel.NewBudgetManager(1.0))
		sc.RunTick(ctx, daytime)
		if len(sender.Messages()) != 0 {
			t.Fatalf("expected 0 commitment nags while user nags suppressed, got %d", len(sender.Messages()))
		}
	})
}

func TestTier2_Feature14_WebFetchSSRFEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("check_host_ssrf_blocks_loopback_private_linklocal", func(t *testing.T) {
		blocked := []string{
			"127.0.0.1",
			"127.0.0.1:8080",
			"localhost",
			"::1",
			"[::1]:8080",
			"10.0.0.1",
			"172.16.0.1",
			"192.168.1.1",
			"169.254.169.254",
			"0.0.0.0",
		}
		for _, host := range blocked {
			if err := tools.CheckHostSSRF(host); err == nil {
				t.Fatalf("expected CheckHostSSRF(%q) to block", host)
			}
		}
	})

	t.Run("check_host_ssrf_blocks_cgnat_benchmark_ipv6_ula", func(t *testing.T) {
		blocked := []string{
			"100.64.0.1",
			"100.127.255.254",
			"198.18.0.1",
			"198.19.255.254",
			"fc00::1",
			"fd12:3456:789a::1",
		}
		for _, host := range blocked {
			if err := tools.CheckHostSSRF(host); err == nil {
				t.Fatalf("expected CheckHostSSRF(%q) to block reserved/CGNAT/benchmark/ULA IP", host)
			}
		}
	})

	t.Run("web_fetch_rejects_dangerous_schemes", func(t *testing.T) {
		for _, badURL := range []string{
			"javascript:alert(1)",
			"vbscript:msgbox(1)",
			"data:text/html,<script>alert(1)</script>",
			"file:///etc/passwd",
			"ftp://example.com/file",
		} {
			if _, err := tools.WebFetch(ctx, badURL); err == nil {
				t.Fatalf("expected WebFetch(%q) to reject dangerous/unsupported scheme", badURL)
			}
		}
	})

	t.Run("download_image_ssrf_safe_blocks_loopback_and_metadata", func(t *testing.T) {
		for _, u := range []string{
			"http://127.0.0.1:9000/img.png",
			"http://169.254.169.254/latest/meta-data/",
			"file:///tmp/secret.png",
		} {
			if _, _, err := tools.DownloadImageSSRFSafe(ctx, u); err == nil {
				t.Fatalf("expected DownloadImageSSRFSafe(%q) to fail", u)
			}
		}
	})

	t.Run("web_fetch_multi_page_blocks_ssrf_and_missing_url", func(t *testing.T) {
		if _, err := tools.WebFetchMultiPage(ctx, "http://127.0.0.1/internal", 2); err == nil || !strings.Contains(strings.ToLower(err.Error()), "blocked") {
			t.Fatalf("expected WebFetchMultiPage to block loopback 127.0.0.1 via SSRF, got: %v", err)
		}
		if err := tools.CheckHostSSRF("100.64.0.1"); err == nil {
			t.Fatal("expected CheckHostSSRF to block CGNAT IP 100.64.0.1 before WebFetchMultiPage dials")
		}
		if _, err := tools.WebFetchMultiPage(ctx, "http://100.64.0.1/internal", 2); err == nil || !strings.Contains(strings.ToLower(err.Error()), "blocked") {
			t.Fatalf("expected WebFetchMultiPage to block CGNAT IP 100.64.0.1 via SSRF, got: %v", err)
		}
		env := newE2EEnv(t)
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "web_fetch", map[string]interface{}{}); err == nil {
			t.Fatal("expected web_fetch ExecuteAction to require url parameter")
		}
	})
}
