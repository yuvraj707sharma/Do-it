package sentinel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

type ActionType string

const (
	ActionReadOnly        ActionType = "READ_ONLY"
	ActionGatedWrite      ActionType = "GATED_WRITE"
	ActionOwnerLocalWrite ActionType = "OWNER_LOCAL_WRITE"
)

const (
	HardBlockThirdPartyMessage      = "Hard security block: action refused. DUIT Sentinel policy strictly forbids third-party/unauthenticated sources from triggering external side-effects."
	DisabledWorkspaceDeleteMessage  = "Google Workspace delete/trash operations are disabled by policy (read & write only). Please delete items directly in Google Workspace if needed."
	GenesisAuditHash                = "0000000000000000000000000000000000000000000000000000000000000000"
	defaultAuditMaxEntries          = 500
	defaultWriteRatePerMin          = 10
	defaultReadRatePerMin           = 30
)

// CategorizeToolAction maps tool names and specific actions to ReadOnly, OwnerLocalWrite, or GatedWrite.
// Fail-closed: only explicitly verified read actions return ActionReadOnly; all unknown tools/actions return ActionGatedWrite.
func CategorizeToolAction(toolName, action string) ActionType {
	normTool, normAct := NormalizeToolName(toolName, map[string]interface{}{"action": action})
	if normAct == "" {
		normAct = strings.ToLower(strings.TrimSpace(action))
	}

	// Direct tool-level write operations
	switch normTool {
	case "send_email", "reply_email", "modify_email", "trash_email", "delete_email", "create_calendar_event", "create_event", "update_calendar_event", "delete_calendar_event", "delete_event", "post_linkedin_update", "post_update":
		return ActionGatedWrite
	}

	// Meta-tool action-level operations (fail-closed: verified reads only -> ActionReadOnly; default -> ActionGatedWrite)
	switch normTool {
	case "gmail_action", "workspace_gmail":
		switch normAct {
		case "", "read", "search", "list":
			return ActionReadOnly
		default:
			return ActionGatedWrite
		}
	case "workspace_drive", "drive_action":
		switch normAct {
		case "search", "list_folder", "read_file", "send_to_chat", "download", "send_file":
			return ActionReadOnly
		default:
			return ActionGatedWrite
		}
	case "workspace_docs", "docs_action":
		switch normAct {
		case "read":
			return ActionReadOnly
		default:
			return ActionGatedWrite
		}
	case "workspace_sheets", "sheets_action":
		switch normAct {
		case "read_range":
			return ActionReadOnly
		default:
			return ActionGatedWrite
		}
	case "workspace_slides", "slides_action":
		switch normAct {
		case "read":
			return ActionReadOnly
		default:
			return ActionGatedWrite
		}
	case "workspace_forms", "forms_action":
		switch normAct {
		case "get", "list_responses":
			return ActionReadOnly
		default:
			return ActionGatedWrite
		}
	case "workspace_tasks", "tasks_action":
		switch normAct {
		case "list":
			return ActionReadOnly
		default:
			return ActionGatedWrite
		}
	case "workspace_contacts", "contacts_action":
		switch normAct {
		case "search":
			return ActionReadOnly
		default:
			return ActionGatedWrite
		}
	case "workspace_apps_script", "apps_script_action":
		switch normAct {
		case "get_content":
			return ActionReadOnly
		default:
			return ActionGatedWrite
		}
	case "workspace_status", "web_fetch", "web_search", "image_search", "read_emails", "list_calendar_events", "research_action", "memory_search", "action_query", "open_portal_browser":
		return ActionReadOnly
	case "memory_forget":
		return ActionOwnerLocalWrite
	case "github_action":
		switch normAct {
		case "", "get_me", "me", "list_repos", "list_repositories", "search_repositories", "search_repos",
			"list_files", "get_tree", "read_file", "get_file", "list_commits", "list_issues", "get_issue",
			"list_pulls", "list_prs", "get_pull", "get_pr":
			return ActionReadOnly
		default:
			return ActionGatedWrite
		}
	case "ai_agent_action", "claude_action", "codex_action", "antigravity_action":
		return ActionReadOnly
	case "linear_action", "jira_action":
		switch normAct {
		case "", "list_issues", "search_issues", "issues", "search", "get_issue", "read_issue", "list_teams", "teams", "list_projects", "projects":
			return ActionReadOnly
		default:
			return ActionGatedWrite
		}
	case "zoho_action":
		switch normAct {
		case "mail_send_email", "calendar_create_event", "tasks_create", "tasks_complete", "crm_upsert_record", "books_create_invoice":
			return ActionGatedWrite
		default:
			return ActionReadOnly
		}
	case "custom_connector_manage":
		switch normAct {
		case "", "list", "list_templates":
			return ActionReadOnly
		default:
			return ActionOwnerLocalWrite
		}
	case "dynamic_connector_action":
		// Call-level CategorizeToolCall inspects method; standalone ActionReadOnly only for explicit get.
		if normAct == "get" {
			return ActionReadOnly
		}
		return ActionGatedWrite
	case "travel_action":
		switch normAct {
		case "", "search_flights", "flights", "search_hotels", "hotels", "search_locations", "locations", "resolve_airport", "list_itineraries", "my_trips", "itineraries":
			return ActionReadOnly
		default:
			return ActionGatedWrite
		}
	case "notion_action":
		switch normAct {
		case "search", "read_page":
			return ActionReadOnly
		default:
			return ActionGatedWrite
		}
	case "slack_action":
		switch normAct {
		case "search_messages":
			return ActionReadOnly
		default:
			return ActionGatedWrite
		}
	case "linkedin_action", "linkedin_read", "get_linkedin_profile":
		switch normAct {
		case "", "get_profile", "profile", "userinfo", "me", "list_posts", "recent_posts", "my_posts", "posts", "list", "read", "get", "search", "stats", "analytics", "reactions", "likes", "post_metrics":
			return ActionReadOnly
		default:
			return ActionGatedWrite
		}
	case "producthunt_action":
		switch normAct {
		case "", "search_products", "get_product_leaderboard", "get_product_profile", "get_alternatives",
			"get_categories", "search_mcp_servers", "list_comments", "get_comment_thread",
			"get_my_account", "find_investable_startups", "get_launch_context", "list_my_launches", "get_launch":
			return ActionReadOnly
		default:
			return ActionGatedWrite
		}
	case "workspace_reminders", "reminders_manage":
		switch normAct {
		case "list_tasks", "list":
			return ActionReadOnly
		default:
			return ActionOwnerLocalWrite
		}
	case "workspace_memory", "memory_manage":
		switch normAct {
		case "list_facts", "list", "search_history", "search", "recall_chat":
			return ActionReadOnly
		default:
			return ActionOwnerLocalWrite
		}
	case "feature_request", "request_feature":
		switch normAct {
		case "list":
			return ActionReadOnly
		default:
			return ActionOwnerLocalWrite
		}
	case "jobs_manage", "workspace_jobs", "agent_jobs":
		switch normAct {
		case "list", "list_jobs":
			return ActionReadOnly
		default:
			return ActionOwnerLocalWrite
		}
	case "workspace_plans", "plans_action":
		switch normAct {
		case "get_plan", "get":
			return ActionReadOnly
		default:
			return ActionOwnerLocalWrite
		}
	}

	// Fail-closed for all unrecognized or uncategorized tools.
	return ActionGatedWrite
}

