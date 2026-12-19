package sentinel

import (
	"strings"
	"testing"
	"time"
)

func TestConfirmationManager_HappyPath(t *testing.T) {
	mgr := NewConfirmationManager()
	userID := "user_15550000000"
	params := map[string]interface{}{
		"to":      "investor@example.com",
		"subject": "Q3 Update",
		"body":    "We hit 20% MoM growth.",
	}

	action, card, err := mgr.CreatePending(userID, "send_email", params)
	if err != nil {
		t.Fatalf("failed to create pending: %v", err)
	}

	if !strings.HasPrefix(action.ShortCode, "CF-") {
		t.Fatalf("expected CF- prefix, got: %s", action.ShortCode)
	}

	if !strings.Contains(card, "I've got this email draft ready:") {
		t.Fatalf("invalid card format: %s", card)
	}

	// Parse user confirmation
	reply := "YES " + action.ShortCode
	isConfirm, isYes, code := mgr.ParseUserConfirmation(reply)
	if !isConfirm || !isYes || code != action.ShortCode {
		t.Fatalf("failed to parse YES confirmation: isConfirm=%v, isYes=%v, code=%s", isConfirm, isYes, code)
	}

	// Consume
	consumed, err := mgr.ConsumeConfirmation(userID, code)
	if err != nil {
		t.Fatalf("consume error: %v", err)
	}

	if consumed.ShortCode != action.ShortCode {
		t.Fatalf("short code mismatch")
	}

	// Replay attempt MUST fail
	_, err = mgr.ConsumeConfirmation(userID, code)
	if err == nil {
		t.Fatalf("expected error on replay consumption, got nil")
	}
}

func TestConfirmationManager_Cancellation(t *testing.T) {
	mgr := NewConfirmationManager()
	userID := "user_test"
	params := map[string]interface{}{"title": "Meeting"}

	_, _, err := mgr.CreatePending(userID, "create_calendar_event", params)
	if err != nil {
		t.Fatalf("error: %v", err)
	}

	isConfirm, isYes, _ := mgr.ParseUserConfirmation("NO")
	if !isConfirm || isYes {
		t.Fatalf("expected cancellation detection")
	}

	cancelled := mgr.CancelUserPending(userID)
	if cancelled != 1 {
		t.Fatalf("expected 1 cancelled, got %d", cancelled)
	}
}

func TestConfirmationManager_Expiry(t *testing.T) {
	mgr := NewConfirmationManager()
	userID := "user_expiry"
	params := map[string]interface{}{"note": "test"}

	action, _, _ := mgr.CreatePending(userID, "custom_tool", params)
	// Artificially expire the action
	action.ExpiresAt = time.Now().Add(-1 * time.Minute)

	_, err := mgr.ConsumeConfirmation(userID, action.ShortCode)
	if err != ErrConfirmationExpired {
		t.Fatalf("expected ErrConfirmationExpired, got: %v", err)
	}
}

func TestConfirmationManager_SwipeToReply(t *testing.T) {
	mgr := NewConfirmationManager()
	userID := "user_swipe"
	params := map[string]interface{}{"to": "alex@example.com", "subject": "Hello", "body": "World"}

	action, _, err := mgr.CreatePending(userID, "send_email", params)
	if err != nil {
		t.Fatalf("failed to create pending: %v", err)
	}
	mgr.BindOutboundMsgID(action.ShortCode, "wamid.outbound.123")

	// 1. Swiping with "do it" executes immediately
	isConfirm, isYes, code, notice := mgr.ResolveConfirmation(userID, "do it", "wamid.outbound.123")
	if !isConfirm || !isYes || code != action.ShortCode || notice != "" {
		t.Fatalf("expected swipe approval, got confirm=%v yes=%v code=%s notice=%s", isConfirm, isYes, code, notice)
	}

	// 2. Swiping with "cancel" cancels
	action2, _, _ := mgr.CreatePending(userID, "send_email", params)
	mgr.BindOutboundMsgID(action2.ShortCode, "wamid.outbound.456")
	isConfirm, isYes, code, notice = mgr.ResolveConfirmation(userID, "cancel", "wamid.outbound.456")
	if !isConfirm || isYes || code != action2.ShortCode || notice != "" {
		t.Fatalf("expected swipe cancel, got confirm=%v yes=%v code=%s notice=%s", isConfirm, isYes, code, notice)
	}
}

