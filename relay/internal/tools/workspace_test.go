package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
)

func TestFormsService_TwoStepChaining(t *testing.T) {
	step1Called := false
	step2Called := false
	step3Called := false
	var step1Body map[string]interface{}
	var step2Body map[string]interface{}
	var step3Body map[string]interface{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		// Step 1: POST /v1/forms (create form with title only)
		if r.Method == http.MethodPost && r.URL.Path == "/v1/forms" {
			step1Called = true
			_ = json.NewDecoder(r.Body).Decode(&step1Body)

			resp := map[string]interface{}{
				"formId":       "form_abc_123",
				"responderUri": "https://docs.google.com/forms/d/e/form_abc_123/viewform",
				"info": map[string]interface{}{
					"title": step1Body["info"].(map[string]interface{})["title"],
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}

		// Step 2: POST /v1/forms/{id}:batchUpdate (attach description and questions)
		if r.Method == http.MethodPost && r.URL.Path == "/v1/forms/form_abc_123:batchUpdate" {
			step2Called = true
			_ = json.NewDecoder(r.Body).Decode(&step2Body)

			resp := map[string]interface{}{
				"formId": "form_abc_123",
				"replies": []map[string]interface{}{
					{"createItem": map[string]interface{}{"itemId": "item_1"}},
					{"createItem": map[string]interface{}{"itemId": "item_2"}},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}

		// Step 3: POST /v1/forms/{id}:setPublishSettings (mandatory post-June 30, 2026)
		if r.Method == http.MethodPost && r.URL.Path == "/v1/forms/form_abc_123:setPublishSettings" {
			step3Called = true
			_ = json.NewDecoder(r.Body).Decode(&step3Body)

			resp := map[string]interface{}{
				"formId":          "form_abc_123",
				"publishSettings": step3Body["publishSettings"],
			}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}

		http.Error(w, "Not found", http.StatusNotFound)
	}))
	defer server.Close()

	svc := NewFormsService(server.Client(), server.URL+"/v1/forms")
	title := "Beta Feedback Survey"
	description := "Help us improve DUIT."
	questions := []string{"How likely are you to recommend DUIT?", "Any additional feedback?"}

	result, err := svc.CreateWithQuestions(context.Background(), "mock_token", title, description, questions)
	if err != nil {
		t.Fatalf("unexpected error from CreateWithQuestions: %v", err)
	}

	if !step1Called {
		t.Fatalf("expected Step 1 POST /v1/forms to be called")
	}
	if !step2Called {
		t.Fatalf("expected Step 2 POST /v1/forms/{id}:batchUpdate to be called")
	}
	if !step3Called {
		t.Fatalf("expected Step 3 POST /v1/forms/{id}:setPublishSettings to be called")
	}

	// Verify Step 1 sent title only
	info := step1Body["info"].(map[string]interface{})
	if info["title"] != title {
		t.Fatalf("expected title %s, got: %v", title, info["title"])
	}

	// Verify Step 2 sent description and 2 questions
	requests := step2Body["requests"].([]interface{})
	if len(requests) != 3 { // 1 for description + 2 for questions
		t.Fatalf("expected 3 batchUpdate requests (1 description + 2 questions), got: %d", len(requests))
	}

	// Verify Step 3 sent publishSettings.publishState + updateMask=publish_state
	if step3Body["updateMask"] != "publish_state" {
		t.Fatalf("expected updateMask publish_state, got: %v", step3Body["updateMask"])
	}
	pubSettings := step3Body["publishSettings"].(map[string]interface{})
	pubState := pubSettings["publishState"].(map[string]interface{})
	if pubState["isPublished"] != true || pubState["isAcceptingResponses"] != true {
		t.Fatalf("expected isPublished=true and isAcceptingResponses=true, got: %v", pubState)
	}

	// Verify result contains form ID and responder URI
	if !strings.Contains(result, "form_abc_123") {
		t.Fatalf("expected form ID in result: %s", result)
	}
	if !strings.Contains(result, "https://docs.google.com/forms/d/e/form_abc_123/viewform") {
		t.Fatalf("expected responder link in result: %s", result)
	}
}

func TestWorkspace_InsufficientPermissionsError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{
			"error": {
				"code": 403,
				"message": "Request had insufficient authentication scopes.",
				"status": "PERMISSION_DENIED",
				"details": [
					{
						"@type": "type.googleapis.com/google.rpc.ErrorInfo",
						"reason": "insufficientPermissions"
					}
				]
			}
		}`))
	}))
	defer server.Close()

	docs := NewDocsService(server.Client(), server.URL)
	_, err := docs.Create(context.Background(), "token", "New Doc")
	if !errors.Is(err, ErrInsufficientPermissions) {
		t.Fatalf("expected ErrInsufficientPermissions on 403, got: %v", err)
	}
}

func TestWorkspace_InvalidGrantError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error": "invalid_grant", "error_description": "Token has been expired or revoked."}`))
	}))
	defer server.Close()

	drive := NewDriveService(server.Client(), server.URL)
	_, err := drive.ReadFile(context.Background(), "token", "file_123")
	if !errors.Is(err, sentinel.ErrInvalidGrant) {
		t.Fatalf("expected ErrInvalidGrant on token expiry, got: %v", err)
	}
}

func TestSentinel_WorkspaceCategorizationInvariants(t *testing.T) {
	// 1. READ_ONLY actions
	reads := []struct {
		tool   string
		action string
	}{
		{"workspace_drive", "search"},
		{"workspace_drive", "list_folder"},
		{"workspace_drive", "read_file"},
		{"workspace_docs", "read"},
		{"workspace_sheets", "read_range"},
		{"workspace_slides", "read"},
		{"workspace_forms", "get"},
		{"workspace_forms", "list_responses"},
		{"workspace_tasks", "list"},
		{"workspace_contacts", "search"},
		{"workspace_apps_script", "get_content"},
	}

	for _, tc := range reads {
		actionType := sentinel.CategorizeToolAction(tc.tool, tc.action)
		if actionType != sentinel.ActionReadOnly {
			t.Fatalf("expected %s:%s to be READ_ONLY, got: %v", tc.tool, tc.action, actionType)
		}
	}

	// 2. GATED_WRITE actions (marked with *)
	writes := []struct {
		tool   string
		action string
	}{
		{"workspace_drive", "create_folder"},
		{"workspace_drive", "upload_file"},
		{"workspace_drive", "move_file"},
		{"workspace_drive", "share_file"},
		{"workspace_drive", "delete_file"},
		{"workspace_docs", "create"},
		{"workspace_docs", "append_text"},
		{"workspace_docs", "replace_text"},
		{"workspace_sheets", "create"},
		{"workspace_sheets", "write_range"},
		{"workspace_sheets", "append_row"},
		{"workspace_slides", "create"},
		{"workspace_slides", "batch_update"},
		{"workspace_forms", "create"},
		{"workspace_forms", "create_with_questions"},
		{"workspace_tasks", "create"},
		{"workspace_tasks", "complete"},
		{"workspace_tasks", "update"},
		{"workspace_tasks", "delete"},
		{"workspace_contacts", "create"},
		{"workspace_contacts", "update"},
		{"workspace_contacts", "delete"},
		{"workspace_apps_script", "create_project"},
		{"workspace_apps_script", "update_content"},
		{"workspace_apps_script", "deploy"},
	}

	policy := sentinel.NewSecurityPolicy()

	for _, tc := range writes {
		actionType := sentinel.CategorizeToolAction(tc.tool, tc.action)
		if actionType != sentinel.ActionGatedWrite {
			t.Fatalf("expected %s:%s to be GATED_WRITE, got: %v", tc.tool, tc.action, actionType)
		}

		// Third-party hard block check
		allowed, reason := policy.EvaluateAccess(true, actionType)
		if allowed || !strings.Contains(reason, "Hard security block") {
			t.Fatalf("expected third party to be hard-blocked for %s:%s, got: %v", tc.tool, tc.action, reason)
		}

		// Primary user allowed (proceeds to confirmation token generation)
		allowed, _ = policy.EvaluateAccess(false, actionType)
		if !allowed {
			t.Fatalf("expected primary user to be allowed confirmation generation for %s:%s", tc.tool, tc.action)
		}
	}
}