// NormalizeToolName resolves namespaced or raw tool names (e.g. "gmail:send_email", "gmail.send_email",
// "gmail", "calendar:create_calendar_event", "workspace:drive", "reminders:create_task")
// into canonical tool names ("send_email", "create_calendar_event", "workspace_drive", "reminders_manage", etc.)
// and extracts any implicit sub-action.
// NormalizeToolName resolves any model-emitted tool name into a canonical
// tool name and extracts any implicit sub-action.
//
// Rule: the suffix / product token is authoritative, the prefix is ignored.
// This handles compound inventions like "sheets_forms_slides.sheets_action",
// "drive_docs.drive_action", "gmail_calendar.send_email", etc.
func NormalizeToolName(toolName string, params map[string]interface{}) (normalizedTool string, action string) {
	raw := strings.ToLower(strings.TrimSpace(toolName))
	if raw == "" {
		return "", ""
	}

	if params != nil {
		if act, ok := params["action"].(string); ok && act != "" {
			action = strings.ToLower(strings.TrimSpace(act))
		}
	}

	// 1. Exact canonical names and standalone aliases.
	exact := map[string]string{
		"send_email": "send_email", "gmail_send_email": "send_email",
		"send_mail": "send_email",
		"reply_email": "reply_email", "gmail_reply_email": "reply_email", "reply_mail": "reply_email",
		"modify_email": "modify_email", "gmail_modify_email": "modify_email",
		"trash_email": "trash_email", "delete_email": "trash_email", "gmail_trash_email": "trash_email", "gmail_delete_email": "trash_email",
		"read_emails": "read_emails", "gmail_read_emails": "read_emails",
		"read_email": "read_emails", "read_inbox": "read_emails", "read_mail": "read_emails",

		"create_calendar_event": "create_calendar_event", "create_event": "create_calendar_event",
		"calendar_create_event": "create_calendar_event", "calendar_create_calendar_event": "create_calendar_event",
		"list_calendar_events": "list_calendar_events", "list_events": "list_calendar_events",
		"calendar_list_events": "list_calendar_events", "calendar_list_calendar_events": "list_calendar_events",
		"update_calendar_event": "update_calendar_event", "edit_calendar_event": "update_calendar_event",
		"reschedule_calendar_event": "update_calendar_event", "calendar_update_event": "update_calendar_event",
		"delete_calendar_event": "delete_calendar_event", "delete_event": "delete_calendar_event",
		"cancel_calendar_event": "delete_calendar_event", "remove_calendar_event": "delete_calendar_event",
		"calendar_delete_event": "delete_calendar_event",

		"workspace_drive": "workspace_drive", "drive_action": "workspace_drive",
		"drive": "workspace_drive", "gdrive": "workspace_drive", "gdrive_action": "workspace_drive",
		"files": "workspace_drive", "files_action": "workspace_drive",

		"workspace_docs": "workspace_docs", "docs_action": "workspace_docs",
		"docs": "workspace_docs", "gdocs": "workspace_docs", "gdocs_action": "workspace_docs",
		"document": "workspace_docs", "document_action": "workspace_docs",

		"workspace_sheets": "workspace_sheets", "sheets_action": "workspace_sheets",
		"sheets": "workspace_sheets", "gsheets": "workspace_sheets", "gsheets_action": "workspace_sheets",
		"spreadsheet": "workspace_sheets", "spreadsheets": "workspace_sheets", "spreadsheet_action": "workspace_sheets",

		"workspace_slides": "workspace_slides", "slides_action": "workspace_slides",
		"slides": "workspace_slides", "presentation": "workspace_slides", "presentation_action": "workspace_slides",
		"presentations": "workspace_slides", "deck": "workspace_slides", "deck_action": "workspace_slides",

		"workspace_forms": "workspace_forms", "forms_action": "workspace_forms",
		"forms": "workspace_forms", "gforms": "workspace_forms", "gforms_action": "workspace_forms",
		"form": "workspace_forms",

		"workspace_tasks": "workspace_tasks", "tasks_action": "workspace_tasks",
		"tasks": "workspace_tasks", "gtasks": "workspace_tasks", "gtasks_action": "workspace_tasks",

		"workspace_contacts": "workspace_contacts", "contacts_action": "workspace_contacts",
		"contacts": "workspace_contacts", "people": "workspace_contacts", "people_action": "workspace_contacts",

		"workspace_apps_script": "workspace_apps_script", "apps_script_action": "workspace_apps_script",
		"apps_script": "workspace_apps_script", "appsscript": "workspace_apps_script",
		"appsscript_action": "workspace_apps_script", "script": "workspace_apps_script", "script_action": "workspace_apps_script",

		"workspace_status": "workspace_status", "status": "workspace_status",
		"status_action": "workspace_status", "check_connections": "workspace_status",

		"workspace_reminders": "reminders_manage", "reminders_manage": "reminders_manage",
		"reminders":        "reminders_manage",
		"workspace_memory": "memory_manage", "memory_manage": "memory_manage",
		"memory":          "memory_manage",
		"memory_search":   "memory_search", "recall_memory": "memory_search",
		"memory_forget":   "memory_forget", "forget_memory": "memory_forget",
		"action_query":    "action_query", "action_ledger": "action_query",
		"open_portal_browser": "open_portal_browser", "open_web_portal": "open_portal_browser", "open_browser": "open_portal_browser",
		"feature_request": "feature_request", "request_feature": "feature_request",
		"feature": "feature_request",
		"jobs_manage": "jobs_manage", "workspace_jobs": "jobs_manage", "agent_jobs": "jobs_manage",
		"jobs": "jobs_manage", "agent_job": "jobs_manage",
		"workspace_plans": "workspace_plans", "plans_action": "workspace_plans",
		"plans": "workspace_plans", "study_plan": "workspace_plans",

		"post_linkedin_update": "post_linkedin_update", "post_update": "post_linkedin_update",
		"linkedin_post_update": "post_linkedin_update", "linkedin_post": "post_linkedin_update",
		"linkedin_action": "linkedin_action", "linkedin": "linkedin_action",
		"get_linkedin_profile": "linkedin_action", "linkedin_read": "linkedin_action",
		"github_action": "github_action", "notion_action": "notion_action", "slack_action": "slack_action",
		"ai_agent_action": "ai_agent_action", "ai_agents": "ai_agent_action", "delegate_agent": "ai_agent_action",
		"claude_action": "ai_agent_action", "claude": "ai_agent_action",
		"codex_action": "ai_agent_action", "codex": "ai_agent_action",
		"antigravity_action": "ai_agent_action", "antigravity": "ai_agent_action",
		"linear_action": "linear_action", "linear": "linear_action",
		"jira_action": "jira_action", "jira": "jira_action",
		"zoho_action": "zoho_action", "zoho": "zoho_action",
		"custom_connector_manage": "custom_connector_manage", "dynamic_connector_manage": "custom_connector_manage",
		"dynamic_connector_action": "dynamic_connector_action", "dynamic_connector": "dynamic_connector_action",
		"travel_action": "travel_action", "travel": "travel_action",
		"flights": "travel_action", "hotels": "travel_action",
		"research_action": "research_action", "research": "research_action",
		"search_jobs": "research_action", "find_recruiting_team": "research_action",
		"producthunt_action": "producthunt_action", "producthunt": "producthunt_action", "product_hunt": "producthunt_action",

		"web_fetch": "web_fetch", "fetch_url": "web_fetch", "web:fetch": "web_fetch",
		"image_search": "image_search", "search_images": "image_search", "find_image": "image_search", "web_image_search": "image_search",
	}
	if v, ok := exact[raw]; ok {
		return v, action
	}

	// Bare product names that need params to disambiguate.
	switch raw {
	case "gmail", "mail", "email", "inbox", "mail_action", "gmail_action":
		switch action {
		case "send_email", "send":
			return "send_email", action
		case "reply", "reply_email":
			return "reply_email", action
		case "trash", "delete", "trash_email", "delete_email":
			return "trash_email", action
		case "mark_read", "mark_unread", "archive", "unarchive", "star", "unstar", "untrash", "modify":
			return "modify_email", action
		}
		if params != nil {
			if _, ok := params["to"]; ok {
				return "send_email", action
			}
		}
		return "read_emails", action
	case "calendar", "calendar_action":
		switch action {
		case "delete", "delete_event", "delete_calendar_event", "remove", "cancel":
			return "delete_calendar_event", action
		case "update", "update_event", "update_calendar_event", "edit", "reschedule":
			return "update_calendar_event", action
		case "create", "create_event", "create_calendar_event":
			return "create_calendar_event", action
		}
		if params != nil {
			if _, ok := params["event_id"]; ok {
				return "update_calendar_event", action
			}
			if _, ok := params["title"]; ok {
				return "create_calendar_event", action
			}
			if _, ok := params["start_time"]; ok {
				return "create_calendar_event", action
			}
		}
		return "list_calendar_events", action
	}

	// 2. Delimited names: suffix is authoritative, prefix is ignored.
	if idx := strings.LastIndexAny(raw, ":./"); idx != -1 && idx < len(raw)-1 {
		prefix := raw[:idx]
		suffix := raw[idx+1:]

		if prefix == "reminders" || strings.HasSuffix(prefix, "reminders") {
			if action == "" {
				switch suffix {
				case "create_task", "list_tasks", "complete_task", "create_commitment", "dismiss_commitment":
					action = suffix
				}
			}
			return "reminders_manage", action
		}
		if prefix == "memory" || strings.HasSuffix(prefix, "memory") {
			if action == "" {
				switch suffix {
				case "save_fact", "list_facts", "delete_fact", "search_history", "search", "recall_chat":
					action = suffix
				}
			}
			return "memory_manage", action
		}
		if prefix == "feature" || prefix == "feature_request" || strings.HasSuffix(prefix, "feature") {
			if action == "" {
				switch suffix {
				case "create", "request", "save", "list":
					action = suffix
				}
			}
			return "feature_request", action
		}
		if prefix == "jobs" || prefix == "jobs_manage" || strings.HasSuffix(prefix, "jobs") {
			if action == "" {
				switch suffix {
				case "create", "create_job", "schedule", "upsert", "list", "list_jobs", "cancel", "complete", "delete", "stop":
					action = suffix
				}
			}
			return "jobs_manage", action
		}
		if prefix == "linkedin" {
			if v, ok := exact[suffix]; ok {
				return v, action
			}
			switch suffix {
			case "get_profile", "profile", "userinfo", "me", "list_posts", "recent_posts", "my_posts", "posts", "list", "read", "get", "search", "stats", "analytics", "reactions", "likes", "post_metrics":
				if action == "" {
					action = suffix
				}
				return "linkedin_action", action
			}
			if params != nil {
				if txt, _ := params["text"].(string); strings.TrimSpace(txt) != "" && action == "" {
					return "post_linkedin_update", action
				}
			}
			if action == "post_update" || action == "publish" {
				return "post_linkedin_update", action
			}
			return "linkedin_action", action
		}
		if suffix == "image_search" || suffix == "search_images" {
			return "image_search", action
		}
		if prefix == "web" {
			return "web_fetch", action
		}
		if prefix == "github" || prefix == "notion" || prefix == "slack" || prefix == "linear" || prefix == "jira" {
			if action == "" {
				switch suffix {
				case "search_repositories", "list_issues", "search_issues", "get_issue", "read_issue", "list_teams", "list_projects", "create_issue", "update_issue", "transition_issue", "add_comment", "search", "read_page", "create_page", "search_messages", "post_message":
					action = suffix
				}
			}
			return prefix + "_action", action
		}
		if prefix == "travel" {
			if action == "" && suffix != "travel_action" && suffix != "action" {
				action = suffix
			}
			return "travel_action", action
		}
		if prefix == "research" || prefix == "careers" || prefix == "recruiting" {
			if action == "" && suffix != "research_action" && suffix != "action" {
				action = suffix
			}
			return "research_action", action
		}
		if prefix == "producthunt" || prefix == "product_hunt" {
			if action == "" && suffix != "producthunt_action" && suffix != "action" {
				action = suffix
			}
			return "producthunt_action", action
		}

		// Any known suffix wins, regardless of invented prefix.
		if v, ok := exact[suffix]; ok {
			return v, action
		}
		switch suffix {
		case "send", "send_mail":
			return "send_email", action
		case "read", "list":
			if strings.Contains(prefix, "calendar") {
				return "list_calendar_events", action
			}
			return "read_emails", action
		case "create", "create_event":
			if strings.Contains(prefix, "calendar") {
				return "create_calendar_event", action
			}
		case "update", "update_event", "reschedule", "edit":
			if strings.Contains(prefix, "calendar") {
				return "update_calendar_event", action
			}
		case "delete", "delete_event", "remove", "cancel":
			if strings.Contains(prefix, "calendar") {
				return "delete_calendar_event", action
			}
		}
	}

	// 3. Compound underscore names with no delimiter,
	// e.g. "sheets_forms_slides_sheets_action", "sheets_forms_slides_slides_action",
	// "drive_docs_drive_action", "tasks_contacts_tasks_action".
	// Check explicit tool suffixes BEFORE broad namespace substrings so
	// "sheets_forms_slides_slides_action" does NOT get misrouted to workspace_sheets.
	switch {
	case strings.HasSuffix(raw, "_apps_script") || strings.HasSuffix(raw, "_apps_script_action") || strings.Contains(raw, "apps_script") || strings.Contains(raw, "appsscript"):
		return "workspace_apps_script", action
	case strings.HasSuffix(raw, "_slides_action") || strings.HasSuffix(raw, "_slides") || strings.HasSuffix(raw, "_presentation") || strings.HasSuffix(raw, "_presentation_action") || strings.HasSuffix(raw, "_deck"):
		return "workspace_slides", action
	case strings.HasSuffix(raw, "_forms_action") || strings.HasSuffix(raw, "_forms") || strings.HasSuffix(raw, "_gforms") || strings.HasSuffix(raw, "_gforms_action"):
		return "workspace_forms", action
	case strings.HasSuffix(raw, "_sheets_action") || strings.HasSuffix(raw, "_sheets") || strings.HasSuffix(raw, "_gsheets") || strings.HasSuffix(raw, "_spreadsheet"):
		return "workspace_sheets", action
	case strings.HasSuffix(raw, "_drive_action") || strings.HasSuffix(raw, "_drive") || strings.HasSuffix(raw, "_gdrive"):
		return "workspace_drive", action
	case strings.HasSuffix(raw, "_docs_action") || strings.HasSuffix(raw, "_docs") || strings.HasSuffix(raw, "_gdocs") || strings.HasSuffix(raw, "_document"):
		return "workspace_docs", action
	case strings.HasSuffix(raw, "_tasks_action") || strings.HasSuffix(raw, "_tasks") || strings.HasSuffix(raw, "_gtasks"):
		return "workspace_tasks", action
	case strings.HasSuffix(raw, "_contacts_action") || strings.HasSuffix(raw, "_contacts") || strings.HasSuffix(raw, "_people"):
		return "workspace_contacts", action
	case strings.Contains(raw, "spreadsheet") || strings.Contains(raw, "sheets"):
		return "workspace_sheets", action
	case strings.Contains(raw, "slides") || strings.Contains(raw, "presentation"):
		return "workspace_slides", action
	case strings.Contains(raw, "docs") || strings.Contains(raw, "document"):
		return "workspace_docs", action
	case strings.Contains(raw, "forms"):
		return "workspace_forms", action
	case strings.Contains(raw, "contacts") || strings.Contains(raw, "people"):
		return "workspace_contacts", action
	case strings.Contains(raw, "drive") || strings.Contains(raw, "gdrive"):
		return "workspace_drive", action
	case strings.Contains(raw, "tasks"):
		return "workspace_tasks", action
	case strings.Contains(raw, "calendar"):
		switch {
		case strings.Contains(raw, "delete") || strings.Contains(raw, "remove"):
			return "delete_calendar_event", action
		case strings.Contains(raw, "update") || strings.Contains(raw, "edit") || strings.Contains(raw, "reschedule"):
			return "update_calendar_event", action
		case strings.Contains(raw, "create"):
			return "create_calendar_event", action
		default:
			return "list_calendar_events", action
		}
	case strings.Contains(raw, "gmail") || strings.Contains(raw, "mail") || strings.Contains(raw, "inbox"):
		switch {
		case strings.Contains(raw, "reply"):
			return "reply_email", action
		case strings.Contains(raw, "trash") || strings.Contains(raw, "delete"):
			return "trash_email", action
		case strings.Contains(raw, "modify") || strings.Contains(raw, "archive") || strings.Contains(raw, "unread") || strings.Contains(raw, "star"):
			return "modify_email", action
		case strings.Contains(raw, "send"):
			return "send_email", action
		}
		return "read_emails", action
	case strings.Contains(raw, "reminder"):
		return "reminders_manage", action
	case strings.Contains(raw, "memory"):
		return "memory_manage", action
	case strings.Contains(raw, "plan"):
		return "workspace_plans", action
	case strings.Contains(raw, "linkedin"):
		if action == "post_update" || action == "publish" {
			return "post_linkedin_update", action
		}
		if action == "" {
			if params != nil {
				if txt, _ := params["text"].(string); strings.TrimSpace(txt) != "" {
					return "post_linkedin_update", action
				}
			}
			if strings.Contains(raw, "post_update") || strings.Contains(raw, "publish") {
				return "post_linkedin_update", action
			}
		}
		return "linkedin_action", action
	case strings.Contains(raw, "github"):
		if action == "" {
			switch {
			case strings.Contains(raw, "create_issue") || strings.Contains(raw, "issue_create"):
				action = "create_issue"
			case strings.Contains(raw, "create_pr") || strings.Contains(raw, "create_pull"):
				action = "create_pull_request"
			case strings.Contains(raw, "commit"):
				action = "commit_file"
			case strings.Contains(raw, "comment"):
				action = "create_comment"
			}
		}
		return "github_action", action
	case strings.Contains(raw, "claude") || strings.Contains(raw, "codex") || strings.Contains(raw, "antigravity") || strings.Contains(raw, "ai_agent"):
		return "ai_agent_action", action
	case strings.Contains(raw, "notion"):
		if action == "" && (strings.Contains(raw, "create_page") || strings.Contains(raw, "page_create")) {
			action = "create_page"
		}
		return "notion_action", action
	case strings.Contains(raw, "slack"):
		if action == "" && (strings.Contains(raw, "post_message") || strings.Contains(raw, "send_message")) {
			action = "post_message"
		}
		return "slack_action", action
	case strings.Contains(raw, "linear"):
		if action == "" {
			switch {
			case strings.Contains(raw, "create_issue"):
				action = "create_issue"
			case strings.Contains(raw, "update_issue"):
				action = "update_issue"
			case strings.Contains(raw, "comment"):
				action = "add_comment"
			}
		}
		return "linear_action", action
	case strings.Contains(raw, "jira"):
		if action == "" {
			switch {
			case strings.Contains(raw, "create_issue"):
				action = "create_issue"
			case strings.Contains(raw, "transition") || strings.Contains(raw, "update_issue"):
				action = "transition_issue"
			case strings.Contains(raw, "comment"):
				action = "add_comment"
			}
		}
		return "jira_action", action
	case strings.Contains(raw, "zoho"):
		return "zoho_action", action
	case strings.Contains(raw, "custom_connector") || strings.Contains(raw, "register_connector") || strings.Contains(raw, "install_connector"):
		return "custom_connector_manage", action
	case strings.Contains(raw, "dynamic_connector"):
		return "dynamic_connector_action", action
	case strings.Contains(raw, "travel") || strings.Contains(raw, "flight") || strings.Contains(raw, "hotel"):
		if action == "" {
			switch {
			case strings.Contains(raw, "prepare_booking") || strings.Contains(raw, "create_hold") || strings.Contains(raw, "save_itinerary"):
				action = "prepare_booking"
			case strings.Contains(raw, "hotel"):
				action = "search_hotels"
			case strings.Contains(raw, "flight"):
				action = "search_flights"
			}
		}
		return "travel_action", action
	case strings.Contains(raw, "research") || strings.Contains(raw, "recruiting") || strings.Contains(raw, "search_jobs"):
		return "research_action", action
	case strings.Contains(raw, "image_search") || strings.Contains(raw, "search_images"):
		return "image_search", action
	}

	return raw, action
}

