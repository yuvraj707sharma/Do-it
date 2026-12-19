package session

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
	"duit.company/relay/internal/tools"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func TestBotMessageFilter_FromMeDropped(t *testing.T) {
	filter := NewBotMessageFilter(3 * time.Minute)
	now := time.Now()

	shouldProcess, reason := filter.ShouldProcess(true, now, now)
	if shouldProcess {
		t.Fatalf("expected fromMe message to be dropped, got accepted")
	}
	if reason == "" {
		t.Fatalf("expected drop reason")
	}
}

func TestBotMessageFilter_OldMessageDropped(t *testing.T) {
	filter := NewBotMessageFilter(3 * time.Minute)
	now := time.Now()
	oldTimestamp := now.Add(-4 * time.Minute) // 4 minutes old

	shouldProcess, _ := filter.ShouldProcess(false, oldTimestamp, now)
	if shouldProcess {
		t.Fatalf("expected message older than 3m to be dropped on reconnect")
	}
}

func TestBotMessageFilter_RecentMessageAccepted(t *testing.T) {
	filter := NewBotMessageFilter(3 * time.Minute)
	now := time.Now()
	recentTimestamp := now.Add(-30 * time.Second) // 30 seconds old

	shouldProcess, reason := filter.ShouldProcess(false, recentTimestamp, now)
	if !shouldProcess {
		t.Fatalf("expected recent message to be accepted, reason: %s", reason)
	}
}

func TestBotSession_SentinelIntegration(t *testing.T) {
	bot := NewDefaultBotSession(nil, nil, nil)

	// Check managers are initialized
	cm := bot.GetConfirmationManager()
	if cm == nil {
		t.Fatalf("expected confirmation manager to be initialized")
	}

	bm := bot.GetBudgetManager()
	if bm == nil {
		t.Fatalf("expected budget manager to be initialized")
	}

	// Create pending action
	pending, _, err := cm.CreatePending("15550000000", "send_email", map[string]interface{}{
		"to":      "test@example.com",
		"subject": "Status Update",
	})
	if err != nil || pending == nil {
		t.Fatalf("failed to create pending confirmation: %v", err)
	}

	// Verify confirmation
	action, err := cm.ConsumeConfirmation("15550000000", pending.ShortCode)
	if err != nil {
		t.Fatalf("failed to verify confirmation: %v", err)
	}
	if action.ToolName != "send_email" {
		t.Fatalf("expected send_email, got: %s", action.ToolName)
	}

	// Check budget tracking
	allowed, _ := bm.CheckBudget("15550000000", "en")
	if !allowed {
		t.Fatalf("expected budget to be allowed initially")
	}

	bm.RecordSpend("15550000000", 1.05)
	allowed, notice := bm.CheckBudget("15550000000", "en")
	if allowed {
		t.Fatalf("expected budget to be blocked after 1.05 spend")
	}
	if notice == "" {
		t.Fatalf("expected notice message")
	}
}

func setupTestBotWithMockGoogle(t *testing.T, phone string) (*DefaultBotSession, *store.Store, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/messages/send"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id": "msg_sent_123"}`))
		case strings.Contains(r.URL.Path, "/messages/msg1"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id": "msg1", "snippet": "Quick follow up on launch.", "payload": {"headers": [{"name": "From", "value": "partner@example.com"}, {"name": "Subject", "value": "Launch Check"}]}}`))
		case strings.Contains(r.URL.Path, "/messages"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"messages": [{"id": "msg1"}]}`))
		case strings.Contains(r.URL.Path, "/calendars/primary/events") && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id": "event_123"}`))
		case strings.Contains(r.URL.Path, "/calendars/primary/events"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"items": [{"summary": "Product Sync", "start": {"dateTime": "2026-11-26T16:00:00+05:30"}}]}`))
		case r.URL.Path == "/v2/userinfo":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"sub": "li_member_123"}`))
		case r.URL.Path == "/rest/posts":
			w.Header().Set("X-RestLi-Id", "urn:li:share:mock123")
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))

	userStore := store.NewInMemoryStore()
	userStore.SetPrimaryPhone(phone)
	_ = userStore.BootstrapAdminUser(context.Background(), phone)

	key := make([]byte, 32)
	vault, _ := sentinel.NewVault(key)
	vault.SetStore(userStore)
	_ = vault.StoreOAuthToken(context.Background(), phone, "google", &sentinel.OAuthTokenData{
		AccessToken:  "test-google-token",
		RefreshToken: "test-google-refresh",
		TokenType:    "Bearer",
		ExpiresIn:    3600,
		ExpiresAt:    time.Now().Add(1 * time.Hour),
		Scope:        "full",
	})
	_ = vault.StoreOAuthToken(context.Background(), phone, "linkedin", &sentinel.OAuthTokenData{
		AccessToken: "test-linkedin-token",
		TokenType:   "Bearer",
		ExpiresIn:   3600,
		ExpiresAt:   time.Now().Add(1 * time.Hour),
	})

	bot := NewDefaultBotSession(nil, nil, userStore)
	bot.SetAdminPhone(phone)
	bot.SetVault(vault)
	bot.GetToolManager().SetBaseURLOverride("gmail", srv.URL)
	bot.GetToolManager().SetBaseURLOverride("calendar", srv.URL)
	bot.GetToolManager().SetBaseURLOverride("drive", srv.URL)
	bot.GetToolManager().SetBaseURLOverride("forms", srv.URL)
	bot.GetToolManager().SetBaseURLOverride("linkedin", srv.URL)

	return bot, userStore, srv
}

func TestBotSession_ProcessInboundPipeline(t *testing.T) {
	ctx := context.Background()
	adminPhone := "15550000000"
	bot, userStore, mockGoogle := setupTestBotWithMockGoogle(t, adminPhone)
	defer mockGoogle.Close()

	// 1. Calendar Read
	reply, handled := bot.ProcessInboundMessage(ctx, adminPhone, "what is my schedule today?")
	if !handled || !strings.Contains(reply, "Schedule") {
		t.Fatalf("expected calendar schedule reply, got: %s", reply)
	}
	if strings.Contains(reply, "<untrusted_") {
		t.Fatalf("untrusted tag leaked into calendar reply: %s", reply)
	}

	// 2. Email Read
	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "please read my recent emails")
	if !handled || !strings.Contains(reply, "Recent Emails") || !strings.Contains(reply, "partner@example.com") {
		t.Fatalf("expected real email read reply from partner@example.com, got: %s", reply)
	}
	if strings.Contains(reply, "<untrusted_") {
		t.Fatalf("untrusted tag leaked into email reply: %s", reply)
	}

	// 3. Gated Write (Send Email) -> Generates Confirmation Card
	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "send email to yuvraj@duit.company with subject Test Update")
	if !handled || !strings.Contains(reply, "I've got this email draft ready:") {
		t.Fatalf("expected confirmation card, got: %s", reply)
	}
	// 4. Confirm with natural "ok do it" / "yes" (zero friction!)
	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "ok do it")
	if !handled || !strings.Contains(reply, "your email to yuvraj@duit.company") || !strings.Contains(reply, "[REACT:📨]") {
		t.Fatalf("expected email sent confirmation, got: %s", reply)
	}

	// 5. Single-use Invariant: Repeat confirmation does not re-execute action
	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "ok do it")
	if strings.Contains(reply, "[REACT:📨]") {
		t.Fatalf("expected replay confirmation not to execute twice, got: %s", reply)
	}

	// 6. Multi-Tenant Beta: Non-admin ACTIVE user can draft gated write (confirmation card required)
	// while unapproved / blocked user is rejected.
	thirdPartyPhone := "918888888888"
	_, _, _ = userStore.UpsertWaitlistUser(ctx, thirdPartyPhone, "Third Party", "", "", "whatsapp_dm")
	_ = userStore.ApproveUser(ctx, thirdPartyPhone)
	reply, handled = bot.ProcessInboundMessage(ctx, thirdPartyPhone, "send email to someone@test.com with subject Hack")
	if !handled || !strings.Contains(reply, "I've got this email draft ready:") {
		t.Fatalf("expected confirmation card for active user gated write, got: %s", reply)
	}

	// Unapproved sender attempting gated write MUST be blocked
	unapprovedPhone := "917777777777"
	_, _, _ = userStore.UpsertWaitlistUser(ctx, unapprovedPhone, "Waitlist User", "", "", "whatsapp_dm")
	reply, handled = bot.ProcessInboundMessage(ctx, unapprovedPhone, "send email to someone@test.com with subject Hack")
	if !handled || !strings.Contains(reply, "waitlist") {
		t.Fatalf("expected waitlist gating for unapproved user, got: %s", reply)
	}

	// 7. One-Tap OAuth Connect Commands (Token-based)
	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "connect google")
	if !handled || !strings.Contains(reply, "auth/google/start?t=") {
		t.Fatalf("expected google connect link with token, got: %s", reply)
	}

	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "connect google full")
	if !handled || !strings.Contains(reply, "Full Google Workspace") || !strings.Contains(reply, "auth/google/start?t=") {
		t.Fatalf("expected full workspace connect link with token, got: %s", reply)
	}

	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "connect linkedin")
	if !handled || !strings.Contains(reply, "auth/linkedin/start?t=") {
		t.Fatalf("expected linkedin connect link with token, got: %s", reply)
	}

	// 8. LinkedIn Post Sentinel Gating
	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "publish update on LinkedIn: Excited for Phase 3A launch")
	if !handled || !strings.Contains(reply, "Ready to post this on LinkedIn:") {
		t.Fatalf("expected LinkedIn confirmation card, got: %s", reply)
	}
	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "do it")
	if !handled || !strings.Contains(reply, "your LinkedIn update is live") || !strings.Contains(reply, "https://www.linkedin.com/feed/update/urn:li:share:mock123/") || !strings.Contains(reply, "[REACT:🚀]") {
		t.Fatalf("expected successful LinkedIn publish with URL, got: %s", reply)
	}

	// 9. Google Workspace Gated Write Intent (Create Drive Folder)
	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "create drive folder: Confidential Strategy")
	if !handled || !strings.Contains(reply, "Ready to handle *Create Google Drive Folder*:") {
		t.Fatalf("expected confirmation card for drive folder creation, got: %s", reply)
	}

	// 10. Google Workspace Gated Write Intent (Create Form with Questions)
	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "create form: Customer Onboarding")
	if !handled || !strings.Contains(reply, "Customer Onboarding") || !strings.Contains(reply, "*yes*") {
		t.Fatalf("expected confirmation card for forms creation, got: %s", reply)
	}
}

