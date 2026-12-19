package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"duit.company/relay/internal/sentinel"
)

// TasksService provides compact Google Tasks v1 meta-tool capabilities.
// Actions: list, create*, complete*
type TasksService struct {
	client  *http.Client
	baseURL string
}

func NewTasksService(client *http.Client, baseURL string) *TasksService {
	if baseURL == "" {
		baseURL = "https://tasks.googleapis.com/tasks/v1"
	}
	return &TasksService{client: client, baseURL: strings.TrimRight(baseURL, "/")}
}

func (s *TasksService) Execute(ctx context.Context, token string, params map[string]interface{}) (string, error) {
	action, _ := params["action"].(string)
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "list":
		listID, _ := params["tasklist_id"].(string)
		showCompleted, _ := params["show_completed"].(bool)
		return s.ListWithOptions(ctx, token, listID, showCompleted)
	case "create":
		title, _ := params["title"].(string)
		notes, _ := params["notes"].(string)
		due, _ := params["due"].(string)
		listID, _ := params["tasklist_id"].(string)
		return s.Create(ctx, token, listID, title, notes, due)
	case "complete":
		taskID, _ := params["task_id"].(string)
		listID, _ := params["tasklist_id"].(string)
		return s.Complete(ctx, token, listID, taskID)
	case "update":
		taskID, _ := params["task_id"].(string)
		listID, _ := params["tasklist_id"].(string)
		title, _ := params["title"].(string)
		notes, _ := params["notes"].(string)
		due, _ := params["due"].(string)
		return s.Update(ctx, token, listID, taskID, title, notes, due)
	case "delete":
		taskID, _ := params["task_id"].(string)
		listID, _ := params["tasklist_id"].(string)
		return s.Delete(ctx, token, listID, taskID)
	default:
		return "", fmt.Errorf("unsupported tasks action: %s", action)
	}
}

func formatTasksDueRFC3339(due string) (string, error) {
	parsed, err := parseDateTime(due)
	if err != nil {
		return "", err
	}
	ist := parsed.In(sentinel.LocIST)
	return time.Date(ist.Year(), ist.Month(), ist.Day(), 0, 0, 0, 0, time.UTC).Format(time.RFC3339), nil
}

func formatTaskDueDisplay(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if t, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
		return t.UTC().Format("2006-01-02")
	}
	if t, err := time.Parse(time.RFC3339, trimmed); err == nil {
		return t.UTC().Format("2006-01-02")
	}
	return trimmed
}

func (s *TasksService) List(ctx context.Context, token, listID string) (string, error) {
	return s.ListWithOptions(ctx, token, listID, false)
}

func (s *TasksService) ListWithOptions(ctx context.Context, token, listID string, showCompleted bool) (string, error) {
	if listID == "" {
		listID = "@default"
	}

	type taskItem struct {
		ID     string `json:"id"`
		Title  string `json:"title"`
		Notes  string `json:"notes"`
		Status string `json:"status"`
		Due    string `json:"due"`
	}

	const maxPages = 5
	var all []taskItem
	pageToken := ""
	for page := 0; page < maxPages; page++ {
		q := url.Values{}
		q.Set("maxResults", "100")
		if showCompleted {
			q.Set("showCompleted", "true")
		} else {
			q.Set("showCompleted", "false")
		}
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}

		reqURL := fmt.Sprintf("%s/lists/%s/tasks?%s", s.baseURL, url.PathEscape(listID), q.Encode())
		data, err := DoGoogleRequest(ctx, s.client, http.MethodGet, reqURL, token, nil)
		if err != nil {
			return "", err
		}

		var resp struct {
			Items         []taskItem `json:"items"`
			NextPageToken string     `json:"nextPageToken"`
		}
		if err := json.Unmarshal(data, &resp); err != nil {
			if page == 0 {
				return string(data), nil
			}
			return "", fmt.Errorf("tasks list parse failed: %w", err)
		}
		all = append(all, resp.Items...)
		pageToken = strings.TrimSpace(resp.NextPageToken)
		if pageToken == "" {
			break
		}
	}

	if len(all) == 0 {
		return "No pending tasks found.", nil
	}

	var sb strings.Builder
	sb.WriteString("Google Tasks:\n")
	for i, task := range all {
		sb.WriteString(fmt.Sprintf("%d. %s (ID: %s)", i+1, task.Title, task.ID))
		if dueDisplay := formatTaskDueDisplay(task.Due); dueDisplay != "" {
			sb.WriteString(fmt.Sprintf(" [Due: %s]", dueDisplay))
		}
		if task.Status == "completed" {
			sb.WriteString(" [Completed]")
		}
		sb.WriteString("\n")
		if notes := strings.TrimSpace(task.Notes); notes != "" {
			sb.WriteString(fmt.Sprintf("   Notes: %s\n", notes))
		}
	}
	if pageToken != "" {
		sb.WriteString("(More tasks available; showing first 5 pages)\n")
	}

	return strings.TrimSpace(sb.String()), nil
}