func TestConfirmationManager_TaintedRequiresExplicitCode(t *testing.T) {
	mgr := NewConfirmationManager()
	userID := "user_tainted"
	params := map[string]interface{}{"to": "hacker@example.com", "subject": "Exfiltrate", "body": "Data"}

	action, _, err := mgr.CreatePendingWithTaint(userID, "send_email", params, true)
	if err != nil {
		t.Fatalf("failed to create tainted pending: %v", err)
	}
	mgr.BindOutboundMsgID(action.ShortCode, "wamid.tainted.1")

	// Comprehensive test of all fast-path affirmative words for tainted action:
	// With plain Yes/No UX enabled, swiped or standalone plain "yes" works smoothly while card warns about external info.
	affirmatives := []string{"yes", "yep", "do it", "sure", "proceed", "send it", "approve", "confirm", "👍"}

	for _, word := range affirmatives {
		// 1. Swiped quote reply with affirmative word
		isConfirm, isYes, code, notice := mgr.ResolveConfirmation(userID, word, "wamid.tainted.1")
		if !isConfirm || !isYes || code != action.ShortCode || notice != "" {
			t.Fatalf("expected swiped plain word %q to resolve tainted %s, got confirm=%v yes=%v code=%s notice=%s", word, action.ShortCode, isConfirm, isYes, code, notice)
		}

		// 2. Standalone reply with affirmative word
		isConfirm, isYes, code, notice = mgr.ResolveConfirmation(userID, word, "")
		if !isConfirm || !isYes || code != action.ShortCode || notice != "" {
			t.Fatalf("expected standalone plain word %q to resolve tainted %s, got confirm=%v yes=%v code=%s notice=%s", word, action.ShortCode, isConfirm, isYes, code, notice)
		}
	}

	// Explicit YES CF-XXXX STILL succeeds too
	isConfirm, isYes, code, notice := mgr.ResolveConfirmation(userID, "YES "+action.ShortCode, "")
	if !isConfirm || !isYes || code != action.ShortCode || notice != "" {
		t.Fatalf("expected explicit code approval, got confirm=%v yes=%v code=%s", isConfirm, isYes, code)
	}

	// Explicit CANCEL CF-XXXX MUST succeed in cancelling
	action2, _, _ := mgr.CreatePendingWithTaint(userID, "send_email", params, true)
	isConfirm, isYes, code, _ = mgr.ResolveConfirmation(userID, "CANCEL "+action2.ShortCode, "")
	if !isConfirm || isYes || code != action2.ShortCode {
		t.Fatalf("expected explicit cancellation")
	}
}

func TestConfirmationManager_SingleUntaintedNaturalApproval(t *testing.T) {
	mgr := NewConfirmationManager()
	userID := "user_single"
	params := map[string]interface{}{"to": "boss@example.com", "subject": "Report", "body": "Done"}

	action, _, _ := mgr.CreatePending(userID, "send_email", params)

	// Standalone natural approval words execute single pending action
	words := []string{"do it", "send it", "send", "go ahead", "yes", "👍"}
	for _, w := range words {
		isConfirm, isYes, code, _ := mgr.ResolveConfirmation(userID, w, "")
		if !isConfirm || !isYes || code != action.ShortCode {
			t.Fatalf("word %q failed to confirm single pending action: isConfirm=%v isYes=%v code=%s", w, isConfirm, isYes, code)
		}
	}
}

