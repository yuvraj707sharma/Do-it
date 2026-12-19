package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
)

type mockSender struct {
	mu       sync.Mutex
	messages []struct {
		to   string
		text string
	}
}

func (m *mockSender) SendMessage(ctx context.Context, to, text, replyToMessageID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.messages = append(m.messages, struct {
		to   string
		text string
	}{to: to, text: text})
	return "mock_msg_id", nil
}

func (m *mockSender) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.messages)
}

func TestDaemon_QuietHoursGating(t *testing.T) {
	// 11:30 PM IST -> Quiet
	quietTime := time.Date(2026, 11, 24, 23, 30, 0, 0, LocIST)
	if !IsQuietHours(quietTime) {
		t.Fatalf("expected 11:30 PM IST to be quiet hours")
	}

	// 06:15 AM IST -> Quiet
	earlyMorning := time.Date(2026, 11, 24, 6, 15, 0, 0, LocIST)
	if !IsQuietHours(earlyMorning) {
		t.Fatalf("expected 06:15 AM IST to be quiet hours")
	}

	// 02:00 PM IST -> Active (Not quiet)
	dayTime := time.Date(2026, 11, 24, 14, 0, 0, 0, LocIST)
	if IsQuietHours(dayTime) {
		t.Fatalf("expected 02:00 PM IST to NOT be quiet hours")
	}
}

func TestDaemon_ScheduledTaskFiringAndRepeating(t *testing.T) {
	st := store.NewInMemoryStore()
	sender := &mockSender{}
	sc := NewScheduler(st, nil, sender, nil, nil)
	ctx := context.Background()
	now := time.Date(2026, 11, 24, 15, 0, 0, 0, LocIST)

	// Add a due task (one-off)
	task1 := &store.ScheduledTask{
		ID:        "task_one_off",
		UserID:    "user_1",
		Title:     "Submit tax documents",
		DueAt:     now.Add(-1 * time.Minute),
		Status:    "PENDING",
		CreatedAt: now.Add(-1 * time.Hour),
	}
	_ = st.CreateScheduledTask(ctx, task1)

	// Add a repeating task (daily)
	task2 := &store.ScheduledTask{
		ID:         "task_daily",
		UserID:     "user_1",
		Title:      "Daily sync meeting",
		DueAt:      now.Add(-2 * time.Minute),
		RepeatRule: "daily",
		Status:     "PENDING",
		CreatedAt:  now.Add(-24 * time.Hour),
	}
	_ = st.CreateScheduledTask(ctx, task2)

	sc.RunTick(ctx, now)

	if sender.count() != 2 {
		t.Fatalf("expected 2 reminders sent, got: %d", sender.count())
	}

	// Verify task1 marked completed
	tasks, _ := st.ListScheduledTasks(ctx, "user_1")
	foundTask1 := false
	foundTask2 := false
	for _, tk := range tasks {
		if tk.ID == "task_one_off" {
			foundTask1 = true
		}
		if tk.ID == "task_daily" {
			foundTask2 = true
			if !tk.DueAt.After(now) {
				t.Fatalf("expected daily task to be advanced to next day, got due: %v", tk.DueAt)
			}
		}
	}
	if foundTask1 {
		t.Fatalf("expected task1 to be completed and removed from pending list")
	}
	if !foundTask2 {
		t.Fatalf("expected repeating task2 to remain pending with next due date")
	}
}

