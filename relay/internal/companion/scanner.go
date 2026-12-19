package companion

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

var (
	// Regex patterns for pre-AI secret stripping in RAM
	otpRegex      = regexp.MustCompile(`(?i)\b(?:otp|code|verification|pin)\b[\s:=]+([0-9]{4,8})\b`)
	cardRegex     = regexp.MustCompile(`\b(?:\d[ -]*?){13,19}\b`)
	passwordRegex = regexp.MustCompile(`(?i)\b(?:password|pwd|passcode)\b[\s:=]+([^\s,;]+)`)

	// Emergency keywords in English and Hindi/Hinglish
	emergencyKeywords = []string{
		"hospital", "accident", "emergency", "urgent", "ambulance", "police",
		"icu", "admit", "jaldi call kar", "call immediately", "tabiyat kharab",
		"chot lag", "blood chahiye", "emergency hai", "bleeding", "doctor",
	}
)

type chatDebounceEntry struct {
	chatJID      string
	senderPhone  string
	senderName   string
	isGroup      bool
	messages     []string
	firstSeen    time.Time
	lastSeen     time.Time
	timer        *time.Timer
	cooldownEnds time.Time
}

// Scanner filters, resolves identities, debounces bursts, and classifies companion messages.
type Scanner struct {
	mu           sync.Mutex
	alerter      *Alerter
	vipStore     VIPStore
	metaClient   MetaClassifier
	botJID       string
	activeChats  map[string]*chatDebounceEntry // key: chatJID
	chatCooldown map[string]time.Time          // key: chatJID -> cooldown expiry
}

// NewScanner creates a new multi-bubble companion scanner.
func NewScanner(alerter *Alerter, vipStore VIPStore, metaClient MetaClassifier, botJID string) *Scanner {
	return &Scanner{
		alerter:      alerter,
		vipStore:     vipStore,
		metaClient:   metaClient,
		botJID:       strings.ToLower(strings.TrimSpace(botJID)),
		activeChats:  make(map[string]*chatDebounceEntry),
		chatCooldown: make(map[string]time.Time),
	}
}

// HandleMessage receives raw WhatsApp messages from the companion event stream.
func (s *Scanner) HandleMessage(ctx context.Context, cli *whatsmeow.Client, evt *events.Message) {
	if evt == nil || evt.Message == nil {
		return
	}

	// 1. HARD GUARD: Infinite Echo Loop Protection
	// Discard any message originating from user's own phone or outbound bot actions
	if evt.Info.IsFromMe {
		return
	}

	chatJID := evt.Info.Chat.String()
	senderJID := evt.Info.Sender.String()

	// Discard status broadcasts and newsletters
	if strings.HasSuffix(chatJID, "@broadcast") || strings.HasSuffix(chatJID, "@newsletter") {
		return
	}

	// Discard messages to or from the DUIT Bot itself
	cleanBot := cleanPhoneNumber(s.botJID)
	if cleanBot != "" {
		if strings.Contains(chatJID, cleanBot) || strings.Contains(senderJID, cleanBot) {
			return
		}
	}

	// Extract message text content
	msgText := extractTextFromMessage(evt)
	if strings.TrimSpace(msgText) == "" {
		return
	}

	// 2. Resolve Sender Identity and Handle 2026 @lid Addressing
	senderPhone, senderName := s.resolveSender(ctx, cli, evt.Info)

	isGroup := evt.Info.IsGroup

	// 3. Multi-Bubble Debounce Window (12s per chat, max 6 messages per JID, max 50 chats)
	s.mu.Lock()
	entry, exists := s.activeChats[chatJID]
	if !exists {
		// Enforce bounded memory: limit concurrent debounced chats to 50
		if len(s.activeChats) >= DefaultMaxChatDebounce {
			s.pruneOldestChatLocked()
		}

		entry = &chatDebounceEntry{
			chatJID:     chatJID,
			senderPhone: senderPhone,
			senderName:  senderName,
			isGroup:     isGroup,
			messages:    make([]string, 0, 6),
			firstSeen:   time.Now(),
		}
		s.activeChats[chatJID] = entry
	}

	// Append up to 6 messages per burst
	if len(entry.messages) < 6 {
		entry.messages = append(entry.messages, msgText)
	}
	entry.lastSeen = time.Now()
	if senderName != "" && entry.senderName == "" {
		entry.senderName = senderName
	}

	// Reset or start debounce timer
	if entry.timer != nil {
		entry.timer.Stop()
	}
	entry.timer = time.AfterFunc(DefaultDebounceWindow, func() {
		s.flushChatBurst(chatJID)
	})
	s.mu.Unlock()
}

