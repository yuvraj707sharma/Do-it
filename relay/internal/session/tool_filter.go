package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"sync"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/tools"
)

// ToolBundleID defines the fixed, monotonic superset tool bundles used to stabilize
// Meta Responses API 24h KV prefixes (core ⊂ workspace ⊂ research).
type ToolBundleID string

const (
	BundleCore      ToolBundleID = "core"
	BundleWorkspace ToolBundleID = "workspace"
	BundleResearch  ToolBundleID = "research"
)

var bundleRankOrder = map[ToolBundleID]int{
	BundleCore:      1,
	BundleWorkspace: 2,
	BundleResearch:  3,
}

// Declarative top-level tool/namespace tier table.
// Any tool registered in GetDefaultResponsesTools() that is omitted from lower tiers
// automatically maps to BundleResearch so capabilities can never be silently lost.
var declaredToolMinBundle = map[string]ToolBundleID{
	"reminders_manage": BundleCore,
	"jobs_manage":      BundleCore,
	"memory_manage":    BundleCore,
	"memory_search":    BundleCore,
	"memory_forget":       BundleCore,
	"action_query":        BundleCore,
	"open_portal_browser": BundleCore,
	"feature_request":     BundleCore,
	"workspace_status": BundleCore,

	"gmail":               BundleWorkspace,
	"calendar":            BundleWorkspace,
	"drive_docs":          BundleWorkspace,
	"sheets_forms_slides": BundleWorkspace,
	"tasks_contacts":      BundleWorkspace,
	"plans_action":        BundleWorkspace,
	"linkedin":            BundleWorkspace,
	"github":              BundleWorkspace,
	"ai_agents":           BundleWorkspace,
	"notion":              BundleWorkspace,
	"slack":               BundleWorkspace,
	"linear":             BundleWorkspace,
	"jira":               BundleWorkspace,
	"zoho":               BundleWorkspace,
	"dynamic_connectors": BundleWorkspace,

	"web_fetch":    BundleResearch,
	"web_search":   BundleResearch,
	"image_search": BundleResearch,
	"research":     BundleResearch,
	"producthunt":  BundleResearch,
	"travel":       BundleResearch,
}

type bundleSignalRule struct {
	minBundle ToolBundleID
	keywords  []string
}

var declarativeBundleSignals = []bundleSignalRule{
	{
		minBundle: BundleResearch,
		keywords: []string{
			"internship", "intern ", "interns", "recruiter", "recruiting", "hiring", "talent",
			"career", "job search", "job opening", "openings", "founder", "research", "competitor",
			"outreach", "hr ", "product hunt", "producthunt", "leaderboard", "alternatives",
			"investable", "startup", "mcp server", "launch my product", "ph launch", "my launches",
			"http://", "https://", "www.", "lnkd.in", "fetch", "browse", "news", "headline",
			"article", "website", "url", "search the web", "look up", "image", "photo", "picture",
			"meme", "diagram", "send me a pic", "show me", "flight", "hotel", "stay", "trip",
			"itinerary", "airport", "iata", "check-in", "check in", "checkout", "travel", "fare",
			"book hotel", "book flight",
		},
	},
	{
		minBundle: BundleWorkspace,
		keywords: []string{
			"email", "gmail", "inbox", "mail ", "mail", "send mail", "draft", "email alert",
			"email notification", "new mail", "new email", "calendar", "meeting", "schedule",
			"agenda", "invite", "appointment", "reschedule", "drive", "folder", "upload", "file",
			"pdf", "doc", "document", "docx", "sheet", "spreadsheet", "slide", "presentation",
			"deck", "ppt", "powerpoint", "slideshow", "form", "survey", "questionnaire", "task",
			"todo", "to-do", "to do", "mark complete", "mark it complete", "mark done",
			"mark it done", "complete it", "check it off", "tick it", "syllabus", "exam",
			"study plan", "plan", "resume", "cv", "biodata", "bio-data", "curriculum vitae",
			"make it a new", "new resume", "linkedin", "post update", "share on linkedin",
			"my recent post", "recent post", "github", "repo", "repository", "issue", "pull request", "commit",
			"branch", "code review", "refactor", "debug", "claude", "codex", "antigravity", "notion",
			"slack", "linear", "sprint issue", "backlog", "eng-", "jira", "jql", "ticket", "sprint",
			"zoho", "workdrive", "zoho mail", "zoho crm", "zoho books", "zoho calendar",
			"discord", "stripe", "hubspot", "airtable", "asana", "figma", "vercel", "cloudflare", "resend",
			"custom api", "custom connector", "integrate", "webhook", "mcp",
		},
	},
}

