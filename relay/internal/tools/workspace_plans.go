package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
)

// PlanUnit represents one unit/module inside a subject syllabus.
type PlanUnit struct {
	Unit   string   `json:"unit"`
	Topics []string `json:"topics"`
}

// PlanSubject represents one subject/course extracted from a syllabus.
type PlanSubject struct {
	Code     string     `json:"code,omitempty"`
	Name     string     `json:"name"`
	Units    []PlanUnit `json:"units"`
	ExamDate string     `json:"exam_date,omitempty"`
	Outcomes []string   `json:"outcomes,omitempty"`
}

// PlanPayload is the structured JSON stored in duit_plans.plan_json.
type PlanPayload struct {
	Subjects          []PlanSubject `json:"subjects"`
	PastPaperPatterns []string      `json:"past_paper_patterns,omitempty"`
	RawExtraction     string        `json:"raw_extraction,omitempty"`
}

// PlansService manages syllabus-to-study-plan artifacts backed by duit_plans and Google Docs.
// Actions: create_plan, append_past_paper, update_exam_date, get_plan
type PlansService struct {
	store    *store.Store
	docs     *DocsService
	getToken func(ctx context.Context, userID string) (string, error)
}

func NewPlansService(s *store.Store, docs *DocsService, getToken func(ctx context.Context, userID string) (string, error)) *PlansService {
	return &PlansService{
		store:    s,
		docs:     docs,
		getToken: getToken,
	}
}

func (s *PlansService) Execute(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	if s.store == nil {
		return "", fmt.Errorf("plans store not initialized")
	}

	action, _ := params["action"].(string)
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "create_plan", "create":
		return s.CreatePlan(ctx, userID, params)
	case "append_past_paper", "add_past_paper", "past_paper":
		return s.AppendPastPaper(ctx, userID, params)
	case "update_exam_date", "shift_date", "reschedule":
		return s.UpdateExamDate(ctx, userID, params)
	case "get_plan", "get":
		return s.GetPlan(ctx, userID)
	default:
		return "", fmt.Errorf("unsupported plans action: %s", action)
	}
}

func (s *PlansService) GetPlan(ctx context.Context, userID string) (string, error) {
	plan, err := s.store.GetActiveStudyPlan(ctx, userID)
	if err != nil {
		return "", fmt.Errorf("plan lookup failed: %w", err)
	}
	if plan == nil {
		return "No active study plan found.", nil
	}
	examStr := "unspecified"
	if plan.ExamDate != nil && !plan.ExamDate.IsZero() {
		examStr = plan.ExamDate.Format("2006-01-02")
	}
	return fmt.Sprintf("Active Plan: %s\nExam Date: %s\nDoc Link: %s", plan.Title, examStr, plan.DocURL), nil
}

func (s *PlansService) CreatePlan(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	title, _ := params["title"].(string)
	if strings.TrimSpace(title) == "" {
		title = "Exam Study Plan"
	}
	examDateStr, _ := params["exam_date"].(string)
	examDate, err := parsePlanDate(examDateStr)
	if err != nil {
		return "", fmt.Errorf("plans create_plan failed: invalid exam_date %q: %w", examDateStr, err)
	}

	payload := parsePlanPayload(params)
	if len(payload.Subjects) == 0 {
		return "", fmt.Errorf("plans create_plan failed: subjects array is required")
	}

	fullDocText := BuildStudyPlanText(title, payload, time.Now().In(sentinel.LocIST), examDate)

	if s.docs == nil || s.getToken == nil {
		return "", fmt.Errorf("plans create_plan failed: Google Docs service not configured")
	}
	token, err := s.getToken(ctx, userID)
	if err != nil {
		return "", fmt.Errorf("plans create_plan failed: %w", err)
	}
	if token == "" {
		return "", fmt.Errorf("google account not connected or token expired")
	}

	docID, docURL, err := s.createAndPopulateDoc(ctx, token, title, fullDocText)
	if err != nil {
		return "", fmt.Errorf("plans create_plan failed: %w", err)
	}

	planBytes, _ := json.Marshal(payload)
	plan := &store.StudyPlan{
		UserID:   userID,
		Title:    title,
		ExamDate: &examDate,
		PlanJSON: string(planBytes),
		DocID:    docID,
		DocURL:   docURL,
		Status:   "ACTIVE",
	}
	if err := s.store.SaveStudyPlan(ctx, plan); err != nil {
		return "", fmt.Errorf("plans save failed after creating Doc %s: %w", docURL, err)
	}

	daysLeft := int(examDate.Sub(truncateISTDay(time.Now().In(sentinel.LocIST))).Hours() / 24)
	if daysLeft < 1 {
		daysLeft = 1
	}
	return fmt.Sprintf("Study plan '%s' created (%d days until %s, %d subject(s), 2 recall blocks/day).\nGoogle Doc Link: %s",
		title, daysLeft, examDate.Format("Jan 02, 2006"), len(payload.Subjects), docURL), nil
}

