package e2e

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/tools"
)

func TestTier2_Feature1_GoogleFormsEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("blank_questions_contiguous_location_index", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_forms", map[string]interface{}{
			"action":    "create_with_questions",
			"title":     "Contiguous Test",
			"questions": []string{"First Q", "   ", "", "\t", "Second Q"},
		})
		if err != nil {
			t.Fatalf("create_with_questions failed: %v", err)
		}
		if !strings.Contains(res, "Questions Added: 2") {
			t.Fatalf("expected 2 non-blank questions added, got: %s", res)
		}
		reqs := env.router.RequestsForHost("forms.googleapis.com")
		var batch struct {
			Requests []struct {
				CreateItem *struct {
					Location struct {
						Index int `json:"index"`
					} `json:"location"`
				} `json:"createItem"`
			} `json:"requests"`
		}
		if err := json.Unmarshal([]byte(reqs[1].Body), &batch); err != nil {
			t.Fatalf("unmarshal batchUpdate failed: %v", err)
		}
		if len(batch.Requests) != 2 || batch.Requests[0].CreateItem.Location.Index != 0 || batch.Requests[1].CreateItem.Location.Index != 1 {
			t.Fatalf("expected contiguous indices 0, 1 without gaps, got: %s", reqs[1].Body)
		}
	})

	t.Run("post_june_2026_set_publish_settings_payload", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_forms", map[string]interface{}{
			"action":    "create",
			"title":     "Post-2026 Form",
			"questions": []string{"Name"},
		})
		if err != nil {
			t.Fatalf("create failed: %v", err)
		}
		reqs := env.router.RequestsForHost("forms.googleapis.com")
		if len(reqs) < 3 || !strings.HasSuffix(reqs[2].Path, ":setPublishSettings") {
			t.Fatalf("expected :setPublishSettings call, got: %+v", reqs)
		}
		var pub map[string]interface{}
		if err := json.Unmarshal([]byte(reqs[2].Body), &pub); err != nil {
			t.Fatalf("unmarshal publish payload failed: %v", err)
		}
		if pub["updateMask"] != "publish_state" {
			t.Fatalf("expected updateMask=publish_state, got: %v", pub["updateMask"])
		}
		if !strings.Contains(reqs[2].Body, `"isPublished":true`) || !strings.Contains(reqs[2].Body, `"isAcceptingResponses":true`) {
			t.Fatalf("expected published+accepting payload, got: %s", reqs[2].Body)
		}
		if strings.Contains(res, "/forms/d/form-1/viewform") {
			t.Fatalf("must not synthesize viewform URL from edit formId when API returns responderUri, got: %s", res)
		}
	})

	t.Run("step2_batch_update_error_aborts_publish", func(t *testing.T) {
		env := newE2EEnv(t)
		env.router.Override("forms.googleapis.com", func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasSuffix(r.URL.Path, ":batchUpdate") {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"message":"insufficientPermissions"}}`))
				return true
			}
			return false
		})
		_, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_forms", map[string]interface{}{
			"action":    "create",
			"title":     "Broken Form",
			"questions": []string{"Q1"},
		})
		if !errors.Is(err, tools.ErrInsufficientPermissions) {
			t.Fatalf("expected ErrInsufficientPermissions, got: %v", err)
		}
		for _, r := range env.router.RequestsForHost("forms.googleapis.com") {
			if strings.HasSuffix(r.Path, ":setPublishSettings") {
				t.Fatal("setPublishSettings must not be called when batchUpdate fails")
			}
		}
	})

	t.Run("get_and_list_responses_missing_form_id", func(t *testing.T) {
		env := newE2EEnv(t)
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_forms", map[string]interface{}{"action": "get"}); err == nil {
			t.Fatal("expected error for missing form_id on get")
		}
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_forms", map[string]interface{}{"action": "list_responses"}); err == nil {
			t.Fatal("expected error for missing form_id on list_responses")
		}
	})

	t.Run("list_responses_pagination_and_answers", func(t *testing.T) {
		env := newE2EEnv(t)
		page := 0
		env.router.Override("forms.googleapis.com", func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasSuffix(r.URL.Path, "/responses") {
				page++
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Query().Get("pageToken") == "" && page == 1 {
					_, _ = w.Write([]byte(`{"responses":[{"responseId":"r1","lastSubmittedTime":"2026-11-30T10:00:00Z","respondentEmail":"p1@example.com","answers":{"q1":{"textAnswers":{"answers":[{"value":"Alpha"}]}}}}],"nextPageToken":"tok-2"}`))
					return true
				}
				_, _ = w.Write([]byte(`{"responses":[{"responseId":"r2","lastSubmittedTime":"2026-11-30T11:00:00Z","respondentEmail":"p2@example.com","answers":{"q1":{"textAnswers":{"answers":[{"value":"Beta"}]}}}}]}`))
				return true
			}
			return false
		})
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_forms", map[string]interface{}{
			"action":  "list_responses",
			"form_id": "form-paginated",
		})
		if err != nil {
			t.Fatalf("list_responses failed: %v", err)
		}
		if !strings.Contains(res, "p1@example.com") || !strings.Contains(res, "p2@example.com") || !strings.Contains(res, "Alpha") || !strings.Contains(res, "Beta") {
			t.Fatalf("expected paginated respondents and answers across pages, got: %s", res)
		}
	})
}

func TestTier2_Feature2_GoogleDriveEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("q_escaping_quotes_and_backslashes", func(t *testing.T) {
		env := newE2EEnv(t)
		_, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_drive", map[string]interface{}{
			"action": "search",
			"query":  `O'Reilly\2026`,
		})
		if err != nil {
			t.Fatalf("drive search failed: %v", err)
		}
		reqs := env.router.RequestsForHost("www.googleapis.com")
		decodedQ, _ := url.QueryUnescape(reqs[0].RawQuery)
		if !strings.Contains(decodedQ, `O\'Reilly\\2026`) {
			t.Fatalf("expected escaped backslash and single quote in q, got: %s", decodedQ)
		}
	})

	t.Run("export_native_google_docs_sheets_slides", func(t *testing.T) {
		env := newE2EEnv(t)
		for _, id := range []string{"gdoc-1", "gsheet-1", "gslide-1"} {
			env.router.ResetRequests()
			res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_drive", map[string]interface{}{
				"action":  "read_file",
				"file_id": id,
			})
			if err != nil {
				t.Fatalf("read_file(%s) failed: %v", id, err)
			}
			if !strings.Contains(res, "Exported Google Workspace content") {
				t.Fatalf("expected export response for %s, got: %s", id, res)
			}
			reqs := env.router.RequestsForHost("www.googleapis.com")
			if len(reqs) != 2 || !strings.HasSuffix(reqs[1].Path, "/export") {
				t.Fatalf("expected /export call for native file %s, got: %+v", id, reqs)
			}
		}
	})

	t.Run("upload_file_chunked_full_json_read", func(t *testing.T) {
		env := newE2EEnv(t)
		env.router.Override("www.googleapis.com", func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/upload/drive/v3/files" {
				w.Header().Set("Content-Type", "application/json")
				padding := strings.Repeat(" ", 4096)
				_, _ = io.WriteString(w, `{"id":"chunked-789","name":"big.txt","webViewLink":"https://drive.google.com/file/d/chunked-789/view"`+padding+`}`)
				return true
			}
			return false
		})
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_drive", map[string]interface{}{
			"action":  "upload_file",
			"name":    "big.txt",
			"content": "hello",
		})
		if err != nil || !strings.Contains(res, "chunked-789") {
			t.Fatalf("expected full JSON read on upload_file, err=%v res=%s", err, res)
		}
	})

	t.Run("upload_file_missing_name_and_empty_id_errors", func(t *testing.T) {
		env := newE2EEnv(t)
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_drive", map[string]interface{}{
			"action":  "upload_file",
			"content": "no name",
		}); err == nil {
			t.Fatal("expected error for missing upload name")
		}
		env.router.Override("www.googleapis.com", func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/upload/drive/v3/files" {
				_, _ = w.Write([]byte(`{"name":"x.txt"}`))
				return true
			}
			return false
		})
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_drive", map[string]interface{}{
			"action":  "upload_file",
			"name":    "x.txt",
			"content": "abc",
		}); err == nil {
			t.Fatal("expected error when API returns empty file ID")
		}
	})

	t.Run("share_file_missing_params_and_validation", func(t *testing.T) {
		env := newE2EEnv(t)
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_drive", map[string]interface{}{
			"action":  "share_file",
			"file_id": "file-1",
		}); err == nil {
			t.Fatal("expected error when email is missing on share_file")
		}
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_drive", map[string]interface{}{
			"action":        "move_file",
			"file_id":       "file-1",
			"new_folder_id": "",
		}); err == nil {
			t.Fatal("expected error when new_folder_id is missing on move_file")
		}
	})
}

