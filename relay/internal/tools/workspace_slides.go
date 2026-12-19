package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// SlidesService provides compact Google Slides v1 meta-tool capabilities.
// Actions: read, create*, add_slide*, batch_update*
type SlidesService struct {
	client  *http.Client
	baseURL string
}

func NewSlidesService(client *http.Client, baseURL string) *SlidesService {
	if baseURL == "" {
		baseURL = "https://slides.googleapis.com/v1/presentations"
	}
	return &SlidesService{client: client, baseURL: strings.TrimRight(baseURL, "/")}
}

func (s *SlidesService) Execute(ctx context.Context, token string, params map[string]interface{}) (string, error) {
	action, _ := params["action"].(string)
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "read", "get", "open":
		presID, _ := params["presentation_id"].(string)
		return s.Read(ctx, token, presID)
	case "create":
		title, _ := params["title"].(string)
		slideTitle, _ := params["slide_title"].(string)
		body, _ := params["body"].(string)
		if strings.TrimSpace(body) == "" {
			body, _ = params["content"].(string)
		}
		res, err := s.Create(ctx, token, title)
		if err != nil {
			return "", err
		}
		presID := extractPresentationIDFromResult(res)
		if presID != "" && (strings.TrimSpace(slideTitle) != "" || strings.TrimSpace(body) != "") {
			if _, addErr := s.AddSlide(ctx, token, presID, slideTitle, body); addErr != nil {
				return res + fmt.Sprintf("\n(Note: created deck, but initial slide insert failed: %v)", addErr), nil
			}
			return res + "\nAdded initial slide.", nil
		}
		return res, nil
	case "add_slide", "create_slide", "insert_slide", "new_slide":
		presID, _ := params["presentation_id"].(string)
		title, _ := params["title"].(string)
		if strings.TrimSpace(title) == "" {
			title, _ = params["slide_title"].(string)
		}
		body, _ := params["body"].(string)
		if strings.TrimSpace(body) == "" {
			body, _ = params["content"].(string)
		}
		return s.AddSlide(ctx, token, presID, title, body)
	case "batch_update":
		presID, _ := params["presentation_id"].(string)
		var reqs []map[string]interface{}
		if typedReqs, ok := params["requests"].([]map[string]interface{}); ok {
			reqs = typedReqs
		} else if rawReqs, ok := params["requests"].([]interface{}); ok {
			for _, item := range rawReqs {
				if m, ok := item.(map[string]interface{}); ok {
					reqs = append(reqs, m)
				}
			}
		}
		return s.BatchUpdate(ctx, token, presID, reqs)
	default:
		return "", fmt.Errorf("unsupported slides action: %s", action)
	}
}

func extractPresentationIDFromResult(res string) string {
	for _, line := range strings.Split(res, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "ID:") {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, "ID:"))
		}
	}
	return ""
}

type slidesTextContent struct {
	TextElements []struct {
		TextRun *struct {
			Content string `json:"content"`
		} `json:"textRun"`
		AutoText *struct {
			Content string `json:"content"`
		} `json:"autoText"`
	} `json:"textElements"`
}

type slidesPageElement struct {
	Shape *struct {
		Text *slidesTextContent `json:"text"`
	} `json:"shape"`
	Table *struct {
		TableRows []struct {
			TableCells []struct {
				Text *slidesTextContent `json:"text"`
			} `json:"tableCells"`
		} `json:"tableRows"`
	} `json:"table"`
	ElementGroup *struct {
		Children []slidesPageElement `json:"children"`
	} `json:"elementGroup"`
}

func extractSlidesTextContent(tc *slidesTextContent) string {
	if tc == nil {
		return ""
	}
	var sb strings.Builder
	for _, te := range tc.TextElements {
		if te.TextRun != nil {
			sb.WriteString(te.TextRun.Content)
		}
		if te.AutoText != nil {
			sb.WriteString(te.AutoText.Content)
		}
	}
	return sb.String()
}

func appendSlidesPageElements(sb *strings.Builder, elems []slidesPageElement) {
	for _, el := range elems {
		if el.Shape != nil && el.Shape.Text != nil {
			if txt := strings.TrimSpace(extractSlidesTextContent(el.Shape.Text)); txt != "" {
				sb.WriteString(txt + "\n")
			}
		}
		if el.Table != nil {
			for _, row := range el.Table.TableRows {
				var cells []string
				for _, cell := range row.TableCells {
					cells = append(cells, strings.TrimSpace(extractSlidesTextContent(cell.Text)))
				}
				if rowText := strings.TrimSpace(strings.Join(cells, " | ")); rowText != "" {
					sb.WriteString(rowText + "\n")
				}
			}
		}
		if el.ElementGroup != nil && len(el.ElementGroup.Children) > 0 {
			appendSlidesPageElements(sb, el.ElementGroup.Children)
		}
	}
}

