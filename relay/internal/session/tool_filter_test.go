package session

import (
	"bytes"
	"context"
	"encoding/json"
	"math/rand"
	"strings"
	"testing"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/tools"
)

func TestDetectUnsupportedCapabilityHints_GroupSend(t *testing.T) {
	keys := DetectUnsupportedCapabilityHints("Fetch 4-5 stock news from moneycontrol and send them to my WhatsApp group")
	if len(keys) != 1 || keys[0] != "whatsapp_group_send" {
		t.Fatalf("expected whatsapp_group_send, got %#v", keys)
	}
	note := FormatCapabilityGuardNote(keys)
	if !strings.Contains(note, "feature_request") || !strings.Contains(note, "whatsapp_group_send") {
		t.Fatalf("guard note missing required instructions: %s", note)
	}
}

func TestSelectToolsForIntent_WebNews(t *testing.T) {
	if got := ClassifyBundleNeed("get me stock headlines from https://moneycontrol.com", nil, nil); got != BundleResearch {
		t.Fatalf("expected BundleResearch for web news URL, got %s", got)
	}
	if got := ClassifyBundleNeed("check my unread gmail inbox messages today", nil, nil); got != BundleWorkspace {
		t.Fatalf("expected BundleWorkspace for gmail query, got %s", got)
	}
	if got := ClassifyBundleNeed("please remember that I prefer tea in the morning", nil, nil); got != BundleCore {
		t.Fatalf("expected BundleCore for plain memory utility, got %s", got)
	}
	tools := SelectToolsForIntent("get me stock headlines from https://moneycontrol.com")
	names := toolNames(tools)
	if !names["web_fetch"] || !names["feature_request"] || !names["memory_manage"] {
		t.Fatalf("expected core+web tools, got %#v", names)
	}
	// Monotonic superset invariant: research contains workspace which contains core
	if !ToolInBundle("linkedin", BundleResearch) || !ToolInBundle("memory_manage", BundleCore) {
		t.Fatalf("expected monotonic superset membership across bundles")
	}
}

func TestSelectToolsForIntent_Calendar(t *testing.T) {
	tools := SelectToolsForIntent("what's on my calendar tomorrow afternoon")
	names := toolNames(tools)
	if !names["calendar"] {
		t.Fatalf("expected calendar tools, got %#v", names)
	}
	if deckNames := toolNames(SelectToolsForIntent("make a pitch deck ppt for DUIT")); !deckNames["sheets_forms_slides"] {
		t.Fatalf("expected sheets_forms_slides for deck/ppt prompt, got %#v", deckNames)
	}
	if todoNames := toolNames(SelectToolsForIntent("add finish OAuth video to my todo list")); !todoNames["tasks_contacts"] {
		t.Fatalf("expected tasks_contacts for todo prompt, got %#v", todoNames)
	}
	followUpTasks := toolNames(SelectToolsForConversation(
		"mark it complete",
		[]ConversationTurn{{Role: "assistant", Content: "Google Task 'Review authlist' created successfully."}},
		nil,
	))
	if !followUpTasks["tasks_contacts"] {
		t.Fatalf("expected tasks_contacts retained for 'mark it complete' follow-up, got %#v", followUpTasks)
	}
	followUpPendingDoc := toolNames(SelectToolsForConversation(
		`yes and inside it add this text:"hello google team"`,
		nil,
		[]*sentinel.PendingAction{{ToolName: "workspace_docs", Params: map[string]interface{}{"action": "create", "title": "Verification Brief"}}},
	))
	if !followUpPendingDoc["drive_docs"] {
		t.Fatalf("expected drive_docs retained when activePending has workspace_docs, got %#v", followUpPendingDoc)
	}
}

func TestSelectToolsForIntent_ResumeKeepsDocs(t *testing.T) {
	tools := SelectToolsForIntent("Yes make it a new resume for me in Google Docs")
	names := toolNames(tools)
	if !names["drive_docs"] {
		t.Fatalf("expected drive_docs for resume ask, got %#v", names)
	}
}