type compiledBundleRegistry struct {
	bundleSlices     map[ToolBundleID][]interface{}
	bundleDigests    map[ToolBundleID]string
	toolToMinBundle  map[string]ToolBundleID
}

var (
	defaultRegistryOnce sync.Once
	defaultRegistry     *compiledBundleRegistry
)

func getToolBundleRegistry() *compiledBundleRegistry {
	defaultRegistryOnce.Do(func() {
		defaultRegistry = compileToolBundleRegistry(GetDefaultResponsesTools())
	})
	return defaultRegistry
}

func compileToolBundleRegistry(rawTools []interface{}) *compiledBundleRegistry {
	reg := &compiledBundleRegistry{
		bundleSlices:    make(map[ToolBundleID][]interface{}),
		bundleDigests:   make(map[ToolBundleID]string),
		toolToMinBundle: make(map[string]ToolBundleID),
	}

	type indexedTool struct {
		key  string
		tier ToolBundleID
		item map[string]interface{}
	}

	items := make([]indexedTool, 0, len(rawTools))
	for _, raw := range rawTools {
		m, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		cloned := canonicalizeToolEntry(m)
		key := toolEntryKey(cloned)
		if key == "" {
			continue
		}
		tier, exists := declaredToolMinBundle[key]
		if !exists {
			tier = BundleResearch // future-proof default superset
		}
		items = append(items, indexedTool{key: key, tier: tier, item: cloned})
	}

	// Sort deterministically by key so prefix bytes never depend on slice construction order.
	sort.Slice(items, func(i, j int) bool {
		return items[i].key < items[j].key
	})

	for _, entry := range items {
		reg.toolToMinBundle[entry.key] = entry.tier
		// Index nested function names inside namespaces as well so both direct and
		// normalized function calls resolve to the exact bundle that owns them.
		if subList, ok := entry.item["tools"].([]interface{}); ok {
			for _, sub := range subList {
				if subMap, ok := sub.(map[string]interface{}); ok {
					if subKey := toolEntryKey(subMap); subKey != "" {
						reg.toolToMinBundle[subKey] = entry.tier
						normName, _ := sentinel.NormalizeToolName(subKey, nil)
						if normName != "" {
							reg.toolToMinBundle[normName] = entry.tier
						}
					}
				}
			}
		} else {
			normTop, _ := sentinel.NormalizeToolName(entry.key, nil)
			if normTop != "" {
				if _, ok := reg.toolToMinBundle[normTop]; !ok {
					reg.toolToMinBundle[normTop] = entry.tier
				}
			}
		}
	}

	for _, bundleID := range []ToolBundleID{BundleCore, BundleWorkspace, BundleResearch} {
		maxRank := bundleRank(bundleID)
		sliceOut := make([]interface{}, 0, len(items))
		for _, entry := range items {
			if bundleRank(entry.tier) <= maxRank {
				sliceOut = append(sliceOut, entry.item)
			}
		}
		reg.bundleSlices[bundleID] = sliceOut
		bBytes, _ := json.Marshal(sliceOut)
		sum := sha256.Sum256(bBytes)
		reg.bundleDigests[bundleID] = hex.EncodeToString(sum[:])
	}

	return reg
}

func toolEntryKey(m map[string]interface{}) string {
	if name, _ := m["name"].(string); strings.TrimSpace(name) != "" {
		return strings.ToLower(strings.TrimSpace(name))
	}
	if t, _ := m["type"].(string); strings.TrimSpace(t) != "" {
		return strings.ToLower(strings.TrimSpace(t))
	}
	return ""
}

