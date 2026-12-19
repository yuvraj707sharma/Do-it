package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// DocsService provides compact Google Docs v1 meta-tool capabilities.
// Actions: read, create*, append_text*, replace_text*
type DocsService struct {
	client  *http.Client
	baseURL string
}

func NewDocsService(client *http.Client, baseURL string) *DocsService {
	if baseURL == "" {
		baseURL = "https://docs.googleapis.com/v1"
	}
	return &DocsService{client: client, baseURL: strings.TrimRight(baseURL, "/")}
}

func (s *DocsService) Execute(ctx context.Context, token string, params map[string]interface{}) (string, error) {
	action, _ := params["action"].(string)
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "read":
		docID, _ := params["document_id"].(string)
		return s.Read(ctx, token, docID)
	case "create":
		title, _ := params["title"].(string)
		text, _ := params["text"].(string)
		if text == "" {
			text, _ = params["content"].(string)
		}
		return s.CreateWithText(ctx, token, title, text)
	case "append_text":
		docID, _ := params["document_id"].(string)
		text, _ := params["text"].(string)
		return s.AppendText(ctx, token, docID, text)
	case "replace_text":
		docID, _ := params["document_id"].(string)
		target, _ := params["target"].(string)
		replacement, _ := params["replacement"].(string)
		return s.ReplaceText(ctx, token, docID, target, replacement)
	default:
		return "", fmt.Errorf("unsupported docs action: %s", action)
	}
}

type docStructuralElement struct {
	Paragraph *struct {
		Elements []struct {
			TextRun *struct {
				Content string `json:"content"`
			} `json:"textRun"`
		} `json:"elements"`
	} `json:"paragraph"`
	Table *struct {
		TableRows []struct {
			TableCells []struct {
				Content []docStructuralElement `json:"content"`
			} `json:"tableCells"`
		} `json:"tableRows"`
	} `json:"table"`
	TableOfContents *struct {
		Content []docStructuralElement `json:"content"`
	} `json:"tableOfContents"`
}

func appendDocStructuralElements(sb *strings.Builder, elems []docStructuralElement) {
	for _, c := range elems {
		if c.Paragraph != nil {
			for _, elem := range c.Paragraph.Elements {
				if elem.TextRun != nil {
					sb.WriteString(elem.TextRun.Content)
				}
			}
		}
		if c.Table != nil {
			for _, row := range c.Table.TableRows {
				var cellTexts []string
				for _, cell := range row.TableCells {
					var cellSb strings.Builder
					appendDocStructuralElements(&cellSb, cell.Content)
					cellTexts = append(cellTexts, strings.TrimSpace(cellSb.String()))
				}
				sb.WriteString(strings.Join(cellTexts, " | ") + "\n")
			}
		}
		if c.TableOfContents != nil {
			appendDocStructuralElements(sb, c.TableOfContents.Content)
		}
	}
}

