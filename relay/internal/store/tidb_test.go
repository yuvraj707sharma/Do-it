package store

import (
	"context"
	"testing"
	"time"
)

func TestInMemoryStore_UserStatusGating(t *testing.T) {
	s := NewInMemoryStore()
	ctx := context.Background()

	phone := "15551234567"

	// Initially unknown numbers default to WAITLIST (gated access)
	status, err := s.GetUserStatus(ctx, phone)
	if err != nil {
		t.Fatalf("unexpected error getting status: %v", err)
	}
	if status != UserStatusWaitlist {
		t.Fatalf("expected Waitlist status initially, got %v", status)
	}

	// Change to ACTIVE
	err = s.SetUserStatus(ctx, phone, UserStatusActive)
	if err != nil {
		t.Fatalf("unexpected error setting status: %v", err)
	}

	status, err = s.GetUserStatus(ctx, phone)
	if err != nil {
		t.Fatalf("unexpected error getting status: %v", err)
	}
	if status != UserStatusActive {
		t.Fatalf("expected Active status, got %v", status)
	}

	// Change to SUSPENDED
	err = s.SetUserStatus(ctx, phone, UserStatusSuspended)
	if err != nil {
		t.Fatalf("unexpected error setting status: %v", err)
	}

	status, err = s.GetUserStatus(ctx, phone)
	if err != nil {
		t.Fatalf("unexpected error getting status: %v", err)
	}
	if status != UserStatusSuspended && status != UserStatusBlocked {
		t.Fatalf("expected Suspended/Blocked status, got %v", status)
	}
}

func TestInMemoryStore_OAuthStateSingleUse(t *testing.T) {
	s := NewInMemoryStore()
	ctx := context.Background()
	userID := "15550000000"

	// 1. Create OAuth State
	rawState, err := s.CreateOAuthState(ctx, userID, "google")
	if err != nil {
		t.Fatalf("failed to create oauth state: %v", err)
	}
	if len(rawState) != 64 { // 32 bytes hex encoded = 64 characters
		t.Fatalf("expected 64 character hex state, got %d chars: %s", len(rawState), rawState)
	}

	// 2. Validate and consume
	consumedUser, _, err := s.ValidateAndConsumeOAuthState(ctx, rawState, "google")
	if err != nil {
		t.Fatalf("failed to validate oauth state: %v", err)
	}
	if consumedUser != userID {
		t.Fatalf("expected user %s, got %s", userID, consumedUser)
	}

	// 3. Replay attack must fail (single-use invariant)
	_, _, err = s.ValidateAndConsumeOAuthState(ctx, rawState, "google")
	if err != ErrOAuthStateUsed {
		t.Fatalf("expected ErrOAuthStateUsed on replay, got: %v", err)
	}

	// 4. Mismatched provider must fail
	rawState2, _ := s.CreateOAuthState(ctx, userID, "google")
	_, _, err = s.ValidateAndConsumeOAuthState(ctx, rawState2, "linkedin")
	if err != ErrOAuthStateNotFound {
		t.Fatalf("expected ErrOAuthStateNotFound on provider mismatch, got: %v", err)
	}
}