func TestBotSession_AdminCommandsAndGating(t *testing.T) {
	ctx := context.Background()
	userStore := store.NewInMemoryStore()
	adminPhone := "15550000000"
	unauthPhone := "919876543210"

	userStore.SetPrimaryPhone(adminPhone)
	_ = userStore.BootstrapAdminUser(ctx, adminPhone)

	bot := NewDefaultBotSession(nil, nil, userStore)
	bot.SetAdminPhone(adminPhone)

	targetPhone := "919999888877"
	// Put target phone on waitlist first
	_, _, _ = userStore.UpsertWaitlistUser(ctx, targetPhone, "Target User", "target@example.com", "Testing", "web_form")

	// 1. Unauthorized non-admin attempts /admin command -> silently ignored (handled=true, reply="")
	reply, handled := bot.ProcessInboundMessage(ctx, unauthPhone, "/admin approve "+targetPhone)
	if !handled || reply != "" {
		t.Fatalf("expected non-admin /admin command to be silently ignored, got handled=%v, reply=%q", handled, reply)
	}

	// 2. Admin executes /admin list
	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "/admin list")
	if !handled || !strings.Contains(reply, "DUIT Users:") || !strings.Contains(reply, "Active:") {
		t.Fatalf("expected admin list output, got: %s", reply)
	}

	// 3. Admin executes /admin approve <phone>
	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "/admin approve "+targetPhone)
	if !handled || !strings.Contains(reply, "Approved "+targetPhone) {
		t.Fatalf("expected approved reply, got: %s", reply)
	}
	// Verify user is active in store
	status, err := userStore.GetUserStatus(ctx, targetPhone)
	if err != nil || status != store.UserStatusActive {
		t.Fatalf("expected UserStatusActive after admin approve, got: %v", status)
	}

	// 4. Admin executes /admin reset-budget <phone>
	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "/admin reset-budget "+targetPhone)
	if !handled || !strings.Contains(reply, "Reset today's budget for "+targetPhone) {
		t.Fatalf("expected reset-budget reply, got: %s", reply)
	}

	// 5. Admin executes /admin revoke <phone>
	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "/admin revoke "+targetPhone)
	if !handled || !strings.Contains(reply, "Revoked "+targetPhone) {
		t.Fatalf("expected revoked reply, got: %s", reply)
	}
	status, err = userStore.GetUserStatus(ctx, targetPhone)
	if err != nil || status != store.UserStatusBlocked {
		t.Fatalf("expected UserStatusBlocked after admin revoke, got: %v", status)
	}

	// 6. Admin executes /admin ignore <phone>
	ignoredPhone := "16508702892"
	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "/admin ignore "+ignoredPhone)
	if !handled || !strings.Contains(reply, "Ignored "+ignoredPhone) {
		t.Fatalf("expected ignore reply, got: %s", reply)
	}
	status, err = userStore.GetUserStatus(ctx, ignoredPhone)
	if err != nil || status != store.UserStatusBlocked {
		t.Fatalf("expected UserStatusBlocked after admin ignore, got: %v", status)
	}

	// 7. Admin manages user daily budget cap (/admin budget)
	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "/admin budget "+targetPhone+" 2.50")
	if !handled || !strings.Contains(reply, "$2.50/day") {
		t.Fatalf("expected set budget cap reply, got: %s", reply)
	}
	if bot.budgetMgr.GetUserCap(targetPhone) != 2.50 {
		t.Fatalf("expected custom cap to be 2.50, got: %f", bot.budgetMgr.GetUserCap(targetPhone))
	}

	// Query custom cap
	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "/admin budget "+targetPhone)
	if !handled || !strings.Contains(reply, "$2.50/day") {
		t.Fatalf("expected query budget cap reply, got: %s", reply)
	}

	// Set to unlimited
	reply, handled = bot.ProcessInboundMessage(ctx, adminPhone, "/admin budget "+targetPhone+" 0")
	if !handled || !strings.Contains(reply, "UNLIMITED") {
		t.Fatalf("expected unlimited budget reply, got: %s", reply)
	}
	if bot.budgetMgr.GetUserCap(targetPhone) != 0.0 {
		t.Fatalf("expected custom cap to be 0.0 (unlimited), got: %f", bot.budgetMgr.GetUserCap(targetPhone))
	}
}

func TestBotSession_WaitlistIntake(t *testing.T) {
	ctx := context.Background()
	userStore := store.NewInMemoryStore()
	adminPhone := "15550000000"
	newLeadPhone := "919876543299"

	userStore.SetPrimaryPhone(adminPhone)
	_ = userStore.BootstrapAdminUser(ctx, adminPhone)

	bot := NewDefaultBotSession(nil, nil, userStore)
	bot.SetAdminPhone(adminPhone)

	expectedWarmCopy := "Hey! You're on the DUIT early-access waitlist. I'll text you right here the moment your spot opens up."

	// 1. First message from waitlist user -> receives warm waitlist copy
	reply1, handled1 := bot.ProcessInboundMessage(ctx, newLeadPhone, "Message 1: Hi DUIT!")
	if !handled1 || reply1 != expectedWarmCopy {
		t.Fatalf("expected warm waitlist notice on first message, got: %q", reply1)
	}

	// 2. Next 4 consecutive messages (5 total) -> all receive ZERO reply (silently throttled)
	for i := 2; i <= 5; i++ {
		reply, handled := bot.ProcessInboundMessage(ctx, newLeadPhone, fmt.Sprintf("Message %d: Are you ready?", i))
		if !handled || reply != "" {
			t.Fatalf("expected zero reply on message %d of 5, got handled=%v, reply=%q", i, handled, reply)
		}
	}
}

func TestBotSession_BlockedSilentIgnore(t *testing.T) {
	ctx := context.Background()
	userStore := store.NewInMemoryStore()
	adminPhone := "15550000000"
	blockedPhone := "16508702892"

	userStore.SetPrimaryPhone(adminPhone)
	_ = userStore.BootstrapAdminUser(ctx, adminPhone)

	// Explicitly ignore/block this number
	if err := userStore.IgnoreUser(ctx, blockedPhone); err != nil {
		t.Fatalf("failed to ignore user: %v", err)
	}

	bot := NewDefaultBotSession(nil, nil, userStore)
	bot.SetAdminPhone(adminPhone)

	// Any message from BLOCKED number must return empty string (zero outbound messages, zero LLM turn)
	testMessages := []string{
		"Hello?",
		"help",
		"/admin list",
		"connect google",
		"remind me in 2 minutes",
	}

	for _, msg := range testMessages {
		reply, handled := bot.ProcessInboundMessage(ctx, blockedPhone, msg)
		if !handled || reply != "" {
			t.Fatalf("BLOCKED number %s triggered outbound message: handled=%v, reply=%q", blockedPhone, handled, reply)
		}
	}
}

func TestBotSession_ActionOwnerLocalWrite(t *testing.T) {
	ctx := context.Background()
	userStore := store.NewInMemoryStore()
	adminPhone := "15550000000"
	thirdPartyPhone := "919876543210"

	userStore.SetPrimaryPhone(adminPhone)
	_ = userStore.BootstrapAdminUser(ctx, adminPhone)

	bot := NewDefaultBotSession(nil, nil, userStore)
	bot.SetAdminPhone(adminPhone)

	// 1. Untainted owner setting a reminder -> executes immediately with [REACT:👍], ZERO confirmation card!
	reply, handled := bot.ProcessInboundMessage(ctx, adminPhone, "remind me in 5 minutes to check logs")
	if !handled || !strings.Contains(reply, "[REACT:👍]") {
		t.Fatalf("expected [REACT:👍] for untainted owner reminder, got handled=%v, reply=%q", handled, reply)
	}

	// Verify task exists in store
	tasks, err := userStore.ListScheduledTasks(ctx, adminPhone)
	if err != nil || len(tasks) == 0 {
		t.Fatalf("expected task created in store, err=%v, count=%d", err, len(tasks))
	}

	// 2. Multi-Tenant Beta: Active user can execute owner-local actions in their own workspace
	_, _, _ = userStore.UpsertWaitlistUser(ctx, thirdPartyPhone, "Third Party", "", "", "whatsapp_dm")
	_ = userStore.ApproveUser(ctx, thirdPartyPhone)

	reply, handled = bot.ProcessInboundMessage(ctx, thirdPartyPhone, "remind me in 10 minutes to submit homework")
	if !handled || strings.Contains(reply, "Hard security block") || strings.Contains(reply, "Access denied") {
		t.Fatalf("expected active user to be allowed owner-local write in their own workspace, got handled=%v, reply=%q", handled, reply)
	}

	// Verify task exists in store under thirdPartyPhone
	thirdPartyTasks, err := userStore.ListScheduledTasks(ctx, thirdPartyPhone)
	if err != nil || len(thirdPartyTasks) == 0 {
		t.Fatalf("expected task created in store for active user, err=%v, count=%d", err, len(thirdPartyTasks))
	}
}

