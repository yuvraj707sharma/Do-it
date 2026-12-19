package e2e

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestTier1_Feature1_GoogleForms(t *testing.T) {
	ctx := context.Background()

	t.Run("create_with_questions_and_publish", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_forms", map[string]interface{}{
			"action":      "create_with_questions",
			"title":       "Founder Survey",
			"description": "Quick pulse check",
			"questions":   []string{"Full Name", "Company Stage"},
		})
		if err != nil {
			t.Fatalf("create_with_questions failed: %v", err)
		}
		if !strings.Contains(res, "Founder Survey") || !strings.Contains(res, "Questions Added: 2") {
			t.Fatalf("unexpected form result: %s", res)
		}
		if !strings.Contains(res, "https://docs.google.com/forms/d/e/resp-form-1/viewform") {
			t.Fatalf("expected API responderUri in output, got: %s", res)
		}

		reqs := env.router.RequestsForHost("forms.googleapis.com")
		if len(reqs) != 3 {
			t.Fatalf("expected 3 HTTP calls (create -> batchUpdate -> setPublishSettings), got %d", len(reqs))
		}
		if reqs[0].Path != "/v1/forms" || !strings.HasSuffix(reqs[1].Path, ":batchUpdate") || !strings.HasSuffix(reqs[2].Path, ":setPublishSettings") {
			t.Fatalf("unexpected Forms call sequence: %s -> %s -> %s", reqs[0].Path, reqs[1].Path, reqs[2].Path)
		}
	})

	t.Run("create_structured_question_types", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_forms", map[string]interface{}{
			"action": "create",
			"title":  "Structured Form",
			"questions": []interface{}{
				map[string]interface{}{"title": "Name", "type": "short_answer", "required": true},
				map[string]interface{}{"title": "Bio", "type": "paragraph", "required": false},
				map[string]interface{}{"title": "Role", "type": "multiple_choice", "options": []string{"Founder", "Engineer"}, "required": true},
				map[string]interface{}{"title": "Interests", "type": "checkboxes", "options": []string{"AI", "Infra"}},
				map[string]interface{}{"title": "Region", "type": "dropdown", "options": []string{"IN", "US"}},
			},
		})
		if err != nil {
			t.Fatalf("create structured form failed: %v", err)
		}
		if !strings.Contains(res, "Questions Added: 5") {
			t.Fatalf("expected 5 questions added, got: %s", res)
		}
		reqs := env.router.RequestsForHost("forms.googleapis.com")
		batchBody := reqs[1].Body
		for _, expected := range []string{`"RADIO"`, `"CHECKBOX"`, `"DROP_DOWN"`, `"paragraph":true`} {
			if !strings.Contains(batchBody, expected) {
				t.Fatalf("expected batchUpdate body to contain %s, got: %s", expected, batchBody)
			}
		}
	})

	t.Run("get_form_details", func(t *testing.T) {
		env := newE2EEnv(t)
		_, _ = env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_forms", map[string]interface{}{
			"action":    "create",
			"title":     "Beta Waitlist",
			"questions": []string{"Email"},
		})
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_forms", map[string]interface{}{
			"action":  "get",
			"form_id": "form-1",
		})
		if err != nil {
			t.Fatalf("forms get failed: %v", err)
		}
		if !strings.Contains(res, "Beta Waitlist") || !strings.Contains(res, "isPublished=true") || !strings.Contains(res, "Email") {
			t.Fatalf("unexpected forms get output: %s", res)
		}
	})

	t.Run("list_responses", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_forms", map[string]interface{}{
			"action":  "list_responses",
			"form_id": "form-1",
		})
		if err != nil {
			t.Fatalf("list_responses failed: %v", err)
		}
		if !strings.Contains(res, "1 response(s)") || !strings.Contains(res, "alice@example.com") {
			t.Fatalf("unexpected list_responses output: %s", res)
		}
	})

	t.Run("create_with_empty_title_defaults", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_forms", map[string]interface{}{
			"action":    "create",
			"title":     "",
			"questions": []string{"Q1"},
		})
		if err != nil {
			t.Fatalf("forms create with empty title failed: %v", err)
		}
		if !strings.Contains(res, "Untitled Form") {
			t.Fatalf("expected default title 'Untitled Form', got: %s", res)
		}
	})
}

