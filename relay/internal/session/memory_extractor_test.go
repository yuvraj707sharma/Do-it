package session

import (
	"context"
	"testing"
	"time"

	"duit.company/relay/internal/store"
)

func TestMemoryExtractor_SkipAcksAndParseDueDatesInUserTZ(t *testing.T) {
	for _, skip := range []string{"ok", "Yes!", "thanks", "👍", "sure"} {
		if !ShouldSkipExtraction(skip) {
			t.Fatalf("expected ShouldSkipExtraction(%q)=true", skip)
		}
	}
	for _, keep := range []string{"Call mom tomorrow", "I hate red-eye flights", "Remember my exam is Friday"} {
		if ShouldSkipExtraction(keep) {
			t.Fatalf("expected ShouldSkipExtraction(%q)=false", keep)
		}
	}

	istLoc := time.FixedZone("IST", 5*3600+1800)
	mon := time.Date(2026, 12, 14, 15, 0, 0, 0, istLoc) // Monday 3 PM IST
	due, ok := ParseDueText("tomorrow morning", mon, "Asia/Kolkata")
	if !ok {
		t.Fatalf("expected ParseDueText('tomorrow morning') to succeed")
	}
	dueIST := due.In(istLoc)
	if dueIST.Day() != 15 || dueIST.Hour() != 8 || dueIST.Minute() != 30 {
		t.Fatalf("expected Tue 08:30 IST, got %s", dueIST.Format(time.RFC3339))
	}
}

func TestApplyExtractedMemoryJSON_CalibrationLockAndCommitmentDedup(t *testing.T) {
	st := store.NewInMemoryStore()
	bot := &DefaultBotSession{store: st}
	ctx := context.Background()
	user := "15550000000"

	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	payload1 := `{
		"memories":[{"kind":"preference","subject":"flight_time","content":"Prefers red-eye flights","confidence":0.55,"explicit":false,"importance":3}],
		"people":[{"name":"Mom","relation":"mother","context":"Dad's reports follow-up","importance":5}],
		"commitments":[{"subject":"Call Mom re: Dad's reports","due_text":"tomorrow morning","context":"","explicit":true}]
	}`
	if err := bot.ApplyExtractedMemoryJSON(ctx, user, "T1", payload1, now); err != nil {
		t.Fatalf("ApplyExtractedMemoryJSON 1 failed: %v", err)
	}

	// Second turn adds note to the same commitment and corrects flight_time explicitly
	payload2 := `{
		"memories":[{"kind":"preference","subject":"flight_time","content":"Hates red-eye flights","confidence":0.95,"explicit":true,"importance":5,"is_correction":true}],
		"people":[],
		"commitments":[{"subject":"Call Mom about Dad's reports","due_text":"tomorrow morning","context":"Just the clinic timing thing","explicit":true}]
	}`
	if err := bot.ApplyExtractedMemoryJSON(ctx, user, "T2", payload2, now.Add(time.Minute)); err != nil {
		t.Fatalf("ApplyExtractedMemoryJSON 2 failed: %v", err)
	}

	mems, _ := st.RetrieveActiveMemories(ctx, user, 10)
	if len(mems) != 1 || mems[0].Content != "Hates red-eye flights" || !mems[0].LockedByUser {
		t.Fatalf("expected locked corrected preference only, got %+v", mems)
	}

	comms, _ := st.ListCommitments(ctx, user)
	if len(comms) != 1 || comms[0].ContextSummary != "Just the clinic timing thing" {
		t.Fatalf("expected 1 deduped commitment with appended context, got %+v", comms)
	}
}
