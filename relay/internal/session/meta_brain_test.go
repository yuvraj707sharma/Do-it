package session

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"duit.company/relay/internal/store"
	"duit.company/relay/internal/tools"
)

func TestPhaseAGates_TailDeterminismAndPrefixStability(t *testing.T) {
	// 1. Bundle marshaling byte-identical across 100 calls (zero Go map randomization)
	reg := compileToolBundleRegistry(GetDefaultResponsesTools())
	refCore, _ := json.Marshal(reg.bundleSlices[BundleCore])
	for i := 0; i < 100; i++ {
		got, _ := json.Marshal(reg.bundleSlices[BundleCore])
		if !bytes.Equal(refCore, got) {
			t.Fatalf("bundle slice marshal differed on iteration %d", i)
		}
	}

	// Verify 3 new Phase A tools live in BundleCore
	coreStr := string(refCore)
	for _, want := range []string{`"memory_search"`, `"memory_forget"`, `"action_query"`} {
		if !strings.Contains(coreStr, want) {
			t.Fatalf("expected core bundle to contain %s", want)
		}
	}

	// 2. Tail V2 determinism under shuffled DB order + confidence banding + prefix stability
	t1 := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	memsOrderA := []*store.MemoryRecord{
		{ID: "M2", Kind: "fact", SubjectKey: "trip", Content: "Mentioned Jaipur trip once", Confidence: 0.55, Importance: 3, Status: "active", UpdatedAt: t1},
		{ID: "M1", Kind: "preference", SubjectKey: "flight", Content: "Hates red-eye flights", Confidence: 0.92, Importance: 5, LockedByUser: true, Status: "active", UpdatedAt: t2},
	}
	memsOrderB := []*store.MemoryRecord{memsOrderA[1], memsOrderA[0]}

	blockA := formatUserContextBlock(nil, UserContextExtras{
		CurrentUserText:    "check flights for jaipur",
		ISTClock:           "2026-12-13 14:00 IST",
		StructuredMemories: memsOrderA,
		PeopleRecords:      []*store.PersonRecord{{ID: "P1", CanonicalName: "Mom", Relation: "mother", Context: "Dad reports", Importance: 5}},
		TodayActions:       []*store.ActionLedgerEntry{{ID: "A1", ToolName: "create_calendar_event", Status: "succeeded", TargetID: "ev_123", Summary: `Created "Dentist"`, CreatedAt: t2}},
	})
	blockB := formatUserContextBlock(nil, UserContextExtras{
		CurrentUserText:    "check flights for jaipur",
		ISTClock:           "2026-12-13 14:00 IST",
		StructuredMemories: memsOrderB,
		PeopleRecords:      []*store.PersonRecord{{ID: "P1", CanonicalName: "Mom", Relation: "mother", Context: "Dad reports", Importance: 5}},
		TodayActions:       []*store.ActionLedgerEntry{{ID: "A1", ToolName: "create_calendar_event", Status: "succeeded", TargetID: "ev_123", Summary: `Created "Dentist"`, CreatedAt: t2}},
	})
	if blockA != blockB {
		t.Fatalf("tail block differed under shuffled DB slice:\nA:\n%s\nB:\n%s", blockA, blockB)
	}
	for _, want := range []string{"known: [0.92]", "tentative: [0.55]", "today_done:", "ev_123", "people: Mom"} {
		if !strings.Contains(blockA, want) {
			t.Fatalf("expected %q in tail block:\n%s", want, blockA)
		}
	}

	// 3. Prefix stability check: identical history prefix bytes across turns; only final 2 messages change
	hist := []ConversationTurn{
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "hey, ready when you are"},
	}
	msgs1 := buildInputMessages(DefaultDuitSystemPrompt, "book flight", hist, nil, UserContextExtras{ISTClock: "14:00 IST"})
	msgs2 := buildInputMessages(DefaultDuitSystemPrompt, "what about 7am?", hist, nil, UserContextExtras{ISTClock: "14:05 IST"})
	p1, _ := json.Marshal(msgs1[:3])
	p2, _ := json.Marshal(msgs2[:3])
	if !bytes.Equal(p1, p2) {
		t.Fatalf("historical KV prefix mutated across turns!")
	}
}

func TestExtractActionReceipt_CanonicalIDsAcrossProviders(t *testing.T) {
	status, id, url, _ := tools.ExtractActionReceipt("create_calendar_event", map[string]interface{}{"title": "Dentist"},
		"Created calendar event:\nEvent ID: ev_abc123\nLink: https://calendar.google.com/event?eid=xyz", nil)
	if status != "succeeded" || id != "ev_abc123" || !strings.Contains(url, "calendar.google.com") {
		t.Fatalf("unexpected calendar receipt: status=%s id=%s url=%s", status, id, url)
	}
	status2, id2, url2, _ := tools.ExtractActionReceipt("github_action", map[string]interface{}{"action": "create_issue", "title": "Bug"},
		`{"number": 42, "html_url": "https://github.com/yuvraj/repo/issues/42"}`, nil)
	if status2 != "succeeded" || id2 != "42" || url2 != "https://github.com/yuvraj/repo/issues/42" {
		t.Fatalf("unexpected github receipt: status=%s id=%s url=%s", status2, id2, url2)
	}
}