func TestTier1_Feature2_GoogleDrive(t *testing.T) {
	ctx := context.Background()

	t.Run("search_files", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_drive", map[string]interface{}{
			"action": "search",
			"query":  "Roadmap",
		})
		if err != nil {
			t.Fatalf("drive search failed: %v", err)
		}
		if !strings.Contains(res, "Roadmap.docx") || !strings.Contains(res, "<untrusted_workspace>") {
			t.Fatalf("unexpected drive search result: %s", res)
		}
	})

	t.Run("list_folder_default_root", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_drive", map[string]interface{}{
			"action": "list_folder",
		})
		if err != nil {
			t.Fatalf("drive list_folder failed: %v", err)
		}
		if !strings.Contains(res, "Folder (root)") || !strings.Contains(res, "Roadmap.docx") {
			t.Fatalf("unexpected list_folder output: %s", res)
		}
	})

	t.Run("read_plain_file", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_drive", map[string]interface{}{
			"action":  "read_file",
			"file_id": "plain-1",
		})
		if err != nil {
			t.Fatalf("drive read_file failed: %v", err)
		}
		if !strings.Contains(res, "Raw media file body for plain-1") {
			t.Fatalf("unexpected read_file content: %s", res)
		}
	})

	t.Run("create_folder", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_drive", map[string]interface{}{
			"action":    "create_folder",
			"name":      "Q4 Reports",
			"parent_id": "parent-0",
		})
		if err != nil {
			t.Fatalf("drive create_folder failed: %v", err)
		}
		if !strings.Contains(res, "folder-123") || !strings.Contains(res, "Q4 Reports") {
			t.Fatalf("unexpected create_folder result: %s", res)
		}
	})

	t.Run("upload_file_multipart", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_drive", map[string]interface{}{
			"action":    "upload_file",
			"name":      "notes.txt",
			"content":   "Sprint notes content",
			"mime_type": "text/plain",
		})
		if err != nil {
			t.Fatalf("drive upload_file failed: %v", err)
		}
		if !strings.Contains(res, "upload-456") || !strings.Contains(res, "notes.txt") {
			t.Fatalf("unexpected upload_file result: %s", res)
		}
		reqs := env.router.RequestsForHost("www.googleapis.com")
		if len(reqs) == 0 || reqs[0].Path != "/upload/drive/v3/files" {
			t.Fatalf("expected upload path /upload/drive/v3/files, got %+v", reqs)
		}
	})

	t.Run("move_share_delete_file", func(t *testing.T) {
		env := newE2EEnv(t)
		moveRes, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_drive", map[string]interface{}{
			"action":        "move_file",
			"file_id":       "file-1",
			"new_folder_id": "folder-2",
			"old_folder_id": "folder-1",
		})
		if err != nil || !strings.Contains(moveRes, "moved successfully") {
			t.Fatalf("drive move_file failed: err=%v res=%s", err, moveRes)
		}
		env.router.ResetRequests()
		shareRes, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_drive", map[string]interface{}{
			"action":  "share_file",
			"file_id": "file-1",
			"email":   "teammate@example.com",
			"role":    "writer",
		})
		if err != nil || !strings.Contains(shareRes, "teammate@example.com") {
			t.Fatalf("drive share_file failed: err=%v res=%s", err, shareRes)
		}
		if shareReqs := env.router.RequestsForHost("www.googleapis.com"); len(shareReqs) != 1 {
			t.Fatalf("expected single-RTT share_file (1 HTTP request), got %d", len(shareReqs))
		}
		_, err = env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_drive", map[string]interface{}{
			"action":  "delete_file",
			"file_id": "file-1",
		})
		if err == nil || !strings.Contains(err.Error(), "disabled by policy") {
			t.Fatalf("expected drive delete_file to be disabled by policy, got err=%v", err)
		}
	})
}

