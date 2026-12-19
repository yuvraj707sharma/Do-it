package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// SheetsService provides compact Google Sheets v4 meta-tool capabilities.
// Actions: read_range, create*, write_range*, append_row*, append_rows*
type SheetsService struct {
	client  *http.Client
	baseURL string
}

func NewSheetsService(client *http.Client, baseURL string) *SheetsService {
	if baseURL == "" {
		baseURL = "https://sheets.googleapis.com/v4/spreadsheets"
	}
	return &SheetsService{client: client, baseURL: strings.TrimRight(baseURL, "/")}
}

func unquoteSheetTab(tab string) string {
	trimmed := strings.TrimSpace(tab)
	if len(trimmed) >= 2 && strings.HasPrefix(trimmed, "'") && strings.HasSuffix(trimmed, "'") {
		inner := trimmed[1 : len(trimmed)-1]
		return strings.ReplaceAll(inner, "''", "'")
	}
	return trimmed
}

func needsA1Quotes(tab string) bool {
	if tab == "" {
		return false
	}
	for _, r := range tab {
		if !((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_') {
			return true
		}
	}
	return false
}

func formatSheetTabPrefix(tab string) string {
	raw := unquoteSheetTab(tab)
	if needsA1Quotes(raw) {
		return "'" + strings.ReplaceAll(raw, "'", "''") + "'"
	}
	return raw
}

func formatA1Range(sheetName, cellRange string) string {
	tab := strings.TrimSpace(sheetName)
	cell := strings.TrimSpace(cellRange)
	if cell == "" {
		cell = "A1"
	}
	if tab == "" {
		return cell
	}
	return formatSheetTabPrefix(tab) + "!" + cell
}

func normalizeA1Range(rangeName string) string {
	trimmed := strings.TrimSpace(rangeName)
	if trimmed == "" {
		return ""
	}
	if idx := strings.LastIndex(trimmed, "!"); idx != -1 {
		tab := trimmed[:idx]
		cell := strings.TrimSpace(trimmed[idx+1:])
		if cell == "" {
			cell = "A1"
		}
		return formatSheetTabPrefix(tab) + "!" + cell
	}
	return trimmed
}

func extractSheetTabName(rangeName string) string {
	trimmed := strings.TrimSpace(rangeName)
	if idx := strings.LastIndex(trimmed, "!"); idx != -1 {
		return unquoteSheetTab(trimmed[:idx])
	}
	return ""
}

func (s *SheetsService) Execute(ctx context.Context, token string, params map[string]interface{}) (string, error) {
	action, _ := params["action"].(string)
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "read_range":
		sheetID, _ := params["spreadsheet_id"].(string)
		rangeName, _ := params["range"].(string)
		return s.ReadRange(ctx, token, sheetID, rangeName)
	case "create":
		title, _ := params["title"].(string)
		rangeName, _ := params["range"].(string)
		if strings.TrimSpace(rangeName) == "" {
			if sheetName, _ := params["sheet_name"].(string); strings.TrimSpace(sheetName) != "" {
				rangeName = formatA1Range(sheetName, "A1")
			}
		}
		values := parse2DValues(params["values"])
		if len(values) == 0 {
			headers := parse1DValues(params["headers"])
			rows := parse2DValues(params["rows"])
			if len(headers) > 0 {
				values = append(values, headers)
			}
			if len(rows) > 0 {
				values = append(values, rows...)
			}
		}
		return s.CreateWithValues(ctx, token, title, rangeName, values)
	case "write_range":
		sheetID, _ := params["spreadsheet_id"].(string)
		rangeName, _ := params["range"].(string)
		values := parse2DValues(params["values"])
		return s.WriteRange(ctx, token, sheetID, rangeName, values)
	case "append_row", "append_rows":
		sheetID, _ := params["spreadsheet_id"].(string)
		rangeName, _ := params["range"].(string)
		if strings.TrimSpace(rangeName) == "" {
			if sheetName, _ := params["sheet_name"].(string); strings.TrimSpace(sheetName) != "" {
				rangeName = formatA1Range(sheetName, "A1")
			}
		}
		rows := parseRowsForAppend(params["values"], params["rows"])
		return s.AppendRows(ctx, token, sheetID, rangeName, rows)
	case "clear_range":
		sheetID, _ := params["spreadsheet_id"].(string)
		rangeName, _ := params["range"].(string)
		if strings.TrimSpace(rangeName) == "" {
			if sheetName, _ := params["sheet_name"].(string); strings.TrimSpace(sheetName) != "" {
				rangeName = formatA1Range(sheetName, "A:Z")
			}
		}
		return s.ClearRange(ctx, token, sheetID, rangeName)
	default:
		return "", fmt.Errorf("unsupported sheets action: %s", action)
	}
}