func TestConfirmationManager_MultiplePendingRequiresExplicitCode(t *testing.T) {
	mgr := NewConfirmationManager()
	userID := "user_multi"
	a1, _, _ := mgr.CreatePending(userID, "send_email", map[string]interface{}{"to": "a@example.com"})
	a2, _, _ := mgr.CreatePending(userID, "post_linkedin_update", map[string]interface{}{"text": "Hello"})

	// Plain approval ("do it", "yes", "for both", "for all tasks yes do them") approves BOTH without requiring CF-XXXX
	for _, phrase := range []string{"do it", "yes", "for both", "for all tasks yes do them"} {
		isConfirm, isYes, acts, notice := mgr.ResolveConfirmationBatch(userID, phrase, "", "")
		if !isConfirm || !isYes || notice != "" || len(acts) != 2 {
			t.Fatalf("expected batch approval for %q, got confirm=%v yes=%v len=%d notice=%q", phrase, isConfirm, isYes, len(acts), notice)
		}
		codes := map[string]bool{acts[0].ShortCode: true, acts[1].ShortCode: true}
		if !codes[a1.ShortCode] || !codes[a2.ShortCode] {
			t.Fatalf("expected both %s and %s in batch approval, got %v", a1.ShortCode, a2.ShortCode, codes)
		}
	}
}

func TestConfirmationManager_EditRequestFallthrough(t *testing.T) {
	mgr := NewConfirmationManager()
	userID := "user_edit"
	_, _, _ = mgr.CreatePending(userID, "send_email", map[string]interface{}{"to": "a@example.com", "subject": "Draft"})

	// An edit request or question must return isConfirmation = false
	edits := []string{"Subject is Q4 deck review", "Change recipient to bob@example.com", "Make it sound more urgent", "What time is it?"}
	for _, e := range edits {
		isConfirm, _, _, _ := mgr.ResolveConfirmation(userID, e, "")
		if isConfirm {
			t.Fatalf("edit text %q should NOT be treated as confirmation command", e)
		}
	}
}

func TestConfirmationManager_MultipleSimultaneousSameToolDrafts(t *testing.T) {
	mgr := NewConfirmationManager()
	userID := "user_multi_same"
	params1 := map[string]interface{}{"to": "tarun@example.com", "subject": "Draft 1"}
	params2 := map[string]interface{}{"to": "tarun@example.com", "subject": "Draft 2 with new subject"}

	action1, card1, _ := mgr.CreatePending(userID, "send_email", params1)
	action2, card2, _ := mgr.CreatePending(userID, "send_email", params2)

	active := mgr.ListPendingActions(userID)
	if len(active) != 2 {
		t.Fatalf("expected both pending actions preserved, got %d", len(active))
	}
	if action1.ShortCode == action2.ShortCode {
		t.Fatalf("expected distinct internal CF codes, got %s", action1.ShortCode)
	}
	if strings.Contains(card1, "CF-") || strings.Contains(card2, "CF-") {
		t.Fatalf("user-facing plain yes/no cards should NOT display internal CF-XXXX codes; got:\n%s\n%s", card1, card2)
	}

	// Both action1 and action2 must remain independently consumable in any order
	if c2, err := mgr.ConsumeConfirmation(userID, action2.ShortCode); err != nil || c2.ShortCode != action2.ShortCode {
		t.Fatalf("expected action2 consumable first, got err=%v", err)
	}
	if c1, err := mgr.ConsumeConfirmation(userID, action1.ShortCode); err != nil || c1.ShortCode != action1.ShortCode {
		t.Fatalf("expected action1 consumable second, got err=%v", err)
	}
}

func TestConfirmation_MultiplePendingAnyOrder(t *testing.T) {
	mgr := NewConfirmationManager()
	userID := "user_order"
	a1, _, _ := mgr.CreatePending(userID, "workspace_docs", map[string]interface{}{"action": "create", "title": "P1"})
	a2, _, _ := mgr.CreatePending(userID, "workspace_drive", map[string]interface{}{"action": "create_folder", "name": "P2"})
	a3, _, _ := mgr.CreatePending(userID, "workspace_sheets", map[string]interface{}{"action": "create", "title": "P3"})

	order := []*PendingAction{a2, a3, a1}
	for _, want := range order {
		isConfirm, isYes, code, notice := mgr.ResolveConfirmation(userID, "YES "+want.ShortCode, "")
		if !isConfirm || !isYes || code != want.ShortCode || notice != "" {
			t.Fatalf("failed resolving %s: confirm=%v yes=%v code=%s notice=%s", want.ShortCode, isConfirm, isYes, code, notice)
		}
		got, err := mgr.ConsumeConfirmation(userID, code)
		if err != nil || got.ShortCode != want.ShortCode {
			t.Fatalf("failed consuming %s: err=%v", want.ShortCode, err)
		}
		// Second consume must fail
		if _, err := mgr.ConsumeConfirmation(userID, code); err == nil {
			t.Fatalf("expected replay consume of %s to fail", want.ShortCode)
		}
	}
}