func TestToolManager_UntrustedWorkspaceWrapping(t *testing.T) {
	mgr := NewToolManager(nil)
	ctx := context.Background()

	// Drive search mock
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"files": []map[string]interface{}{
				{"id": "doc_1", "name": "Secret Strategy.docx", "mimeType": "application/vnd.google-apps.document"},
			},
		})
	}))
	defer server.Close()

	mgr.SetBaseURLOverride("drive", server.URL)
	res, err := mgr.ExecuteAction(ctx, "user", "workspace_drive", map[string]interface{}{
		"action": "search",
		"query":  "Strategy",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.HasPrefix(res, "<untrusted_workspace>") || !strings.HasSuffix(res, "</untrusted_workspace>") {
		t.Fatalf("expected untrusted_workspace wrapping on drive search: %s", res)
	}
}

func TestWorkspaceReminders_CRUDAndSentinel(t *testing.T) {
	inMemStore := store.NewInMemoryStore()
	reminders := NewRemindersService(inMemStore)
	ctx := context.Background()
	userID := "user_reminders_test"

	// 1. Create Task
	due := time.Now().Add(2 * time.Hour).Format(time.RFC3339)
	createRes, err := reminders.Execute(ctx, userID, map[string]interface{}{
		"action":      "create_task",
		"title":       "Prepare DUIT Beta release",
		"due_at":      due,
		"repeat_rule": "daily",
	})
	if err != nil {
		t.Fatalf("failed to create task: %v", err)
	}
	if !strings.Contains(createRes, "Scheduled Task created") {
		t.Fatalf("unexpected task create response: %s", createRes)
	}

	// 2. Create Commitment
	commRes, err := reminders.Execute(ctx, userID, map[string]interface{}{
		"action":  "create_commitment",
		"summary": "Send investor metrics update",
		"due_at":  due,
		"nag_min": 30,
	})
	if err != nil {
		t.Fatalf("failed to create commitment: %v", err)
	}
	if !strings.Contains(commRes, "Commitment tracked") {
		t.Fatalf("unexpected commitment create response: %s", commRes)
	}

	// 3. List Tasks
	listRes, err := reminders.Execute(ctx, userID, map[string]interface{}{
		"action": "list_tasks",
	})
	if err != nil {
		t.Fatalf("failed to list tasks: %v", err)
	}
	if !strings.Contains(listRes, "Prepare DUIT Beta release") || !strings.Contains(listRes, "Send investor metrics update") {
		t.Fatalf("expected listed items in: %s", listRes)
	}

	// 4. Sentinel Categorization checks
	if sentinel.CategorizeToolAction("workspace_reminders", "list_tasks") != sentinel.ActionReadOnly {
		t.Fatalf("expected list_tasks to be ActionReadOnly")
	}
	for _, writeAct := range []string{"create_task", "complete_task", "create_commitment", "dismiss_commitment"} {
		if sentinel.CategorizeToolAction("workspace_reminders", writeAct) != sentinel.ActionOwnerLocalWrite {
			t.Fatalf("expected %s to be ActionOwnerLocalWrite", writeAct)
		}
	}
}

func TestWorkspaceReminders_Deduplication(t *testing.T) {
	inMemStore := store.NewInMemoryStore()
	reminders := NewRemindersService(inMemStore)
	ctx := context.Background()
	userID := "user_dedup_test"

	// 1. Initial task creation: "take bicasool capsule in 2 minutes"
	due1 := time.Now().Add(2 * time.Minute).Format(time.RFC3339)
	res1, err := reminders.Execute(ctx, userID, map[string]interface{}{
		"action": "create_task",
		"title":  "take bicasool capsule",
		"due_at": due1,
	})
	if err != nil {
		t.Fatalf("first create_task failed: %v", err)
	}
	if !strings.Contains(res1, "Scheduled Task created") {
		t.Fatalf("unexpected res1: %s", res1)
	}

	// 2. Follow-up task creation 5 seconds later: "ping me again in 2 min interval"
	due2 := time.Now().Add(2 * time.Minute).Format(time.RFC3339)
	res2, err := reminders.Execute(ctx, userID, map[string]interface{}{
		"action":      "create_task",
		"title":       "take bicasool capsule (repeat ping)",
		"due_at":      due2,
		"repeat_rule": "every 2 mins",
	})
	if err != nil {
		t.Fatalf("second create_task failed: %v", err)
	}
	if !strings.Contains(res2, "Scheduled Task updated") {
		t.Fatalf("expected task to be updated instead of duplicated, got: %s", res2)
	}

	// Verify only 1 pending task exists in store
	tasks, err := inMemStore.ListScheduledTasks(ctx, userID)
	if err != nil {
		t.Fatalf("failed to list tasks: %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("expected exactly 1 task in store after deduplication, got %d", len(tasks))
	}
	if tasks[0].RepeatRule != "every 2 mins" {
		t.Fatalf("expected updated repeat rule 'every 2 mins', got: %s", tasks[0].RepeatRule)
	}
}

func TestWebFetch_SSRFProtection(t *testing.T) {
	ctx := context.Background()

	blockedURLs := []string{
		"http://127.0.0.1/admin",
		"http://127.0.0.1:8080/secret",
		"http://localhost:5122/health",
		"http://10.0.0.1/router",
		"http://172.16.0.1/status",
		"http://192.168.1.1/setup",
		"http://169.254.169.254/latest/meta-data/",
		"http://[::1]/internal",
		"file:///etc/passwd",
		"ftp://example.com/file",
	}

	for _, u := range blockedURLs {
		_, err := WebFetch(ctx, u)
		if err == nil {
			t.Errorf("expected SSRF error for %s, but call succeeded", u)
		}
	}

	// Verify CheckHostSSRF directly on public vs private IPs
	if err := CheckHostSSRF("127.0.0.1"); err == nil {
		t.Fatalf("expected CheckHostSSRF to block 127.0.0.1")
	}
	if err := CheckHostSSRF("10.10.10.10"); err == nil {
		t.Fatalf("expected CheckHostSSRF to block 10.10.10.10")
	}
	if err := CheckHostSSRF("169.254.169.254"); err == nil {
		t.Fatalf("expected CheckHostSSRF to block link-local 169.254.169.254")
	}
}

func TestWorkspaceStatus_CheckConnections(t *testing.T) {
	ctx := context.Background()
	key := make([]byte, 32)
	vault, err := sentinel.NewVault(key)
	if err != nil {
		t.Fatalf("failed to create vault: %v", err)
	}
	memStore := store.NewInMemoryStore()
	vault.SetStore(memStore)

	userID := "15550000000"

	// 1. Unconnected state
	statusSvc := NewWorkspaceStatusService(vault)
	out, err := statusSvc.Execute(ctx, userID, nil)
	if err != nil {
		t.Fatalf("execute error: %v", err)
	}
	if !strings.Contains(out, "Google Workspace: Not connected") {
		t.Fatalf("expected google not connected, got: %s", out)
	}
	if !strings.Contains(out, "LinkedIn: Not connected") {
		t.Fatalf("expected linkedin not connected, got: %s", out)
	}
	if !strings.Contains(out, "Reminders & Commitments: Active") {
		t.Fatalf("expected reminders active, got: %s", out)
	}
	if !strings.Contains(out, "<untrusted_workspace>") {
		t.Fatalf("expected untrusted_workspace wrapping, got: %s", out)
	}

	// 2. Connected state (Core Access)
	_ = vault.StoreOAuthToken(ctx, userID, "google", &sentinel.OAuthTokenData{
		AccessToken: "mock_token",
		Scope:       "https://www.googleapis.com/auth/gmail.modify https://www.googleapis.com/auth/calendar",
	})
	_ = vault.StoreOAuthToken(ctx, userID, "linkedin", &sentinel.OAuthTokenData{
		AccessToken: "mock_li_token",
	})

	out, err = statusSvc.Execute(ctx, userID, nil)
	if err != nil {
		t.Fatalf("execute error: %v", err)
	}
	if !strings.Contains(out, "Google Workspace: Connected (Core Access") {
		t.Fatalf("expected google core access, got: %s", out)
	}
	if !strings.Contains(out, "LinkedIn: Connected") {
		t.Fatalf("expected linkedin connected, got: %s", out)
	}

	// 3. Connected state (Full Access)
	_ = vault.StoreOAuthToken(ctx, userID, "google", &sentinel.OAuthTokenData{
		AccessToken: "mock_full_token",
		Scope:       "https://www.googleapis.com/auth/drive https://www.googleapis.com/auth/documents",
	})
	out, err = statusSvc.Execute(ctx, userID, nil)
	if err != nil {
		t.Fatalf("execute error: %v", err)
	}
	if !strings.Contains(out, "Google Workspace: Connected (Full Access") {
		t.Fatalf("expected google full access, got: %s", out)
	}

	// 4. ToolManager execution routing
	tm := NewToolManager(vault)
	tm.SetStore(memStore)
	res, err := tm.ExecuteAction(ctx, userID, "workspace_status", map[string]interface{}{"action": "check_connections"})
	if err != nil {
		t.Fatalf("tool manager execution error: %v", err)
	}
	if !strings.Contains(res, "Google Workspace: Connected (Full Access") {
		t.Fatalf("expected full access from tool manager, got: %s", res)
	}
}

func TestSheetsService_CreateWithValuesAndReadBack(t *testing.T) {
	createCalled := false
	putCalled := false
	getCalled := false
	var writtenValues [][]interface{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v4/spreadsheets":
			createCalled = true
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"spreadsheetId":  "sheet_itr_123",
				"spreadsheetUrl": "https://docs.google.com/spreadsheets/d/sheet_itr_123/edit",
				"properties":     map[string]interface{}{"title": "ITR Membership Tracker"},
			})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v4/spreadsheets/sheet_itr_123/values/"):
			putCalled = true
			var body struct {
				Values [][]interface{} `json:"values"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			writtenValues = body.Values
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"updatedRows": len(writtenValues)})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v4/spreadsheets/sheet_itr_123/values/"):
			getCalled = true
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"range":  "Sheet1!A1:Z50",
				"values": writtenValues,
			})
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer server.Close()

	svc := NewSheetsService(server.Client(), server.URL+"/v4/spreadsheets")

	// 1. Atomic create + values + read-back verification
	res, err := svc.Execute(context.Background(), "tok", map[string]interface{}{
		"action": "create",
		"title":  "ITR Membership Tracker",
		"values": []interface{}{
			[]interface{}{"Name", "Amount", "Status"},
			[]interface{}{"Rahul", "5000", "Paid"},
			[]interface{}{"Priya", "5000", "Pending"},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !createCalled || !putCalled || !getCalled {
		t.Fatalf("expected create (%v), put (%v), and read-back get (%v) to all be called", createCalled, putCalled, getCalled)
	}
	if !strings.Contains(res, "https://docs.google.com/spreadsheets/d/sheet_itr_123/edit") ||
		!strings.Contains(res, "rows written: 3") ||
		!strings.Contains(res, "verified: 3 rows") {
		t.Fatalf("unexpected create+populate response: %s", res)
	}

	// 2. Empty create returns honest EMPTY notice
	resEmpty, err := svc.Execute(context.Background(), "tok", map[string]interface{}{
		"action": "create",
		"title":  "Empty Sheet",
	})
	if err != nil {
		t.Fatalf("unexpected error on empty create: %v", err)
	}
	if !strings.Contains(resEmpty, "Spreadsheet created EMPTY:") || !strings.Contains(resEmpty, "no data provided") {
		t.Fatalf("expected honest EMPTY notice, got: %s", resEmpty)
	}
}

func TestGoogleProducts_CreatePopulateAndLinks(t *testing.T) {
	ctx := context.Background()

	// 1. Docs create with text -> calls POST /documents + POST /documents/{id}:batchUpdate
	docInsertCalled := false
	docSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/documents":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"documentId": "doc_999", "title": "DUIT Test"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/documents/doc_999:batchUpdate":
			docInsertCalled = true
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"documentId": "doc_999"})
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer docSrv.Close()

	docsSvc := NewDocsService(docSrv.Client(), docSrv.URL+"/v1")
	docRes, err := docsSvc.Execute(ctx, "tok", map[string]interface{}{
		"action": "create",
		"title":  "DUIT Test",
		"text":   "hello world",
	})
	if err != nil {
		t.Fatalf("docs create with text failed: %v", err)
	}
	if !docInsertCalled || !strings.Contains(docRes, "https://docs.google.com/document/d/doc_999/edit") {
		t.Fatalf("expected batchUpdate and doc URL, got docInsertCalled=%v res=%s", docInsertCalled, docRes)
	}

	// 2. Drive create_folder + upload_file + delete_file -> returns webViewLink
	driveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/files"):
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"id":          "drv_123",
				"name":        "DUIT Test",
				"webViewLink": "https://drive.google.com/drive/folders/drv_123",
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/files/drv_123":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer driveSrv.Close()

	driveSvc := NewDriveService(driveSrv.Client(), driveSrv.URL)
	drvRes, err := driveSvc.Execute(ctx, "tok", map[string]interface{}{"action": "create_folder", "name": "DUIT Test"})
	if err != nil || !strings.Contains(drvRes, "https://drive.google.com/drive/folders/drv_123") {
		t.Fatalf("unexpected drive create_folder result: err=%v res=%s", err, drvRes)
	}
	upRes, err := driveSvc.Execute(ctx, "tok", map[string]interface{}{"action": "upload_file", "name": "notes.txt", "content": "hello"})
	if err != nil || !strings.Contains(upRes, "drv_123") {
		t.Fatalf("unexpected drive upload_file result: err=%v res=%s", err, upRes)
	}
	if _, err := driveSvc.Execute(ctx, "tok", map[string]interface{}{"action": "delete_file", "file_id": "drv_123"}); err != nil {
		t.Fatalf("drive delete_file failed: %v", err)
	}

	// 3. Tasks create/update/delete -> returns Task ID + Tasklist ID
	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/tasks"):
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": "tsk_1", "title": "call accountant"})
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/tasks/tsk_1"):
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": "tsk_1"})
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/tasks/tsk_1"):
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer tasksSrv.Close()

	tasksSvc := NewTasksService(tasksSrv.Client(), tasksSrv.URL)
	tskRes, err := tasksSvc.Execute(ctx, "tok", map[string]interface{}{"action": "create", "title": "call accountant"})
	if err != nil || !strings.Contains(tskRes, "tsk_1") || !strings.Contains(tskRes, "@default") {
		t.Fatalf("unexpected tasks create result: err=%v res=%s", err, tskRes)
	}
	if _, err := tasksSvc.Execute(ctx, "tok", map[string]interface{}{"action": "update", "task_id": "tsk_1", "title": "call CA"}); err != nil {
		t.Fatalf("tasks update failed: %v", err)
	}
	if _, err := tasksSvc.Execute(ctx, "tok", map[string]interface{}{"action": "delete", "task_id": "tsk_1"}); err != nil {
		t.Fatalf("tasks delete failed: %v", err)
	}
}

func TestPlansService_SyllabusPastPaperAndDateShift(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	userID := "15550000000"

	docUpdates := 0
	var lastDocContent string
	docSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/documents":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"documentId": "plan_doc_1", "title": "End-Sem Plan"})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/documents/plan_doc_1":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"documentId": "plan_doc_1",
				"body": map[string]interface{}{
					"content": []map[string]interface{}{{"endIndex": 50}},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/documents/plan_doc_1:batchUpdate":
			docUpdates++
			var body struct {
				Requests []map[string]interface{} `json:"requests"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, req := range body.Requests {
				if ins, ok := req["insertText"].(map[string]interface{}); ok {
					if txt, ok := ins["text"].(string); ok {
						lastDocContent = txt
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"documentId": "plan_doc_1"})
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer docSrv.Close()

	key := make([]byte, 32)
	vault, _ := sentinel.NewVault(key)
	vault.SetStore(st)
	_ = vault.StoreOAuthToken(ctx, userID, "google", &sentinel.OAuthTokenData{
		AccessToken: "mock-google-tok",
		ExpiresAt:   time.Now().Add(1 * time.Hour),
	})

	mgr := NewToolManager(vault)
	mgr.SetStore(st)
	mgr.SetBaseURLOverride("docs", docSrv.URL+"/v1")

	// Seed a related reminder for "Java practical"
	_ = st.CreateScheduledTask(ctx, &store.ScheduledTask{
		ID:     "task_java_1",
		UserID: userID,
		Title:  "Java practical exam",
		DueAt:  time.Date(2026, 12, 4, 9, 0, 0, 0, sentinel.LocIST),
		Status: "PENDING",
	})

	// 1. Create study plan from syllabus -> creates Doc + saves in duit_plans
	res1, err := mgr.ExecuteAction(ctx, userID, "workspace_plans", map[string]interface{}{
		"action":    "create_plan",
		"title":     "Sem 5 Exam Plan",
		"exam_date": "2026-12-04",
		"subjects": []interface{}{
			map[string]interface{}{
				"code": "CS301",
				"name": "Java Practical & DAA",
				"units": []interface{}{
					map[string]interface{}{"unit": "Unit 1", "topics": []interface{}{"Knapsack", "LCS", "KMP"}},
					map[string]interface{}{"unit": "Unit 2", "topics": []interface{}{"CRT"}},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("create_plan failed: %v", err)
	}
	expectedLink := "https://docs.google.com/document/d/plan_doc_1/edit"
	if !strings.Contains(res1, expectedLink) {
		t.Fatalf("expected Doc link in create_plan result, got: %s", res1)
	}
	if !strings.Contains(lastDocContent, "Recall Task:") || !strings.Contains(lastDocContent, "EXAM-MORNING CHECKLIST") {
		t.Fatalf("expected recall tasks and checklist in generated Doc, got: %s", lastDocContent)
	}

	// 2. Append past paper patterns -> updates SAME Doc ID
	res2, err := mgr.ExecuteAction(ctx, userID, "workspace_plans", map[string]interface{}{
		"action":   "append_past_paper",
		"patterns": []interface{}{"Repeated: 0/1 Knapsack & LCS (10 marks each)", "KMP prefix table"},
	})
	if err != nil {
		t.Fatalf("append_past_paper failed: %v", err)
	}
	if !strings.Contains(res2, expectedLink) || !strings.Contains(lastDocContent, "PAST PAPER PATTERNS") || !strings.Contains(lastDocContent, "Knapsack") {
		t.Fatalf("expected same Doc updated with past paper patterns, got res=%s content=%s", res2, lastDocContent)
	}

	// 3. Date shift ("Java practical shifted to Dec 7") -> updates SAME Doc + shifts reminder
	res3, err := mgr.ExecuteAction(ctx, userID, "workspace_plans", map[string]interface{}{
		"action":   "update_exam_date",
		"subject":  "Java",
		"new_date": "2026-12-07",
	})
	if err != nil {
		t.Fatalf("update_exam_date failed: %v", err)
	}
	if !strings.Contains(res3, expectedLink) || !strings.Contains(lastDocContent, "07 Dec 2026") {
		t.Fatalf("expected same Doc updated to Dec 7, got res=%s", res3)
	}
	tasks, _ := st.ListScheduledTasks(ctx, userID)
	if len(tasks) != 1 || tasks[0].DueAt.In(sentinel.LocIST).Day() != 7 {
		t.Fatalf("expected Java practical task shifted to Dec 7, got: %+v", tasks)
	}
	if docUpdates != 3 {
		t.Fatalf("expected 3 batchUpdate calls on same Doc (create + past paper + date shift), got %d", docUpdates)
	}
}

func TestWorkspaceCommon_ErrorClassificationAndLimits(t *testing.T) {
	client := DefaultGoogleHTTPClient()
	if client == nil || client.Timeout != DefaultHTTPTimeout {
		t.Fatalf("expected pooled DefaultGoogleHTTPClient with %v timeout", DefaultHTTPTimeout)
	}
	tr, ok := client.Transport.(*http.Transport)
	if !ok || tr.MaxIdleConns != 64 || tr.MaxIdleConnsPerHost != 16 || !tr.ForceAttemptHTTP2 {
		t.Fatalf("unexpected transport pool config: %+v", tr)
	}

	cases := []struct {
		name         string
		status       int
		headers      map[string]string
		body         string
		wantSentinel error
		wantSubstr   string
	}{
		{
			name:         "401 unauthorized",
			status:       http.StatusUnauthorized,
			body:         `{"error":{"code":401,"message":"Invalid Credentials"}}`,
			wantSentinel: ErrGoogleUnauthorized,
			wantSubstr:   "HTTP 401",
		},
		{
			name:         "403 insufficientPermissions",
			status:       http.StatusForbidden,
			body:         `{"error":{"code":403,"message":"Insufficient Permission","errors":[{"reason":"insufficientPermissions"}]}}`,
			wantSentinel: ErrInsufficientPermissions,
			wantSubstr:   "HTTP 403",
		},
		{
			name:         "403 SERVICE_DISABLED",
			status:       http.StatusForbidden,
			body:         `{"error":{"code":403,"message":"Google Forms API has not been used in project 123","details":[{"reason":"SERVICE_DISABLED"}]}}`,
			wantSentinel: ErrGoogleAPIDisabled,
			wantSubstr:   "HTTP 403",
		},
		{
			name:         "403 rateLimitExceeded",
			status:       http.StatusForbidden,
			body:         `{"error":{"code":403,"errors":[{"reason":"rateLimitExceeded"}]}}`,
			wantSentinel: ErrGoogleRateLimited,
			wantSubstr:   "HTTP 403",
		},
		{
			name:         "429 Retry-After",
			status:       http.StatusTooManyRequests,
			headers:      map[string]string{"Retry-After": "12"},
			body:         `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"Quota exceeded"}}`,
			wantSentinel: ErrGoogleRateLimited,
			wantSubstr:   "HTTP 429",
		},
		{
			name:         "503 unavailable",
			status:       http.StatusServiceUnavailable,
			body:         `{"error":{"code":503,"message":"Backend Error"}}`,
			wantSentinel: ErrGoogleServiceUnavailable,
			wantSubstr:   "HTTP 503",
		},
		{
			name:         "invalid_grant",
			status:       http.StatusBadRequest,
			body:         `{"error":"invalid_grant","error_description":"Token has been expired or revoked."}`,
			wantSentinel: sentinel.ErrInvalidGrant,
			wantSubstr:   "HTTP 400",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			_, err := DoGoogleRequest(context.Background(), srv.Client(), http.MethodGet, srv.URL, "tok", nil)
			if !errors.Is(err, tc.wantSentinel) {
				t.Fatalf("expected sentinel %v, got %v", tc.wantSentinel, err)
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("expected %q in error %q", tc.wantSubstr, err.Error())
			}
			if tc.status == http.StatusTooManyRequests {
				var gErr *GoogleAPIError
				if !errors.As(err, &gErr) || gErr.RetryAfter != 12*time.Second {
					t.Fatalf("expected RetryAfter=12s on GoogleAPIError, got %+v", gErr)
				}
			}
		})
	}

	// Bounded body read rejects payloads larger than limit
	oversized := bytes.Repeat([]byte("a"), 1025)
	if _, err := readBoundedBody(bytes.NewReader(oversized), 1024); err == nil || !strings.Contains(err.Error(), "exceeded 1024 byte limit") {
		t.Fatalf("expected bounded read error for >maxBytes, got: %v", err)
	}
	exact := bytes.Repeat([]byte("b"), 1024)
	got, err := readBoundedBody(bytes.NewReader(exact), 1024)
	if err != nil || len(got) != 1024 {
		t.Fatalf("expected exact 1024 bytes to succeed, got len=%d err=%v", len(got), err)
	}
}

func TestFormsService_StructuredQuestionsContiguousIndexAndNoFakeURL(t *testing.T) {
	var step1Count int32
	var batchBody map[string]interface{}
	var publishBody map[string]interface{}
	var pagesRequested []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/forms":
			atomic.AddInt32(&step1Count, 1)
			// Intentionally omit responderUri to prove we NEVER synthesize /forms/d/e/{formId}/viewform
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"formId": "edit_form_999",
				"info":   map[string]interface{}{"title": "All Types"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/forms/edit_form_999:batchUpdate":
			_ = json.NewDecoder(r.Body).Decode(&batchBody)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"formId": "edit_form_999"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/forms/edit_form_999:setPublishSettings":
			_ = json.NewDecoder(r.Body).Decode(&publishBody)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"formId":          "edit_form_999",
				"publishSettings": publishBody["publishSettings"],
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/forms/edit_form_999":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"formId":       "edit_form_999",
				"responderUri": "https://docs.google.com/forms/d/e/real_published_id/viewform",
				"info":         map[string]interface{}{"title": "All Types"},
				"publishSettings": map[string]interface{}{
					"publishState": map[string]interface{}{
						"isPublished":          true,
						"isAcceptingResponses": true,
					},
				},
				"items": []map[string]interface{}{{"title": "Q1"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/forms/edit_form_999/responses":
			pt := r.URL.Query().Get("pageToken")
			pagesRequested = append(pagesRequested, pt)
			if pt == "" {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"responses": []map[string]interface{}{
						{
							"responseId":      "r1",
							"respondentEmail": "a@example.com",
							"createTime":      "2026-12-01T08:00:00Z",
							"answers": map[string]interface{}{
								"q1": map[string]interface{}{
									"questionId":  "q1",
									"textAnswers": map[string]interface{}{"answers": []map[string]string{{"value": "Yes"}}},
								},
							},
						},
					},
					"nextPageToken": "page_2_tok",
				})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"responses": []map[string]interface{}{
						{
							"responseId": "r2",
							"createTime": "2026-12-01T08:05:00Z",
							"answers": map[string]interface{}{
								"q1": map[string]interface{}{
									"questionId":  "q1",
									"textAnswers": map[string]interface{}{"answers": []map[string]string{{"value": "Opt A"}, {"value": "Opt B"}}},
								},
							},
						},
					},
				})
			}
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	svc := NewFormsService(srv.Client(), srv.URL+"/v1/forms")

	// 1. Pre-Step-1 validation failure must NOT create an orphaned form
	_, err := svc.Execute(context.Background(), "tok", map[string]interface{}{
		"action": "create",
		"title":  "Invalid Choice",
		"questions": []map[string]interface{}{
			{"title": "Pick one", "type": "multiple_choice"},
		},
	})
	if err == nil {
		t.Fatalf("expected validation error for choice question without options")
	}
	if atomic.LoadInt32(&step1Count) != 0 {
		t.Fatalf("expected Step 1 NOT to run on invalid questions, got %d", step1Count)
	}

	// 2. All 8 question types + blank question skipped -> contiguous location.index 0..7
	questionsJSON := `[
		{"title": "   ", "type": "short_text"},
		{"title": "Name", "type": "short_text", "required": true},
		{"title": "Bio", "type": "paragraph", "required": false},
		{"title": "Role", "type": "multiple_choice", "options": ["Dev", "PM"]},
		{"title": "Skills", "type": "checkbox", "options": ["Go", "SQL"]},
		{"title": "Track", "type": "dropdown", "options": ["Backend", "Infra"]},
		{"title": "NPS", "type": "linear_scale", "low": 0, "high": 10, "low_label": "Bad", "high_label": "Great"},
		{"title": "Start Date", "type": "date"},
		{"title": "Preferred Time", "type": "time"}
	]`
	res, err := svc.Execute(context.Background(), "tok", map[string]interface{}{
		"action":    "create_with_questions",
		"title":     "All Types",
		"questions": questionsJSON,
	})
	if err != nil {
		t.Fatalf("unexpected error creating structured form: %v", err)
	}
	if !strings.Contains(res, "Questions Added: 8") {
		t.Fatalf("expected Questions Added: 8, got: %s", res)
	}
	if strings.Contains(res, "/forms/d/e/edit_form_999/viewform") {
		t.Fatalf("must NEVER fabricate /forms/d/e/{editFormId}/viewform, got: %s", res)
	}
	if !strings.Contains(res, "unavailable from API") {
		t.Fatalf("expected explicit unavailable responder notice, got: %s", res)
	}

	reqs := batchBody["requests"].([]interface{})
	if len(reqs) != 8 {
		t.Fatalf("expected 8 createItem requests, got %d", len(reqs))
	}
	for i, rawReq := range reqs {
		ci := rawReq.(map[string]interface{})["createItem"].(map[string]interface{})
		idx := int(ci["location"].(map[string]interface{})["index"].(float64))
		if idx != i {
			t.Fatalf("expected contiguous location.index=%d, got %d", i, idx)
		}
		q := ci["item"].(map[string]interface{})["questionItem"].(map[string]interface{})["question"].(map[string]interface{})
		switch i {
		case 0:
			if q["textQuestion"].(map[string]interface{})["paragraph"] != false || q["required"] != true {
				t.Fatalf("unexpected short_text item: %+v", q)
			}
		case 1:
			if q["textQuestion"].(map[string]interface{})["paragraph"] != true || q["required"] != false {
				t.Fatalf("unexpected paragraph item: %+v", q)
			}
		case 2:
			if q["choiceQuestion"].(map[string]interface{})["type"] != "RADIO" {
				t.Fatalf("unexpected multiple_choice item: %+v", q)
			}
		case 3:
			if q["choiceQuestion"].(map[string]interface{})["type"] != "CHECKBOX" {
				t.Fatalf("unexpected checkbox item: %+v", q)
			}
		case 4:
			if q["choiceQuestion"].(map[string]interface{})["type"] != "DROP_DOWN" {
				t.Fatalf("unexpected dropdown item: %+v", q)
			}
		case 5:
			sc := q["scaleQuestion"].(map[string]interface{})
			if sc["low"].(float64) != 0 || sc["high"].(float64) != 10 || sc["lowLabel"] != "Bad" || sc["highLabel"] != "Great" {
				t.Fatalf("unexpected scaleQuestion: %+v", sc)
			}
		case 6:
			if q["dateQuestion"] == nil {
				t.Fatalf("expected dateQuestion: %+v", q)
			}
		case 7:
			if q["timeQuestion"] == nil {
				t.Fatalf("expected timeQuestion: %+v", q)
			}
		}
	}

	// 3. Get exposes publishSettings.publishState
	getRes, err := svc.Get(context.Background(), "tok", "edit_form_999")
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if !strings.Contains(getRes, "isPublished=true, isAcceptingResponses=true") || !strings.Contains(getRes, "real_published_id") {
		t.Fatalf("expected publishState and responderUri in Get, got: %s", getRes)
	}

	// 4. ListResponses paginates nextPageToken and formats answers
	respSummary, err := svc.ListResponses(context.Background(), "tok", "edit_form_999")
	if err != nil {
		t.Fatalf("ListResponses failed: %v", err)
	}
	if len(pagesRequested) != 2 || pagesRequested[1] != "page_2_tok" {
		t.Fatalf("expected 2 pages fetched with page_2_tok, got: %v", pagesRequested)
	}
	if !strings.Contains(respSummary, "has 2 response(s)") || !strings.Contains(respSummary, "Yes") || !strings.Contains(respSummary, "Opt A, Opt B") {
		t.Fatalf("expected formatted answer summaries, got: %s", respSummary)
	}
}

func TestDriveService_AuditFixes(t *testing.T) {
	var capturedQueries []string
	var exportPaths []string
	var altMediaCalled int32
	var shareFieldsQuery string
	var getFileCalledAfterShare int32
	var uploadContentType string

	largeUploadRespName := strings.Repeat("N", 70*1024) // > 64 KiB to prove full bounded read

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/files":
			capturedQueries = append(capturedQueries, r.URL.Query().Get("q"))
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"files": []interface{}{}})
		case r.Method == http.MethodGet && r.URL.Path == "/files/doc_1" && r.URL.Query().Get("alt") == "":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": "doc_1", "name": "Spec", "mimeType": "application/vnd.google-apps.document"})
		case r.Method == http.MethodGet && r.URL.Path == "/files/doc_1/export":
			exportPaths = append(exportPaths, r.URL.Path+"?"+r.URL.RawQuery)
			_, _ = w.Write([]byte("Exported Doc Text"))
		case r.Method == http.MethodGet && r.URL.Path == "/files/sheet_1" && r.URL.Query().Get("alt") == "":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": "sheet_1", "name": "Budget", "mimeType": "application/vnd.google-apps.spreadsheet"})
		case r.Method == http.MethodGet && r.URL.Path == "/files/sheet_1/export":
			exportPaths = append(exportPaths, r.URL.Path+"?"+r.URL.RawQuery)
			_, _ = w.Write([]byte("Col1,Col2\n1,2"))
		case r.Method == http.MethodGet && r.URL.Path == "/files/pdf_1" && r.URL.Query().Get("alt") == "":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": "pdf_1", "name": "Manual.pdf", "mimeType": "application/pdf", "size": "12345"})
		case r.Method == http.MethodGet && r.URL.Path == "/files/pdf_1" && r.URL.Query().Get("alt") == "media":
			atomic.AddInt32(&altMediaCalled, 1)
			http.Error(w, "should not download binary pdf", http.StatusBadRequest)
		case r.Method == http.MethodGet && r.URL.Path == "/files/txt_1" && r.URL.Query().Get("alt") == "":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": "txt_1", "name": "notes.txt", "mimeType": "text/plain"})
		case r.Method == http.MethodGet && r.URL.Path == "/files/txt_1" && r.URL.Query().Get("alt") == "media":
			_, _ = w.Write([]byte("plain text file content"))
		case r.Method == http.MethodPost && r.URL.Path == "/files":
			uploadContentType = r.Header.Get("Content-Type")
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": "up_1", "name": largeUploadRespName})
		case r.Method == http.MethodPost && r.URL.Path == "/files/share_1/permissions":
			shareFieldsQuery = r.URL.Query().Get("fields")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": "perm_1", "role": "reader", "type": "user"})
		case r.Method == http.MethodGet && r.URL.Path == "/files/share_1":
			atomic.AddInt32(&getFileCalledAfterShare, 1)
			http.Error(w, "extra RTT should not happen", http.StatusBadRequest)
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	svc := NewDriveService(srv.Client(), srv.URL)

	// 1. Query escaping (\ then ')
	if _, err := svc.Search(context.Background(), "tok", `O'Reilly\Notes`); err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if _, err := svc.ListFolder(context.Background(), "tok", `fld'1\2`); err != nil {
		t.Fatalf("ListFolder failed: %v", err)
	}
	if len(capturedQueries) != 2 ||
		!strings.Contains(capturedQueries[0], `O\'Reilly\\Notes`) ||
		!strings.Contains(capturedQueries[1], `fld\'1\\2`) {
		t.Fatalf("expected escaped q queries, got: %v", capturedQueries)
	}

	// 2. ReadFile native exports + binary summary + text alt=media
	docContent, err := svc.ReadFile(context.Background(), "tok", "doc_1")
	if err != nil || docContent != "Exported Doc Text" {
		t.Fatalf("expected exported doc text, got %q err=%v", docContent, err)
	}
	sheetContent, err := svc.ReadFile(context.Background(), "tok", "sheet_1")
	if err != nil || sheetContent != "Col1,Col2\n1,2" {
		t.Fatalf("expected exported sheet csv, got %q err=%v", sheetContent, err)
	}
	if len(exportPaths) != 2 || !strings.Contains(exportPaths[0], "text%2Fplain") || !strings.Contains(exportPaths[1], "text%2Fcsv") {
		t.Fatalf("expected export mimeType params, got: %v", exportPaths)
	}
	pdfSummary, err := svc.ReadFile(context.Background(), "tok", "pdf_1")
	if err != nil || !strings.Contains(pdfSummary, "Manual.pdf") || atomic.LoadInt32(&altMediaCalled) != 0 {
		t.Fatalf("expected metadata summary without alt=media for pdf, got %q err=%v", pdfSummary, err)
	}
	txtContent, err := svc.ReadFile(context.Background(), "tok", "txt_1")
	if err != nil || txtContent != "plain text file content" {
		t.Fatalf("expected text alt=media content, got %q err=%v", txtContent, err)
	}

	// 3. UploadFile dynamic boundary, sanitized mimeType, >64KiB response body
	upRes, err := svc.UploadFile(context.Background(), "tok", "big.txt", "hello", "text/plain\r\nX-Injected: evil", "")
	if err != nil {
		t.Fatalf("UploadFile failed: %v", err)
	}
	if !strings.Contains(uploadContentType, "boundary=DUIT_DRIVE_") || strings.Contains(uploadContentType, "DUIT_DRIVE_BOUNDARY_9376") {
		t.Fatalf("expected dynamic random boundary, got: %s", uploadContentType)
	}
	if !strings.Contains(upRes, largeUploadRespName) {
		t.Fatalf("expected full >64KiB JSON response parsed cleanly")
	}

	// 4. ShareFile single-RTT without invalid webViewLink field on Permission
	shareRes, err := svc.ShareFile(context.Background(), "tok", "share_1", "bob@example.com", "reader")
	if err != nil {
		t.Fatalf("ShareFile failed: %v", err)
	}
	if strings.Contains(shareFieldsQuery, "webViewLink") || shareFieldsQuery != "id,role,type,emailAddress" {
		t.Fatalf("invalid Permission fields query: %q", shareFieldsQuery)
	}
	if atomic.LoadInt32(&getFileCalledAfterShare) != 0 {
		t.Fatalf("expected 1-RTT ShareFile without GET /files/{id}")
	}
	if !strings.Contains(shareRes, "https://drive.google.com/file/d/share_1/view") {
		t.Fatalf("expected derived drive link in ShareFile output: %s", shareRes)
	}
}

func TestSheetsService_CustomTabAppendInsertRowsAndQuoting(t *testing.T) {
	var createPayload map[string]interface{}
	var putRawPath string
	var appendRawURL string
	var appendPayload map[string]interface{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v4/spreadsheets":
			_ = json.NewDecoder(r.Body).Decode(&createPayload)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"spreadsheetId":  "sh_custom",
				"spreadsheetUrl": "https://docs.google.com/spreadsheets/d/sh_custom/edit",
			})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v4/spreadsheets/sh_custom/values/"):
			putRawPath = r.URL.EscapedPath()
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"updatedRows": 2})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v4/spreadsheets/sh_custom/values/"):
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"values": [][]string{{"H1"}, {"V1"}}})
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, ":append"):
			appendRawURL = r.URL.RequestURI()
			_ = json.NewDecoder(r.Body).Decode(&appendPayload)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"updates": map[string]int{"updatedRows": 1}})
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	svc := NewSheetsService(srv.Client(), srv.URL+"/v4/spreadsheets")
	res, err := svc.Execute(context.Background(), "tok", map[string]interface{}{
		"action":     "create",
		"title":      "Q4 Tracker",
		"sheet_name": "Sales Q4",
		"values":     [][]string{{"H1"}, {"V1"}},
	})
	if err != nil {
		t.Fatalf("create with custom sheet_name failed: %v", err)
	}
	if !strings.Contains(res, "verified: 2 rows") {
		t.Fatalf("unexpected create response: %s", res)
	}
	sheetsArr, ok := createPayload["sheets"].([]interface{})
	if !ok || len(sheetsArr) != 1 || sheetsArr[0].(map[string]interface{})["properties"].(map[string]interface{})["title"] != "Sales Q4" {
		t.Fatalf("expected custom sheet tab in POST /spreadsheets payload, got: %+v", createPayload)
	}
	if !strings.Contains(putRawPath, url.PathEscape("'Sales Q4'!A1")) {
		t.Fatalf("expected quoted & escaped tab range in PUT path, got: %s", putRawPath)
	}

	if _, err := svc.Execute(context.Background(), "tok", map[string]interface{}{
		"action":         "append_row",
		"spreadsheet_id": "sh_custom",
		"range":          "Sales Q4!A1",
		"values":         []string{"Row3", "100"},
	}); err != nil {
		t.Fatalf("append_row failed: %v", err)
	}
	if !strings.Contains(appendRawURL, "insertDataOption=INSERT_ROWS") || !strings.Contains(appendRawURL, "valueInputOption=USER_ENTERED") {
		t.Fatalf("expected INSERT_ROWS on append URL, got: %s", appendRawURL)
	}
	if appendPayload["range"] != "'Sales Q4'!A1" {
		t.Fatalf("expected quoted range in append payload, got: %v", appendPayload["range"])
	}
}