func canonicalizeToolEntry(m map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(m))
	for k, v := range m {
		if k == "tools" {
			if subSlice, ok := v.([]interface{}); ok {
				clonedSubs := make([]map[string]interface{}, 0, len(subSlice))
				for _, s := range subSlice {
					if sm, ok := s.(map[string]interface{}); ok {
						clonedSubs = append(clonedSubs, canonicalizeToolEntry(sm))
					}
				}
				sort.Slice(clonedSubs, func(i, j int) bool {
					return toolEntryKey(clonedSubs[i]) < toolEntryKey(clonedSubs[j])
				})
				sortedAny := make([]interface{}, len(clonedSubs))
				for i, cm := range clonedSubs {
					sortedAny[i] = cm
				}
				out[k] = sortedAny
				continue
			}
		}
		out[k] = v
	}
	return out
}

func bundleRank(b ToolBundleID) int {
	if r, ok := bundleRankOrder[b]; ok {
		return r
	}
	return 1
}

// ParseBundleID normalizes a bundle string identifier into a valid ToolBundleID.
func ParseBundleID(raw string) (ToolBundleID, bool) {
	id := ToolBundleID(strings.ToLower(strings.TrimSpace(raw)))
	_, ok := bundleRankOrder[id]
	return id, ok
}

// AtLeastBundle returns the monotonic maximum bundle between current and needed.
func AtLeastBundle(current, needed ToolBundleID) ToolBundleID {
	if bundleRank(needed) > bundleRank(current) {
		return needed
	}
	return current
}

// ToolsForBundle returns the frozen, sorted tool schema slice for a canonical bundle.
func ToolsForBundle(b ToolBundleID) []interface{} {
	if _, ok := bundleRankOrder[b]; !ok {
		b = BundleResearch
	}
	reg := getToolBundleRegistry()
	src := reg.bundleSlices[b]
	out := make([]interface{}, len(src))
	copy(out, src)
	return out
}

// BundleDigest returns the deterministic SHA-256 digest of a canonical bundle's JSON bytes.
func BundleDigest(b ToolBundleID) string {
	if _, ok := bundleRankOrder[b]; !ok {
		b = BundleResearch
	}
	return getToolBundleRegistry().bundleDigests[b]
}

// MinBundleForTool returns the lowest bundle tier that contains the given tool or namespace name.
func MinBundleForTool(toolName string) (ToolBundleID, bool) {
	reg := getToolBundleRegistry()
	clean := strings.ToLower(strings.TrimSpace(toolName))
	if clean == "" {
		return BundleCore, false
	}
	if b, ok := reg.toolToMinBundle[clean]; ok {
		return b, true
	}
	norm, _ := sentinel.NormalizeToolName(clean, nil)
	if norm != "" {
		if b, ok := reg.toolToMinBundle[norm]; ok {
			return b, true
		}
	}
	return BundleCore, false
}

// ToolInBundle reports whether toolName exists inside the specified bundle.
func ToolInBundle(toolName string, bundle ToolBundleID) bool {
	minB, exists := MinBundleForTool(toolName)
	if !exists {
		return false
	}
	return bundleRank(minB) <= bundleRank(bundle)
}

// ClassifyBundleNeed maps user intent, recent conversation context, and pending confirmations
// into one of the 3 canonical superset bundles (core, workspace, research).
func ClassifyBundleNeed(userText string, recentTurns []ConversationTurn, activePending []*sentinel.PendingAction) ToolBundleID {
	needed := BundleCore
	lower := strings.ToLower(userText)

	var combined strings.Builder
	combined.WriteString(lower)
	if len(recentTurns) > 0 {
		start := 0
		if len(recentTurns) > 4 {
			start = len(recentTurns) - 4
		}
		for _, t := range recentTurns[start:] {
			if strings.TrimSpace(t.Content) != "" {
				combined.WriteByte('\n')
				combined.WriteString(strings.ToLower(t.Content))
			}
		}
	}
	intentCorpus := combined.String()

	for _, rule := range declarativeBundleSignals {
		if bundleRank(rule.minBundle) <= bundleRank(needed) {
			continue
		}
		if mentionsAny(intentCorpus, rule.keywords...) {
			needed = AtLeastBundle(needed, rule.minBundle)
		}
	}

	for _, act := range activePending {
		if act == nil || act.Consumed {
			continue
		}
		if minB, ok := MinBundleForTool(act.ToolName); ok {
			needed = AtLeastBundle(needed, minB)
		}
	}

	if intentLooksBroad(lower) {
		needed = AtLeastBundle(needed, BundleResearch)
	}
	return needed
}

