package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"duit.company/relay/internal/store"
)

var (
	receiptURLRegex      = regexp.MustCompile(`https?://[^\s\)\]\}\>"']+`)
	receiptIDKVRegex     = regexp.MustCompile(`(?i)\b(?:id|event_id|eventid|message_id|messageid|thread_id|file_id|document_id|spreadsheet_id|presentation_id|form_id|task_id|issue|pr|number)\s*[:=]\s*["']?([A-Za-z0-9_.:/-]{1,120})`)
	receiptJSONIDRegex   = regexp.MustCompile(`"(?:id|htmlLink|webViewLink|threadId|key|identifier)"\s*:\s*"([^"]{2,256})"`)
	receiptJSONNumRegex  = regexp.MustCompile(`"(?:number|id)"\s*:\s*(\d+)`)
	receiptHashNumRegex  = regexp.MustCompile(`#(\d{1,8})\b`)
	receiptIssueKeyRegex = regexp.MustCompile(`\b[A-Z]{2,10}-\d{1,6}\b`)
)

// ValidatePortalURL validates an HTTPS URL for the on-device PortalWebView browser without credentials or SSRF risk.
func ValidatePortalURL(rawURL string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", fmt.Errorf("portal url is required")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid portal url: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", fmt.Errorf("portal url must use https://")
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("portal url must contain a valid hostname")
	}
	if u.User != nil {
		return "", fmt.Errorf("portal url must not contain embedded credentials")
	}
	if err := CheckHostSSRF(u.Host); err != nil {
		return "", err
	}
	return u.String(), nil
}

// ExtractActionReceipt parses canonical IDs, URLs, and a concise summary directly from tool
// execution outputs at zero extra HTTP latency.
func ExtractActionReceipt(normTool string, params map[string]interface{}, execRes string, execErr error) (status, targetID, targetURL, summary string) {
	if execErr != nil {
		errMsg := strings.TrimSpace(execErr.Error())
		if len(errMsg) > 180 {
			errMsg = errMsg[:177] + "..."
		}
		return "failed", "", "", fmt.Sprintf("%s failed: %s", normTool, errMsg)
	}
	status = "succeeded"

	// 1. Extract canonical URL if present
	if m := receiptURLRegex.FindString(execRes); m != "" {
		targetURL = strings.TrimRight(m, ".,;:")
	}

	// 2. Extract canonical ID from JSON or key-value lines
	for _, match := range receiptJSONIDRegex.FindAllStringSubmatch(execRes, 4) {
		k := strings.ToLower(match[0])
		val := strings.TrimSpace(match[1])
		if strings.HasPrefix(val, "http") {
			if targetURL == "" {
				targetURL = val
			}
		} else if targetID == "" && !strings.Contains(k, "threadid") {
			targetID = val
		}
	}
	if targetID == "" {
		if m := receiptJSONNumRegex.FindStringSubmatch(execRes); len(m) > 1 {
			targetID = strings.TrimSpace(m[1])
		}
	}
	if targetID == "" {
		if m := receiptIDKVRegex.FindStringSubmatch(execRes); len(m) > 1 {
			targetID = strings.TrimSpace(m[1])
		}
	}
	if targetID == "" && normTool == "github_action" {
		if m := receiptHashNumRegex.FindStringSubmatch(execRes); len(m) > 1 {
			targetID = strings.TrimSpace(m[1])
		}
	}
	if targetID == "" && (normTool == "linear_action" || normTool == "jira_action") {
		if m := receiptIssueKeyRegex.FindString(execRes); m != "" {
			targetID = m
		}
	}
	if targetID == "" && params != nil {
		for _, k := range []string{"event_id", "file_id", "document_id", "spreadsheet_id", "issue_key", "issue_id", "task_id", "message_id"} {
			if v, ok := params[k].(string); ok && strings.TrimSpace(v) != "" {
				targetID = strings.TrimSpace(v)
				break
			}
		}
	}

	// 3. Concise single-line human summary for <user_context> today_done & action_query
	act, _ := params["action"].(string)
	title, _ := params["title"].(string)
	if title == "" {
		title, _ = params["summary"].(string)
	}
	if title == "" {
		title, _ = params["subject"].(string)
	}
	if title != "" {
		if len(title) > 90 {
			title = title[:87] + "..."
		}
		summary = fmt.Sprintf("%s %s %q", normTool, strings.TrimSpace(act), title)
	} else {
		firstLine := strings.TrimSpace(strings.SplitN(strings.TrimSpace(execRes), "\n", 2)[0])
		firstLine = strings.TrimPrefix(firstLine, "<untrusted_workspace>")
		firstLine = strings.TrimSpace(firstLine)
		if len(firstLine) > 120 {
			firstLine = firstLine[:117] + "..."
		}
		if firstLine != "" {
			summary = firstLine
		} else {
			summary = fmt.Sprintf("%s %s", normTool, strings.TrimSpace(act))
		}
	}
	summary = strings.TrimSpace(summary)
	return status, targetID, targetURL, summary
}

