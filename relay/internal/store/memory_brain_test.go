package store

import (
	"context"
	"testing"
	"time"
)

func TestMemoryBrain_MergeLockForgetExpiryAndLedger(t *testing.T) {
	ctx := context.Background()
	st := NewInMemoryStore()
	user := "15550000000"

	// 1. Inferred low-confidence memory gets 90-day expiry; re-confirm bumps confidence +0.05
	r1, act1, err := st.MergeExtractedMemory(ctx, &MemoryRecord{
		UserID:     user,
		Kind:       "fact",
		SubjectKey: "trip:jaipur",
		Content:    "Mentioned Jaipur trip in passing",
		Confidence: 0.55,
		Explicit:   false,
		Importance: 3,
	})
	if err != nil || act1 != "inserted" || r1.ExpiresAt == nil {
		t.Fatalf("expected inferred insert with expires_at, got act=%q rec=%+v err=%v", act1, r1, err)
	}

	r1b, act1b, err := st.MergeExtractedMemory(ctx, &MemoryRecord{
		UserID:     user,
		Kind:       "fact",
		SubjectKey: "trip:jaipur",
		Content:    "mentioned jaipur trip in passing",
		Confidence: 0.55,
		Explicit:   false,
	})
	if err != nil || act1b != "confirmed" || r1b.Confidence <= 0.55 {
		t.Fatalf("expected confirmed bump >0.55, got act=%q conf=%.2f err=%v", act1b, r1b.Confidence, err)
	}

	// 2. Explicit user correction locks the subject forever against inferred overwrite
	locked, err := st.CorrectMemory(ctx, user, "pref:flight_time", "Hates red-eye flights; morning only", "TURN01")
	if err != nil || !locked.LockedByUser || locked.ExpiresAt != nil {
		t.Fatalf("expected locked memory without expiry, got %+v err=%v", locked, err)
	}

	_, actDisc, err := st.MergeExtractedMemory(ctx, &MemoryRecord{
		UserID:     user,
		Kind:       "preference",
		SubjectKey: "pref:flight_time",
		Content:    "Likes red-eye flights",
		Confidence: 0.65,
		Explicit:   false,
	})
	if err != nil || actDisc != "discarded" {
		t.Fatalf("expected inferred overwrite of locked subject to be discarded, got %q (err=%v)", actDisc, err)
	}

	// 3. Forget suppresses matching memories & blocks inferred re-extraction
	forgotten, err := st.ForgetMemory(ctx, user, "Jaipur")
	if err != nil || forgotten != 1 {
		t.Fatalf("expected 1 forgotten memory, got %d err=%v", forgotten, err)
	}
	_, blockedAct, err := st.MergeExtractedMemory(ctx, &MemoryRecord{
		UserID:     user,
		Kind:       "fact",
		SubjectKey: "trip:jaipur",
		Content:    "Mentioned Jaipur trip in passing",
		Confidence: 0.60,
		Explicit:   false,
	})
	if err != nil || blockedAct != "blocked_suppressed" {
		t.Fatalf("expected blocked_suppressed after forget, got %q err=%v", blockedAct, err)
	}

	// 4. Explicit restatement re-activates
	_, reactAct, err := st.MergeExtractedMemory(ctx, &MemoryRecord{
		UserID:     user,
		Kind:       "fact",
		SubjectKey: "trip:jaipur",
		Content:    "Mentioned Jaipur trip in passing",
		Confidence: 0.90,
		Explicit:   true,
	})
	if err != nil || reactAct != "confirmed" {
		t.Fatalf("expected explicit restatement to reactivate, got %q err=%v", reactAct, err)
	}

	// 5. People Graph + Action Ledger + Implicit Commitment dedup
	_, err = st.UpsertPerson(ctx, &PersonRecord{
		UserID: user, CanonicalName: "Mom", Relation: "mother", Context: "Dad's reports follow-up", Importance: 5,
	})
	if err != nil {
		t.Fatalf("UpsertPerson failed: %v", err)
	}
	people, _ := st.ListPeople(ctx, user, 10)
	if len(people) != 1 || people[0].CanonicalName != "Mom" {
		t.Fatalf("expected Mom in People Graph, got %+v", people)
	}

	_, err = st.RecordActionLedger(ctx, &ActionLedgerEntry{
		UserID: user, ToolName: "create_calendar_event", Status: "succeeded", TargetID: "ev_123", Summary: `Created "Dentist"`,
	})
	if err != nil {
		t.Fatalf("RecordActionLedger failed: %v", err)
	}
	entries, _ := st.ListActionLedger(ctx, user, time.Now().UTC().Add(-time.Hour), 10)
	if len(entries) != 1 || entries[0].TargetID != "ev_123" {
		t.Fatalf("expected ledger entry ev_123, got %+v", entries)
	}

	_, created1, _ := st.UpsertImplicitCommitment(ctx, user, "Call Mom re: Dad's reports", "", "morning_brief", time.Now().UTC().Add(20*time.Hour))
	comm2, created2, _ := st.UpsertImplicitCommitment(ctx, user, "Call Mom about Dad's reports", "Just the clinic timing thing", "morning_brief", time.Now().UTC().Add(20*time.Hour))
	if !created1 || created2 || comm2.ContextSummary != "Just the clinic timing thing" {
		t.Fatalf("expected implicit commitment dedup + context append, got created1=%v created2=%v ctx=%q", created1, created2, comm2.ContextSummary)
	}
}