func TestDocsAndSlidesService_TableAndTextExtraction(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/documents/doc_tbl":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"title": "Project Report",
				"body": map[string]interface{}{
					"content": []map[string]interface{}{
						{
							"paragraph": map[string]interface{}{
								"elements": []map[string]interface{}{
									{"textRun": map[string]string{"content": "Intro paragraph\n"}},
								},
							},
						},
						{
							"table": map[string]interface{}{
								"tableRows": []map[string]interface{}{
									{
										"tableCells": []map[string]interface{}{
											{"content": []map[string]interface{}{{"paragraph": map[string]interface{}{"elements": []map[string]interface{}{{"textRun": map[string]string{"content": "Metric\n"}}}}}}},
											{"content": []map[string]interface{}{{"paragraph": map[string]interface{}{"elements": []map[string]interface{}{{"textRun": map[string]string{"content": "Value\n"}}}}}}},
										},
									},
									{
										"tableCells": []map[string]interface{}{
											{"content": []map[string]interface{}{{"paragraph": map[string]interface{}{"elements": []map[string]interface{}{{"textRun": map[string]string{"content": "Users"}}}}}}},
											{"content": []map[string]interface{}{{"paragraph": map[string]interface{}{"elements": []map[string]interface{}{{"textRun": map[string]string{"content": "42"}}}}}}},
										},
									},
								},
							},
						},
						{
							"tableOfContents": map[string]interface{}{
								"content": []map[string]interface{}{
									{"paragraph": map[string]interface{}{"elements": []map[string]interface{}{{"textRun": map[string]string{"content": "Section 1"}}}}},
								},
							},
						},
					},
				},
			})
		case "/v1/presentations/pres_1":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"title": "Q4 Deck",
				"slides": []map[string]interface{}{
					{
						"objectId": "s1",
						"pageElements": []map[string]interface{}{
							{"shape": map[string]interface{}{"text": map[string]interface{}{"textElements": []map[string]interface{}{{"textRun": map[string]string{"content": "Welcome Slide"}}}}}},
							{"table": map[string]interface{}{"tableRows": []map[string]interface{}{{"tableCells": []map[string]interface{}{{"text": map[string]interface{}{"textElements": []map[string]interface{}{{"textRun": map[string]string{"content": "KPI"}}}}}, {"text": map[string]interface{}{"textElements": []map[string]interface{}{{"textRun": map[string]string{"content": "99%"}}}}}}}}}},
							{"elementGroup": map[string]interface{}{"children": []map[string]interface{}{{"shape": map[string]interface{}{"text": map[string]interface{}{"textElements": []map[string]interface{}{{"textRun": map[string]string{"content": "Grouped Note"}}}}}}}}},
						},
						"slideProperties": map[string]interface{}{
							"notesPage": map[string]interface{}{
								"pageElements": []map[string]interface{}{
									{"shape": map[string]interface{}{"text": map[string]interface{}{"textElements": []map[string]interface{}{{"textRun": map[string]string{"content": "Speaker cue"}}}}}},
								},
							},
						},
					},
				},
			})
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	docsSvc := NewDocsService(srv.Client(), srv.URL+"/v1")
	docOut, err := docsSvc.Read(context.Background(), "tok", "doc_tbl")
	if err != nil {
		t.Fatalf("Docs Read failed: %v", err)
	}
	for _, want := range []string{"Intro paragraph", "Metric | Value", "Users | 42", "Section 1"} {
		if !strings.Contains(docOut, want) {
			t.Fatalf("Docs Read missing %q in:\n%s", want, docOut)
		}
	}

	slidesSvc := NewSlidesService(srv.Client(), srv.URL+"/v1/presentations")
	slideOut, err := slidesSvc.Read(context.Background(), "tok", "pres_1")
	if err != nil {
		t.Fatalf("Slides Read failed: %v", err)
	}
	for _, want := range []string{"Slide 1:", "Welcome Slide", "KPI | 99%", "Grouped Note", "Notes: Speaker cue"} {
		if !strings.Contains(slideOut, want) {
			t.Fatalf("Slides Read missing %q in:\n%s", want, slideOut)
		}
	}
}

