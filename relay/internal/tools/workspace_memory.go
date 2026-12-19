package tools

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"duit.company/relay/internal/store"
)

var (
	profileWakeRegex = regexp.MustCompile(`(?i)\bwake(?:\s+up)?(?:\s+at)?\s*(\d{1,2})(?::(\d{2}))?\s*(am|pm)?\b`)
	profileHomeRegex = regexp.MustCompile(`(?i)\b(?:home|back|free)(?:\s+by|\s+at)?\s*(\d{1,2})(?::(\d{2}))?\s*(am|pm)?\b`)
	profileBusyRegex = regexp.MustCompile(`(?i)\b(?:classes|college|office|work|busy|shift)\s*(?:from|hours|is|are|:)?\s*(\d{1,2}(?::\d{2})?\s*(?:am|pm)?\s*(?:-|–|to)\s*\d{1,2}(?::\d{2})?\s*(?:am|pm)?)\b`)
)

// MemoryService provides episodic memory operations (save_fact, list_facts, delete_fact).
type MemoryService struct {
	store *store.Store
}

func NewMemoryService(s *store.Store) *MemoryService {
	return &MemoryService{store: s}
}

func (s *MemoryService) Execute(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	if s.store == nil {
		return "", fmt.Errorf("store not initialized")
	}

	action, _ := params["action"].(string)
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "search_history", "search", "recall_chat":
		query, _ := params["query"].(string)
		if query == "" {
			if q, ok := params["fact"].(string); ok {
				query = q
			}
		}
		query = strings.TrimSpace(query)
		if query == "" {
			return "", fmt.Errorf("query is required for search_history")
		}
		turns, err := s.store.SearchConversationTurns(ctx, userID, query, 10)
		if err != nil {
			return "", fmt.Errorf("failed to search conversation history: %w", err)
		}
		if len(turns) == 0 {
			return "No older chat turns matched that query.", nil
		}
		var sb strings.Builder
		sb.WriteString("Older conversation matches:\n")
		for i, t := range turns {
			sb.WriteString(fmt.Sprintf("%d. [%s] %s\n", i+1, t.Role, t.Content))
		}
		return strings.TrimSpace(sb.String()), nil

	case "save_fact", "save", "remember":
		fact, _ := params["fact"].(string)
		if fact == "" {
			if f, ok := params["text"].(string); ok {
				fact = f
			}
		}
		fact = strings.TrimSpace(fact)
		if fact == "" {
			return "", fmt.Errorf("fact is required")
		}

		category, _ := params["category"].(string)
		if category == "" {
			category = "general"
		}

		mem, err := s.store.SaveUserMemory(ctx, userID, fact, category)
		if err != nil {
			return "", fmt.Errorf("failed to save memory: %w", err)
		}

		// Keep scheduler email-push mute in sync when the model only saved a memory fact.
		lowerFact := strings.ToLower(fact)
		if (strings.Contains(lowerFact, "mail") || strings.Contains(lowerFact, "email") || strings.Contains(lowerFact, "gmail") || strings.Contains(lowerFact, "inbox")) &&
			(strings.Contains(lowerFact, "not want") || strings.Contains(lowerFact, "don't want") || strings.Contains(lowerFact, "do not want") ||
				strings.Contains(lowerFact, "no proactive") || strings.Contains(lowerFact, "not send") || strings.Contains(lowerFact, "not to send") || strings.Contains(lowerFact, "not push") || strings.Contains(lowerFact, "not to push") || strings.Contains(lowerFact, "not forward") || strings.Contains(lowerFact, "not to forward") ||
				strings.Contains(lowerFact, "don't send") || strings.Contains(lowerFact, "do not send") || strings.Contains(lowerFact, "don't push") || strings.Contains(lowerFact, "do not push") ||
				strings.Contains(lowerFact, "only check") || strings.Contains(lowerFact, "only when") || strings.Contains(lowerFact, "on request") ||
				strings.Contains(lowerFact, "when asked") || strings.Contains(lowerFact, "when requested") || strings.Contains(lowerFact, "rather than") || strings.Contains(lowerFact, "instead of") ||
				strings.Contains(lowerFact, "stop") || strings.Contains(lowerFact, "mute") || strings.Contains(lowerFact, "disable") || strings.Contains(lowerFact, "never send") || strings.Contains(lowerFact, "never push")) {
			_ = s.store.SetPreferenceBool(ctx, userID, store.PrefEmailPushAlerts, false)
		} else if (strings.Contains(lowerFact, "mail") || strings.Contains(lowerFact, "email")) &&
			(strings.Contains(lowerFact, "want proactive email") || strings.Contains(lowerFact, "enable email") || strings.Contains(lowerFact, "email alerts enabled") || strings.Contains(lowerFact, "turn on email")) {
			_ = s.store.SetPreferenceBool(ctx, userID, store.PrefEmailPushAlerts, true)
		}

		// Keep fastagent_users.name and structured UserProfile fields in sync cleanly.
		SyncUserProfileFromText(ctx, s.store, userID, fact, category)

		return fmt.Sprintf("Remembered: %s (ID: %s)", mem.Fact, mem.ID), nil

	case "list_facts", "list":
		memories, err := s.store.GetUserMemories(ctx, userID, 15)
		if err != nil {
			return "", fmt.Errorf("failed to retrieve memories: %w", err)
		}

		if len(memories) == 0 {
			return "No saved facts or memories found.", nil
		}

		var sb strings.Builder
		sb.WriteString("User Memories:\n")
		for i, m := range memories {
			sb.WriteString(fmt.Sprintf("%d. [%s] %s (ID: %s)\n", i+1, m.Category, m.Fact, m.ID))
		}
		return strings.TrimSpace(sb.String()), nil

	case "delete_fact", "delete", "forget":
		factID, _ := params["fact_id"].(string)
		if factID == "" {
			if f, ok := params["fact"].(string); ok {
				factID = f
			}
		}
		factID = strings.TrimSpace(factID)
		if factID == "" {
			return "", fmt.Errorf("fact_id or fact text is required")
		}

		if err := s.store.DeleteUserMemory(ctx, userID, factID); err != nil {
			return "", fmt.Errorf("failed to delete memory: %w", err)
		}

		return fmt.Sprintf("Memory %s deleted.", factID), nil

	default:
		return "", fmt.Errorf("unsupported memory action: %s", action)
	}
}