func (s *PlansService) AppendPastPaper(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	plan, err := s.store.GetActiveStudyPlan(ctx, userID)
	if err != nil {
		return "", fmt.Errorf("plans append_past_paper failed: %w", err)
	}
	if plan == nil {
		return "", fmt.Errorf("no active study plan found — send your syllabus first to build a plan")
	}

	var payload PlanPayload
	if plan.PlanJSON != "" {
		_ = json.Unmarshal([]byte(plan.PlanJSON), &payload)
	}

	var newPatterns []string
	if arr, ok := params["patterns"].([]interface{}); ok {
		for _, p := range arr {
			if str, ok := p.(string); ok && strings.TrimSpace(str) != "" {
				newPatterns = append(newPatterns, strings.TrimSpace(str))
			}
		}
	} else if arr, ok := params["patterns"].([]string); ok {
		for _, str := range arr {
			if strings.TrimSpace(str) != "" {
				newPatterns = append(newPatterns, strings.TrimSpace(str))
			}
		}
	} else if str, ok := params["patterns"].(string); ok && strings.TrimSpace(str) != "" {
		newPatterns = append(newPatterns, strings.TrimSpace(str))
	} else if str, ok := params["summary"].(string); ok && strings.TrimSpace(str) != "" {
		newPatterns = append(newPatterns, strings.TrimSpace(str))
	}

	if len(newPatterns) == 0 {
		return "", fmt.Errorf("plans append_past_paper failed: patterns text or array is required")
	}

	payload.PastPaperPatterns = append(payload.PastPaperPatterns, newPatterns...)
	examDate := time.Now().In(sentinel.LocIST).Add(7 * 24 * time.Hour)
	if plan.ExamDate != nil && !plan.ExamDate.IsZero() {
		examDate = *plan.ExamDate
	}

	fullDocText := BuildStudyPlanText(plan.Title, payload, time.Now().In(sentinel.LocIST), examDate)
	if err := s.updateExistingDoc(ctx, userID, plan.DocID, fullDocText); err != nil {
		return "", fmt.Errorf("plans append_past_paper doc update failed: %w", err)
	}

	updatedBytes, _ := json.Marshal(payload)
	plan.PlanJSON = string(updatedBytes)
	if err := s.store.SaveStudyPlan(ctx, plan); err != nil {
		return "", fmt.Errorf("plans append_past_paper db save failed: %w", err)
	}

	return fmt.Sprintf("Added %d past paper pattern(s) to your plan.\nUpdated Google Doc: %s", len(newPatterns), plan.DocURL), nil
}

func (s *PlansService) UpdateExamDate(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	plan, err := s.store.GetActiveStudyPlan(ctx, userID)
	if err != nil {
		return "", fmt.Errorf("plans update_exam_date failed: %w", err)
	}
	if plan == nil {
		return "", fmt.Errorf("no active study plan found to update")
	}

	newDateStr, _ := params["new_date"].(string)
	if newDateStr == "" {
		newDateStr, _ = params["exam_date"].(string)
	}
	newDate, err := parsePlanDate(newDateStr)
	if err != nil {
		return "", fmt.Errorf("plans update_exam_date failed: invalid date %q: %w", newDateStr, err)
	}

	subjectKw, _ := params["subject"].(string)

	var payload PlanPayload
	if plan.PlanJSON != "" {
		_ = json.Unmarshal([]byte(plan.PlanJSON), &payload)
	}
	if subjectKw != "" {
		lowerSubj := strings.ToLower(strings.TrimSpace(subjectKw))
		for i := range payload.Subjects {
			if strings.Contains(strings.ToLower(payload.Subjects[i].Name), lowerSubj) ||
				strings.Contains(strings.ToLower(payload.Subjects[i].Code), lowerSubj) {
				payload.Subjects[i].ExamDate = newDate.Format("2006-01-02")
			}
		}
	}

	plan.ExamDate = &newDate
	updatedBytes, _ := json.Marshal(payload)
	plan.PlanJSON = string(updatedBytes)

	fullDocText := BuildStudyPlanText(plan.Title, payload, time.Now().In(sentinel.LocIST), newDate)
	if err := s.updateExistingDoc(ctx, userID, plan.DocID, fullDocText); err != nil {
		return "", fmt.Errorf("plans update_exam_date doc update failed: %w", err)
	}

	if err := s.store.SaveStudyPlan(ctx, plan); err != nil {
		return "", fmt.Errorf("plans update_exam_date db save failed: %w", err)
	}

	movedTasks := 0
	if subjectKw != "" {
		movedTasks, _ = s.store.UpdateScheduledTaskDueByKeyword(ctx, userID, subjectKw, time.Date(newDate.Year(), newDate.Month(), newDate.Day(), 9, 0, 0, 0, sentinel.LocIST))
		if comms, err := s.store.ListCommitments(ctx, userID); err == nil {
			for _, c := range comms {
				if strings.Contains(strings.ToLower(c.Summary), strings.ToLower(strings.TrimSpace(subjectKw))) {
					c.DueAt = time.Date(newDate.Year(), newDate.Month(), newDate.Day(), 9, 0, 0, 0, sentinel.LocIST)
					c.NextNagAt = c.DueAt
					_ = s.store.UpdateCommitment(ctx, c)
					movedTasks++
				}
			}
		}
	}

	return fmt.Sprintf("Updated your plan (new date: %s, shifted %d reminder(s)): %s",
		newDate.Format("Jan 02, 2006"), movedTasks, plan.DocURL), nil
}

