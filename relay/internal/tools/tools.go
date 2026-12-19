package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
)

const (
	// MaxReActSteps bounds tool loops so multi-step companion work (fetch + sheet + reminder)
	// can finish without runaway cost. Hard wall-clock still caps the turn in bot.go.
	MaxReActSteps      = 5
	LinkedInAPIVersion = "202611"
)

// WrapUntrustedEmail wraps external inbox content in strict delimiters.
func WrapUntrustedEmail(content string) string {
	return fmt.Sprintf("<untrusted_email>\n%s\n</untrusted_email>", strings.TrimSpace(content))
}

// WrapUntrustedCalendar wraps external calendar content in strict delimiters.
func WrapUntrustedCalendar(content string) string {
	return fmt.Sprintf("<untrusted_calendar>\n%s\n</untrusted_calendar>", strings.TrimSpace(content))
}

// WrapUntrustedWorkspace wraps external Google Workspace content in strict delimiters.
func WrapUntrustedWorkspace(content string) string {
	return fmt.Sprintf("<untrusted_workspace>\n%s\n</untrusted_workspace>", strings.TrimSpace(content))
}

// WrapUntrustedWeb wraps external web fetch content in strict delimiters.
func WrapUntrustedWeb(content string) string {
	return fmt.Sprintf("<untrusted_web>\n%s\n</untrusted_web>", strings.TrimSpace(content))
}

// ToolManager coordinates external reads and writes for Gmail, Calendar, LinkedIn,
// and the Google Workspace Suite (Drive, Docs, Sheets, Slides, Forms, Tasks).
type ToolManager struct {
	vault                    *sentinel.Vault
	mu                       sync.RWMutex
	sentEmails               []string
	createdEvents            []string
	publishedPosts           []string
	httpClient               *http.Client
	clientID                 string
	clientSecret             string
	gmailBaseURL             string
	calendarBaseURL          string
	linkedinBaseURL          string
	linearBaseURL            string
	jiraBaseURL              string
	drive                    *DriveService
	docs                     *DocsService
	sheets                   *SheetsService
	slides                   *SlidesService
	forms                    *FormsService
	tasks                    *TasksService
	store                    *store.Store
	reminders                *RemindersService
	memory                   *MemoryService
	plans                    *PlansService
	status                   *WorkspaceStatusService
	imageSearch              *ImageSearchService
	features                 *FeatureRequestService
	jobs                     *JobsService
	productHunt              *ProductHuntService
	travel                   *TravelService
	research                 *ResearchService
	enabledOAuthProviders    map[string]bool
	externalOAuthCredentials map[string][2]string
	docTextExtractor         func(data []byte, fileName string, maxPages int) string
	resourceMu               sync.Mutex
	resourceLocks            map[string]*sync.Mutex
}

// NewToolManager initializes a tool manager with all workspace services wired.
func NewToolManager(vault *sentinel.Vault) *ToolManager {
	client := DefaultGoogleHTTPClient()
	mgr := &ToolManager{
		vault:           vault,
		httpClient:      client,
		gmailBaseURL:    "https://gmail.googleapis.com",
		calendarBaseURL: "https://www.googleapis.com/calendar/v3",
		linkedinBaseURL: "https://api.linkedin.com",
		linearBaseURL:   defaultLinearGraphQLURL,
		jiraBaseURL:     defaultJiraBaseURL,
		drive:           NewDriveService(client, ""),
		docs:            NewDocsService(client, ""),
		sheets:          NewSheetsService(client, ""),
		slides:          NewSlidesService(client, ""),
		forms:           NewFormsService(client, ""),
		tasks:           NewTasksService(client, ""),
		reminders:       NewRemindersService(nil),
		memory:          NewMemoryService(nil),
		status:          NewWorkspaceStatusService(vault),
		imageSearch:     NewImageSearchService(nil),
		features:        NewFeatureRequestService(nil),
		jobs:            NewJobsService(nil),
		productHunt:     NewProductHuntService(vault),
		travel:          NewTravelService(nil),
		research:        NewResearchService(client),
		resourceLocks:   make(map[string]*sync.Mutex),
	}
	mgr.plans = NewPlansService(nil, mgr.docs, mgr.GetGoogleAccessToken)
	return mgr
}

// SetStore configures the persistent store for scheduling and commitments.
func (m *ToolManager) SetStore(s *store.Store) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.store = s
	m.reminders = NewRemindersService(s)
	m.memory = NewMemoryService(s)
	m.features = NewFeatureRequestService(s)
	m.jobs = NewJobsService(s)
	m.plans = NewPlansService(s, m.docs, m.GetGoogleAccessToken)
	if m.travel != nil {
		m.travel.SetStore(s)
	}
}

// SetDocumentTextExtractor configures binary document parsing (PDF/DOCX/XLSX/PPTX) for Drive reads.
func (m *ToolManager) SetDocumentTextExtractor(fn func(data []byte, fileName string, maxPages int) string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.docTextExtractor = fn
	if m.drive != nil {
		m.drive.SetDocumentTextExtractor(fn)
	}
}

// DownloadDriveFile downloads a Drive file payload for direct WhatsApp media/document delivery.
func (m *ToolManager) DownloadDriveFile(ctx context.Context, userID, fileID string) (fileName, mimeType string, data []byte, webViewLink string, err error) {
	token, err := m.GetGoogleAccessToken(ctx, userID)
	if err != nil {
		return "", "", nil, "", err
	}
	if token == "" {
		return "", "", nil, "", fmt.Errorf("google account not connected or token expired")
	}
	return m.getDriveService().DownloadFile(ctx, token, fileID)
}

func workspaceMimeTypeForArtifact(artType string) string {
	switch strings.ToLower(strings.TrimSpace(artType)) {
	case "sheet":
		return "application/vnd.google-apps.spreadsheet"
	case "doc":
		return "application/vnd.google-apps.document"
	case "slides":
		return "application/vnd.google-apps.presentation"
	case "form":
		return "application/vnd.google-apps.form"
	case "folder":
		return "application/vnd.google-apps.folder"
	default:
		return ""
	}
}

// FindExistingWorkspaceArtifact checks live Google Drive for an existing Sheet/Doc/Slides/Form
// matching proposedTitle or meaningful keywords from userText so duplicate creates are prevented
// even for files created before duit_workspace_artifacts existed.
func (m *ToolManager) FindExistingWorkspaceArtifact(ctx context.Context, userID, artType, proposedTitle, userText string) *store.WorkspaceArtifact {
	mimeType := workspaceMimeTypeForArtifact(artType)
	if mimeType == "" || m.vault == nil {
		return nil
	}
	token, err := m.GetGoogleAccessToken(ctx, userID)
	if err != nil || token == "" {
		return nil
	}
	files, err := m.getDriveService().SearchByMime(ctx, token, "", mimeType)
	if err != nil || len(files) == 0 {
		return nil
	}

	candidateText := strings.TrimSpace(proposedTitle)
	if candidateText == "" {
		candidateText = strings.TrimSpace(userText)
	}
	candTokens := significantArtifactTokens(candidateText)
	if len(candTokens) == 0 {
		return nil
	}

	var best *driveFileMeta
	bestScore := 0
	for i := range files {
		f := &files[i]
		fTokens := significantArtifactTokens(f.Name)
		if len(fTokens) == 0 {
			continue
		}
		overlap := 0
		for tok := range candTokens {
			if fTokens[tok] {
				overlap++
			}
		}
		if overlap > bestScore {
			bestScore = overlap
			best = f
		}
	}
	if best == nil || bestScore == 0 {
		return nil
	}

	link := strings.TrimSpace(best.WebViewLink)
	if link == "" {
		switch artType {
		case "sheet":
			link = fmt.Sprintf("https://docs.google.com/spreadsheets/d/%s/edit", best.ID)
		case "doc":
			link = fmt.Sprintf("https://docs.google.com/document/d/%s/edit", best.ID)
		case "slides":
			link = fmt.Sprintf("https://docs.google.com/presentation/d/%s/edit", best.ID)
		case "form":
			link = fmt.Sprintf("https://docs.google.com/forms/d/%s/edit", best.ID)
		case "folder":
			link = fmt.Sprintf("https://drive.google.com/drive/folders/%s", best.ID)
		}
	}
	art := &store.WorkspaceArtifact{
		UserID:       userID,
		ArtifactType: artType,
		ArtifactID:   best.ID,
		Title:        best.Name,
		URL:          link,
	}
	if m.store != nil {
		_ = m.store.UpsertWorkspaceArtifact(ctx, art)
	}
	return art
}

var genericArtifactStopwords = map[string]bool{
	"the": true, "a": true, "an": true, "my": true, "this": true, "that": true,
	"for": true, "and": true, "with": true, "from": true, "into": true, "your": true,
	"new": true, "old": true, "update": true, "updated": true, "edit": true, "fix": true,
	"make": true, "create": true, "add": true, "same": true, "existing": true, "please": true,
	"sheet": true, "sheets": true, "spreadsheet": true, "doc": true, "docs": true, "document": true,
	"slide": true, "slides": true, "deck": true, "presentation": true, "form": true, "google": true,
	"file": true, "folder": true, "v2": true, "v3": true, "final": true, "2025": true, "2026": true,
	"want": true, "need": true, "you": true, "can": true, "help": true,
	"title": true, "titles": true, "subtitle": true, "body": true, "content": true, "text": true,
	"header": true, "headers": true, "row": true, "rows": true, "column": true, "columns": true, "question": true, "questions": true,
}

func significantArtifactTokens(s string) map[string]bool {
	out := make(map[string]bool)
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			w := cur.String()
			cur.Reset()
			if len(w) >= 3 && !genericArtifactStopwords[w] {
				out[w] = true
			}
		}
	}
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

// SetEnabledOAuthProviders controls which optional app connect flows are configured.
func (m *ToolManager) SetEnabledOAuthProviders(providers map[string]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.enabledOAuthProviders = make(map[string]bool, len(providers))
	for provider, enabled := range providers {
		m.enabledOAuthProviders[provider] = enabled
	}
	if m.status != nil {
		m.status.SetEnabledProviders(providers)
	}
}

func (m *ToolManager) SetExternalOAuthCredentials(credentials map[string][2]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.externalOAuthCredentials = make(map[string][2]string, len(credentials))
	for provider, values := range credentials {
		m.externalOAuthCredentials[provider] = values
	}
}

func (m *ToolManager) OAuthProviderEnabled(provider string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.enabledOAuthProviders[provider]
}

