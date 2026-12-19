package tools

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"duit.company/relay/internal/store"
	"duit.company/relay/internal/timeutil"
)

// RemindersService provides compact scheduling and commitment tracking via TiDB persistent store.
// Actions: create_task*, list_tasks, complete_task*, create_commitment*, dismiss_commitment*
type RemindersService struct {
	store *store.Store
}

func NewRemindersService(s *store.Store) *RemindersService {
	return &RemindersService{store: s}
}

func (s *RemindersService) Execute(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	if s.store == nil {
		return "", fmt.Errorf("persistent store is not initialized")
	}

	action, _ := params["action"].(string)
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "create_task", "create":
		title, _ := params["title"].(string)
		dueStr, _ := params["due_at"].(string)
		repeat, _ := params["repeat_rule"].(string)

		if title == "" {
			return "", fmt.Errorf("task title required")
		}

		userTZ := "Asia/Kolkata"
		if prof, pErr := s.store.GetUserProfile(ctx, userID); pErr == nil && prof != nil && strings.TrimSpace(prof.Timezone) != "" {
			userTZ = prof.Timezone
		}
		dueAt, err := parseDateTimeInTZ(dueStr, userTZ)
		if err != nil {
			log.Printf("[DUIT Reminders] Bad due_at %q from model: %v", dueStr, err)
			return "", fmt.Errorf("could not understand due time %q: pass RFC3339 or natural language like 'tomorrow 9:00'", dueStr)
		}

		// Deduplicate: check if user already has a pending task within ±10 minutes of due window or matching title
		if existingTasks, err := s.store.ListScheduledTasks(ctx, userID); err == nil {
			for _, et := range existingTasks {
				if et.Status == "PENDING" {
					diff := et.DueAt.Sub(dueAt)
					if diff < 0 {
						diff = -diff
					}
					if diff <= 10*time.Minute || strings.EqualFold(strings.TrimSpace(et.Title), strings.TrimSpace(title)) {
						et.Title = title
						et.DueAt = dueAt
						if repeat != "" {
							et.RepeatRule = repeat
						}
						if err := s.store.UpdateScheduledTask(ctx, et); err != nil {
							return "", fmt.Errorf("failed to update scheduled task: %w", err)
						}
						msg := fmt.Sprintf("Scheduled Task updated: %q at %s (Task ID: %s)\nNote: Mention the full subject (%q) and due time clearly.",
							et.Title, et.DueAt.Format("Jan 02, 2006 03:04 PM MST"), et.ID, et.Title)
						if et.RepeatRule != "" {
							msg += fmt.Sprintf("\nRepeat Rule: %s", et.RepeatRule)
						}
						return msg, nil
					}
				}
			}
		}

		task := &store.ScheduledTask{
			UserID:     userID,
			Title:      title,
			DueAt:      dueAt,
			RepeatRule: repeat,
			Status:     "PENDING",
			CreatedAt:  time.Now(),
		}

		if err := s.store.CreateScheduledTask(ctx, task); err != nil {
			return "", fmt.Errorf("failed to schedule task: %w", err)
		}

		msg := fmt.Sprintf("Scheduled Task created: %q at %s (Task ID: %s)\nNote: Mention the full subject (%q) and due time clearly.",
			task.Title, task.DueAt.Format("Jan 02, 2006 03:04 PM MST"), task.ID, task.Title)
		if repeat != "" {
			msg += fmt.Sprintf("\nRepeat Rule: %s", repeat)
		}
		return msg, nil

	case "list_tasks", "list":
		tasks, err := s.store.ListScheduledTasks(ctx, userID)
		if err != nil {
			return "", fmt.Errorf("failed to list tasks: %w", err)
		}

		comms, err := s.store.ListCommitments(ctx, userID)
		if err != nil {
			return "", fmt.Errorf("failed to list commitments: %w", err)
		}

		if len(tasks) == 0 && len(comms) == 0 {
			return "You have no pending scheduled tasks or open commitments.", nil
		}

		var sb strings.Builder
		if len(tasks) > 0 {
			sb.WriteString("Scheduled Tasks:\n")
			for i, t := range tasks {
				sb.WriteString(fmt.Sprintf("%d. %s (Due: %s, ID: %s)\n",
					i+1, t.Title, t.DueAt.Format("Jan 02 03:04 PM"), t.ID))
			}
			sb.WriteString("\n")
		}

		if len(comms) > 0 {
			sb.WriteString("Open Commitments:\n")
			for i, c := range comms {
				sb.WriteString(fmt.Sprintf("%d. %s (Due: %s, Nag: every %dm, ID: %s)\n",
					i+1, c.Summary, c.DueAt.Format("Jan 02 03:04 PM"), c.NagMin, c.ID))
			}
		}

		return strings.TrimSpace(sb.String()), nil

	case "complete_task", "complete":
		taskID, _ := params["task_id"].(string)
		if taskID == "" {
			return "", fmt.Errorf("task_id required")
		}

		if err := s.store.MarkTaskCompleted(ctx, taskID); err != nil {
			return "", fmt.Errorf("failed to complete task: %w", err)
		}
		return fmt.Sprintf("Task %s marked as completed.", taskID), nil

	case "create_commitment":
		summary, _ := params["summary"].(string)
		if summary == "" {
			summary, _ = params["title"].(string)
		}
		dueStr, _ := params["due_at"].(string)
		nagMinVal, hasNag := params["nag_min"]
		if !hasNag {
			nagMinVal, hasNag = params["nag_every_mins"]
		}

		nagMin := 60
		if hasNag {
			switch v := nagMinVal.(type) {
			case int:
				if v > 0 {
					nagMin = v
				}
			case int64:
				if v > 0 {
					nagMin = int(v)
				}
			case float64:
				if v > 0 {
					nagMin = int(v)
				}
			}
		}

		ackRequired := true
		if ar, ok := params["ack_required"].(bool); ok {
			ackRequired = ar
		}

		maxNags := 3
		if mn, ok := params["max_nags"].(float64); ok && int(mn) > 0 {
			maxNags = int(mn)
		} else if mn, ok := params["max_nags"].(int); ok && mn > 0 {
			maxNags = mn
		}

		if summary == "" {
			return "", fmt.Errorf("commitment summary required")
		}

		dueAt := time.Now().Add(24 * time.Hour)
		if strings.TrimSpace(dueStr) != "" {
			userTZ := "Asia/Kolkata"
			if prof, pErr := s.store.GetUserProfile(ctx, userID); pErr == nil && prof != nil && strings.TrimSpace(prof.Timezone) != "" {
				userTZ = prof.Timezone
			}
			parsedDue, err := parseDateTimeInTZ(dueStr, userTZ)
			if err != nil {
				log.Printf("[DUIT Reminders] Bad commitment due_at %q from model: %v", dueStr, err)
				return "", fmt.Errorf("could not understand due time %q: pass RFC3339 or natural language like 'tomorrow 9:00'", dueStr)
			}
			dueAt = parsedDue
		}

		// Deduplicate: check if user already has an open commitment within ±10 minutes of due window or matching summary
		if existingComms, err := s.store.ListCommitments(ctx, userID); err == nil {
			for _, ec := range existingComms {
				if ec.Status == "OPEN" {
					diff := ec.DueAt.Sub(dueAt)
					if diff < 0 {
						diff = -diff
					}
					if diff <= 10*time.Minute || strings.EqualFold(strings.TrimSpace(ec.Summary), strings.TrimSpace(summary)) {
						ec.Summary = summary
						ec.DueAt = dueAt
						ec.NextNagAt = dueAt
						ec.NagMin = nagMin
						ec.AckRequired = ackRequired
						ec.MaxNags = maxNags
						if err := s.store.UpdateCommitment(ctx, ec); err != nil {
							return "", fmt.Errorf("failed to update commitment: %w", err)
						}
						return fmt.Sprintf("Commitment updated.\nSummary: %s\nDue: %s\nNag cadence: every %d minutes\nID: %s",
							ec.Summary, ec.DueAt.Format("Jan 02, 2006 03:04 PM MST"), ec.NagMin, ec.ID), nil
					}
				}
			}
		}

		comm := &store.Commitment{
			UserID:      userID,
			Summary:     summary,
			DueAt:       dueAt,
			NagMin:      nagMin,
			NagCount:    0,
			LastNagAt:   time.Now().UTC(),
			NextNagAt:   dueAt,
			AckRequired: ackRequired,
			MaxNags:     maxNags,
			Status:      "OPEN",
			CreatedAt:   time.Now().UTC(),
		}

		if err := s.store.CreateCommitment(ctx, comm); err != nil {
			return "", fmt.Errorf("failed to create commitment: %w", err)
		}

		return fmt.Sprintf("Commitment tracked.\nSummary: %s\nDue: %s\nNag cadence: every %d minutes\nID: %s",
			comm.Summary, comm.DueAt.Format("Jan 02, 2006 03:04 PM MST"), comm.NagMin, comm.ID), nil

	case "dismiss_commitment", "dismiss":
		commID, _ := params["commitment_id"].(string)
		if commID == "" {
			return "", fmt.Errorf("commitment_id required")
		}

		if err := s.store.DismissCommitment(ctx, commID, userID); err != nil {
			return "", fmt.Errorf("failed to dismiss commitment: %w", err)
		}
		return fmt.Sprintf("Commitment %s dismissed.", commID), nil

	default:
		return "", fmt.Errorf("unsupported reminders action: %s", action)
	}
}

func parseDateTime(s string) (time.Time, error) {
	return parseDateTimeInTZ(s, "Asia/Kolkata")
}

func parseDateTimeInTZ(s, tzName string) (time.Time, error) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return time.Time{}, fmt.Errorf("empty datetime")
	}
	if t, ok := timeutil.ParseDueText(trimmed, time.Now(), tzName); ok {
		return t.In(timeutil.ResolveTZ(tzName)), nil
	}
	return time.Time{}, fmt.Errorf("unparseable datetime: %q (expected RFC3339 or natural text like 'tomorrow 9:00')", s)
}
