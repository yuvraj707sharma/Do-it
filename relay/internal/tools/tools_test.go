package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
)

func setupMockGoogleServer(t *testing.T) (*httptest.Server, *ToolManager) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/messages/send"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id": "msg_sent_123"}`))
		case strings.Contains(r.URL.Path, "/messages/msg1"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id": "msg1", "snippet": "Hey, let's catch up.", "payload": {"headers": [{"name": "From", "value": "partner@example.com"}, {"name": "Subject", "value": "Catch up"}]}}`))
		case strings.Contains(r.URL.Path, "/messages"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"messages": [{"id": "msg1"}]}`))
		case strings.Contains(r.URL.Path, "/calendars/primary/events/") && r.Method == http.MethodGet:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id": "event_created_123", "htmlLink": "https://calendar.google.com/calendar/event?eid=event_created_123"}`))
		case strings.Contains(r.URL.Path, "/calendars/primary/events") && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id": "event_created_123", "htmlLink": "https://calendar.google.com/calendar/event?eid=event_created_123"}`))
		case strings.Contains(r.URL.Path, "/calendars/primary/events"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"items": [{"summary": "Demo Event", "start": {"dateTime": "2026-11-26T10:00:00+05:30"}}]}`))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))

	key := make([]byte, 32)
	vault, _ := sentinel.NewVault(key)
	memStore := store.NewInMemoryStore()
	vault.SetStore(memStore)
	_ = vault.StoreOAuthToken(context.Background(), "user_test", "google", &sentinel.OAuthTokenData{
		AccessToken:  "mock-token-xyz",
		RefreshToken: "mock-refresh-xyz",
		TokenType:    "Bearer",
		ExpiresIn:    3600,
		ExpiresAt:    time.Now().Add(1 * time.Hour),
		Scope:        "full",
	})

	mgr := NewToolManager(vault)
	mgr.SetBaseURLOverride("gmail", srv.URL)
	mgr.SetBaseURLOverride("calendar", srv.URL)

	return srv, mgr
}

func TestToolManager_ReadsAndWrites(t *testing.T) {
	srv, mgr := setupMockGoogleServer(t)
	defer srv.Close()

	ctx := context.Background()
	userID := "user_test"

	// Read emails
	emails, err := mgr.ReadEmails(ctx, userID)
	if err != nil || len(emails) == 0 {
		t.Fatalf("failed to read emails: %v", err)
	}
	if !strings.Contains(emails, "partner@example.com") {
		t.Fatalf("expected real email from partner@example.com, got: %s", emails)
	}

	// Read calendar
	cal, err := mgr.ListCalendarEvents(ctx, userID)
	if err != nil || len(cal) == 0 {
		t.Fatalf("failed to list calendar: %v", err)
	}
	if !strings.Contains(cal, "Demo Event") {
		t.Fatalf("expected Demo Event, got: %s", cal)
	}

	// Write email -> returns real Gmail message ID
	msgID, err := mgr.SendEmail(ctx, userID, "to@example.com", "Test", "Body")
	if err != nil {
		t.Fatalf("failed to send email: %v", err)
	}
	if msgID != "msg_sent_123" {
		t.Fatalf("expected Gmail message ID msg_sent_123, got %q", msgID)
	}

	// Create event -> returns htmlLink after read-back
	calRes, err := mgr.CreateCalendarEvent(ctx, userID, "Demo Event", "10:00 AM")
	if err != nil {
		t.Fatalf("failed to create calendar event: %v", err)
	}
	if !strings.Contains(calRes, "https://calendar.google.com/calendar/event?eid=event_created_123") {
		t.Fatalf("expected htmlLink in calendar result, got: %s", calRes)
	}

	// Strict unparseable time must fail instead of defaulting to now+1h
	if _, err := mgr.CreateCalendarEvent(ctx, userID, "Bad Time Event", "sometime nextish"); err == nil {
		t.Fatalf("expected error on unparseable start_time")
	}

	// Disconnected user returns structured error
	_, err = mgr.ReadEmails(ctx, "unconnected_user")
	if err == nil || !strings.Contains(err.Error(), "not connected") {
		t.Fatalf("expected not connected error for unauthed user, got: %v", err)
	}
}

func TestDetectToolIntent(t *testing.T) {
	// Invariant: Natural language queries return empty, routing directly to the LLM!
	intent, _ := DetectToolIntent("what is my schedule for today?")
	if intent != "" {
		t.Fatalf("natural language should not be hijacked, expected empty, got: %s", intent)
	}

	intent, _ = DetectToolIntent("please read my recent emails")
	if intent != "" {
		t.Fatalf("natural language should not be hijacked, expected empty, got: %s", intent)
	}

	intent, _ = DetectToolIntent("Remind me in 2 mins to check my logs")
	if intent != "" {
		t.Fatalf("reminder natural language should not be hijacked, expected empty, got: %s", intent)
	}

	// Structured invocations are detected
	intent, params := DetectToolIntent(`TOOL: workspace_reminders: {"action": "create_task", "title": "check logs"}`)
	if intent != "workspace_reminders" || params == nil {
		t.Fatalf("expected workspace_reminders with params, got: %s", intent)
	}

	intent, params = DetectToolIntent(`TOOL: read_emails: {"limit": 5}`)
	if intent != "read_emails" || params == nil {
		t.Fatalf("expected read_emails, got: %s", intent)
	}

	intent, params = DetectToolIntent(`TOOL: post_linkedin_update: {"text": "Launching DUIT Beta today"}`)
	if intent != "post_linkedin_update" || params == nil {
		t.Fatalf("expected post_linkedin_update, got: %s", intent)
	}
	if text, ok := params["text"].(string); !ok || !strings.Contains(text, "Launching DUIT Beta today") {
		t.Fatalf("expected post text, got: %v", params["text"])
	}
}

func TestUntrustedWrappers(t *testing.T) {
	srv, mgr := setupMockGoogleServer(t)
	defer srv.Close()

	ctx := context.Background()

	emails, err := mgr.ReadEmails(ctx, "user_test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(emails, "<untrusted_email>") || !strings.HasSuffix(emails, "</untrusted_email>") {
		t.Fatalf("emails missing untrusted_email tags: %s", emails)
	}

	cal, err := mgr.ListCalendarEvents(ctx, "user_test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(cal, "<untrusted_calendar>") || !strings.HasSuffix(cal, "</untrusted_calendar>") {
		t.Fatalf("calendar missing untrusted_calendar tags: %s", cal)
	}
}

func TestNoMockDataInProductionCode(t *testing.T) {
	// Unit test proving zero hardcoded mock email/workspace strings exist anywhere in relay outside *_test.go
	relayRoot := filepath.Clean(filepath.Join("..", ".."))
	forbidden := []string{
		"alex@investor.com",
		"alerts@cloud.com",
		"alerts@example.test",
		"Q3 Follow-up",
		"Database backup completed",
	}

	checkedFiles := 0
	err := filepath.WalkDir(relayRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "dist" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		checkedFiles++
		content := string(data)
		for _, needle := range forbidden {
			if strings.Contains(content, needle) {
				t.Errorf("hardcoded mock string %q found in production file: %s", needle, path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("failed walking relay repository: %v", err)
	}
	if checkedFiles == 0 {
		t.Fatalf("expected to scan production Go files under %s", relayRoot)
	}
}

func TestWorkspaceReminders_RelativeDurationParsing(t *testing.T) {
	cases := []struct {
		input string
		min   time.Duration
		max   time.Duration
	}{
		{"2m", 90 * time.Second, 150 * time.Second},
		{"2 mins", 90 * time.Second, 150 * time.Second},
		{"in 2 mins", 90 * time.Second, 150 * time.Second},
		{"1 hr", 58 * time.Minute, 62 * time.Minute},
		{"30 secs", 25 * time.Second, 35 * time.Second},
	}

	for _, tc := range cases {
		before := time.Now()
		parsed, err := parseDateTime(tc.input)
		if err != nil || parsed.IsZero() {
			t.Fatalf("expected valid non-zero time for %q, got err=%v", tc.input, err)
		}
		delta := parsed.Sub(before)
		if delta < tc.min || delta > tc.max {
			t.Fatalf("duration delta for %q = %v, expected within [%v, %v]", tc.input, delta, tc.min, tc.max)
		}
	}
}

func TestRequiresSearchGrounding(t *testing.T) {
	// Excluded (internal/notes/routine/commands)
	if RequiresSearchGrounding("read my emails") {
		t.Fatalf("email query should not require search grounding")
	}
	if RequiresSearchGrounding("what is on my calendar today?") {
		t.Fatalf("calendar query should not require search grounding")
	}
	if RequiresSearchGrounding("status") {
		t.Fatalf("status should not require search grounding")
	}
	if RequiresSearchGrounding("set a reminder to call mom") {
		t.Fatalf("reminder should not require search grounding")
	}

	// Included (live market/news/prices)
	if !RequiresSearchGrounding("what is the current price of gold?") {
		t.Fatalf("gold price query should require search grounding")
	}
	if !RequiresSearchGrounding("what are the latest news headlines today?") {
		t.Fatalf("news headlines query should require search grounding")
	}
	if !RequiresSearchGrounding("who won the match today?") {
		t.Fatalf("who won query should require search grounding")
	}
}

func TestPublishLinkedInPostWithMedia(t *testing.T) {
	ctx := context.Background()

	// 1. Unconfigured vault MUST return an error (never fake success)
	mgrNoVault := NewToolManager(nil)
	if _, err := mgrNoVault.PublishLinkedInPostWithMedia(ctx, "15550000000", "Testing post", []byte("fake_image_data"), "image/jpeg"); err == nil {
		t.Fatalf("expected error when vault is unconfigured, got nil")
	}

	// Helper to set up mock LinkedIn server + vault
	setupLinkedIn := func(handler http.HandlerFunc) (*httptest.Server, *ToolManager) {
		srv := httptest.NewServer(handler)
		key := make([]byte, 32)
		vault, _ := sentinel.NewVault(key)
		memStore := store.NewInMemoryStore()
		vault.SetStore(memStore)
		_ = vault.StoreOAuthToken(ctx, "15550000000", "linkedin", &sentinel.OAuthTokenData{
			AccessToken: "li_mock_token",
			ExpiresAt:   time.Now().Add(1 * time.Hour),
		})
		mgr := NewToolManager(vault)
		mgr.SetBaseURLOverride("linkedin", srv.URL)
		return srv, mgr
	}

	// 2. Image upload HTTP 500 MUST return error and NOT publish
	postCalledOnUploadErr := false
	var srvErr *httptest.Server
	srvErr, mgrErr := setupLinkedIn(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/userinfo":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"sub":"member_123"}`))
		case r.URL.Path == "/rest/images":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"value":{"uploadUrl":"` + srvErr.URL + `/upload-bin","image":"urn:li:image:abc"}}`))
		case r.URL.Path == "/upload-bin":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`upload storage failed`))
		case r.URL.Path == "/rest/posts":
			postCalledOnUploadErr = true
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	defer srvErr.Close()

	if _, err := mgrErr.PublishLinkedInPostWithMedia(ctx, "15550000000", "Testing image fail", []byte("fake_image_data"), "image/jpeg"); err == nil {
		t.Fatalf("expected error when image upload returns HTTP 500")
	} else if !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("expected HTTP 500 in error, got: %v", err)
	}
	if postCalledOnUploadErr {
		t.Fatalf("post must NOT be called when image upload fails")
	}

	// 3. Successful post returns 201 + X-RestLi-Id -> real URL
	var srvOK *httptest.Server
	srvOK, mgrOK := setupLinkedIn(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/userinfo":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"sub":"member_123"}`))
		case r.URL.Path == "/rest/images":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"value":{"uploadUrl":"` + srvOK.URL + `/upload-bin","image":"urn:li:image:abc"}}`))
		case r.URL.Path == "/upload-bin":
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == "/rest/posts":
			w.Header().Set("X-RestLi-Id", "urn:li:share:7890123")
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	defer srvOK.Close()

	b64 := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	res, err := mgrOK.ExecuteAction(ctx, "15550000000", "post_linkedin_update", map[string]interface{}{
		"text":       "Hello LinkedIn with image",
		"image_b64":  b64,
		"image_mime": "image/png",
	})
	if err != nil {
		t.Fatalf("unexpected execute error: %v", err)
	}
	expectedURL := "https://www.linkedin.com/feed/update/urn:li:share:7890123/"
	if !strings.Contains(res, expectedURL) {
		t.Fatalf("expected real LinkedIn URL %s, got: %s", expectedURL, res)
	}

	// 4. Text-only post returning 201 with NO URN MUST fail
	srvNoURN, mgrNoURN := setupLinkedIn(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/userinfo":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"sub":"member_123"}`))
		case "/rest/posts":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	defer srvNoURN.Close()

	if _, err := mgrNoURN.PublishLinkedInPost(ctx, "15550000000", "No URN test"); err == nil || !strings.Contains(err.Error(), "no URN") {
		t.Fatalf("expected no URN error, got: %v", err)
	}
}