func (s *SheetsService) ReadRange(ctx context.Context, token, sheetID, rangeName string) (string, error) {
	if sheetID == "" {
		return "", fmt.Errorf("spreadsheet_id required")
	}
	if strings.TrimSpace(rangeName) == "" {
		rangeName = "Sheet1!A1:Z50"
	} else {
		rangeName = normalizeA1Range(rangeName)
	}

	reqURL := fmt.Sprintf("%s/%s/values/%s", s.baseURL, url.PathEscape(sheetID), url.PathEscape(rangeName))
	data, err := DoGoogleRequest(ctx, s.client, http.MethodGet, reqURL, token, nil)
	if err != nil {
		return "", err
	}

	var resp struct {
		Range  string          `json:"range"`
		Values [][]interface{} `json:"values"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return string(data), nil
	}

	if len(resp.Values) == 0 {
		return fmt.Sprintf("Sheet %s range %s is empty.", sheetID, rangeName), nil
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Spreadsheet: %s (Range: %s)\n", sheetID, resp.Range))
	for _, row := range resp.Values {
		var cells []string
		for _, cell := range row {
			cells = append(cells, fmt.Sprintf("%v", cell))
		}
		sb.WriteString(strings.Join(cells, " | ") + "\n")
	}

	return strings.TrimSpace(sb.String()), nil
}

func (s *SheetsService) Create(ctx context.Context, token, title string) (string, error) {
	return s.CreateWithValues(ctx, token, title, "", nil)
}

func (s *SheetsService) CreateWithValues(ctx context.Context, token, title, rangeName string, values [][]interface{}) (string, error) {
	if title == "" {
		title = "Untitled Spreadsheet"
	}
	rangeName = normalizeA1Range(rangeName)

	payload := map[string]interface{}{
		"properties": map[string]interface{}{"title": title},
	}

	// If range specifies a custom sheet tab name, create that tab during spreadsheet creation
	tabName := extractSheetTabName(rangeName)
	if tabName != "" && tabName != "Sheet1" {
		payload["sheets"] = []map[string]interface{}{
			{"properties": map[string]interface{}{"title": tabName}},
		}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("sheets create marshal failed: %w", err)
	}
	reqURL := s.baseURL

	data, err := DoGoogleRequest(ctx, s.client, http.MethodPost, reqURL, token, body)
	if err != nil {
		return "", fmt.Errorf("sheets create failed: %w", err)
	}

	var resp struct {
		SpreadsheetID  string `json:"spreadsheetId"`
		SpreadsheetURL string `json:"spreadsheetUrl"`
		Properties     struct {
			Title string `json:"title"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return "", fmt.Errorf("sheets create parse failed: %w", err)
	}
	if strings.TrimSpace(resp.SpreadsheetID) == "" {
		return "", fmt.Errorf("sheets create failed: API returned empty spreadsheetId")
	}
	if strings.TrimSpace(resp.SpreadsheetURL) == "" {
		resp.SpreadsheetURL = fmt.Sprintf("https://docs.google.com/spreadsheets/d/%s/edit", resp.SpreadsheetID)
	}

	if len(values) > 0 {
		if rangeName == "" {
			rangeName = "Sheet1!A1"
		}
		if err := s.writeRangeRaw(ctx, token, resp.SpreadsheetID, rangeName, values); err != nil {
			return "", fmt.Errorf("sheets write failed for %s (%s): %w", resp.SpreadsheetURL, resp.SpreadsheetID, err)
		}
		verifiedRows, rerr := s.verifyRangeRowCount(ctx, token, resp.SpreadsheetID, rangeName, len(values))
		if rerr != nil {
			return fmt.Sprintf("Spreadsheet created and wrote %d rows: %s (ID: %s), but read-back verification failed: %v",
				len(values), resp.SpreadsheetURL, resp.SpreadsheetID, rerr), nil
		}
		return fmt.Sprintf("Spreadsheet created and populated: %s (ID: %s, rows written: %d, verified: %d rows)",
			resp.SpreadsheetURL, resp.SpreadsheetID, len(values), verifiedRows), nil
	}

	return fmt.Sprintf("Spreadsheet created EMPTY: %s (ID: %s) — no data provided. Send me the member list and I will populate it.",
		resp.SpreadsheetURL, resp.SpreadsheetID), nil
}