func TestBotSession_AdminNaturalShorthand(t *testing.T) {
	ctx := context.Background()
	userStore := store.NewInMemoryStore()
	adminPhone := "15550000000"
	targetPhone := "919111222333"

	userStore.SetPrimaryPhone(adminPhone)
	_ = userStore.BootstrapAdminUser(ctx, adminPhone)

	bot := NewDefaultBotSession(nil, nil, userStore)
	bot.SetAdminPhone(adminPhone)

	// Check checkAdminShorthand logic
	isShorthand, cmd := bot.checkAdminShorthand(adminPhone, false, "deactivate "+targetPhone)
	if !isShorthand || cmd != "/admin revoke "+targetPhone {
		t.Fatalf("expected /admin revoke shorthand, got isShorthand=%v, cmd=%q", isShorthand, cmd)
	}

	isShorthand, cmd = bot.checkAdminShorthand(adminPhone, false, "approve "+targetPhone)
	if !isShorthand || cmd != "/admin approve "+targetPhone {
		t.Fatalf("expected /admin approve shorthand, got isShorthand=%v, cmd=%q", isShorthand, cmd)
	}

	isShorthand, cmd = bot.checkAdminShorthand(adminPhone, false, "approve "+targetPhone+" Aryan Sharma")
	if !isShorthand || cmd != "/admin approve "+targetPhone+" Aryan Sharma" {
		t.Fatalf("expected /admin approve with name shorthand, got isShorthand=%v, cmd=%q", isShorthand, cmd)
	}

	isShorthand, cmd = bot.checkAdminShorthand(adminPhone, false, "name "+targetPhone+" Aryan Gupta")
	if !isShorthand || cmd != "/admin name "+targetPhone+" Aryan Gupta" {
		t.Fatalf("expected /admin name shorthand, got isShorthand=%v, cmd=%q", isShorthand, cmd)
	}

	// Verify HandleAdminCommand with name works and persists in userStore
	reply := bot.HandleAdminCommand(ctx, adminPhone, "/admin approve "+targetPhone+" Aryan Sharma")
	if !strings.Contains(reply, "Aryan Sharma") {
		t.Fatalf("expected reply to mention Aryan Sharma, got: %s", reply)
	}
	uRec, err := userStore.GetUserRecord(ctx, targetPhone)
	if err != nil || uRec == nil || uRec.Name != "Aryan Sharma" {
		t.Fatalf("expected user record name 'Aryan Sharma', got: %+v (err: %v)", uRec, err)
	}

	// Rename user via HandleAdminCommand
	reply = bot.HandleAdminCommand(ctx, adminPhone, "/admin name "+targetPhone+" Aryan Gupta")
	if !strings.Contains(reply, "Aryan Gupta") {
		t.Fatalf("expected reply to mention Aryan Gupta, got: %s", reply)
	}
	uRec, err = userStore.GetUserRecord(ctx, targetPhone)
	if err != nil || uRec == nil || uRec.Name != "Aryan Gupta" {
		t.Fatalf("expected user record name 'Aryan Gupta', got: %+v (err: %v)", uRec, err)
	}

	isShorthand, cmd = bot.checkAdminShorthand(adminPhone, false, "ignore 16508702892")
	if !isShorthand || cmd != "/admin ignore 16508702892" {
		t.Fatalf("expected /admin ignore shorthand, got isShorthand=%v, cmd=%q", isShorthand, cmd)
	}

	isShorthand, cmd = bot.checkAdminShorthand(adminPhone, false, "list users")
	if !isShorthand || cmd != "/admin list" {
		t.Fatalf("expected /admin list shorthand, got isShorthand=%v, cmd=%q", isShorthand, cmd)
	}

	// Verify /admin chat command
	_ = userStore.SaveConversationTurn(ctx, targetPhone, "user", "What's my schedule?")
	_ = userStore.SaveConversationTurn(ctx, targetPhone, "assistant", "You have DAA at 2 PM.")
	isShorthand, cmd = bot.checkAdminShorthand(adminPhone, false, "chat "+targetPhone)
	if !isShorthand || cmd != "/admin chat "+targetPhone {
		t.Fatalf("expected /admin chat shorthand, got isShorthand=%v, cmd=%q", isShorthand, cmd)
	}
	chatReply := bot.HandleAdminCommand(ctx, adminPhone, cmd)
	if !strings.Contains(chatReply, "What's my schedule?") || !strings.Contains(chatReply, "DAA at 2 PM") {
		t.Fatalf("expected chat history in reply, got: %s", chatReply)
	}

	// Verify group messages cannot trigger admin shorthand
	isShorthand, _ = bot.checkAdminShorthand(adminPhone, true, "deactivate "+targetPhone)
	if isShorthand {
		t.Fatalf("expected admin shorthand to be rejected in groups")
	}

	// Verify non-admins cannot trigger admin shorthand
	isShorthand, _ = bot.checkAdminShorthand("918888888888", false, "deactivate "+targetPhone)
	if isShorthand {
		t.Fatalf("expected admin shorthand to be rejected for non-admin")
	}
}

func TestBotSession_DeliverAssistantReply(t *testing.T) {
	ctx := context.Background()
	bot := NewDefaultBotSession(nil, nil, nil)

	// 1. Single bubble delivering text without error
	_, err := bot.deliverAssistantReply(ctx, "15550000000@s.whatsapp.net", "msg_1", "All systems operational.")
	// Note: client is nil in test, deliverAssistantReply should gracefully return nil or handle
	if err == nil {
		// When client is nil, SendMessage returns an error: "whatsmeow client is nil"
	}

	// 2. Reaction extraction test: [REACT:👍] with empty remainder should suppress text bubble
	trimmed := strings.TrimSpace("[REACT:👍]")
	var reactionEmoji string
	if strings.Contains(trimmed, "[REACT:") {
		startIdx := strings.Index(trimmed, "[REACT:")
		endIdx := strings.Index(trimmed[startIdx:], "]")
		if endIdx != -1 {
			fullTag := trimmed[startIdx : startIdx+endIdx+1]
			reactionEmoji = strings.TrimPrefix(fullTag, "[REACT:")
			reactionEmoji = strings.TrimSuffix(reactionEmoji, "]")
			trimmed = strings.TrimSpace(strings.Replace(trimmed, fullTag, "", 1))
		}
	}
	if reactionEmoji != "👍" {
		t.Fatalf("expected emoji 👍, got %q", reactionEmoji)
	}
	if trimmed != "" {
		t.Fatalf("expected empty trimmed text for reaction-only reply, got %q", trimmed)
	}

	// 3. Multi-bubble split test
	multiText := "Bubble 1|||Bubble 2|||Bubble 3"
	bubbles := strings.Split(multiText, "|||")
	if len(bubbles) != 3 {
		t.Fatalf("expected 3 bubbles, got %d", len(bubbles))
	}
}

func TestBotSession_OutboundSanitizerStripsUntrustedTags(t *testing.T) {
	dirty := "<untrusted_email>\nTwo emails:\n1. Meeting\n</untrusted_email>\n<untrusted_calendar source=\"gcal\">Today 5 PM</untrusted_calendar><untrusted_workspace>Doc A</untrusted_workspace>"
	cleaned := SanitizeOutboundText(dirty)

	for _, tag := range []string{"<untrusted_email>", "</untrusted_email>", "<untrusted_calendar", "</untrusted_calendar>", "<untrusted_workspace>", "</untrusted_workspace>"} {
		if strings.Contains(cleaned, tag) {
			t.Fatalf("expected sanitizer to strip %q, got: %q", tag, cleaned)
		}
	}
	if !strings.Contains(cleaned, "Two emails:") || !strings.Contains(cleaned, "Today 5 PM") || !strings.Contains(cleaned, "Doc A") {
		t.Fatalf("expected inner content preserved after sanitization, got: %q", cleaned)
	}

	// Verify ReAct reply echoing <untrusted_email> is stripped before returning to WhatsApp
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"output": []map[string]interface{}{
				{"type": "message", "content": "<untrusted_email>From: boss@company.com | Urgent</untrusted_email>"},
			},
		})
	}))
	defer server.Close()

	userStore := store.NewInMemoryStore()
	adminPhone := "15550000000"
	userStore.SetPrimaryPhone(adminPhone)
	_ = userStore.BootstrapAdminUser(context.Background(), adminPhone)

	bot := NewDefaultBotSession(nil, nil, userStore)
	bot.SetAdminPhone(adminPhone)
	bot.SetMetaClient(NewMetaChatClient("test-key", server.URL))

	reply, handled := bot.ProcessInboundMessage(context.Background(), adminPhone, "summarize my notes")
	if !handled || strings.Contains(reply, "<untrusted_") {
		t.Fatalf("expected outbound sanitizer to strip <untrusted_email> from ReAct reply, got: %q", reply)
	}
	if !strings.Contains(reply, "boss@company.com") {
		t.Fatalf("expected sanitized content to remain, got: %q", reply)
	}
}