// flushChatBurst evaluates coalesced bubbles after the 12-second debounce window closes.
func (s *Scanner) flushChatBurst(chatJID string) {
	s.mu.Lock()
	entry, exists := s.activeChats[chatJID]
	if !exists {
		s.mu.Unlock()
		return
	}
	delete(s.activeChats, chatJID)
	s.mu.Unlock()

	if len(entry.messages) == 0 {
		return
	}

	rawCombined := strings.Join(entry.messages, "\n")

	// 4. In-Memory Secret Redaction (Pre-AI scrub)
	scrubbedText := s.scrubSecrets(rawCombined)

	// 5. Evaluate VIP Match
	isVIP, vipLabel := s.checkVIPMatch(context.Background(), entry.senderPhone, entry.senderName)
	if isVIP {
		summary := summarizeShort(scrubbedText, 180)
		s.alerter.TriggerAlert(context.Background(), CompanionAlert{
			ID:              fmt.Sprintf("VIP_%d", time.Now().UnixNano()),
			Timestamp:       time.Now(),
			SenderPhone:     entry.senderPhone,
			SenderName:      vipLabel,
			ChatJID:         entry.chatJID,
			IsGroup:         entry.isGroup,
			Trigger:         TriggerVIPMatch,
			Summary:         summary,
			FullContent:     scrubbedText,
			SuggestedAction: "Draft reply or schedule follow-up",
		})
		return
	}

	// 6. Track 2: Rapid-Burst 1:1 DM Behavior Trigger (3+ ??? or !!!)
	// Strictly restricted to 1:1 DMs (not groups) with a 10-minute cooldown
	if !entry.isGroup && isRapidBurstCrisis(entry.messages) {
		s.mu.Lock()
		cooldownExp, onCooldown := s.chatCooldown[chatJID]
		if onCooldown && time.Now().Before(cooldownExp) {
			s.mu.Unlock()
			return
		}
		s.chatCooldown[chatJID] = time.Now().Add(DefaultBurstCooldown)
		s.mu.Unlock()

		summary := summarizeShort(scrubbedText, 180)
		s.alerter.TriggerAlert(context.Background(), CompanionAlert{
			ID:              fmt.Sprintf("BURST_%d", time.Now().UnixNano()),
			Timestamp:       time.Now(),
			SenderPhone:     entry.senderPhone,
			SenderName:      entry.senderName,
			ChatJID:         entry.chatJID,
			IsGroup:         false,
			Trigger:         TriggerBurst1on1,
			Summary:         summary,
			FullContent:     scrubbedText,
			SuggestedAction: "Check urgent direct message",
		})
		return
	}

	// 7. Emergency Keyword Hit Evaluation
	matchedKeyword := matchesEmergencyKeyword(scrubbedText)
	if matchedKeyword != "" {
		// For groups, pass through minimal Meta Ember triage to reject memes/news
		if entry.isGroup && s.metaClient != nil {
			isReal, reason, err := s.metaClient.ClassifyEmergency(context.Background(), scrubbedText)
			if err != nil || !isReal {
				log.Printf("[DUIT Companion Scanner] Group emergency keyword hit %q rejected by Ember triage: %s", matchedKeyword, reason)
				return
			}
		}

		summary := summarizeShort(scrubbedText, 180)
		s.alerter.TriggerAlert(context.Background(), CompanionAlert{
			ID:              fmt.Sprintf("EMERGENCY_%d", time.Now().UnixNano()),
			Timestamp:       time.Now(),
			SenderPhone:     entry.senderPhone,
			SenderName:      entry.senderName,
			ChatJID:         entry.chatJID,
			IsGroup:         entry.isGroup,
			Trigger:         TriggerEmergencyWord,
			Summary:         summary,
			FullContent:     scrubbedText,
			SuggestedAction: "Call contact immediately",
		})
		return
	}
}