// IsWorkspaceDeleteDisabled returns true for Google Workspace delete/trash operations,
// enforcing DUIT's read-and-write-only Workspace policy (Gmail, Calendar, Drive, Docs, Sheets, Slides, Forms, Tasks).
func IsWorkspaceDeleteDisabled(toolName, action string) bool {
	normTool, normAct := NormalizeToolName(toolName, map[string]interface{}{"action": action})
	if normAct == "" {
		normAct = strings.ToLower(strings.TrimSpace(action))
	}
	switch normTool {
	case "trash_email", "delete_email", "gmail_trash_email", "gmail_delete_email",
		"delete_calendar_event", "delete_event", "cancel_calendar_event", "remove_calendar_event", "calendar_delete_event":
		return true
	case "gmail_action", "workspace_gmail":
		return normAct == "trash" || normAct == "delete" || normAct == "trash_email" || normAct == "delete_email"
	case "workspace_calendar", "calendar_action":
		return strings.Contains(normAct, "delete") || normAct == "remove" || normAct == "cancel"
	case "workspace_drive", "drive_action",
		"workspace_docs", "docs_action",
		"workspace_sheets", "sheets_action",
		"workspace_slides", "slides_action",
		"workspace_forms", "forms_action",
		"workspace_tasks", "tasks_action":
		return normAct == "delete" || normAct == "delete_file" || normAct == "trash"
	}
	return false
}