func TestDaemon_CommitmentNagCadenceAndDailyLimit(t *testing.T) {
	st := store.NewInMemoryStore()
	sender := &mockSender{}
	sc := NewScheduler(st, nil, sender, nil, nil)
	ctx := context.Background()

	// 2:00 PM IST (Active hours)
	baseTime := time.Date(2026, 11, 24, 14, 0, 0, 0, LocIST)

	comm := &store.Commitment{
		ID:        "comm_test",
		UserID:    "user_comm",
		Summary:   "Deliver architecture review notes",
		DueAt:     baseTime.Add(-10 * time.Minute),
		NagMin:    30,
		NagCount:  0,
		LastNagAt: baseTime.Add(-40 * time.Minute),
		Status:    "OPEN",
		CreatedAt: baseTime.Add(-2 * time.Hour),
	}
	_ = st.CreateCommitment(ctx, comm)

	// Tick 1: Should nag
	sc.RunTick(ctx, baseTime)
	if sender.count() != 1 {
		t.Fatalf("expected 1 nag, got: %d", sender.count())
	}
	if !strings.Contains(sender.messages[0].text, "Deliver architecture review notes") {
		t.Fatalf("unexpected nag text: %s", sender.messages[0].text)
	}

	// Tick 2: 10 mins later (NagMin = 30m) -> should NOT nag
	sc.RunTick(ctx, baseTime.Add(10*time.Minute))
	if sender.count() != 1 {
		t.Fatalf("expected no additional nag before 30m, got: %d", sender.count())
	}

	// Fast forward 5 nudges to hit daily cap
	for i := 1; i <= 6; i++ {
		tStep := baseTime.Add(time.Duration(i*35) * time.Minute)
		sc.RunTick(ctx, tStep)
	}

	// Daily cap is MaxDailyNudgesPerUser = 5. Total nags should not exceed 5!
	if sender.count() > MaxDailyNudgesPerUser {
		t.Fatalf("expected at most %d nudges due to daily cap, got: %d", MaxDailyNudgesPerUser, sender.count())
	}
}

func TestDaemon_QuietHoursSkipsCommitments(t *testing.T) {
	st := store.NewInMemoryStore()
	sender := &mockSender{}
	sc := NewScheduler(st, nil, sender, nil, nil)
	ctx := context.Background()

	// 11:30 PM IST (Quiet hours)
	quietTime := time.Date(2026, 11, 24, 23, 30, 0, 0, LocIST)

	comm := &store.Commitment{
		ID:        "comm_quiet",
		UserID:    "user_quiet",
		Summary:   "Non-urgent commitment",
		DueAt:     quietTime.Add(-1 * time.Hour),
		NagMin:    15,
		NagCount:  0,
		LastNagAt: quietTime.Add(-1 * time.Hour),
		Status:    "OPEN",
	}
	_ = st.CreateCommitment(ctx, comm)

	sc.RunTick(ctx, quietTime)

	// Should not have sent any message during quiet hours
	if sender.count() != 0 {
		t.Fatalf("expected zero nags during quiet hours, got: %d", sender.count())
	}
}

func TestDaemon_QuietHoursDeliversExplicitScheduledTasks(t *testing.T) {
	st := store.NewInMemoryStore()
	sender := &mockSender{}
	sc := NewScheduler(st, nil, sender, nil, nil)
	ctx := context.Background()

	// 11:30 PM IST (Quiet hours - 11 PM to 7 AM)
	quietTime := time.Date(2026, 11, 24, 23, 30, 0, 0, LocIST)

	// An explicit user reminder is due at 11:30 PM IST
	task := &store.ScheduledTask{
		ID:        "task_explicit_night",
		UserID:    "user_night",
		Title:     "Take night medicine",
		DueAt:     quietTime.Add(-1 * time.Minute),
		Status:    "PENDING",
		CreatedAt: quietTime.Add(-2 * time.Hour),
	}
	_ = st.CreateScheduledTask(ctx, task)

	sc.RunTick(ctx, quietTime)

	// Invariant: Explicit user-scheduled tasks must ALWAYS deliver, even during quiet hours!
	if sender.count() != 1 {
		t.Fatalf("expected explicit task to deliver during quiet hours, got count=%d", sender.count())
	}
	if !strings.Contains(sender.messages[0].text, "Take night medicine") {
		t.Fatalf("unexpected message delivered: %s", sender.messages[0].text)
	}
}

func TestHumanizeTaskReminder(t *testing.T) {
	cases := []struct {
		input    string
		expected string
	}{
		{"remind me to take bicasool capsule", "Hey, time to take bicasool capsule ⏰"},
		{"remind me call mom", "Hey, time to call mom ⏰"},
		{"reminder to check email", "Hey, time to check email ⏰"},
		{"submit proposal", "Hey, time to submit proposal ⏰"},
		{"Review price quote from vendor", "Hey, time to Review price quote from vendor ⏰"},
		{"Daily 7 AM morning quote", "Hey, time to Daily 7 AM morning quote ⏰"},
		{"", "Hey, time to check in on your task ⏰"},
	}

	for _, tc := range cases {
		got := HumanizeTaskReminder(tc.input)
		if got != tc.expected {
			t.Errorf("HumanizeTaskReminder(%q) = %q; want %q", tc.input, got, tc.expected)
		}
	}
}

