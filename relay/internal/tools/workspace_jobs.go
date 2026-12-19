package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"duit.company/relay/internal/store"
)

// JobsService manages generic recurring/one-shot agent workflows.
// A job stores a natural-language instruction; when due, the scheduler runs a
// bounded tool-enabled agent turn so ANY connected connector can be used
// (web digest, LinkedIn draft+confirm, Forms, Drive+Gmail, Product Hunt, etc.).
type JobsService struct {
	store *store.Store
}

func NewJobsService(s *store.Store) *JobsService {
	return &JobsService{store: s}
}

func (s *JobsService) Execute(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	if s.store == nil {
		return "", fmt.Errorf("store not initialized")
	}

	action, _ := params["action"].(string)
	action = strings.ToLower(strings.TrimSpace(action))
	if action == "" {
		action = "create"
	}

	switch action {
	case "create", "create_job", "schedule", "upsert":
		title, _ := params["title"].(string)
		instruction, _ := params["instruction"].(string)
		if instruction == "" {
			if d, ok := params["detail"].(string); ok {
				instruction = d
			}
		}
		if instruction == "" {
			if p, ok := params["prompt"].(string); ok {
				instruction = p
			}
		}
		dueStr, _ := params["due_at"].(string)
		repeat, _ := params["repeat_rule"].(string)
		if repeat == "" {
			if r, ok := params["cadence"].(string); ok {
				repeat = r
			}
		}
		title = strings.TrimSpace(title)
		instruction = strings.TrimSpace(instruction)
		if instruction == "" {
			return "", fmt.Errorf("instruction is required — describe what DUIT should do when this job fires")
		}
		if title == "" {
			title = truncateJobTitle(instruction)
		}

		dueAt := time.Now().Add(2 * time.Minute)
		if strings.TrimSpace(dueStr) != "" {
			parsed, err := parseDateTime(dueStr)
			if err != nil {
				return "", fmt.Errorf("could not understand due time %q", dueStr)
			}
			dueAt = parsed
		}

		repeat = store.NormalizeRepeatRule(repeat)
		autoExec := false
		if v, ok := params["auto_execute"].(bool); ok && v {
			autoExec = true
		} else if cw, ok := params["confirm_writes"].(bool); ok && !cw {
			autoExec = true
		}

		if existing, err := s.store.FindAgentJobByTitle(ctx, userID, title); err == nil && existing != nil {
			existing.Title = title
			existing.Instruction = instruction
			existing.DueAt = dueAt
			existing.RepeatRule = repeat
			existing.ConfirmWrites = !autoExec
			existing.AutoExecuteApproved = autoExec
			if err := s.store.UpdateAgentJob(ctx, existing); err != nil {
				return "", err
			}
			return formatJobCreated(existing, true), nil
		}

		job := &store.AgentJob{
			UserID:              userID,
			Title:               title,
			Instruction:         instruction,
			DueAt:               dueAt,
			RepeatRule:          repeat,
			Status:              "PENDING",
			ConfirmWrites:       !autoExec,
			AutoExecuteApproved: autoExec,
			MaxSteps:            5,
		}
		if err := s.store.CreateAgentJob(ctx, job); err != nil {
			return "", err
		}
		return formatJobCreated(job, false), nil

	case "list", "list_jobs":
		jobs, err := s.store.ListAgentJobs(ctx, userID)
		if err != nil {
			return "", err
		}
		if len(jobs) == 0 {
			return "No active agent jobs. Create one when you want DUIT to repeatedly do real work (digest, draft+confirm, Drive update, form, email, etc.).", nil
		}
		var sb strings.Builder
		sb.WriteString("Active agent jobs:\n")
		for i, j := range jobs {
			cadence := j.RepeatRule
			if cadence == "" {
				cadence = "once"
			}
			sb.WriteString(fmt.Sprintf("%d. %s | next %s | %s | ID %s\n",
				i+1, j.Title, j.DueAt.In(time.FixedZone("IST", 19800)).Format("Jan 02 03:04 PM"), cadence, j.ID))
		}
		return strings.TrimSpace(sb.String()), nil

	case "cancel", "complete", "delete", "stop":
		jobID, _ := params["job_id"].(string)
		if jobID == "" {
			if t, ok := params["title"].(string); ok {
				if existing, err := s.store.FindAgentJobByTitle(ctx, userID, t); err == nil && existing != nil {
					jobID = existing.ID
				}
			}
		}
		jobID = strings.TrimSpace(jobID)
		if jobID == "" {
			return "", fmt.Errorf("job_id or title required")
		}
		if err := s.store.CancelAgentJob(ctx, userID, jobID); err != nil {
			return "", err
		}
		return fmt.Sprintf("Cancelled agent job %s.", jobID), nil

	default:
		return "", fmt.Errorf("unsupported jobs_manage action: %s", action)
	}
}

func truncateJobTitle(instruction string) string {
	fields := strings.Fields(instruction)
	if len(fields) == 0 {
		return "Agent job"
	}
	if len(fields) > 8 {
		fields = fields[:8]
	}
	return strings.Join(fields, " ")
}

func formatJobCreated(job *store.AgentJob, updated bool) string {
	verb := "Scheduled"
	if updated {
		verb = "Updated"
	}
	cadence := job.RepeatRule
	if cadence == "" {
		cadence = "once"
	}
	modeNote := "When it fires I will actually do the work with your connected tools (and ask yes/no before any gated send/post)."
	if !job.ConfirmWrites {
		modeNote = "Autopilot enabled: when it fires I will run end-to-end automatically (including publishing/updating) and send you the live result here."
	}
	return fmt.Sprintf("%s agent job.\nTitle: %s\nNext run: %s\nCadence: %s\nID: %s\n%s",
		verb,
		job.Title,
		job.DueAt.In(time.FixedZone("IST", 19800)).Format("Jan 02, 2006 03:04 PM MST"),
		cadence,
		job.ID,
		modeNote,
	)
}