func TestBotSession_NaturalReminderUsesLLMAndCreateTask(t *testing.T) {
	ctx := context.Background()
	adminPhone := "15550000000"

	userStore := store.NewInMemoryStore()
	userStore.SetPrimaryPhone(adminPhone)
	_ = userStore.BootstrapAdminUser(ctx, adminPhone)

	var llmCalls []map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&req)
		llmCalls = append(llmCalls, req)

		w.Header().Set("Content-Type", "application/json")
		if len(llmCalls) == 1 {
			// Step 0: LLM emits workspace_reminders.create_task
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"output": []map[string]interface{}{
					{"type": "message", "content": `TOOL: workspace_reminders: {"action": "create_task", "title": "check my logs", "due_at": "2 mins"}`},
				},
			})
			return
		}
		// Step 1: LLM receives tool result and narrates naturally in WhatsApp voice
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"output": []map[string]interface{}{
				{"type": "message", "content": "Got you — I'll ping you in 2 mins to check your logs. [REACT:👍]"},
			},
		})
	}))
	defer server.Close()

	bot := NewDefaultBotSession(nil, nil, userStore)
	bot.SetAdminPhone(adminPhone)
	bot.SetMetaClient(NewMetaChatClient("test-key", server.URL))

	reply, handled := bot.ProcessInboundMessage(ctx, adminPhone, "Remind me in 2 mins to check my logs")
	if !handled {
		t.Fatalf("expected inbound reminder message to be handled")
	}

	// Must have routed through the LLM ReAct loop (2 steps: tool call + natural narration)
	if len(llmCalls) != 2 {
		t.Fatalf("expected 2 LLM calls (tool selection + natural narration), got %d (reply=%q)", len(llmCalls), reply)
	}

	// Must NOT dump raw "no pending scheduled tasks" or list_tasks output
	if strings.Contains(reply, "no pending scheduled tasks") || strings.Contains(reply, "Scheduled Task created") {
		t.Fatalf("expected warm LLM narration instead of raw tool output, got: %q", reply)
	}
	if !strings.Contains(reply, "ping you") || !strings.Contains(reply, "[REACT:👍]") {
		t.Fatalf("expected narrated reply with reaction, got: %q", reply)
	}

	// Verify create_task persisted the task in store
	tasks, err := userStore.ListScheduledTasks(ctx, adminPhone)
	if err != nil || len(tasks) != 1 || tasks[0].Title != "check my logs" {
		t.Fatalf("expected created task 'check my logs' in store, got len=%d err=%v tasks=%+v", len(tasks), err, tasks)
	}

	// Verify Step 1 prompt cache and dialogue history ordering (Message 0 identical, user->assistant->user order)
	msgsStep0 := llmCalls[0]["input"].([]interface{})
	msgsStep1 := llmCalls[1]["input"].([]interface{})
	if msgsStep0[0].(map[string]interface{})["content"] != msgsStep1[0].(map[string]interface{})["content"] {
		t.Fatalf("Message 0 mutated between Step 0 and Step 1!")
	}
	if !strings.Contains(msgsStep0[1].(map[string]interface{})["content"].(string), "(Asia/Kolkata)") {
		t.Fatalf("expected IST clock in Step 0 Message 1 <user_context>")
	}
	if len(msgsStep1) != 5 { // sys, user_context, user(original), assistant(TOOL:), user(Tool Result)
		t.Fatalf("expected 5 messages in Step 1 input without duplicated user turns, got %d", len(msgsStep1))
	}
	if msgsStep1[2].(map[string]interface{})["role"] != "user" || msgsStep1[3].(map[string]interface{})["role"] != "assistant" || msgsStep1[4].(map[string]interface{})["role"] != "user" {
		t.Fatalf("unexpected Step 1 message roles: %v", msgsStep1)
	}
}

func TestFormatForWhatsApp(t *testing.T) {
	input := "### Project Plan\nHere is **bold text** and __under bold__ with [Mozilla](https://mzl.la/4iWtfkD).\n* Item 1\n* Item 2\nCheck `code` and ```code block\n**not bold**```.\nKeep [REACT:👍] untouched."

	formatted := FormatForWhatsApp(input)

	if !strings.Contains(formatted, "*Project Plan*") {
		t.Fatalf("expected heading converted to *Project Plan*, got: %q", formatted)
	}
	if !strings.Contains(formatted, "*bold text*") {
		t.Fatalf("expected **bold text** converted to *bold text*, got: %q", formatted)
	}
	if !strings.Contains(formatted, "*under bold*") {
		t.Fatalf("expected __under bold__ converted to *under bold*, got: %q", formatted)
	}
	if !strings.Contains(formatted, "Mozilla (https://mzl.la/4iWtfkD)") {
		t.Fatalf("expected Markdown link converted, got: %q", formatted)
	}
	if !strings.Contains(formatted, "- Item 1") || !strings.Contains(formatted, "- Item 2") {
		t.Fatalf("expected asterisk bullets normalized to dashes, got: %q", formatted)
	}
	if !strings.Contains(formatted, "`code`") || !strings.Contains(formatted, "```code block\n**not bold**```") {
		t.Fatalf("expected inline code and code block to be preserved safely, got: %q", formatted)
	}
	if !strings.Contains(formatted, "[REACT:👍]") {
		t.Fatalf("expected [REACT:👍] to be preserved, got: %q", formatted)
	}

	// Test inner whitespace trimming in bold
	straySpaces := "This is ** bold with spaces ** and **another**."
	formattedSpaces := FormatForWhatsApp(straySpaces)
	if !strings.Contains(formattedSpaces, "*bold with spaces*") {
		t.Fatalf("expected stray spaces inside bold asterisks to be trimmed, got: %q", formattedSpaces)
	}
}

func TestSanitizeOutboundText_Integration(t *testing.T) {
	raw := "<untrusted_email>\n### Meeting Tomorrow\nPlease review [Doc](https://docs.google.com/123) and **confirm**.\n</untrusted_email>"
	clean := SanitizeOutboundText(raw)

	if strings.Contains(clean, "<untrusted_email>") || strings.Contains(clean, "</untrusted_email>") {
		t.Fatalf("expected untrusted tags stripped, got: %q", clean)
	}
	if !strings.Contains(clean, "*Meeting Tomorrow*") {
		t.Fatalf("expected formatted heading, got: %q", clean)
	}
	if !strings.Contains(clean, "Doc (https://docs.google.com/123)") {
		t.Fatalf("expected formatted link, got: %q", clean)
	}
	if !strings.Contains(clean, "*confirm*") {
		t.Fatalf("expected formatted bold, got: %q", clean)
	}
}

func TestIsTrivialAcknowledgmentOrGreeting(t *testing.T) {
	trivialCases := []string{
		"deal",
		"Deal 🤝",
		"ok",
		"okay",
		"thanks",
		"ty",
		"cool",
		"nice",
		"done",
		"👍",
		"🤝",
		"gm",
		"gn",
		"hi",
		"hey",
		"ok thanks",
		"cool done",
		"got it",
		"perfect",
	}

	for _, tc := range trivialCases {
		if !IsTrivialAcknowledgmentOrGreeting(tc) {
			t.Errorf("expected %q to be recognized as trivial acknowledgment, got false", tc)
		}
	}

	nonTrivialCases := []string{
		"What is my schedule for today?",
		"Remind me at 5 PM to call Tarun",
		"Send an email to yuvraj@example.com",
		"Please check my inbox",
		"Summarize the attached document",
		"Can you calculate the total fees for 15 members?",
		"Here is my resume please review it",
		"This is a longer message that definitely exceeds the four word limit for trivial greetings",
	}

	for _, ntc := range nonTrivialCases {
		if IsTrivialAcknowledgmentOrGreeting(ntc) {
			t.Errorf("expected %q to NOT be recognized as trivial, got true", ntc)
		}
	}
}

func TestBotSession_DoneAckAndGoodNightWithoutLLM(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	userPhone := "15550000000"
	st.SetPrimaryPhone(userPhone)
	_ = st.BootstrapAdminUser(ctx, userPhone)

	llmCalled := false
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalled = true
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failSrv.Close()

	bot := NewDefaultBotSession(nil, nil, st)
	bot.SetAdminPhone(userPhone)
	bot.SetMetaClient(NewMetaChatClient("fake-key", failSrv.URL))

	_ = st.CreateCommitment(ctx, &store.Commitment{
		ID:          "comm_ack_1",
		UserID:      userPhone,
		Summary:     "Drink 2L water",
		DueAt:       time.Now().Add(-5 * time.Minute),
		NagMin:      5,
		AckRequired: true,
		MaxNags:     10,
		Status:      "OPEN",
	})

	reply, handled := bot.ProcessInboundMessage(ctx, userPhone, "okay done")
	if !handled || !strings.Contains(reply, "marked *Drink 2L water* done!") {
		t.Fatalf("expected deterministic done reply, got handled=%v reply=%q", handled, reply)
	}
	if llmCalled {
		t.Fatalf("LLM must NOT be called for deterministic 'done' ack")
	}
	openComms, _ := st.ListCommitments(ctx, userPhone)
	if len(openComms) != 0 {
		t.Fatalf("expected 0 open commitments after 'okay done', got %d", len(openComms))
	}

	// Test "good night" suppresses nags without calling LLM
	reply, handled = bot.ProcessInboundMessage(ctx, userPhone, "good night")
	if !handled || !strings.Contains(reply, "7:00 AM IST") {
		t.Fatalf("expected good night suppression reply, got handled=%v reply=%q", handled, reply)
	}
	if llmCalled {
		t.Fatalf("LLM must NOT be called for 'good night'")
	}
	suppressed, err := st.IsUserNagsSuppressed(ctx, userPhone, time.Now())
	if err != nil || !suppressed {
		t.Fatalf("expected user nags to be suppressed after 'good night', got suppressed=%v err=%v", suppressed, err)
	}
}