func format24hClock(hourStr, minStr, ampm string) string {
	h, err := strconv.Atoi(hourStr)
	if err != nil || h < 0 || h > 23 {
		return ""
	}
	m := 0
	if minStr != "" {
		m, _ = strconv.Atoi(minStr)
		if m < 0 || m > 59 {
			return ""
		}
	}
	ap := strings.ToLower(ampm)
	if ap == "pm" && h < 12 {
		h += 12
	} else if ap == "am" && h == 12 {
		h = 0
	}
	return fmt.Sprintf("%02d:%02d", h, m)
}

func extractLikelyName(raw string) string {
	lower := strings.ToLower(raw)
	var extracted string
	switch {
	case strings.Contains(lower, "user's name is "):
		extracted = raw[strings.Index(lower, "user's name is ")+len("user's name is "):]
	case strings.Contains(lower, "name is "):
		extracted = raw[strings.Index(lower, "name is ")+len("name is "):]
	case strings.HasPrefix(lower, "name:"):
		extracted = raw[len("name:"):]
	case strings.Contains(lower, "call me "):
		extracted = raw[strings.Index(lower, "call me ")+len("call me "):]
	case strings.HasPrefix(lower, "i am "):
		extracted = raw[len("i am "):]
	case strings.HasPrefix(lower, "i'm "):
		extracted = raw[len("i'm "):]
	}
	// Stop at punctuation/conjunctions like "Rohan, studying..." or "Rohan and I work..."
	for _, sep := range []string{",", ";", "\n", " and ", " from ", " at ", " in ", " who "} {
		if idx := strings.Index(strings.ToLower(extracted), sep); idx > 0 {
			extracted = extracted[:idx]
		}
	}
	extracted = strings.TrimSpace(strings.Trim(extracted, ".\"',!"))
	if extracted == "" || len(extracted) > 40 || len(strings.Fields(extracted)) > 3 {
		return ""
	}
	lowCand := strings.ToLower(extracted)
	for _, reject := range []string{
		"a ", "an ", "the ", "not ", "studying", "working", "preparing", "building",
		"running", "doing", "feeling", "looking", "trying", "good", "fine", "sorry",
		"ready", "back", "here", "done", "student", "founder", "developer", "engineer",
	} {
		if strings.HasPrefix(lowCand, reject) || lowCand == strings.TrimSpace(reject) {
			return ""
		}
	}
	if strings.ContainsAny(extracted, "0123456789?/@") {
		return ""
	}
	return extracted
}

