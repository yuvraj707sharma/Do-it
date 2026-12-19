package daemon

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
)

type mockJobRunner struct {
	mu    sync.Mutex
	calls int
	reply string
	err   error
}

func (m *mockJobRunner) RunScheduledAgentJob(ctx context.Context, userID, jobID, title, instruction string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	if m.err != nil {
		return "", m.err
	}
	if m.reply != "" {
		return m.reply, nil
	}
	return "Job done: " + title + " | " + instruction, nil
}

func TestCalculateNextDue_ExtendedRules(t *testing.T) {
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC) // Tuesday
	if got := calculateNextDue(base, "every_2d"); !got.Equal(base.Add(48 * time.Hour)) {
		t.Fatalf("every_2d: %v", got)
	}
	fri := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC) // Friday
	next := calculateNextDue(fri, "weekdays")
	if next.Weekday() != time.Monday {
		t.Fatalf("expected Monday after Friday, got %v", next.Weekday())
	}
}

func TestProcessDueAgentJobs_RunsAndReschedules(t *testing.T) {
	st := store.NewInMemoryStore()
	runner := &mockJobRunner{reply: "5 stock headlines ready"}
	sc := NewScheduler(st, nil, &mockAgentJobSender{}, nil, sentinel.NewBudgetManager(5.0))
	sc.SetAgentJobRunner(runner)

	job := &store.AgentJob{
		UserID:      "15550000003",
		Title:       "Daily stock digest",
		Instruction: "Fetch 5 headlines and format for WhatsApp",
		DueAt:       time.Now().Add(-time.Minute),
		RepeatRule:  "daily",
		Status:      "PENDING",
		MaxSteps:    5,
	}
	if err := st.CreateAgentJob(context.Background(), job); err != nil {
		t.Fatalf("create: %v", err)
	}

	sc.processDueAgentJobs(context.Background(), time.Now())

	runner.mu.Lock()
	calls := runner.calls
	runner.mu.Unlock()
	if calls != 1 {
		t.Fatalf("expected 1 runner call, got %d", calls)
	}

	jobs, err := st.ListAgentJobs(context.Background(), "15550000003")
	if err != nil || len(jobs) != 1 {
		t.Fatalf("expected rescheduled pending job, got %d err=%v", len(jobs), err)
	}
	if jobs[0].Status != "PENDING" {
		t.Fatalf("expected PENDING after repeat, got %s", jobs[0].Status)
	}
	if !jobs[0].DueAt.After(time.Now()) {
		t.Fatalf("expected next due in the future, got %v", jobs[0].DueAt)
	}
	if !strings.Contains(jobs[0].LastResult, "headlines") {
		t.Fatalf("expected last result stored, got %q", jobs[0].LastResult)
	}
}

type mockAgentJobSender struct{}

func (m *mockAgentJobSender) SendMessage(ctx context.Context, to, text, replyToMessageID string) (string, error) {
	return "msg1", nil
}