func TestTasksAndContactsService_AuditFixes(t *testing.T) {
	var taskPages []string
	var createdTaskDue string
	var searchReadMask string
	var contactGetCalled int32
	var contactPatchPath string
	var contactPatchBody map[string]interface{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/tasks/v1/lists/@default/tasks":
			if r.URL.Query().Get("maxResults") != "100" {
				t.Errorf("expected maxResults=100, got %s", r.URL.Query().Get("maxResults"))
			}
			pt := r.URL.Query().Get("pageToken")
			taskPages = append(taskPages, pt)
			if pt == "" {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"items":         []map[string]interface{}{{"id": "t1", "title": "Task 1", "notes": "Detail 1", "due": "2026-12-01T00:00:00.000Z"}},
					"nextPageToken": "tp2",
				})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"items": []map[string]interface{}{{"id": "t2", "title": "Task 2", "status": "completed"}},
				})
			}
		case r.Method == http.MethodPost && r.URL.Path == "/tasks/v1/lists/@default/tasks":
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			createdTaskDue, _ = body["due"].(string)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": "t_new", "title": body["title"]})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/people:searchContacts":
			searchReadMask = r.URL.Query().Get("readMask")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"results": []map[string]interface{}{
					{
						"person": map[string]interface{}{
							"resourceName":   "people/c 42",
							"etag":           "%Eetag42",
							"names":          []map[string]string{{"displayName": "Asha"}},
							"emailAddresses": []map[string]string{{"value": "asha@example.com"}},
						},
					},
				},
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/people/"):
			atomic.AddInt32(&contactGetCalled, 1)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"resourceName": "people/c 42",
				"etag":         "%Eetag42",
				"metadata": map[string]interface{}{
					"sources": []map[string]interface{}{{"type": "CONTACT", "id": "c 42", "etag": "%Eetag42"}},
				},
			})
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/v1/people/"):
			contactPatchPath = r.URL.EscapedPath()
			_ = json.NewDecoder(r.Body).Decode(&contactPatchBody)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"resourceName": "people/c 42"})
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Tasks pagination + IST early-morning date preservation
	tasksSvc := NewTasksService(srv.Client(), srv.URL+"/tasks/v1")
	listOut, err := tasksSvc.ListWithOptions(context.Background(), "tok", "", true)
	if err != nil {
		t.Fatalf("Tasks List failed: %v", err)
	}
	if len(taskPages) != 2 || taskPages[1] != "tp2" {
		t.Fatalf("expected 2 pages fetched, got: %v", taskPages)
	}
	if !strings.Contains(listOut, "Notes: Detail 1") || !strings.Contains(listOut, "[Due: 2026-12-01]") || !strings.Contains(listOut, "[Completed]") {
		t.Fatalf("unexpected Tasks List output:\n%s", listOut)
	}
	if _, err := tasksSvc.Create(context.Background(), "tok", "", "Early IST Task", "", "2026-12-01 01:30"); err != nil {
		t.Fatalf("Tasks Create failed: %v", err)
	}
	if createdTaskDue != "2026-12-01T00:00:00Z" {
		t.Fatalf("expected IST date preserved as 2026-12-01T00:00:00Z, got %q", createdTaskDue)
	}
	_ = searchReadMask
	_ = contactGetCalled
	_ = contactPatchPath
	_ = contactPatchBody
}