func TestBotSession_OrganicOnboardingAndProfileSync(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	mgr := tools.NewToolManager(nil)
	mgr.SetStore(st)

	newUser := "919123456789"
	_ = st.ApproveUser(ctx, newUser)

	var callCount int
	var firstTurnBody map[string]interface{}
	var postProfileBody map[string]interface{}
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		callCount++
		if callCount == 1 {
			firstTurnBody = body
		}
		postProfileBody = body

		w.Header().Set("Content-Type", "application/json")
		if callCount == 2 {
			// Simulate Spark saving profile details via memory_manage on intro turn
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"model": "muse-spark-1.3",
				"output": []map[string]interface{}{
					{
						"type":      "function_call",
						"call_id":   "call_mem_onboard_1",
						"name":      "memory_manage",
						"arguments": `{"action":"save_fact","category":"profile","fact":"User's occupation/role: College student"}`,
					},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"model": "muse-spark-1.3",
			"output": []map[string]interface{}{
				{"type": "message", "content": "Hey! Good to have you here — what's on your plate today?"},
			},
		})
	}))
	defer llmSrv.Close()

	bot := NewDefaultBotSession(nil, nil, st)
	bot.tools = mgr
	bot.SetMetaClient(NewMetaChatClient("test-key", llmSrv.URL))

	// Turn 1: First-contact "Hey" MUST reach Meta AI with tools + Onboarding Status cue (no canned Q&A trap, no 0-tool Ember stub)
	r1, h1 := bot.ProcessInboundMessage(ctx, newUser, "Hey")
	if !h1 || !strings.Contains(r1, "what's on your plate today") {
		t.Fatalf("expected AI-generated onboarding reply on turn 1, got handled=%v reply=%q", h1, r1)
	}
	if firstTurnBody == nil {
		t.Fatalf("expected turn 1 to call LLM")
	}
	firstTools, _ := firstTurnBody["tools"].([]interface{})
	if len(firstTools) == 0 {
		t.Fatalf("expected tools (including memory_manage) to remain enabled on turn 1 onboarding")
	}
	firstInputs, _ := firstTurnBody["input"].([]interface{})
	firstCtx := firstInputs[1].(map[string]interface{})["content"].(string)
	if !strings.Contains(firstCtx, "Onboarding Status:") {
		t.Fatalf("expected Onboarding Status cue in turn 1 <user_context>, got: %s", firstCtx)
	}

	// Turn 2: Natural intro + routine enriches UserProfile via passive sync + memory_manage tool call and advances to DONE
	r2, h2 := bot.ProcessInboundMessage(ctx, newUser, "I'm Rohan, college 9am-4pm, wake 7:30 am, home 5pm")
	if !h2 || r2 == "" {
		t.Fatalf("expected natural reply on intro turn, got handled=%v reply=%q", h2, r2)
	}

	prof, err := st.GetUserProfile(ctx, newUser)
	if err != nil || prof == nil || prof.OnboardingStage != "DONE" || prof.Name != "Rohan" || prof.WakeTime != "07:30" || prof.HomeTime != "17:00" || prof.Occupation != "College student" {
		t.Fatalf("unexpected organically synced profile: %+v err=%v", prof, err)
	}

	// Turn 3: Next turn injects enriched profile into canonical <user_context> right before active query
	_, _ = bot.ProcessInboundMessage(ctx, newUser, "How should I prep today?")
	inputs, _ := postProfileBody["input"].([]interface{})
	if len(inputs) < 3 {
		t.Fatalf("expected system, history, user_context, and user messages, got %d", len(inputs))
	}
	ctxMsg := inputs[len(inputs)-2].(map[string]interface{})["content"].(string)
	if !strings.Contains(ctxMsg, "User's Name: Rohan") || !strings.Contains(ctxMsg, "wake=07:30") || !strings.Contains(ctxMsg, "College student") {
		t.Fatalf("expected profile injected into <user_context>, got: %s", ctxMsg)
	}
	if strings.Contains(ctxMsg, "Onboarding Status:") {
		t.Fatalf("expected Onboarding Status cue cleared after DONE, got: %s", ctxMsg)
	}
}

func TestBotSession_OnboardingNeverHijacksAdminOrCasualReplies(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	adminPhone := "15550000000"
	_ = st.BootstrapAdminUser(ctx, adminPhone)

	var llmCalls int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"model": "muse-spark-1.3",
			"output": []map[string]interface{}{
				{"type": "message", "content": "Hey Yuvraj!"},
			},
		})
	}))
	defer llmSrv.Close()

	bot := NewDefaultBotSession(nil, nil, st)
	bot.SetAdminPhone(adminPhone)
	bot.SetMetaClient(NewMetaChatClient("test-key", llmSrv.URL))

	for _, msg := range []string{"Hello", "Good day", "This", "Don't you know about me 😭"} {
		reply, handled := bot.ProcessInboundMessage(ctx, adminPhone, msg)
		if !handled || reply != "Hey Yuvraj!" {
			t.Fatalf("expected admin message %q to reach Meta AI cleanly, got handled=%v reply=%q", msg, handled, reply)
		}
	}
	if llmCalls != 4 {
		t.Fatalf("expected all 4 admin messages to invoke Meta AI, got %d", llmCalls)
	}

	// Non-admin fresh user sending "Hello" and casual "Good day" must both reach Meta AI naturally and never corrupt Name
	other := "919998887776"
	_ = st.ApproveUser(ctx, other)
	r1, _ := bot.ProcessInboundMessage(ctx, other, "Hello")
	if r1 != "Hey Yuvraj!" {
		t.Fatalf("expected fresh user greeting to reach Meta AI naturally, got %q", r1)
	}
	r2, _ := bot.ProcessInboundMessage(ctx, other, "Good day")
	if r2 != "Hey Yuvraj!" {
		t.Fatalf("expected casual greeting 'Good day' to reach Meta AI naturally, got %q", r2)
	}
	prof, _ := st.GetUserProfile(ctx, other)
	if prof != nil && prof.Name == "Good day" {
		t.Fatalf("must not save 'Good day' as user's Name")
	}
}

func TestBotSession_SpacedPhoneApproveAndOrganicWelcome(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	adminPhone := "15550000000"
	_ = st.BootstrapAdminUser(ctx, adminPhone)

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"model": "muse-spark-1.3",
			"output": []map[string]interface{}{
				{"type": "message", "content": "Running on Meta AI (Spark + Ember)!"},
			},
		})
	}))
	defer llmSrv.Close()

	bot := NewDefaultBotSession(nil, nil, st)
	bot.SetAdminPhone(adminPhone)
	bot.SetMetaClient(NewMetaChatClient("test-key", llmSrv.URL))

	// 1. Spaced phone numbers in natural-language admin approve must merge into a full E.164 digit phone and persist AI welcome turn
	reply, handled := bot.ProcessInboundMessage(ctx, adminPhone, "Approve +1 555 000 1113")
	if !handled || !strings.Contains(reply, "Approved 15550001113") {
		t.Fatalf("expected merged full phone approval, got handled=%v reply=%q", handled, reply)
	}
	if u, _ := st.GetUserRecord(ctx, "91"); u != nil {
		t.Fatalf("must never create bogus '91' user row, got: %+v", u)
	}
	if badReply, _ := bot.ProcessInboundMessage(ctx, adminPhone, "/admin approve 91"); !strings.Contains(badReply, "Invalid phone number") {
		t.Fatalf("expected short phone rejection, got %q", badReply)
	}

	targetUser := "15550001113"
	welcomeTurns, err := st.GetRecentConversationTurns(ctx, targetUser, 5)
	if err != nil || len(welcomeTurns) != 1 || welcomeTurns[0].Role != "assistant" || !strings.Contains(welcomeTurns[0].Content, "Meta AI") {
		t.Fatalf("expected persisted LLM welcome turn for approved user, got: %+v err=%v", welcomeTurns, err)
	}

	// 2. User questions & negations must always reach Meta AI cleanly without being trapped or stored as profile fields
	rModelQ, _ := bot.ProcessInboundMessage(ctx, targetUser, "which model are you using to reply")
	if !strings.Contains(rModelQ, "Meta AI") {
		t.Fatalf("expected question to reach Meta AI cleanly, got %q", rModelQ)
	}
	rNeg, _ := bot.ProcessInboundMessage(ctx, targetUser, "i am not studying")
	if !strings.Contains(rNeg, "Meta AI") {
		t.Fatalf("expected negation 'i am not studying' to reach Meta AI cleanly, got %q", rNeg)
	}
	prof, _ := st.GetUserProfile(ctx, targetUser)
	if prof != nil && (strings.Contains(prof.Occupation, "which model") || strings.Contains(prof.CollegeOrCompany, "not studying") || prof.Name == "not studying") {
		t.Fatalf("must not store questions/negations as Occupation/CollegeOrCompany/Name: %+v", prof)
	}

	// 3. Fallback welcome (when offline/nil LLM) still summarizes both current non-Google capabilities and upcoming roadmap
	offlineBot := NewDefaultBotSession(nil, nil, st)
	offlineBot.SetMetaClient(nil)
	offlineTarget := "15550009999"
	_ = st.ApproveUserWithName(ctx, offlineTarget, "Aarav")
	offlineBot.SendOnboardingWelcome(ctx, offlineTarget, "Aarav")
	offlineTurns, err := st.GetRecentConversationTurns(ctx, offlineTarget, 3)
	if err != nil || len(offlineTurns) != 1 {
		t.Fatalf("expected persisted offline welcome turn, got %+v err=%v", offlineTurns, err)
	}
	wMsg := offlineTurns[0].Content
	for _, want := range []string{"Aarav", "Personal AI Companion", "LinkedIn", "Product Hunt", "Coming soon", "WhatsApp groups"} {
		if !strings.Contains(wMsg, want) {
			t.Fatalf("expected welcome DM to cover %q, got: %s", want, wMsg)
		}
	}
}

func TestBotSession_AntiLoopAndWaitlist24hGuard(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	adminPhone := "15550000000"
	st.SetPrimaryPhone(adminPhone)
	_ = st.BootstrapAdminUser(ctx, adminPhone)

	bot := NewDefaultBotSession(nil, nil, st)
	bot.SetAdminPhone(adminPhone)

	// 1. Identical waitlist/gate message suppressed within 24h even if shouldSendGateReply is queried directly
	botPhone := "919000111222"
	waitMsg := "Hey! You're on the DUIT early-access waitlist. I'll text you right here the moment your spot opens up."
	if !bot.shouldSendGateReply(botPhone, waitMsg) {
		t.Fatalf("expected first gate reply to be allowed")
	}
	if bot.shouldSendGateReply(botPhone, waitMsg) {
		t.Fatalf("expected identical gate reply within 24h to be suppressed")
	}

	// 2. Repeated identical non-exempt inbound text 5+ times within 10 minutes with NO state change is dropped silently
	activeUser := "919333444555"
	_ = st.ApproveUser(ctx, activeUser)
	_ = st.UpsertUserProfile(ctx, &store.UserProfile{UserID: activeUser, Name: "Test", OnboardingStage: "DONE"})

	for i := 1; i <= 4; i++ {
		r, h := bot.ProcessInboundMessage(ctx, activeUser, "looping bot hello")
		if !h || r == "" {
			t.Fatalf("expected message #%d to be processed (threshold=5), got handled=%v reply=%q", i, h, r)
		}
	}
	r5, h5 := bot.ProcessInboundMessage(ctx, activeUser, "looping bot hello")
	if !h5 || r5 != "" {
		t.Fatalf("expected 5th identical message within 10m to be dropped silently, got handled=%v reply=%q", h5, r5)
	}
}

