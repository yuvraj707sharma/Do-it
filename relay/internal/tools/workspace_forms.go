package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// FormsService provides compact Google Forms v1 meta-tool capabilities.
// Actions: get, list_responses, create_with_questions* (chains POST /v1/forms -> POST /v1/forms/{id}:batchUpdate -> POST /v1/forms/{id}:setPublishSettings)
type FormsService struct {
	client  *http.Client
	baseURL string
}

// FormQuestionInput defines structured input for a question item in Google Forms.
type FormQuestionInput struct {
	Title       string   `json:"title"`
	Type        string   `json:"type,omitempty"` // short_text, paragraph, multiple_choice, checkbox, dropdown, linear_scale, date, time
	Options     []string `json:"options,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Low         int      `json:"low,omitempty"`
	High        int      `json:"high,omitempty"`
	LowLabel    string   `json:"low_label,omitempty"`
	HighLabel   string   `json:"high_label,omitempty"`
	Description string   `json:"description,omitempty"`

	hasLow  bool
	hasHigh bool
}

func NewFormsService(client *http.Client, baseURL string) *FormsService {
	if baseURL == "" {
		baseURL = "https://forms.googleapis.com/v1/forms"
	}
	return &FormsService{client: client, baseURL: strings.TrimRight(baseURL, "/")}
}

func (s *FormsService) Execute(ctx context.Context, token string, params map[string]interface{}) (string, error) {
	action, _ := params["action"].(string)
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "get":
		formID, _ := params["form_id"].(string)
		return s.Get(ctx, token, formID)
	case "list_responses":
		formID, _ := params["form_id"].(string)
		pageToken, _ := params["page_token"].(string)
		if pageToken == "" {
			pageToken, _ = params["pageToken"].(string)
		}
		if strings.TrimSpace(pageToken) != "" {
			return s.ListResponsesWithPage(ctx, token, formID, pageToken)
		}
		return s.ListResponses(ctx, token, formID)
	case "create_with_questions", "create":
		title, _ := params["title"].(string)
		description, _ := params["description"].(string)
		questions, err := parseFormQuestions(params["questions"])
		if err != nil {
			return "", err
		}
		return s.CreateWithStructuredQuestions(ctx, token, title, description, questions)
	case "add_question", "add_questions":
		formID, _ := params["form_id"].(string)
		rawQ := params["questions"]
		if rawQ == nil {
			if single, ok := params["question"].(string); ok && strings.TrimSpace(single) != "" {
				rawQ = []interface{}{single}
			} else if title, ok := params["title"].(string); ok && strings.TrimSpace(title) != "" {
				rawQ = []interface{}{title}
			}
		}
		questions, err := parseFormQuestions(rawQ)
		if err != nil {
			return "", err
		}
		return s.AddQuestions(ctx, token, formID, questions)
	default:
		return "", fmt.Errorf("unsupported forms action: %s", action)
	}
}

func (s *FormsService) Get(ctx context.Context, token, formID string) (string, error) {
	if formID == "" {
		return "", fmt.Errorf("form_id required")
	}

	reqURL := fmt.Sprintf("%s/%s", s.baseURL, url.PathEscape(formID))
	data, err := DoGoogleRequest(ctx, s.client, http.MethodGet, reqURL, token, nil)
	if err != nil {
		return "", err
	}

	var form struct {
		FormID       string `json:"formId"`
		ResponderURI string `json:"responderUri"`
		Info         struct {
			Title       string `json:"title"`
			Description string `json:"description"`
		} `json:"info"`
		Items []struct {
			Title string `json:"title"`
		} `json:"items"`
		PublishSettings struct {
			PublishState struct {
				IsPublished          bool `json:"isPublished"`
				IsAcceptingResponses bool `json:"isAcceptingResponses"`
			} `json:"publishState"`
		} `json:"publishSettings"`
	}
	if err := json.Unmarshal(data, &form); err != nil {
		return string(data), nil
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Google Form: %s (ID: %s)\n", form.Info.Title, form.FormID))
	if form.Info.Description != "" {
		sb.WriteString(fmt.Sprintf("Description: %s\n", form.Info.Description))
	}
	if form.ResponderURI != "" {
		sb.WriteString(fmt.Sprintf("Responder Link: %s\n", form.ResponderURI))
	}
	sb.WriteString(fmt.Sprintf("Publish State: isPublished=%v, isAcceptingResponses=%v\n",
		form.PublishSettings.PublishState.IsPublished, form.PublishSettings.PublishState.IsAcceptingResponses))
	sb.WriteString(fmt.Sprintf("Questions (%d):\n", len(form.Items)))
	for i, item := range form.Items {
		sb.WriteString(fmt.Sprintf("%d. %s\n", i+1, item.Title))
	}

	return strings.TrimSpace(sb.String()), nil
}

type formResponseItem struct {
	ResponseID      string `json:"responseId"`
	CreateTime      string `json:"createTime"`
	LastSubmitted   string `json:"lastSubmittedTime"`
	RespondentEmail string `json:"respondentEmail"`
	Answers         map[string]struct {
		QuestionID  string `json:"questionId"`
		TextAnswers struct {
			Answers []struct {
				Value string `json:"value"`
			} `json:"answers"`
		} `json:"textAnswers"`
	} `json:"answers"`
}

func (s *FormsService) fetchResponsesPage(ctx context.Context, token, formID, pageToken string, pageSize int) ([]formResponseItem, string, error) {
	if pageSize <= 0 || pageSize > 5000 {
		pageSize = 100
	}
	q := url.Values{}
	q.Set("pageSize", fmt.Sprintf("%d", pageSize))
	if strings.TrimSpace(pageToken) != "" {
		q.Set("pageToken", strings.TrimSpace(pageToken))
	}
	reqURL := fmt.Sprintf("%s/%s/responses?%s", s.baseURL, url.PathEscape(formID), q.Encode())
	data, err := DoGoogleRequest(ctx, s.client, http.MethodGet, reqURL, token, nil)
	if err != nil {
		return nil, "", err
	}

	var resp struct {
		Responses     []formResponseItem `json:"responses"`
		NextPageToken string             `json:"nextPageToken"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, "", fmt.Errorf("failed to parse forms responses: %w", err)
	}
	return resp.Responses, resp.NextPageToken, nil
}

