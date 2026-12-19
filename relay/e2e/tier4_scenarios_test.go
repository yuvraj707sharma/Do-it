package e2e

import (
	"context"
	"encoding/base64"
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
	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/session"
	"duit.company/relay/internal/store"
	"duit.company/relay/internal/tools"
)

func TestTier4_Scenario1_FounderCommunitySurveyFormLifecycle(t *testing.T) {
	ctx := context.Background()

	metaSrv := newMockMetaServer(t, func(step int, req recordedMetaRequest) map[string]interface{} {
		if step == 0 {
			return metaFunctionCallResponse("f1", "workspace_forms", `{"action":"create_with_questions","title":"Community Survey v1","questions":["Your Name","   ","Feedback"]}`)
		}
		return metaFunctionCallResponse("f2", "workspace_forms", `{"action":"create_with_questions","title":"Founder Community Survey","description":"2026 Annual Check-in","questions":[{"title":"Full Name","type":"short_answer","required":true},{"title":"Stage","type":"multiple_choice","options":["Pre-seed","Seed","Series A"],"required":true},{"title":"Top Need","type":"paragraph","required":false}]}`)
	})
	bot, env := newE2EBot(t, metaSrv)

	// Step 1: Initial draft
	card1, handled := bot.ProcessInboundMessage(ctx, testAdminPhone, "Create a community survey form")
	if !handled || !strings.Contains(card1, "Community Survey v1") {
		t.Fatalf("expected v1 confirmation card, got: %s", card1)
	}

	// Step 2: Revise before confirming (must supersede v1, NOT execute!)
	card2, _ := bot.ProcessInboundMessage(ctx, testAdminPhone, "actually rename it to Founder Community Survey with stage options")
	if !strings.Contains(card2, "Founder Community Survey") {
		t.Fatalf("expected revised confirmation card, got: %s", card2)
	}
	if len(env.router.RequestsForHost("forms.googleapis.com")) != 0 {
		t.Fatal("expected zero Forms API calls before confirmation")
	}

	// Step 3: Confirm and publish
	reply, _ := bot.ProcessInboundMessage(ctx, testAdminPhone, "yes")
	if !strings.Contains(reply, "resp-form-1") {
		t.Fatalf("expected published responder link, got: %s", reply)
	}
	reqs := env.router.RequestsForHost("forms.googleapis.com")
	if len(reqs) != 3 || !strings.HasSuffix(reqs[2].Path, ":setPublishSettings") {
		t.Fatalf("expected 3-step Forms create -> batchUpdate -> setPublishSettings, got %d", len(reqs))
	}

	// Step 4: Verify Get + ListResponses
	getRes, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_forms", map[string]interface{}{"action": "get", "form_id": "form-1"})
	if err != nil || !strings.Contains(getRes, "isPublished=true") {
		t.Fatalf("expected published form on Get, err=%v res=%s", err, getRes)
	}
	respRes, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_forms", map[string]interface{}{"action": "list_responses", "form_id": "form-1"})
	if err != nil || !strings.Contains(respRes, "alice@example.com") {
		t.Fatalf("expected recorded response, err=%v res=%s", err, respRes)
	}
}