func (s *SheetsService) writeRangeRaw(ctx context.Context, token, sheetID, rangeName string, values [][]interface{}) error {
	if sheetID == "" || strings.TrimSpace(rangeName) == "" || len(values) == 0 {
		return fmt.Errorf("spreadsheet_id, range, and values required")
	}
	rangeName = normalizeA1Range(rangeName)

	payload := map[string]interface{}{
		"range":  rangeName,
		"values": values,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("sheets write marshal failed: %w", err)
	}
	reqURL := fmt.Sprintf("%s/%s/values/%s?valueInputOption=USER_ENTERED", s.baseURL, url.PathEscape(sheetID), url.PathEscape(rangeName))

	if _, err := DoGoogleRequest(ctx, s.client, http.MethodPut, reqURL, token, body); err != nil {
		return fmt.Errorf("sheets write failed: %w", err)
	}
	return nil
}

func (s *SheetsService) verifyRangeRowCount(ctx context.Context, token, sheetID, rangeName string, expectedRows int) (int, error) {
	readRange := normalizeA1Range(rangeName)
	if !strings.Contains(readRange, ":") {
		sheetPrefix := "Sheet1"
		if idx := strings.LastIndex(readRange, "!"); idx > 0 {
			sheetPrefix = formatSheetTabPrefix(readRange[:idx])
		} else if readRange != "" && !strings.Contains(readRange, "!") {
			sheetPrefix = formatSheetTabPrefix(readRange)
		}
		maxRow := expectedRows + 10
		if maxRow < 50 {
			maxRow = 50
		}
		readRange = fmt.Sprintf("%s!A1:Z%d", sheetPrefix, maxRow)
	}
	reqURL := fmt.Sprintf("%s/%s/values/%s", s.baseURL, url.PathEscape(sheetID), url.PathEscape(readRange))
	data, err := DoGoogleRequest(ctx, s.client, http.MethodGet, reqURL, token, nil)
	if err != nil {
		return 0, fmt.Errorf("sheets read-back failed: %w", err)
	}
	var resp struct {
		Values [][]interface{} `json:"values"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return 0, fmt.Errorf("sheets read-back parse failed: %w", err)
	}
	return len(resp.Values), nil
}

func (s *SheetsService) WriteRange(ctx context.Context, token, sheetID, rangeName string, values [][]interface{}) (string, error) {
	rangeName = normalizeA1Range(rangeName)
	if err := s.writeRangeRaw(ctx, token, sheetID, rangeName, values); err != nil {
		return "", err
	}
	verifiedRows, rerr := s.verifyRangeRowCount(ctx, token, sheetID, rangeName, len(values))
	sheetURL := fmt.Sprintf("https://docs.google.com/spreadsheets/d/%s/edit", sheetID)
	if rerr != nil {
		return fmt.Sprintf("Updated range %s in spreadsheet %s (%s, rows written: %d), but read-back verification failed: %v",
			rangeName, sheetID, sheetURL, len(values), rerr), nil
	}
	return fmt.Sprintf("Updated range %s in spreadsheet %s (%s, rows written: %d, verified: %d rows).",
		rangeName, sheetID, sheetURL, len(values), verifiedRows), nil
}

func (s *SheetsService) ClearRange(ctx context.Context, token, sheetID, rangeName string) (string, error) {
	if strings.TrimSpace(sheetID) == "" {
		return "", fmt.Errorf("spreadsheet_id is required")
	}
	rangeName = normalizeA1Range(rangeName)
	if rangeName == "" {
		rangeName = "Sheet1!A:Z"
	}
	reqURL := fmt.Sprintf("%s/%s/values/%s:clear", s.baseURL, url.PathEscape(sheetID), url.PathEscape(rangeName))
	if _, err := DoGoogleRequest(ctx, s.client, http.MethodPost, reqURL, token, []byte("{}")); err != nil {
		return "", fmt.Errorf("sheets clear_range failed: %w", err)
	}
	return fmt.Sprintf("Cleared range %s in spreadsheet %s (https://docs.google.com/spreadsheets/d/%s/edit).", rangeName, sheetID, sheetID), nil
}

func (s *SheetsService) AppendRow(ctx context.Context, token, sheetID, rangeName string, row []interface{}) (string, error) {
	if len(row) == 0 {
		return "", fmt.Errorf("spreadsheet_id and row values required")
	}
	return s.AppendRows(ctx, token, sheetID, rangeName, [][]interface{}{row})
}

func (s *SheetsService) AppendRows(ctx context.Context, token, sheetID, rangeName string, rows [][]interface{}) (string, error) {
	if strings.TrimSpace(sheetID) == "" || len(rows) == 0 {
		return "", fmt.Errorf("spreadsheet_id and row values required")
	}
	if strings.TrimSpace(rangeName) == "" {
		rangeName = "Sheet1!A1"
	} else {
		rangeName = normalizeA1Range(rangeName)
	}

	payload := map[string]interface{}{
		"range":  rangeName,
		"values": rows,
	}
	body, _ := json.Marshal(payload)
	reqURL := fmt.Sprintf("%s/%s/values/%s:append?valueInputOption=USER_ENTERED&insertDataOption=INSERT_ROWS", s.baseURL, url.PathEscape(sheetID), url.PathEscape(rangeName))

	_, err := DoGoogleRequest(ctx, s.client, http.MethodPost, reqURL, token, body)
	if err != nil {
		return "", err
	}

	sheetURL := fmt.Sprintf("https://docs.google.com/spreadsheets/d/%s/edit", sheetID)
	if len(rows) == 1 {
		return fmt.Sprintf("Appended row to spreadsheet %s (%s) successfully.", sheetID, sheetURL), nil
	}
	return fmt.Sprintf("Appended %d row(s) to spreadsheet %s (%s) successfully.", len(rows), sheetID, sheetURL), nil
}

func parseRowsForAppend(valuesVal, rowsVal interface{}) [][]interface{} {
	candidate := valuesVal
	if candidate == nil {
		candidate = rowsVal
	}
	if candidate == nil {
		return nil
	}
	// If it's a 1D slice of scalars ([]string or []interface{} containing scalars), wrap as a single row.
	switch typed := candidate.(type) {
	case []string:
		r := make([]interface{}, len(typed))
		for i, c := range typed {
			r[i] = c
		}
		return [][]interface{}{r}
	case []interface{}:
		if len(typed) == 0 {
			return nil
		}
		switch typed[0].(type) {
		case []interface{}, []string:
			return parse2DValues(typed)
		default:
			return [][]interface{}{typed}
		}
	default:
		return parse2DValues(candidate)
	}
}

func parse2DValues(v interface{}) [][]interface{} {
	if v == nil {
		return nil
	}
	switch typed := v.(type) {
	case [][]interface{}:
		return typed
	case [][]string:
		res := make([][]interface{}, 0, len(typed))
		for _, row := range typed {
			r := make([]interface{}, len(row))
			for i, cell := range row {
				r[i] = cell
			}
			res = append(res, r)
		}
		return res
	case []string:
		r := make([]interface{}, len(typed))
		for i, cell := range typed {
			r[i] = cell
		}
		return [][]interface{}{r}
	case []interface{}:
		var res [][]interface{}
		for _, item := range typed {
			switch row := item.(type) {
			case []interface{}:
				res = append(res, row)
			case []string:
				r := make([]interface{}, len(row))
				for i, cell := range row {
					r[i] = cell
				}
				res = append(res, r)
			default:
				res = append(res, []interface{}{item})
			}
		}
		return res
	}
	return nil
}

func parse1DValues(v interface{}) []interface{} {
	if v == nil {
		return nil
	}
	switch typed := v.(type) {
	case []interface{}:
		return typed
	case []string:
		res := make([]interface{}, len(typed))
		for i, item := range typed {
			res[i] = item
		}
		return res
	case string:
		return []interface{}{typed}
	}
	return nil
}