// IsExternalUntrustedSource returns true if the tool reads external untrusted content (emails, web pages, search results, external drive docs)
// that could carry prompt injection attacks. Internal owner-local databases (reminders_manage, memory_manage, workspace_status) are trusted.
func IsExternalUntrustedSource(toolName, action string) bool {
	normTool, normAct := NormalizeToolName(toolName, map[string]interface{}{"action": action})
	switch normTool {
	case "read_emails", "web_fetch", "web_search", "image_search", "research_action":
		return true
	case "github_action":
		switch normAct {
		case "create_issue", "create_comment", "add_comment", "create_branch", "commit_file", "create_pull_request", "create_pr":
			return false
		default:
			return true
		}
	case "ai_agent_action":
		return false
	case "notion_action":
		return normAct != "create_page"
	case "slack_action":
		return normAct != "post_message"
	case "linear_action", "jira_action":
		switch normAct {
		case "create_issue", "create", "update_issue", "update", "transition_issue", "add_comment", "comment":
			return false
		default:
			return true
		}
	case "zoho_action":
		switch normAct {
		case "mail_send_email", "calendar_create_event", "tasks_create", "tasks_complete", "crm_upsert_record", "books_create_invoice":
			return false
		default:
			return true
		}
	case "dynamic_connector_action":
		return true
	case "travel_action":
		return normAct != "prepare_booking" && normAct != "create_hold" && normAct != "save_itinerary" && normAct != "book"
	case "workspace_drive", "workspace_docs", "workspace_sheets", "workspace_slides":
		switch normAct {
		case "create", "create_folder", "move_file", "append_text", "replace_text", "write_range", "append_row", "append_rows", "batch_update":
			return false
		default:
			// Read actions on external drive/docs
			return true
		}
	default:
		return false
	}
}