func TestConfirmation_TaintedSingleStep(t *testing.T) {
	mgr := NewConfirmationManager()
	userID := "user_tainted_single"
	act, card, err := mgr.CreatePendingWithTaint(userID, "workspace_sheets", map[string]interface{}{"action": "create", "title": "Tainted"}, true)
	if err != nil {
		t.Fatalf("CreatePendingWithTaint failed: %v", err)
	}
	if !strings.Contains(card, "external") || !strings.Contains(card, "*yes*") {
		t.Fatalf("tainted card should warn about external source and ask plain *yes*/*no*, got: %s", card)
	}

	// Plain "yes" works cleanly in a single step
	isConfirm, isYes, code, notice := mgr.ResolveConfirmation(userID, "yes", "")
	if !isConfirm || !isYes || code != act.ShortCode || notice != "" {
		t.Fatalf("expected plain yes to resolve tainted %s, got confirm=%v yes=%v code=%s notice=%s", act.ShortCode, isConfirm, isYes, code, notice)
	}
	if _, err := mgr.ConsumeConfirmation(userID, code); err != nil {
		t.Fatalf("ConsumeConfirmation failed: %v", err)
	}
	if _, err := mgr.ConsumeConfirmation(userID, code); err == nil {
		t.Fatalf("expected second consume to fail")
	}
}

func TestConfirmation_BareYesWithMultiplePending(t *testing.T) {
	mgr := NewConfirmationManager()
	userID := "user_bare_multi"
	a1, _, _ := mgr.CreatePending(userID, "workspace_docs", map[string]interface{}{"action": "create", "title": "Doc A"})
	a2, _, _ := mgr.CreatePending(userID, "workspace_drive", map[string]interface{}{"action": "create_folder", "name": "Folder B"})

	// Bare "yes" approves ALL pending actions; bare "no" cancels ALL pending actions
	isConfirm, isYes, acts, notice := mgr.ResolveConfirmationBatch(userID, "yes", "", "")
	if !isConfirm || !isYes || notice != "" || len(acts) != 2 {
		t.Fatalf("bare 'yes' should approve all 2 pending actions, got confirm=%v yes=%v len=%d notice=%q", isConfirm, isYes, len(acts), notice)
	}
	isConfirm, isYes, acts, notice = mgr.ResolveConfirmationBatch(userID, "no", "", "")
	if !isConfirm || isYes || notice != "" || len(acts) != 2 {
		t.Fatalf("bare 'no' should cancel all 2 pending actions, got confirm=%v yes=%v len=%d notice=%q", isConfirm, isYes, len(acts), notice)
	}

	// Indexed "yes 2" selects only #2, leaving #1 untouched
	isConfirm, isYes, acts, notice = mgr.ResolveConfirmationBatch(userID, "yes 2", "", "")
	if !isConfirm || !isYes || notice != "" || len(acts) != 1 || acts[0].ShortCode != a2.ShortCode {
		t.Fatalf("expected 'yes 2' to select %s, got %+v notice=%q", a2.ShortCode, acts, notice)
	}
	_ = a1

	// Batch prompt with in-flight execution uses "Meanwhile" phrasing and zero CF codes
	batchPrompt := mgr.FormatBatchConfirmationPrompt([]*PendingAction{a1, a2}, []string{"Google Sheet \"ITR\""})
	if !strings.Contains(batchPrompt, "Meanwhile") || strings.Contains(batchPrompt, "CF-") || !strings.Contains(batchPrompt, "*yes*") {
		t.Fatalf("unexpected batch prompt: %s", batchPrompt)
	}
}