func TestTier4_Scenario2_MultiMessageWhatsAppEditWithoutDuplicateTasks(t *testing.T) {
	ctx := context.Background()

	metaSrv := newMockMetaServer(t, func(step int, req recordedMetaRequest) map[string]interface{} {
		if step == 0 {
			return metaFunctionCallResponse("li1", "post_linkedin_update", `{"text":"Draft post 1"}`)
		}
		return metaFunctionCallResponse("li2", "post_linkedin_update", `{"text":"Shipping DUIT v2 on Moto C Plus!"}`)
	})
	bot, env := newE2EBot(t, metaSrv)

	done := make(chan string, 1)
	var once sync.Once
	lm := session.NewUserLaneManager(40*time.Millisecond, time.Minute, func(ctx context.Context, turn session.CoalescedTurn) {
		r, _ := bot.ProcessInboundMessageExtended(ctx, turn.SenderPhone, turn.Content, nil, turn.QuotedMsgID, turn.QuotedText)
		once.Do(func() { done <- r })
	})
	defer lm.Stop()

	now := time.Now()
	lm.Enqueue(session.InboundTurn{MessageID: "w1", SenderPhone: testAdminPhone, Content: "Post on LinkedIn", Timestamp: now})
	lm.Enqueue(session.InboundTurn{MessageID: "w2", SenderPhone: testAdminPhone, Content: "that DUIT is launching", Timestamp: now.Add(5 * time.Millisecond)})

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for coalesced burst")
	}

	// User edits draft using phrases containing "yes" / "actually" / "all" substrings
	_, _ = bot.ProcessInboundMessage(ctx, testAdminPhone, "yes actually change the text to Shipping DUIT v2 on Moto C Plus!")
	// User confirms final draft
	finalReply, _ := bot.ProcessInboundMessage(ctx, testAdminPhone, "yes")
	if !strings.Contains(finalReply, "urn:li:share:998877") {
		t.Fatalf("expected LinkedIn publish URL, got: %s", finalReply)
	}

	// Verify only 1 post published (userinfo + /rest/posts = 2 requests total)
	liReqs := env.router.RequestsForHost("api.linkedin.com")
	postCount := 0
	for _, r := range liReqs {
		if r.Path == "/rest/posts" || r.Path == "/v2/ugcPosts" {
			postCount++
		}
	}
	if postCount != 1 {
		t.Fatalf("expected exactly 1 LinkedIn post published without duplicates, got %d", postCount)
	}
}

func TestTier4_Scenario3_CrossConnectorEngineeringTriageWorkflow(t *testing.T) {
	ctx := context.Background()
	env := newE2EEnv(t)

	// GitHub /issues returns both a PR object and a real issue
	env.router.Override("api.github.com", func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/issues") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				{"number": 7, "title": "WIP Refactor", "html_url": "https://github.com/duit/relay/pull/7", "pull_request": {"url": "https://api.github.com/repos/duit/relay/pulls/7"}},
				{"number": 8, "title": "Hardening SSRF", "html_url": "https://github.com/duit/relay/issues/8"}
			]`))
			return true
		}
		return false
	})
	env.router.Override("api.notion.com", func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/databases/db-triage" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"db-triage","properties":{"Name":{"type":"title"}}}`))
			return true
		}
		return false
	})

	issuesOut, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "github_action", map[string]interface{}{
		"action": "list_issues", "repo": "duit/relay",
	})
	if err != nil || strings.Contains(issuesOut, "WIP Refactor") || !strings.Contains(issuesOut, "#8 Hardening SSRF") {
		t.Fatalf("GitHub issue triage failed: err=%v out=%s", err, issuesOut)
	}

	notionOut, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "notion_action", map[string]interface{}{
		"action": "create_page", "database_id": "db-triage", "title": "Triage #8 Hardening SSRF",
	})
	if err != nil || !strings.Contains(notionOut, "https://www.notion.so/new-page-1") {
		t.Fatalf("Notion task creation failed: err=%v out=%s", err, notionOut)
	}

	slackOut, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "slack_action", map[string]interface{}{
		"action": "post_message", "channel": "#eng", "text": "Triaged #8 -> " + notionOut,
	})
	if err != nil || !strings.Contains(slackOut, "C01ENG") {
		t.Fatalf("Slack #eng notification failed: err=%v out=%s", err, slackOut)
	}
}