func (s *DocsService) Read(ctx context.Context, token, docID string) (string, error) {
	if docID == "" {
		return "", fmt.Errorf("document_id required")
	}

	reqURL := fmt.Sprintf("%s/documents/%s", s.baseURL, url.PathEscape(docID))
	data, err := DoGoogleRequest(ctx, s.client, http.MethodGet, reqURL, token, nil)
	if err != nil {
		return "", err
	}

	var doc struct {
		Title string `json:"title"`
		Body  struct {
			Content []docStructuralElement `json:"content"`
		} `json:"body"`
	}

	if err := json.Unmarshal(data, &doc); err != nil {
		return string(data), nil
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Document: %s (ID: %s)\n\n", doc.Title, docID))
	appendDocStructuralElements(&sb, doc.Body.Content)

	return strings.TrimSpace(sb.String()), nil
}

func (s *DocsService) Create(ctx context.Context, token, title string) (string, error) {
	return s.CreateWithText(ctx, token, title, "")
}

func (s *DocsService) CreateWithText(ctx context.Context, token, title, text string) (string, error) {
	if title == "" {
		title = "Untitled Document"
	}

	payload := map[string]interface{}{"title": title}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("docs create marshal failed: %w", err)
	}
	reqURL := fmt.Sprintf("%s/documents", s.baseURL)

	data, err := DoGoogleRequest(ctx, s.client, http.MethodPost, reqURL, token, body)
	if err != nil {
		return "", fmt.Errorf("docs create failed: %w", err)
	}

	var resp struct {
		DocumentID string `json:"documentId"`
		Title      string `json:"title"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return "", fmt.Errorf("docs create parse failed: %w", err)
	}
	if strings.TrimSpace(resp.DocumentID) == "" {
		return "", fmt.Errorf("docs create failed: API returned empty documentId")
	}

	docURL := fmt.Sprintf("https://docs.google.com/document/d/%s/edit", resp.DocumentID)

	if strings.TrimSpace(text) != "" {
		if _, err := s.InsertTextAtStart(ctx, token, resp.DocumentID, text); err != nil {
			return "", fmt.Errorf("docs populate failed for %s (%s): %w", docURL, resp.DocumentID, err)
		}
		return fmt.Sprintf("Google Doc '%s' created and populated (ID: %s).\nLink: %s", title, resp.DocumentID, docURL), nil
	}

	return fmt.Sprintf("Google Doc created EMPTY: %s (ID: %s) — no text provided. Send me the content and I will add it.", docURL, resp.DocumentID), nil
}

func (s *DocsService) InsertTextAtStart(ctx context.Context, token, docID, text string) (string, error) {
	if docID == "" || text == "" {
		return "", fmt.Errorf("document_id and text required")
	}
	plainText, styleReqs := buildGoogleDocsRichBatch(text, 1)
	requests := make([]map[string]interface{}, 0, 1+len(styleReqs))
	requests = append(requests, map[string]interface{}{
		"insertText": map[string]interface{}{
			"location": map[string]interface{}{"index": 1},
			"text":     plainText,
		},
	})
	requests = append(requests, styleReqs...)
	payload := map[string]interface{}{"requests": requests}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("docs insertText marshal failed: %w", err)
	}
	reqURL := fmt.Sprintf("%s/documents/%s:batchUpdate", s.baseURL, url.PathEscape(docID))
	if _, err := DoGoogleRequest(ctx, s.client, http.MethodPost, reqURL, token, body); err != nil {
		return "", fmt.Errorf("docs insertText failed: %w", err)
	}
	return fmt.Sprintf("https://docs.google.com/document/d/%s/edit", docID), nil
}

// ReplaceAllContent replaces the entire body text of an existing Google Doc (used when updating plans).
func (s *DocsService) ReplaceAllContent(ctx context.Context, token, docID, newText string) (string, error) {
	if docID == "" || strings.TrimSpace(newText) == "" {
		return "", fmt.Errorf("document_id and text required")
	}
	endIndex := s.fetchDocEndIndex(ctx, token, docID)

	plainText, styleReqs := buildGoogleDocsRichBatch(newText, 1)
	var requests []map[string]interface{}
	if endIndex > 2 {
		requests = append(requests, map[string]interface{}{
			"deleteContentRange": map[string]interface{}{
				"range": map[string]interface{}{
					"startIndex": 1,
					"endIndex":   endIndex - 1,
				},
			},
		})
	}
	requests = append(requests, map[string]interface{}{
		"insertText": map[string]interface{}{
			"location": map[string]interface{}{"index": 1},
			"text":     plainText,
		},
	})
	requests = append(requests, styleReqs...)
	body, _ := json.Marshal(map[string]interface{}{"requests": requests})
	batchURL := fmt.Sprintf("%s/documents/%s:batchUpdate", s.baseURL, url.PathEscape(docID))
	if _, err := DoGoogleRequest(ctx, s.client, http.MethodPost, batchURL, token, body); err != nil {
		return "", fmt.Errorf("docs update content failed: %w", err)
	}
	return fmt.Sprintf("https://docs.google.com/document/d/%s/edit", docID), nil
}

func (s *DocsService) fetchDocEndIndex(ctx context.Context, token, docID string) int {
	getURL := fmt.Sprintf("%s/documents/%s", s.baseURL, url.PathEscape(docID))
	data, err := DoGoogleRequest(ctx, s.client, http.MethodGet, getURL, token, nil)
	if err != nil {
		return 1
	}
	var doc struct {
		Body struct {
			Content []struct {
				EndIndex int `json:"endIndex"`
			} `json:"content"`
		} `json:"body"`
	}
	endIndex := 1
	if json.Unmarshal(data, &doc) == nil {
		for _, c := range doc.Body.Content {
			if c.EndIndex > endIndex {
				endIndex = c.EndIndex
			}
		}
	}
	return endIndex
}

func (s *DocsService) AppendText(ctx context.Context, token, docID, text string) (string, error) {
	if docID == "" || text == "" {
		return "", fmt.Errorf("document_id and text required")
	}

	endIndex := s.fetchDocEndIndex(ctx, token, docID)
	var requests []map[string]interface{}
	if endIndex >= 2 {
		insertAt := endIndex - 1
		plainText, styleReqs := buildGoogleDocsRichBatch(text, insertAt)
		requests = append(requests, map[string]interface{}{
			"insertText": map[string]interface{}{
				"location": map[string]interface{}{"index": insertAt},
				"text":     plainText,
			},
		})
		requests = append(requests, styleReqs...)
	} else {
		plainText, _ := buildGoogleDocsRichBatch(text, 1)
		requests = append(requests, map[string]interface{}{
			"insertText": map[string]interface{}{
				"endOfSegmentLocation": map[string]interface{}{},
				"text":                 plainText,
			},
		})
	}
	payload := map[string]interface{}{"requests": requests}
	body, _ := json.Marshal(payload)
	reqURL := fmt.Sprintf("%s/documents/%s:batchUpdate", s.baseURL, url.PathEscape(docID))

	_, err := DoGoogleRequest(ctx, s.client, http.MethodPost, reqURL, token, body)
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("Successfully appended text to document %s.", docID), nil
}

func (s *DocsService) ReplaceText(ctx context.Context, token, docID, target, replacement string) (string, error) {
	if docID == "" || target == "" {
		return "", fmt.Errorf("document_id and target required")
	}

	payload := map[string]interface{}{
		"requests": []map[string]interface{}{
			{
				"replaceAllText": map[string]interface{}{
					"containsText": map[string]interface{}{
						"text":      target,
						"matchCase": true,
					},
					"replaceText": replacement,
				},
			},
		},
	}
	body, _ := json.Marshal(payload)
	reqURL := fmt.Sprintf("%s/documents/%s:batchUpdate", s.baseURL, url.PathEscape(docID))

	_, err := DoGoogleRequest(ctx, s.client, http.MethodPost, reqURL, token, body)
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("Successfully replaced occurrences of '%s' in document %s.", target, docID), nil
}

type docInlineSpan struct {
	start  int
	end    int
	bold   bool
	italic bool
	code   bool
}

func utf16Len(s string) int {
	return len(utf16.Encode([]rune(s)))
}

// buildGoogleDocsRichBatch converts structured Markdown (# headings, > callouts,
// --- dividers, -/1. lists, **bold**, *italic*, `code`) into plain text + Google Docs
// batchUpdate paragraph, list, typography, and inline formatting requests using UTF-16 indices.
func buildGoogleDocsRichBatch(rawText string, baseIndex int) (string, []map[string]interface{}) {
	norm := strings.ReplaceAll(rawText, "\r\n", "\n")
	norm = strings.ReplaceAll(norm, "\r", "\n")
	lines := strings.Split(norm, "\n")

	var out strings.Builder
	var styleReqs []map[string]interface{}
	cursor := baseIndex

	type listRun struct {
		start  int
		end    int
		preset string
	}
	var activeList *listRun
	flushList := func() {
		if activeList != nil && activeList.end > activeList.start {
			styleReqs = append(styleReqs, map[string]interface{}{
				"createParagraphBullets": map[string]interface{}{
					"range":        map[string]interface{}{"startIndex": activeList.start, "endIndex": activeList.end},
					"bulletPreset": activeList.preset,
				},
			})
		}
		activeList = nil
	}

	for i, line := range lines {
		if i == len(lines)-1 && line == "" && out.Len() > 0 {
			break
		}
		trimmed := strings.TrimSpace(line)
		paraType := "NORMAL_TEXT"
		isDivider := false
		isQuote := false
		bulletPreset := ""
		contentRaw := line

		switch {
		case trimmed == "---" || trimmed == "***" || trimmed == "___":
			flushList()
			isDivider = true
			contentRaw = ""
		case strings.HasPrefix(trimmed, "### "):
			flushList()
			paraType = "HEADING_3"
			contentRaw = strings.TrimSpace(strings.TrimPrefix(trimmed, "### "))
		case strings.HasPrefix(trimmed, "## "):
			flushList()
			paraType = "HEADING_2"
			contentRaw = strings.TrimSpace(strings.TrimPrefix(trimmed, "## "))
		case strings.HasPrefix(trimmed, "# "):
			flushList()
			paraType = "HEADING_1"
			contentRaw = strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
		case strings.HasPrefix(trimmed, "> "):
			flushList()
			isQuote = true
			contentRaw = strings.TrimSpace(strings.TrimPrefix(trimmed, "> "))
		case strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || strings.HasPrefix(trimmed, "• "):
			bulletPreset = "BULLET_DISC_CIRCLE_SQUARE"
			for _, pfx := range []string{"- ", "* ", "• "} {
				if strings.HasPrefix(trimmed, pfx) {
					contentRaw = strings.TrimSpace(strings.TrimPrefix(trimmed, pfx))
					break
				}
			}
		default:
			if rest, ok := stripOrderedListPrefix(trimmed); ok {
				bulletPreset = "NUMBERED_DECIMAL_ALPHA_ROMAN"
				contentRaw = rest
			} else {
				flushList()
			}
		}

		cleanLine, spans := parseInlineMarkdown(contentRaw, cursor)
		lineWithNL := cleanLine + "\n"
		paraStart := cursor
		paraEnd := cursor + utf16Len(lineWithNL)
		out.WriteString(lineWithNL)
		cursor = paraEnd

		if bulletPreset != "" {
			if activeList != nil && activeList.preset == bulletPreset && activeList.end == paraStart {
				activeList.end = paraEnd
			} else {
				flushList()
				activeList = &listRun{start: paraStart, end: paraEnd, preset: bulletPreset}
			}
		}

		if isDivider {
			styleReqs = append(styleReqs, map[string]interface{}{
				"updateParagraphStyle": map[string]interface{}{
					"range": map[string]interface{}{"startIndex": paraStart, "endIndex": paraEnd},
					"paragraphStyle": map[string]interface{}{
						"borderBottom": map[string]interface{}{
							"color":     map[string]interface{}{"color": map[string]interface{}{"rgbColor": map[string]interface{}{"red": 0.85, "green": 0.88, "blue": 0.92}}},
							"width":     map[string]interface{}{"magnitude": 1, "unit": "PT"},
							"padding":   map[string]interface{}{"magnitude": 4, "unit": "PT"},
							"dashStyle": "SOLID",
						},
						"spaceAbove": map[string]interface{}{"magnitude": 4, "unit": "PT"},
						"spaceBelow": map[string]interface{}{"magnitude": 8, "unit": "PT"},
					},
					"fields": "borderBottom,spaceAbove,spaceBelow",
				},
			})
			continue
		}

		if paraType != "NORMAL_TEXT" {
			spaceAbove := 12.0
			spaceBelow := 4.0
			fontSize := 13.0
			if paraType == "HEADING_1" {
				spaceAbove = 16.0
				spaceBelow = 6.0
				fontSize = 18.0
			} else if paraType == "HEADING_2" {
				spaceAbove = 14.0
				spaceBelow = 5.0
				fontSize = 14.5
			}
			styleReqs = append(styleReqs, map[string]interface{}{
				"updateParagraphStyle": map[string]interface{}{
					"range": map[string]interface{}{"startIndex": paraStart, "endIndex": paraEnd},
					"paragraphStyle": map[string]interface{}{
						"namedStyleType": paraType,
						"spaceAbove":     map[string]interface{}{"magnitude": spaceAbove, "unit": "PT"},
						"spaceBelow":     map[string]interface{}{"magnitude": spaceBelow, "unit": "PT"},
					},
					"fields": "namedStyleType,spaceAbove,spaceBelow",
				},
			})
			if cleanLen := utf16Len(cleanLine); cleanLen > 0 {
				styleReqs = append(styleReqs, map[string]interface{}{
					"updateTextStyle": map[string]interface{}{
						"range": map[string]interface{}{"startIndex": paraStart, "endIndex": paraStart + cleanLen},
						"textStyle": map[string]interface{}{
							"bold":               true,
							"weightedFontFamily": map[string]interface{}{"fontFamily": "Inter", "weight": 600},
							"fontSize":           map[string]interface{}{"magnitude": fontSize, "unit": "PT"},
							"foregroundColor":    map[string]interface{}{"color": map[string]interface{}{"rgbColor": map[string]interface{}{"red": 0.06, "green": 0.12, "blue": 0.24}}},
						},
						"fields": "bold,weightedFontFamily,fontSize,foregroundColor",
					},
				})
			}
		} else if isQuote {
			styleReqs = append(styleReqs, map[string]interface{}{
				"updateParagraphStyle": map[string]interface{}{
					"range": map[string]interface{}{"startIndex": paraStart, "endIndex": paraEnd},
					"paragraphStyle": map[string]interface{}{
						"indentStart": map[string]interface{}{"magnitude": 14, "unit": "PT"},
						"spaceAbove":  map[string]interface{}{"magnitude": 6, "unit": "PT"},
						"spaceBelow":  map[string]interface{}{"magnitude": 8, "unit": "PT"},
						"lineSpacing": 122,
						"borderLeft": map[string]interface{}{
							"color":     map[string]interface{}{"color": map[string]interface{}{"rgbColor": map[string]interface{}{"red": 0.22, "green": 0.45, "blue": 0.85}}},
							"width":     map[string]interface{}{"magnitude": 3, "unit": "PT"},
							"padding":   map[string]interface{}{"magnitude": 10, "unit": "PT"},
							"dashStyle": "SOLID",
						},
					},
					"fields": "indentStart,spaceAbove,spaceBelow,lineSpacing,borderLeft",
				},
			})
			if cleanLen := utf16Len(cleanLine); cleanLen > 0 {
				styleReqs = append(styleReqs, map[string]interface{}{
					"updateTextStyle": map[string]interface{}{
						"range": map[string]interface{}{"startIndex": paraStart, "endIndex": paraStart + cleanLen},
						"textStyle": map[string]interface{}{
							"weightedFontFamily": map[string]interface{}{"fontFamily": "Inter", "weight": 400},
							"fontSize":           map[string]interface{}{"magnitude": 10.5, "unit": "PT"},
							"foregroundColor":    map[string]interface{}{"color": map[string]interface{}{"rgbColor": map[string]interface{}{"red": 0.20, "green": 0.25, "blue": 0.33}}},
						},
						"fields": "weightedFontFamily,fontSize,foregroundColor",
					},
				})
			}
		} else if trimmed != "" {
			spaceBelow := 6.0
			if bulletPreset != "" {
				spaceBelow = 3.0
			}
			styleReqs = append(styleReqs, map[string]interface{}{
				"updateParagraphStyle": map[string]interface{}{
					"range": map[string]interface{}{"startIndex": paraStart, "endIndex": paraEnd},
					"paragraphStyle": map[string]interface{}{
						"lineSpacing": 120,
						"spaceBelow":  map[string]interface{}{"magnitude": spaceBelow, "unit": "PT"},
					},
					"fields": "lineSpacing,spaceBelow",
				},
			})
			if cleanLen := utf16Len(cleanLine); cleanLen > 0 {
				styleReqs = append(styleReqs, map[string]interface{}{
					"updateTextStyle": map[string]interface{}{
						"range": map[string]interface{}{"startIndex": paraStart, "endIndex": paraStart + cleanLen},
						"textStyle": map[string]interface{}{
							"weightedFontFamily": map[string]interface{}{"fontFamily": "Inter", "weight": 400},
							"fontSize":           map[string]interface{}{"magnitude": 10.5, "unit": "PT"},
							"foregroundColor":    map[string]interface{}{"color": map[string]interface{}{"rgbColor": map[string]interface{}{"red": 0.12, "green": 0.16, "blue": 0.22}}},
						},
						"fields": "weightedFontFamily,fontSize,foregroundColor",
					},
				})
			}
		}

		for _, sp := range spans {
			if sp.end <= sp.start {
				continue
			}
			if sp.code {
				styleReqs = append(styleReqs, map[string]interface{}{
					"updateTextStyle": map[string]interface{}{
						"range": map[string]interface{}{"startIndex": sp.start, "endIndex": sp.end},
						"textStyle": map[string]interface{}{
							"weightedFontFamily": map[string]interface{}{"fontFamily": "Roboto Mono", "weight": 400},
							"fontSize":           map[string]interface{}{"magnitude": 9.5, "unit": "PT"},
							"backgroundColor":    map[string]interface{}{"color": map[string]interface{}{"rgbColor": map[string]interface{}{"red": 0.94, "green": 0.95, "blue": 0.97}}},
						},
						"fields": "weightedFontFamily,fontSize,backgroundColor",
					},
				})
				continue
			}
			ts := map[string]interface{}{}
			var fields []string
			if sp.bold {
				ts["bold"] = true
				fields = append(fields, "bold")
			}
			if sp.italic {
				ts["italic"] = true
				fields = append(fields, "italic")
			}
			if len(fields) > 0 {
				styleReqs = append(styleReqs, map[string]interface{}{
					"updateTextStyle": map[string]interface{}{
						"range":     map[string]interface{}{"startIndex": sp.start, "endIndex": sp.end},
						"textStyle": ts,
						"fields":    strings.Join(fields, ","),
					},
				})
			}
		}
	}
	flushList()

	res := out.String()
	if res == "" {
		res = "\n"
	}
	return res, styleReqs
}

func stripOrderedListPrefix(trimmed string) (string, bool) {
	dot := strings.Index(trimmed, ". ")
	if dot <= 0 || dot > 3 {
		return "", false
	}
	if _, err := strconv.Atoi(trimmed[:dot]); err != nil {
		return "", false
	}
	return strings.TrimSpace(trimmed[dot+2:]), true
}

func parseInlineMarkdown(line string, lineBase int) (string, []docInlineSpan) {
	var clean strings.Builder
	var spans []docInlineSpan
	cursor := lineBase

	for i := 0; i < len(line); {
		if strings.HasPrefix(line[i:], "**") {
			if end := strings.Index(line[i+2:], "**"); end > 0 {
				inner := line[i+2 : i+2+end]
				if !strings.HasPrefix(inner, " ") && !strings.HasSuffix(inner, " ") {
					l := utf16Len(inner)
					spans = append(spans, docInlineSpan{start: cursor, end: cursor + l, bold: true})
					clean.WriteString(inner)
					cursor += l
					i += 4 + end
					continue
				}
			}
		}
		if line[i] == '`' {
			if end := strings.IndexByte(line[i+1:], '`'); end > 0 {
				inner := line[i+1 : i+1+end]
				l := utf16Len(inner)
				spans = append(spans, docInlineSpan{start: cursor, end: cursor + l, code: true})
				clean.WriteString(inner)
				cursor += l
				i += 2 + end
				continue
			}
		}
		if line[i] == '*' && !strings.HasPrefix(line[i:], "**") {
			if end := strings.IndexByte(line[i+1:], '*'); end > 0 {
				inner := line[i+1 : i+1+end]
				if !strings.HasPrefix(inner, " ") && !strings.HasSuffix(inner, " ") && !strings.Contains(inner, "*") {
					l := utf16Len(inner)
					spans = append(spans, docInlineSpan{start: cursor, end: cursor + l, italic: true})
					clean.WriteString(inner)
					cursor += l
					i += 2 + end
					continue
				}
			}
		}
		r, w := utf8.DecodeRuneInString(line[i:])
		if r == utf8.RuneError && w == 1 {
			clean.WriteByte(line[i])
			cursor++
			i++
			continue
		}
		s := string(r)
		clean.WriteString(s)
		cursor += utf16Len(s)
		i += w
	}
	return clean.String(), spans
}