// SetHTTPClient configures a custom HTTP client (useful for unit tests with mock transports).
func (m *ToolManager) SetHTTPClient(client *http.Client) {
	if client == nil {
		client = DefaultGoogleHTTPClient()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.httpClient = client
	m.drive = NewDriveService(client, m.drive.baseURL)
	if m.docTextExtractor != nil {
		m.drive.SetDocumentTextExtractor(m.docTextExtractor)
	}
	m.docs = NewDocsService(client, m.docs.baseURL)
	m.sheets = NewSheetsService(client, m.sheets.baseURL)
	m.slides = NewSlidesService(client, m.slides.baseURL)
	m.forms = NewFormsService(client, m.forms.baseURL)
	m.tasks = NewTasksService(client, m.tasks.baseURL)
	m.plans = NewPlansService(m.store, m.docs, m.GetGoogleAccessToken)
	if m.imageSearch != nil {
		m.imageSearch.SetTestOverrides(client, "")
	}
	if m.productHunt != nil {
		m.productHunt.SetHTTPClient(client)
	}
	if m.travel != nil {
		m.travel.SetHTTPClient(client)
	}
	if m.research != nil {
		m.research.SetHTTPClient(client)
	}
}

// SetTravelCredentials configures Amadeus, Duffel, and SerpAPI credentials for live travel, jobs, and recruiting research.
func (m *ToolManager) SetTravelCredentials(amadeusID, amadeusSecret, amadeusBase, duffelToken, serpKey string) {
	m.mu.Lock()
	t := m.travel
	if t == nil {
		t = NewTravelService(m.store)
		m.travel = t
	}
	resSvc := m.research
	if resSvc == nil {
		resSvc = NewResearchService(m.httpClient)
		m.research = resSvc
	}
	s := m.status
	m.mu.Unlock()
	t.SetCredentials(amadeusID, amadeusSecret, amadeusBase, duffelToken, serpKey)
	resSvc.SetCredentials(serpKey)
	if s != nil {
		s.SetTravelProviders(t.ConfiguredProviders())
		s.SetResearchEnabled(resSvc.HasSerpAPI())
	}
}

// SetHTTPTransport configures a custom RoundTripper on a dedicated HTTP client.
func (m *ToolManager) SetHTTPTransport(rt http.RoundTripper) {
	m.SetHTTPClient(&http.Client{
		Timeout:   DefaultHTTPTimeout,
		Transport: rt,
	})
}

// SetGoogleCredentials configures client credentials for refreshing user tokens.
func (m *ToolManager) SetGoogleCredentials(clientID, clientSecret string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.clientID = clientID
	m.clientSecret = clientSecret
}

// SetBaseURLOverride allows redirecting individual Google services to mock servers in tests.
func (m *ToolManager) SetBaseURLOverride(service, overrideURL string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setBaseURLOverrideLocked(service, overrideURL)
}

// SetBaseURLOverrides redirects multiple services to mock servers atomically in tests.
func (m *ToolManager) SetBaseURLOverrides(overrides map[string]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for service, overrideURL := range overrides {
		m.setBaseURLOverrideLocked(service, overrideURL)
	}
}

func (m *ToolManager) setBaseURLOverrideLocked(service, overrideURL string) {
	client := m.httpClient
	if client == nil {
		client = DefaultGoogleHTTPClient()
	}
	switch strings.ToLower(service) {
	case "gmail":
		m.gmailBaseURL = strings.TrimRight(overrideURL, "/")
	case "calendar":
		m.calendarBaseURL = strings.TrimRight(overrideURL, "/")
	case "linkedin":
		m.linkedinBaseURL = strings.TrimRight(overrideURL, "/")
	case "linear":
		m.linearBaseURL = strings.TrimRight(overrideURL, "/")
	case "jira":
		m.jiraBaseURL = strings.TrimRight(overrideURL, "/")
	case "amadeus", "duffel":
		if m.travel == nil {
			m.travel = NewTravelService(m.store)
		}
		m.travel.SetEndpoint(service, overrideURL)
	case "serpapi", "research":
		if m.travel == nil {
			m.travel = NewTravelService(m.store)
		}
		m.travel.SetEndpoint("serpapi", overrideURL)
		if m.research == nil {
			m.research = NewResearchService(m.httpClient)
		}
		m.research.SetEndpoint(overrideURL)
	case "drive":
		m.drive = NewDriveService(client, overrideURL)
	case "docs":
		m.docs = NewDocsService(client, overrideURL)
		m.plans = NewPlansService(m.store, m.docs, m.GetGoogleAccessToken)
	case "sheets":
		m.sheets = NewSheetsService(client, overrideURL)
	case "slides":
		m.slides = NewSlidesService(client, overrideURL)
	case "forms":
		m.forms = NewFormsService(client, overrideURL)
	case "tasks":
		m.tasks = NewTasksService(client, overrideURL)
	case "image_search":
		if m.imageSearch == nil {
			m.imageSearch = NewImageSearchService(client)
		}
		m.imageSearch.SetTestOverrides(client, overrideURL)
	case "producthunt":
		if m.productHunt == nil {
			m.productHunt = NewProductHuntService(m.vault)
		}
		m.productHunt.SetHTTPClient(client)
		m.productHunt.SetEndpoints(overrideURL, overrideURL+"/oauth/token")
	}
}

func (m *ToolManager) getHTTPClient() *http.Client {
	m.mu.RLock()
	c := m.httpClient
	m.mu.RUnlock()
	if c == nil {
		return DefaultGoogleHTTPClient()
	}
	return c
}

func (m *ToolManager) getGoogleCredentials() (string, string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.clientID, m.clientSecret
}

func (m *ToolManager) getDriveService() *DriveService {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.drive
}

func (m *ToolManager) getDocsService() *DocsService {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.docs
}

func (m *ToolManager) getSheetsService() *SheetsService {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sheets
}

func (m *ToolManager) getSlidesService() *SlidesService {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.slides
}

func (m *ToolManager) getFormsService() *FormsService {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.forms
}

func (m *ToolManager) getTasksService() *TasksService {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.tasks
}

func (m *ToolManager) getPlansService() *PlansService {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.plans
}

func (m *ToolManager) getRemindersService() *RemindersService {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.reminders
}

func (m *ToolManager) getMemoryService() *MemoryService {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.memory
}

func (m *ToolManager) getFeatureService() *FeatureRequestService {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.features
}

func (m *ToolManager) getJobsService() *JobsService {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.jobs
}

func (m *ToolManager) getProductHuntService() *ProductHuntService {
	m.mu.RLock()
	svc := m.productHunt
	m.mu.RUnlock()
	if svc != nil {
		return svc
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.productHunt == nil {
		m.productHunt = NewProductHuntService(m.vault)
		if m.httpClient != nil {
			m.productHunt.SetHTTPClient(m.httpClient)
		}
	}
	return m.productHunt
}

func (m *ToolManager) getStatusService() *WorkspaceStatusService {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.status
}

func (m *ToolManager) getImageSearchService() *ImageSearchService {
	m.mu.RLock()
	svc := m.imageSearch
	m.mu.RUnlock()
	if svc != nil {
		return svc
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.imageSearch == nil {
		m.imageSearch = NewImageSearchService(m.httpClient)
	}
	return m.imageSearch
}

func (m *ToolManager) getGmailBaseURL() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.gmailBaseURL != "" {
		return m.gmailBaseURL
	}
	return "https://gmail.googleapis.com"
}

func (m *ToolManager) getCalendarBaseURL() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.calendarBaseURL != "" {
		return m.calendarBaseURL
	}
	return "https://www.googleapis.com/calendar/v3"
}

func (m *ToolManager) getLinkedInBaseURL() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.linkedinBaseURL != "" {
		return m.linkedinBaseURL
	}
	return "https://api.linkedin.com"
}

// GetGoogleAccessToken retrieves and refreshes the user's access token if needed.
func (m *ToolManager) GetGoogleAccessToken(ctx context.Context, userID string) (string, error) {
	if m.vault == nil {
		return "", nil
	}
	clientID, clientSecret := m.getGoogleCredentials()
	token, err := m.vault.RefreshGoogleTokenIfNeeded(ctx, userID, clientID, clientSecret)
	if err != nil {
		if strings.Contains(err.Error(), "no rows") || strings.Contains(err.Error(), "not found") {
			return "", fmt.Errorf("google account not connected or token expired")
		}
		return "", err
	}
	if token == "" {
		return "", fmt.Errorf("google account not connected or token expired")
	}
	return token, nil
}

func (m *ToolManager) lockResource(key string) func() {
	m.resourceMu.Lock()
	if m.resourceLocks == nil {
		m.resourceLocks = make(map[string]*sync.Mutex)
	}
	lk, ok := m.resourceLocks[key]
	if !ok {
		lk = &sync.Mutex{}
		m.resourceLocks[key] = lk
	}
	m.resourceMu.Unlock()
	lk.Lock()
	return lk.Unlock
}

func resourceLockKey(normTool string, params map[string]interface{}) string {
	for _, field := range []string{
		"spreadsheet_id", "document_id", "file_id", "presentation_id",
		"form_id", "calendar_id", "tasklist_id", "script_id", "resource_name",
		"repo", "parent_id", "database_id", "channel",
	} {
		if v, ok := params[field].(string); ok && strings.TrimSpace(v) != "" {
			return normTool + ":" + strings.TrimSpace(v)
		}
	}
	return normTool
}