func TestDaemon_ScheduledTaskDeduplication(t *testing.T) {
	st := store.NewInMemoryStore()
	sender := &mockSender{}
	sc := NewScheduler(st, nil, sender, nil, nil)
	ctx := context.Background()
	now := time.Date(2026, 11, 24, 15, 0, 0, 0, LocIST)

	// Two identical tasks due at the same time
	task1 := &store.ScheduledTask{
		ID:        "task_dup_1",
		UserID:    "user_1",
		Title:     "take bicasool capsule",
		DueAt:     now.Add(-10 * time.Second),
		Status:    "PENDING",
		CreatedAt: now.Add(-5 * time.Minute),
	}
	task2 := &store.ScheduledTask{
		ID:        "task_dup_2",
		UserID:    "user_1",
		Title:     "take bicasool capsule",
		DueAt:     now.Add(-5 * time.Second),
		Status:    "PENDING",
		CreatedAt: now.Add(-3 * time.Minute),
	}
	_ = st.CreateScheduledTask(ctx, task1)
	_ = st.CreateScheduledTask(ctx, task2)

	sc.RunTick(ctx, now)

	// Only 1 reminder should be sent to user_1, not 2
	if sender.count() != 1 {
		t.Fatalf("expected exactly 1 deduplicated reminder, got %d", sender.count())
	}
	if sender.messages[0].text != "Hey, time to take bicasool capsule ⏰" {
		t.Fatalf("unexpected message text: %q", sender.messages[0].text)
	}
}

func TestDaemon_CommitmentNextNagAtMaxNagsAndSuppression(t *testing.T) {
	st := store.NewInMemoryStore()
	sender := &mockSender{}
	sc := NewScheduler(st, nil, sender, nil, nil)
	ctx := context.Background()

	baseTime := time.Date(2026, 11, 24, 14, 0, 0, 0, LocIST)
	comm := &store.Commitment{
		ID:          "comm_max",
		UserID:      "user_max",
		Summary:     "Check deployment logs",
		DueAt:       baseTime,
		NagMin:      5,
		MaxNags:     3,
		AckRequired: true,
		Status:      "OPEN",
	}
	if err := st.CreateCommitment(ctx, comm); err != nil {
		t.Fatalf("CreateCommitment failed: %v", err)
	}

	// Nag 1 at baseTime
	sc.RunTick(ctx, baseTime)
	if sender.count() != 1 {
		t.Fatalf("expected nag 1 at due_at, got %d", sender.count())
	}

	// +3m: next_nag_at is +5m, must NOT nag
	sc.RunTick(ctx, baseTime.Add(3*time.Minute))
	if sender.count() != 1 {
		t.Fatalf("expected no nag at +3m, got %d", sender.count())
	}

	// +5m: Nag 2
	sc.RunTick(ctx, baseTime.Add(5*time.Minute))
	if sender.count() != 2 {
		t.Fatalf("expected nag 2 at +5m, got %d", sender.count())
	}

	// +10m: Nag 3 (reaches max_nags=3 -> final stand-down message)
	sc.RunTick(ctx, baseTime.Add(10*time.Minute))
	if sender.count() != 3 {
		t.Fatalf("expected nag 3 at +10m, got %d", sender.count())
	}
	if !strings.Contains(sender.messages[2].text, "Standing down on Check deployment logs") {
		t.Fatalf("expected standing down message at max_nags, got: %s", sender.messages[2].text)
	}

	// +20m: must NOT nag anymore after max_nags reached
	sc.RunTick(ctx, baseTime.Add(20*time.Minute))
	if sender.count() != 3 {
		t.Fatalf("expected no nag after max_nags, got %d", sender.count())
	}

	// Verify suppression + dismiss stop further nags
	comm2 := &store.Commitment{
		ID:          "comm_supp",
		UserID:      "user_supp",
		Summary:     "Review PR",
		DueAt:       baseTime,
		NagMin:      5,
		MaxNags:     10,
		AckRequired: true,
		Status:      "OPEN",
	}
	_ = st.CreateCommitment(ctx, comm2)
	_ = st.SetUserNagsSuppressedUntil(ctx, "user_supp", baseTime.Add(2*time.Hour))
	sc.RunTick(ctx, baseTime.Add(30*time.Minute))
	if sender.count() != 3 {
		t.Fatalf("expected suppressed user to receive 0 nags, got %d", sender.count()-3)
	}

	// Clear suppression and complete commitment -> still 0 nags
	_ = st.SetUserNagsSuppressedUntil(ctx, "user_supp", baseTime.Add(-1*time.Minute))
	if _, err := st.CompleteLatestCommitment(ctx, "user_supp"); err != nil {
		t.Fatalf("CompleteLatestCommitment failed: %v", err)
	}
	sc.RunTick(ctx, baseTime.Add(31*time.Minute))
	if sender.count() != 3 {
		t.Fatalf("expected completed commitment to receive 0 nags, got %d", sender.count()-3)
	}
}