func (s *TasksService) Create(ctx context.Context, token, listID, title, notes, due string) (string, error) {
	if title == "" {
		return "", fmt.Errorf("task title required")
	}
	if listID == "" {
		listID = "@default"
	}

	payload := map[string]interface{}{"title": title}
	if notes != "" {
		payload["notes"] = notes
	}
	if strings.TrimSpace(due) != "" {
		if formattedDue, err := formatTasksDueRFC3339(due); err == nil {
			payload["due"] = formattedDue
		} else {
			return "", fmt.Errorf("tasks create failed: invalid due time %q: %w", due, err)
		}
	}

	body, _ := json.Marshal(payload)
	reqURL := fmt.Sprintf("%s/lists/%s/tasks", s.baseURL, url.PathEscape(listID))

	data, err := DoGoogleRequest(ctx, s.client, http.MethodPost, reqURL, token, body)
	if err != nil {
		return "", fmt.Errorf("tasks create failed: %w", err)
	}

	var resp struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return "", fmt.Errorf("tasks create parse failed: %w", err)
	}
	if strings.TrimSpace(resp.ID) == "" {
		return "", fmt.Errorf("tasks create failed: API returned empty task ID")
	}

	return fmt.Sprintf("Google Task '%s' created successfully (Task ID: %s, Tasklist ID: %s).", resp.Title, resp.ID, listID), nil
}

func (s *TasksService) Complete(ctx context.Context, token, listID, taskID string) (string, error) {
	if taskID == "" {
		return "", fmt.Errorf("task_id required")
	}
	if listID == "" {
		listID = "@default"
	}

	payload := map[string]interface{}{"status": "completed"}
	body, _ := json.Marshal(payload)
	reqURL := fmt.Sprintf("%s/lists/%s/tasks/%s", s.baseURL, url.PathEscape(listID), url.PathEscape(taskID))

	if _, err := DoGoogleRequest(ctx, s.client, http.MethodPatch, reqURL, token, body); err != nil {
		return "", fmt.Errorf("tasks complete failed: %w", err)
	}

	return fmt.Sprintf("Google Task %s marked completed (Tasklist ID: %s).", taskID, listID), nil
}

func (s *TasksService) Update(ctx context.Context, token, listID, taskID, title, notes, due string) (string, error) {
	if taskID == "" {
		return "", fmt.Errorf("task_id required")
	}
	if listID == "" {
		listID = "@default"
	}

	payload := map[string]interface{}{}
	if title != "" {
		payload["title"] = title
	}
	if notes != "" {
		payload["notes"] = notes
	}
	if strings.TrimSpace(due) != "" {
		if formattedDue, err := formatTasksDueRFC3339(due); err == nil {
			payload["due"] = formattedDue
		} else {
			return "", fmt.Errorf("tasks update failed: invalid due time %q: %w", due, err)
		}
	}
	if len(payload) == 0 {
		return "", fmt.Errorf("tasks update failed: at least one of title, notes, or due is required")
	}

	body, _ := json.Marshal(payload)
	reqURL := fmt.Sprintf("%s/lists/%s/tasks/%s", s.baseURL, url.PathEscape(listID), url.PathEscape(taskID))
	data, err := DoGoogleRequest(ctx, s.client, http.MethodPatch, reqURL, token, body)
	if err != nil {
		return "", fmt.Errorf("tasks update failed: %w", err)
	}
	var resp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(data, &resp)
	if resp.ID == "" {
		resp.ID = taskID
	}
	return fmt.Sprintf("Google Task updated (Task ID: %s, Tasklist ID: %s).", resp.ID, listID), nil
}

func (s *TasksService) Delete(ctx context.Context, token, listID, taskID string) (string, error) {
	if taskID == "" {
		return "", fmt.Errorf("task_id required")
	}
	if listID == "" {
		listID = "@default"
	}
	reqURL := fmt.Sprintf("%s/lists/%s/tasks/%s", s.baseURL, url.PathEscape(listID), url.PathEscape(taskID))
	if _, err := DoGoogleRequest(ctx, s.client, http.MethodDelete, reqURL, token, nil); err != nil {
		return "", fmt.Errorf("tasks delete failed: %w", err)
	}
	return fmt.Sprintf("Google Task %s deleted (Tasklist ID: %s).", taskID, listID), nil
}