// CategorizeTool maps tool names to ReadOnly, GatedWrite, or OwnerLocalWrite actions.
func CategorizeTool(toolName string) ActionType {
	return CategorizeToolAction(toolName, "")
}

// CategorizeToolCall evaluates tool safety considering both action and full call parameters
// (for example, promoting jobs_manage with auto_execute=true to ActionGatedWrite).
func CategorizeToolCall(toolName, action string, params map[string]interface{}) ActionType {
	normTool, normAct := NormalizeToolName(toolName, params)
	if action == "" {
		action = normAct
	}
	if normTool == "dynamic_connector_action" {
		method := "GET"
		if params != nil {
			if mStr, ok := params["method"].(string); ok && strings.TrimSpace(mStr) != "" {
				method = strings.ToUpper(strings.TrimSpace(mStr))
			}
		}
		if method == "GET" {
			return ActionReadOnly
		}
		return ActionGatedWrite
	}
	if (normTool == "jobs_manage" || normTool == "workspace_jobs" || normTool == "agent_jobs") && params != nil {
		isCreateOrUpdate := normAct == "" || normAct == "create" || normAct == "create_job" || normAct == "schedule" || normAct == "upsert"
		if isCreateOrUpdate {
			if ae, ok := params["auto_execute"].(bool); ok && ae {
				return ActionGatedWrite
			}
			if cw, ok := params["confirm_writes"].(bool); ok && !cw {
				return ActionGatedWrite
			}
		}
	}
	return CategorizeToolAction(normTool, action)
}