func formatFormResponsesSummary(formID string, responses []formResponseItem, nextPageToken string) string {
	if len(responses) == 0 {
		return fmt.Sprintf("Form %s has 0 response(s) recorded.", formID)
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Form %s has %d response(s) recorded:\n", formID, len(responses)))
	for i, r := range responses {
		email := strings.TrimSpace(r.RespondentEmail)
		if email == "" {
			email = "Anonymous"
		}
		ts := strings.TrimSpace(r.LastSubmitted)
		if ts == "" {
			ts = strings.TrimSpace(r.CreateTime)
		}
		sb.WriteString(fmt.Sprintf("%d. [%s] Respondent: %s (ID: %s)\n", i+1, ts, email, r.ResponseID))
		if len(r.Answers) > 0 {
			qIDs := make([]string, 0, len(r.Answers))
			for qID := range r.Answers {
				qIDs = append(qIDs, qID)
			}
			sort.Strings(qIDs)
			for _, qID := range qIDs {
				ans := r.Answers[qID]
				var vals []string
				for _, tv := range ans.TextAnswers.Answers {
					if strings.TrimSpace(tv.Value) != "" {
						vals = append(vals, tv.Value)
					}
				}
				if len(vals) > 0 {
					sb.WriteString(fmt.Sprintf("   - %s: %s\n", qID, strings.Join(vals, ", ")))
				}
			}
		}
	}
	if nextPageToken != "" {
		sb.WriteString(fmt.Sprintf("Next Page Token: %s\n", nextPageToken))
	}
	return strings.TrimSpace(sb.String())
}

// ListResponsesWithPage fetches a single page of responses for a Google Form.
func (s *FormsService) ListResponsesWithPage(ctx context.Context, token, formID, pageToken string) (string, error) {
	if strings.TrimSpace(formID) == "" {
		return "", fmt.Errorf("form_id required")
	}
	responses, nextToken, err := s.fetchResponsesPage(ctx, token, formID, pageToken, 100)
	if err != nil {
		return "", err
	}
	return formatFormResponsesSummary(formID, responses, nextToken), nil
}

// ListResponses fetches up to 5 pages of responses for a Google Form and formats answer summaries.
func (s *FormsService) ListResponses(ctx context.Context, token, formID string) (string, error) {
	if strings.TrimSpace(formID) == "" {
		return "", fmt.Errorf("form_id required")
	}

	const maxPages = 5
	var all []formResponseItem
	pageToken := ""
	for page := 0; page < maxPages; page++ {
		batch, nextToken, err := s.fetchResponsesPage(ctx, token, formID, pageToken, 100)
		if err != nil {
			return "", err
		}
		all = append(all, batch...)
		pageToken = nextToken
		if pageToken == "" {
			break
		}
	}

	return formatFormResponsesSummary(formID, all, pageToken), nil
}

// CreateWithQuestions executes 3-step chained Google Forms creation from plain string questions.
func (s *FormsService) CreateWithQuestions(ctx context.Context, token, title, description string, questions []string) (string, error) {
	structured, err := parseFormQuestions(questions)
	if err != nil {
		return "", err
	}
	return s.CreateWithStructuredQuestions(ctx, token, title, description, structured)
}

// AddQuestions appends one or more questions to an existing Google Form via batchUpdate.
func (s *FormsService) AddQuestions(ctx context.Context, token, formID string, questions []FormQuestionInput) (string, error) {
	cleanID := strings.TrimSpace(formID)
	if cleanID == "" {
		return "", fmt.Errorf("form_id is required")
	}
	if len(questions) == 0 {
		return "", fmt.Errorf("at least one question is required")
	}

	// Determine existing item count so new questions append cleanly at the end.
	startIdx := 0
	getURL := fmt.Sprintf("%s/%s", s.baseURL, url.PathEscape(cleanID))
	if data, err := DoGoogleRequest(ctx, s.client, http.MethodGet, getURL, token, nil); err == nil {
		var existing struct {
			Items []json.RawMessage `json:"items"`
		}
		if json.Unmarshal(data, &existing) == nil {
			startIdx = len(existing.Items)
		}
	}

	var requests []map[string]interface{}
	for _, q := range questions {
		qTitle := strings.TrimSpace(q.Title)
		if qTitle == "" {
			continue
		}
		itemObj, err := buildFormQuestionItem(qTitle, q)
		if err != nil {
			return "", err
		}
		requests = append(requests, map[string]interface{}{
			"createItem": map[string]interface{}{
				"item":     itemObj,
				"location": map[string]interface{}{"index": startIdx},
			},
		})
		startIdx++
	}
	if len(requests) == 0 {
		return "", fmt.Errorf("no valid questions to add")
	}

	batchPayload := map[string]interface{}{"requests": requests}
	batchBytes, _ := json.Marshal(batchPayload)
	batchURL := fmt.Sprintf("%s/%s:batchUpdate", s.baseURL, url.PathEscape(cleanID))
	if _, err := DoGoogleRequest(ctx, s.client, http.MethodPost, batchURL, token, batchBytes); err != nil {
		return "", fmt.Errorf("forms add_question failed: %w", err)
	}
	return fmt.Sprintf("Added %d question(s) to Google Form %s.\nLink: https://docs.google.com/forms/d/%s/edit",
		len(requests), cleanID, cleanID), nil
}

// CreateWithStructuredQuestions executes 3-step chained Google Forms creation:
// Step 1: POST /v1/forms with title only
// Step 2: POST /v1/forms/{id}:batchUpdate to attach description and question items
// Step 3: POST /v1/forms/{id}:setPublishSettings to publish form per post-June 30, 2026 requirement
func (s *FormsService) CreateWithStructuredQuestions(ctx context.Context, token, title, description string, questions []FormQuestionInput) (string, error) {
	if strings.TrimSpace(title) == "" {
		title = "Untitled Form"
	}

	// Pre-validate and build batchUpdate requests BEFORE Step 1 so invalid inputs never create orphaned forms.
	var requests []map[string]interface{}
	if strings.TrimSpace(description) != "" {
		requests = append(requests, map[string]interface{}{
			"updateFormInfo": map[string]interface{}{
				"info": map[string]interface{}{
					"description": description,
				},
				"updateMask": "description",
			},
		})
	}

	itemIndex := 0
	for _, q := range questions {
		qTitle := strings.TrimSpace(q.Title)
		if qTitle == "" {
			continue
		}
		itemObj, err := buildFormQuestionItem(qTitle, q)
		if err != nil {
			return "", err
		}
		requests = append(requests, map[string]interface{}{
			"createItem": map[string]interface{}{
				"item": itemObj,
				"location": map[string]interface{}{
					"index": itemIndex,
				},
			},
		})
		itemIndex++
	}

	// Step 1: Create empty form with title only
	step1Payload := map[string]interface{}{
		"info": map[string]interface{}{
			"title": title,
		},
	}
	step1Bytes, _ := json.Marshal(step1Payload)
	step1Data, err := DoGoogleRequest(ctx, s.client, http.MethodPost, s.baseURL, token, step1Bytes)
	if err != nil {
		return "", fmt.Errorf("failed step 1 create form: %w", err)
	}

	var createdForm struct {
		FormID       string `json:"formId"`
		ResponderURI string `json:"responderUri"`
		Info         struct {
			Title string `json:"title"`
		} `json:"info"`
	}
	if err := json.Unmarshal(step1Data, &createdForm); err != nil {
		return "", fmt.Errorf("failed parsing step 1 create form response: %w", err)
	}

	formID := strings.TrimSpace(createdForm.FormID)
	if formID == "" {
		return "", fmt.Errorf("forms create failed: API returned empty formId")
	}
	editURI := fmt.Sprintf("https://docs.google.com/forms/d/%s/edit", formID)
	responderURI := strings.TrimSpace(createdForm.ResponderURI)

	// Step 2: Attach description and question items when present
	if len(requests) > 0 {
		batchPayload := map[string]interface{}{"requests": requests}
		batchBytes, _ := json.Marshal(batchPayload)
		batchURL := fmt.Sprintf("%s/%s:batchUpdate", s.baseURL, url.PathEscape(formID))

		batchResp, err := DoGoogleRequest(ctx, s.client, http.MethodPost, batchURL, token, batchBytes)
		if err != nil {
			return "", fmt.Errorf("failed step 2 batchUpdate for form %s: %w", formID, err)
		}
		var bResp struct {
			Form struct {
				ResponderURI string `json:"responderUri"`
			} `json:"form"`
		}
		if err := json.Unmarshal(batchResp, &bResp); err == nil && strings.TrimSpace(bResp.Form.ResponderURI) != "" {
			responderURI = strings.TrimSpace(bResp.Form.ResponderURI)
		}
	}

	// Step 3: Explicitly publish form via :setPublishSettings (mandatory post-June 30, 2026)
	publishPayload := map[string]interface{}{
		"publishSettings": map[string]interface{}{
			"publishState": map[string]interface{}{
				"isPublished":          true,
				"isAcceptingResponses": true,
			},
		},
		"updateMask": "publish_state",
	}
	publishBytes, _ := json.Marshal(publishPayload)
	publishURL := fmt.Sprintf("%s/%s:setPublishSettings", s.baseURL, url.PathEscape(formID))

	pubData, pubErr := DoGoogleRequest(ctx, s.client, http.MethodPost, publishURL, token, publishBytes)
	if pubErr != nil {
		return "", fmt.Errorf("failed step 3 setPublishSettings for form %s (edit link: %s): %w", formID, editURI, pubErr)
	}
	var pubResp struct {
		ResponderURI string `json:"responderUri"`
	}
	if err := json.Unmarshal(pubData, &pubResp); err == nil && strings.TrimSpace(pubResp.ResponderURI) != "" {
		responderURI = strings.TrimSpace(pubResp.ResponderURI)
	}

	responderLine := "Responder Link: unavailable from API (open Edit Link to view/share)"
	if responderURI != "" {
		responderLine = "Responder Link: " + responderURI
	}

	return fmt.Sprintf("Google Form '%s' created and published successfully.\nForm ID: %s\nQuestions Added: %d\n%s\nEdit Link: %s",
		title, formID, itemIndex, responderLine, editURI), nil
}

func buildFormQuestionItem(qTitle string, q FormQuestionInput) (map[string]interface{}, error) {
	questionMap := map[string]interface{}{
		"required": q.Required,
	}

	qType := strings.ToLower(strings.TrimSpace(q.Type))
	switch qType {
	case "", "short_text", "short_answer", "short", "text":
		questionMap["textQuestion"] = map[string]interface{}{
			"paragraph": false,
		}
	case "paragraph", "long_text", "textarea":
		questionMap["textQuestion"] = map[string]interface{}{
			"paragraph": true,
		}
	case "multiple_choice", "radio", "choice":
		opts := buildChoiceOptions(q.Options)
		if len(opts) == 0 {
			return nil, fmt.Errorf("forms validation failed: %q (%s) requires at least one non-empty option", qTitle, qType)
		}
		questionMap["choiceQuestion"] = map[string]interface{}{
			"type":    "RADIO",
			"options": opts,
		}
	case "checkbox", "checkboxes":
		opts := buildChoiceOptions(q.Options)
		if len(opts) == 0 {
			return nil, fmt.Errorf("forms validation failed: %q (%s) requires at least one non-empty option", qTitle, qType)
		}
		questionMap["choiceQuestion"] = map[string]interface{}{
			"type":    "CHECKBOX",
			"options": opts,
		}
	case "dropdown", "drop_down", "select":
		opts := buildChoiceOptions(q.Options)
		if len(opts) == 0 {
			return nil, fmt.Errorf("forms validation failed: %q (%s) requires at least one non-empty option", qTitle, qType)
		}
		questionMap["choiceQuestion"] = map[string]interface{}{
			"type":    "DROP_DOWN",
			"options": opts,
		}
	case "linear_scale", "scale", "rating":
		low := q.Low
		high := q.High
		if !q.hasLow && !q.hasHigh && low == 0 && high == 0 {
			low = 1
			high = 5
		} else if !q.hasLow && q.hasHigh && low == 0 && high >= 2 {
			low = 1
		} else if !q.hasHigh && high == 0 && (low == 0 || low == 1) {
			high = 5
		}
		if low < 0 || low > 1 || high < 2 || high > 10 || low >= high {
			return nil, fmt.Errorf("forms validation failed: linear_scale %q requires low in {0,1}, high in [2..10], and low < high (got low=%d, high=%d)", qTitle, low, high)
		}
		scaleMap := map[string]interface{}{
			"low":  low,
			"high": high,
		}
		if lbl := strings.TrimSpace(q.LowLabel); lbl != "" {
			scaleMap["lowLabel"] = lbl
		}
		if lbl := strings.TrimSpace(q.HighLabel); lbl != "" {
			scaleMap["highLabel"] = lbl
		}
		questionMap["scaleQuestion"] = scaleMap
	case "date":
		questionMap["dateQuestion"] = map[string]interface{}{
			"includeYear": true,
			"includeTime": false,
		}
	case "time":
		questionMap["timeQuestion"] = map[string]interface{}{
			"duration": false,
		}
	default:
		return nil, fmt.Errorf("forms validation failed: unsupported question type %q for %q", q.Type, qTitle)
	}

	itemObj := map[string]interface{}{
		"title": qTitle,
		"questionItem": map[string]interface{}{
			"question": questionMap,
		},
	}
	if desc := strings.TrimSpace(q.Description); desc != "" {
		itemObj["description"] = desc
	}
	return itemObj, nil
}

func buildChoiceOptions(options []string) []map[string]interface{} {
	var opts []map[string]interface{}
	for _, opt := range options {
		if o := strings.TrimSpace(opt); o != "" {
			opts = append(opts, map[string]interface{}{"value": o})
		}
	}
	return opts
}

func parseFormQuestions(v interface{}) ([]FormQuestionInput, error) {
	if v == nil {
		return nil, nil
	}
	switch typed := v.(type) {
	case []FormQuestionInput:
		res := make([]FormQuestionInput, len(typed))
		copy(res, typed)
		return res, nil
	case []string:
		var res []FormQuestionInput
		for _, s := range typed {
			if parsed := parseSingleQuestionString(s); parsed.Title != "" {
				res = append(res, parsed)
			}
		}
		return res, nil
	case []map[string]interface{}:
		var res []FormQuestionInput
		for _, m := range typed {
			q := parseFormQuestionMap(m)
			if q.Title != "" {
				res = append(res, q)
			}
		}
		return res, nil
	case []interface{}:
		var res []FormQuestionInput
		for _, item := range typed {
			switch elem := item.(type) {
			case string:
				if parsed := parseSingleQuestionString(elem); parsed.Title != "" {
					res = append(res, parsed)
				}
			case FormQuestionInput:
				if strings.TrimSpace(elem.Title) != "" {
					res = append(res, elem)
				}
			case map[string]interface{}:
				q := parseFormQuestionMap(elem)
				if q.Title != "" {
					res = append(res, q)
				}
			default:
				return nil, fmt.Errorf("forms validation failed: unsupported question element type %T", item)
			}
		}
		return res, nil
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return nil, nil
		}
		if strings.HasPrefix(trimmed, "[") {
			var rawArr []interface{}
			if err := json.Unmarshal([]byte(trimmed), &rawArr); err != nil {
				return nil, fmt.Errorf("forms validation failed: invalid questions JSON array: %w", err)
			}
			return parseFormQuestions(rawArr)
		}
		var res []FormQuestionInput
		for _, s := range strings.Split(trimmed, ",") {
			if parsed := parseSingleQuestionString(s); parsed.Title != "" {
				res = append(res, parsed)
			}
		}
		return res, nil
	default:
		return nil, fmt.Errorf("forms validation failed: unsupported questions parameter type %T", v)
	}
}