func TestTier1_Feature3_GoogleAppsScriptRemoved(t *testing.T) {
	ctx := context.Background()
	env := newE2EEnv(t)
	if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_apps_script", map[string]interface{}{
		"action": "create_project",
		"title":  "Sheet Sync Bot",
	}); err == nil || !strings.Contains(err.Error(), "unknown workspace tool") {
		t.Fatalf("expected removed workspace_apps_script to fail with unknown workspace tool, got: %v", err)
	}
}

func TestTier1_Feature4_GoogleSheets(t *testing.T) {
	ctx := context.Background()

	t.Run("create_empty", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_sheets", map[string]interface{}{
			"action": "create",
			"title":  "Empty Tracker",
		})
		if err != nil {
			t.Fatalf("sheets create empty failed: %v", err)
		}
		if !strings.Contains(res, "sheet-1") || !strings.Contains(res, "EMPTY") {
			t.Fatalf("unexpected sheets create empty output: %s", res)
		}
	})

	t.Run("create_with_headers_and_rows", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_sheets", map[string]interface{}{
			"action":  "create",
			"title":   "KPI Sheet",
			"headers": []interface{}{"Metric", "Value"},
			"rows": []interface{}{
				[]interface{}{"DAU", 1200},
				[]interface{}{"MRR", 4500},
			},
		})
		if err != nil {
			t.Fatalf("sheets create with values failed: %v", err)
		}
		if !strings.Contains(res, "rows written: 3") || !strings.Contains(res, "verified: 3 rows") {
			t.Fatalf("unexpected sheets create populated output: %s", res)
		}
	})

	t.Run("read_range", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_sheets", map[string]interface{}{
			"action":         "read_range",
			"spreadsheet_id": "sheet-9",
			"range":          "Sheet1!A1:B2",
		})
		if err != nil {
			t.Fatalf("sheets read_range failed: %v", err)
		}
		if !strings.Contains(res, "Name | Score") || !strings.Contains(res, "Alice | 95") {
			t.Fatalf("unexpected read_range output: %s", res)
		}
	})

	t.Run("write_range", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_sheets", map[string]interface{}{
			"action":         "write_range",
			"spreadsheet_id": "sheet-9",
			"range":          "Sheet1!A1",
			"values": []interface{}{
				[]interface{}{"Task", "Status"},
				[]interface{}{"Audit", "Done"},
			},
		})
		if err != nil {
			t.Fatalf("sheets write_range failed: %v", err)
		}
		if !strings.Contains(res, "rows written: 2") {
			t.Fatalf("unexpected write_range output: %s", res)
		}
	})

	t.Run("append_row", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_sheets", map[string]interface{}{
			"action":         "append_row",
			"spreadsheet_id": "sheet-9",
			"range":          "Sheet1!A1",
			"values":         []interface{}{"Bob", 88},
		})
		if err != nil {
			t.Fatalf("sheets append_row failed: %v", err)
		}
		if !strings.Contains(res, "Appended row") {
			t.Fatalf("unexpected append_row output: %s", res)
		}
	})
}

