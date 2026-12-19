package session

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"duit.company/relay/internal/store"
	"duit.company/relay/internal/timeutil"
)

const EmberExtractorCacheKey = "duit_ember_extract_v1"

const EmberExtractorSystemPrompt = `You are DUIT's post-turn structured memory and commitment extractor.
Extract durable facts, preferences, people context, procedural rules, and conversational commitments from the user's latest turn in context.
Output STRICT JSON ONLY (no markdown, no explanation) with up to 5 items per array:
{
  "memories": [{"kind":"fact|preference|people|procedural|style","subject":"canonical_key","content":"concise durable fact","confidence":0.85,"explicit":true,"importance":4,"is_correction":false}],
  "people": [{"name":"Canonical Name","relation":"relation","context":"short relevant context","birthday_md":"MM-DD optional","explicit":true,"importance":4}],
  "commitments": [{"subject":"actionable follow-up","due_text":"tomorrow morning","context":"note","explicit":true}]
}

Confidence calibration rules:
- 0.85 to 0.98 (explicit: true): user stated or corrected it directly ("I hate red-eye flights", "Actually my exam is Dec 10"). Set is_correction: true when revising/correcting a prior fact.
- 0.70 to 0.84 (explicit: false): repeated implication across turns or strong behavioral cue.
- 0.40 to 0.69 (explicit: false): single casual mention ("mentioned Jaipur trip once").
Do NOT emit commitments for explicit reminder/task commands ("Remind me...", "Set a reminder...") or requests where the assistant already scheduled/updated a reminder or calendar event — extract durable facts/people context only.
Do not invent facts, dates, or people. Omit ephemeral chatter.`

type extractedMemoryDTO struct {
	Kind         string  `json:"kind"`
	Subject      string  `json:"subject"`
	Content      string  `json:"content"`
	Confidence   float64 `json:"confidence"`
	Explicit     bool    `json:"explicit"`
	Importance   int     `json:"importance"`
	IsCorrection bool    `json:"is_correction"`
}

type extractedPersonDTO struct {
	Name       string `json:"name"`
	Relation   string `json:"relation"`
	Context    string `json:"context"`
	BirthdayMD string `json:"birthday_md"`
	Explicit   bool   `json:"explicit"`
	Importance int    `json:"importance"`
}

type extractedCommitmentDTO struct {
	Subject  string `json:"subject"`
	DueText  string `json:"due_text"`
	Context  string `json:"context"`
	Explicit bool   `json:"explicit"`
}

type extractorPayload struct {
	Memories    []extractedMemoryDTO     `json:"memories"`
	People      []extractedPersonDTO     `json:"people"`
	Commitments []extractedCommitmentDTO `json:"commitments"`
}

var (
	extractorRunsTotal      atomic.Int64
	extractorInvalidJSONCnt atomic.Int64
)

// ExtractorStatsSnapshot returns telemetry for rollout ship gates (<1% invalid JSON target).
func ExtractorStatsSnapshot() (runs int64, invalidJSON int64) {
	return extractorRunsTotal.Load(), extractorInvalidJSONCnt.Load()
}

// ShouldUseMemoryBrain gates the structured Memory Brain + Tail Context V2 rollout percentage
// via DUIT_MEMORY_BRAIN_ROLLOUT (0..100, default 100). Setting 0 rolls back instantaneously to UserDigest.
func ShouldUseMemoryBrain(userID string) bool {
	raw := strings.TrimSpace(os.Getenv("DUIT_MEMORY_BRAIN_ROLLOUT"))
	if raw == "" {
		return true
	}
	pct, err := strconv.Atoi(raw)
	if err != nil {
		return true
	}
	if pct <= 0 {
		return false
	}
	if pct >= 100 {
		return true
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(store.NormalizePhone(userID)))
	return int(h.Sum32()%100) < pct
}

var trivialAcks = map[string]bool{
	"ok": true, "okay": true, "k": true, "kk": true, "yes": true, "yep": true, "yeah": true, "ya": true,
	"no": true, "nope": true, "nah": true, "thanks": true, "thank you": true, "thx": true, "ty": true,
	"sure": true, "done": true, "cool": true, "nice": true, "great": true, "good": true, "fine": true,
	"hmm": true, "hm": true, "haan": true, "ha": true, "ji": true, "accha": true, "theek hai": true,
	"hi": true, "hello": true, "hey": true, "yo": true, "good morning": true, "good night": true,
}