func stringFromMap(m map[string]interface{}, keys ...string) string {
	for _, k := range keys {
		if raw, ok := m[k]; ok && raw != nil {
			if s, ok := raw.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	return ""
}

func intFromMap(m map[string]interface{}, key string) (int, bool) {
	raw, exists := m[key]
	if !exists || raw == nil {
		return 0, false
	}
	switch n := raw.(type) {
	case int:
		return n, true
	case int32:
		return int(n), true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	case json.Number:
		if v, err := n.Int64(); err == nil {
			return int(v), true
		}
		return 0, false
	default:
		return 0, false
	}
}

func parseFormQuestionMap(m map[string]interface{}) FormQuestionInput {
	q := FormQuestionInput{
		Title:       stringFromMap(m, "title", "question", "text", "label"),
		Type:        strings.ToLower(stringFromMap(m, "type", "kind")),
		Description: stringFromMap(m, "description"),
		LowLabel:    stringFromMap(m, "low_label", "lowLabel"),
		HighLabel:   stringFromMap(m, "high_label", "highLabel"),
		Required:    true,
	}
	if q.Type == "" {
		q.Type = "short_text"
	}
	if req, ok := m["required"].(bool); ok {
		q.Required = req
	}
	if low, ok := intFromMap(m, "low"); ok {
		q.Low = low
		q.hasLow = true
	}
	if high, ok := intFromMap(m, "high"); ok {
		q.High = high
		q.hasHigh = true
	}
	switch opts := m["options"].(type) {
	case []string:
		for _, o := range opts {
			if tr := strings.TrimSpace(o); tr != "" {
				q.Options = append(q.Options, tr)
			}
		}
	case []interface{}:
		for _, item := range opts {
			if s, ok := item.(string); ok {
				if tr := strings.TrimSpace(s); tr != "" {
					q.Options = append(q.Options, tr)
				}
			}
		}
	case string:
		for _, part := range strings.Split(opts, ",") {
			if tr := strings.TrimSpace(part); tr != "" {
				q.Options = append(q.Options, tr)
			}
		}
	}
	return q
}

func parseSingleQuestionString(s string) FormQuestionInput {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return FormQuestionInput{}
	}

	q := FormQuestionInput{
		Title:    trimmed,
		Type:     "short_text",
		Required: true,
	}

	lower := strings.ToLower(trimmed)
	if strings.Contains(lower, "optional") {
		q.Required = false
	}

	if optIdx := strings.Index(trimmed, "Options:"); optIdx != -1 {
		q.Title = strings.TrimSpace(trimmed[:optIdx])
		optStr := strings.TrimSpace(trimmed[optIdx+len("Options:"):])
		for _, p := range strings.Split(optStr, ",") {
			if cl := strings.TrimSpace(p); cl != "" {
				q.Options = append(q.Options, cl)
			}
		}
	}

	if strings.Contains(lower, "multiple choice") || strings.Contains(lower, "radio") {
		q.Type = "multiple_choice"
	} else if strings.Contains(lower, "checkbox") {
		q.Type = "checkbox"
	} else if strings.Contains(lower, "dropdown") {
		q.Type = "dropdown"
	} else if strings.Contains(lower, "paragraph") || strings.Contains(lower, "long text") {
		q.Type = "paragraph"
	} else if len(q.Options) > 0 && q.Type == "short_text" {
		q.Type = "multiple_choice"
	}

	return q
}