func TestInMemoryStore_ConversationTurns(t *testing.T) {
	s := NewInMemoryStore()
	ctx := context.Background()
	userID := "15550000000"

	_ = s.SaveConversationTurn(ctx, userID, "user", "Hello")
	_ = s.SaveConversationTurn(ctx, userID, "assistant", "Hi there")
	_ = s.SaveConversationTurn(ctx, userID, "user", "What is my schedule?")
	_ = s.SaveConversationTurn(ctx, userID, "assistant", "You have 2 meetings today.")

	// Retrieve last 2 turns
	turns, err := s.GetRecentConversationTurns(ctx, userID, 2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(turns) != 2 {
		t.Fatalf("expected 2 turns, got: %d", len(turns))
	}
	// Check chronological order (oldest first among the sliced 2)
	if turns[0].Role != "user" || turns[0].Content != "What is my schedule?" {
		t.Fatalf("unexpected turn 0: %+v", turns[0])
	}
	if turns[1].Role != "assistant" || turns[1].Content != "You have 2 meetings today." {
		t.Fatalf("unexpected turn 1: %+v", turns[1])
	}
}

func TestStore_PhoneValidation(t *testing.T) {
	// Valid numbers with country code
	validCases := []string{
		"+919876543210",
		"+14155552671",
		"919876543210",
		"+447911123456",
		"+91 98765-43210",
	}
	for _, tc := range validCases {
		digits, err := ValidateInternationalPhone(tc)
		if err != nil {
			t.Fatalf("expected %s to be valid, got error: %v", tc, err)
		}
		if len(digits) < 10 || len(digits) > 15 {
			t.Fatalf("invalid digits length %d for %s", len(digits), tc)
		}
	}

	// Invalid numbers (10 digits without country code or invalid characters)
	invalidCases := []string{
		"9876543210", // 10 digits without + or country code
		"12345",      // too short
		"abcdefghijk",
		"",
	}
	for _, tc := range invalidCases {
		_, err := ValidateInternationalPhone(tc)
		if err == nil {
			t.Fatalf("expected %s to fail validation, but it passed", tc)
		}
	}
}

func TestInMemoryStore_WaitlistUpsertAndIdempotency(t *testing.T) {
	s := NewInMemoryStore()
	ctx := context.Background()

	phone := "919876543210"
	name := "Alice Founder"
	email := "alice@example.com"
	useCase := "Founder / CEO - WhatsApp automated scheduling"

	// 1. Initial waitlist registration
	isNew, state, err := s.UpsertWaitlistUser(ctx, phone, name, email, useCase, "web_form")
	if err != nil {
		t.Fatalf("failed initial upsert: %v", err)
	}
	if !isNew {
		t.Fatalf("expected isNew = true for fresh user")
	}
	if state != "WAITLIST" {
		t.Fatalf("expected state = WAITLIST, got %s", state)
	}

	// Check status
	status, err := s.GetUserStatus(ctx, phone)
	if err != nil || status != UserStatusWaitlist {
		t.Fatalf("expected UserStatusWaitlist, got %v (err: %v)", status, err)
	}

	// 2. Duplicate registration with updated name/email (idempotent, does not downgrade)
	isNew2, state2, err := s.UpsertWaitlistUser(ctx, phone, "Alice Updated", "alice2@example.com", useCase, "web_form")
	if err != nil {
		t.Fatalf("failed duplicate upsert: %v", err)
	}
	if isNew2 {
		t.Fatalf("expected isNew = false for existing user")
	}
	if state2 != "WAITLIST" {
		t.Fatalf("expected state = WAITLIST, got %s", state2)
	}

	// 3. Approve user -> ACTIVE
	if err := s.ApproveUser(ctx, phone); err != nil {
		t.Fatalf("failed to approve user: %v", err)
	}
	status, err = s.GetUserStatus(ctx, phone)
	if err != nil || status != UserStatusActive {
		t.Fatalf("expected UserStatusActive after approval, got %v", status)
	}

	// 4. Re-registration of ACTIVE user must never downgrade to WAITLIST
	isNew3, state3, err := s.UpsertWaitlistUser(ctx, phone, "Alice Active", "alice_active@example.com", useCase, "web_form")
	if err != nil {
		t.Fatalf("failed upsert for active user: %v", err)
	}
	if isNew3 {
		t.Fatalf("expected isNew = false for active user")
	}
	if state3 != "ACTIVE" {
		t.Fatalf("expected state = ACTIVE (never downgrade), got %s", state3)
	}

	// 5. Admin listing and stats
	dateIST := GetISTDate()
	_ = s.RecordDailyUsage(ctx, phone, dateIST, 100, 50, 20, 0.015)

	users, stats, err := s.ListUsersForAdmin(ctx, dateIST)
	if err != nil {
		t.Fatalf("failed ListUsersForAdmin: %v", err)
	}
	if stats.ActiveCount != 1 {
		t.Fatalf("expected 1 active user, got %d", stats.ActiveCount)
	}
	if stats.TotalSpendIST < 0.014 {
		t.Fatalf("expected spend recorded in stats, got %f", stats.TotalSpendIST)
	}
	if len(users) != 1 {
		t.Fatalf("expected 1 user in admin listing, got %d", len(users))
	}

	// 6. Reset user budget
	if err := s.ResetUserBudget(ctx, phone, dateIST); err != nil {
		t.Fatalf("failed ResetUserBudget: %v", err)
	}
	spend, _ := s.GetDailySpend(ctx, phone, dateIST)
	if spend != 0.0 {
		t.Fatalf("expected spend reset to 0.0, got %f", spend)
	}

	// 7. Revoke user -> BLOCKED
	if err := s.RevokeUser(ctx, phone); err != nil {
		t.Fatalf("failed RevokeUser: %v", err)
	}
	status, err = s.GetUserStatus(ctx, phone)
	if err != nil || status != UserStatusBlocked {
		t.Fatalf("expected UserStatusBlocked after revoke, got %v", status)
	}

	// 8. Waitlist inbound notice once
	newPhone := "919999888877"
	isFirst, err := s.GetOrRecordWaitlistInbound(ctx, newPhone, "Bob")
	if err != nil || !isFirst {
		t.Fatalf("expected isFirst = true for initial WhatsApp message")
	}
	isSecond, err := s.GetOrRecordWaitlistInbound(ctx, newPhone, "Bob")
	if err != nil || isSecond {
		t.Fatalf("expected isSecond = false for subsequent WhatsApp message")
	}

	// 9. RecordUserInbound and Name Persistence
	inboundPhone := "919216637236"
	if err := s.RecordUserInbound(ctx, inboundPhone, "Rohan Verma"); err != nil {
		t.Fatalf("failed RecordUserInbound: %v", err)
	}
	records, _, err := s.ListUsersForAdmin(ctx, dateIST)
	if err != nil {
		t.Fatalf("failed ListUsersForAdmin: %v", err)
	}
	foundInbound := false
	for _, u := range records {
		if u.Phone == inboundPhone {
			foundInbound = true
			if u.Name != "Rohan Verma" {
				t.Fatalf("expected Name 'Rohan Verma', got %q", u.Name)
			}
		}
	}
	if !foundInbound {
		t.Fatalf("expected user %s in admin records", inboundPhone)
	}

	// 10. ApproveUserWithName
	if err := s.ApproveUserWithName(ctx, inboundPhone, "Rohan V."); err != nil {
		t.Fatalf("failed ApproveUserWithName: %v", err)
	}
	records, _, _ = s.ListUsersForAdmin(ctx, dateIST)
	for _, u := range records {
		if u.Phone == inboundPhone {
			if u.State != "ACTIVE" {
				t.Fatalf("expected State 'ACTIVE', got %s", u.State)
			}
			if u.Name != "Rohan V." {
				t.Fatalf("expected Name 'Rohan V.', got %q", u.Name)
			}
		}
	}

	// 11. GetUserRecord and UpdateUserName
	uRec, err := s.GetUserRecord(ctx, inboundPhone)
	if err != nil || uRec == nil {
		t.Fatalf("expected GetUserRecord success, got %v", err)
	}
	if uRec.Name != "Rohan V." {
		t.Fatalf("expected Name 'Rohan V.', got %q", uRec.Name)
	}

	if err := s.UpdateUserName(ctx, inboundPhone, "Rohan Sharma"); err != nil {
		t.Fatalf("failed UpdateUserName: %v", err)
	}
	uRec2, err := s.GetUserRecord(ctx, inboundPhone)
	if err != nil || uRec2 == nil {
		t.Fatalf("expected GetUserRecord success after update, got %v", err)
	}
	if uRec2.Name != "Rohan Sharma" {
		t.Fatalf("expected Name 'Rohan Sharma', got %q", uRec2.Name)
	}
}

func TestStore_UserBudgetCaps(t *testing.T) {
	s := NewInMemoryStore()
	ctx := context.Background()
	phone := "919999888877"

	// Initially no custom cap
	capUSD, found, err := s.GetUserBudgetCap(ctx, phone)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if found {
		t.Fatalf("expected no custom cap initially, got %f", capUSD)
	}

	// Set custom cap
	if err := s.SetUserBudgetCap(ctx, phone, 3.50); err != nil {
		t.Fatalf("failed to set cap: %v", err)
	}

	// Get custom cap
	capUSD, found, err = s.GetUserBudgetCap(ctx, phone)
	if err != nil || !found || capUSD != 3.50 {
		t.Fatalf("expected cap 3.50, got: %f (found: %v, err: %v)", capUSD, found, err)
	}

	// Set VIP unlimited
	vipPhone := "919111222333"
	if err := s.SetUserBudgetCap(ctx, vipPhone, 0); err != nil {
		t.Fatalf("failed to set VIP cap: %v", err)
	}

	allCaps, err := s.GetAllUserBudgetCaps(ctx)
	if err != nil {
		t.Fatalf("failed GetAllUserBudgetCaps: %v", err)
	}
	if len(allCaps) != 2 {
		t.Fatalf("expected 2 caps, got %d", len(allCaps))
	}
	if allCaps[phone] != 3.50 || allCaps[vipPhone] != 0 {
		t.Fatalf("unexpected allCaps contents: %v", allCaps)
	}
}

func TestBootstrapAdminUser_NoHardcodedQuoteTasks(t *testing.T) {
	s := NewInMemoryStore()
	ctx := context.Background()
	adminPhone := "15550000000"

	if err := s.BootstrapAdminUser(ctx, adminPhone); err != nil {
		t.Fatalf("BootstrapAdminUser failed: %v", err)
	}
	tasks, err := s.ListScheduledTasks(ctx, adminPhone)
	if err != nil {
		t.Fatalf("ListScheduledTasks failed: %v", err)
	}
	if len(tasks) != 0 {
		t.Fatalf("expected 0 auto-seeded tasks after BootstrapAdminUser, got %d", len(tasks))
	}
}

func TestPreferenceBool_EmailPushAlerts(t *testing.T) {
	s := NewInMemoryStore()
	ctx := context.Background()
	userID := "15550000002"

	got, err := s.GetPreferenceBool(ctx, userID, PrefEmailPushAlerts, true)
	if err != nil || !got {
		t.Fatalf("expected default true, got %v err=%v", got, err)
	}
	if err := s.SetPreferenceBool(ctx, userID, PrefEmailPushAlerts, false); err != nil {
		t.Fatalf("SetPreferenceBool: %v", err)
	}
	got, err = s.GetPreferenceBool(ctx, userID, PrefEmailPushAlerts, true)
	if err != nil || got {
		t.Fatalf("expected false after mute, got %v err=%v", got, err)
	}
	if err := s.SetPreferenceBool(ctx, userID, PrefEmailPushAlerts, true); err != nil {
		t.Fatalf("unmute: %v", err)
	}
	got, err = s.GetPreferenceBool(ctx, userID, PrefEmailPushAlerts, false)
	if err != nil || !got {
		t.Fatalf("expected true after unmute, got %v err=%v", got, err)
	}
}

func TestRepeatRulesAndWorkspaceArtifacts(t *testing.T) {
	if got := NormalizeRepeatRule("every 15 minutes"); got != "every_15m" {
		t.Fatalf("expected every_15m, got %q", got)
	}
	if got := NormalizeRepeatRule("every 1m"); got != "every_5m" {
		t.Fatalf("expected clamped minimum every_5m, got %q", got)
	}
	if dur, ok := ParseRepeatRuleDuration("every 15 minutes"); !ok || dur != 15*time.Minute {
		t.Fatalf("expected 15m duration, got dur=%v ok=%v", dur, ok)
	}
	if dur, ok := ParseRepeatRuleDuration("every 2 hours"); !ok || dur != 2*time.Hour {
		t.Fatalf("expected 2h duration, got dur=%v ok=%v", dur, ok)
	}

	s := NewInMemoryStore()
	ctx := context.Background()
	userID := "15550000000"
	_ = s.UpsertWorkspaceArtifact(ctx, &WorkspaceArtifact{
		UserID:       userID,
		ArtifactType: "sheet",
		ArtifactID:   "sheet_1",
		Title:        "Email Senders Tracker",
		URL:          "https://docs.google.com/spreadsheets/d/sheet_1/edit",
	})
	// Refresh without title must preserve existing Title
	_ = s.UpsertWorkspaceArtifact(ctx, &WorkspaceArtifact{
		UserID:       userID,
		ArtifactType: "sheet",
		ArtifactID:   "sheet_1",
	})
	arts, err := s.ListRecentWorkspaceArtifacts(ctx, userID, 10)
	if err != nil || len(arts) != 1 || arts[0].Title != "Email Senders Tracker" {
		t.Fatalf("expected preserved artifact title, got %+v err=%v", arts, err)
	}
}

func TestRecoverStaleRunningWork(t *testing.T) {
	s := NewInMemoryStore()
	ctx := context.Background()
	staleTime := time.Now().UTC().Add(-15 * time.Minute)

	s.inMemoryMu.Lock()
	s.inMemoryTasks["t_stuck"] = &ScheduledTask{
		ID: "t_stuck", UserID: "15550000000", Title: "Stuck task",
		DueAt: staleTime, Status: "SENDING",
	}
	s.inMemoryAgentJobs["j_stuck"] = &AgentJob{
		ID: "j_stuck", UserID: "15550000000", Title: "Stuck job", Instruction: "check",
		DueAt: staleTime, Status: "RUNNING", UpdatedAt: staleTime,
	}
	s.inMemoryMu.Unlock()

	n, err := s.RecoverStaleRunningWork(ctx, 5*time.Minute)
	if err != nil || n != 2 {
		t.Fatalf("expected 2 recovered items, got n=%d err=%v", n, err)
	}
	if s.inMemoryTasks["t_stuck"].Status != "PENDING" || s.inMemoryAgentJobs["j_stuck"].Status != "PENDING" {
		t.Fatalf("expected stuck items reset to PENDING, got task=%s job=%s",
			s.inMemoryTasks["t_stuck"].Status, s.inMemoryAgentJobs["j_stuck"].Status)
	}
}