func TestExecuteAction_ParallelDifferentResources(t *testing.T) {
	ctx := context.Background()
	var activeConcurrent int32
	var maxConcurrent int32
	var sameSheetActive int32
	var sameSheetMax int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		cur := atomic.AddInt32(&activeConcurrent, 1)
		for {
			old := atomic.LoadInt32(&maxConcurrent)
			if cur <= old || atomic.CompareAndSwapInt32(&maxConcurrent, old, cur) {
				break
			}
		}
		if strings.Contains(r.URL.Path, "sheet_same") {
			sc := atomic.AddInt32(&sameSheetActive, 1)
			for {
				old := atomic.LoadInt32(&sameSheetMax)
				if sc <= old || atomic.CompareAndSwapInt32(&sameSheetMax, old, sc) {
					break
				}
			}
			time.Sleep(50 * time.Millisecond)
			atomic.AddInt32(&sameSheetActive, -1)
		} else {
			time.Sleep(60 * time.Millisecond)
		}
		atomic.AddInt32(&activeConcurrent, -1)

		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/documents"):
			_, _ = w.Write([]byte(`{"documentId":"doc_p1","title":"P1"}`))
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/files"):
			_, _ = w.Write([]byte(`{"id":"drv_p2","name":"P2","webViewLink":"https://drive.google.com/drive/folders/drv_p2"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/spreadsheets":
			_, _ = w.Write([]byte(`{"spreadsheetId":"sht_p3","spreadsheetUrl":"https://docs.google.com/spreadsheets/d/sht_p3/edit"}`))
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "sheet_same"):
			_, _ = w.Write([]byte(`{"updatedRows":1}`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "sheet_same"):
			_, _ = w.Write([]byte(`{"values":[["A"]]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	key := make([]byte, 32)
	vault, _ := sentinel.NewVault(key)
	st := store.NewInMemoryStore()
	vault.SetStore(st)
	_ = vault.StoreOAuthToken(ctx, "u1", "google", &sentinel.OAuthTokenData{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)})

	mgr := NewToolManager(vault)
	mgr.SetBaseURLOverride("docs", srv.URL)
	mgr.SetBaseURLOverride("drive", srv.URL)
	mgr.SetBaseURLOverride("sheets", srv.URL+"/spreadsheets")

	// 1. Different resources (Docs, Drive, Sheets create) run concurrently (maxConcurrent >= 2)
	var wg sync.WaitGroup
	errs := make([]error, 3)
	wg.Add(3)
	go func() {
		defer wg.Done()
		_, errs[0] = mgr.ExecuteAction(ctx, "u1", "workspace_docs", map[string]interface{}{"action": "create", "title": "P1"})
	}()
	go func() {
		defer wg.Done()
		_, errs[1] = mgr.ExecuteAction(ctx, "u1", "workspace_drive", map[string]interface{}{"action": "create_folder", "name": "P2"})
	}()
	go func() {
		defer wg.Done()
		_, errs[2] = mgr.ExecuteAction(ctx, "u1", "workspace_sheets", map[string]interface{}{"action": "create", "title": "P3"})
	}()
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("parallel call %d failed: %v", i, e)
		}
	}
	if atomic.LoadInt32(&maxConcurrent) < 2 {
		t.Fatalf("expected different resources to run in parallel (maxConcurrent >= 2), got %d", atomic.LoadInt32(&maxConcurrent))
	}

	// 2. Same resource (spreadsheet_id=sheet_same) MUST serialize (sameSheetMax == 1)
	var wgSame sync.WaitGroup
	wgSame.Add(2)
	for i := 0; i < 2; i++ {
		go func() {
			defer wgSame.Done()
			_, err := mgr.ExecuteAction(ctx, "u1", "workspace_sheets", map[string]interface{}{
				"action":         "write_range",
				"spreadsheet_id": "sheet_same",
				"range":          "Sheet1!A1",
				"values":         []interface{}{[]interface{}{"A"}},
			})
			if err != nil {
				t.Errorf("same-resource write failed: %v", err)
			}
		}()
	}
	wgSame.Wait()
	if atomic.LoadInt32(&sameSheetMax) != 1 {
		t.Fatalf("expected same-resource writes to serialize (sameSheetMax == 1), got %d", atomic.LoadInt32(&sameSheetMax))
	}
}