// ExecutionAuthorization proves a gated write was authorized by a consumed PendingAction.
type ExecutionAuthorization struct {
	UserID    string
	NormTool  string
	ShortCode string
	TokenHash string
}

type execAuthCtxKey struct{}

// WithExecutionAuthorization attaches an ExecutionAuthorization proof to ctx.
func WithExecutionAuthorization(ctx context.Context, auth ExecutionAuthorization) context.Context {
	return context.WithValue(ctx, execAuthCtxKey{}, auth)
}

// ExecutionAuthorizationFromContext retrieves an ExecutionAuthorization proof from ctx.
func ExecutionAuthorizationFromContext(ctx context.Context) (ExecutionAuthorization, bool) {
	if ctx == nil {
		return ExecutionAuthorization{}, false
	}
	auth, ok := ctx.Value(execAuthCtxKey{}).(ExecutionAuthorization)
	return auth, ok
}

// ToolRateLimiter enforces per-user, per-tool sliding-window execution limits.
type ToolRateLimiter struct {
	mu     sync.Mutex
	events map[string][]time.Time
	limits map[string]int
	window time.Duration
}

// NewToolRateLimiter constructs a sliding-window rate limiter.
func NewToolRateLimiter(window time.Duration) *ToolRateLimiter {
	if window <= 0 {
		window = time.Minute
	}
	return &ToolRateLimiter{
		events: make(map[string][]time.Time),
		limits: make(map[string]int),
		window: window,
	}
}

// SetToolRateLimit configures a custom per-window limit for a normalized tool name.
func (r *ToolRateLimiter) SetToolRateLimit(normTool string, maxPerWindow int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.limits == nil {
		r.limits = make(map[string]int)
	}
	if maxPerWindow > 0 {
		r.limits[normTool] = maxPerWindow
	} else {
		delete(r.limits, normTool)
	}
}