func TestSanitizeOutboundText_StripsDangerousURIs(t *testing.T) {
	in := "Click javascript:alert(1) or data:text/html;base64,abc now"
	out := SanitizeOutboundText(in)
	if strings.Contains(strings.ToLower(out), "javascript:") || strings.Contains(strings.ToLower(out), "data:") {
		t.Fatalf("dangerous URI leaked: %s", out)
	}
	if !strings.Contains(out, "[removed-unsafe-link]") {
		t.Fatalf("expected unsafe link marker, got: %s", out)
	}
}

func TestSelectToolsForIntent_ProductHunt(t *testing.T) {
	tools := SelectToolsForIntent("show me today's Product Hunt leaderboard and alternatives to Notion")
	names := toolNames(tools)
	if !names["producthunt"] {
		t.Fatalf("expected producthunt namespace in filtered menu, got %#v", names)
	}
}

func TestSelectToolsForIntent_LinearJiraTravel(t *testing.T) {
	if names := toolNames(SelectToolsForIntent("check my Linear sprint backlog issues")); !names["linear"] {
		t.Fatalf("expected linear namespace, got %#v", names)
	}
	if names := toolNames(SelectToolsForIntent("search Jira tickets assigned to me")); !names["jira"] {
		t.Fatalf("expected jira namespace, got %#v", names)
	}
	if names := toolNames(SelectToolsForIntent("find cheap flights from Jaipur to Bangalore tomorrow")); !names["travel"] {
		t.Fatalf("expected travel namespace, got %#v", names)
	}
	if hints := DetectUnsupportedCapabilityHints("find flights and hotels in Bengaluru next Friday"); len(hints) > 0 {
		t.Fatalf("live flight/hotel search should not be flagged unsupported: %#v", hints)
	}
	internNames := toolNames(SelectToolsForIntent("automate my internship search and find the recruiting team details"))
	for _, want := range []string{"research", "web_fetch", "producthunt", "sheets_forms_slides", "jobs_manage"} {
		if !internNames[want] {
			t.Fatalf("expected %q in internship/recruiting tool menu, got %#v", want, internNames)
		}
	}
}

func TestDetectUnsupportedCapabilityHints_GovTaxTickets(t *testing.T) {
	cases := map[string]string{
		"book a train ticket from delhi to mumbai on irctc": "ticket_booking",
		"can you file my itr on the income tax portal":     "tax_filing_submission",
		"check my status on the government portal":          "government_portal_automation",
	}
	for prompt, want := range cases {
		keys := DetectUnsupportedCapabilityHints(prompt)
		found := false
		for _, k := range keys {
			if k == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("prompt %q: expected capability hint %q, got %#v", prompt, want, keys)
		}
	}
}

func toolNames(items []interface{}) map[string]bool {
	out := make(map[string]bool)
	for _, item := range items {
		m, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		if name, _ := m["name"].(string); name != "" {
			out[name] = true
		}
	}
	return out
}

func TestToolBundleRegistry_ByteIdenticalMarshalAndMonotonicSuperset(t *testing.T) {
	// 1. Repeated marshaling x100 must produce identical JSON bytes for every bundle.
	for _, b := range []ToolBundleID{BundleCore, BundleWorkspace, BundleResearch} {
		first, err := json.Marshal(ToolsForBundle(b))
		if err != nil {
			t.Fatalf("marshal %s failed: %v", b, err)
		}
		for i := 0; i < 100; i++ {
			cur, err := json.Marshal(ToolsForBundle(b))
			if err != nil || !bytes.Equal(first, cur) {
				t.Fatalf("bundle %s non-deterministic at iteration %d", b, i)
			}
		}
	}

	// 2. Superset property: core < workspace < research
	coreNames := toolNames(ToolsForBundle(BundleCore))
	wsNames := toolNames(ToolsForBundle(BundleWorkspace))
	resNames := toolNames(ToolsForBundle(BundleResearch))
	if !(len(coreNames) < len(wsNames) && len(wsNames) < len(resNames)) {
		t.Fatalf("expected core < workspace < research sizes, got %d, %d, %d", len(coreNames), len(wsNames), len(resNames))
	}
	for k := range coreNames {
		if !wsNames[k] || !resNames[k] {
			t.Fatalf("core tool %q missing from superset", k)
		}
	}
	for k := range wsNames {
		if !resNames[k] {
			t.Fatalf("workspace tool %q missing from research superset", k)
		}
	}

	// 3. Shuffled raw input order compiles to exact same JSON bytes & SHA-256 digests.
	raw := GetDefaultResponsesTools()
	shuffled := make([]interface{}, len(raw))
	copy(shuffled, raw)
	rng := rand.New(rand.NewSource(42))
	rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
	recompiled := compileToolBundleRegistry(shuffled)
	for _, b := range []ToolBundleID{BundleCore, BundleWorkspace, BundleResearch} {
		if recompiled.bundleDigests[b] != BundleDigest(b) {
			t.Fatalf("shuffled input changed digest for bundle %s: %s vs %s", b, recompiled.bundleDigests[b], BundleDigest(b))
		}
	}
}