// resolveSender resolves the true phone number and name, handling WhatsApp @lid IDs.
func (s *Scanner) resolveSender(ctx context.Context, cli *whatsmeow.Client, info types.MessageInfo) (phone, name string) {
	name = strings.TrimSpace(info.PushName)

	// In groups, Sender is the author; in 1:1 DMs, Chat is the contact
	targetJID := info.Sender
	if targetJID.IsEmpty() {
		targetJID = info.Chat
	}

	// Check if sender has @lid addressing
	if targetJID.Server == "lid" && cli != nil && cli.Store != nil && cli.Store.LIDs != nil {
		pn, err := cli.Store.LIDs.GetPNForLID(ctx, targetJID)
		if err == nil && !pn.IsEmpty() {
			phone = cleanPhoneNumber(pn.User)
		}
	}

	// Check SenderAlt if LID lookup did not resolve
	if phone == "" && !info.SenderAlt.IsEmpty() {
		phone = cleanPhoneNumber(info.SenderAlt.User)
	}

	if phone == "" {
		phone = cleanPhoneNumber(targetJID.User)
	}

	// Contact book name fallback
	if cli != nil && cli.Store != nil && cli.Store.Contacts != nil {
		contact, err := cli.Store.Contacts.GetContact(ctx, targetJID)
		if err == nil && contact.Found {
			if contact.FullName != "" {
				name = contact.FullName
			} else if contact.BusinessName != "" {
				name = contact.BusinessName
			} else if contact.PushName != "" && name == "" {
				name = contact.PushName
			}
		}
	}

	return phone, name
}

// checkVIPMatch checks if the phone or name matches the owner's VIP list.
func (s *Scanner) checkVIPMatch(ctx context.Context, phone, name string) (bool, string) {
	if s.vipStore == nil {
		return false, ""
	}

	vips, err := s.vipStore.GetCompanionVIPs(ctx, "")
	if err != nil || len(vips) == 0 {
		return false, ""
	}

	cleanP := cleanPhoneNumber(phone)
	lowerName := strings.ToLower(strings.TrimSpace(name))

	for _, v := range vips {
		cleanVIP := cleanPhoneNumber(v.Phone)
		if cleanVIP != "" && cleanP != "" && (cleanVIP == cleanP || strings.HasSuffix(cleanP, cleanVIP) || strings.HasSuffix(cleanVIP, cleanP)) {
			return true, v.Label
		}
		if lowerName != "" && strings.Contains(lowerName, strings.ToLower(v.Label)) {
			return true, v.Label
		}
	}

	return false, ""
}

// scrubSecrets strips OTPs, credit cards, and passwords in RAM.
func (s *Scanner) scrubSecrets(text string) string {
	res := otpRegex.ReplaceAllString(text, "[REDACTED OTP]")
	res = cardRegex.ReplaceAllString(res, "[REDACTED CARD]")
	res = passwordRegex.ReplaceAllString(res, "[REDACTED CREDENTIAL]")
	return res
}

// TestScrubSecrets exposes scrubSecrets for unit test validation.
func (s *Scanner) TestScrubSecrets(text string) string {
	return s.scrubSecrets(text)
}

func isRapidBurstCrisis(messages []string) bool {
	combined := strings.Join(messages, " ")
	qCount := strings.Count(combined, "?")
	exCount := strings.Count(combined, "!")
	return qCount >= 3 || exCount >= 3 || (qCount >= 2 && exCount >= 1)
}

func matchesEmergencyKeyword(text string) string {
	lower := strings.ToLower(text)
	for _, kw := range emergencyKeywords {
		if strings.Contains(lower, kw) {
			return kw
		}
	}
	return ""
}

func summarizeShort(text string, maxLen int) string {
	clean := strings.TrimSpace(strings.ReplaceAll(text, "\n", " — "))
	if len(clean) > maxLen {
		return clean[:maxLen-3] + "..."
	}
	return clean
}

func extractTextFromMessage(evt *events.Message) string {
	m := evt.Message
	if m == nil {
		return ""
	}
	if m.Conversation != nil {
		return *m.Conversation
	}
	if m.ExtendedTextMessage != nil && m.ExtendedTextMessage.Text != nil {
		return *m.ExtendedTextMessage.Text
	}
	if m.ImageMessage != nil && m.ImageMessage.Caption != nil {
		return *m.ImageMessage.Caption
	}
	if m.DocumentMessage != nil && m.DocumentMessage.Caption != nil {
		return *m.DocumentMessage.Caption
	}
	if m.VideoMessage != nil && m.VideoMessage.Caption != nil {
		return *m.VideoMessage.Caption
	}
	return ""
}

func (s *Scanner) pruneOldestChatLocked() {
	var oldestKey string
	var oldestTime time.Time
	for k, v := range s.activeChats {
		if oldestKey == "" || v.lastSeen.Before(oldestTime) {
			oldestKey = k
			oldestTime = v.lastSeen
		}
	}
	if oldestKey != "" {
		if entry, ok := s.activeChats[oldestKey]; ok && entry.timer != nil {
			entry.timer.Stop()
		}
		delete(s.activeChats, oldestKey)
	}
}