// Allow checks and records an execution attempt under the sliding window.
// Returns (allowed, remaining, retryAfter).
func (r *ToolRateLimiter) Allow(userID, normTool string, actionType ActionType, now time.Time) (bool, int, time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()

	limit := defaultReadRatePerMin
	if actionType == ActionGatedWrite {
		limit = defaultWriteRatePerMin
	}
	if custom, ok := r.limits[normTool]; ok && custom > 0 {
		limit = custom
	}

	cutoff := now.Add(-r.window)
	if len(r.events) > 512 {
		for k, tsList := range r.events {
			var kept []time.Time
			for _, ts := range tsList {
				if ts.After(cutoff) {
					kept = append(kept, ts)
				}
			}
			if len(kept) == 0 {
				delete(r.events, k)
			} else {
				r.events[k] = kept
			}
		}
	}

	key := userID + ":" + normTool
	tsList := r.events[key]
	var valid []time.Time
	for _, ts := range tsList {
		if ts.After(cutoff) {
			valid = append(valid, ts)
		}
	}

	if len(valid) >= limit {
		r.events[key] = valid
		retryAfter := valid[0].Add(r.window).Sub(now)
		if retryAfter < 0 {
			retryAfter = 0
		}
		return false, 0, retryAfter
	}

	valid = append(valid, now)
	r.events[key] = valid
	return true, limit - len(valid), 0
}

// AuditEntry represents an immutable SHA-256 hash-chained tool execution record.
type AuditEntry struct {
	Sequence     uint64     `json:"sequence"`
	Timestamp    time.Time  `json:"timestamp"`
	UserID       string     `json:"user_id"`
	ToolName     string     `json:"tool_name"`
	Action       string     `json:"action"`
	ActionType   ActionType `json:"action_type"`
	InputHash    string     `json:"input_hash"`
	OutcomeHash  string     `json:"outcome_hash"`
	Decision     string     `json:"decision"`
	Reason       string     `json:"reason,omitempty"`
	ShortCode    string     `json:"short_code,omitempty"`
	PreviousHash string     `json:"previous_hash"`
	EntryHash    string     `json:"entry_hash"`
}

// AuditTrail maintains a bounded tamper-evident SHA-256 hash chain of tool decisions and outcomes.
type AuditTrail struct {
	mu         sync.RWMutex
	entries    []AuditEntry
	maxEntries int
	seq        uint64
	anchorHash string
	lastHash   string
}

// NewAuditTrail creates a bounded hash-chained audit trail.
func NewAuditTrail(maxEntries int) *AuditTrail {
	if maxEntries <= 0 {
		maxEntries = defaultAuditMaxEntries
	}
	return &AuditTrail{
		maxEntries: maxEntries,
		anchorHash: GenesisAuditHash,
		lastHash:   GenesisAuditHash,
	}
}

func redactAuditValue(v interface{}) interface{} {
	switch tv := v.(type) {
	case map[string]interface{}:
		out := make(map[string]interface{}, len(tv))
		for k, val := range tv {
			lk := strings.ToLower(strings.TrimSpace(k))
			if lk == "image_b64" || lk == "access_token" || lk == "refresh_token" || lk == "user_access_token" ||
				lk == "client_secret" || lk == "api_key" || lk == "password" || lk == "secret" ||
				lk == "authorization" || strings.HasSuffix(lk, "_token") || strings.HasSuffix(lk, "_secret") {
				out[k] = "<redacted>"
			} else {
				out[k] = redactAuditValue(val)
			}
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(tv))
		for i, item := range tv {
			out[i] = redactAuditValue(item)
		}
		return out
	default:
		return v
	}
}

// HashAuditPayload hashes tool parameters after redacting secrets and base64 blobs.
func HashAuditPayload(params map[string]interface{}) string {
	if len(params) == 0 {
		sum := sha256.Sum256([]byte("{}"))
		return hex.EncodeToString(sum[:])
	}
	sanitized := redactAuditValue(params)
	b, err := json.Marshal(sanitized)
	if err != nil {
		b = []byte("{}")
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// HashAuditString hashes a string payload (e.g. tool outcome summary).
func HashAuditString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func computeAuditEntryHash(e AuditEntry) string {
	canonical := fmt.Sprintf("%d|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s",
		e.Sequence,
		e.Timestamp.UTC().Format(time.RFC3339Nano),
		e.UserID,
		e.ToolName,
		e.Action,
		e.ActionType,
		e.InputHash,
		e.OutcomeHash,
		e.Decision,
		e.Reason,
		e.ShortCode,
		e.PreviousHash,
	)
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:])
}

// Append adds an entry to the SHA-256 hash chain and evicts oldest entries beyond maxEntries.
func (t *AuditTrail) Append(entry AuditEntry) AuditEntry {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.seq++
	entry.Sequence = t.seq
	if entry.Timestamp.IsZero() {
		entry.Timestamp = time.Now().UTC()
	} else {
		entry.Timestamp = entry.Timestamp.UTC()
	}
	if t.lastHash == "" {
		t.lastHash = GenesisAuditHash
	}
	if t.anchorHash == "" {
		t.anchorHash = GenesisAuditHash
	}
	entry.PreviousHash = t.lastHash
	entry.EntryHash = computeAuditEntryHash(entry)
	t.lastHash = entry.EntryHash

	t.entries = append(t.entries, entry)
	if t.maxEntries > 0 && len(t.entries) > t.maxEntries {
		t.anchorHash = t.entries[0].EntryHash
		t.entries = append([]AuditEntry(nil), t.entries[1:]...)
	}
	return entry
}

// Entries returns a copy of retained audit entries.
func (t *AuditTrail) Entries() []AuditEntry {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]AuditEntry, len(t.entries))
	copy(out, t.entries)
	return out
}

// VerifyChain validates the cryptographic integrity of every retained audit entry against anchorHash.
func (t *AuditTrail) VerifyChain() (bool, error) {
	t.mu.RLock()
	defer t.mu.RUnlock()

	expectedPrev := t.anchorHash
	if expectedPrev == "" {
		expectedPrev = GenesisAuditHash
	}
	for i, e := range t.entries {
		if e.PreviousHash != expectedPrev {
			return false, fmt.Errorf("audit chain broken at index %d (seq %d): previous_hash mismatch", i, e.Sequence)
		}
		if got := computeAuditEntryHash(e); got != e.EntryHash {
			return false, fmt.Errorf("audit chain tampered at index %d (seq %d): entry_hash mismatch", i, e.Sequence)
		}
		expectedPrev = e.EntryHash
	}
	return true, nil
}

