package tools

import (
	"context"
	"strings"
	"testing"
	"time"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
)

func TestJobsManage_CreateListCancelAndPolicy(t *testing.T) {
	st := store.NewInMemoryStore()
	mgr := NewToolManager(nil)
	mgr.SetStore(st)
	ctx := context.Background()
	userID := "919888877776"

	out, err := mgr.ExecuteAction(ctx, userID, "jobs_manage", map[string]interface{}{
		"action":      "create",
		"title":       "Daily stock digest",
		"instruction": "Fetch 5 market headlines and format clean WhatsApp text I can forward.",
		"due_at":      "in 2 mins",
		"repeat_rule": "daily",
	})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}
	if !strings.Contains(out, "Scheduled agent job") || !strings.Contains(out, "daily") {
		t.Fatalf("unexpected create output: %s", out)
	}

	// Dedupe by title should update
	out2, err := mgr.ExecuteAction(ctx, userID, "jobs_manage", map[string]interface{}{
		"action":      "create",
		"title":       "Daily stock digest",
		"instruction": "Fetch 5 market headlines from moneycontrol and format for WhatsApp.",
		"due_at":      time.Now().Add(5 * time.Minute).Format(time.RFC3339),
		"repeat_rule": "every_2d",
	})
	if err != nil {
		t.Fatalf("upsert job: %v", err)
	}
	if !strings.Contains(out2, "Updated agent job") || !strings.Contains(out2, "every_2d") {
		t.Fatalf("expected update+every_2d, got: %s", out2)
	}

	list, err := mgr.ExecuteAction(ctx, userID, "jobs_manage", map[string]interface{}{"action": "list"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !strings.Contains(list, "Daily stock digest") {
		t.Fatalf("expected listed job, got: %s", list)
	}

	jobs, err := st.ListAgentJobs(ctx, userID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("expected 1 job, got %d err=%v", len(jobs), err)
	}

	if cat := sentinel.CategorizeToolAction("jobs_manage", "create"); cat != sentinel.ActionOwnerLocalWrite {
		t.Fatalf("create should be owner-local, got %s", cat)
	}
	if cat := sentinel.CategorizeToolAction("jobs_manage", "list"); cat != sentinel.ActionReadOnly {
		t.Fatalf("list should be read-only, got %s", cat)
	}

	_, err = mgr.ExecuteAction(ctx, userID, "jobs_manage", map[string]interface{}{
		"action": "cancel",
		"job_id": jobs[0].ID,
	})
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	jobs, _ = st.ListAgentJobs(ctx, userID)
	if len(jobs) != 0 {
		t.Fatalf("expected no active jobs after cancel, got %d", len(jobs))
	}
}

func TestNormalizeRepeatRule(t *testing.T) {
	if store.NormalizeRepeatRule("every two days") != "every_2d" {
		t.Fatalf("every two days")
	}
	if store.NormalizeRepeatRule("weekdays") != "weekdays" {
		t.Fatalf("weekdays")
	}
	if store.NormalizeRepeatRule("once") != "" {
		t.Fatalf("once should be empty")
	}
}