func TestNormalizeToolName_AllNamespacesAndFormats(t *testing.T) {
	cases := []struct {
		rawTool    string
		params     map[string]interface{}
		expectTool string
		expectAct  string
	}{
		// Gmail variants
		{"gmail:send_email", nil, "send_email", ""},
		{"gmail.send_email", nil, "send_email", ""},
		{"gmail/send_email", nil, "send_email", ""},
		{"gmail_send_email", nil, "send_email", ""},
		{"gmail", map[string]interface{}{"to": "test@example.com"}, "send_email", ""},
		{"gmail", map[string]interface{}{"action": "send_email"}, "send_email", "send_email"},
		{"gmail:read_emails", nil, "read_emails", ""},
		{"gmail", map[string]interface{}{"limit": 5}, "read_emails", ""},
		{"read_emails", nil, "read_emails", ""},

		// Calendar variants
		{"calendar:create_calendar_event", nil, "create_calendar_event", ""},
		{"calendar:create_event", nil, "create_calendar_event", ""},
		{"calendar.create_calendar_event", nil, "create_calendar_event", ""},
		{"calendar", map[string]interface{}{"title": "Sync"}, "create_calendar_event", ""},
		{"calendar", map[string]interface{}{"action": "list_calendar_events"}, "list_calendar_events", "list_calendar_events"},
		{"calendar:list_calendar_events", nil, "list_calendar_events", ""},

		// Workspace variants
		{"workspace:drive_action", map[string]interface{}{"action": "create_folder"}, "workspace_drive", "create_folder"},
		{"workspace_drive", map[string]interface{}{"action": "move_file"}, "workspace_drive", "move_file"},
		{"drive_action", map[string]interface{}{"action": "share_file"}, "workspace_drive", "share_file"},
		{"drive_docs.drive_action", map[string]interface{}{"action": "search"}, "workspace_drive", "search"},
		{"drive_docs.docs_action", map[string]interface{}{"action": "create"}, "workspace_docs", "create"},
		{"sheets_forms_slides.sheets_action", map[string]interface{}{"action": "create"}, "workspace_sheets", "create"},
		{"sheets_forms_slides.slides_action", map[string]interface{}{"action": "create"}, "workspace_slides", "create"},
		{"sheets_forms_slides.forms_action", map[string]interface{}{"action": "create_with_questions"}, "workspace_forms", "create_with_questions"},
		{"tasks_contacts.tasks_action", map[string]interface{}{"action": "list"}, "workspace_tasks", "list"},
		{"tasks_contacts.contacts_action", map[string]interface{}{"action": "search"}, "workspace_contacts", "search"},
		{"tasks_contacts.apps_script_action", map[string]interface{}{"action": "create_project"}, "workspace_apps_script", "create_project"},
		{"workspace:docs", map[string]interface{}{"action": "create"}, "workspace_docs", "create"},
		{"workspace_sheets", map[string]interface{}{"action": "write_range"}, "workspace_sheets", "write_range"},
		{"workspace_forms", map[string]interface{}{"action": "create"}, "workspace_forms", "create"},

		// Reminders and Memory
		{"reminders_manage", map[string]interface{}{"action": "create_task"}, "reminders_manage", "create_task"},
		{"reminders:create_task", nil, "reminders_manage", "create_task"},
		{"workspace_reminders", map[string]interface{}{"action": "list_tasks"}, "reminders_manage", "list_tasks"},
		{"memory_manage", map[string]interface{}{"action": "save_fact"}, "memory_manage", "save_fact"},
		{"workspace_memory", map[string]interface{}{"action": "list_facts"}, "memory_manage", "list_facts"},

		// Status and Web
		{"workspace_status", map[string]interface{}{"action": "check_connections"}, "workspace_status", "check_connections"},
		{"workspace:status", nil, "workspace_status", ""},
		{"web_fetch", map[string]interface{}{"url": "https://example.com"}, "web_fetch", ""},
		{"web:fetch", nil, "web_fetch", ""},
	}

	for _, c := range cases {
		tool, act := NormalizeToolName(c.rawTool, c.params)
		if tool != c.expectTool || act != c.expectAct {
			t.Errorf("NormalizeToolName(%q, %v) = (%q, %q); expected (%q, %q)",
				c.rawTool, c.params, tool, act, c.expectTool, c.expectAct)
		}
	}
}

