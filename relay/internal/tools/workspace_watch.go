package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// WorkspaceChangeSignal represents a single cross-service change observed in the user's connected ecosystem.
type WorkspaceChangeSignal struct {
	Service      string // drive, docs, sheets, slides, forms, calendar, tasks, notion, github, slack
	EventType    string // created_or_updated, new_responses, updated_event, task_due_or_added, recent_update
	ItemID       string
	Title        string
	MimeType     string
	ModifiedTime string
	Link         string
	Preview      string
	MarkerKey    string
	MarkerValue  string
}

const (
	wsGlobalWatermarkKey   = "ws_watermark:global"
	maxWatchedFilesPerTick = 5
	maxPreviewChars        = 900
)

func classifyDriveMimeService(mimeType string) string {
	switch strings.ToLower(strings.TrimSpace(mimeType)) {
	case "application/vnd.google-apps.document":
		return "docs"
	case "application/vnd.google-apps.spreadsheet":
		return "sheets"
	case "application/vnd.google-apps.presentation":
		return "slides"
	case "application/vnd.google-apps.form":
		return "forms"
	default:
		return "drive"
	}
}

func truncatePreview(s string, maxLen int) string {
	clean := strings.TrimSpace(s)
	clean = strings.TrimPrefix(clean, "<untrusted_workspace>")
	clean = strings.TrimSuffix(clean, "</untrusted_workspace>")
	clean = strings.TrimSpace(clean)
	if len(clean) <= maxLen {
		return clean
	}
	return clean[:maxLen-3] + "..."
}