func TestDaemon_PersonalizedMorningBriefing(t *testing.T) {
	st := store.NewInMemoryStore()
	sender := &mockSender{}
	ctx := context.Background()

	userID := "15550000000"
	st.SetPrimaryPhone(userID)
	_ = st.BootstrapAdminUser(ctx, userID)
	_ = st.UpsertUserProfile(ctx, &store.UserProfile{
		UserID:          userID,
		Name:            "Rohan Verma",
		WakeTime:        "07:30",
		OnboardingStage: "DONE",
	})

	morning := time.Date(2026, 11, 24, 7, 40, 0, 0, LocIST)
	_ = st.CreateCommitment(ctx, &store.Commitment{
		ID:      "comm_morn",
		UserID:  userID,
		Summary: "Solve 2 LeetCode DP problems",
		DueAt:   morning.Add(4 * time.Hour),
		Status:  "OPEN",
	})
	_ = st.CreateScheduledTask(ctx, &store.ScheduledTask{
		ID:     "task_morn",
		UserID: userID,
		Title:  "Submit DAA lab",
		DueAt:  morning.Add(2 * time.Hour),
		Status: "PENDING",
	})

	sc := NewScheduler(st, nil, sender, nil, nil)

	// Before wake_time (07:15 IST) -> should NOT send
	sc.RunTick(ctx, time.Date(2026, 11, 24, 7, 15, 0, 0, LocIST))
	if sender.count() != 0 {
		t.Fatalf("expected 0 briefings before wake_time, got %d", sender.count())
	}

	// Within [07:30, 08:00) IST -> sends personalized briefing
	sc.RunTick(ctx, morning)
	if sender.count() != 1 {
		t.Fatalf("expected 1 morning briefing, got %d", sender.count())
	}
	msg := sender.messages[0].text
	if !strings.Contains(msg, "Good morning Rohan!") ||
		!strings.Contains(msg, "Solve 2 LeetCode DP problems") ||
		!strings.Contains(msg, "Submit DAA lab") ||
		strings.Contains(msg, "Yuvraj") {
		t.Fatalf("unexpected morning briefing content: %s", msg)
	}

	// Second tick same morning -> deduped (still 1)
	sc.RunTick(ctx, morning.Add(5*time.Minute))
	if sender.count() != 1 {
		t.Fatalf("expected morning briefing deduped same day, got %d", sender.count())
	}
}

func TestDaemon_NoUnsolicitedMorningQuoteSpam(t *testing.T) {
	st := store.NewInMemoryStore()
	sender := &mockSender{}
	ctx := context.Background()

	userID := "15550000000"
	st.SetPrimaryPhone(userID)
	_ = st.BootstrapAdminUser(ctx, userID)
	_ = st.UpsertUserProfile(ctx, &store.UserProfile{
		UserID:          userID,
		Name:            "Yuvraj",
		WakeTime:        "08:00",
		OnboardingStage: "DONE",
	})

	// Inside wake window, but user has zero commitments, zero due tasks, zero calendar, and no morning preference
	sc := NewScheduler(st, nil, sender, nil, nil)
	morning := time.Date(2026, 11, 24, 8, 10, 0, 0, LocIST)
	sc.RunTick(ctx, morning)
	if sender.count() != 0 {
		t.Fatalf("expected 0 unsolicited morning messages for idle user, got %d (%+v)", sender.count(), sender.messages)
	}
}