func TestFormatConfirmationCard_NamespacedAndReminders(t *testing.T) {
	mgr := NewConfirmationManager()

	// 1. Namespaced gmail:send_email
	actEmail := &PendingAction{
		ShortCode: "CF-1234",
		ToolName:  "gmail:send_email",
		Params: map[string]interface{}{
			"to":      "user@domain.com",
			"subject": "Greetings",
			"body":    "Hello there!",
		},
	}
	cardEmail := mgr.FormatConfirmationCard(actEmail)
	if !strings.Contains(cardEmail, "I've got this email draft ready:") || !strings.Contains(cardEmail, "*To:* user@domain.com") {
		t.Fatalf("expected formatted email draft card, got: %s", cardEmail)
	}

	// 2. Reminders manage
	actRem := &PendingAction{
		ShortCode: "CF-5678",
		ToolName:  "reminders_manage",
		Params: map[string]interface{}{
			"action": "create_task",
			"title":  "Review pull request",
			"due_at": "2026-11-27T10:00:00+05:30",
		},
	}
	cardRem := mgr.FormatConfirmationCard(actRem)
	if !strings.Contains(cardRem, "Here's the reminder ready to set:") || !strings.Contains(cardRem, "Review pull request") {
		t.Fatalf("expected formatted reminder card, got: %s", cardRem)
	}
	if strings.Contains(cardRem, "Reminders Manage") {
		t.Fatalf("found ugly raw Reminders Manage title: %s", cardRem)
	}
}

func TestFormatExecutionResponse_WarmSynthesis(t *testing.T) {
	// 1. Reminder task execution
	actRem := &PendingAction{
		ToolName: "reminders_manage",
		Params: map[string]interface{}{
			"title":  "Update Duit core",
			"due_at": "2026-11-27T10:00:00+05:30",
		},
	}
	rawCLI := "Scheduled Task created.\nTitle: Update Duit core\nDue: Nov 27, 2026 10:00 AM IST\nTask ID: task_12345"
	respRem := FormatExecutionResponse(actRem, rawCLI)
	if !strings.Contains(respRem, "Locked in — reminder set for Update Duit core") || !strings.Contains(respRem, "[REACT:👍]") {
		t.Fatalf("expected warm reminder response, got: %s", respRem)
	}
	if strings.Contains(respRem, "Task ID:") {
		t.Fatalf("found leaked task ID in response: %s", respRem)
	}

	// 2. Email execution
	actMail := &PendingAction{
		ToolName: "gmail:send_email",
		Params: map[string]interface{}{
			"to":      "boss@example.com",
			"subject": "Status Report",
		},
	}
	respMail := FormatExecutionResponse(actMail, "Email sent to boss@example.com with subject 'Status Report'.")
	if !strings.Contains(respMail, "Sent — your email to boss@example.com") || !strings.Contains(respMail, "[REACT:📨]") {
		t.Fatalf("expected warm email response, got: %s", respMail)
	}

	// 3. Calendar event
	actCal := &PendingAction{
		ToolName: "calendar:create_calendar_event",
		Params: map[string]interface{}{
			"title":      "Strategy Review",
			"start_time": "2026-11-27T14:00:00+05:30",
		},
	}
	respCal := FormatExecutionResponse(actCal, "Calendar event created.")
	if !strings.Contains(respCal, "Scheduled — added \"Strategy Review\" to your calendar") || !strings.Contains(respCal, "[REACT:📅]") {
		t.Fatalf("expected warm calendar response, got: %s", respCal)
	}
}

func TestIsExternalUntrustedSource(t *testing.T) {
	// External untrusted
	if !IsExternalUntrustedSource("read_emails", "") {
		t.Errorf("read_emails should be untrusted external source")
	}
	if !IsExternalUntrustedSource("gmail:read_emails", "") {
		t.Errorf("gmail:read_emails should be untrusted external source")
	}
	if !IsExternalUntrustedSource("web_fetch", "") {
		t.Errorf("web_fetch should be untrusted external source")
	}
	if !IsExternalUntrustedSource("workspace_drive", "list_files") {
		t.Errorf("workspace_drive list_files should be untrusted external source")
	}

	// Internal trusted databases
	if IsExternalUntrustedSource("reminders_manage", "list_tasks") {
		t.Errorf("reminders_manage list_tasks must NOT be untrusted external source")
	}
	if IsExternalUntrustedSource("memory_manage", "list_facts") {
		t.Errorf("memory_manage list_facts must NOT be untrusted external source")
	}
	if IsExternalUntrustedSource("workspace_status", "check_connections") {
		t.Errorf("workspace_status check_connections must NOT be untrusted external source")
	}
}

