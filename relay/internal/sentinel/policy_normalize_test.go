package sentinel

import "testing"

func TestNormalizeToolNameAllProducts(t *testing.T) {
	cases := []struct {
		in       string
		wantTool string
	}{
		// Gmail / Calendar
		{"gmail.send_email", "send_email"},
		{"gmail_calendar.send_email", "send_email"},
		{"gmail.read_emails", "read_emails"},
		{"calendar.create_event", "create_calendar_event"},
		{"calendar.list_events", "list_calendar_events"},
		// Every workspace product with an invented compound prefix
		{"sheets_forms_slides.drive_action", "workspace_drive"},
		{"sheets_forms_slides.docs_action", "workspace_docs"},
		{"sheets_forms_slides.sheets_action", "workspace_sheets"},
		{"sheets_forms_slides.slides_action", "workspace_slides"},
		{"sheets_forms_slides.forms_action", "workspace_forms"},
		{"drive_docs.tasks_action", "workspace_tasks"},
		{"drive_docs.contacts_action", "workspace_contacts"},
		{"drive_docs.apps_script_action", "workspace_apps_script"},
		// Product tokens, gsheets/gdocs style aliases
		{"google_spreadsheet", "workspace_sheets"},
		{"google_presentation", "workspace_slides"},
		{"google_document", "workspace_docs"},
		{"people_action", "workspace_contacts"},
		{"appsscript_action", "workspace_apps_script"},
		{"sheets_forms_slides_sheets_action", "workspace_sheets"},
		{"sheets_forms_slides_slides_action", "workspace_slides"},
		{"sheets_forms_slides_forms_action", "workspace_forms"},
		{"drive_docs_drive_action", "workspace_drive"},
		{"drive_docs_docs_action", "workspace_docs"},
		{"tasks_contacts_tasks_action", "workspace_tasks"},
		{"tasks_contacts_contacts_action", "workspace_contacts"},
		// Already-canonical names pass through untouched
		{"workspace_sheets", "workspace_sheets"},
		{"workspace_drive", "workspace_drive"},
		{"post_linkedin_update", "post_linkedin_update"},
		{"linkedin_action", "linkedin_action"},
		{"linkedin:linkedin_action", "linkedin_action"},
		{"linkedin.linkedin_action", "linkedin_action"},
		{"linkedin.get_profile", "linkedin_action"},
		{"linkedin:list_posts", "linkedin_action"},
		{"linkedin:post_linkedin_update", "post_linkedin_update"},
		{"web_fetch", "web_fetch"},
		{"image_search", "image_search"},
		{"web.image_search", "image_search"},
		{"github.create_issue", "github_action"},
		{"github_create_issue", "github_action"},
		{"notion.create_page", "notion_action"},
		{"notion_create_page", "notion_action"},
		{"slack.post_message", "slack_action"},
		{"slack_post_message", "slack_action"},
		{"linear.list_issues", "linear_action"},
		{"linear:create_issue", "linear_action"},
		{"jira.search_issues", "jira_action"},
		{"jira:transition_issue", "jira_action"},
		{"travel.search_flights", "travel_action"},
		{"travel:prepare_booking", "travel_action"},
	}
	for _, c := range cases {
		gotTool, _ := NormalizeToolName(c.in, map[string]interface{}{"action": "create"})
		if gotTool != c.wantTool {
			t.Errorf("NormalizeToolName(%q) = %q, want %q", c.in, gotTool, c.wantTool)
		}
	}
}