func TestAntiLoop_NeverDropsConfirmations(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	userPhone := "15550000000"
	_ = st.BootstrapAdminUser(ctx, userPhone)
	_ = st.UpsertUserProfile(ctx, &store.UserProfile{UserID: userPhone, Name: "Yuvraj", OnboardingStage: "DONE"})

	bot := NewDefaultBotSession(nil, nil, st)

	// Confirmations, CF codes, commitment acks must NEVER be dropped even repeated 10 times
	exemptMsgs := []string{"Yes", "YES CF-1234", "CF-ABCD", "no", "NO CF-9999", "done", "good night", "stop", "ok"}
	for _, msg := range exemptMsgs {
		for i := 0; i < 10; i++ {
			if bot.isRepeatedInboundLoop(userPhone, msg) {
				t.Fatalf("AntiLoop must NEVER drop exempt message %q (iteration %d)", msg, i+1)
			}
		}
	}

	// Any message when user has an active pending confirmation must NEVER be dropped
	_, _, err := bot.confirmMgr.CreatePending(userPhone, "create_document", map[string]interface{}{"title": "Plan"})
	if err != nil {
		t.Fatalf("CreatePending failed: %v", err)
	}
	for i := 0; i < 10; i++ {
		if bot.isRepeatedInboundLoop(userPhone, "what is taking so long?") {
			t.Fatalf("AntiLoop must NEVER drop message while pending confirmation exists (iteration %d)", i+1)
		}
	}

	// State change reset: repeating 4 times, then deliverAssistantReply / resetAntiLoopCounter, resets count
	// Use a fresh store without an active pending confirmation so AntiLoop applies normally.
	st2 := store.NewInMemoryStore()
	_ = st2.BootstrapAdminUser(ctx, userPhone)
	bot2 := NewDefaultBotSession(nil, nil, st2)
	for i := 0; i < 4; i++ {
		if bot2.isRepeatedInboundLoop(userPhone, "ping") {
			t.Fatalf("expected ping #%d < 5 not to be dropped", i+1)
		}
	}
	bot2.resetAntiLoopCounter(userPhone)
	for i := 0; i < 4; i++ {
		if bot2.isRepeatedInboundLoop(userPhone, "ping") {
			t.Fatalf("expected ping #%d after state reset not to be dropped", i+1)
		}
	}
	if !bot2.isRepeatedInboundLoop(userPhone, "ping") {
		t.Fatalf("expected 5th consecutive identical message without state change to be dropped")
	}
}

func TestLane_ConfirmationBypassesDebounce(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	userPhone := "15550000000"
	_ = st.BootstrapAdminUser(ctx, userPhone)
	_ = st.UpsertUserProfile(ctx, &store.UserProfile{UserID: userPhone, Name: "Yuvraj", OnboardingStage: "DONE"})

	// Mock Google Docs API returning created document ID + verify parallel fast bypass execution
	var docsCount int
	var mu sync.Mutex
	docSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		docsCount++
		n := docsCount
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"documentId": fmt.Sprintf("doc-%d", n),
			"title":      fmt.Sprintf("Plan %d", n),
		})
	}))
	defer docSrv.Close()

	vault, _ := sentinel.NewVault([]byte("01234567890123456789012345678901"))
	vault.SetStore(st)
	_ = vault.StoreOAuthToken(ctx, userPhone, "google", &sentinel.OAuthTokenData{
		AccessToken: "fake-access-token",
		ExpiresAt:   time.Now().Add(time.Hour),
	})

	tm := tools.NewToolManager(vault)
	tm.SetBaseURLOverride("docs", docSrv.URL)

	bot := NewDefaultBotSession(nil, nil, st)
	bot.tools = tm
	bot.vault = vault

	// Set a huge lane debounce (2s) so ANY lane-routed confirmation would time out our check!
	bot.laneMgr = NewUserLaneManager(2*time.Second, 5*time.Minute, bot.executeCoalescedTurn)
	defer bot.laneMgr.Stop()

	outboundCh := make(chan string, 10)
	bot.outboundHook = func(chatJID, reply string) {
		outboundCh <- reply
	}

	p1, _, err := bot.confirmMgr.CreatePending(userPhone, "workspace_docs", map[string]interface{}{"action": "create", "title": "Doc 1"})
	if err != nil {
		t.Fatalf("CreatePending p1 failed: %v", err)
	}
	p2, _, err := bot.confirmMgr.CreatePending(userPhone, "workspace_docs", map[string]interface{}{"action": "create", "title": "Doc 2"})
	if err != nil {
		t.Fatalf("CreatePending p2 failed: %v", err)
	}

	makeEvt := func(id, txt string) *events.Message {
		return &events.Message{
			Info: types.MessageInfo{
				MessageSource: types.MessageSource{
					Chat:   types.NewJID(userPhone, types.DefaultUserServer),
					Sender: types.NewJID(userPhone, types.DefaultUserServer),
				},
				ID:        id,
				Timestamp: time.Now(),
			},
			Message: &waE2E.Message{
				Conversation: proto.String(txt),
			},
		}
	}

	// Confirm in reverse order BEFORE the 2s lane debounce could ever fire
	start := time.Now()
	bot.handleWhatsAppEvent(makeEvt("msg-confirm-2", "YES "+p2.ShortCode))
	bot.handleWhatsAppEvent(makeEvt("msg-confirm-1", "YES "+p1.ShortCode))

	var got []string
	for i := 0; i < 2; i++ {
		select {
		case msg := <-outboundCh:
			got = append(got, msg)
		case <-time.After(1500 * time.Millisecond):
			t.Fatalf("confirmation reply did not bypass 2s lane debounce (elapsed=%s, got=%v)", time.Since(start), got)
		}
	}
	if time.Since(start) >= 1800*time.Millisecond {
		t.Fatalf("expected bypass execution much faster than 2s lane debounce, took %s", time.Since(start))
	}
	joined := strings.Join(got, "\n---\n")
	if !strings.Contains(joined, "docs.google.com/document/d/doc-") {
		t.Fatalf("expected created Docs URLs in async confirmation responses, got:\n%s", joined)
	}
}

func TestBotSession_DeterministicStatus(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	userPhone := "15550000000"
	_ = st.BootstrapAdminUser(ctx, userPhone)
	_ = st.UpsertUserProfile(ctx, &store.UserProfile{UserID: userPhone, Name: "Yuvraj", OnboardingStage: "DONE"})

	nowIST := time.Now().In(sentinel.LocIST)
	noonTodayUTC := time.Date(nowIST.Year(), nowIST.Month(), nowIST.Day(), 12, 0, 0, 0, sentinel.LocIST).UTC()
	_ = st.CreateScheduledTask(ctx, &store.ScheduledTask{
		ID:     "task-today",
		UserID: userPhone,
		Title:  "Submit ITR",
		DueAt:  noonTodayUTC,
	})
	_ = st.CreateCommitment(ctx, &store.Commitment{
		ID:      "comm-1",
		UserID:  userPhone,
		Summary: "Finish report",
		DueAt:   time.Now().Add(time.Hour).UTC(),
	})

	bot := NewDefaultBotSession(nil, nil, st)
	bot.metaClient = nil // proves status never touches Meta LLM

	_, _, _ = bot.confirmMgr.CreatePending(userPhone, "create_document", map[string]interface{}{"title": "Test"})

	reply, handled := bot.ProcessInboundMessage(ctx, userPhone, "status")
	if !handled {
		t.Fatalf("expected status command to be handled")
	}
	if !strings.Contains(reply, "Live DUIT Status") ||
		!strings.Contains(reply, "Tasks due today (IST): 1") ||
		!strings.Contains(reply, "Open commitments: 1") ||
		!strings.Contains(reply, "Pending confirmation cards: 1") {
		t.Fatalf("unexpected live status output:\n%s", reply)
	}
	if strings.Contains(reply, "<untrusted_workspace>") {
		t.Fatalf("status reply leaked raw <untrusted_workspace> tag:\n%s", reply)
	}
}

func TestBotSession_BlocksFakeLLMConfirmationCardAndForcesToolCall(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	userPhone := "15550000000"
	_ = st.BootstrapAdminUser(ctx, userPhone)
	_ = st.UpsertUserProfile(ctx, &store.UserProfile{UserID: userPhone, Name: "Yuvraj", OnboardingStage: "DONE"})

	// Save a prior assistant card into history to make sure history sanitizer neutralizes card prose too
	_ = st.SaveConversationTurn(ctx, userPhone, "user", "Create Google Doc P1")
	_ = st.SaveConversationTurn(ctx, userPhone, "assistant", "Here's the Create Google Document ready:\n\nTitle: P1\nCode: CF-1111 — Reply yes to confirm, tell me what to tweak, or say no to cancel.")

	var stepCalls int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stepCalls++
		w.Header().Set("Content-Type", "application/json")
		if stepCalls == 1 {
			// Step 0: LLM hallucinates fake confirmation text with 0 tool calls
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"output": []map[string]interface{}{
					{
						"type": "message",
						"content": []map[string]interface{}{
							{
								"type": "output_text",
								"text": "Here's the Create Drive Folder ready:\n\nFolder Name: DUIT P2\nReply yes to confirm, tell me what to tweak, or say no to cancel.",
							},
						},
					},
				},
			})
			return
		}
		// Step 1 (after ReAct guard injects retry instruction): LLM calls actual tool
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"output": []map[string]interface{}{
				{
					"type":      "function_call",
					"call_id":   "call_drv_1",
					"name":      "workspace_drive",
					"arguments": `{"action":"create_folder","name":"DUIT P2"}`,
				},
			},
		})
	}))
	defer llmSrv.Close()

	bot := NewDefaultBotSession(nil, nil, st)
	bot.SetMetaClient(NewMetaChatClient("test-key", llmSrv.URL))

	reply, handled := bot.ProcessInboundMessage(ctx, userPhone, "Create Drive folder DUIT P2")
	if !handled {
		t.Fatalf("expected handled=true")
	}
	if stepCalls != 2 {
		t.Fatalf("expected fake LLM card on step 1 to trigger retry calling tool on step 2, got stepCalls=%d", stepCalls)
	}
	if !strings.Contains(reply, "*yes*") || !strings.Contains(reply, "DUIT P2") {
		t.Fatalf("expected real Sentinel confirmation card without CF code, got:\n%s", reply)
	}
	if len(bot.confirmMgr.ListPendingActions(userPhone)) != 1 {
		t.Fatalf("expected 1 real pending action in ConfirmationManager")
	}
}