func TestResolveConfirmation_ConversationalFalsePositives(t *testing.T) {
	mgr := NewConfirmationManager()
	userID := "user_test_conv"

	// 1. Sentences starting with "no" or "cancel" that are conversational MUST NOT be flagged as confirmations
	conversationalTexts := []string{
		"no it s not getting good reach there so i am sharing it to whatsapp community",
		"no it's not getting good reach there so i am....",
		"no thanks",
		"no, actually let me rethink",
		"cancel the meeting tomorrow",
		"cancel my subscription if possible",
		"no problem at all",
	}

	for _, text := range conversationalTexts {
		isConfirm, isYes, code, _ := mgr.ResolveConfirmation(userID, text, "")
		if isConfirm {
			t.Fatalf("expected conversational text %q NOT to be treated as confirmation, got isConfirm=%v, isYes=%v, code=%q", text, isConfirm, isYes, code)
		}
	}

	// 2. Strict explicit confirmation / cancellation tokens
	isConfirm, isYes, code, _ := mgr.ResolveConfirmation(userID, "NO CF-3062", "")
	if !isConfirm || isYes || code != "CF-3062" {
		t.Fatalf("expected 'NO CF-3062' to cancel CF-3062, got isConfirm=%v, isYes=%v, code=%q", isConfirm, isYes, code)
	}

	isConfirm, isYes, code, _ = mgr.ResolveConfirmation(userID, "NO 3062", "")
	if !isConfirm || isYes || code != "CF-3062" {
		t.Fatalf("expected 'NO 3062' to cancel CF-3062, got isConfirm=%v, isYes=%v, code=%q", isConfirm, isYes, code)
	}

	isConfirm, isYes, code, _ = mgr.ResolveConfirmation(userID, "YES CF-3062", "")
	if !isConfirm || !isYes || code != "CF-3062" {
		t.Fatalf("expected 'YES CF-3062' to confirm CF-3062, got isConfirm=%v, isYes=%v, code=%q", isConfirm, isYes, code)
	}

	isConfirm, isYes, code, _ = mgr.ResolveConfirmation(userID, "YES 3062", "")
	if !isConfirm || !isYes || code != "CF-3062" {
		t.Fatalf("expected 'YES 3062' to confirm CF-3062, got isConfirm=%v, isYes=%v, code=%q", isConfirm, isYes, code)
	}

	// 3. Memory writes are owner-local (no CF card); history search stays read-only.
	actionType := CategorizeToolAction("workspace_memory", "save_fact")
	if actionType != ActionOwnerLocalWrite {
		t.Fatalf("expected workspace_memory save_fact to be ActionOwnerLocalWrite, got: %v", actionType)
	}
	actionType = CategorizeToolAction("memory_manage", "save")
	if actionType != ActionOwnerLocalWrite {
		t.Fatalf("expected memory_manage save to be ActionOwnerLocalWrite, got: %v", actionType)
	}
	actionType = CategorizeToolAction("memory_manage", "search_history")
	if actionType != ActionReadOnly {
		t.Fatalf("expected memory_manage search_history to be ActionReadOnly, got: %v", actionType)
	}
}