func parseWatchTime(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// CollectWorkspaceChangeSignals inspects all connected Google Workspace and external connector resources
// for changes newer than the user's durable watermark, reading bounded previews so DUIT can reason
// globally about whether any update matters given the user's conversation history and goals.
func (m *ToolManager) CollectWorkspaceChangeSignals(ctx context.Context, userID, googleToken string, now time.Time) ([]WorkspaceChangeSignal, error) {
	if m == nil {
		return nil, nil
	}

	watermark := now.Add(-15 * time.Minute).UTC()
	if m.store != nil {
		if rawWM, ok, err := m.store.GetProactiveMarker(ctx, userID, wsGlobalWatermarkKey); err == nil && ok {
			if parsed := parseWatchTime(rawWM); !parsed.IsZero() {
				watermark = parsed
			}
		} else {
			// Initialize watermark on first poll so historical files from months/years ago never flood the user.
			_ = m.store.SetProactiveMarker(ctx, userID, wsGlobalWatermarkKey, watermark.Format(time.RFC3339))
		}
	}

	var signals []WorkspaceChangeSignal

	// 1. Google Drive / Docs / Sheets / Slides / Forms uploads and modifications since watermark.
	if strings.TrimSpace(googleToken) != "" {
		signals = append(signals, m.collectDriveChangeSignals(ctx, userID, googleToken, watermark)...)
		signals = append(signals, m.collectFormsResponseSignals(ctx, userID, googleToken)...)
		signals = append(signals, m.collectCalendarChangeSignals(ctx, userID, googleToken, watermark, now)...)
		signals = append(signals, m.collectTasksChangeSignals(ctx, userID, googleToken, watermark)...)
	}

	// 2. External connectors (Notion / GitHub / Slack) if user has active OAuth tokens stored.
	signals = append(signals, m.collectExternalConnectorSignals(ctx, userID, watermark)...)

	return signals, nil
}

// MarkWorkspaceSignalsSeen persists per-change dedup markers and advances the global watermark
// once the proactive watcher finishes evaluating a batch of signals.
func (m *ToolManager) MarkWorkspaceSignalsSeen(ctx context.Context, userID string, signals []WorkspaceChangeSignal, now time.Time) {
	if m == nil || m.store == nil {
		return
	}
	for _, sig := range signals {
		if sig.MarkerKey != "" {
			val := sig.MarkerValue
			if val == "" {
				val = now.UTC().Format(time.RFC3339)
			}
			_ = m.store.SetProactiveMarker(ctx, userID, sig.MarkerKey, val)
		}
	}
	_ = m.store.SetProactiveMarker(ctx, userID, wsGlobalWatermarkKey, now.UTC().Format(time.RFC3339))
}

func (m *ToolManager) alreadySeenMarker(ctx context.Context, userID, key string) bool {
	if m.store == nil || strings.TrimSpace(key) == "" {
		return false
	}
	has, err := m.store.HasProactiveMarker(ctx, userID, key)
	return err == nil && has
}

func (m *ToolManager) collectDriveChangeSignals(ctx context.Context, userID, token string, watermark time.Time) []WorkspaceChangeSignal {
	drv := m.getDriveService()
	if drv == nil || drv.baseURL == "" {
		return nil
	}

	// Query files modified after watermark (buffered -1m to avoid clock skew boundary misses; dedup catches overlap).
	qTime := watermark.Add(-1 * time.Minute).UTC().Format(time.RFC3339)
	q := fmt.Sprintf("modifiedTime > '%s' and trashed = false", escapeDriveQuery(qTime))
	reqURL := fmt.Sprintf("%s/files?q=%s&orderBy=%s&pageSize=%d&fields=files(id,name,mimeType,modifiedTime,createdTime,webViewLink)",
		drv.baseURL,
		url.QueryEscape(q),
		url.QueryEscape("modifiedTime desc"),
		maxWatchedFilesPerTick,
	)

	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	data, err := DoGoogleRequest(reqCtx, drv.client, http.MethodGet, reqURL, token, nil)
	if err != nil {
		return nil
	}

	var resp struct {
		Files []struct {
			ID           string `json:"id"`
			Name         string `json:"name"`
			MimeType     string `json:"mimeType"`
			ModifiedTime string `json:"modifiedTime"`
			CreatedTime  string `json:"createdTime"`
			WebViewLink  string `json:"webViewLink"`
		} `json:"files"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil
	}

	var out []WorkspaceChangeSignal
	for _, f := range resp.Files {
		if strings.TrimSpace(f.ID) == "" || f.MimeType == "application/vnd.google-apps.folder" {
			continue
		}
		if modT := parseWatchTime(f.ModifiedTime); !modT.IsZero() && !modT.After(watermark) {
			continue
		}
		markerKey := fmt.Sprintf("ws_seen:drive:%s:%s", f.ID, strings.TrimSpace(f.ModifiedTime))
		if m.alreadySeenMarker(ctx, userID, markerKey) {
			continue
		}

		service := classifyDriveMimeService(f.MimeType)
		link := strings.TrimSpace(f.WebViewLink)
		if link == "" {
			link = fmt.Sprintf("https://drive.google.com/file/d/%s/view", f.ID)
		}

		var preview string
		readCtx, readCancel := context.WithTimeout(ctx, 6*time.Second)
		if readText, rErr := drv.ReadFile(readCtx, token, f.ID); rErr == nil {
			preview = truncatePreview(readText, maxPreviewChars)
		}
		readCancel()

		eventType := "updated_file"
		if strings.TrimSpace(f.CreatedTime) != "" && strings.TrimSpace(f.CreatedTime) == strings.TrimSpace(f.ModifiedTime) {
			eventType = "new_file"
		}

		out = append(out, WorkspaceChangeSignal{
			Service:      service,
			EventType:    eventType,
			ItemID:       f.ID,
			Title:        f.Name,
			MimeType:     f.MimeType,
			ModifiedTime: f.ModifiedTime,
			Link:         link,
			Preview:      preview,
			MarkerKey:    markerKey,
			MarkerValue:  f.ModifiedTime,
		})
	}
	return out
}

func (m *ToolManager) collectFormsResponseSignals(ctx context.Context, userID, token string) []WorkspaceChangeSignal {
	if m.store == nil {
		return nil
	}
	artifacts, err := m.store.ListRecentWorkspaceArtifacts(ctx, userID, 12)
	if err != nil || len(artifacts) == 0 {
		return nil
	}

	formsSvc := m.getFormsService()
	if formsSvc == nil || formsSvc.baseURL == "" {
		return nil
	}

	var out []WorkspaceChangeSignal
	checked := 0
	for _, art := range artifacts {
		if art == nil || art.ArtifactType != "form" || strings.TrimSpace(art.ArtifactID) == "" {
			continue
		}
		checked++
		if checked > 4 {
			break
		}
		fCtx, fCancel := context.WithTimeout(ctx, 5*time.Second)
		responses, _, rErr := formsSvc.fetchResponsesPage(fCtx, token, art.ArtifactID, "", 50)
		fCancel()
		if rErr != nil {
			continue
		}
		currCount := len(responses)
		countKey := "ws_form_count:" + art.ArtifactID
		prevRaw, hasPrev, _ := m.store.GetProactiveMarker(ctx, userID, countKey)
		prevCount := 0
		if hasPrev {
			prevCount, _ = strconv.Atoi(strings.TrimSpace(prevRaw))
		}
		if currCount > prevCount {
			delta := currCount - prevCount
			title := strings.TrimSpace(art.Title)
			if title == "" {
				title = "Google Form " + art.ArtifactID
			}
			out = append(out, WorkspaceChangeSignal{
				Service:     "forms",
				EventType:   "new_responses",
				ItemID:      art.ArtifactID,
				Title:       title,
				Link:        fmt.Sprintf("https://docs.google.com/forms/d/%s/edit#responses", art.ArtifactID),
				Preview:     fmt.Sprintf("%d new form response(s) received (total now: %d).", delta, currCount),
				MarkerKey:   countKey,
				MarkerValue: strconv.Itoa(currCount),
			})
		}
	}
	return out
}

func (m *ToolManager) collectCalendarChangeSignals(ctx context.Context, userID, token string, watermark, now time.Time) []WorkspaceChangeSignal {
	calURL := m.getCalendarBaseURL()
	if calURL == "" {
		return nil
	}
	timeMin := now.UTC().Format(time.RFC3339)
	timeMax := now.Add(48 * time.Hour).UTC().Format(time.RFC3339)
	reqURL := fmt.Sprintf("%s/calendars/primary/events?timeMin=%s&timeMax=%s&singleEvents=true&maxResults=10&orderBy=startTime",
		calURL, url.QueryEscape(timeMin), url.QueryEscape(timeMax))

	reqCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	data, err := DoGoogleRequest(reqCtx, m.getHTTPClient(), http.MethodGet, reqURL, token, nil)
	if err != nil {
		return nil
	}

	var resp struct {
		Items []struct {
			ID          string `json:"id"`
			Summary     string `json:"summary"`
			Updated     string `json:"updated"`
			Description string `json:"description"`
			HTMLLink    string `json:"htmlLink"`
			Start       struct {
				DateTime string `json:"dateTime"`
				Date     string `json:"date"`
			} `json:"start"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil
	}

	var out []WorkspaceChangeSignal
	for _, ev := range resp.Items {
		if strings.TrimSpace(ev.ID) == "" || strings.TrimSpace(ev.Updated) == "" {
			continue
		}
		if updT := parseWatchTime(ev.Updated); updT.IsZero() || !updT.After(watermark) {
			continue
		}
		markerKey := fmt.Sprintf("ws_seen:cal:%s:%s", ev.ID, strings.TrimSpace(ev.Updated))
		if m.alreadySeenMarker(ctx, userID, markerKey) {
			continue
		}
		when := strings.TrimSpace(ev.Start.DateTime)
		if when == "" {
			when = strings.TrimSpace(ev.Start.Date)
		}
		preview := fmt.Sprintf("Event scheduled for %s", when)
		if strings.TrimSpace(ev.Description) != "" {
			preview += " — " + truncatePreview(ev.Description, 220)
		}
		out = append(out, WorkspaceChangeSignal{
			Service:      "calendar",
			EventType:    "updated_or_new_event",
			ItemID:       ev.ID,
			Title:        ev.Summary,
			ModifiedTime: ev.Updated,
			Link:         ev.HTMLLink,
			Preview:      preview,
			MarkerKey:    markerKey,
			MarkerValue:  ev.Updated,
		})
	}
	return out
}

func (m *ToolManager) collectTasksChangeSignals(ctx context.Context, userID, token string, watermark time.Time) []WorkspaceChangeSignal {
	tasksSvc := m.getTasksService()
	if tasksSvc == nil || tasksSvc.baseURL == "" {
		return nil
	}
	reqURL := fmt.Sprintf("%s/lists/@default/tasks?showCompleted=false&maxResults=10", tasksSvc.baseURL)
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	data, err := DoGoogleRequest(reqCtx, tasksSvc.client, http.MethodGet, reqURL, token, nil)
	if err != nil {
		return nil
	}
	var resp struct {
		Items []struct {
			ID      string `json:"id"`
			Title   string `json:"title"`
			Updated string `json:"updated"`
			Due     string `json:"due"`
			Notes   string `json:"notes"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil
	}

	var out []WorkspaceChangeSignal
	for _, t := range resp.Items {
		if strings.TrimSpace(t.ID) == "" || strings.TrimSpace(t.Title) == "" || strings.TrimSpace(t.Updated) == "" {
			continue
		}
		if updT := parseWatchTime(t.Updated); updT.IsZero() || !updT.After(watermark) {
			continue
		}
		markerKey := fmt.Sprintf("ws_seen:task:%s:%s", t.ID, strings.TrimSpace(t.Updated))
		if m.alreadySeenMarker(ctx, userID, markerKey) {
			continue
		}
		var details []string
		if strings.TrimSpace(t.Due) != "" {
			details = append(details, "Due: "+t.Due)
		}
		if strings.TrimSpace(t.Notes) != "" {
			details = append(details, truncatePreview(t.Notes, 200))
		}
		out = append(out, WorkspaceChangeSignal{
			Service:      "tasks",
			EventType:    "task_updated",
			ItemID:       t.ID,
			Title:        t.Title,
			ModifiedTime: t.Updated,
			Preview:      strings.Join(details, " | "),
			MarkerKey:    markerKey,
			MarkerValue:  t.Updated,
		})
	}
	return out
}

func (m *ToolManager) collectExternalConnectorSignals(ctx context.Context, userID string, watermark time.Time) []WorkspaceChangeSignal {
	if m.vault == nil {
		return nil
	}
	var out []WorkspaceChangeSignal

	// Jira / Linear / Notion recent issues/pages when connected.
	for _, ext := range []struct {
		provider string
		service  string
		title    string
		action   string
	}{
		{"notion", "notion", "Notion Recent Pages", "search"},
		{"linear", "linear", "Linear Active Issues", "list_issues"},
		{"jira", "jira", "Jira Active Issues", "search_issues"},
	} {
		if tokData, err := m.GetExternalOAuthToken(ctx, userID, ext.provider); err == nil && tokData != nil && strings.TrimSpace(tokData.AccessToken) != "" {
			eCtx, eCancel := context.WithTimeout(ctx, 5*time.Second)
			if res, rErr := m.ExecuteExternalConnector(eCtx, userID, ext.provider, map[string]interface{}{
				"action": ext.action,
				"query":  "",
			}); rErr == nil && strings.TrimSpace(res) != "" && !strings.Contains(strings.ToLower(res), "no matching") {
				markerKey := fmt.Sprintf("ws_seen:%s:%s", ext.provider, watermark.UTC().Format("20060102T15"))
				if !m.alreadySeenMarker(ctx, userID, markerKey) {
					out = append(out, WorkspaceChangeSignal{
						Service:     ext.service,
						EventType:   "recent_workspace_snapshot",
						Title:       ext.title,
						Preview:     truncatePreview(res, 500),
						MarkerKey:   markerKey,
						MarkerValue: "seen",
					})
				}
			}
			eCancel()
		}
	}

	return out
}

// CollectOnboardingSnapshot gathers a fast, read-only snapshot right when a user connects
// Google Workspace or LinkedIn so DUIT can proactively greet them with relevant insights and questions.
func (m *ToolManager) CollectOnboardingSnapshot(ctx context.Context, userID, provider string) string {
	if m == nil {
		return ""
	}
	var sb strings.Builder
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "google":
		token, err := m.GetGoogleAccessToken(ctx, userID)
		if err != nil || strings.TrimSpace(token) == "" {
			return ""
		}
		// 1. Recent Drive files (irrespective of 15-min watermark, up to 6 most recently modified)
		if drv := m.getDriveService(); drv != nil && drv.baseURL != "" {
			reqURL := fmt.Sprintf("%s/files?q=%s&orderBy=%s&pageSize=6&fields=files(id,name,mimeType,modifiedTime,webViewLink)",
				drv.baseURL, url.QueryEscape("trashed = false"), url.QueryEscape("modifiedTime desc"))
			rCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
			if data, gErr := DoGoogleRequest(rCtx, drv.client, http.MethodGet, reqURL, token, nil); gErr == nil {
				var resp struct {
					Files []struct {
						Name         string `json:"name"`
						MimeType     string `json:"mimeType"`
						ModifiedTime string `json:"modifiedTime"`
					} `json:"files"`
				}
				if json.Unmarshal(data, &resp) == nil && len(resp.Files) > 0 {
					sb.WriteString("Recent Google Drive Files:\n")
					for _, f := range resp.Files {
						sb.WriteString(fmt.Sprintf("- %s (%s, updated %s)\n", f.Name, classifyDriveMimeService(f.MimeType), f.ModifiedTime))
					}
				}
			}
			cancel()
		}
		// 2. Upcoming 7-day Calendar events
		if cal := m.getCalendarBaseURL(); cal != "" {
			now := time.Now()
			reqURL := fmt.Sprintf("%s/calendars/primary/events?timeMin=%s&timeMax=%s&singleEvents=true&orderBy=startTime&maxResults=6",
				cal, url.QueryEscape(now.UTC().Format(time.RFC3339)), url.QueryEscape(now.Add(7*24*time.Hour).UTC().Format(time.RFC3339)))
			rCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
			if data, cErr := DoGoogleRequest(rCtx, m.getHTTPClient(), http.MethodGet, reqURL, token, nil); cErr == nil {
				var resp struct {
					Items []struct {
						Summary string `json:"summary"`
						Start   struct {
							DateTime string `json:"dateTime"`
							Date     string `json:"date"`
						} `json:"start"`
					} `json:"items"`
				}
				if json.Unmarshal(data, &resp) == nil && len(resp.Items) > 0 {
					sb.WriteString("\nUpcoming Calendar Events (7d):\n")
					for _, ev := range resp.Items {
						when := ev.Start.DateTime
						if when == "" {
							when = ev.Start.Date
						}
						sb.WriteString(fmt.Sprintf("- %s (%s)\n", ev.Summary, when))
					}
				}
			}
			cancel()
		}
		// 3. Recent unread Gmail highlight + Pending Tasks
		gCtx, gCancel := context.WithTimeout(ctx, 6*time.Second)
		if emails, gErr := m.SearchEmails(gCtx, userID, "is:unread", 5); gErr == nil && strings.TrimSpace(emails) != "" && !strings.Contains(strings.ToLower(emails), "no matching") {
			sb.WriteString("\nUnread Inbox Highlights:\n" + truncatePreview(emails, 550) + "\n")
		}
		gCancel()
		if tSvc := m.getTasksService(); tSvc != nil {
			tCtx, tCancel := context.WithTimeout(ctx, 5*time.Second)
			if tRes, tErr := tSvc.Execute(tCtx, token, map[string]interface{}{"action": "list"}); tErr == nil && strings.TrimSpace(tRes) != "" && !strings.Contains(strings.ToLower(tRes), "no pending tasks") {
				sb.WriteString("\nGoogle Tasks:\n" + truncatePreview(tRes, 400) + "\n")
			}
			tCancel()
		}
	case "linkedin":
		lCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		if prof, err := m.GetLinkedInProfile(lCtx, userID); err == nil && strings.TrimSpace(prof) != "" {
			sb.WriteString(truncatePreview(prof, 400) + "\n")
		}
		if posts, err := m.ListMyLinkedInPosts(lCtx, userID); err == nil && strings.TrimSpace(posts) != "" {
			sb.WriteString(truncatePreview(posts, 450) + "\n")
		}
		cancel()
	}
	return strings.TrimSpace(sb.String())
}

// BuildWorkspaceSignalsBlock formats detected cross-service changes for LLM relevance analysis,
// clearly separating external untrusted file/message content from instructions.
func BuildWorkspaceSignalsBlock(signals []WorkspaceChangeSignal) string {
	var sb strings.Builder
	sb.WriteString("<workspace_changes>\n")
	for i, s := range signals {
		sb.WriteString(fmt.Sprintf("%d. [%s | %s] Title: %q", i+1, strings.ToUpper(s.Service), s.EventType, s.Title))
		if s.MimeType != "" {
			sb.WriteString(fmt.Sprintf(" (%s)", s.MimeType))
		}
		if s.ModifiedTime != "" {
			sb.WriteString(fmt.Sprintf(" | Modified: %s", s.ModifiedTime))
		}
		if s.Link != "" {
			sb.WriteString(fmt.Sprintf(" | Link: %s", s.Link))
		}
		sb.WriteString("\n")
		if strings.TrimSpace(s.Preview) != "" {
			sb.WriteString("   <untrusted_content>\n   " + strings.ReplaceAll(s.Preview, "\n", "\n   ") + "\n   </untrusted_content>\n")
		}
	}
	sb.WriteString("</workspace_changes>")
	return sb.String()
}