var entityOrTimeHintRegex = regexp.MustCompile(`(?i)(\d|tomorrow|today|tonight|monday|tuesday|wednesday|thursday|friday|saturday|sunday|mom|dad|mother|father|bro|sis|bday|birthday|flight|hotel|exam|call|email|remind)`)

var passwordOfferRegex = regexp.MustCompile(`(?i)\b(my password|my login|log\s*in and password|login and password|here is my password|use my password|my passcode|my otp)\b`)

// ShouldSkipExtraction returns true for trivial acks/emojis/chatter or credential offers so Ember skips wasted/unsafe extraction calls.
func ShouldSkipExtraction(userText string) bool {
	clean := strings.TrimSpace(userText)
	if clean == "" {
		return true
	}
	if strings.HasPrefix(clean, "[SCHEDULED AGENT JOB]") {
		return true
	}
	if passwordOfferRegex.MatchString(clean) {
		return true
	}
	// Strip punctuation for ack lookup
	lower := strings.ToLower(strings.Trim(clean, " \t\n\r.,!?~\"'"))
	if trivialAcks[lower] {
		return true
	}
	// Emoji / non-alphanumeric only
	hasAlphaNum := false
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			hasAlphaNum = true
			break
		}
	}
	if !hasAlphaNum {
		return true
	}
	words := strings.Fields(clean)
	if len(words) < 3 && !entityOrTimeHintRegex.MatchString(clean) {
		return true
	}
	return false
}

// ParseDueText deterministically parses natural-language due hints ("tomorrow morning", "friday 5pm",
// "in 2 hours", "2026-12-15 10:00") in the user's configured timezone. Returns UTC time.
func ParseDueText(dueText string, now time.Time, tzName string) (time.Time, bool) {
	return timeutil.ParseDueText(dueText, now, tzName)
}

type debounceExtractState struct {
	mu              sync.Mutex
	timer           *time.Timer
	lastText        string
	turnID          string
	skipCommitments bool
}

var (
	extractStates sync.Map // key: userID -> *debounceExtractState
)

// ScheduleMemoryExtraction debounces post-turn async Ember extraction by 3 seconds per user,
// coalescing rapid bursts into a single minimal Ember call and skipping trivial acks.
func (b *DefaultBotSession) ScheduleMemoryExtraction(userID, userText, sourceTurnID string) {
	b.ScheduleMemoryExtractionWithOptions(userID, userText, sourceTurnID, false)
}

// ScheduleMemoryExtractionWithOptions behaves like ScheduleMemoryExtraction and can suppress commitment
// extraction on turns that already executed an explicit reminder/task/calendar write tool.
func (b *DefaultBotSession) ScheduleMemoryExtractionWithOptions(userID, userText, sourceTurnID string, skipCommitments bool) {
	if b == nil || b.store == nil || b.metaClient == nil {
		return
	}
	normUser := store.NormalizePhone(userID)
	if normUser == "" || !ShouldUseMemoryBrain(normUser) || ShouldSkipExtraction(userText) {
		return
	}

	val, _ := extractStates.LoadOrStore(normUser, &debounceExtractState{})
	st := val.(*debounceExtractState)
	st.mu.Lock()
	defer st.mu.Unlock()
	st.lastText = userText
	st.turnID = sourceTurnID
	if skipCommitments {
		st.skipCommitments = true
	}
	if st.timer != nil {
		st.timer.Stop()
	}
	st.timer = time.AfterFunc(3*time.Second, func() {
		st.mu.Lock()
		textToRun := st.lastText
		turnToRun := st.turnID
		skipComm := st.skipCommitments
		st.skipCommitments = false
		st.timer = nil
		st.mu.Unlock()
		b.runMemoryExtractionSync(normUser, textToRun, turnToRun, skipComm)
	})
}