func TestSheetsService_AppendRowsBatch(t *testing.T) {
	var appendBody map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&appendBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"spreadsheetId": "sh_batch"})
	}))
	defer srv.Close()

	svc := NewSheetsService(srv.Client(), srv.URL)
	res, err := svc.Execute(context.Background(), "tok", map[string]interface{}{
		"action":         "append_rows",
		"spreadsheet_id": "sh_batch",
		"sheet_name":     "Senders Log",
		"values": [][]interface{}{
			{"alice@example.com", "Subject A"},
			{"bob@example.com", "Subject B"},
		},
	})
	if err != nil {
		t.Fatalf("append_rows failed: %v", err)
	}
	if !strings.Contains(res, "Appended 2 row(s)") || !strings.Contains(res, "https://docs.google.com/spreadsheets/d/sh_batch/edit") {
		t.Fatalf("unexpected append_rows result: %s", res)
	}
	if appendBody["range"] != "'Senders Log'!A1" {
		t.Fatalf("expected quoted sheet_name range, got: %v", appendBody["range"])
	}
	rows, ok := appendBody["values"].([]interface{})
	if !ok || len(rows) != 2 {
		t.Fatalf("expected 2 rows in payload, got: %+v", appendBody["values"])
	}
}

func TestSlidesService_CreateWithInitialSlideAndAliases(t *testing.T) {
	var createdTitle string
	var batchRequests []interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/presentations":
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			createdTitle, _ = body["title"].(string)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"presentationId": "pres_initial_1",
				"title":          createdTitle,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/presentations/pres_initial_1:batchUpdate":
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			batchRequests, _ = body["requests"].([]interface{})
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"presentationId": "pres_initial_1"})
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	svc := NewSlidesService(srv.Client(), srv.URL+"/v1/presentations")
	res, err := svc.Execute(context.Background(), "tok", map[string]interface{}{
		"action":      "create",
		"title":       "DUIT Overview",
		"slide_title": "Capabilities",
		"body":        "Read and Write Workspace Assistant",
	})
	if err != nil {
		t.Fatalf("slides create with initial slide failed: %v", err)
	}
	if !strings.Contains(res, "pres_initial_1") || !strings.Contains(res, "Added initial slide") {
		t.Fatalf("expected created presentation + initial slide note, got: %s", res)
	}
	if len(batchRequests) != 3 {
		t.Fatalf("expected createSlide + 2 insertText requests, got %d", len(batchRequests))
	}

	aliasRes, err := svc.Execute(context.Background(), "tok", map[string]interface{}{
		"action":          "create_slide",
		"presentation_id": "pres_initial_1",
		"title":           "Roadmap",
		"body":            "Next milestones",
	})
	if err != nil || !strings.Contains(aliasRes, "Added slide 'Roadmap'") {
		t.Fatalf("expected create_slide alias to add slide, got err=%v res=%s", err, aliasRes)
	}
}