func TestDaemon_DynamicMorningBriefingWithGenerator(t *testing.T) {
	st := store.NewInMemoryStore()
	sender := &mockSender{}
	ctx := context.Background()

	userID := "15550000000"
	st.SetPrimaryPhone(userID)
	_ = st.BootstrapAdminUser(ctx, userID)
	_ = st.UpsertUserProfile(ctx, &store.UserProfile{
		UserID:          userID,
		Name:            "Yuvraj Sharma",
		WakeTime:        "07:00",
		Occupation:      "CS Student",
		OnboardingStage: "DONE",
	})
	_, _ = st.SaveUserMemory(ctx, userID, "User wants a short morning check-in focused on Java exam prep", "preference")

	morning := time.Date(2026, 11, 24, 7, 10, 0, 0, LocIST)
	_ = st.CreateScheduledTask(ctx, &store.ScheduledTask{
		ID:     "task_java",
		UserID: userID,
		Title:  "Revise DBMS Unit 3",
		DueAt:  morning.Add(2 * time.Hour),
		Status: "PENDING",
	})

	sc := NewScheduler(st, nil, sender, nil, nil)
	var capturedPrompt string
	sc.SetBriefingGenerator(func(ctx context.Context, sysPrompt, userPrompt string) (string, error) {
		capturedPrompt = userPrompt
		return "Morning Yuvraj! Exam prep day — you've got DBMS Unit 3 lined up at 9:10 AM. Ready to roll?", nil
	})

	sc.RunTick(ctx, morning)
	if sender.count() != 1 {
		t.Fatalf("expected 1 dynamic briefing, got %d", sender.count())
	}
	if !strings.Contains(capturedPrompt, "Yuvraj") || !strings.Contains(capturedPrompt, "Java exam prep") || !strings.Contains(capturedPrompt, "Revise DBMS Unit 3") {
		t.Fatalf("expected real context in generator prompt, got:\n%s", capturedPrompt)
	}
	if !strings.Contains(sender.messages[0].text, "DBMS Unit 3") {
		t.Fatalf("expected generated briefing message, got: %s", sender.messages[0].text)
	}
}

func TestDaemon_MorningQuoteTaskPreventsDuplicateMorningBriefing(t *testing.T) {
	st := store.NewInMemoryStore()
	sender := &mockSender{}
	ctx := context.Background()

	userID := "15550000000"
	st.SetPrimaryPhone(userID)
	_ = st.BootstrapAdminUser(ctx, userID)
	_ = st.UpsertUserProfile(ctx, &store.UserProfile{
		UserID:          userID,
		Name:            "Yuvraj",
		WakeTime:        "08:00",
		OnboardingStage: "DONE",
	})
	_, _ = st.SaveUserMemory(ctx, userID, "User wants daily 7am morning motivational quote", "preference")

	due7am := time.Date(2026, 12, 2, 7, 0, 0, 0, LocIST)
	_ = st.CreateScheduledTask(ctx, &store.ScheduledTask{
		ID:         "task_7am_quote",
		UserID:     userID,
		Title:      "Daily morning quote",
		DueAt:      due7am,
		RepeatRule: "daily",
		Status:     "PENDING",
	})

	sc := NewScheduler(st, nil, sender, nil, nil)
	sc.SetBriefingGenerator(func(ctx context.Context, sysPrompt, userPrompt string) (string, error) {
		return "Good morning Yuvraj — keep shipping!", nil
	})

	// 1. 7:00 AM quote task fires -> exactly 1 message
	sc.RunTick(ctx, due7am)
	if sender.count() != 1 {
		t.Fatalf("expected 1 message at 7:00 AM, got %d", sender.count())
	}

	// 2. Even after simulated restart at 8:00 AM WakeTime, morning briefing must NOT fire a 2nd quote
	scRestarted := NewScheduler(st, nil, sender, nil, nil)
	scRestarted.SetBriefingGenerator(func(ctx context.Context, sysPrompt, userPrompt string) (string, error) {
		return "Second quote should not be sent", nil
	})
	scRestarted.RunTick(ctx, time.Date(2026, 12, 2, 8, 5, 0, 0, LocIST))
	if sender.count() != 1 {
		t.Fatalf("expected NO second morning quote/briefing at 8:05 AM, got %d messages: %+v", sender.count(), sender.messages)
	}
}