func (b *DefaultBotSession) runMemoryExtractionSync(userID, latestText, sourceTurnID string, skipCommitments bool) {
	if b.store == nil || b.metaClient == nil || b.metaClient.GetAPIKey() == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	turns, err := b.store.GetRecentConversationTurns(ctx, userID, 6)
	if err != nil {
		return
	}

	var promptSb strings.Builder
	for _, t := range turns {
		promptSb.WriteString(t.Role + ": " + truncateHistoryContent(t.Content) + "\n")
	}
	if strings.TrimSpace(latestText) != "" {
		promptSb.WriteString("latest_user_turn: " + latestText + "\n")
	}

	inputItems := []interface{}{
		map[string]interface{}{"role": "developer", "content": EmberExtractorSystemPrompt},
		map[string]interface{}{"role": "user", "content": promptSb.String()},
	}

	var res *MetaExecutionResult
	callErr := b.withModelSlot(ctx, func() error {
		var innerErr error
		fastModel := b.metaClient.GetFastModel()
		res, innerErr = b.metaClient.ExecuteResponsesTurnWithOptions(ctx, ResponsesTurnOptions{
			InputItems:      inputItems,
			Tools:           []interface{}{},
			Model:           fastModel,
			ReasoningEffort: "minimal",
			SafetyPhone:     userID,
			PromptCacheKey:  EmberExtractorCacheKey,
		})
		return innerErr
	})
	if callErr != nil || res == nil || strings.TrimSpace(res.Reply) == "" {
		return
	}
	extractorRunsTotal.Add(1)
	if err := b.ApplyExtractedMemoryJSONWithOptions(ctx, userID, sourceTurnID, res.Reply, time.Now(), skipCommitments); err != nil {
		extractorInvalidJSONCnt.Add(1)
		log.Printf("[DUIT MemoryBrain] Dropped invalid extractor JSON for %s: %v", userID, err)
	}
}

// ApplyExtractedMemoryJSON validates strict JSON from Ember and deterministically merges memories,
// people nodes, and implicit commitments into the Store. Exposed for deterministic CI scenario testing.
func (b *DefaultBotSession) ApplyExtractedMemoryJSON(ctx context.Context, userID, sourceTurnID, rawJSON string, now time.Time) error {
	return b.ApplyExtractedMemoryJSONWithOptions(ctx, userID, sourceTurnID, rawJSON, now, false)
}

// ApplyExtractedMemoryJSONWithOptions behaves like ApplyExtractedMemoryJSON with optional commitment suppression.
func (b *DefaultBotSession) ApplyExtractedMemoryJSONWithOptions(ctx context.Context, userID, sourceTurnID, rawJSON string, now time.Time, skipCommitments bool) error {
	if b.store == nil {
		return nil
	}
	clean := strings.TrimSpace(rawJSON)
	clean = strings.TrimPrefix(clean, "```json")
	clean = strings.TrimPrefix(clean, "```")
	clean = strings.TrimSuffix(clean, "```")
	clean = strings.TrimSpace(clean)

	var parsed extractorPayload
	if err := json.Unmarshal([]byte(clean), &parsed); err != nil {
		return err
	}

	tzName := "Asia/Kolkata"
	if prof, pErr := b.store.GetUserProfile(ctx, userID); pErr == nil && prof != nil && strings.TrimSpace(prof.Timezone) != "" {
		tzName = strings.TrimSpace(prof.Timezone)
	}

	// Cap max 5 items per list per locked spec
	for i, m := range parsed.Memories {
		if i >= 5 {
			break
		}
		content := strings.TrimSpace(m.Content)
		if content == "" {
			continue
		}
		subject := store.NormalizeMemorySubject(m.Subject)
		if m.IsCorrection {
			_, _ = b.store.CorrectMemory(ctx, userID, subject, content, sourceTurnID)
			continue
		}
		_, _, _ = b.store.MergeExtractedMemory(ctx, &store.MemoryRecord{
			UserID:          userID,
			Kind:            m.Kind,
			SubjectKey:      subject,
			Content:         content,
			Confidence:      m.Confidence,
			Importance:      m.Importance,
			Explicit:        m.Explicit,
			SourceTurnID:    sourceTurnID,
			LastConfirmedAt: now.UTC(),
		})
	}

	for i, p := range parsed.People {
		if i >= 5 {
			break
		}
		if strings.TrimSpace(p.Name) == "" {
			continue
		}
		_, _ = b.store.UpsertPerson(ctx, &store.PersonRecord{
			UserID:          userID,
			CanonicalName:   p.Name,
			Relation:        p.Relation,
			Context:         p.Context,
			BirthdayMD:      strings.TrimSpace(p.BirthdayMD),
			Importance:      p.Importance,
			LastMentionedAt: now.UTC(),
		})
	}

	if !skipCommitments {
		for i, c := range parsed.Commitments {
			if i >= 5 {
				break
			}
			subj := strings.TrimSpace(c.Subject)
			if subj == "" {
				continue
			}
			dueAt, ok := ParseDueText(c.DueText, now, tzName)
			if !ok {
				dueAt = now.UTC().Add(24 * time.Hour)
			}
			policy := "at_due"
			if strings.Contains(strings.ToLower(c.DueText), "morning") {
				policy = "morning_brief"
			}
			_, _, _ = b.store.UpsertImplicitCommitment(ctx, userID, subj, strings.TrimSpace(c.Context), policy, dueAt)
		}
	}
	return nil
}