func TestTier4_Scenario4_ResearchFetchToWorkspacePublishingPipeline(t *testing.T) {
	ctx := context.Background()
	env := newE2EEnv(t)

	if err := tools.CheckHostSSRF("8.8.8.8"); err != nil {
		t.Fatalf("public host check failed: %v", err)
	}
	webChunk := tools.WrapUntrustedWeb("Title: Benchmark Report\nContent: Latency improved by 45%.")
	if !strings.Contains(webChunk, "<untrusted_web>") {
		t.Fatal("expected <untrusted_web> delimiter")
	}

	docRes, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_docs", map[string]interface{}{
		"action": "create", "title": "Benchmark Summary", "text": "Latency improved by 45%.",
	})
	if err != nil || !strings.Contains(docRes, "doc-1") {
		t.Fatalf("docs create failed: err=%v res=%s", err, docRes)
	}

	sheetRes, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_sheets", map[string]interface{}{
		"action":     "create",
		"title":      "Benchmark Tracker",
		"sheet_name": "Results",
		"headers":    []interface{}{"Metric", "Gain"},
		"rows":       []interface{}{[]interface{}{"Latency", "45%"}},
	})
	if err != nil || !strings.Contains(sheetRes, "sheet-1") {
		t.Fatalf("sheets create failed: err=%v res=%s", err, sheetRes)
	}

	shareRes, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_drive", map[string]interface{}{
		"action": "share_file", "file_id": "doc-1", "email": "team@example.com", "role": "reader",
	})
	if err != nil || !strings.Contains(shareRes, "team@example.com") {
		t.Fatalf("drive share failed: err=%v res=%s", err, shareRes)
	}
}

func TestTier4_Scenario5_WorkspaceAutomationAndOutreach(t *testing.T) {
	ctx := context.Background()
	env := newE2EEnv(t)

	// 1. Removed scopes must stay unavailable in production
	for _, removed := range []string{"workspace_apps_script", "workspace_contacts"} {
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, removed, map[string]interface{}{"action": "list"}); err == nil {
			t.Fatalf("expected removed scope %s to be rejected", removed)
		}
	}

	// 2. Calendar invite
	if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "create_calendar_event", map[string]interface{}{
		"title": "Automation Kickoff", "start_time": "2026-12-03 11:00", "end_time": "2026-12-03 11:45", "description": "Review automation workflow",
	}); err != nil {
		t.Fatalf("create_calendar_event failed: %v", err)
	}

	// 3. Gmail UTF-8 sanitized follow-up
	if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "send_email", map[string]interface{}{
		"to": "aarav@example.com", "subject": "Kickoff 🚀 Notes", "body": "Workflow ready.",
	}); err != nil {
		t.Fatalf("send_email failed: %v", err)
	}

	// 4. Tasks create
	if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_tasks", map[string]interface{}{
		"action": "create", "title": "Verify trigger logs", "due": "2026-12-04 09:00",
	}); err != nil {
		t.Fatalf("tasks create failed: %v", err)
	}
}

func TestTier4_Scenario6_OAuthGatewayAdminSecurityGauntlet(t *testing.T) {
	ctx := context.Background()

	// 1. Config LoadFromEnv in isolated dir
	origDir, _ := os.Getwd()
	_ = os.Chdir(t.TempDir())
	t.Cleanup(func() { _ = os.Chdir(origDir) })
	t.Setenv("SESSION_ENCRYPTION_KEY", testEncKey)
	t.Setenv("GATEWAY_SHARED_SECRET", testGatewayKey)
	cfg, err := config.LoadFromEnv()
	if err != nil {
		t.Fatalf("LoadFromEnv failed: %v", err)
	}
	cfg.AdminDashboardSecret = testAdminSecret

	// 2. Admin CSRF + login + approve
	st := store.NewInMemoryStore()
	st.SetPrimaryPhone(testAdminPhone)
	_ = st.BootstrapAdminUser(ctx, testAdminPhone)
	_, _, _ = st.UpsertWaitlistUser(ctx, testUserPhone, "Gauntlet User", "g@example.com", "Eng", "web_form")
	h := admin.NewAdminHandler(cfg, st, session.NewDefaultBotSession(nil, nil, st))

	evilReq := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader("secret="+testAdminSecret))
	evilReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	evilReq.Header.Set("Origin", "https://phish.example.com")
	evilRec := httptest.NewRecorder()
	h.ServeHTTP(evilRec, evilReq)
	if evilRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on evil Origin CSRF, got %d", evilRec.Code)
	}

	form := url.Values{"secret": {testAdminSecret}}
	okLogin := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
	okLogin.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okLogin)
	cookie := okRec.Result().Cookies()[0]

	appReq := httptest.NewRequest(http.MethodPost, "/admin/api/approve", strings.NewReader(`{"phone":"`+testUserPhone+`"}`))
	appReq.Header.Set("Content-Type", "application/json")
	appReq.AddCookie(cookie)
	appRec := httptest.NewRecorder()
	h.ServeHTTP(appRec, appReq)
	if appRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on authenticated admin approve, got %d", appRec.Code)
	}

	// 3. Consumed OAuth link rejection in store
	linkTok, _ := st.CreateOAuthLink(ctx, testUserPhone, "google", "full")
	_, _, _ = st.ConsumeOAuthLink(ctx, linkTok, "google")
	if _, _, err := st.ResolveOAuthLink(ctx, linkTok, "google"); err == nil {
		t.Fatal("expected consumed OAuth link to be rejected by ResolveOAuthLink")
	}

	// 4. Subprocess gateway & OAuth callback error handling
	baseURL := startRelaySubprocess(t, nil)
	badGw, _ := http.NewRequest(http.MethodPost, baseURL+"/internal/inbound", strings.NewReader(`{"content":"hi"}`))
	badGw.Header.Set(bridge.HeaderGatewaySecret, "bad")
	badResp, err := http.DefaultClient.Do(badGw)
	if err != nil || badResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad gateway secret, err=%v resp=%+v", err, badResp)
	}
	_ = badResp.Body.Close()

	errCb, err := http.Get(baseURL + "/auth/slack/callback?error=access_denied")
	if err != nil || errCb.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected graceful 400 on OAuth callback error, err=%v resp=%+v", err, errCb)
	}
	_ = errCb.Body.Close()
}