func TestUserProfile_RejectsOnboardingGarbage(t *testing.T) {
	ctx := context.Background()
	st := NewInMemoryStore()
	u := "15550000000"

	err := st.UpsertUserProfile(ctx, &UserProfile{
		UserID:           u,
		Name:             "Good day",
		Occupation:       "My name is yuvraj",
		CollegeOrCompany: "Hey now I am going to approach Dheemant sir",
		BusyHours:        "Don't you know about me 😭",
		HomeTime:         "😭😭😭",
		OnboardingStage:  "DONE",
	})
	if err != nil {
		t.Fatalf("UpsertUserProfile failed: %v", err)
	}
	got, _ := st.GetUserProfile(ctx, u)
	if got.Name != "" || got.Occupation != "" || got.CollegeOrCompany != "" || got.BusyHours != "" || got.HomeTime != "" {
		t.Fatalf("expected all 3 garbage fields + emoji-only rejected cleanly, got: %+v", got)
	}

	_ = st.UpsertUserProfile(ctx, &UserProfile{
		UserID:     u,
		Name:       "Yuvraj Sharma",
		Occupation: "Founder",
		BusyHours:  "9am-2pm",
	})
	gotClean, _ := st.GetUserProfile(ctx, u)
	if gotClean.Name != "Yuvraj Sharma" || gotClean.Occupation != "Founder" || gotClean.BusyHours != "9am-2pm" {
		t.Fatalf("expected valid profile preserved, got %+v", gotClean)
	}
}

func TestUpsertImplicitCommitment_DedupsDifferentWordingAndShadowedTask(t *testing.T) {
	ctx := context.Background()
	st := NewInMemoryStore()
	u := "15550000000"
	due := time.Now().UTC().Add(14 * time.Hour)

	c1, created1, err := st.UpsertImplicitCommitment(ctx, u, "Remind user tomorrow morning to call mom about reports", "", "morning_brief", due)
	if err != nil || !created1 || c1 == nil {
		t.Fatalf("expected first commitment created, got err=%v created=%v", err, created1)
	}

	c2, created2, err := st.UpsertImplicitCommitment(ctx, u, "Remind user tomorrow morning at 9 AM to call mom about clinic timing things", "clinic timing", "morning_brief", due.Add(30*time.Minute))
	if err != nil || created2 || c2 == nil || c2.ID != c1.ID {
		t.Fatalf("expected second differently-worded commitment on same topic/day to merge into %q, got created2=%v c2=%+v err=%v", c1.ID, created2, c2, err)
	}

	// If an explicit PENDING ScheduledTask already covers the same topic/day, UpsertImplicitCommitment must skip creating a duplicate commitment.
	_, _ = st.CloseAllCommitments(ctx, u)
	_ = st.CreateScheduledTask(ctx, &ScheduledTask{
		ID:        "task_mom_explicit",
		UserID:    u,
		Title:     "Call mom about reports - clinic timing things",
		DueAt:     due,
		Status:    "PENDING",
		CreatedAt: time.Now().UTC(),
	})
	c3, created3, err := st.UpsertImplicitCommitment(ctx, u, "Remind user tomorrow morning to call mom about reports", "", "morning_brief", due)
	if err != nil || created3 || c3 != nil {
		t.Fatalf("expected shadowed implicit commitment to be skipped, got c3=%+v created3=%v err=%v", c3, created3, err)
	}
}

func TestCloseDuplicateOpenCommitments_ClosesInDBWithReason(t *testing.T) {
	ctx := context.Background()
	st := NewInMemoryStore()
	u := "15550000000"
	due := time.Now().UTC().Add(30 * time.Minute)

	// Recreate the exact dec-14 bug state: 1 ScheduledTask + 2 duplicate OPEN implicit commitments (already exhausted nags).
	_ = st.CreateScheduledTask(ctx, &ScheduledTask{
		ID:        "task_cbcb1b3e1efe52d1e91f4ad00863aa47",
		UserID:    u,
		Title:     "Call mom about reports - clinic timing things",
		DueAt:     due.Add(30 * time.Minute),
		Status:    "COMPLETED",
		CreatedAt: due.Add(-15 * time.Hour),
	})
	_ = st.CreateCommitment(ctx, &Commitment{
		ID: "comm_0830_a", UserID: u, Summary: "Remind user tomorrow morning to call mom about reports",
		DueAt: due, NextNagAt: due, NagCount: 2, MaxNags: 2, SourceType: "implicit", Status: "OPEN", CreatedAt: due.Add(-15 * time.Hour),
	})
	_ = st.CreateCommitment(ctx, &Commitment{
		ID: "comm_0830_b", UserID: u, Summary: "Remind user tomorrow morning at 9 AM to call mom about clinic timing things",
		DueAt: due, NextNagAt: due, NagCount: 2, MaxNags: 2, SourceType: "implicit", Status: "OPEN", CreatedAt: due.Add(-14 * time.Hour),
	})

	closedN, err := st.CloseDuplicateOpenCommitments(ctx)
	if err != nil || closedN != 2 {
		t.Fatalf("expected 2 duplicate OPEN commitments closed in DB, got closedN=%d err=%v", closedN, err)
	}
	remainingOpen, _ := st.ListCommitments(ctx, u)
	if len(remainingOpen) != 0 {
		t.Fatalf("expected 0 OPEN commitments after backfill closure, got: %+v", remainingOpen)
	}
	for _, cid := range []string{"comm_0830_a", "comm_0830_b"} {
		c := st.inMemoryComms[cid]
		if c.Status != "closed" || c.ClosedReason != "duplicate_of:task_cbcb1b3e1efe52d1e91f4ad00863aa47" {
			t.Fatalf("expected %s status=closed closed_reason=duplicate_of:task_cbcb1b3e1efe52d1e91f4ad00863aa47, got status=%q reason=%q",
				cid, c.Status, c.ClosedReason)
		}
	}
}