func TestTier2_Feature3_AppsScriptRemoved(t *testing.T) {
	ctx := context.Background()
	env := newE2EEnv(t)
	if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_apps_script", map[string]interface{}{
		"action": "deploy", "script_id": "script-42", "description": "Release v3",
	}); err == nil || !strings.Contains(err.Error(), "unknown workspace tool") {
		t.Fatalf("expected removed workspace_apps_script to fail cleanly, got: %v", err)
	}
}

func TestTier2_Feature4_SheetsEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("create_with_custom_sheet_name_creates_tab", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_sheets", map[string]interface{}{
			"action":     "create",
			"title":      "CRM",
			"sheet_name": "Leads",
			"headers":    []interface{}{"Name", "Email"},
		})
		if err != nil {
			t.Fatalf("sheets create with custom sheet_name failed: %v", err)
		}
		if !strings.Contains(res, "rows written: 1") {
			t.Fatalf("unexpected output: %s", res)
		}
		reqs := env.router.RequestsForHost("sheets.googleapis.com")
		if !strings.Contains(reqs[0].Body, `"Leads"`) {
			t.Fatalf("expected POST /spreadsheets payload to create custom 'Leads' sheet tab, got: %s", reqs[0].Body)
		}
	})

	t.Run("append_row_uses_insert_rows", func(t *testing.T) {
		env := newE2EEnv(t)
		_, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_sheets", map[string]interface{}{
			"action":         "append_row",
			"spreadsheet_id": "sheet-1",
			"range":          "Sheet1!A1",
			"values":         []interface{}{"Eve", 99},
		})
		if err != nil {
			t.Fatalf("append_row failed: %v", err)
		}
		reqs := env.router.RequestsForHost("sheets.googleapis.com")
		if !strings.Contains(reqs[0].RawQuery, "insertDataOption=INSERT_ROWS") {
			t.Fatalf("expected insertDataOption=INSERT_ROWS in append query, got: %s", reqs[0].RawQuery)
		}
	})

	t.Run("range_with_spaces_encoded_cleanly", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_sheets", map[string]interface{}{
			"action":         "read_range",
			"spreadsheet_id": "sheet-1",
			"range":          "Q4 Sales!A1:B2",
		})
		if err != nil {
			t.Fatalf("read_range with spaces failed: %v", err)
		}
		if !strings.Contains(res, "Alice") {
			t.Fatalf("unexpected read_range output: %s", res)
		}
	})

	t.Run("missing_spreadsheet_id_or_empty_values", func(t *testing.T) {
		env := newE2EEnv(t)
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_sheets", map[string]interface{}{
			"action": "read_range",
		}); err == nil {
			t.Fatal("expected error when spreadsheet_id missing")
		}
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_sheets", map[string]interface{}{
			"action":         "append_row",
			"spreadsheet_id": "sheet-1",
		}); err == nil {
			t.Fatal("expected error when append_row values empty")
		}
	})

	t.Run("create_api_error_and_empty_id", func(t *testing.T) {
		env := newE2EEnv(t)
		env.router.Override("sheets.googleapis.com", func(w http.ResponseWriter, r *http.Request) bool {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"message":"insufficientPermissions"}}`))
			return true
		})
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_sheets", map[string]interface{}{
			"action": "create",
			"title":  "Denied",
		}); !errors.Is(err, tools.ErrInsufficientPermissions) {
			t.Fatalf("expected ErrInsufficientPermissions, got: %v", err)
		}
	})
}

func TestTier2_Feature5_DocsAndSlidesEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("docs_read_extracts_table_cells", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_docs", map[string]interface{}{
			"action":      "read",
			"document_id": "doc-table-1",
		})
		if err != nil {
			t.Fatalf("docs read failed: %v", err)
		}
		if !strings.Contains(res, "Metric") || !strings.Contains(res, "12ms") {
			t.Fatalf("expected Docs Read to extract table cell text, got: %s", res)
		}
	})

	t.Run("slides_read_extracts_slide_text", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_slides", map[string]interface{}{
			"action":          "read",
			"presentation_id": "pres-101",
		})
		if err != nil {
			t.Fatalf("slides read failed: %v", err)
		}
		if !strings.Contains(res, "Quarterly Growth 42%") {
			t.Fatalf("expected Slides Read to extract slide shape text, got: %s", res)
		}
	})

	t.Run("docs_missing_document_id_and_empty_target", func(t *testing.T) {
		env := newE2EEnv(t)
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_docs", map[string]interface{}{
			"action": "read",
		}); err == nil {
			t.Fatal("expected error for missing document_id")
		}
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_docs", map[string]interface{}{
			"action":      "replace_text",
			"document_id": "doc-1",
		}); err == nil {
			t.Fatal("expected error for missing target in replace_text")
		}
	})

	t.Run("slides_missing_pres_id_and_empty_requests", func(t *testing.T) {
		env := newE2EEnv(t)
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_slides", map[string]interface{}{
			"action": "read",
		}); err == nil {
			t.Fatal("expected error for missing presentation_id")
		}
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_slides", map[string]interface{}{
			"action":          "batch_update",
			"presentation_id": "pres-101",
		}); err == nil {
			t.Fatal("expected error for empty requests in batch_update")
		}
	})

	t.Run("docs_create_empty_and_replace_all_content", func(t *testing.T) {
		env := newE2EEnv(t)
		emptyRes, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_docs", map[string]interface{}{
			"action": "create",
			"title":  "Blank Doc",
		})
		if err != nil || !strings.Contains(emptyRes, "EMPTY") {
			t.Fatalf("expected empty doc message, err=%v res=%s", err, emptyRes)
		}
		ds := tools.NewDocsService(&http.Client{Transport: env.router}, "")
		link, err := ds.ReplaceAllContent(ctx, "tok", "doc-1", "Brand new content")
		if err != nil || !strings.Contains(link, "doc-1") {
			t.Fatalf("ReplaceAllContent failed: err=%v link=%s", err, link)
		}
		reqs := env.router.RequestsForHost("docs.googleapis.com")
		last := reqs[len(reqs)-1]
		if !strings.Contains(last.Body, "deleteContentRange") || !strings.Contains(last.Body, "Brand new content") {
			t.Fatalf("expected deleteContentRange + insertText in ReplaceAllContent, got: %s", last.Body)
		}
	})
}

func TestTier2_Feature6_TasksAndContactsEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("tasks_list_pagination", func(t *testing.T) {
		env := newE2EEnv(t)
		env.router.Override("tasks.googleapis.com", func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/tasks") {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Query().Get("pageToken") == "" {
					_, _ = w.Write([]byte(`{"items":[{"id":"t1","title":"Task Page 1"}],"nextPageToken":"page2"}`))
					return true
				}
				_, _ = w.Write([]byte(`{"items":[{"id":"t2","title":"Task Page 2"}]}`))
				return true
			}
			return false
		})
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_tasks", map[string]interface{}{
			"action": "list",
		})
		if err != nil {
			t.Fatalf("tasks list failed: %v", err)
		}
		if !strings.Contains(res, "Task Page 1") || !strings.Contains(res, "Task Page 2") {
			t.Fatalf("expected Tasks List to paginate across nextPageToken, got: %s", res)
		}
	})

	t.Run("tasks_invalid_due_date_rejected", func(t *testing.T) {
		env := newE2EEnv(t)
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_tasks", map[string]interface{}{
			"action": "create",
			"title":  "Invalid due",
			"due":    "not-a-valid-date",
		}); err == nil {
			t.Fatal("expected error for invalid due date")
		}
		if len(env.router.RequestsForHost("tasks.googleapis.com")) != 0 {
			t.Fatal("invalid due date must fail before making HTTP request")
		}
	})

	t.Run("tasks_empty_title_or_task_id_rejected", func(t *testing.T) {
		env := newE2EEnv(t)
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_tasks", map[string]interface{}{
			"action": "create",
		}); err == nil {
			t.Fatal("expected error for empty task title")
		}
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_tasks", map[string]interface{}{
			"action": "complete",
		}); err == nil {
			t.Fatal("expected error for empty task_id on complete")
		}
	})

	t.Run("contacts_removed_from_binary", func(t *testing.T) {
		env := newE2EEnv(t)
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_contacts", map[string]interface{}{
			"action": "search",
			"query":  "Aarav",
		}); err == nil || !strings.Contains(err.Error(), "unknown workspace tool") {
			t.Fatalf("expected removed workspace_contacts to fail cleanly, got: %v", err)
		}
	})
}

func TestTier2_Feature7_GmailCalendarLinkedInEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("gmail_crlf_header_injection_scrubbed", func(t *testing.T) {
		env := newE2EEnv(t)
		_, err := env.mgr.SendEmail(ctx, testAdminPhone, "victim@example.com\r\nBcc: attacker@evil.com", "Hello\r\nX-Injected: bad", "Safe body")
		if err != nil {
			t.Fatalf("SendEmail failed: %v", err)
		}
		reqs := env.router.RequestsForHost("gmail.googleapis.com")
		var payload struct {
			Raw string `json:"raw"`
		}
		_ = json.Unmarshal([]byte(reqs[0].Body), &payload)
		rawBytes, decErr := base64.RawURLEncoding.DecodeString(payload.Raw)
		if decErr != nil {
			rawBytes, decErr = base64.URLEncoding.DecodeString(payload.Raw)
		}
		if decErr != nil {
			t.Fatalf("failed decoding raw MIME email: %v", decErr)
		}
		headerPart := strings.SplitN(string(rawBytes), "\r\n\r\n", 2)[0]
		if strings.Contains(headerPart, "\nBcc:") || strings.Contains(headerPart, "\nX-Injected:") {
			t.Fatalf("CRLF header injection leaked into MIME headers:\n%s", headerPart)
		}
	})

	t.Run("gmail_raw_url_encoding_and_rfc2047_utf8_subject", func(t *testing.T) {
		env := newE2EEnv(t)
		_, err := env.mgr.SendEmail(ctx, testAdminPhone, "user@example.com", "Quarterly 🚀 Report", "Body text")
		if err != nil {
			t.Fatalf("SendEmail failed: %v", err)
		}
		reqs := env.router.RequestsForHost("gmail.googleapis.com")
		var payload struct {
			Raw string `json:"raw"`
		}
		_ = json.Unmarshal([]byte(reqs[0].Body), &payload)
		if strings.Contains(payload.Raw, "=") {
			t.Fatalf("expected base64.RawURLEncoding (no '=' padding), got: %s", payload.Raw)
		}
		rawBytes, err := base64.RawURLEncoding.DecodeString(payload.Raw)
		if err != nil {
			t.Fatalf("RawURLEncoding decode failed: %v", err)
		}
		mimeStr := string(rawBytes)
		if !strings.Contains(mimeStr, "MIME-Version: 1.0") || !strings.Contains(mimeStr, "=?") {
			t.Fatalf("expected MIME-Version: 1.0 and RFC 2047 encoded UTF-8 subject, got:\n%s", mimeStr)
		}
	})

	t.Run("calendar_optional_fields_and_timemax", func(t *testing.T) {
		env := newE2EEnv(t)
		_, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "list_calendar_events", nil)
		if err != nil {
			t.Fatalf("list_calendar_events failed: %v", err)
		}
		_, err = env.mgr.ExecuteAction(ctx, testAdminPhone, "create_calendar_event", map[string]interface{}{
			"title":       "Board Sync",
			"start_time":  "2026-12-02 10:00",
			"end_time":    "2026-12-02 11:30",
			"description": "Q4 numbers",
			"attendees":   []string{"cfo@example.com"},
		})
		if err != nil {
			t.Fatalf("create_calendar_event failed: %v", err)
		}
		reqs := env.router.RequestsForHost("www.googleapis.com")
		if !strings.Contains(reqs[0].RawQuery, "timeMax=") {
			t.Fatalf("expected timeMax in list_calendar_events query, got: %s", reqs[0].RawQuery)
		}
		if !strings.Contains(reqs[1].Body, "Q4 numbers") || !strings.Contains(reqs[1].Body, "cfo@example.com") {
			t.Fatalf("expected description and attendees in calendar POST body, got: %s", reqs[1].Body)
		}
	})

	t.Run("calendar_invalid_start_time_rejected", func(t *testing.T) {
		env := newE2EEnv(t)
		if _, err := env.mgr.CreateCalendarEvent(ctx, testAdminPhone, "Bad Event", "someday maybe"); err == nil {
			t.Fatal("expected error for invalid start_time")
		}
		if len(env.router.RequestsForHost("www.googleapis.com")) != 0 {
			t.Fatal("expected zero HTTP requests for invalid start_time")
		}
	})

	t.Run("linkedin_fallback_to_ugc_on_404_and_error_handling", func(t *testing.T) {
		env := newE2EEnv(t)
		env.router.Override("api.linkedin.com", func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/rest/posts" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"rest posts deprecated"}`))
				return true
			}
			return false
		})
		res, err := env.mgr.PublishLinkedInPost(ctx, testAdminPhone, "Fallback UGC post")
		if err != nil || !strings.Contains(res, "urn:li:ugcPost:5566") {
			t.Fatalf("expected UGC fallback post success, err=%v res=%s", err, res)
		}
	})

	t.Run("workspace_common_401_403_429_503_errors", func(t *testing.T) {
		env := newE2EEnv(t)
		client := &http.Client{Transport: env.router}

		env.router.Override("docs.googleapis.com", func(w http.ResponseWriter, r *http.Request) bool {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return true
		})
		if _, err := tools.DoGoogleRequest(ctx, client, http.MethodGet, "https://docs.googleapis.com/v1/documents/d1", "tok", nil); !errors.Is(err, sentinel.ErrInvalidGrant) {
			t.Fatalf("expected ErrInvalidGrant, got: %v", err)
		}

		for _, code := range []int{http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
			status := code
			env.router.Override("docs.googleapis.com", func(w http.ResponseWriter, r *http.Request) bool {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":"transient"}`))
				return true
			})
			if _, err := tools.DoGoogleRequest(ctx, client, http.MethodGet, "https://docs.googleapis.com/v1/documents/d1", "tok", nil); err == nil {
				t.Fatalf("expected error on HTTP %d", status)
			}
		}
	})
}