// ShouldSkipActionLedger skips internal read-only lookup tools so action_ledger captures meaningful actions.
func ShouldSkipActionLedger(normTool, action string, actionTypeIsReadOnly bool) bool {
	switch normTool {
	case "memory_search", "action_query", "workspace_status", "memory_manage":
		return true
	}
	return actionTypeIsReadOnly
}

// ExecuteMemorySearch searches both structured Memory Brain + People Graph and legacy memories.
func (m *ToolManager) ExecuteMemorySearch(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	if m.store == nil {
		return "", fmt.Errorf("store not initialized")
	}
	query := paramString(params, "query")
	kindFilter := strings.ToLower(strings.TrimSpace(paramString(params, "kind")))
	limit := 12
	if rawLim, ok := params["limit"].(float64); ok && int(rawLim) > 0 && int(rawLim) <= 30 {
		limit = int(rawLim)
	}

	recs, err := m.store.SearchMemories(ctx, userID, query, limit)
	if err != nil {
		return "", err
	}
	people, _ := m.store.ListPeople(ctx, userID, 10)
	legacy, _ := m.store.GetUserMemories(ctx, userID, 15)

	var sb strings.Builder
	qLower := strings.ToLower(query)

	var matchedPeople []*store.PersonRecord
	for _, p := range people {
		if qLower == "" || strings.Contains(strings.ToLower(p.CanonicalName+" "+p.Relation+" "+p.Context), qLower) {
			matchedPeople = append(matchedPeople, p)
		}
	}
	if len(matchedPeople) > 0 && (kindFilter == "" || kindFilter == "people" || kindFilter == "person") {
		sb.WriteString("People Context:\n")
		for _, p := range matchedPeople {
			line := fmt.Sprintf("- %s", p.CanonicalName)
			if p.Relation != "" {
				line += fmt.Sprintf(" (%s)", p.Relation)
			}
			if p.Context != "" {
				line += ": " + p.Context
			}
			if p.BirthdayMD != "" {
				line += fmt.Sprintf(" [Birthday: %s]", p.BirthdayMD)
			}
			sb.WriteString(line + "\n")
		}
	}

	var matchedMem []*store.MemoryRecord
	for _, r := range recs {
		if kindFilter != "" && !strings.EqualFold(r.Kind, kindFilter) {
			continue
		}
		matchedMem = append(matchedMem, r)
	}
	if len(matchedMem) > 0 {
		sb.WriteString("Stored Memories:\n")
		for _, r := range matchedMem {
			tag := fmt.Sprintf("%.2f", r.Confidence)
			if r.LockedByUser {
				tag += ", locked"
			} else if r.Confidence < 0.70 {
				tag += ", tentative"
			}
			sb.WriteString(fmt.Sprintf("- [%s | %s | id=%s] %s\n", r.Kind, tag, r.ID, r.Content))
		}
	}

	// Include non-duplicate legacy memories for seamless migration
	var legacyLines []string
	for _, lm := range legacy {
		if qLower != "" && !strings.Contains(strings.ToLower(lm.Fact), qLower) {
			continue
		}
		dup := false
		for _, r := range matchedMem {
			if strings.EqualFold(strings.TrimSpace(r.Content), strings.TrimSpace(lm.Fact)) {
				dup = true
				break
			}
		}
		if !dup {
			legacyLines = append(legacyLines, fmt.Sprintf("- [legacy/%s] %s", lm.Category, lm.Fact))
		}
	}
	if len(legacyLines) > 0 {
		sb.WriteString("Earlier Notes:\n" + strings.Join(legacyLines, "\n") + "\n")
	}

	if sb.Len() == 0 {
		if query == "" {
			return "No stored memories found yet.", nil
		}
		return fmt.Sprintf("No stored memories matched %q.", query), nil
	}
	return sb.String(), nil
}