func TestTier4_Scenario7_SSRFInjectionConfirmationDefenseInDepth(t *testing.T) {
	ctx := context.Background()
	env := newE2EEnv(t)

	// 1. SSRF CGNAT & Metadata + javascript: URI blocked
	for _, host := range []string{"100.64.0.1", "198.18.0.1", "169.254.169.254", "fc00::1"} {
		if err := tools.CheckHostSSRF(host); err == nil {
			t.Fatalf("expected SSRF block for %s", host)
		}
	}
	if _, err := tools.WebFetch(ctx, "javascript:alert(document.cookie)"); err == nil {
		t.Fatal("expected javascript: URI blocked")
	}

	// 2. GitHub path traversal blocked before HTTP
	if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "github_action", map[string]interface{}{
		"action": "list_issues", "repo": "org/..",
	}); err == nil {
		t.Fatal("expected .. repo traversal rejected")
	}

	// 3. Drive q escaping
	if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_drive", map[string]interface{}{
		"action": "search", "query": `evil' or name contains 'secret`,
	}); err != nil {
		t.Fatalf("drive search failed: %v", err)
	}

	// 4. Gmail CRLF header injection scrubbed
	if _, err := env.mgr.SendEmail(ctx, testAdminPhone, "ok@example.com\r\nBcc: spy@evil.com", "Test\r\nCc: spy@evil.com", "Body"); err != nil {
		t.Fatalf("SendEmail failed: %v", err)
	}
	gReqs := env.router.RequestsForHost("gmail.googleapis.com")
	var rawObj struct {
		Raw string `json:"raw"`
	}
	_ = json.Unmarshal([]byte(gReqs[0].Body), &rawObj)
	decoded, err := base64.RawURLEncoding.DecodeString(rawObj.Raw)
	if err != nil {
		decoded, _ = base64.URLEncoding.DecodeString(rawObj.Raw)
	}
	headers := strings.SplitN(string(decoded), "\r\n\r\n", 2)[0]
	if strings.Contains(headers, "\nBcc:") || strings.Contains(headers, "\nCc:") {
		t.Fatalf("header injection succeeded:\n%s", headers)
	}

	// 5. SecurityPolicy & unknown workspace fail-closed
	if sentinel.CategorizeToolAction("workspace_future", "delete_all") != sentinel.ActionGatedWrite {
		t.Fatal("expected unknown workspace_* tool to fail closed")
	}
	if ok, _ := sentinel.NewSecurityPolicy().EvaluateAccess(true, sentinel.ActionGatedWrite); ok {
		t.Fatal("expected third-party gated write hard-blocked")
	}
}