func TestGmail_SendEmailSecurityAndEncoding(t *testing.T) {
	var rawEncoded string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/gmail/v1/users/me/messages/send" {
			var body struct {
				Raw string `json:"raw"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			rawEncoded = body.Raw
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "gmail_msg_42"})
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	ctx := context.Background()
	key := make([]byte, 32)
	vault, _ := sentinel.NewVault(key)
	st := store.NewInMemoryStore()
	vault.SetStore(st)
	_ = vault.StoreOAuthToken(ctx, "u_mail", "google", &sentinel.OAuthTokenData{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)})

	mgr := NewToolManager(vault)
	mgr.SetBaseURLOverride("gmail", srv.URL)

	// Empty recipient rejected
	if _, err := mgr.SendEmail(ctx, "u_mail", "   \r\n", "Hello", "Body"); err == nil {
		t.Fatalf("expected error for empty recipient")
	}

	// CRLF injection stripped, MIME-Version + RFC 2047 UTF-8 subject + RawURLEncoding
	msgID, err := mgr.SendEmail(ctx, "u_mail", "alice@example.com\r\nBcc: evil@attacker.com", "Café ☕\r\nX-Injected: bad", "Hello!")
	if err != nil || msgID != "gmail_msg_42" {
		t.Fatalf("SendEmail failed: id=%q err=%v", msgID, err)
	}
	if strings.Contains(rawEncoded, "=") {
		t.Fatalf("expected unpadded base64.RawURLEncoding (no '='), got: %s", rawEncoded)
	}
	decodedBytes, err := base64.RawURLEncoding.DecodeString(rawEncoded)
	if err != nil {
		t.Fatalf("RawURLEncoding decode failed: %v", err)
	}
	decoded := string(decodedBytes)
	if strings.Contains(decoded, "\r\nBcc:") || strings.Contains(decoded, "\r\nX-Injected:") {
		t.Fatalf("CRLF header injection was not stripped:\n%s", decoded)
	}
	if !strings.Contains(decoded, "MIME-Version: 1.0\r\n") {
		t.Fatalf("missing MIME-Version: 1.0 header:\n%s", decoded)
	}
	expectedSubj := "Subject: " + mime.BEncoding.Encode("utf-8", "Café ☕X-Injected: bad") + "\r\n"
	if !strings.Contains(decoded, expectedSubj) {
		t.Fatalf("expected RFC 2047 encoded subject %q in:\n%s", expectedSubj, decoded)
	}
}

func TestCalendar_DetailsSingleRTTAndListTimeMax(t *testing.T) {
	var postBody map[string]interface{}
	var getEventCalled int32
	var listQuery string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/calendars/primary/events":
			_ = json.NewDecoder(r.Body).Decode(&postBody)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"id":       "evt_1rtt",
				"htmlLink": "https://calendar.google.com/calendar/event?eid=evt_1rtt",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/calendars/primary/events/evt_1rtt":
			atomic.AddInt32(&getEventCalled, 1)
			http.Error(w, "extra GET RTT should not occur", http.StatusBadRequest)
		case r.Method == http.MethodGet && r.URL.Path == "/calendars/primary/events":
			listQuery = r.URL.RawQuery
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"items": []interface{}{}})
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	key := make([]byte, 32)
	vault, _ := sentinel.NewVault(key)
	st := store.NewInMemoryStore()
	vault.SetStore(st)
	_ = vault.StoreOAuthToken(ctx, "u_cal", "google", &sentinel.OAuthTokenData{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)})

	mgr := NewToolManager(vault)
	mgr.SetBaseURLOverride("calendar", srv.URL)

	// Invalid end_time <= start_time rejected
	if _, err := mgr.ExecuteAction(ctx, "u_cal", "create_calendar_event", map[string]interface{}{
		"title":      "Bad Range",
		"start_time": "2026-12-01 11:00",
		"end_time":   "2026-12-01 10:00",
	}); err == nil {
		t.Fatalf("expected error when end_time <= start_time")
	}

	res, err := mgr.ExecuteAction(ctx, "u_cal", "create_calendar_event", map[string]interface{}{
		"title":       "Design Review",
		"start_time":  "2026-12-01 10:00",
		"end_time":    "2026-12-01 11:30",
		"description": "Quarterly review",
		"attendees":   []interface{}{"bob@example.com", "carol@example.com"},
	})
	if err != nil {
		t.Fatalf("create_calendar_event failed: %v", err)
	}
	if atomic.LoadInt32(&getEventCalled) != 0 {
		t.Fatalf("expected 1-RTT insert without extra GET")
	}
	if !strings.Contains(res, "https://calendar.google.com/calendar/event?eid=evt_1rtt") {
		t.Fatalf("expected htmlLink from POST response, got: %s", res)
	}
	if postBody["description"] != "Quarterly review" {
		t.Fatalf("expected description in POST payload, got: %+v", postBody)
	}
	atts, ok := postBody["attendees"].([]interface{})
	if !ok || len(atts) != 2 {
		t.Fatalf("expected 2 attendees in POST payload, got: %+v", postBody["attendees"])
	}
	endMap := postBody["end"].(map[string]interface{})
	if !strings.Contains(endMap["dateTime"].(string), "2026-12-01T11:30:00") {
		t.Fatalf("expected custom end_time 11:30 IST, got: %+v", endMap)
	}

	// ListCalendarEvents includes timeMax and 7-day empty message
	listRes, err := mgr.ListCalendarEvents(ctx, "u_cal")
	if err != nil {
		t.Fatalf("ListCalendarEvents failed: %v", err)
	}
	if !strings.Contains(listQuery, "timeMin=") || !strings.Contains(listQuery, "timeMax=") {
		t.Fatalf("expected both timeMin and timeMax in calendar list query, got: %s", listQuery)
	}
	if !strings.Contains(listRes, "next 7 days") {
		t.Fatalf("expected clear 7-day range message, got: %s", listRes)
	}
}

func TestLinkedIn_Version202611AndRestliError(t *testing.T) {
	ctx := context.Background()
	var seenVersions []string
	var seenRestli []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/userinfo":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"sub":"m_2026"}`))
		case "/rest/posts":
			seenVersions = append(seenVersions, r.Header.Get("LinkedIn-Version"))
			seenRestli = append(seenRestli, r.Header.Get("X-Restli-Protocol-Version"))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"status":422,"serviceErrorCode":100,"message":"Invalid commentary"}`))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	key := make([]byte, 32)
	vault, _ := sentinel.NewVault(key)
	st := store.NewInMemoryStore()
	vault.SetStore(st)
	_ = vault.StoreOAuthToken(ctx, "u_li", "linkedin", &sentinel.OAuthTokenData{AccessToken: "li_tok", ExpiresAt: time.Now().Add(time.Hour)})

	mgr := NewToolManager(vault)
	mgr.SetBaseURLOverride("linkedin", srv.URL)

	_, err := mgr.PublishLinkedInPost(ctx, "u_li", "Hello 2026")
	if err == nil {
		t.Fatalf("expected Rest.li 422 error")
	}
	if len(seenVersions) != 1 || seenVersions[0] != "202611" || seenRestli[0] != "2.0.0" {
		t.Fatalf("expected LinkedIn-Version=202611 and X-Restli-Protocol-Version=2.0.0, got versions=%v restli=%v", seenVersions, seenRestli)
	}
	if !strings.Contains(err.Error(), "serviceErrorCode=100") || !strings.Contains(err.Error(), "Invalid commentary") {
		t.Fatalf("expected parsed Rest.li error details, got: %v", err)
	}
}

type mockRoundTripperFunc func(*http.Request) (*http.Response, error)

func (f mockRoundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestToolManager_ConcurrentOverridesAndExecuteRace(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/files"):
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"files": []interface{}{}})
		case strings.Contains(r.URL.Path, "/calendars/primary/events"):
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"items": []interface{}{}})
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	key := make([]byte, 32)
	vault, _ := sentinel.NewVault(key)
	st := store.NewInMemoryStore()
	vault.SetStore(st)
	_ = vault.StoreOAuthToken(ctx, "u_race", "google", &sentinel.OAuthTokenData{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)})

	mgr := NewToolManager(vault)
	mgr.SetHTTPTransport(mockRoundTripperFunc(func(r *http.Request) (*http.Response, error) {
		return http.DefaultTransport.RoundTrip(r)
	}))
	mgr.SetBaseURLOverrides(map[string]string{
		"drive":    srv.URL,
		"calendar": srv.URL,
	})

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				mgr.SetBaseURLOverrides(map[string]string{
					"drive":    srv.URL,
					"calendar": srv.URL,
				})
				mgr.SetHTTPTransport(http.DefaultTransport)
			} else {
				if _, err := mgr.ExecuteAction(ctx, "u_race", "workspace_drive", map[string]interface{}{"action": "search", "query": "test"}); err != nil {
					t.Errorf("concurrent drive search failed: %v", err)
				}
				if _, err := mgr.ListCalendarEvents(ctx, "u_race"); err != nil {
					t.Errorf("concurrent calendar list failed: %v", err)
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestCalendarUpdateAndDelete_WithEventIDAndTitleResolution(t *testing.T) {
	ctx := context.Background()
	var patchCalled, deleteCalled bool
	var patchedSummary string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/calendars/primary/events"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"items":[{"id":"evt_999","summary":"Standup Sync","start":{"dateTime":"2026-12-05T10:00:00+05:30"},"end":{"dateTime":"2026-12-05T11:00:00+05:30"},"htmlLink":"https://calendar.google.com/event?eid=evt_999"}]}`))
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/calendars/primary/events/evt_999"):
			patchCalled = true
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			patchedSummary, _ = body["summary"].(string)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"evt_999","summary":"Standup Moved","htmlLink":"https://calendar.google.com/event?eid=evt_999"}`))
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/calendars/primary/events/evt_999"):
			deleteCalled = true
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	key := make([]byte, 32)
	vault, _ := sentinel.NewVault(key)
	st := store.NewInMemoryStore()
	vault.SetStore(st)
	_ = vault.StoreOAuthToken(ctx, "u_cal_ops", "google", &sentinel.OAuthTokenData{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)})

	mgr := NewToolManager(vault)
	mgr.SetBaseURLOverride("calendar", srv.URL)

	listOut, err := mgr.ListCalendarEvents(ctx, "u_cal_ops")
	if err != nil || !strings.Contains(listOut, "ID: evt_999") {
		t.Fatalf("expected ListCalendarEvents to include event ID evt_999, got %q err=%v", listOut, err)
	}

	updOut, err := mgr.ExecuteAction(ctx, "u_cal_ops", "update_calendar_event", map[string]interface{}{
		"match_title": "Standup Sync",
		"title":       "Standup Moved",
		"start_time":  "2026-12-05T15:00:00+05:30",
	})
	if err != nil || !patchCalled || patchedSummary != "Standup Moved" || !strings.Contains(updOut, "evt_999") {
		t.Fatalf("unexpected update result: out=%q patchCalled=%v summary=%q err=%v", updOut, patchCalled, patchedSummary, err)
	}

	_, err = mgr.ExecuteAction(ctx, "u_cal_ops", "delete_calendar_event", map[string]interface{}{
		"title": "Standup Sync",
	})
	if err == nil || !strings.Contains(err.Error(), "disabled by policy") || deleteCalled {
		t.Fatalf("expected delete_calendar_event to be blocked by policy without HTTP DELETE, got err=%v deleteCalled=%v", err, deleteCalled)
	}
}

func TestDriveSendToChatAndExistingArtifactLookup(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/files":
			w.Header().Set("Content-Type", "application/json")
			q := r.URL.Query().Get("q")
			if strings.Contains(q, "application/vnd.google-apps.document") {
				_, _ = w.Write([]byte(`{"files":[{"id":"doc_old_77","name":"Tushar Jain - Old Resume","mimeType":"application/vnd.google-apps.document","webViewLink":"https://docs.google.com/document/d/doc_old_77/edit"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"files":[{"id":"drv_pass_1","name":"passport_scan.jpg","mimeType":"image/jpeg","webViewLink":"https://drive.google.com/file/d/drv_pass_1/view"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/files/drv_pass_1" && r.URL.Query().Get("alt") == "media":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10})
		case r.Method == http.MethodGet && r.URL.Path == "/files/drv_pass_1":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"drv_pass_1","name":"passport_scan.jpg","mimeType":"image/jpeg","size":"6","webViewLink":"https://drive.google.com/file/d/drv_pass_1/view"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	key := make([]byte, 32)
	vault, _ := sentinel.NewVault(key)
	st := store.NewInMemoryStore()
	vault.SetStore(st)
	_ = vault.StoreOAuthToken(ctx, "u_drv", "google", &sentinel.OAuthTokenData{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)})

	mgr := NewToolManager(vault)
	mgr.SetStore(st)
	mgr.SetBaseURLOverride("drive", srv.URL)

	res, err := mgr.ExecuteAction(ctx, "u_drv", "drive_action", map[string]interface{}{
		"action": "send_to_chat",
		"query":  "passport",
	})
	if err != nil || !strings.Contains(res, "[DRIVE_FILE:drv_pass_1]") {
		t.Fatalf("expected [DRIVE_FILE:drv_pass_1], got res=%q err=%v", res, err)
	}

	name, mime, bytesData, link, err := mgr.DownloadDriveFile(ctx, "u_drv", "drv_pass_1")
	if err != nil || name != "passport_scan.jpg" || mime != "image/jpeg" || len(bytesData) != 6 || link == "" {
		t.Fatalf("unexpected DownloadDriveFile result: name=%q mime=%q len=%d link=%q err=%v", name, mime, len(bytesData), link, err)
	}

	existing := mgr.FindExistingWorkspaceArtifact(ctx, "u_drv", "doc", "Tushar Resume 2026", "update my resume")
	if existing == nil || existing.ArtifactID != "doc_old_77" {
		t.Fatalf("expected live Drive lookup to find doc_old_77, got %+v", existing)
	}
}

func TestLinkedInProfilePostsTrackingAndMetaExtraction(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v2/userinfo":
			_, _ = w.Write([]byte(`{"sub":"member_42","name":"Yuvraj Sharma","email":"yuvraj@example.org"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/rest/posts":
			w.Header().Set("x-restli-id", "urn:li:share:998877")
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodGet && r.URL.Path == "/rest/posts":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"status":403,"message":"r_member_social requires partner approval"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	vault, _ := sentinel.NewVault(make([]byte, 32))
	st := store.NewInMemoryStore()
	vault.SetStore(st)
	_ = vault.StoreOAuthToken(ctx, "15550000000", "linkedin", &sentinel.OAuthTokenData{
		AccessToken: "li-tok",
		ExpiresAt:   time.Now().Add(time.Hour),
	})

	mgr := NewToolManager(vault)
	mgr.SetStore(st)
	mgr.SetBaseURLOverride("linkedin", srv.URL)

	// 1. Profile read
	profOut, err := mgr.ExecuteAction(ctx, "15550000000", "linkedin_action", map[string]interface{}{"action": "get_profile"})
	if err != nil || !strings.Contains(profOut, "Yuvraj Sharma") || !strings.Contains(profOut, "urn:li:person:member_42") {
		t.Fatalf("unexpected linkedin get_profile: out=%q err=%v", profOut, err)
	}

	// 2. Publish post -> must persist as linkedin_post artifact in store
	pubOut, err := mgr.ExecuteAction(ctx, "15550000000", "post_linkedin_update", map[string]interface{}{
		"text": "Just shipped DUIT network resilience and LinkedIn tracking!",
	})
	if err != nil || !strings.Contains(pubOut, "https://www.linkedin.com/feed/update/urn:li:share:998877/") {
		t.Fatalf("unexpected post_linkedin_update: out=%q err=%v", pubOut, err)
	}

	// 3. List posts -> must surface profile + tracked post + honest partner restriction note
	postsOut, err := mgr.ExecuteAction(ctx, "15550000000", "linkedin_action", map[string]interface{}{"action": "list_posts"})
	if err != nil || !strings.Contains(postsOut, "urn:li:share:998877") || !strings.Contains(postsOut, "Just shipped DUIT") {
		t.Fatalf("unexpected linkedin list_posts: out=%q err=%v", postsOut, err)
	}

	// 4. OpenGraph metadata extraction helper used on LinkedIn / JS pages
	ogTitle, ogDesc := extractMetaSummary(`<html><head><meta property="og:title" content="Founder Post on Series A"/><meta property="og:description" content="We just raised $8M led by Lightspeed"/></head><body>Login</body></html>`)
	if ogTitle != "Founder Post on Series A" || !strings.Contains(ogDesc, "$8M") {
		t.Fatalf("unexpected extractMetaSummary: title=%q desc=%q", ogTitle, ogDesc)
	}
}