// ExecuteAction executes any supported tool by name with parameters.
// Read-only workspace tool outputs are automatically wrapped in <untrusted_workspace>...</untrusted_workspace>.
func (m *ToolManager) ExecuteAction(ctx context.Context, userID, toolName string, params map[string]interface{}) (string, error) {
	normTool, normAct := sentinel.NormalizeToolName(toolName, params)
	// Last-resort recovery: if normalization still produced a dotted compound name, retry with suffix.
	if strings.Contains(normTool, ".") {
		parts := strings.SplitN(normTool, ".", 2)
		if retryTool, retryAct := sentinel.NormalizeToolName(parts[1], params); retryTool != parts[1] {
			normTool = retryTool
			if normAct == "" {
				normAct = retryAct
			}
		}
	}
	if params == nil {
		params = make(map[string]interface{})
	}
	if normAct != "" && params["action"] == nil {
		params["action"] = normAct
	}
	if sentinel.IsWorkspaceDeleteDisabled(normTool, normAct) {
		return "", fmt.Errorf("%s", sentinel.DisabledWorkspaceDeleteMessage)
	}

	switch normTool {
	case "send_email", "gmail_send_email":
		unlock := m.lockResource(resourceLockKey(normTool, params))
		defer unlock()
		to, _ := params["to"].(string)
		subject, _ := params["subject"].(string)
		body, _ := params["body"].(string)
		threadID, _ := params["thread_id"].(string)
		inReplyTo, _ := params["in_reply_to"].(string)
		if strings.TrimSpace(threadID) != "" || strings.TrimSpace(inReplyTo) != "" {
			msgID, err := m.SendEmailWithThread(ctx, userID, to, subject, body, threadID, inReplyTo)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Email sent to %s with subject '%s'. Message ID: %s", to, subject, msgID), nil
		}
		msgID, err := m.SendEmail(ctx, userID, to, subject, body)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Email sent to %s with subject '%s'. Message ID: %s", to, subject, msgID), nil

	case "reply_email", "gmail_reply_email":
		unlock := m.lockResource(resourceLockKey(normTool, params))
		defer unlock()
		messageID, _ := params["message_id"].(string)
		if strings.TrimSpace(messageID) == "" {
			messageID, _ = params["id"].(string)
		}
		threadID, _ := params["thread_id"].(string)
		to, _ := params["to"].(string)
		subject, _ := params["subject"].(string)
		body, _ := params["body"].(string)
		msgID, err := m.ReplyEmail(ctx, userID, messageID, threadID, to, subject, body)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Reply sent. Message ID: %s", msgID), nil

	case "modify_email", "gmail_modify_email":
		unlock := m.lockResource(resourceLockKey(normTool, params))
		defer unlock()
		messageID, _ := params["message_id"].(string)
		if strings.TrimSpace(messageID) == "" {
			messageID, _ = params["id"].(string)
		}
		action, _ := params["action"].(string)
		return m.ModifyEmail(ctx, userID, messageID, action)

	case "trash_email", "delete_email", "gmail_trash_email", "gmail_delete_email":
		unlock := m.lockResource(resourceLockKey(normTool, params))
		defer unlock()
		messageID, _ := params["message_id"].(string)
		if strings.TrimSpace(messageID) == "" {
			messageID, _ = params["id"].(string)
		}
		return m.TrashEmail(ctx, userID, messageID)

	case "gmail_action", "workspace_gmail":
		action := strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", params["action"])))
		if params["action"] == nil {
			action = ""
		}
		switch action {
		case "", "read", "search", "list":
			query, _ := params["query"].(string)
			limit, _ := params["limit"].(float64)
			return m.SearchEmails(ctx, userID, query, int(limit))
		case "send":
			unlock := m.lockResource(resourceLockKey(normTool, params))
			defer unlock()
			to, _ := params["to"].(string)
			subject, _ := params["subject"].(string)
			body, _ := params["body"].(string)
			msgID, err := m.SendEmail(ctx, userID, to, subject, body)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Email sent to %s with subject '%s'. Message ID: %s", to, subject, msgID), nil
		case "reply":
			unlock := m.lockResource(resourceLockKey(normTool, params))
			defer unlock()
			messageID, _ := params["message_id"].(string)
			threadID, _ := params["thread_id"].(string)
			to, _ := params["to"].(string)
			subject, _ := params["subject"].(string)
			body, _ := params["body"].(string)
			msgID, err := m.ReplyEmail(ctx, userID, messageID, threadID, to, subject, body)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Reply sent. Message ID: %s", msgID), nil
		case "trash", "delete":
			unlock := m.lockResource(resourceLockKey(normTool, params))
			defer unlock()
			messageID, _ := params["message_id"].(string)
			if strings.TrimSpace(messageID) == "" {
				messageID, _ = params["id"].(string)
			}
			return m.TrashEmail(ctx, userID, messageID)
		default:
			unlock := m.lockResource(resourceLockKey(normTool, params))
			defer unlock()
			messageID, _ := params["message_id"].(string)
			if strings.TrimSpace(messageID) == "" {
				messageID, _ = params["id"].(string)
			}
			return m.ModifyEmail(ctx, userID, messageID, action)
		}

	case "create_calendar_event", "create_event", "calendar_create_event":
		unlock := m.lockResource(resourceLockKey(normTool, params))
		defer unlock()
		title, _ := params["title"].(string)
		startTime, _ := params["start_time"].(string)
		endTime, _ := params["end_time"].(string)
		description, _ := params["description"].(string)
		attendees := parseStringSliceParam(params["attendees"])
		res, err := m.CreateCalendarEventWithDetails(ctx, userID, title, startTime, endTime, description, attendees)
		if err != nil {
			return "", err
		}
		return res, nil

	case "update_calendar_event", "edit_calendar_event", "reschedule_calendar_event", "calendar_update_event":
		unlock := m.lockResource(resourceLockKey(normTool, params))
		defer unlock()
		eventID, _ := params["event_id"].(string)
		matchTitle, _ := params["match_title"].(string)
		newTitle, _ := params["title"].(string)
		if nTitle, ok := params["new_title"].(string); ok && strings.TrimSpace(nTitle) != "" {
			if strings.TrimSpace(matchTitle) == "" {
				matchTitle = newTitle
			}
			newTitle = nTitle
		}
		startTime, _ := params["start_time"].(string)
		endTime, _ := params["end_time"].(string)
		description, _ := params["description"].(string)
		attendees := parseStringSliceParam(params["attendees"])
		return m.UpdateCalendarEvent(ctx, userID, eventID, matchTitle, newTitle, startTime, endTime, description, attendees)

	case "delete_calendar_event", "delete_event", "cancel_calendar_event", "remove_calendar_event", "calendar_delete_event":
		unlock := m.lockResource(resourceLockKey(normTool, params))
		defer unlock()
		eventID, _ := params["event_id"].(string)
		title, _ := params["title"].(string)
		if strings.TrimSpace(title) == "" {
			title, _ = params["match_title"].(string)
		}
		return m.DeleteCalendarEvent(ctx, userID, eventID, title)

	case "post_linkedin_update", "post_update", "linkedin_post_update":
		unlock := m.lockResource(resourceLockKey(normTool, params))
		defer unlock()
		return m.publishLinkedInFromParams(ctx, userID, params)

	case "linkedin_action", "linkedin_read", "get_linkedin_profile":
		act := strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", params["action"])))
		if params["action"] == nil || act == "" {
			if txt, _ := params["text"].(string); strings.TrimSpace(txt) != "" {
				act = "post_update"
			} else if normTool == "get_linkedin_profile" {
				act = "get_profile"
			} else {
				act = "list_posts"
			}
		}
		switch act {
		case "get_profile", "profile", "userinfo", "me":
			res, err := m.GetLinkedInProfile(ctx, userID)
			if err != nil {
				return "", err
			}
			return WrapUntrustedWorkspace(res), nil
		case "list_posts", "recent_posts", "my_posts", "posts", "list", "read", "get", "search", "stats", "analytics", "reactions", "likes", "post_metrics":
			res, err := m.ListMyLinkedInPosts(ctx, userID)
			if err != nil {
				return "", err
			}
			return WrapUntrustedWorkspace(res), nil
		default:
			unlock := m.lockResource(resourceLockKey(normTool, params))
			defer unlock()
			return m.publishLinkedInFromParams(ctx, userID, params)
		}

	case "read_emails", "gmail_read_emails":
		query, _ := params["query"].(string)
		limit, _ := params["limit"].(float64)
		return m.SearchEmails(ctx, userID, query, int(limit))

	case "list_calendar_events", "list_events", "calendar_list_events":
		return m.ListCalendarEvents(ctx, userID)

	case "web_fetch":
		targetURL, _ := params["url"].(string)
		if targetURL == "" {
			return "", fmt.Errorf("url parameter is required")
		}
		return WebFetchMultiPage(ctx, targetURL, 3)

	case "image_search":
		return m.getImageSearchService().Execute(ctx, params)

	case "workspace_reminders", "reminders_manage":
		if rem := m.getRemindersService(); rem != nil {
			return rem.Execute(ctx, userID, params)
		}
		return "", fmt.Errorf("reminders service not initialized")

	case "workspace_memory", "memory_manage":
		if mem := m.getMemoryService(); mem != nil {
			return mem.Execute(ctx, userID, params)
		}
		return "", fmt.Errorf("memory service not initialized")

	case "feature_request", "request_feature":
		if feat := m.getFeatureService(); feat != nil {
			return feat.Execute(ctx, userID, params)
		}
		return "", fmt.Errorf("feature request service not initialized")

	case "jobs_manage", "workspace_jobs", "agent_jobs":
		if jobs := m.getJobsService(); jobs != nil {
			return jobs.Execute(ctx, userID, params)
		}
		return "", fmt.Errorf("jobs service not initialized")

	case "workspace_plans", "plans_action":
		if plans := m.getPlansService(); plans != nil {
			res, err := plans.Execute(ctx, userID, params)
			if err == nil {
				m.recordWorkspaceArtifact(ctx, userID, normTool, params, res)
			}
			return res, err
		}
		return "", fmt.Errorf("plans service not initialized")

	case "workspace_status":
		if st := m.getStatusService(); st != nil {
			return st.Execute(ctx, userID, params)
		}
		return NewWorkspaceStatusService(m.vault).Execute(ctx, userID, params)

	case "memory_search":
		return m.ExecuteMemorySearch(ctx, userID, params)

	case "memory_forget":
		return m.ExecuteMemoryForget(ctx, userID, params)

	case "action_query":
		return m.ExecuteActionQuery(ctx, userID, params)

	case "github_action", "notion_action", "slack_action", "linear_action", "jira_action", "zoho_action":
		provider := strings.TrimSuffix(normTool, "_action")
		action, _ := params["action"].(string)
		if !externalConnectorReadAction(provider, action) {
			unlock := m.lockResource(resourceLockKey(normTool, params))
			defer unlock()
		}
		result, err := m.ExecuteExternalConnector(ctx, userID, provider, params)
		if err != nil {
			return "", err
		}
		if externalConnectorReadAction(provider, action) {
			return WrapUntrustedWorkspace(result), nil
		}
		return result, nil

	case "custom_connector_manage":
		unlock := m.lockResource("custom-connector:" + userID)
		defer unlock()
		return m.ManageCustomConnector(ctx, userID, params)

	case "dynamic_connector_action":
		method, _ := params["method"].(string)
		if strings.TrimSpace(method) != "" && !strings.EqualFold(strings.TrimSpace(method), "GET") {
			unlock := m.lockResource(resourceLockKey(normTool, params))
			defer unlock()
		}
		return m.ExecuteDynamicConnector(ctx, userID, params)

	case "ai_agent_action":
		return m.ExecuteAIAgent(ctx, userID, params)

	case "travel_action":
		action, _ := params["action"].(string)
		if strings.EqualFold(action, "prepare_booking") || strings.EqualFold(action, "create_hold") || strings.EqualFold(action, "save_itinerary") || strings.EqualFold(action, "book") {
			unlock := m.lockResource(resourceLockKey(normTool, params))
			defer unlock()
		}
		m.mu.RLock()
		trv := m.travel
		m.mu.RUnlock()
		if trv == nil {
			trv = NewTravelService(m.store)
		}
		result, err := trv.Execute(ctx, userID, params)
		if err != nil {
			return "", err
		}
		return WrapUntrustedWorkspace(result), nil

	case "research_action":
		m.mu.RLock()
		resSvc := m.research
		m.mu.RUnlock()
		if resSvc == nil {
			resSvc = NewResearchService(m.httpClient)
		}
		return resSvc.Execute(ctx, params)

	case "producthunt_action":
		action, _ := params["action"].(string)
		if !ProductHuntReadAction(action) {
			unlock := m.lockResource(resourceLockKey(normTool, params))
			defer unlock()
		}
		result, err := m.getProductHuntService().Execute(ctx, userID, params)
		if err != nil {
			return "", err
		}
		if ProductHuntReadAction(action) {
			return WrapUntrustedWorkspace(result), nil
		}
		return result, nil
	}

	// Google Workspace Tools Suite
	if strings.HasPrefix(normTool, "workspace_") || strings.HasSuffix(normTool, "_action") {
		token, err := m.GetGoogleAccessToken(ctx, userID)
		if err != nil {
			return "", err
		}

		action, _ := params["action"].(string)
		if sentinel.CategorizeToolAction(toolName, action) != sentinel.ActionReadOnly {
			unlock := m.lockResource(resourceLockKey(normTool, params))
			defer unlock()
		}

		var rawResult string
		var execErr error

		switch normTool {
		case "workspace_drive", "drive_action":
			rawResult, execErr = m.getDriveService().Execute(ctx, token, params)
		case "workspace_docs", "docs_action":
			if strings.EqualFold(action, "delete") || strings.EqualFold(action, "delete_file") {
				rawResult, execErr = m.deleteWorkspaceArtifactViaDrive(ctx, token, params, "document_id")
			} else {
				rawResult, execErr = m.getDocsService().Execute(ctx, token, params)
			}
		case "workspace_sheets", "sheets_action":
			if strings.EqualFold(action, "delete") || strings.EqualFold(action, "delete_file") {
				rawResult, execErr = m.deleteWorkspaceArtifactViaDrive(ctx, token, params, "spreadsheet_id")
			} else {
				rawResult, execErr = m.getSheetsService().Execute(ctx, token, params)
			}
		case "workspace_slides", "slides_action":
			if strings.EqualFold(action, "delete") || strings.EqualFold(action, "delete_file") {
				rawResult, execErr = m.deleteWorkspaceArtifactViaDrive(ctx, token, params, "presentation_id")
			} else {
				rawResult, execErr = m.getSlidesService().Execute(ctx, token, params)
			}
		case "workspace_forms", "forms_action":
			if strings.EqualFold(action, "delete") || strings.EqualFold(action, "delete_file") {
				rawResult, execErr = m.deleteWorkspaceArtifactViaDrive(ctx, token, params, "form_id")
			} else {
				rawResult, execErr = m.getFormsService().Execute(ctx, token, params)
			}
		case "workspace_tasks", "tasks_action":
			rawResult, execErr = m.getTasksService().Execute(ctx, token, params)
		default:
			return "", fmt.Errorf("unknown workspace tool: %s (normalized: %s)", toolName, normTool)
		}

		if execErr != nil {
			return "", execErr
		}

		m.recordWorkspaceArtifact(ctx, userID, normTool, params, rawResult)

		// If this is a read-only action, wrap in untrusted delimiters
		if sentinel.CategorizeToolAction(toolName, action) == sentinel.ActionReadOnly {
			return WrapUntrustedWorkspace(rawResult), nil
		}

		return rawResult, nil
	}

	return "", fmt.Errorf("unsupported tool: %s", toolName)
}

var (
	artifactIDParenRegex = regexp.MustCompile(`(?i)(?:Form\s+ID|ID):\s*([A-Za-z0-9_-]{4,})`)
	artifactURLRegex     = regexp.MustCompile(`https://docs\.google\.com/(?:spreadsheets|document|presentation|forms)/d/([A-Za-z0-9_-]{4,})(?:/[^\s\)]*)?`)
)

func (m *ToolManager) recordWorkspaceArtifact(ctx context.Context, userID, normTool string, params map[string]interface{}, result string) {
	if m == nil || m.store == nil || strings.TrimSpace(result) == "" {
		return
	}
	artType := ""
	artID := ""
	title, _ := params["title"].(string)
	title = strings.TrimSpace(title)
	if title == "" {
		title, _ = params["name"].(string)
		title = strings.TrimSpace(title)
	}

	switch normTool {
	case "workspace_sheets", "sheets_action":
		artType = "sheet"
		artID, _ = params["spreadsheet_id"].(string)
	case "workspace_docs", "docs_action", "workspace_plans", "plans_action":
		artType = "doc"
		artID, _ = params["document_id"].(string)
	case "workspace_slides", "slides_action":
		artType = "slides"
		artID, _ = params["presentation_id"].(string)
	case "workspace_forms", "forms_action":
		artType = "form"
		artID, _ = params["form_id"].(string)
	case "workspace_drive", "drive_action":
		action, _ := params["action"].(string)
		if strings.EqualFold(strings.TrimSpace(action), "create_folder") {
			artType = "folder"
		}
	default:
		return
	}

	if artType == "" {
		return
	}
	var artURL string
	if mURL := artifactURLRegex.FindStringSubmatch(result); len(mURL) >= 2 {
		artURL = mURL[0]
		if strings.TrimSpace(artID) == "" {
			artID = mURL[1]
		}
	}
	if strings.TrimSpace(artID) == "" {
		if mID := artifactIDParenRegex.FindStringSubmatch(result); len(mID) >= 2 {
			artID = mID[1]
		}
	}
	artID = strings.TrimSpace(artID)
	if artID == "" {
		return
	}
	if artURL == "" {
		switch artType {
		case "sheet":
			artURL = fmt.Sprintf("https://docs.google.com/spreadsheets/d/%s/edit", artID)
		case "doc":
			artURL = fmt.Sprintf("https://docs.google.com/document/d/%s/edit", artID)
		case "slides":
			artURL = fmt.Sprintf("https://docs.google.com/presentation/d/%s/edit", artID)
		case "form":
			artURL = fmt.Sprintf("https://docs.google.com/forms/d/%s/edit", artID)
		case "folder":
			artURL = fmt.Sprintf("https://drive.google.com/drive/folders/%s", artID)
		}
	}
	_ = m.store.UpsertWorkspaceArtifact(ctx, &store.WorkspaceArtifact{
		UserID:       userID,
		ArtifactType: artType,
		ArtifactID:   artID,
		Title:        title,
		URL:          artURL,
	})
}