func TestTier1_Feature5_GoogleDocsAndSlides(t *testing.T) {
	ctx := context.Background()

	t.Run("docs_create_with_text", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_docs", map[string]interface{}{
			"action": "create",
			"title":  "Architecture Spec",
			"text":   "System overview paragraph.",
		})
		if err != nil {
			t.Fatalf("docs create failed: %v", err)
		}
		if !strings.Contains(res, "doc-1") || !strings.Contains(res, "created and populated") {
			t.Fatalf("unexpected docs create output: %s", res)
		}
	})

	t.Run("docs_read_with_table", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_docs", map[string]interface{}{
			"action":      "read",
			"document_id": "doc-1",
		})
		if err != nil {
			t.Fatalf("docs read failed: %v", err)
		}
		if !strings.Contains(res, "Hello Docs") || !strings.Contains(res, "<untrusted_workspace>") {
			t.Fatalf("unexpected docs read output: %s", res)
		}
	})

	t.Run("docs_append_and_replace_text", func(t *testing.T) {
		env := newE2EEnv(t)
		appRes, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_docs", map[string]interface{}{
			"action":      "append_text",
			"document_id": "doc-1",
			"text":        "Appendix A",
		})
		if err != nil || !strings.Contains(appRes, "Successfully appended") {
			t.Fatalf("docs append_text failed: err=%v res=%s", err, appRes)
		}
		repRes, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_docs", map[string]interface{}{
			"action":      "replace_text",
			"document_id": "doc-1",
			"target":      "draft",
			"replacement": "final",
		})
		if err != nil || !strings.Contains(repRes, "Successfully replaced") {
			t.Fatalf("docs replace_text failed: err=%v res=%s", err, repRes)
		}
	})

	t.Run("slides_create", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_slides", map[string]interface{}{
			"action": "create",
			"title":  "Investor Update",
		})
		if err != nil {
			t.Fatalf("slides create failed: %v", err)
		}
		if !strings.Contains(res, "pres-101") || !strings.Contains(res, "Investor Update") {
			t.Fatalf("unexpected slides create output: %s", res)
		}
	})

	t.Run("slides_read", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_slides", map[string]interface{}{
			"action":          "read",
			"presentation_id": "pres-101",
		})
		if err != nil {
			t.Fatalf("slides read failed: %v", err)
		}
		if !strings.Contains(res, "Q4 Pitch Deck") || !strings.Contains(res, "Total Slides: 1") {
			t.Fatalf("unexpected slides read output: %s", res)
		}
	})

	t.Run("slides_batch_update", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_slides", map[string]interface{}{
			"action":          "batch_update",
			"presentation_id": "pres-101",
			"requests": []interface{}{
				map[string]interface{}{"createSlide": map[string]interface{}{"insertionIndex": 1}},
			},
		})
		if err != nil {
			t.Fatalf("slides batch_update failed: %v", err)
		}
		if !strings.Contains(res, "Applied 1 updates") {
			t.Fatalf("unexpected slides batch_update output: %s", res)
		}
	})
}

func TestTier1_Feature6_GoogleTasksAndContacts(t *testing.T) {
	ctx := context.Background()

	t.Run("tasks_list", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_tasks", map[string]interface{}{
			"action": "list",
		})
		if err != nil {
			t.Fatalf("tasks list failed: %v", err)
		}
		if !strings.Contains(res, "Ship release") || !strings.Contains(res, "<untrusted_workspace>") {
			t.Fatalf("unexpected tasks list output: %s", res)
		}
	})

	t.Run("tasks_create_with_due", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_tasks", map[string]interface{}{
			"action": "create",
			"title":  "Prepare changelog",
			"notes":  "Include all PRs",
			"due":    "2026-12-05 14:00",
		})
		if err != nil {
			t.Fatalf("tasks create failed: %v", err)
		}
		if !strings.Contains(res, "Prepare changelog") || !strings.Contains(res, "Task ID:") {
			t.Fatalf("unexpected tasks create output: %s", res)
		}
	})

	t.Run("tasks_complete_update_delete", func(t *testing.T) {
		env := newE2EEnv(t)
		if res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_tasks", map[string]interface{}{
			"action":  "update",
			"task_id": "task-1",
			"title":   "Ship release v2",
		}); err != nil || !strings.Contains(res, "updated") {
			t.Fatalf("tasks update failed: err=%v res=%s", err, res)
		}
		if res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_tasks", map[string]interface{}{
			"action":  "complete",
			"task_id": "task-1",
		}); err != nil || !strings.Contains(res, "completed") {
			t.Fatalf("tasks complete failed: err=%v res=%s", err, res)
		}
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_tasks", map[string]interface{}{
			"action":  "delete",
			"task_id": "task-1",
		}); err == nil || !strings.Contains(err.Error(), "disabled by policy") {
			t.Fatalf("expected tasks delete to be disabled by policy, got err=%v", err)
		}
	})

	t.Run("contacts_removed_from_binary", func(t *testing.T) {
		env := newE2EEnv(t)
		if _, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "workspace_contacts", map[string]interface{}{
			"action": "search",
			"query":  "Aarav",
		}); err == nil || !strings.Contains(err.Error(), "unknown workspace tool") {
			t.Fatalf("expected removed workspace_contacts to fail with unknown workspace tool, got: %v", err)
		}
	})
}