func (s *SlidesService) Read(ctx context.Context, token, presID string) (string, error) {
	if presID == "" {
		return "", fmt.Errorf("presentation_id required")
	}

	reqURL := fmt.Sprintf("%s/%s", s.baseURL, url.PathEscape(presID))
	data, err := DoGoogleRequest(ctx, s.client, http.MethodGet, reqURL, token, nil)
	if err != nil {
		return "", err
	}

	var pres struct {
		Title  string `json:"title"`
		Slides []struct {
			ObjectID        string              `json:"objectId"`
			PageElements    []slidesPageElement `json:"pageElements"`
			SlideProperties *struct {
				NotesPage *struct {
					PageElements []slidesPageElement `json:"pageElements"`
				} `json:"notesPage"`
			} `json:"slideProperties"`
		} `json:"slides"`
	}
	if err := json.Unmarshal(data, &pres); err != nil {
		return string(data), nil
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Presentation: %s (ID: %s)\nTotal Slides: %d\nLink: https://docs.google.com/presentation/d/%s/edit",
		pres.Title, presID, len(pres.Slides), presID))

	for i, slide := range pres.Slides {
		var slideSb strings.Builder
		appendSlidesPageElements(&slideSb, slide.PageElements)
		if slide.SlideProperties != nil && slide.SlideProperties.NotesPage != nil {
			var notesSb strings.Builder
			appendSlidesPageElements(&notesSb, slide.SlideProperties.NotesPage.PageElements)
			if notes := strings.TrimSpace(notesSb.String()); notes != "" {
				slideSb.WriteString("Notes: " + notes + "\n")
			}
		}
		if content := strings.TrimSpace(slideSb.String()); content != "" {
			sb.WriteString(fmt.Sprintf("\n\nSlide %d:\n%s", i+1, content))
		}
	}

	return strings.TrimSpace(sb.String()), nil
}

func (s *SlidesService) Create(ctx context.Context, token, title string) (string, error) {
	if title == "" {
		title = "Untitled Presentation"
	}

	payload := map[string]interface{}{"title": title}
	body, _ := json.Marshal(payload)
	reqURL := s.baseURL

	data, err := DoGoogleRequest(ctx, s.client, http.MethodPost, reqURL, token, body)
	if err != nil {
		return "", fmt.Errorf("slides create failed: %w", err)
	}

	var resp struct {
		PresentationID string `json:"presentationId"`
		Title          string `json:"title"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return "", fmt.Errorf("slides create parse failed: %w", err)
	}
	if strings.TrimSpace(resp.PresentationID) == "" {
		return "", fmt.Errorf("slides create failed: API returned empty presentationId")
	}

	return fmt.Sprintf("Google Slides presentation '%s' created successfully.\nID: %s\nLink: https://docs.google.com/presentation/d/%s/edit",
		resp.Title, resp.PresentationID, resp.PresentationID), nil
}

func (s *SlidesService) BatchUpdate(ctx context.Context, token, presID string, requests []map[string]interface{}) (string, error) {
	if presID == "" || len(requests) == 0 {
		return "", fmt.Errorf("presentation_id and requests required")
	}

	payload := map[string]interface{}{"requests": requests}
	body, _ := json.Marshal(payload)
	reqURL := fmt.Sprintf("%s/%s:batchUpdate", s.baseURL, url.PathEscape(presID))

	_, err := DoGoogleRequest(ctx, s.client, http.MethodPost, reqURL, token, body)
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("Applied %d updates to presentation %s.", len(requests), presID), nil
}

// AddSlide appends a TITLE_AND_BODY slide with populated title and body text in a single Slides batchUpdate call.
func (s *SlidesService) AddSlide(ctx context.Context, token, presID, title, body string) (string, error) {
	if strings.TrimSpace(presID) == "" {
		return "", fmt.Errorf("presentation_id is required")
	}
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	slideID := "slide_" + suffix
	titleBoxID := "title_" + suffix
	bodyBoxID := "body_" + suffix

	reqs := []map[string]interface{}{
		{
			"createSlide": map[string]interface{}{
				"objectId": slideID,
				"slideLayoutReference": map[string]interface{}{
					"predefinedLayout": "TITLE_AND_BODY",
				},
				"placeholderIdMappings": []map[string]interface{}{
					{
						"layoutPlaceholder": map[string]interface{}{"type": "TITLE", "index": 0},
						"objectId":          titleBoxID,
					},
					{
						"layoutPlaceholder": map[string]interface{}{"type": "BODY", "index": 0},
						"objectId":          bodyBoxID,
					},
				},
			},
		},
	}
	if strings.TrimSpace(title) != "" {
		reqs = append(reqs, map[string]interface{}{
			"insertText": map[string]interface{}{
				"objectId":       titleBoxID,
				"insertionIndex": 0,
				"text":           title,
			},
		})
	}
	if strings.TrimSpace(body) != "" {
		reqs = append(reqs, map[string]interface{}{
			"insertText": map[string]interface{}{
				"objectId":       bodyBoxID,
				"insertionIndex": 0,
				"text":           body,
			},
		})
	}
	if _, err := s.BatchUpdate(ctx, token, presID, reqs); err != nil {
		return "", err
	}
	return fmt.Sprintf("Added slide '%s' to presentation %s.\nLink: https://docs.google.com/presentation/d/%s/edit",
		strings.TrimSpace(title), presID, presID), nil
}