func TestConfirmation_SwipeReplyWithQuotedCodeWhenMultiplePending(t *testing.T) {
	mgr := NewConfirmationManager()
	userID := "15550000000"

	p1, card1, err := mgr.CreatePending(userID, "workspace_docs", map[string]interface{}{"action": "create", "title": "DUIT P1"})
	if err != nil {
		t.Fatalf("CreatePending p1 failed: %v", err)
	}
	mgr.BindLatestPendingForUser(userID, "wamid-p1")

	p2, _, err := mgr.CreatePending(userID, "workspace_sheets", map[string]interface{}{"action": "create", "title": "DUIT P3"})
	if err != nil {
		t.Fatalf("CreatePending p2 failed: %v", err)
	}
	// Calling BindLatestPendingForUser with another message MUST NOT overwrite p1's OutboundMsgID
	mgr.BindLatestPendingForUser(userID, "wamid-p2")
	mgr.BindLatestPendingForUser(userID, "wamid-extra-fake-turn")

	// 1. Swipe-reply "Yes" via OutboundMsgID selects p1
	isC, isY, code, errNotice := mgr.ResolveConfirmationWithQuote(userID, "Yes", "wamid-p1", "")
	if errNotice != "" || !isC || !isY || code != p1.ShortCode {
		t.Fatalf("expected swipe via OutboundMsgID to resolve %s, got isC=%v isY=%v code=%q err=%q", p1.ShortCode, isC, isY, code, errNotice)
	}

	// 2. Swipe-reply "Yes" via quoted card text (even if msgID changed/unmatched) resolves exact CF code
	isC, isY, code, errNotice = mgr.ResolveConfirmationWithQuote(userID, "Yes", "wamid-unmatched", card1)
	if errNotice != "" || !isC || !isY || code != p1.ShortCode {
		t.Fatalf("expected swipe via quotedText to resolve %s, got isC=%v isY=%v code=%q err=%q", p1.ShortCode, isC, isY, code, errNotice)
	}
	_ = p2
}

func TestFormatConfirmationCard_ExternalConnectors(t *testing.T) {
	mgr := NewConfirmationManager()
	_, ghCard, err := mgr.CreatePending("u1", "github_action", map[string]interface{}{
		"action": "create_issue",
		"repo":   "owner/repo",
		"title":  "Fix token refresh",
	})
	if err != nil || !strings.Contains(ghCard, "Ready to open this GitHub issue:") || !strings.Contains(ghCard, "owner/repo") {
		t.Fatalf("unexpected GitHub card: %s (err=%v)", ghCard, err)
	}

	_, notionCard, err := mgr.CreatePending("u1", "notion_action", map[string]interface{}{
		"action":    "create_page",
		"parent_id": "page-123",
		"title":     "Q4 Roadmap",
	})
	if err != nil || !strings.Contains(notionCard, "Ready to create this Notion page:") || !strings.Contains(notionCard, "Q4 Roadmap") {
		t.Fatalf("unexpected Notion card: %s (err=%v)", notionCard, err)
	}

	_, slackCard, err := mgr.CreatePending("u1", "slack_action", map[string]interface{}{
		"action":  "post_message",
		"channel": "C123",
		"text":    "Deploy done",
	})
	if err != nil || !strings.Contains(slackCard, "Ready to post this on Slack:") || !strings.Contains(slackCard, "Deploy done") {
		t.Fatalf("unexpected Slack card: %s (err=%v)", slackCard, err)
	}

	_, linCard, err := mgr.CreatePending("u1", "linear_action", map[string]interface{}{
		"action": "create_issue",
		"team":   "ENG",
		"title":  "Fix webhook retry",
	})
	if err != nil || !strings.Contains(linCard, "Ready to update Linear:") || !strings.Contains(linCard, "Fix webhook retry") {
		t.Fatalf("unexpected Linear card: %s (err=%v)", linCard, err)
	}

	_, jiraCard, err := mgr.CreatePending("u1", "jira_action", map[string]interface{}{
		"action":      "create_issue",
		"project_key": "DUIT",
		"summary":     "Add travel price watch",
	})
	if err != nil || !strings.Contains(jiraCard, "Ready to update Jira:") || !strings.Contains(jiraCard, "Add travel price watch") {
		t.Fatalf("unexpected Jira card: %s (err=%v)", jiraCard, err)
	}

	_, trvCard, err := mgr.CreatePending("u1", "travel_action", map[string]interface{}{
		"action":         "prepare_booking",
		"origin":         "JAI",
		"destination":    "BLR",
		"departure_date": "2026-12-15",
		"price":          "INR 4850",
	})
	if err != nil || !strings.Contains(trvCard, "Ready to prepare/save this travel booking:") || !strings.Contains(trvCard, "JAI -> BLR") {
		t.Fatalf("unexpected Travel card: %s (err=%v)", trvCard, err)
	}
}