// SelectToolsForIntent returns the frozen superset bundle matching the current user utterance.
func SelectToolsForIntent(userText string) []interface{} {
	return SelectToolsForConversation(userText, nil, nil)
}

// SelectToolsForConversation returns the frozen superset bundle matching the utterance,
// recent context, and pending confirmations (preserving KV prefix cache stability).
func SelectToolsForConversation(userText string, recentTurns []ConversationTurn, activePending []*sentinel.PendingAction) []interface{} {
	return ToolsForBundle(ClassifyBundleNeed(userText, recentTurns, activePending))
}

func intentLooksBroad(lower string) bool {
	trimmed := strings.TrimSpace(lower)
	if trimmed == "" {
		return true
	}
	words := strings.Fields(trimmed)
	if len(words) <= 2 {
		return true
	}
	if mentionsAny(lower, "help me with", "can you", "i need you to", "do everything", "set me up", "onboard", "what all", "capabilities", "features", "roadmap", "future", "upcoming") {
		return true
	}
	return false
}

func mentionsAny(haystack string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}

// DetectUnsupportedCapabilityHints returns stable capability keys that the user
// clearly asked for but DUIT cannot perform yet. Used to inject a hard note and
// keep the model honest (e.g. WhatsApp group send).
func DetectUnsupportedCapabilityHints(userText string) []string {
	lower := strings.ToLower(userText)
	var keys []string

	asksGroup := mentionsAny(lower,
		"whatsapp group", "wa group", "my group", "into the group", "to the group",
		"send to group", "post in group", "post to group", "message the group",
		"share in group", "drop in the group", "founder group", "community group",
	)
	if asksGroup {
		keys = append(keys, "whatsapp_group_send")
	}

	if mentionsAny(lower, "generate an image", "ai image", "create an image", "draw me", "generate a picture", "make an image") {
		keys = append(keys, "ai_image_generation")
	}
	if mentionsAny(lower, "reply with a voice", "send a voice note", "voice reply", "call me and say", "speak the answer") {
		keys = append(keys, "voice_reply")
	}
	if mentionsAny(lower, "from my whatsapp", "as me on whatsapp", "using my personal whatsapp", "message them from my number") {
		keys = append(keys, "whatsapp_personal_send")
	}
	if mentionsAny(lower, "book train", "book a train", "book bus", "irctc", "train ticket", "movie ticket", "book movie", "bookmyshow") {
		keys = append(keys, "ticket_booking")
	}
	if mentionsAny(lower, "file itr", "file my itr", "submit itr", "submit my itr", "file gst", "submit gst", "file tax", "file my tax", "submit tax", "income tax portal", "gst portal", "file return") {
		keys = append(keys, "tax_filing_submission")
	}
	if mentionsAny(lower, "government portal", "gov portal", "govt portal", "digilocker", "parivahan", "passport portal", "mca portal", "aadhaar", "epfo portal") {
		keys = append(keys, "government_portal_automation")
	}

	// Dedupe while preserving order
	seen := map[string]bool{}
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		k = tools.NormalizeCapabilityKey(k)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	return out
}

// FormatCapabilityGuardNote builds an instruction block injected into the user turn.
func FormatCapabilityGuardNote(keys []string) string {
	if len(keys) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("[CAPABILITY GUARD — HARD RULE]\n")
	b.WriteString("The user asked for something DUIT cannot do yet:\n")
	for _, k := range keys {
		label := k
		if known, ok := tools.KnownCapabilityGaps[k]; ok {
			label = known
		}
		b.WriteString("- " + label + " (capability_key=" + k + ")\n")
	}
	b.WriteString("Do any possible parts of the request in this DM. Then call feature_request(action:\"create\", capability_key:<key>, detail:<user ask>). ")
	b.WriteString("Tell the user clearly you cannot do that part yet, you logged it, and you will message them here when it ships. NEVER pretend you already did the unavailable part.\n")
	return strings.TrimSpace(b.String())
}