// SyncUserProfileFromText organically enriches fastagent_users and duit_user_profile
// whenever the user or memory_manage records identity, routine, or context facts.
func SyncUserProfileFromText(ctx context.Context, s *store.Store, userID, text, category string) {
	if s == nil || strings.TrimSpace(userID) == "" || strings.TrimSpace(text) == "" {
		return
	}
	trimmed := strings.TrimSpace(text)
	lower := strings.ToLower(trimmed)

	name := extractLikelyName(trimmed)
	if name != "" {
		_ = s.UpdateUserName(ctx, userID, name)
	}

	prof, _ := s.GetUserProfile(ctx, userID)
	created := false
	if prof == nil {
		prof = &store.UserProfile{
			UserID:          userID,
			Timezone:        "Asia/Kolkata",
			WakeTime:        "08:00",
			OnboardingStage: "ONBOARDING",
		}
		created = true
	}
	changed := false
	if name != "" && prof.Name != name {
		prof.Name = name
		changed = true
	}
	if m := profileWakeRegex.FindStringSubmatch(trimmed); len(m) >= 2 {
		if formatted := format24hClock(m[1], m[2], m[3]); formatted != "" && prof.WakeTime != formatted {
			prof.WakeTime = formatted
			changed = true
		}
	}
	if hm := profileHomeRegex.FindStringSubmatch(trimmed); len(hm) >= 2 {
		if formatted := format24hClock(hm[1], hm[2], hm[3]); formatted != "" && prof.HomeTime != formatted {
			prof.HomeTime = formatted
			changed = true
		}
	}
	if bm := profileBusyRegex.FindStringSubmatch(trimmed); len(bm) >= 2 {
		busy := strings.TrimSpace(bm[1])
		if busy != "" && prof.BusyHours != busy {
			prof.BusyHours = busy
			changed = true
		}
	}
	if strings.EqualFold(category, "profile") {
		if strings.Contains(lower, "occupation") || strings.Contains(lower, "role") {
			val := trimmed
			for _, pfx := range []string{"user's occupation/role:", "occupation/role:", "user's role:", "role:", "occupation:"} {
				if strings.HasPrefix(lower, pfx) {
					val = strings.TrimSpace(trimmed[len(pfx):])
					break
				}
			}
			if val != "" && prof.Occupation != val {
				prof.Occupation = val
				changed = true
			}
		} else if strings.Contains(lower, "college") || strings.Contains(lower, "university") || strings.Contains(lower, "company") || strings.Contains(lower, "studies at") || strings.Contains(lower, "works at") {
			val := trimmed
			for _, pfx := range []string{"user's college/company & subjects/projects:", "user's college/company:", "college/company:"} {
				if strings.HasPrefix(lower, pfx) {
					val = strings.TrimSpace(trimmed[len(pfx):])
					break
				}
			}
			if val != "" && prof.CollegeOrCompany != val {
				prof.CollegeOrCompany = val
				changed = true
			}
		}
	}
	if changed && !created {
		_ = s.UpsertUserProfile(ctx, prof)
	} else if changed && created {
		_ = s.UpsertUserProfile(ctx, prof)
	}
}