func TestRegistryAndDispatchParity(t *testing.T) {
	reg := compileToolBundleRegistry(GetDefaultResponsesTools())

	// 1. Every entry in declaredToolMinBundle MUST exist in GetDefaultResponsesTools() (1-to-1 parity).
	registeredTop := make(map[string]bool)
	var registeredLeafFuncs []string
	var builtinServerTools []string
	for _, raw := range GetDefaultResponsesTools() {
		m, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		k := toolEntryKey(m)
		if k != "" {
			registeredTop[k] = true
		}
		typ, _ := m["type"].(string)
		if subList, ok := m["tools"].([]interface{}); ok {
			for _, sub := range subList {
				if sm, ok := sub.(map[string]interface{}); ok {
					if sk := toolEntryKey(sm); sk != "" {
						registeredLeafFuncs = append(registeredLeafFuncs, sk)
					}
				}
			}
		} else if typ == "function" && k != "" {
			registeredLeafFuncs = append(registeredLeafFuncs, k)
		} else if k != "" {
			builtinServerTools = append(builtinServerTools, k)
		}
	}
	if len(builtinServerTools) != 1 || builtinServerTools[0] != "web_search" {
		t.Fatalf("unexpected non-function server-side built-in tools in meta.go: %v", builtinServerTools)
	}
	for k := range declaredToolMinBundle {
		if !registeredTop[k] {
			t.Fatalf("declaredToolMinBundle contains %q which is NOT present in meta.go GetDefaultResponsesTools()", k)
		}
	}
	for k := range registeredTop {
		if _, ok := reg.toolToMinBundle[k]; !ok {
			t.Fatalf("meta.go tool/namespace %q missing from compiled bundle registry", k)
		}
	}

	// 2. Every registered schema function MUST dispatch cleanly in ToolManager.ExecuteAction (or be intercepted in bot.go).
	mgr := tools.NewToolManager(nil)
	ctx := context.Background()
	botHandled := map[string]bool{"open_portal_browser": true}
	for _, fn := range registeredLeafFuncs {
		if !ToolInBundle(fn, BundleResearch) {
			t.Fatalf("registered tool %q missing from BundleResearch superset", fn)
		}
		if botHandled[fn] {
			continue
		}
		_, err := mgr.ExecuteAction(ctx, "parity-test-user", fn, map[string]interface{}{})
		if err != nil {
			low := strings.ToLower(err.Error())
			if strings.Contains(low, "unknown workspace tool") || strings.Contains(low, "unsupported tool") || strings.Contains(low, "unknown tool") {
				t.Fatalf("registered meta.go function %q has no ExecuteAction handler in tools.go: %v", fn, err)
			}
		}
	}

	// 3. Removed scopes (Contacts / Apps Script) must NOT exist in any bundle or ExecuteAction.
	for _, removed := range []string{"workspace_contacts", "contacts_action", "workspace_apps_script", "apps_script_action"} {
		if ToolInBundle(removed, BundleResearch) {
			t.Fatalf("removed scope tool %q must not belong to any bundle", removed)
		}
		_, err := mgr.ExecuteAction(ctx, "parity-test-user", removed, map[string]interface{}{"action": "search"})
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "unknown workspace tool") {
			t.Fatalf("expected removed scope tool %q to be rejected as unknown workspace tool, got: %v", removed, err)
		}
	}
}