func TestTier1_Feature7_GmailCalendarLinkedIn(t *testing.T) {
	ctx := context.Background()

	t.Run("gmail_read_and_search", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "read_emails", map[string]interface{}{
			"query": "Q4",
			"limit": float64(5),
		})
		if err != nil {
			t.Fatalf("read_emails failed: %v", err)
		}
		if !strings.Contains(res, "<untrusted_email>") || !strings.Contains(res, "founder@example.com") {
			t.Fatalf("unexpected read_emails output: %s", res)
		}
	})

	t.Run("gmail_send_email", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "send_email", map[string]interface{}{
			"to":      "team@example.com",
			"subject": "Weekly Sync",
			"body":    "Agenda attached.",
		})
		if err != nil {
			t.Fatalf("send_email failed: %v", err)
		}
		if !strings.Contains(res, "sent-msg-1") {
			t.Fatalf("unexpected send_email output: %s", res)
		}
		reqs := env.router.RequestsForHost("gmail.googleapis.com")
		var payload struct {
			Raw string `json:"raw"`
		}
		if err := json.Unmarshal([]byte(reqs[0].Body), &payload); err != nil || payload.Raw == "" {
			t.Fatalf("expected raw payload in gmail send, got: %s", reqs[0].Body)
		}
	})

	t.Run("calendar_list_events", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "list_calendar_events", nil)
		if err != nil {
			t.Fatalf("list_calendar_events failed: %v", err)
		}
		if !strings.Contains(res, "<untrusted_calendar>") || !strings.Contains(res, "Design Sync") {
			t.Fatalf("unexpected list_calendar_events output: %s", res)
		}
	})

	t.Run("calendar_create_event", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "create_calendar_event", map[string]interface{}{
			"title":      "Launch Review",
			"start_time": "2026-12-01 10:00",
		})
		if err != nil {
			t.Fatalf("create_calendar_event failed: %v", err)
		}
		if !strings.Contains(res, "evt-101") || !strings.Contains(res, "https://calendar.google.com/calendar/event?eid=evt-101") {
			t.Fatalf("unexpected create_calendar_event output: %s", res)
		}
	})

	t.Run("linkedin_publish_text", func(t *testing.T) {
		env := newE2EEnv(t)
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "post_linkedin_update", map[string]interface{}{
			"text": "Shipping faster with DUIT!",
		})
		if err != nil {
			t.Fatalf("post_linkedin_update failed: %v", err)
		}
		if !strings.Contains(res, "https://www.linkedin.com/feed/update/urn:li:share:998877/") {
			t.Fatalf("unexpected linkedin post output: %s", res)
		}
		reqs := env.router.RequestsForHost("api.linkedin.com")
		if len(reqs) != 2 || reqs[1].Headers.Get("LinkedIn-Version") == "" {
			t.Fatalf("expected LinkedIn-Version header on /rest/posts, got: %+v", reqs)
		}
	})

	t.Run("linkedin_publish_with_image", func(t *testing.T) {
		env := newE2EEnv(t)
		pngB64 := base64.StdEncoding.EncodeToString(makeTestPNGBytes(t))
		res, err := env.mgr.ExecuteAction(ctx, testAdminPhone, "post_linkedin_update", map[string]interface{}{
			"text":       "Visual demo",
			"image_b64":  pngB64,
			"image_mime": "image/png",
		})
		if err != nil {
			t.Fatalf("linkedin post with image failed: %v", err)
		}
		if !strings.Contains(res, "urn:li:share:998877") {
			t.Fatalf("unexpected linkedin image post output: %s", res)
		}
		reqs := env.router.RequestsForHost("api.linkedin.com")
		if len(reqs) != 4 {
			t.Fatalf("expected 4 LinkedIn calls (userinfo -> init -> put -> post), got %d", len(reqs))
		}
	})
}