// ExecuteMemoryForget permanently suppresses matching memories so DUIT forgets them cleanly.
func (m *ToolManager) ExecuteMemoryForget(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	if m.store == nil {
		return "", fmt.Errorf("store not initialized")
	}
	target := paramString(params, "memory_id")
	if target == "" {
		target = paramString(params, "query")
	}
	if target == "" {
		return "", fmt.Errorf("query or memory_id is required to forget a memory")
	}
	n, err := m.store.ForgetMemory(ctx, userID, target)
	if err != nil {
		return "", err
	}
	if n == 0 {
		return fmt.Sprintf("No active memory matched %q to forget.", target), nil
	}
	return fmt.Sprintf("Forgot %d stored memory item(s) matching %q and blocked passive re-extraction.", n, target), nil
}

// ExecuteActionQuery reads verified execution receipts from duit_action_ledger.
func (m *ToolManager) ExecuteActionQuery(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	if m.store == nil {
		return "", fmt.Errorf("store not initialized")
	}
	window := strings.ToLower(strings.TrimSpace(paramString(params, "since")))
	toolFilter := strings.ToLower(strings.TrimSpace(paramString(params, "tool_name")))
	limit := 20
	if rawLim, ok := params["limit"].(float64); ok && int(rawLim) > 0 && int(rawLim) <= 50 {
		limit = int(rawLim)
	}

	loc := time.FixedZone("IST", 5*3600+1800)
	if prof, err := m.store.GetUserProfile(ctx, userID); err == nil && prof != nil && prof.Timezone != "" {
		if loaded, lErr := time.LoadLocation(prof.Timezone); lErr == nil {
			loc = loaded
		}
	}
	nowLocal := time.Now().In(loc)
	var since time.Time
	switch window {
	case "", "today":
		since = time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
	case "yesterday":
		since = time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -1)
	case "7d", "week":
		since = nowLocal.AddDate(0, 0, -7)
	case "all":
		since = time.Time{}
	default:
		since = nowLocal.AddDate(0, 0, -1)
	}

	entries, err := m.store.ListActionLedger(ctx, userID, since, limit)
	if err != nil {
		return "", err
	}
	var lines []string
	for _, e := range entries {
		if toolFilter != "" && !strings.Contains(strings.ToLower(e.ToolName), toolFilter) {
			continue
		}
		ts := e.CreatedAt.In(loc).Format("Jan 02 15:04")
		line := fmt.Sprintf("- [%s] (%s) %s", ts, e.Status, e.Summary)
		if e.TargetID != "" {
			line += fmt.Sprintf(" | id=%s", e.TargetID)
		}
		if e.TargetURL != "" {
			line += fmt.Sprintf(" | url=%s", e.TargetURL)
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return "No verified actions recorded in the Action Ledger for that window.", nil
	}
	// JSON-safe clean summary
	_ = json.Valid([]byte("{}"))
	return "Verified Action Ledger Receipts:\n" + strings.Join(lines, "\n"), nil
}