func TestDaemon_VIPEmailsRespectMemoryMuteAndPersistDedupe(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()

	// Mock Gmail API returning 1 non-automated unread IMPORTANT email
	gmailSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/messages") {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"messages": []map[string]string{{"id": "msg_vip_1"}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"snippet": "Hey, can we catch up on the resume?",
			"payload": map[string]interface{}{
				"headers": []map[string]string{
					{"name": "From", "value": "Recruiter <recruiter@company.com>"},
					{"name": "Subject", "value": "Interview Schedule"},
				},
			},
		})
	}))
	defer gmailSrv.Close()

	vault, _ := sentinel.NewVault([]byte("01234567890123456789012345678901"))
	vault.SetStore(st)

	// User A: had a legacy memory mute saved before PrefEmailPushAlerts existed -> must receive 0 pushes and auto-backfill PrefEmailPushAlerts=false
	mutedUser := "15550000002"
	_ = st.ApproveUser(ctx, mutedUser)
	_ = st.UpsertUserProfile(ctx, &store.UserProfile{UserID: mutedUser, Name: "Tushar", OnboardingStage: "DONE"})
	_, _ = st.SaveUserMemory(ctx, mutedUser, "User asked not to send proactive incoming email alerts on WhatsApp; only check when asked.", "preference")
	_ = vault.StoreOAuthToken(ctx, mutedUser, "google", &sentinel.OAuthTokenData{
		AccessToken: "tok-muted",
		ExpiresAt:   time.Now().Add(time.Hour),
	})

	sender := &mockSender{}
	now := time.Date(2026, 12, 2, 9, 0, 0, 0, LocIST)

	// Test muted user first -> 0 pushes and auto-backfill PrefEmailPushAlerts=false
	st.SetPrimaryPhone(mutedUser)
	sc1 := NewScheduler(st, vault, sender, nil, nil)
	sc1.SetBaseURLs("", gmailSrv.URL)
	sc1.processVIPWorkspace(ctx, now)
	if sender.count() != 0 {
		t.Fatalf("expected 0 VIP alerts for muted user %s, got: %+v", mutedUser, sender.messages)
	}
	if pref, err := st.GetPreferenceBool(ctx, mutedUser, store.PrefEmailPushAlerts, true); err != nil || pref {
		t.Fatalf("expected legacy mute memory to auto-backfill PrefEmailPushAlerts=false, got %v err=%v", pref, err)
	}

	// User B: normal active user -> must receive msg_vip_1 ONCE, and zero times after restart
	normalUser := "15550000000"
	_ = st.BootstrapAdminUser(ctx, normalUser)
	_ = vault.StoreOAuthToken(ctx, normalUser, "google", &sentinel.OAuthTokenData{
		AccessToken: "tok-normal",
		ExpiresAt:   time.Now().Add(time.Hour),
	})
	st.SetPrimaryPhone(normalUser)
	sc1.processVIPWorkspace(ctx, now)
	if sender.count() != 1 || sender.messages[0].to != normalUser {
		t.Fatalf("expected exactly 1 VIP alert for %s, got: %+v", normalUser, sender.messages)
	}

	// Simulate server restart (fresh Scheduler with empty RAM alertedEmails) -> msg_vip_1 must NOT re-send
	sc2 := NewScheduler(st, vault, sender, nil, nil)
	sc2.SetBaseURLs("", gmailSrv.URL)
	sc2.processVIPWorkspace(ctx, now.Add(20*time.Minute))
	if sender.count() != 1 {
		t.Fatalf("expected persistent vip_email marker to block duplicate alert after restart, got %d messages", sender.count())
	}
}