func TestCategorizeAllWorkspaceWritesGated(t *testing.T) {
	gated := []struct{ tool, action string }{
		{"sheets_forms_slides.sheets_action", "create"},
		{"x.drive_action", "create_folder"},
		{"x.drive_action", "upload_file"},
		{"x.drive_action", "delete_file"},
		{"x.docs_action", "append_text"},
		{"x.slides_action", "create"},
		{"x.slides_action", "batch_update"},
		{"x.forms_action", "create"},
		{"x.forms_action", "create_with_questions"},
		{"x.tasks_action", "create"},
		{"x.tasks_action", "complete"},
		{"x.tasks_action", "update"},
		{"x.tasks_action", "delete"},
		{"x.contacts_action", "create"},
		{"x.contacts_action", "update"},
		{"x.contacts_action", "delete"},
		{"x.apps_script_action", "create_project"},
		{"x.apps_script_action", "update_content"},
		{"x.apps_script_action", "deploy"},
		{"gmail.send_email", "send_email"},
		{"github.create_issue", ""},
		{"github_create_issue", ""},
		{"notion.create_page", ""},
		{"notion_create_page", ""},
		{"slack.post_message", ""},
		{"slack_post_message", ""},
		{"linear_action", "create_issue"},
		{"linear_action", "update_issue"},
		{"linear_action", "add_comment"},
		{"jira_action", "create_issue"},
		{"jira_action", "transition_issue"},
		{"jira_action", "add_comment"},
		{"travel_action", "prepare_booking"},
	}
	for _, c := range gated {
		if got := CategorizeToolAction(c.tool, c.action); got != ActionGatedWrite {
			t.Errorf("CategorizeToolAction(%q, %q) = %s, want %s", c.tool, c.action, got, ActionGatedWrite)
		}
	}
	for _, rc := range []struct{ tool, action string }{
		{"linear_action", "list_issues"},
		{"linear_action", "get_issue"},
		{"jira_action", "search_issues"},
		{"jira_action", "list_projects"},
		{"travel_action", "search_flights"},
		{"travel_action", "search_hotels"},
		{"research_action", "search_jobs"},
		{"research_action", "find_recruiting_team"},
	} {
		if got := CategorizeToolAction(rc.tool, rc.action); got != ActionReadOnly {
			t.Errorf("CategorizeToolAction(%q, %q) = %s, want ActionReadOnly", rc.tool, rc.action, got)
		}
	}
	if !IsExternalUntrustedSource("research_action", "search_jobs") {
		t.Errorf("expected IsExternalUntrustedSource(research_action) to be true")
	}

	if got := CategorizeToolAction("image_search", ""); got != ActionReadOnly {
		t.Errorf("CategorizeToolAction(image_search) = %s, want %s", got, ActionReadOnly)
	}
	if !IsExternalUntrustedSource("image_search", "") {
		t.Errorf("expected IsExternalUntrustedSource(image_search) to be true")
	}
	if nt, _ := NormalizeToolName("calendar.delete_event", nil); nt != "delete_calendar_event" {
		t.Errorf("expected delete_calendar_event, got %q", nt)
	}
	if nt, _ := NormalizeToolName("update_calendar_event", nil); nt != "update_calendar_event" {
		t.Errorf("expected update_calendar_event, got %q", nt)
	}
	if got := CategorizeToolAction("drive_action", "send_to_chat"); got != ActionReadOnly {
		t.Errorf("expected drive_action send_to_chat to be ActionReadOnly, got %s", got)
	}
	if nt, na := NormalizeToolName("linkedin:linkedin_action", map[string]interface{}{"action": "list_posts"}); nt != "linkedin_action" || na != "list_posts" || CategorizeToolAction(nt, na) != ActionReadOnly {
		t.Errorf("expected linkedin:linkedin_action(list_posts) to normalize to linkedin_action ActionReadOnly, got tool=%q action=%q type=%s", nt, na, CategorizeToolAction(nt, na))
	}
	if nt, na := NormalizeToolName("linkedin:post_linkedin_update", map[string]interface{}{"text": "Hello world"}); nt != "post_linkedin_update" || CategorizeToolAction(nt, na) != ActionGatedWrite {
		t.Errorf("expected linkedin:post_linkedin_update to normalize to ActionGatedWrite, got tool=%q action=%q type=%s", nt, na, CategorizeToolAction(nt, na))
	}
}

func TestWorkspaceDeleteDisabledPolicy(t *testing.T) {
	blocked := []struct {
		tool   string
		action string
	}{
		{"trash_email", ""},
		{"gmail.trash_email", ""},
		{"gmail_action", "trash"},
		{"delete_calendar_event", ""},
		{"calendar.delete_event", ""},
		{"drive_action", "delete_file"},
		{"docs_action", "delete"},
		{"sheets_action", "delete"},
		{"slides_action", "delete"},
		{"forms_action", "delete"},
		{"tasks_action", "delete"},
	}
	for _, tc := range blocked {
		if !IsWorkspaceDeleteDisabled(tc.tool, tc.action) {
			t.Errorf("expected IsWorkspaceDeleteDisabled(%q, %q) = true", tc.tool, tc.action)
		}
	}

	allowed := []struct {
		tool   string
		action string
	}{
		{"read_emails", ""},
		{"send_email", ""},
		{"modify_email", "archive"},
		{"create_calendar_event", ""},
		{"update_calendar_event", ""},
		{"drive_action", "move_file"},
		{"docs_action", "append_text"},
		{"sheets_action", "append_rows"},
		{"slides_action", "add_slide"},
		{"forms_action", "create_with_questions"},
		{"tasks_action", "complete"},
		{"memory_manage", "delete_fact"},
		{"jobs_manage", "delete"},
	}
	for _, tc := range allowed {
		if IsWorkspaceDeleteDisabled(tc.tool, tc.action) {
			t.Errorf("expected IsWorkspaceDeleteDisabled(%q, %q) = false", tc.tool, tc.action)
		}
	}
}