func (s *PlansService) createAndPopulateDoc(ctx context.Context, token, title, text string) (docID string, docURL string, err error) {
	payload := map[string]interface{}{"title": title}
	body, _ := json.Marshal(payload)
	reqURL := fmt.Sprintf("%s/documents", s.docs.baseURL)
	data, err := DoGoogleRequest(ctx, s.docs.client, http.MethodPost, reqURL, token, body)
	if err != nil {
		return "", "", fmt.Errorf("docs create failed: %w", err)
	}
	var resp struct {
		DocumentID string `json:"documentId"`
	}
	if err := json.Unmarshal(data, &resp); err != nil || strings.TrimSpace(resp.DocumentID) == "" {
		return "", "", fmt.Errorf("docs create returned no documentId")
	}
	docID = strings.TrimSpace(resp.DocumentID)
	docURL, err = s.docs.InsertTextAtStart(ctx, token, docID, text)
	if err != nil {
		return "", "", err
	}
	return docID, docURL, nil
}

func (s *PlansService) updateExistingDoc(ctx context.Context, userID, docID, newText string) error {
	if strings.TrimSpace(docID) == "" {
		return fmt.Errorf("missing doc_id on existing plan")
	}
	if s.docs == nil || s.getToken == nil {
		return fmt.Errorf("Google Docs service not configured")
	}
	token, err := s.getToken(ctx, userID)
	if err != nil {
		return err
	}
	if token == "" {
		return fmt.Errorf("google account not connected or token expired")
	}
	_, err = s.docs.ReplaceAllContent(ctx, token, docID, newText)
	return err
}

func parsePlanPayload(params map[string]interface{}) PlanPayload {
	var payload PlanPayload
	if rawJSON, ok := params["plan_json"].(string); ok && strings.TrimSpace(rawJSON) != "" {
		_ = json.Unmarshal([]byte(rawJSON), &payload)
	}
	if rawExt, ok := params["raw_extraction"].(string); ok && rawExt != "" {
		payload.RawExtraction = rawExt
	}
	if len(payload.Subjects) == 0 && params["subjects"] != nil {
		b, err := json.Marshal(params["subjects"])
		if err == nil {
			_ = json.Unmarshal(b, &payload.Subjects)
		}
	}
	return payload
}

func parsePlanDate(s string) (time.Time, error) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return time.Time{}, fmt.Errorf("empty date")
	}
	layouts := []string{
		"2006-01-02",
		time.RFC3339,
		"Jan 2, 2006",
		"Jan 2 2006",
		"2 Jan 2006",
		"Jan 2",
		"2 Jan",
	}
	nowIST := time.Now().In(sentinel.LocIST)
	for _, l := range layouts {
		if t, err := time.ParseInLocation(l, trimmed, sentinel.LocIST); err == nil {
			if l == "Jan 2" || l == "2 Jan" {
				t = time.Date(nowIST.Year(), t.Month(), t.Day(), 9, 0, 0, 0, sentinel.LocIST)
				if t.Before(truncateISTDay(nowIST)) {
					t = t.AddDate(1, 0, 0)
				}
			}
			return truncateISTDay(t), nil
		}
	}
	return parseDateTime(trimmed)
}

func truncateISTDay(t time.Time) time.Time {
	ti := t.In(sentinel.LocIST)
	return time.Date(ti.Year(), ti.Month(), ti.Day(), 0, 0, 0, 0, sentinel.LocIST)
}