// ReadEmails performs a safe read of recent inbox messages via Gmail API, wrapping output in untrusted delimiters.
func (m *ToolManager) ReadEmails(ctx context.Context, userID string) (string, error) {
	return m.SearchEmails(ctx, userID, "", 5)
}

// SearchEmails returns recent Gmail messages matching a Gmail search expression.
// Message detail requests run concurrently with a small fixed bound and results stay ordered.
func (m *ToolManager) SearchEmails(ctx context.Context, userID, query string, limit int) (string, error) {
	token, err := m.GetGoogleAccessToken(ctx, userID)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", fmt.Errorf("google account not connected or token expired")
	}

	gmailURL := m.getGmailBaseURL()
	httpClient := m.getHTTPClient()
	if limit <= 0 {
		limit = 5
	}
	if limit > 10 {
		limit = 10
	}
	listURL := fmt.Sprintf("%s/gmail/v1/users/me/messages?maxResults=%d", gmailURL, limit)
	if strings.TrimSpace(query) != "" {
		listURL += "&q=" + url.QueryEscape(strings.TrimSpace(query))
	}
	respBytes, err := DoGoogleRequest(ctx, httpClient, http.MethodGet, listURL, token, nil)
	if err != nil {
		return "", err
	}

	var listResp struct {
		Messages []struct {
			ID       string `json:"id"`
			ThreadID string `json:"threadId"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(respBytes, &listResp); err != nil {
		return "", fmt.Errorf("failed to parse email list: %w", err)
	}

	if len(listResp.Messages) == 0 {
		return WrapUntrustedEmail("No recent emails found in inbox."), nil
	}

	type emailSummary struct{ from, subject, date, snippet, id, threadID string }
	results := make([]emailSummary, len(listResp.Messages))
	sem := make(chan struct{}, 5)
	var wg sync.WaitGroup
	for i, msg := range listResp.Messages {
		wg.Add(1)
		go func(i int, id, threadID string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			msgURL := fmt.Sprintf("%s/gmail/v1/users/me/messages/%s?format=metadata&metadataHeaders=From&metadataHeaders=Subject&metadataHeaders=Date", gmailURL, url.PathEscape(id))
			msgBytes, reqErr := DoGoogleRequest(ctx, httpClient, http.MethodGet, msgURL, token, nil)
			if reqErr != nil {
				return
			}
			var detail struct {
				ThreadID string `json:"threadId"`
				Snippet  string `json:"snippet"`
				Payload  struct {
					Headers []struct {
						Name  string `json:"name"`
						Value string `json:"value"`
					} `json:"headers"`
				} `json:"payload"`
			}
			if json.Unmarshal(msgBytes, &detail) != nil {
				return
			}
			tid := threadID
			if strings.TrimSpace(detail.ThreadID) != "" {
				tid = detail.ThreadID
			}
			item := emailSummary{id: id, threadID: tid, from: "Unknown", subject: "No Subject", snippet: detail.Snippet}
			for _, h := range detail.Payload.Headers {
				switch strings.ToLower(h.Name) {
				case "from":
					item.from = h.Value
				case "subject":
					item.subject = h.Value
				case "date":
					item.date = h.Value
				}
			}
			results[i] = item
		}(i, msg.ID, msg.ThreadID)
	}
	wg.Wait()

	var sb strings.Builder
	if strings.TrimSpace(query) == "" {
		sb.WriteString("Recent Emails:\n")
	} else {
		sb.WriteString(fmt.Sprintf("Email search for %q:\n", query))
	}
	count := 0
	for _, item := range results {
		if item.id == "" {
			continue
		}
		count++
		entry := fmt.Sprintf("%d. From: %s | Subject: %s", count, item.from, item.subject)
		if item.date != "" {
			entry += " | " + item.date
		}
		entry += fmt.Sprintf(" (ID: %s", item.id)
		if item.threadID != "" {
			entry += fmt.Sprintf(" | Thread: %s", item.threadID)
		}
		entry += ")"
		if item.snippet != "" {
			entry += "\n   Summary: " + item.snippet
		}
		entry += fmt.Sprintf("\n   Open: https://mail.google.com/mail/u/0/#all/%s", url.PathEscape(item.id))
		sb.WriteString(entry + "\n")
	}
	if count == 0 {
		if len(listResp.Messages) > 0 {
			return "", fmt.Errorf("could not load details for any of the %d matching emails", len(listResp.Messages))
		}
		sb.WriteString("No matching emails found.\n")
	}

	return WrapUntrustedEmail(strings.TrimSpace(sb.String())), nil
}

func sanitizeEmailHeader(v string) string {
	return strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "", "\x00", "").Replace(v))
}

func parseStringSliceParam(v interface{}) []string {
	if v == nil {
		return nil
	}
	switch typed := v.(type) {
	case []string:
		var out []string
		for _, s := range typed {
			if tr := strings.TrimSpace(s); tr != "" {
				out = append(out, tr)
			}
		}
		return out
	case []interface{}:
		var out []string
		for _, item := range typed {
			if s, ok := item.(string); ok {
				if tr := strings.TrimSpace(s); tr != "" {
					out = append(out, tr)
				}
			}
		}
		return out
	case string:
		var out []string
		for _, part := range strings.Split(typed, ",") {
			if tr := strings.TrimSpace(part); tr != "" {
				out = append(out, tr)
			}
		}
		return out
	}
	return nil
}

// SendEmail executes the email sending action through real Gmail API and returns the Gmail message ID.
func (m *ToolManager) SendEmail(ctx context.Context, userID, to, subject, body string) (string, error) {
	return m.SendEmailWithThread(ctx, userID, to, subject, body, "", "")
}

// SendEmailWithThread sends an email via Gmail API with optional threadId and In-Reply-To/References headers.
func (m *ToolManager) SendEmailWithThread(ctx context.Context, userID, to, subject, body, threadID, inReplyTo string) (string, error) {
	cleanTo := sanitizeEmailHeader(to)
	if cleanTo == "" {
		return "", fmt.Errorf("gmail send failed: recipient 'to' address is required")
	}
	cleanSubject := sanitizeEmailHeader(subject)
	cleanThread := sanitizeEmailHeader(threadID)
	cleanReplyTo := sanitizeEmailHeader(inReplyTo)

	token, err := m.GetGoogleAccessToken(ctx, userID)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", fmt.Errorf("google account not connected or token expired")
	}

	encodedSubject := mime.BEncoding.Encode("utf-8", cleanSubject)
	var headerBuf strings.Builder
	headerBuf.WriteString(fmt.Sprintf("To: %s\r\n", cleanTo))
	headerBuf.WriteString(fmt.Sprintf("Subject: %s\r\n", encodedSubject))
	if cleanReplyTo != "" {
		headerBuf.WriteString(fmt.Sprintf("In-Reply-To: %s\r\n", cleanReplyTo))
		headerBuf.WriteString(fmt.Sprintf("References: %s\r\n", cleanReplyTo))
	}
	headerBuf.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n")
	headerBuf.WriteString(body)
	encoded := base64.RawURLEncoding.EncodeToString([]byte(headerBuf.String()))

	payload := map[string]interface{}{"raw": encoded}
	if cleanThread != "" {
		payload["threadId"] = cleanThread
	}
	jsonBytes, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("gmail send marshal failed: %w", err)
	}

	gmailURL := m.getGmailBaseURL()
	httpClient := m.getHTTPClient()
	sendURL := fmt.Sprintf("%s/gmail/v1/users/me/messages/send", gmailURL)
	respBytes, err := DoGoogleRequest(ctx, httpClient, http.MethodPost, sendURL, token, jsonBytes)
	if err != nil {
		return "", fmt.Errorf("gmail send failed: %w", err)
	}

	var sendResp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(respBytes, &sendResp); err != nil {
		return "", fmt.Errorf("gmail send parse failed: %w", err)
	}
	if strings.TrimSpace(sendResp.ID) == "" {
		return "", fmt.Errorf("gmail send failed: API returned empty message ID")
	}

	m.mu.Lock()
	logEntry := fmt.Sprintf("[%s] To: %s | Subject: %s | ID: %s", time.Now().Format(time.RFC3339), cleanTo, cleanSubject, sendResp.ID)
	m.sentEmails = append(m.sentEmails, logEntry)
	m.mu.Unlock()

	return sendResp.ID, nil
}

// ReplyEmail replies to an existing Gmail message/thread, auto-resolving recipient, Re: subject, and Message-ID headers when omitted.
func (m *ToolManager) ReplyEmail(ctx context.Context, userID, messageID, threadID, to, subject, body string) (string, error) {
	if strings.TrimSpace(body) == "" {
		return "", fmt.Errorf("gmail reply failed: 'body' is required")
	}
	token, err := m.GetGoogleAccessToken(ctx, userID)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", fmt.Errorf("google account not connected or token expired")
	}

	var inReplyTo string
	cleanMsgID := strings.TrimSpace(messageID)
	if cleanMsgID != "" && (strings.TrimSpace(to) == "" || strings.TrimSpace(subject) == "" || strings.TrimSpace(threadID) == "") {
		gmailURL := m.getGmailBaseURL()
		httpClient := m.getHTTPClient()
		msgURL := fmt.Sprintf("%s/gmail/v1/users/me/messages/%s?format=metadata&metadataHeaders=From&metadataHeaders=Reply-To&metadataHeaders=Subject&metadataHeaders=Message-ID", gmailURL, url.PathEscape(cleanMsgID))
		if msgBytes, reqErr := DoGoogleRequest(ctx, httpClient, http.MethodGet, msgURL, token, nil); reqErr == nil {
			var detail struct {
				ThreadID string `json:"threadId"`
				Payload  struct {
					Headers []struct {
						Name  string `json:"name"`
						Value string `json:"value"`
					} `json:"headers"`
				} `json:"payload"`
			}
			if json.Unmarshal(msgBytes, &detail) == nil {
				if strings.TrimSpace(threadID) == "" {
					threadID = detail.ThreadID
				}
				var fromHdr, replyToHdr, subjHdr string
				for _, h := range detail.Payload.Headers {
					switch strings.ToLower(h.Name) {
					case "from":
						fromHdr = h.Value
					case "reply-to":
						replyToHdr = h.Value
					case "subject":
						subjHdr = h.Value
					case "message-id":
						inReplyTo = h.Value
					}
				}
				if strings.TrimSpace(to) == "" {
					if strings.TrimSpace(replyToHdr) != "" {
						to = replyToHdr
					} else {
						to = fromHdr
					}
				}
				if strings.TrimSpace(subject) == "" && strings.TrimSpace(subjHdr) != "" {
					if strings.HasPrefix(strings.ToLower(strings.TrimSpace(subjHdr)), "re:") {
						subject = subjHdr
					} else {
						subject = "Re: " + subjHdr
					}
				}
			}
		}
	}
	if strings.TrimSpace(subject) == "" {
		subject = "Re:"
	}
	return m.SendEmailWithThread(ctx, userID, to, subject, body, threadID, inReplyTo)
}

// ModifyEmail updates Gmail message labels (mark_read, mark_unread, archive, unarchive, star, unstar, untrash).
func (m *ToolManager) ModifyEmail(ctx context.Context, userID, messageID, action string) (string, error) {
	cleanID := strings.TrimSpace(messageID)
	if cleanID == "" {
		return "", fmt.Errorf("gmail modify failed: message_id is required")
	}
	token, err := m.GetGoogleAccessToken(ctx, userID)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", fmt.Errorf("google account not connected or token expired")
	}

	gmailURL := m.getGmailBaseURL()
	httpClient := m.getHTTPClient()
	normAct := strings.ToLower(strings.TrimSpace(action))

	if normAct == "untrash" {
		untrashURL := fmt.Sprintf("%s/gmail/v1/users/me/messages/%s/untrash", gmailURL, url.PathEscape(cleanID))
		if _, err := DoGoogleRequest(ctx, httpClient, http.MethodPost, untrashURL, token, []byte("{}")); err != nil {
			return "", fmt.Errorf("gmail untrash failed: %w", err)
		}
		return fmt.Sprintf("Restored message %s from Gmail Trash.", cleanID), nil
	}

	var addLabels, removeLabels []string
	switch normAct {
	case "mark_read", "read":
		removeLabels = []string{"UNREAD"}
	case "mark_unread", "unread":
		addLabels = []string{"UNREAD"}
	case "archive":
		removeLabels = []string{"INBOX"}
	case "unarchive":
		addLabels = []string{"INBOX"}
	case "star":
		addLabels = []string{"STARRED"}
	case "unstar":
		removeLabels = []string{"STARRED"}
	default:
		return "", fmt.Errorf("unsupported gmail modify action %q (use: mark_read, mark_unread, archive, unarchive, star, unstar, untrash)", action)
	}

	bodyBytes, err := json.Marshal(map[string]interface{}{
		"addLabelIds":    addLabels,
		"removeLabelIds": removeLabels,
	})
	if err != nil {
		return "", fmt.Errorf("gmail modify marshal failed: %w", err)
	}
	modURL := fmt.Sprintf("%s/gmail/v1/users/me/messages/%s/modify", gmailURL, url.PathEscape(cleanID))
	if _, err := DoGoogleRequest(ctx, httpClient, http.MethodPost, modURL, token, bodyBytes); err != nil {
		return "", fmt.Errorf("gmail modify failed: %w", err)
	}
	return fmt.Sprintf("Updated Gmail message %s (%s).", cleanID, normAct), nil
}

// TrashEmail moves a Gmail message to Trash using the gmail.modify scope.
func (m *ToolManager) TrashEmail(ctx context.Context, userID, messageID string) (string, error) {
	cleanID := strings.TrimSpace(messageID)
	if cleanID == "" {
		return "", fmt.Errorf("gmail trash failed: message_id is required")
	}
	token, err := m.GetGoogleAccessToken(ctx, userID)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", fmt.Errorf("google account not connected or token expired")
	}

	gmailURL := m.getGmailBaseURL()
	httpClient := m.getHTTPClient()
	trashURL := fmt.Sprintf("%s/gmail/v1/users/me/messages/%s/trash", gmailURL, url.PathEscape(cleanID))
	if _, err := DoGoogleRequest(ctx, httpClient, http.MethodPost, trashURL, token, []byte("{}")); err != nil {
		return "", fmt.Errorf("gmail trash failed: %w", err)
	}
	return fmt.Sprintf("Moved email %s to Gmail Trash.", cleanID), nil
}

// deleteWorkspaceArtifactViaDrive forwards deletion of a Google Doc, Sheet, Slides deck, or Form to Drive's DeleteFile endpoint.
func (m *ToolManager) deleteWorkspaceArtifactViaDrive(ctx context.Context, token string, params map[string]interface{}, primaryIDKey string) (string, error) {
	targetID, _ := params[primaryIDKey].(string)
	if strings.TrimSpace(targetID) == "" {
		if fid, ok := params["file_id"].(string); ok {
			targetID = fid
		} else if id, ok := params["id"].(string); ok {
			targetID = id
		}
	}
	if strings.TrimSpace(targetID) == "" {
		return "", fmt.Errorf("%s (or file_id) is required for delete", primaryIDKey)
	}
	return m.getDriveService().DeleteFile(ctx, token, strings.TrimSpace(targetID))
}

// ListCalendarEvents performs a safe read of calendar events through Google Calendar API.
func (m *ToolManager) ListCalendarEvents(ctx context.Context, userID string) (string, error) {
	token, err := m.GetGoogleAccessToken(ctx, userID)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", fmt.Errorf("google account not connected or token expired")
	}

	calURL := m.getCalendarBaseURL()
	httpClient := m.getHTTPClient()
	nowIST := time.Now().In(sentinel.LocIST)
	startOfTodayIST := time.Date(nowIST.Year(), nowIST.Month(), nowIST.Day(), 0, 0, 0, 0, sentinel.LocIST)
	timeMin := startOfTodayIST.Format(time.RFC3339)
	timeMax := startOfTodayIST.AddDate(0, 0, 7).Format(time.RFC3339)
	reqURL := fmt.Sprintf("%s/calendars/primary/events?maxResults=10&orderBy=startTime&singleEvents=true&timeMin=%s&timeMax=%s", calURL, url.QueryEscape(timeMin), url.QueryEscape(timeMax))

	respBytes, err := DoGoogleRequest(ctx, httpClient, http.MethodGet, reqURL, token, nil)
	if err != nil {
		return "", err
	}

	var calResp struct {
		Items []struct {
			ID       string `json:"id"`
			Summary  string `json:"summary"`
			HTMLLink string `json:"htmlLink"`
			Start    struct {
				DateTime string `json:"dateTime"`
				Date     string `json:"date"`
			} `json:"start"`
		} `json:"items"`
	}
	if err := json.Unmarshal(respBytes, &calResp); err != nil {
		return "", fmt.Errorf("failed to parse calendar events: %w", err)
	}

	if len(calResp.Items) == 0 {
		return WrapUntrustedCalendar("No upcoming calendar events scheduled in the next 7 days."), nil
	}

	var sb strings.Builder
	sb.WriteString("Your Schedule (Next 7 Days):\n")
	for _, item := range calResp.Items {
		timeStr := item.Start.DateTime
		if timeStr == "" {
			timeStr = item.Start.Date
		} else if t, err := time.Parse(time.RFC3339, timeStr); err == nil {
			timeStr = t.In(sentinel.LocIST).Format("Jan 02, 03:04 PM")
		}
		if strings.TrimSpace(item.ID) != "" {
			sb.WriteString(fmt.Sprintf("- %s: %s (ID: %s)\n", timeStr, item.Summary, item.ID))
		} else {
			sb.WriteString(fmt.Sprintf("- %s: %s\n", timeStr, item.Summary))
		}
		if strings.TrimSpace(item.HTMLLink) != "" {
			sb.WriteString(fmt.Sprintf("  Open: %s\n", item.HTMLLink))
		}
	}

	return WrapUntrustedCalendar(strings.TrimSpace(sb.String())), nil
}

// CreateCalendarEvent creates an event via Google Calendar API (30m default duration).
func (m *ToolManager) CreateCalendarEvent(ctx context.Context, userID, title, startTime string) (string, error) {
	return m.CreateCalendarEventWithDetails(ctx, userID, title, startTime, "", "", nil)
}

// CreateCalendarEventWithDetails creates an event via Google Calendar API with optional
// end_time, description, and attendees, returning the htmlLink in a single RTT.
func (m *ToolManager) CreateCalendarEventWithDetails(ctx context.Context, userID, title, startTime, endTime, description string, attendees []string) (string, error) {
	token, err := m.GetGoogleAccessToken(ctx, userID)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", fmt.Errorf("google account not connected or token expired")
	}

	startT, err := parseDateTime(startTime)
	if err != nil {
		return "", fmt.Errorf("could not understand start_time %q: ask the user to clarify, e.g. '2026-11-30 09:00' or 'in 1 hour'", startTime)
	}

	endT := startT.Add(30 * time.Minute)
	if strings.TrimSpace(endTime) != "" {
		parsedEnd, err := parseDateTime(endTime)
		if err != nil {
			return "", fmt.Errorf("could not understand end_time %q: %w", endTime, err)
		}
		if !parsedEnd.After(startT) {
			return "", fmt.Errorf("calendar create failed: end_time (%s) must be after start_time (%s)", parsedEnd.Format(time.RFC3339), startT.Format(time.RFC3339))
		}
		endT = parsedEnd
	}

	event := map[string]interface{}{
		"summary": title,
		"start": map[string]string{
			"dateTime": startT.In(sentinel.LocIST).Format(time.RFC3339),
			"timeZone": "Asia/Kolkata",
		},
		"end": map[string]string{
			"dateTime": endT.In(sentinel.LocIST).Format(time.RFC3339),
			"timeZone": "Asia/Kolkata",
		},
	}
	if desc := strings.TrimSpace(description); desc != "" {
		event["description"] = desc
	}
	if len(attendees) > 0 {
		var attendeeList []map[string]string
		for _, email := range attendees {
			if trimmed := strings.TrimSpace(email); trimmed != "" {
				attendeeList = append(attendeeList, map[string]string{"email": trimmed})
			}
		}
		if len(attendeeList) > 0 {
			event["attendees"] = attendeeList
		}
	}

	jsonBytes, err := json.Marshal(event)
	if err != nil {
		return "", fmt.Errorf("calendar create marshal failed: %w", err)
	}

	calURL := m.getCalendarBaseURL()
	httpClient := m.getHTTPClient()
	reqURL := fmt.Sprintf("%s/calendars/primary/events", calURL)
	respBytes, err := DoGoogleRequest(ctx, httpClient, http.MethodPost, reqURL, token, jsonBytes)
	if err != nil {
		return "", fmt.Errorf("calendar create failed: %w", err)
	}

	var created struct {
		ID       string `json:"id"`
		HTMLLink string `json:"htmlLink"`
	}
	if err := json.Unmarshal(respBytes, &created); err != nil {
		return "", fmt.Errorf("calendar create parse failed: %w", err)
	}
	if strings.TrimSpace(created.ID) == "" {
		return "", fmt.Errorf("calendar create failed: API returned empty event ID")
	}

	htmlLink := strings.TrimSpace(created.HTMLLink)
	if htmlLink == "" {
		htmlLink = fmt.Sprintf("https://calendar.google.com/calendar/event?eid=%s", created.ID)
	}

	m.mu.Lock()
	logEntry := fmt.Sprintf("[%s] Event: %s at %s (ID: %s)", time.Now().Format(time.RFC3339), title, startT.In(sentinel.LocIST).Format(time.RFC3339), created.ID)
	m.createdEvents = append(m.createdEvents, logEntry)
	m.mu.Unlock()

	return fmt.Sprintf("Calendar event '%s' created for %s.\nID: %s\nLink: %s",
		title, startT.In(sentinel.LocIST).Format("03:04 PM IST, Jan 02"), created.ID, htmlLink), nil
}

type calendarEventItem struct {
	ID      string `json:"id"`
	Summary string `json:"summary"`
	Start   struct {
		DateTime string `json:"dateTime"`
		Date     string `json:"date"`
	} `json:"start"`
	End struct {
		DateTime string `json:"dateTime"`
		Date     string `json:"date"`
	} `json:"end"`
	HTMLLink string `json:"htmlLink"`
}

func (m *ToolManager) resolveCalendarEventByTitle(ctx context.Context, token, title string) (*calendarEventItem, error) {
	calURL := m.getCalendarBaseURL()
	httpClient := m.getHTTPClient()
	nowIST := time.Now().In(sentinel.LocIST)
	timeMin := nowIST.AddDate(0, 0, -7).Format(time.RFC3339)
	timeMax := nowIST.AddDate(0, 0, 30).Format(time.RFC3339)

	reqURL := fmt.Sprintf("%s/calendars/primary/events?maxResults=25&orderBy=startTime&singleEvents=true&timeMin=%s&timeMax=%s",
		calURL, url.QueryEscape(timeMin), url.QueryEscape(timeMax))
	if q := strings.TrimSpace(title); q != "" {
		reqURL += "&q=" + url.QueryEscape(q)
	}

	respBytes, err := DoGoogleRequest(ctx, httpClient, http.MethodGet, reqURL, token, nil)
	if err != nil {
		return nil, err
	}
	var listResp struct {
		Items []calendarEventItem `json:"items"`
	}
	if err := json.Unmarshal(respBytes, &listResp); err != nil {
		return nil, fmt.Errorf("failed parsing calendar search: %w", err)
	}
	if len(listResp.Items) == 0 {
		return nil, fmt.Errorf("no matching calendar event found for %q", title)
	}

	target := strings.ToLower(strings.TrimSpace(title))
	if target != "" {
		var exactMatches []calendarEventItem
		var partialMatches []calendarEventItem
		for _, it := range listResp.Items {
			lowSum := strings.ToLower(strings.TrimSpace(it.Summary))
			if lowSum == target {
				exactMatches = append(exactMatches, it)
			} else if strings.Contains(lowSum, target) || strings.Contains(target, lowSum) {
				partialMatches = append(partialMatches, it)
			}
		}
		if len(exactMatches) == 1 {
			return &exactMatches[0], nil
		}
		if len(exactMatches) == 0 && len(partialMatches) == 1 {
			return &partialMatches[0], nil
		}
	}
	if len(listResp.Items) == 1 {
		return &listResp.Items[0], nil
	}

	var choices []string
	for i, it := range listResp.Items {
		if i >= 5 {
			break
		}
		tStr := it.Start.DateTime
		if tStr == "" {
			tStr = it.Start.Date
		}
		choices = append(choices, fmt.Sprintf("%s (%s, ID: %s)", it.Summary, tStr, it.ID))
	}
	return nil, fmt.Errorf("multiple calendar events match %q — please specify event_id from: %s", title, strings.Join(choices, "; "))
}

// UpdateCalendarEvent patches an existing Google Calendar event by event_id or matching title.
func (m *ToolManager) UpdateCalendarEvent(ctx context.Context, userID, eventID, matchTitle, newTitle, startTime, endTime, description string, attendees []string) (string, error) {
	token, err := m.GetGoogleAccessToken(ctx, userID)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", fmt.Errorf("google account not connected or token expired")
	}

	eventID = strings.TrimSpace(eventID)
	var existing *calendarEventItem
	if eventID == "" {
		lookup := strings.TrimSpace(matchTitle)
		if lookup == "" {
			lookup = strings.TrimSpace(newTitle)
		}
		if lookup == "" {
			return "", fmt.Errorf("event_id or title is required to update a calendar event")
		}
		resolved, rErr := m.resolveCalendarEventByTitle(ctx, token, lookup)
		if rErr != nil {
			return "", rErr
		}
		existing = resolved
		eventID = resolved.ID
	}

	calURL := m.getCalendarBaseURL()
	httpClient := m.getHTTPClient()

	patch := make(map[string]interface{})
	if strings.TrimSpace(newTitle) != "" && strings.TrimSpace(newTitle) != strings.TrimSpace(matchTitle) {
		patch["summary"] = strings.TrimSpace(newTitle)
	} else if existing == nil && strings.TrimSpace(newTitle) != "" && strings.TrimSpace(startTime) == "" && strings.TrimSpace(description) == "" {
		patch["summary"] = strings.TrimSpace(newTitle)
	}

	if strings.TrimSpace(startTime) != "" {
		startT, err := parseDateTime(startTime)
		if err != nil {
			return "", fmt.Errorf("could not understand start_time %q: %w", startTime, err)
		}
		dur := 30 * time.Minute
		if existing != nil && existing.Start.DateTime != "" && existing.End.DateTime != "" {
			if prevS, e1 := time.Parse(time.RFC3339, existing.Start.DateTime); e1 == nil {
				if prevE, e2 := time.Parse(time.RFC3339, existing.End.DateTime); e2 == nil && prevE.After(prevS) {
					dur = prevE.Sub(prevS)
				}
			}
		}
		endT := startT.Add(dur)
		if strings.TrimSpace(endTime) != "" {
			parsedEnd, err := parseDateTime(endTime)
			if err != nil {
				return "", fmt.Errorf("could not understand end_time %q: %w", endTime, err)
			}
			if !parsedEnd.After(startT) {
				return "", fmt.Errorf("calendar update failed: end_time (%s) must be after start_time (%s)", parsedEnd.Format(time.RFC3339), startT.Format(time.RFC3339))
			}
			endT = parsedEnd
		}
		patch["start"] = map[string]string{
			"dateTime": startT.In(sentinel.LocIST).Format(time.RFC3339),
			"timeZone": "Asia/Kolkata",
		}
		patch["end"] = map[string]string{
			"dateTime": endT.In(sentinel.LocIST).Format(time.RFC3339),
			"timeZone": "Asia/Kolkata",
		}
	} else if strings.TrimSpace(endTime) != "" {
		endT, err := parseDateTime(endTime)
		if err != nil {
			return "", fmt.Errorf("could not understand end_time %q: %w", endTime, err)
		}
		patch["end"] = map[string]string{
			"dateTime": endT.In(sentinel.LocIST).Format(time.RFC3339),
			"timeZone": "Asia/Kolkata",
		}
	}
	if desc := strings.TrimSpace(description); desc != "" {
		patch["description"] = desc
	}
	if len(attendees) > 0 {
		var attendeeList []map[string]string
		for _, email := range attendees {
			if trimmed := strings.TrimSpace(email); trimmed != "" {
				attendeeList = append(attendeeList, map[string]string{"email": trimmed})
			}
		}
		if len(attendeeList) > 0 {
			patch["attendees"] = attendeeList
		}
	}
	if len(patch) == 0 {
		return "", fmt.Errorf("no calendar changes specified (provide new title, start_time, end_time, or description)")
	}

	body, err := json.Marshal(patch)
	if err != nil {
		return "", fmt.Errorf("calendar update marshal failed: %w", err)
	}
	reqURL := fmt.Sprintf("%s/calendars/primary/events/%s", calURL, url.PathEscape(eventID))
	respBytes, err := DoGoogleRequest(ctx, httpClient, http.MethodPatch, reqURL, token, body)
	if err != nil {
		return "", fmt.Errorf("calendar update failed: %w", err)
	}

	var updated calendarEventItem
	_ = json.Unmarshal(respBytes, &updated)
	summary := updated.Summary
	if summary == "" && existing != nil {
		summary = existing.Summary
	}
	if summary == "" {
		summary = eventID
	}
	link := strings.TrimSpace(updated.HTMLLink)
	if link == "" {
		link = fmt.Sprintf("https://calendar.google.com/calendar/event?eid=%s", eventID)
	}
	return fmt.Sprintf("Updated calendar event '%s' (ID: %s).\nLink: %s", summary, eventID, link), nil
}

// DeleteCalendarEvent removes a Google Calendar event by event_id or matching title.
func (m *ToolManager) DeleteCalendarEvent(ctx context.Context, userID, eventID, title string) (string, error) {
	token, err := m.GetGoogleAccessToken(ctx, userID)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", fmt.Errorf("google account not connected or token expired")
	}

	eventID = strings.TrimSpace(eventID)
	eventTitle := strings.TrimSpace(title)
	if eventID == "" {
		if eventTitle == "" {
			return "", fmt.Errorf("event_id or title is required to delete a calendar event")
		}
		resolved, rErr := m.resolveCalendarEventByTitle(ctx, token, eventTitle)
		if rErr != nil {
			return "", rErr
		}
		eventID = resolved.ID
		if resolved.Summary != "" {
			eventTitle = resolved.Summary
		}
	}

	calURL := m.getCalendarBaseURL()
	httpClient := m.getHTTPClient()
	reqURL := fmt.Sprintf("%s/calendars/primary/events/%s", calURL, url.PathEscape(eventID))
	if _, err := DoGoogleRequest(ctx, httpClient, http.MethodDelete, reqURL, token, nil); err != nil {
		return "", fmt.Errorf("calendar delete failed: %w", err)
	}
	if eventTitle != "" {
		return fmt.Sprintf("Deleted calendar event %q (ID: %s).", eventTitle, eventID), nil
	}
	return fmt.Sprintf("Deleted calendar event (ID: %s).", eventID), nil
}

func (m *ToolManager) publishLinkedInFromParams(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	text, _ := params["text"].(string)
	var imageBytes []byte
	imageMime, _ := params["image_mime"].(string)
	if b64, ok := params["image_b64"].(string); ok && b64 != "" {
		dec, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			dec, err = base64.RawStdEncoding.DecodeString(b64)
		}
		if err != nil {
			return "", fmt.Errorf("linkedin image decode failed: %w", err)
		}
		imageBytes = dec
	} else if imgURL, ok := params["image_url"].(string); ok && strings.TrimSpace(imgURL) != "" {
		rawURL := strings.TrimSpace(imgURL)
		var dlBytes []byte
		var dlMime string
		var dlErr error
		if m.getLinkedInBaseURL() != "https://api.linkedin.com" {
			// Unit test mock server mode: allow loopback via configured test HTTP client.
			dlBytes, dlMime, dlErr = downloadImageWithClient(ctx, m.getHTTPClient(), rawURL, true)
		} else {
			dlBytes, dlMime, dlErr = DownloadImageSSRFSafe(ctx, rawURL)
		}
		if dlErr != nil {
			return "", fmt.Errorf("linkedin image download failed: %w", dlErr)
		}
		imageBytes = dlBytes
		if imageMime == "" {
			imageMime = dlMime
		}
	}
	if len(imageBytes) > 0 && imageMime == "" {
		imageMime = "image/jpeg"
	}
	postURL, err := m.PublishLinkedInPostWithMedia(ctx, userID, text, imageBytes, imageMime)
	if err != nil {
		return "", err
	}
	return "LinkedIn update published: " + postURL, nil
}

// PublishLinkedInPost publishes an update after Sentinel confirmation (text-only backward compatibility).
func (m *ToolManager) PublishLinkedInPost(ctx context.Context, userID, text string) (string, error) {
	return m.PublishLinkedInPostWithMedia(ctx, userID, text, nil, "")
}

func extractLinkedInPostURN(resp *http.Response, bodyBytes []byte) string {
	if resp != nil {
		if urn := strings.TrimSpace(resp.Header.Get("X-RestLi-Id")); urn != "" {
			return urn
		}
	}
	if len(bodyBytes) > 0 {
		var bodyObj struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(bodyBytes, &bodyObj); err == nil && strings.TrimSpace(bodyObj.ID) != "" {
			return strings.TrimSpace(bodyObj.ID)
		}
	}
	return ""
}

func formatLinkedInError(prefix string, statusCode int, body []byte) error {
	var restliErr struct {
		Status           int    `json:"status"`
		ServiceErrorCode int    `json:"serviceErrorCode"`
		Message          string `json:"message"`
	}
	if json.Unmarshal(body, &restliErr) == nil && (restliErr.Message != "" || restliErr.ServiceErrorCode != 0) {
		if restliErr.ServiceErrorCode != 0 {
			return fmt.Errorf("%s: HTTP %d (serviceErrorCode=%d): %s", prefix, statusCode, restliErr.ServiceErrorCode, restliErr.Message)
		}
		return fmt.Errorf("%s: HTTP %d: %s", prefix, statusCode, restliErr.Message)
	}
	detail := strings.TrimSpace(string(body))
	if len(detail) > 1024 {
		detail = detail[:1024] + "...(truncated)"
	}
	return fmt.Errorf("%s: HTTP %d: %s", prefix, statusCode, detail)
}

// PublishLinkedInPostWithMedia publishes an update to LinkedIn with optional image attachment
// and returns the verified LinkedIn post URL.
func (m *ToolManager) PublishLinkedInPostWithMedia(ctx context.Context, userID, text string, imageBytes []byte, imageMime string) (string, error) {
	if strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("linkedin post failed: post text is required")
	}
	if m.vault == nil {
		return "", fmt.Errorf("linkedin post failed: token vault not configured")
	}

	tok, err := m.vault.RetrieveOAuthToken(ctx, userID, "linkedin")
	if err != nil {
		return "", fmt.Errorf("linkedin post failed: %w", err)
	}
	if tok == nil || tok.AccessToken == "" {
		return "", fmt.Errorf("linkedin account not connected or access token missing")
	}

	client := m.getHTTPClient()
	liBase := m.getLinkedInBaseURL()

	// 1. Fetch user profile to extract member sub ID
	userinfoReq, err := http.NewRequestWithContext(ctx, http.MethodGet, liBase+"/v2/userinfo", nil)
	if err != nil {
		return "", fmt.Errorf("linkedin profile request failed: %w", err)
	}
	userinfoReq.Header.Set("Authorization", "Bearer "+tok.AccessToken)

	userinfoResp, err := client.Do(userinfoReq)
	if err != nil {
		return "", fmt.Errorf("linkedin profile fetch failed: %w", err)
	}
	userinfoBytes, readErr := readBoundedBody(userinfoResp.Body, MaxGoogleResponseBytes)
	_ = userinfoResp.Body.Close()
	if readErr != nil {
		return "", fmt.Errorf("linkedin profile read failed: %w", readErr)
	}
	if userinfoResp.StatusCode != http.StatusOK {
		return "", formatLinkedInError("linkedin profile failed", userinfoResp.StatusCode, userinfoBytes)
	}

	var profile struct {
		Sub string `json:"sub"`
	}
	if err := json.Unmarshal(userinfoBytes, &profile); err != nil || strings.TrimSpace(profile.Sub) == "" {
		return "", fmt.Errorf("linkedin profile failed: missing member sub ID")
	}

	authorURN := "urn:li:person:" + strings.TrimSpace(profile.Sub)

	// 2. Try LinkedIn REST API (/rest/images + /rest/posts)
	tryUGC := false
	var imageURN string
	if len(imageBytes) > 0 {
		urn, uploadErr := m.uploadLinkedInImage(ctx, client, liBase, tok.AccessToken, authorURN, imageBytes, imageMime)
		if uploadErr != nil {
			if strings.Contains(uploadErr.Error(), "HTTP 404") || strings.Contains(uploadErr.Error(), "HTTP 426") || strings.Contains(uploadErr.Error(), "HTTP 400") {
				tryUGC = true
			} else {
				return "", uploadErr
			}
		} else {
			imageURN = urn
		}
	}

	if !tryUGC {
		postBody := map[string]interface{}{
			"author":     authorURN,
			"commentary": text,
			"visibility": "PUBLIC",
			"distribution": map[string]interface{}{
				"feedDistribution":               "MAIN_FEED",
				"targetEntities":                 []interface{}{},
				"thirdPartyDistributionChannels": []interface{}{},
			},
			"lifecycleState":            "PUBLISHED",
			"isReshareDisabledByAuthor": false,
		}
		if imageURN != "" {
			postBody["content"] = map[string]interface{}{
				"media": map[string]interface{}{
					"id":    imageURN,
					"title": "Post Image",
				},
			}
		}

		postBytes, err := json.Marshal(postBody)
		if err != nil {
			return "", fmt.Errorf("linkedin post marshal failed: %w", err)
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, liBase+"/rest/posts", bytes.NewReader(postBytes))
		if err != nil {
			return "", fmt.Errorf("linkedin post request failed: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("LinkedIn-Version", LinkedInAPIVersion)
		req.Header.Set("X-Restli-Protocol-Version", "2.0.0")

		resp, err := client.Do(req)
		if err != nil {
			return "", fmt.Errorf("linkedin post failed: %w", err)
		}
		respBytes, readErr := readBoundedBody(resp.Body, MaxGoogleResponseBytes)
		_ = resp.Body.Close()
		if readErr != nil {
			return "", fmt.Errorf("linkedin post read failed: %w", readErr)
		}

		if resp.StatusCode == http.StatusCreated {
			urn := extractLinkedInPostURN(resp, respBytes)
			if urn == "" {
				return "", fmt.Errorf("linkedin post returned no URN")
			}
			postURL := "https://www.linkedin.com/feed/update/" + urn + "/"
			m.recordPublishedPost(userID, text, imageBytes, imageMime, postURL)
			return postURL, nil
		}

		if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusUpgradeRequired && resp.StatusCode != http.StatusBadRequest {
			return "", formatLinkedInError("linkedin post failed", resp.StatusCode, respBytes)
		}
	}

	// 3. Fallback to UGC Posts endpoint (/v2/assets + /v2/ugcPosts)
	var ugcAssetURN string
	if len(imageBytes) > 0 {
		asset, uploadErr := m.uploadLinkedInAssetUGC(ctx, client, liBase, tok.AccessToken, authorURN, imageBytes, imageMime)
		if uploadErr != nil {
			return "", uploadErr
		}
		ugcAssetURN = asset
	}

	ugcShareContent := map[string]interface{}{
		"shareCommentary": map[string]string{
			"text": text,
		},
		"shareMediaCategory": "NONE",
	}
	if ugcAssetURN != "" {
		ugcShareContent["shareMediaCategory"] = "IMAGE"
		ugcShareContent["media"] = []map[string]interface{}{
			{
				"status": "READY",
				"media":  ugcAssetURN,
				"title": map[string]string{
					"text": "Post Image",
				},
			},
		}
	}

	ugcBody := map[string]interface{}{
		"author":         authorURN,
		"lifecycleState": "PUBLISHED",
		"specificContent": map[string]interface{}{
			"com.linkedin.ugc.ShareContent": ugcShareContent,
		},
		"visibility": map[string]string{
			"com.linkedin.ugc.MemberNetworkVisibility": "PUBLIC",
		},
	}
	ugcBytes, _ := json.Marshal(ugcBody)
	ugcReq, err := http.NewRequestWithContext(ctx, http.MethodPost, liBase+"/v2/ugcPosts", bytes.NewReader(ugcBytes))
	if err != nil {
		return "", fmt.Errorf("linkedin post request failed: %w", err)
	}
	ugcReq.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	ugcReq.Header.Set("Content-Type", "application/json")
	ugcReq.Header.Set("X-Restli-Protocol-Version", "2.0.0")

	ugcResp, err := client.Do(ugcReq)
	if err != nil {
		return "", fmt.Errorf("linkedin post failed: %w", err)
	}
	ugcRespBytes, readErr := readBoundedBody(ugcResp.Body, MaxGoogleResponseBytes)
	_ = ugcResp.Body.Close()
	if readErr != nil {
		return "", fmt.Errorf("linkedin post read failed: %w", readErr)
	}

	if ugcResp.StatusCode != http.StatusCreated {
		return "", formatLinkedInError("linkedin post failed", ugcResp.StatusCode, ugcRespBytes)
	}

	urn := extractLinkedInPostURN(ugcResp, ugcRespBytes)
	if urn == "" {
		return "", fmt.Errorf("linkedin post returned no URN")
	}

	postURL := "https://www.linkedin.com/feed/update/" + urn + "/"
	m.recordPublishedPost(userID, text, imageBytes, imageMime, postURL)
	return postURL, nil
}

func (m *ToolManager) recordPublishedPost(userID, text string, imageBytes []byte, imageMime, postURL string) {
	m.mu.Lock()
	mediaNote := ""
	if len(imageBytes) > 0 {
		mediaNote = fmt.Sprintf(" | Media: %d bytes (%s)", len(imageBytes), imageMime)
	}
	logEntry := fmt.Sprintf("[%s] User: %s | URL: %s | Post: %s%s", time.Now().Format(time.RFC3339), userID, postURL, text, mediaNote)
	m.publishedPosts = append(m.publishedPosts, logEntry)
	st := m.store
	m.mu.Unlock()

	if st != nil && strings.TrimSpace(postURL) != "" {
		artID := strings.TrimSuffix(strings.TrimPrefix(postURL, "https://www.linkedin.com/feed/update/"), "/")
		if artID == "" {
			artID = fmt.Sprintf("li_%d", time.Now().Unix())
		}
		title := strings.TrimSpace(strings.ReplaceAll(text, "\n", " "))
		if len(title) > 90 {
			title = title[:87] + "..."
		}
		if title == "" {
			title = "LinkedIn Post"
		}
		pCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		_ = st.UpsertWorkspaceArtifact(pCtx, &store.WorkspaceArtifact{
			UserID:       userID,
			ArtifactType: "linkedin_post",
			ArtifactID:   artID,
			Title:        title,
			URL:          postURL,
		})
		cancel()
	}
}

// GetLinkedInProfile retrieves the connected user's live LinkedIn OpenID Connect profile (/v2/userinfo).
func (m *ToolManager) GetLinkedInProfile(ctx context.Context, userID string) (string, error) {
	if m.vault == nil {
		return "", fmt.Errorf("linkedin profile failed: token vault not configured")
	}
	tok, err := m.vault.RetrieveOAuthToken(ctx, userID, "linkedin")
	if err != nil {
		return "", fmt.Errorf("linkedin profile failed: %w", err)
	}
	if tok == nil || tok.AccessToken == "" {
		return "", fmt.Errorf("linkedin account not connected or access token missing")
	}
	client := m.getHTTPClient()
	liBase := m.getLinkedInBaseURL()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, liBase+"/v2/userinfo", nil)
	if err != nil {
		return "", fmt.Errorf("linkedin profile request failed: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("linkedin profile fetch failed: %w", err)
	}
	body, readErr := readBoundedBody(resp.Body, MaxGoogleResponseBytes)
	_ = resp.Body.Close()
	if readErr != nil {
		return "", fmt.Errorf("linkedin profile read failed: %w", readErr)
	}
	if resp.StatusCode != http.StatusOK {
		return "", formatLinkedInError("linkedin profile failed", resp.StatusCode, body)
	}

	var p struct {
		Sub     string `json:"sub"`
		Name    string `json:"name"`
		Email   string `json:"email"`
		Picture string `json:"picture"`
	}
	_ = json.Unmarshal(body, &p)
	var sb strings.Builder
	sb.WriteString("Connected LinkedIn Profile:\n")
	if p.Name != "" {
		sb.WriteString(fmt.Sprintf("Name: %s\n", p.Name))
	}
	if p.Email != "" {
		sb.WriteString(fmt.Sprintf("Email: %s\n", p.Email))
	}
	if p.Sub != "" {
		sb.WriteString(fmt.Sprintf("Member Author URN: urn:li:person:%s\n", p.Sub))
	}
	if p.Picture != "" {
		sb.WriteString(fmt.Sprintf("Avatar: %s\n", p.Picture))
	}
	return strings.TrimSpace(sb.String()), nil
}

// ListMyLinkedInPosts returns recent posts published via DUIT and queries LinkedIn /rest/posts if API permission allows.
func (m *ToolManager) ListMyLinkedInPosts(ctx context.Context, userID string) (string, error) {
	if m.vault == nil {
		return "", fmt.Errorf("linkedin read failed: token vault not configured")
	}
	tok, err := m.vault.RetrieveOAuthToken(ctx, userID, "linkedin")
	if err != nil {
		return "", fmt.Errorf("linkedin read failed: %w", err)
	}
	if tok == nil || tok.AccessToken == "" {
		return "", fmt.Errorf("linkedin account not connected or access token missing")
	}

	profOut, profErr := m.GetLinkedInProfile(ctx, userID)
	var authorURN string
	if profErr == nil {
		for _, line := range strings.Split(profOut, "\n") {
			if strings.HasPrefix(line, "Member Author URN: ") {
				authorURN = strings.TrimSpace(strings.TrimPrefix(line, "Member Author URN: "))
			}
		}
	}

	var sb strings.Builder
	if profOut != "" {
		sb.WriteString(profOut + "\n\n")
	}

	client := m.getHTTPClient()
	liBase := m.getLinkedInBaseURL()

	// Try live LinkedIn REST Posts read API if the app/token has Partner r_member_social access.
	apiRestricted := false
	if authorURN != "" {
		postsURL := fmt.Sprintf("%s/rest/posts?author=%s&q=author&count=5", liBase, url.QueryEscape(authorURN))
		req, rErr := http.NewRequestWithContext(ctx, http.MethodGet, postsURL, nil)
		if rErr == nil {
			req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
			req.Header.Set("LinkedIn-Version", LinkedInAPIVersion)
			req.Header.Set("X-Restli-Protocol-Version", "2.0.0")
			if resp, dErr := client.Do(req); dErr == nil {
				body, _ := readBoundedBody(resp.Body, MaxGoogleResponseBytes)
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					var pr struct {
						Elements []struct {
							ID         string `json:"id"`
							Commentary string `json:"commentary"`
						} `json:"elements"`
					}
					if json.Unmarshal(body, &pr) == nil && len(pr.Elements) > 0 {
						sb.WriteString("Live LinkedIn Posts:\n")
						for i, el := range pr.Elements {
							txt := strings.TrimSpace(strings.ReplaceAll(el.Commentary, "\n", " "))
							if len(txt) > 140 {
								txt = txt[:137] + "..."
							}
							stats := m.fetchLinkedInPostEngagement(ctx, client, liBase, tok.AccessToken, el.ID)
							if stats != "" {
								stats = " (" + stats + ")"
							}
							sb.WriteString(fmt.Sprintf("%d. %s%s\n   URL: https://www.linkedin.com/feed/update/%s/\n", i+1, txt, stats, el.ID))
						}
						return strings.TrimSpace(sb.String()), nil
					}
				} else if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
					apiRestricted = true
				}
			}
		}
	}

	// Fallback: list posts tracked by DUIT in persistent workspace artifacts + fetch live social counts where permitted.
	var tracked []*store.WorkspaceArtifact
	if m.store != nil {
		if arts, aErr := m.store.ListRecentWorkspaceArtifacts(ctx, userID, 20); aErr == nil {
			for _, a := range arts {
				if a != nil && a.ArtifactType == "linkedin_post" {
					tracked = append(tracked, a)
				}
			}
		}
	}
	if len(tracked) > 0 {
		sb.WriteString("Recent LinkedIn Posts Published via DUIT:\n")
		for i, a := range tracked {
			stats := m.fetchLinkedInPostEngagement(ctx, client, liBase, tok.AccessToken, a.ArtifactID)
			if stats != "" {
				stats = " (" + stats + ")"
			}
			sb.WriteString(fmt.Sprintf("%d. %s%s\n   URL: %s\n", i+1, a.Title, stats, a.URL))
		}
	} else {
		sb.WriteString("No LinkedIn posts published via DUIT recorded yet.\n")
	}
	if apiRestricted {
		sb.WriteString("\nNote: LinkedIn denied read access to older posts/engagement via API (HTTP 403, requires LinkedIn Marketing Partner r_member_social permission). Share any public post URL if you want me to inspect it via web_fetch.")
	}
	return strings.TrimSpace(sb.String()), nil
}

func (m *ToolManager) fetchLinkedInPostEngagement(ctx context.Context, client *http.Client, liBase, token, urn string) string {
	urn = strings.TrimSpace(urn)
	if urn == "" || !strings.HasPrefix(urn, "urn:li:") || client == nil {
		return ""
	}
	reqCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()

	// Try /v2/socialActions/{urn} first for likes + comments summary.
	saURL := fmt.Sprintf("%s/v2/socialActions/%s", liBase, url.PathEscape(urn))
	if req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, saURL, nil); err == nil {
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Restli-Protocol-Version", "2.0.0")
		if resp, err := client.Do(req); err == nil {
			body, _ := readBoundedBody(resp.Body, 16384)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var sa struct {
					LikesSummary struct {
						TotalLikes int `json:"totalLikes"`
					} `json:"likesSummary"`
					CommentsSummary struct {
						TotalFirstLevelComments int `json:"totalFirstLevelComments"`
					} `json:"commentsSummary"`
				}
				if json.Unmarshal(body, &sa) == nil {
					return fmt.Sprintf("Likes: %d, Comments: %d", sa.LikesSummary.TotalLikes, sa.CommentsSummary.TotalFirstLevelComments)
				}
			}
		}
	}
	return ""
}

// uploadLinkedInImage initializes and uploads an image via LinkedIn REST Images API.
func (m *ToolManager) uploadLinkedInImage(ctx context.Context, client *http.Client, liBase, token, authorURN string, imageBytes []byte, imageMime string) (string, error) {
	if imageMime == "" {
		imageMime = "image/jpeg"
	}
	initBody := map[string]interface{}{
		"initializeUploadRequest": map[string]interface{}{
			"owner": authorURN,
		},
	}
	initBytes, err := json.Marshal(initBody)
	if err != nil {
		return "", fmt.Errorf("linkedin image register failed: %w", err)
	}

	initReq, err := http.NewRequestWithContext(ctx, http.MethodPost, liBase+"/rest/images?action=initializeUpload", bytes.NewReader(initBytes))
	if err != nil {
		return "", fmt.Errorf("linkedin image register failed: %w", err)
	}
	initReq.Header.Set("Authorization", "Bearer "+token)
	initReq.Header.Set("Content-Type", "application/json")
	initReq.Header.Set("LinkedIn-Version", LinkedInAPIVersion)
	initReq.Header.Set("X-Restli-Protocol-Version", "2.0.0")

	initResp, err := client.Do(initReq)
	if err != nil {
		return "", fmt.Errorf("linkedin image register failed: %w", err)
	}
	initRespBytes, readErr := readBoundedBody(initResp.Body, MaxGoogleResponseBytes)
	_ = initResp.Body.Close()
	if readErr != nil {
		return "", fmt.Errorf("linkedin image register read failed: %w", readErr)
	}
	if initResp.StatusCode != http.StatusOK && initResp.StatusCode != http.StatusCreated {
		return "", formatLinkedInError("linkedin image register failed", initResp.StatusCode, initRespBytes)
	}

	var result struct {
		Value struct {
			UploadURL string `json:"uploadUrl"`
			Image     string `json:"image"`
		} `json:"value"`
	}
	if err := json.Unmarshal(initRespBytes, &result); err != nil || result.Value.UploadURL == "" || result.Value.Image == "" {
		return "", fmt.Errorf("linkedin image register failed: missing uploadUrl or image URN")
	}

	// Upload binary to uploadUrl
	putReq, err := http.NewRequestWithContext(ctx, http.MethodPut, result.Value.UploadURL, bytes.NewReader(imageBytes))
	if err != nil {
		return "", fmt.Errorf("linkedin image upload failed: %w", err)
	}
	putReq.Header.Set("Authorization", "Bearer "+token)
	putReq.Header.Set("Content-Type", imageMime)

	putResp, err := client.Do(putReq)
	if err != nil {
		return "", fmt.Errorf("linkedin image upload failed: %w", err)
	}
	body, readErr := readBoundedBody(putResp.Body, MaxGoogleResponseBytes)
	_ = putResp.Body.Close()
	if readErr != nil {
		return "", fmt.Errorf("linkedin image upload read failed: %w", readErr)
	}

	if putResp.StatusCode != http.StatusOK && putResp.StatusCode != http.StatusCreated {
		return "", formatLinkedInError("linkedin image upload failed", putResp.StatusCode, body)
	}

	return result.Value.Image, nil
}

// uploadLinkedInAssetUGC initializes and uploads an image via legacy v2 Assets API for UGC post fallback.
func (m *ToolManager) uploadLinkedInAssetUGC(ctx context.Context, client *http.Client, liBase, token, authorURN string, imageBytes []byte, imageMime string) (string, error) {
	if imageMime == "" {
		imageMime = "image/jpeg"
	}
	regBody := map[string]interface{}{
		"registerUploadRequest": map[string]interface{}{
			"recipes": []string{"urn:li:digitalmediaRecipe:feedshare-image"},
			"owner":   authorURN,
			"serviceRelationships": []map[string]string{
				{
					"relationshipType": "OWNER",
					"identifier":       "urn:li:userGeneratedContent",
				},
			},
		},
	}
	regBytes, _ := json.Marshal(regBody)
	regReq, err := http.NewRequestWithContext(ctx, http.MethodPost, liBase+"/v2/assets?action=registerUpload", bytes.NewReader(regBytes))
	if err != nil {
		return "", fmt.Errorf("linkedin image register failed: %w", err)
	}
	regReq.Header.Set("Authorization", "Bearer "+token)
	regReq.Header.Set("Content-Type", "application/json")
	regReq.Header.Set("X-Restli-Protocol-Version", "2.0.0")

	regResp, err := client.Do(regReq)
	if err != nil {
		return "", fmt.Errorf("linkedin image register failed: %w", err)
	}
	regRespBytes, readErr := readBoundedBody(regResp.Body, MaxGoogleResponseBytes)
	_ = regResp.Body.Close()
	if readErr != nil {
		return "", fmt.Errorf("linkedin image register read failed: %w", readErr)
	}
	if regResp.StatusCode != http.StatusOK && regResp.StatusCode != http.StatusCreated {
		return "", formatLinkedInError("linkedin image register failed", regResp.StatusCode, regRespBytes)
	}

	var regResult struct {
		Value struct {
			Asset           string `json:"asset"`
			UploadMechanism struct {
				MediaUpload struct {
					UploadURL string `json:"uploadUrl"`
				} `json:"com.linkedin.digitalmedia.uploading.MediaUploadHttpRequest"`
			} `json:"uploadMechanism"`
		} `json:"value"`
	}
	if err := json.Unmarshal(regRespBytes, &regResult); err != nil || regResult.Value.UploadMechanism.MediaUpload.UploadURL == "" || regResult.Value.Asset == "" {
		return "", fmt.Errorf("linkedin image register failed: missing uploadUrl or asset URN")
	}

	putReq, err := http.NewRequestWithContext(ctx, http.MethodPut, regResult.Value.UploadMechanism.MediaUpload.UploadURL, bytes.NewReader(imageBytes))
	if err != nil {
		return "", fmt.Errorf("linkedin image upload failed: %w", err)
	}
	putReq.Header.Set("Authorization", "Bearer "+token)
	putReq.Header.Set("Content-Type", imageMime)

	putResp, err := client.Do(putReq)
	if err != nil {
		return "", fmt.Errorf("linkedin image upload failed: %w", err)
	}
	body, readErr := readBoundedBody(putResp.Body, MaxGoogleResponseBytes)
	_ = putResp.Body.Close()
	if readErr != nil {
		return "", fmt.Errorf("linkedin image upload read failed: %w", readErr)
	}

	if putResp.StatusCode != http.StatusOK && putResp.StatusCode != http.StatusCreated {
		return "", formatLinkedInError("linkedin image upload failed", putResp.StatusCode, body)
	}

	return regResult.Value.Asset, nil
}

// RequiresSearchGrounding evaluates whether the query requires live web search grounding.
func RequiresSearchGrounding(query string) bool {
	lower := strings.ToLower(query)

	excluded := []string{
		"email", "mail", "inbox", "calendar", "meeting", "schedule", "task",
		"reminder", "todo", "status", "help", "stop", "cancel", "confirm",
		"yes", "no", "cf-", "draft", "note", "contact", "vip", "connect",
		"drive", "doc", "sheet", "slide", "form", "script",
	}
	for _, ex := range excluded {
		if strings.Contains(lower, ex) {
			return false
		}
	}

	liveTriggers := []string{
		"news", "headline", "stock price", "current price", "weather today",
		"who won", "live score", "today's price", "current rate", "market update",
		"latest update on", "what happened today",
	}
	for _, trigger := range liveTriggers {
		if strings.Contains(lower, trigger) {
			return true
		}
	}

	return false
}

// ParseToolCall extracts a structured tool invocation from text.
// Supported syntax:
// TOOL: <tool_name>: {<json_arguments>}
// TOOL: <tool_name> {<json_arguments>}
// workspace_<name>: {<json_arguments>}
func ParseToolCall(text string) (toolName string, params map[string]interface{}, ok bool) {
	trimmed := strings.TrimSpace(text)
	lines := strings.Split(trimmed, "\n")
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "TOOL:") {
			rest := strings.TrimSpace(strings.TrimPrefix(line, "TOOL:"))
			braceIdx := strings.Index(rest, "{")
			endBraceIdx := strings.LastIndex(rest, "}")
			if braceIdx != -1 && endBraceIdx > braceIdx {
				name := strings.TrimSpace(rest[:braceIdx])
				name = strings.TrimSuffix(name, ":")
				jsonStr := strings.TrimSpace(rest[braceIdx : endBraceIdx+1])
				var p map[string]interface{}
				if err := json.Unmarshal([]byte(jsonStr), &p); err == nil {
					return strings.ToLower(name), p, true
				}
			} else if braceIdx == -1 {
				colonIdx := strings.Index(rest, ":")
				if colonIdx != -1 {
					name := strings.TrimSpace(rest[:colonIdx])
					return strings.ToLower(name), map[string]interface{}{}, true
				}
				return strings.ToLower(rest), map[string]interface{}{}, true
			}
		}

		lowerLine := strings.ToLower(line)
		if strings.HasPrefix(lowerLine, "workspace_") {
			braceIdx := strings.Index(line, "{")
			endBraceIdx := strings.LastIndex(line, "}")
			if braceIdx != -1 && endBraceIdx > braceIdx {
				name := strings.TrimSpace(line[:braceIdx])
				name = strings.TrimSuffix(name, ":")
				name = strings.TrimSuffix(name, "(")
				jsonStr := strings.TrimSpace(line[braceIdx : endBraceIdx+1])
				var p map[string]interface{}
				if err := json.Unmarshal([]byte(jsonStr), &p); err == nil {
					return strings.ToLower(name), p, true
				}
			}
		}
	}
	return "", nil, false
}

// DetectToolIntent checks if user input is an explicit structured tool request.
// Natural language queries are NEVER intercepted and return empty so they route to the LLM.
func DetectToolIntent(text string) (intent string, params map[string]interface{}) {
	if tool, p, ok := ParseToolCall(text); ok {
		return tool, p
	}
	return "", nil
}