// SecurityPolicy coordinates access control, third-party hard-blocks, rate limiting,
// confirmation authorization proofs, and tamper-evident audit logging.
type SecurityPolicy struct {
	rateLimiter *ToolRateLimiter
	audit       *AuditTrail
}

// NewSecurityPolicy returns a Sentinel security policy manager.
func NewSecurityPolicy() *SecurityPolicy {
	return &SecurityPolicy{
		rateLimiter: NewToolRateLimiter(time.Minute),
		audit:       NewAuditTrail(defaultAuditMaxEntries),
	}
}

// RateLimiter returns the policy's per-user/per-tool sliding-window rate limiter.
func (p *SecurityPolicy) RateLimiter() *ToolRateLimiter {
	return p.rateLimiter
}

// AuditTrail returns the policy's SHA-256 hash-chained audit trail.
func (p *SecurityPolicy) AuditTrail() *AuditTrail {
	return p.audit
}

// EvaluateAccess determines if an action is allowed for the source.
// Invariant: Third-party sources CANNOT trigger gated write or owner-local write actions under any circumstances.
func (p *SecurityPolicy) EvaluateAccess(sourceIsThirdParty bool, action ActionType) (allowed bool, reason string) {
	if sourceIsThirdParty && (action == ActionGatedWrite || action == ActionOwnerLocalWrite) {
		return false, HardBlockThirdPartyMessage
	}
	return true, ""
}

// AuthorizeToolExecution enforces access policy, optional gated-write execution authorization proof,
// and per-user/per-tool sliding-window rate limits, recording every decision in the hash-chained AuditTrail.
func (p *SecurityPolicy) AuthorizeToolExecution(
	ctx context.Context,
	userID, toolName string,
	params map[string]interface{},
	sourceIsThirdParty bool,
	requireApprovalProof bool,
) error {
	normTool, normAct := NormalizeToolName(toolName, params)
	actionType := CategorizeToolAction(normTool, normAct)
	inHash := HashAuditPayload(params)

	if IsWorkspaceDeleteDisabled(normTool, normAct) {
		if p.audit != nil {
			p.audit.Append(AuditEntry{
				UserID:     userID,
				ToolName:   normTool,
				Action:     normAct,
				ActionType: actionType,
				InputHash:  inHash,
				Decision:   "DENIED",
				Reason:     DisabledWorkspaceDeleteMessage,
			})
		}
		return errors.New(DisabledWorkspaceDeleteMessage)
	}

	if allowed, reason := p.EvaluateAccess(sourceIsThirdParty, actionType); !allowed {
		if p.audit != nil {
			p.audit.Append(AuditEntry{
				UserID:     userID,
				ToolName:   normTool,
				Action:     normAct,
				ActionType: actionType,
				InputHash:  inHash,
				Decision:   "DENIED",
				Reason:     reason,
			})
		}
		return errors.New(reason)
	}

	var shortCode string
	if requireApprovalProof && actionType == ActionGatedWrite {
		auth, ok := ExecutionAuthorizationFromContext(ctx)
		if !ok || auth.UserID != userID || auth.NormTool != normTool || auth.ShortCode == "" || auth.TokenHash == "" {
			reason := fmt.Sprintf("missing or mismatched execution authorization proof for gated write %s", normTool)
			if p.audit != nil {
				p.audit.Append(AuditEntry{
					UserID:     userID,
					ToolName:   normTool,
					Action:     normAct,
					ActionType: actionType,
					InputHash:  inHash,
					Decision:   "DENIED",
					Reason:     reason,
				})
			}
			return errors.New(reason)
		}
		shortCode = auth.ShortCode
	}

	if p.rateLimiter != nil {
		if ok, _, retryAfter := p.rateLimiter.Allow(userID, normTool, actionType, time.Now()); !ok {
			reason := fmt.Sprintf("rate limit exceeded for %s (retry in %s)", normTool, retryAfter.Round(time.Second))
			if p.audit != nil {
				p.audit.Append(AuditEntry{
					UserID:     userID,
					ToolName:   normTool,
					Action:     normAct,
					ActionType: actionType,
					InputHash:  inHash,
					Decision:   "RATE_LIMITED",
					Reason:     reason,
					ShortCode:  shortCode,
				})
			}
			return errors.New(reason)
		}
	}

	if p.audit != nil {
		p.audit.Append(AuditEntry{
			UserID:     userID,
			ToolName:   normTool,
			Action:     normAct,
			ActionType: actionType,
			InputHash:  inHash,
			Decision:   "ALLOWED",
			ShortCode:  shortCode,
		})
	}
	return nil
}

// RecordToolOutcome appends a tool execution outcome record to the hash-chained AuditTrail.
func (p *SecurityPolicy) RecordToolOutcome(
	userID, toolName, action, decision, reason, shortCode string,
	params map[string]interface{},
	outcome string,
) {
	if p == nil || p.audit == nil {
		return
	}
	normTool, normAct := NormalizeToolName(toolName, params)
	if normAct == "" {
		normAct = strings.ToLower(strings.TrimSpace(action))
	}
	p.audit.Append(AuditEntry{
		UserID:      userID,
		ToolName:    normTool,
		Action:      normAct,
		ActionType:  CategorizeToolAction(normTool, normAct),
		InputHash:   HashAuditPayload(params),
		OutcomeHash: HashAuditString(outcome),
		Decision:    decision,
		Reason:      reason,
		ShortCode:   shortCode,
	})
}