// BuildStudyPlanText generates a structured day-by-day study plan with heaviest units first,
// 2 recall blocks/day, a buffer day, a light revision day, an exam-morning checklist,
// and an optional Past Paper Patterns section.
func BuildStudyPlanText(title string, payload PlanPayload, today, examDate time.Time) string {
	startDay := truncateISTDay(today)
	endDay := truncateISTDay(examDate)
	totalDays := int(endDay.Sub(startDay).Hours() / 24)
	if totalDays < 1 {
		totalDays = 1
	}

	type weightedUnit struct {
		Subject string
		Code    string
		Unit    string
		Topics  []string
		Weight  int
	}
	var units []weightedUnit
	for _, subj := range payload.Subjects {
		label := subj.Name
		if subj.Code != "" {
			label = subj.Code + " - " + subj.Name
		}
		for _, u := range subj.Units {
			w := len(u.Topics)
			if w == 0 {
				w = 1
			}
			units = append(units, weightedUnit{
				Subject: label,
				Code:    subj.Code,
				Unit:    u.Unit,
				Topics:  u.Topics,
				Weight:  w,
			})
		}
	}
	// Heaviest units first
	sort.SliceStable(units, func(i, j int) bool {
		return units[i].Weight > units[j].Weight
	})

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("%s\n", title))
	sb.WriteString(fmt.Sprintf("Target Exam Date: %s\n", endDay.Format("Mon, 02 Jan 2006")))
	sb.WriteString(fmt.Sprintf("Generated: %s IST\n\n", startDay.Format("02 Jan 2006")))

	sb.WriteString("SUBJECTS OVERVIEW\n")
	for _, subj := range payload.Subjects {
		sb.WriteString(fmt.Sprintf("- %s (%d unit(s))\n", strings.TrimSpace(subj.Code+" "+subj.Name), len(subj.Units)))
		if subj.ExamDate != "" {
			sb.WriteString(fmt.Sprintf("  Exam Date: %s\n", subj.ExamDate))
		}
	}
	sb.WriteString("\nDAY-BY-DAY STUDY SCHEDULE (2 Active-Recall Blocks/Day)\n")

	// Reserve last 2 days before exam for Buffer Day (totalDays-2) and Light Revision Day (totalDays-1) when totalDays >= 3
	studyDays := totalDays
	hasBuffer := false
	hasLightRev := false
	if totalDays >= 3 {
		hasBuffer = true
		hasLightRev = true
		studyDays = totalDays - 2
	} else if totalDays == 2 {
		hasLightRev = true
		studyDays = 1
	}

	unitIdx := 0
	for d := 0; d < studyDays; d++ {
		dayDate := startDay.AddDate(0, 0, d)
		sb.WriteString(fmt.Sprintf("\nDay %d (%s):\n", d+1, dayDate.Format("Mon, 02 Jan")))
		for block := 1; block <= 2; block++ {
			if len(units) > 0 {
				u := units[unitIdx%len(units)]
				unitIdx++
				topicSummary := strings.Join(u.Topics, ", ")
				if topicSummary == "" {
					topicSummary = u.Unit
				}
				sb.WriteString(fmt.Sprintf("  Block %d: [%s] %s — %s\n", block, u.Subject, u.Unit, topicSummary))
				sb.WriteString("    -> Recall Task: Close your book/notes and write the core definitions, steps, or derivations from memory.\n")
			} else {
				sb.WriteString(fmt.Sprintf("  Block %d: Core concept drill + active recall (close book, write from memory).\n", block))
			}
		}
	}

	if hasBuffer {
		bufDay := startDay.AddDate(0, 0, studyDays)
		sb.WriteString(fmt.Sprintf("\nBuffer & Catch-Up Day (%s):\n", bufDay.Format("Mon, 02 Jan")))
		sb.WriteString("  Block 1: Revisit weakest units & unfinished topics.\n")
		sb.WriteString("  Block 2: Timed past-paper practice + blind recall check.\n")
	}

	if hasLightRev {
		revDay := endDay.AddDate(0, 0, -1)
		sb.WriteString(fmt.Sprintf("\nLight Revision Day (%s):\n", revDay.Format("Mon, 02 Jan")))
		sb.WriteString("  Block 1: High-level formula & keyword sheet skim (no heavy new topics).\n")
		sb.WriteString("  Block 2: Quick 15-min recall quiz + pack essentials & sleep early.\n")
	}

	sb.WriteString(fmt.Sprintf("\nEXAM-MORNING CHECKLIST (%s)\n", endDay.Format("Mon, 02 Jan")))
	sb.WriteString("- [ ] College ID card + Admit Card / Hall Ticket\n")
	sb.WriteString("- [ ] 2 working pens, pencil, scale, calculator (if allowed)\n")
	sb.WriteString("- [ ] Water bottle + light breakfast\n")
	sb.WriteString("- [ ] 20-minute quick recall skim of key formulas/theorems (no panic cramming)\n")

	if len(payload.PastPaperPatterns) > 0 {
		sb.WriteString("\nPAST PAPER PATTERNS & HIGH-YIELD TOPICS\n")
		for _, p := range payload.PastPaperPatterns {
			sb.WriteString(fmt.Sprintf("- %s\n", p))
		}
	}

	return sb.String()
}
