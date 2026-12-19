package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"duit.company/relay/internal/store"
)

func TestPhaseB_ScoringDemotionQuietHoursAndClosure(t *testing.T) {
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, LocIST)

	// 1. Interruption integer table: overdue implicit reminder -> urgency=3, conf=1, action=2 => 3*2+1+2=9 (>= 7 push)
	score, pushT, briefT := ScoreProactiveCandidate(ProactiveCandidate{
		TriggerClass:  "due_commitment",
		DueAt:         now.Add(-15 * time.Minute),
		IsExplicit:    false,
		Actionability: 2,
	}, nil, now)
	if score != 9 || pushT != 7 || briefT != 4 {
		t.Fatalf("expected score=9 push=7 brief=4, got score=%d push=%d brief=%d", score, pushT, briefT)
	}

	// 2. Two dismissals within 14d demote trigger_class (+3 threshold => push=10, brief=7)
	st := store.NewInMemoryStore()
	user := "15550000000"
	ctx := context.Background()
	_, _ = st.RecordTriggerDismissal(ctx, user, "due_commitment", now.Add(-24*time.Hour))
	stat, _ := st.RecordTriggerDismissal(ctx, user, "due_commitment", now.Add(-1*time.Hour))
	score2, pushT2, briefT2 := ScoreProactiveCandidate(ProactiveCandidate{
		TriggerClass:  "due_commitment",
		DueAt:         now.Add(-15 * time.Minute),
		IsExplicit:    false,
		Actionability: 2,
	}, stat, now)
	if pushT2 != 10 || briefT2 != 7 || score2 >= pushT2 {
		t.Fatalf("expected demoted push threshold=10 suppressing score=%d, got push=%d", score2, pushT2)
	}

	// 3. Quiet hours 22:00-08:00 local TZ
	night := time.Date(2026, 12, 13, 22, 30, 0, 0, LocIST)
	if !IsQuietHoursInTZ(night, "Asia/Kolkata") {
		t.Fatalf("expected 22:30 IST to be quiet hours")
	}
	day := time.Date(2026, 12, 13, 9, 15, 0, 0, LocIST)
	if IsQuietHoursInTZ(day, "Asia/Kolkata") {
		t.Fatalf("expected 09:15 IST not to be quiet hours")
	}

	// 4. Nightly closure pass auto-closes only confidence >= 0.85
	_ = st.CreateCommitment(ctx, &store.Commitment{ID: "C1", UserID: user, Summary: "Call Mom", DueAt: now})
	_ = st.CreateCommitment(ctx, &store.Commitment{ID: "C2", UserID: user, Summary: "Send tax docs", DueAt: now})
	_ = st.SaveConversationTurn(ctx, user, "user", "Just spoke with Mom about Dad's clinic timings!")
	_ = st.UpsertUserProfile(ctx, &store.UserProfile{UserID: user, Timezone: "Asia/Kolkata"})
	_ = st.SetUserStatus(ctx, user, store.UserStatusActive)

	sender := &mockSender{}
	sc := NewScheduler(st, nil, sender, nil, nil)
	sc.SetBriefingGenerator(func(ctx context.Context, sys, prompt string) (string, error) {
		if strings.Contains(prompt, `"close"`) {
			return `{"close":[{"id":"C1","confidence":0.92,"reason":"called mom"},{"id":"C2","confidence":0.60,"reason":"uncertain"}]}`, nil
		}
		if strings.Contains(prompt, "Consolidate durable user preferences") {
			return `{"items":[{"kind":"style","subject":"signoff","content":"Prefers concise bullet sign-offs","confidence":0.86}]}`, nil
		}
		return "Good wrap-up: called Mom today. Anything to carry to tomorrow?", nil
	})

	runAt2AM := time.Date(2026, 12, 14, 2, 10, 0, 0, LocIST)
	sc.RunNightlyClosurePass(ctx, runAt2AM)
	open, _ := st.ListCommitments(ctx, user)
	if len(open) != 1 || open[0].ID != "C2" {
		t.Fatalf("expected C1 closed (>=0.85) and C2 still open (<0.85), got %+v", open)
	}

	// 5. Evening wind-down fires at 20:30 ONLY when user was active today
	_, _ = st.RecordActionLedger(ctx, &store.ActionLedgerEntry{
		UserID: user, ToolName: "create_calendar_event", Status: "succeeded", TargetID: "ev_9", Summary: `Created "Clinic"`, CreatedAt: now,
	})
	runAt835PM := time.Date(2026, 12, 13, 20, 35, 0, 0, LocIST)
	sc.RunEveningWindDown(ctx, runAt835PM)
	if sender.count() != 1 || !strings.Contains(sender.messages[0].text, "Anything to carry to tomorrow") {
		t.Fatalf("expected 1 evening wind-down, got %d (%+v)", sender.count(), sender.messages)
	}

	// 6. Weekly consolidation on Sunday 03:00 sweeps expired memories and extracts durable style delta
	_ = st.SaveConversationTurn(ctx, user, "assistant", "draft 1")
	_ = st.SaveConversationTurn(ctx, user, "user", "keep sign-offs shorter")
	_ = st.SaveConversationTurn(ctx, user, "assistant", "draft 2")
	_ = st.SaveConversationTurn(ctx, user, "user", "yes like that")
	runAtSun3AM := time.Date(2026, 12, 13, 3, 15, 0, 0, LocIST) // Sunday Dec 13, 2026
	sc.RunWeeklyConsolidation(ctx, runAtSun3AM)
	mems, _ := st.RetrieveActiveMemories(ctx, user, 10)
	if len(mems) != 1 || mems[0].Kind != "style" {
		t.Fatalf("expected style memory after weekly consolidation, got %+v", mems)
	}
}