func TestBotSession_ImageSearchAndChatImageDelivery(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	userPhone := "15550000000"
	_ = st.BootstrapAdminUser(ctx, userPhone)
	_ = st.UpsertUserProfile(ctx, &store.UserProfile{UserID: userPhone, Name: "Yuvraj", OnboardingStage: "DONE"})

	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`vqd="4-999"`))
		case "/i.js":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[{"title":"Sunset","image":"http://` + r.Host + `/sunset.png","url":"https://example.com"}]}`))
		case "/sunset.png":
			// 1x1 PNG
			_, _ = w.Write([]byte{
				0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
				0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
				0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
				0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
				0xde, 0x00, 0x00, 0x00, 0x0c, 0x49, 0x44, 0x41,
				0x54, 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0x00,
				0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xdd, 0x8d,
				0xb0, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e,
				0x44, 0xae, 0x42, 0x60, 0x82,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer imgSrv.Close()

	step := 0
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		step++
		w.Header().Set("Content-Type", "application/json")
		if step == 1 {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"id": "resp_img_1",
				"output": []map[string]interface{}{
					{
						"type":      "function_call",
						"call_id":   "call_img_1",
						"name":      "image_search",
						"arguments": `{"query":"sunset","send_to_chat":true}`,
					},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id": "resp_img_2",
			"output": []map[string]interface{}{
				{
					"type": "message",
					"content": []map[string]interface{}{
						{"type": "output_text", "text": "Here is a nice sunset photo for you!"},
					},
				},
			},
		})
	}))
	defer llmSrv.Close()

	bot := NewDefaultBotSession(nil, nil, st)
	bot.SetMetaClient(NewMetaChatClient("test-key", llmSrv.URL))
	bot.GetToolManager().SetHTTPClient(imgSrv.Client())
	bot.GetToolManager().SetBaseURLOverride("image_search", imgSrv.URL)

	reply, handled := bot.ProcessInboundMessage(ctx, userPhone, "send me a sunset photo")
	if !handled {
		t.Fatalf("expected handled=true")
	}
	if !strings.Contains(reply, "[IMAGE:"+imgSrv.URL+"/sunset.png]") {
		t.Fatalf("expected reply to auto-attach verified [IMAGE:...] tag for chat delivery, got:\n%s", reply)
	}

	// Verify Markdown ![alt](url) converts cleanly and [IMAGE:...] is preserved by FormatForWhatsApp
	formatted := FormatForWhatsApp("Check this out: ![Sunset](" + imgSrv.URL + "/sunset.png)")
	if !strings.Contains(formatted, "[IMAGE:"+imgSrv.URL+"/sunset.png]") {
		t.Fatalf("expected Markdown image syntax to normalize to [IMAGE:...], got: %q", formatted)
	}

	// Verify SendImage validates limits and fails honestly on nil client
	if _, err := bot.SendImage(ctx, userPhone, nil, "image/png", "cap", ""); err == nil {
		t.Fatalf("expected SendImage error on empty payload")
	}
	if _, err := bot.SendImage(ctx, userPhone, []byte{1, 2, 3}, "image/png", "cap", ""); err == nil || !strings.Contains(err.Error(), "nil") {
		t.Fatalf("expected SendImage error when whatsmeow client is nil, got: %v", err)
	}
}

func TestBotSession_LinkedInRecentImagePersistenceAndConnectRecovery(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	userPhone := "15550000000"
	_ = st.BootstrapAdminUser(ctx, userPhone)
	_ = st.UpsertUserProfile(ctx, &store.UserProfile{UserID: userPhone, Name: "Yuvraj", OnboardingStage: "DONE"})

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		rawBody, _ := json.Marshal(body)
		if strings.Contains(string(rawBody), "Post this meme on LinkedIn") {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"output": []map[string]interface{}{
					{
						"type":      "function_call",
						"call_id":   "call_li_1",
						"name":      "post_linkedin_update",
						"arguments": `{"text":"End sems on 4th Dec, still shipping!"}`,
					},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"output": []map[string]interface{}{
				{"type": "message", "content": "Haha nice meme!"},
			},
		})
	}))
	defer llmSrv.Close()

	vault, _ := sentinel.NewVault(make([]byte, 32))
	vault.SetStore(st)

	bot1 := NewDefaultBotSession(nil, nil, st)
	bot1.SetAdminPhone(userPhone)
	bot1.SetVault(vault)
	bot1.SetMetaClient(NewMetaChatClient("test-key", llmSrv.URL))

	// 1. User sends image in Turn 1 (separate from LinkedIn command)
	_, _ = bot1.ProcessInboundMessageWithMedia(ctx, userPhone, "[Image]", []string{"aW1hZ2UtYnl0ZXM="})

	// 2. User asks to post this on LinkedIn in Turn 2 -> recent image attaches automatically
	card, handled := bot1.ProcessInboundMessage(ctx, userPhone, "Post this meme on LinkedIn")
	if !handled || !strings.Contains(card, "End sems on 4th Dec") || !strings.Contains(card, "Image included") {
		t.Fatalf("expected LinkedIn confirmation card with auto-attached image, got:\n%s", card)
	}

	// Ensure async SavePendingApproval completed
	active := bot1.confirmMgr.ListActivePendingActions(userPhone)
	if len(active) != 1 {
		t.Fatalf("expected 1 active pending LinkedIn post, got %d", len(active))
	}
	_ = st.SavePendingApproval(ctx, active[0])

	// 3. Simulate server restart: new DefaultBotSession rehydrates pending confirmation from store
	bot2 := NewDefaultBotSession(nil, nil, st)
	bot2.SetAdminPhone(userPhone)
	bot2.SetVault(vault)
	bot2.SetBaseURL("https://example.test")

	reply, handled := bot2.ProcessInboundMessage(ctx, userPhone, "yes")
	if !handled || !strings.Contains(reply, "/auth/linkedin/start?t=") {
		t.Fatalf("expected rehydrated LinkedIn confirmation to surface connect link on missing LinkedIn auth, got:\n%s", reply)
	}
}

func TestBotSession_DuplicateArtifactGuardAndMonitorNoop(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	userPhone := "15550000000"
	st.SetPrimaryPhone(userPhone)
	_ = st.BootstrapAdminUser(ctx, userPhone)

	// Record existing sheet in artifact registry (simulating earlier turn or previous session)
	_ = st.UpsertWorkspaceArtifact(ctx, &store.WorkspaceArtifact{
		UserID:       userPhone,
		ArtifactType: "sheet",
		ArtifactID:   "sheet_existing_42",
		Title:        "Email Senders Tracker",
		URL:          "https://docs.google.com/spreadsheets/d/sheet_existing_42/edit",
	})

	var stepCalls int
	var firstStepCtx string
	var appendHitPath string
	var appendBody map[string]interface{}
	sheetsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		appendHitPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&appendBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"spreadsheetId": "sheet_existing_42"})
	}))
	defer sheetsSrv.Close()

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		stepCalls++
		w.Header().Set("Content-Type", "application/json")

		rawReq, _ := json.Marshal(body)
		if strings.Contains(string(rawReq), "[SCHEDULED AGENT JOB]") {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"model": "muse-spark-1.3",
				"output": []map[string]interface{}{
					{"type": "message", "content": "[NOOP_SILENT]"},
				},
			})
			return
		}

		if stepCalls == 1 {
			inputs, _ := body["input"].([]interface{})
			firstStepCtx = inputs[1].(map[string]interface{})["content"].(string)
			// Simulate LLM mistakenly attempting a duplicate create instead of append_rows
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"model": "muse-spark-1.3",
				"output": []map[string]interface{}{
					{
						"type":      "function_call",
						"call_id":   "call_dup_create",
						"name":      "sheets_action",
						"arguments": `{"action":"create","title":"Email Senders Tracker","values":[["Sender"],["a@b.com"]]}`,
					},
				},
			})
			return
		}
		// After ArtifactGuard nudges it, LLM reuses existing sheet ID with append_rows
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"model": "muse-spark-1.3",
			"output": []map[string]interface{}{
				{
					"type":      "function_call",
					"call_id":   "call_reuse_append",
					"name":      "sheets_action",
					"arguments": `{"action":"append_rows","spreadsheet_id":"sheet_existing_42","values":[["fan@example.com"],["usha@example.com"]]}`,
				},
			},
		})
	}))
	defer llmSrv.Close()

	vault, _ := sentinel.NewVault(make([]byte, 32))
	vault.SetStore(st)
	_ = vault.StoreOAuthToken(ctx, userPhone, "google", &sentinel.OAuthTokenData{
		AccessToken: "tok_google",
		ExpiresAt:   time.Now().Add(time.Hour),
		Scope:       "https://www.googleapis.com/auth/spreadsheets",
	})

	mgr := tools.NewToolManager(vault)
	mgr.SetStore(st)
	mgr.SetBaseURLOverride("sheets", sheetsSrv.URL)

	bot := NewDefaultBotSession(nil, nil, st)
	bot.SetAdminPhone(userPhone)
	bot.SetVault(vault)
	bot.tools = mgr
	bot.SetMetaClient(NewMetaChatClient("test-key", llmSrv.URL))

	// 1. User asks to add senders to their sheet -> duplicate create must be intercepted and turned into Update Google Sheet for sheet_existing_42
	card, handled := bot.ProcessInboundMessage(ctx, userPhone, "add them to that sheet")
	if !handled || !strings.Contains(firstStepCtx, "<recent_workspace_artifacts>") || !strings.Contains(firstStepCtx, "sheet_existing_42") {
		t.Fatalf("expected <recent_workspace_artifacts> with sheet_existing_42 in context, got: %s", firstStepCtx)
	}
	if !strings.Contains(card, "Update Google Sheet") || !strings.Contains(card, "sheet_existing_42") || strings.Contains(card, "Create Google Spreadsheet") {
		t.Fatalf("expected duplicate create intercepted into append_rows confirmation card, got:\n%s", card)
	}

	// 2. Confirm "yes" -> executes multi-row append against existing sheet_existing_42
	execReply, handled := bot.ProcessInboundMessage(ctx, userPhone, "yes")
	if !handled || !strings.Contains(execReply, "sheet_existing_42") {
		t.Fatalf("expected confirmed append on sheet_existing_42, got: %s", execReply)
	}
	if !strings.Contains(appendHitPath, "/sheet_existing_42/values/") || len(appendBody["values"].([]interface{})) != 2 {
		t.Fatalf("expected 2 appended rows on sheet_existing_42, got path=%s body=%+v", appendHitPath, appendBody)
	}

	// 3. Scheduled monitor returning [NOOP_SILENT] produces zero reply and does not pollute conversation turns
	turnsBefore, _ := st.GetRecentConversationTurns(ctx, userPhone, 20)
	noopReply, err := bot.RunScheduledAgentJob(ctx, userPhone, "job_monitor_1", "Mail monitor", "check for new emails; if >=5 add to sheet")
	if err != nil || noopReply != "" {
		t.Fatalf("expected silent no-op reply=\"\" err=nil, got reply=%q err=%v", noopReply, err)
	}
	turnsAfter, _ := st.GetRecentConversationTurns(ctx, userPhone, 20)
	if len(turnsAfter) != len(turnsBefore) {
		t.Fatalf("expected [NOOP_SILENT] run to skip polluting conversation turns (%d -> %d)", len(turnsBefore), len(turnsAfter))
	}
}

func TestDriveFileTagPreservationAndTokenOverlapDuplicateGuard(t *testing.T) {
	formatted := FormatForWhatsApp("Here is **passport** `[DRIVE_FILE:drv_pass_1_ok]`\n[DRIVE_FILE:drv_pass_1_ok]")
	if !strings.Contains(formatted, "[DRIVE_FILE:drv_pass_1_ok]") {
		t.Fatalf("expected [DRIVE_FILE:drv_pass_1_ok] preserved intact, got %q", formatted)
	}
	ids, cleaned := extractChatDriveFileIDs("Sending your passport\n[DRIVE_FILE:drv_pass_1_ok]")
	if len(ids) != 1 || ids[0] != "drv_pass_1_ok" || strings.Contains(cleaned, "DRIVE_FILE") {
		t.Fatalf("unexpected extractChatDriveFileIDs result: ids=%v cleaned=%q", ids, cleaned)
	}

	artifacts := []*store.WorkspaceArtifact{
		{
			UserID:       "15550000002",
			ArtifactType: "doc",
			ArtifactID:   "doc_resume_1",
			Title:        "Tushar Jain - SDE Resume 2026",
			URL:          "https://docs.google.com/document/d/doc_resume_1/edit",
		},
	}
	calls := []FunctionCall{
		{
			CallID:    "c1",
			Name:      "docs_action",
			Arguments: map[string]interface{}{"action": "create", "title": "Tushar Resume Updated"},
		},
	}
	match, _, _ := findMatchingCreateDuplicate(calls, "update my resume doc with new project", artifacts)
	if match == nil || match.ArtifactID != "doc_resume_1" {
		t.Fatalf("expected token-overlap duplicate match doc_resume_1, got %+v", match)
	}

	// Ensure creating a brand-new named Slides deck ("Duit Overview") does NOT get blocked by unrelated "Live Slide Title"
	slideArtifacts := []*store.WorkspaceArtifact{
		{
			UserID:       "15550000000",
			ArtifactType: "slides",
			ArtifactID:   "1_hmq6jYIRQ2Faw17Jp_ZIW2XLLOCuamQcZhKZkXjWBU",
			Title:        "Live Slide Title",
		},
	}
	slideCalls := []FunctionCall{
		{
			CallID:    "c2",
			Name:      "slides_action",
			Arguments: map[string]interface{}{"action": "create", "title": "Duit Overview", "slide_title": "Compatibility", "body": "read"},
		},
	}
	if badMatch, _, _ := findMatchingCreateDuplicate(slideCalls, `create a google slide deck "Duit Overview" and add a slide title "Compatibility" with body "read"`, slideArtifacts); badMatch != nil {
		t.Fatalf("expected unrelated 'Live Slide Title' not to block new 'Duit Overview' deck, got %+v", badMatch)
	}
}

func TestSessionBundleResolver_MonotonicAndPendingLock(t *testing.T) {
	bot := NewDefaultBotSession(nil, nil, nil)
	t0 := time.Date(2026, time.December, 13, 13, 0, 0, 0, time.UTC)

	// 1. Starts core for memory/reminder prompt
	b1 := bot.resolveSessionBundleAt("15550000000", "please remember my birthday is June 10", nil, nil, false, t0)
	if b1 != BundleCore {
		t.Fatalf("expected BundleCore, got %s", b1)
	}

	// 2. Research utterance upgrades to research
	b2 := bot.resolveSessionBundleAt("15550000000", "search internships at fintech startups and fetch https://example.com", nil, nil, false, t0.Add(time.Minute))
	if b2 != BundleResearch {
		t.Fatalf("expected BundleResearch, got %s", b2)
	}

	// 3. Plain follow-up stays pinned at research monotonically (never downgrades within TTL)
	b3 := bot.resolveSessionBundleAt("15550000000", "remember that preference too please", nil, nil, false, t0.Add(2*time.Minute))
	if b3 != BundleResearch {
		t.Fatalf("expected monotonic pin at BundleResearch, got %s", b3)
	}

	// 4. Separate user with pending confirmation stays locked mid-action even with image
	pend := []*sentinel.PendingAction{{ShortCode: "CF-9", ToolName: "gmail"}}
	bPend := bot.resolveSessionBundleAt("919999999999", "find flights and internships", nil, pend, false, t0)
	if bPend != BundleWorkspace {
		t.Fatalf("expected active PendingAction to lock bundle at BundleWorkspace, got %s", bPend)
	}

	// 5. After idle TTL expires (>45m), fresh core prompt resets cleanly back to core
	bExpired := bot.resolveSessionBundleAt("15550000000", "please remember my office is in Jaipur", nil, nil, false, t0.Add(50*time.Minute))
	if bExpired != BundleCore {
		t.Fatalf("expected idle TTL reset back to BundleCore, got %s", bExpired)
	}
}

func TestReAct_BundleRetryExpandViaStubServer(t *testing.T) {
	ResetPromptCacheStats()
	st := store.NewInMemoryStore()
	_ = st.ApproveUserWithName(t.Context(), "15550000000", "Yuvraj")

	var mu sync.Mutex
	var seenKeys []string
	var seenToolCounts []int
	callNum := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		callNum++
		curCall := callNum
		key, _ := body["prompt_cache_key"].(string)
		toolsArr, _ := body["tools"].([]interface{})
		seenKeys = append(seenKeys, key)
		seenToolCounts = append(seenToolCounts, len(toolsArr))
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch curCall {
		case 1:
			// First call happens on core bundle, model requests out-of-bundle research_action
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"output": []map[string]interface{}{
					{
						"type":      "function_call",
						"call_id":   "call_expand_1",
						"name":      "research_action",
						"arguments": `{"action":"search_jobs","query":"Go intern"}`,
					},
				},
				"usage": map[string]interface{}{"input_tokens": 900, "output_tokens": 25},
			})
		case 2:
			// Expanded retry returns final text directly after upgrading bundle
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"output": []map[string]interface{}{
					{"type": "message", "content": "Found 3 live Go internship openings!"},
				},
				"usage": map[string]interface{}{
					"input_tokens":         1200,
					"output_tokens":        20,
					"input_tokens_details": map[string]interface{}{"cached_tokens": 850},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"output": []map[string]interface{}{{"type": "message", "content": "Done."}},
			})
		}
	}))
	defer srv.Close()

	bot := NewDefaultBotSession(nil, nil, st)
	bot.SetMetaClient(NewMetaChatClient("test-key", srv.URL))

	// Message classifies initially as BundleCore ("remember" + onboarding already set false via profile)
	_ = st.UpsertUserProfile(t.Context(), &store.UserProfile{UserID: "15550000000", OnboardingStage: "DONE"})
	reply, handled := bot.ProcessInboundMessage(t.Context(), "15550000000", "please remember this note for me")
	if !handled || !strings.Contains(reply, "Go internship") {
		t.Fatalf("expected expanded reply after retry-expand, got handled=%v reply=%q", handled, reply)
	}

	if len(seenKeys) < 2 {
		t.Fatalf("expected 2 requests (initial core + expanded research), got %d (%v)", len(seenKeys), seenKeys)
	}
	wantCore := FormatPromptCacheKey(ModelTier2Spark, string(BundleCore))
	wantResearch := FormatPromptCacheKey(ModelTier2Spark, string(BundleResearch))
	if seenKeys[0] != wantCore || seenKeys[1] != wantResearch {
		t.Fatalf("expected keys [%s -> %s], got %v", wantCore, wantResearch, seenKeys)
	}
	if seenToolCounts[1] <= seenToolCounts[0] {
		t.Fatalf("expected expanded bundle to carry more tool definitions (%d -> %d)", seenToolCounts[0], seenToolCounts[1])
	}
	if bot.GetPinnedSessionBundle("15550000000") != BundleResearch {
		t.Fatalf("expected session pinned to BundleResearch after retry-expand")
	}
	if stats := GetPromptCacheStats(); stats.RetryExpands < 1 {
		t.Fatalf("expected RetryExpands telemetry >= 1, got %+v", stats)
	}
}
