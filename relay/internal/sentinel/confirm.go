package sentinel

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	ErrConfirmationNotFound = errors.New("confirmation not found or already consumed")
	ErrConfirmationExpired  = errors.New("confirmation token has expired (10-minute TTL)")
	ErrUserMismatch         = errors.New("confirmation does not belong to this user")
)

const ConfirmationTTL = 10 * time.Minute

// PendingAction holds the checkpointed state of an action awaiting confirmation.
type PendingAction struct {
	ShortCode     string                 `json:"short_code"`
	TokenHash     string                 `json:"token_hash"`
	UserID        string                 `json:"user_id"`
	ToolName      string                 `json:"tool_name"`
	Params        map[string]interface{} `json:"params"`
	ExpiresAt     time.Time              `json:"expires_at"`
	Consumed      bool                   `json:"consumed"`
	OutboundMsgID string                 `json:"outbound_msg_id,omitempty"`
	TrustTainted  bool                   `json:"trust_tainted,omitempty"`
	CreatedAt     time.Time              `json:"created_at,omitempty"`
	Seq           uint64                 `json:"seq,omitempty"`
}

// ApprovalStore defines persistent storage for Sentinel confirmations.
type ApprovalStore interface {
	SavePendingApproval(ctx context.Context, action *PendingAction) error
	ConsumeApproval(ctx context.Context, userID, shortCode string) (*PendingAction, error)
	CancelUserApprovals(ctx context.Context, userID string) error
}

// ApprovalLoader is optionally implemented by stores that can rehydrate unexpired approvals on boot.
type ApprovalLoader interface {
	LoadActiveApprovals(ctx context.Context) ([]*PendingAction, error)
}

// ConfirmationManager manages human-in-the-loop action confirmations.
type ConfirmationManager struct {
	mu      sync.RWMutex
	pending map[string]*PendingAction // keyed by uppercase short_code
	store   ApprovalStore
	seq     uint64
}

// NewConfirmationManager creates an in-memory confirmation manager.
func NewConfirmationManager() *ConfirmationManager {
	return &ConfirmationManager{
		pending: make(map[string]*PendingAction),
	}
}

// SetStore configures the persistent TiDB/Neon storage backend and rehydrates unexpired pending actions.
func (m *ConfirmationManager) SetStore(s ApprovalStore) {
	var loaded []*PendingAction
	if loader, ok := s.(ApprovalLoader); ok && s != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		loaded, _ = loader.LoadActiveApprovals(ctx)
		cancel()
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.store = s
	now := time.Now()
	for _, act := range loaded {
		if act == nil || act.ShortCode == "" || act.Consumed || now.After(act.ExpiresAt) {
			continue
		}
		code := strings.ToUpper(act.ShortCode)
		if _, exists := m.pending[code]; !exists {
			m.seq++
			act.Seq = m.seq
			m.pending[code] = act
		}
	}
}

// PersistPending saves updates to an existing pending action (e.g., after attaching an image).
func (m *ConfirmationManager) PersistPending(act *PendingAction) {
	if act == nil || m.store == nil {
		return
	}
	go func(a *PendingAction) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = m.store.SavePendingApproval(ctx, a)
	}(act)
}

// CreatePending creates a new pending confirmation with CF-XXXX code and SHA-256 token hash.
func (m *ConfirmationManager) CreatePending(userID, toolName string, params map[string]interface{}) (*PendingAction, string, error) {
	return m.CreatePendingWithTaint(userID, toolName, params, false)
}

// CreatePendingWithTaint creates a new pending confirmation with a unique CF-XXXX code,
// never cancelling or replacing existing unexpired pending actions for the same user.
func (m *ConfirmationManager) CreatePendingWithTaint(userID, toolName string, params map[string]interface{}, trustTainted bool) (*PendingAction, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()

	// Lazily prune long-expired or consumed actions to keep map bounded
	for k, existing := range m.pending {
		if existing.Consumed || now.Sub(existing.ExpiresAt) > time.Hour {
			delete(m.pending, k)
		}
	}

	// Generate unique 2-byte (4-hex) confirmation code: CF-XXXX
	var shortCode string
	for attempt := 0; attempt < 16; attempt++ {
		b := make([]byte, 2)
		if _, err := rand.Read(b); err != nil {
			return nil, "", err
		}
		candidate := fmt.Sprintf("CF-%s", strings.ToUpper(hex.EncodeToString(b)))
		if _, exists := m.pending[candidate]; !exists {
			shortCode = candidate
			break
		}
	}
	if shortCode == "" {
		return nil, "", fmt.Errorf("failed to allocate unique confirmation code")
	}

	// Salt for cryptographic SHA-256 hash
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, "", err
	}

	canonicalParams, _ := json.Marshal(params)
	h := sha256.New()
	h.Write([]byte(userID))
	h.Write([]byte(":"))
	h.Write([]byte(toolName))
	h.Write([]byte(":"))
	h.Write(canonicalParams)
	h.Write([]byte(":"))
	h.Write(salt)
	tokenHash := hex.EncodeToString(h.Sum(nil))

	m.seq++
	action := &PendingAction{
		ShortCode:    shortCode,
		TokenHash:    tokenHash,
		UserID:       userID,
		ToolName:     toolName,
		Params:       params,
		Seq:          m.seq,
		ExpiresAt:    now.Add(ConfirmationTTL),
		Consumed:     false,
		TrustTainted: trustTainted,
		CreatedAt:    now,
	}

	m.pending[shortCode] = action
	card := m.FormatConfirmationCard(action)

	if m.store != nil {
		go func(act *PendingAction) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = m.store.SavePendingApproval(ctx, act)
		}(action)
	}

	return action, card, nil
}

// BindOutboundMsgID binds the WhatsApp outbound message ID to the pending action.
func (m *ConfirmationManager) BindOutboundMsgID(shortCode, msgID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	shortCode = strings.ToUpper(shortCode)
	if act, ok := m.pending[shortCode]; ok {
		act.OutboundMsgID = msgID
	}
}

// containsWord checks if target exists as a standalone word (bounded by whitespace/punctuation) in s.
func containsWord(s, target string) bool {
	fields := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
	})
	for _, f := range fields {
		if f == strings.ToLower(target) {
			return true
		}
	}
	return false
}

// GetPendingAction returns a copy of an active (unconsumed, unexpired) pending action by short code.
func (m *ConfirmationManager) GetPendingAction(userID, shortCode string) (*PendingAction, bool) {
	code := strings.ToUpper(strings.TrimSpace(shortCode))
	if code == "" {
		return nil, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	act, ok := m.pending[code]
	if !ok || act.UserID != userID || act.Consumed || !time.Now().Before(act.ExpiresAt) {
		return nil, false
	}
	cp := *act
	if act.Params != nil {
		cp.Params = make(map[string]interface{}, len(act.Params))
		for k, v := range act.Params {
			cp.Params[k] = v
		}
	}
	return &cp, true
}

// SupersedePending implements "new-or:<shortCode>" draft replacement:
// if target has prefix "new-or:" (or is a CF-XXXX code), it cancels that prior draft if still active
// (silently falling back to creating a new draft if already consumed/expired) before creating the replacement.
func (m *ConfirmationManager) SupersedePending(userID, target, toolName string, params map[string]interface{}, trustTainted bool) (*PendingAction, string, error) {
	if strings.HasPrefix(target, "new-or:") {
		oldCode := strings.TrimSpace(strings.TrimPrefix(target, "new-or:"))
		if oldCode != "" {
			_ = m.CancelConfirmation(userID, oldCode)
		}
	} else if isConfirmationCode(target) {
		_ = m.CancelConfirmation(userID, normalizeConfirmationCode(target))
	}
	return m.CreatePendingWithTaint(userID, toolName, params, trustTainted)
}

// CancelOlderPendingOfTool marks prior unexecuted pending actions for the same user and tool as consumed,
// ensuring revised drafts supersede older actions instead of accumulating duplicates.
func (m *ConfirmationManager) CancelOlderPendingOfTool(userID, toolName string) int {
	m.mu.Lock()
	var codes []string
	for k, act := range m.pending {
		if act.UserID == userID && act.ToolName == toolName && !act.Consumed {
			act.Consumed = true
			delete(m.pending, k)
			codes = append(codes, act.ShortCode)
		}
	}
	st := m.store
	m.mu.Unlock()

	if st != nil && len(codes) > 0 {
		for _, code := range codes {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _ = st.ConsumeApproval(ctx, userID, code)
			cancel()
		}
	}
	return len(codes)
}

// BindLatestPendingForUser binds the outbound message ID to unbound pending actions for a user.
func (m *ConfirmationManager) BindLatestPendingForUser(userID, msgID string) {
	if msgID == "" {
		return
	}
	m.mu.Lock()
	var updated []*PendingAction
	for _, act := range m.pending {
		if act.UserID == userID && !act.Consumed && act.OutboundMsgID == "" {
			act.OutboundMsgID = msgID
			updated = append(updated, act)
		}
	}
	st := m.store
	m.mu.Unlock()

	if st != nil && len(updated) > 0 {
		go func(acts []*PendingAction) {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			for _, a := range acts {
				_ = st.SavePendingApproval(ctx, a)
			}
		}(updated)
	}
}

// ListPendingActions returns all unexpired and unconsumed pending actions for a user, sorted by created_at.
func (m *ConfirmationManager) ListPendingActions(userID string) []*PendingAction {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var list []*PendingAction
	now := time.Now()
	for _, act := range m.pending {
		if act.UserID == userID && !act.Consumed && now.Before(act.ExpiresAt) {
			list = append(list, act)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].CreatedAt.Equal(list[j].CreatedAt) {
			if list[i].Seq != list[j].Seq {
				return list[i].Seq < list[j].Seq
			}
			return list[i].ShortCode < list[j].ShortCode
		}
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
	return list
}

// ListActivePendingActions returns all unexpired and unconsumed pending actions for a user, sorted by created_at.
func (m *ConfirmationManager) ListActivePendingActions(userID string) []*PendingAction {
	return m.ListPendingActions(userID)
}

var LocIST = time.FixedZone("IST", 5*3600+1800)

// FormatTimeIST parses standard timestamps and formats them to human-readable IST.
func FormatTimeIST(raw string) string {
	if raw == "" {
		return ""
	}
	layouts := []string{
		time.RFC3339,
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, raw); err == nil {
			return t.In(LocIST).Format("03:04 PM IST, Jan 02")
		}
	}
	return raw
}

func formatTimeIST(raw string) string {
	return FormatTimeIST(raw)
}

func (m *ConfirmationManager) formatFooter(action *PendingAction, verb string) string {
	if verb == "" {
		verb = "go ahead"
	}
	if action.TrustTainted {
		return fmt.Sprintf("Quick heads-up — this uses info from an external email or page. Should I %s anyway? Just reply *yes* or *no*.", verb)
	}
	return fmt.Sprintf("Want me to %s? Just reply *yes*, tell me what to tweak, or *no* to skip.", verb)
}

// FormatConfirmationWithInFlight renders a friendly single-task confirmation that naturally
// notes any parallel tasks already executing in the background.
func (m *ConfirmationManager) FormatConfirmationWithInFlight(action *PendingAction, inFlight []string) string {
	summary := FormatPendingActionSummary(action)
	if len(inFlight) > 0 {
		prefix := fmt.Sprintf("I'm already working on *%s* right now! Meanwhile, ready for *%s* — should I go ahead with this too? Just reply *yes* or *no*.", strings.Join(inFlight, ", "), summary)
		if len(prefix) > 0 {
			return prefix
		}
	}
	return m.FormatConfirmationCard(action)
}

// FormatBatchConfirmationPrompt renders a clean, friendly single message summarizing multiple
// queued actions ready for plain yes/no or numbered confirmation.
func (m *ConfirmationManager) FormatBatchConfirmationPrompt(actions []*PendingAction, inFlight []string) string {
	if len(actions) == 0 {
		return ""
	}
	if len(actions) == 1 {
		return m.FormatConfirmationWithInFlight(actions[0], inFlight)
	}

	var sb strings.Builder
	if len(inFlight) > 0 {
		sb.WriteString(fmt.Sprintf("Still working on *%s* right now! Meanwhile, I have %d more tasks ready:\n", strings.Join(inFlight, ", "), len(actions)))
	} else {
		sb.WriteString(fmt.Sprintf("Got these %d tasks lined up and ready:\n", len(actions)))
	}
	hasTainted := false
	for i, act := range actions {
		if act.TrustTainted {
			hasTainted = true
		}
		sb.WriteString(fmt.Sprintf("%d. %s\n", i+1, FormatPendingActionSummary(act)))
	}
	if hasTainted {
		sb.WriteString("\nQuick heads-up — at least one uses info from an external email/page.\n")
	} else {
		sb.WriteString("\n")
	}
	sb.WriteString("Should I run all of these? Reply *yes* for all, give numbers like *yes 1* to pick specific ones, or *no* to cancel.")
	return strings.TrimSpace(sb.String())
}

// FormatPendingActionSummary returns a concise human-readable label for a pending action (e.g. "Google Doc 'duit test'").
func FormatPendingActionSummary(action *PendingAction) string {
	if action == nil {
		return "action"
	}
	normTool, normAct := NormalizeToolName(action.ToolName, action.Params)
	title, _ := action.Params["title"].(string)
	name, _ := action.Params["name"].(string)
	subject, _ := action.Params["subject"].(string)
	to, _ := action.Params["to"].(string)
	switch normTool {
	case "send_email", "gmail_send_email":
		if to != "" && subject != "" {
			return fmt.Sprintf("Email to %s (%q)", to, subject)
		}
		if to != "" {
			return fmt.Sprintf("Email to %s", to)
		}
		return "Send Email"
	case "reply_email", "gmail_reply_email":
		if to != "" {
			return fmt.Sprintf("Reply email to %s", to)
		}
		if msgID, _ := action.Params["message_id"].(string); msgID != "" {
			return fmt.Sprintf("Reply to email %s", msgID)
		}
		return "Reply to Email"
	case "modify_email", "gmail_modify_email":
		if normAct != "" {
			return fmt.Sprintf("Update email (%s)", strings.ReplaceAll(normAct, "_", " "))
		}
		return "Update Email Labels"
	case "trash_email", "delete_email", "gmail_trash_email":
		return "Move Email to Trash"
	case "create_calendar_event", "create_event", "calendar_create_event":
		if title != "" {
			return fmt.Sprintf("Calendar event %q", title)
		}
		return "Create Calendar Event"
	case "update_calendar_event", "edit_calendar_event", "reschedule_calendar_event", "calendar_update_event":
		if title != "" {
			return fmt.Sprintf("Update Calendar event %q", title)
		}
		return "Update Calendar Event"
	case "delete_calendar_event", "delete_event", "cancel_calendar_event", "remove_calendar_event", "calendar_delete_event":
		if title != "" {
			return fmt.Sprintf("Delete Calendar event %q", title)
		}
		return "Delete Calendar Event"
	case "post_linkedin_update", "post_update", "linkedin_post_update":
		return "LinkedIn post"
	case "workspace_drive":
		if name != "" {
			return fmt.Sprintf("Google Drive %s %q", strings.ReplaceAll(normAct, "_", " "), name)
		}
		return "Google Drive " + strings.ReplaceAll(normAct, "_", " ")
	case "workspace_docs":
		if title != "" {
			return fmt.Sprintf("Google Doc %q", title)
		}
		return "Google Doc " + strings.ReplaceAll(normAct, "_", " ")
	case "workspace_sheets":
		if title != "" {
			return fmt.Sprintf("Google Sheet %q", title)
		}
		return "Google Sheet " + strings.ReplaceAll(normAct, "_", " ")
	case "workspace_slides":
		if title != "" {
			return fmt.Sprintf("Google Slides %q", title)
		}
		return "Google Slides " + strings.ReplaceAll(normAct, "_", " ")
	case "workspace_forms":
		if title != "" {
			return fmt.Sprintf("Google Form %q", title)
		}
		return "Google Form"
	case "workspace_tasks":
		if title != "" {
			return fmt.Sprintf("Google Task %q", title)
		}
		return "Google Task " + normAct
	case "workspace_contacts":
		if name != "" {
			return fmt.Sprintf("Google Contact %q", name)
		}
		return "Google Contact " + normAct
	case "workspace_apps_script":
		if title != "" {
			return fmt.Sprintf("Apps Script %q", title)
		}
		return "Apps Script " + strings.ReplaceAll(normAct, "_", " ")
	case "github_action":
		repo, _ := action.Params["repo"].(string)
		branch, _ := action.Params["branch"].(string)
		filePath, _ := action.Params["path"].(string)
		switch normAct {
		case "create_pull_request", "create_pr":
			if title != "" && repo != "" {
				return fmt.Sprintf("GitHub PR in %s (%q)", repo, title)
			}
			return fmt.Sprintf("GitHub pull request in %s", repo)
		case "commit_file":
			if filePath != "" && repo != "" {
				return fmt.Sprintf("Commit %s to %s", filePath, repo)
			}
			return fmt.Sprintf("GitHub commit in %s", repo)
		case "create_branch":
			if branch != "" && repo != "" {
				return fmt.Sprintf("Create branch %s in %s", branch, repo)
			}
		case "create_comment", "add_comment":
			if repo != "" {
				return fmt.Sprintf("Comment on %s issue/PR", repo)
			}
		}
		if title != "" && repo != "" {
			return fmt.Sprintf("GitHub issue in %s (%q)", repo, title)
		}
		if repo != "" {
			return fmt.Sprintf("GitHub action in %s", repo)
		}
		return "GitHub " + strings.ReplaceAll(normAct, "_", " ")
	case "notion_action":
		if title != "" {
			return fmt.Sprintf("Notion page %q", title)
		}
		return "Notion " + strings.ReplaceAll(normAct, "_", " ")
	case "zoho_action":
		if title != "" {
			return fmt.Sprintf("Zoho %s (%q)", strings.ReplaceAll(normAct, "_", " "), title)
		}
		return "Zoho " + strings.ReplaceAll(normAct, "_", " ")
	case "dynamic_connector_action":
		connID, _ := action.Params["connector_id"].(string)
		method, _ := action.Params["method"].(string)
		path, _ := action.Params["path"].(string)
		if method == "" {
			method = "POST"
		}
		return fmt.Sprintf("%s %s %s", strings.ToUpper(method), connID, path)
	case "jobs_manage", "workspace_jobs", "agent_jobs":
		if title != "" {
			return fmt.Sprintf("Autopilot job %q", title)
		}
		return "Autopilot automation job"

	case "slack_action":
		ch, _ := action.Params["channel"].(string)
		if ch != "" {
			return fmt.Sprintf("Slack message to %s", ch)
		}
		return "Slack " + strings.ReplaceAll(normAct, "_", " ")
	case "linear_action":
		if title != "" {
			return fmt.Sprintf("Linear issue (%q)", title)
		}
		if id, _ := action.Params["issue_id"].(string); id != "" {
			return fmt.Sprintf("Linear update on %s", id)
		}
		return "Linear " + strings.ReplaceAll(normAct, "_", " ")
	case "jira_action":
		sum, _ := action.Params["summary"].(string)
		if sum == "" {
			sum = title
		}
		if key, _ := action.Params["issue_key"].(string); key != "" {
			return fmt.Sprintf("Jira update on %s", key)
		}
		if sum != "" {
			return fmt.Sprintf("Jira issue (%q)", sum)
		}
		return "Jira " + strings.ReplaceAll(normAct, "_", " ")
	case "travel_action":
		if title != "" {
			return fmt.Sprintf("Travel booking (%s)", title)
		}
		if city, _ := action.Params["city"].(string); city != "" {
			return fmt.Sprintf("Hotel booking plan in %s", city)
		}
		orig, _ := action.Params["origin"].(string)
		dest, _ := action.Params["destination"].(string)
		if orig != "" && dest != "" {
			return fmt.Sprintf("Trip %s -> %s", orig, dest)
		}
		return "Travel itinerary"
	default:
		return strings.ReplaceAll(normTool, "_", " ")
	}
}

func formatAgeShort(d time.Duration) string {
	if d < time.Minute {
		s := int(d.Seconds())
		if s < 0 {
			s = 0
		}
		return fmt.Sprintf("%ds ago", s)
	}
	return fmt.Sprintf("%dm ago", int(d.Minutes()))
}

func (m *ConfirmationManager) formatDisambiguationList(active []*PendingAction) string {
	now := time.Now()
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("You have %d actions waiting. Reply *YES CF-XXXX* for the one you mean:\n", len(active)))
	for i, act := range active {
		age := formatAgeShort(now.Sub(act.CreatedAt))
		sb.WriteString(fmt.Sprintf("%d. %s — *%s* (%s)\n", i+1, FormatPendingActionSummary(act), act.ShortCode, age))
	}
	return strings.TrimSpace(sb.String())
}

// FormatConfirmationCard produces clean, human-readable plain English confirmation cards with zero snake_case labels.
func (m *ConfirmationManager) FormatConfirmationCard(action *PendingAction) string {
	normTool, _ := NormalizeToolName(action.ToolName, action.Params)
	var details strings.Builder
	actionTitle := "Confirm Action"
	verb := "confirm"

	switch normTool {
	case "send_email", "reply_email", "gmail_send_email":
		var sb strings.Builder
		if normTool == "reply_email" {
			sb.WriteString("I've got this email reply ready:\n\n")
		} else {
			sb.WriteString("I've got this email draft ready:\n\n")
		}
		if msgID, ok := action.Params["message_id"].(string); ok && msgID != "" {
			sb.WriteString(fmt.Sprintf("*Replying To ID:* %s\n", msgID))
		}
		if to, ok := action.Params["to"].(string); ok && to != "" {
			sb.WriteString(fmt.Sprintf("*To:* %s\n", to))
		}
		if subject, ok := action.Params["subject"].(string); ok && subject != "" {
			sb.WriteString(fmt.Sprintf("*Subject:* %s\n", subject))
		}
		if body, ok := action.Params["body"].(string); ok && body != "" {
			sb.WriteString(fmt.Sprintf("*Body:*\n%s\n", body))
		}
		sb.WriteString("\n")
		sb.WriteString(m.formatFooter(action, "send it"))
		return sb.String()

	case "modify_email", "gmail_modify_email":
		var sb strings.Builder
		sb.WriteString("Ready to update this Gmail message:\n\n")
		if act, ok := action.Params["action"].(string); ok && act != "" {
			sb.WriteString(fmt.Sprintf("*Action:* %s\n", strings.ReplaceAll(act, "_", " ")))
		}
		if msgID, ok := action.Params["message_id"].(string); ok && msgID != "" {
			sb.WriteString(fmt.Sprintf("*Message ID:* %s\n", msgID))
		}
		sb.WriteString("\n")
		sb.WriteString(m.formatFooter(action, "apply it"))
		return sb.String()

	case "trash_email", "delete_email", "gmail_trash_email":
		var sb strings.Builder
		sb.WriteString("Ready to move this email to Gmail Trash:\n\n")
		if msgID, ok := action.Params["message_id"].(string); ok && msgID != "" {
			sb.WriteString(fmt.Sprintf("*Message ID:* %s\n", msgID))
		}
		sb.WriteString("\n")
		sb.WriteString(m.formatFooter(action, "move to trash"))
		return sb.String()

	case "producthunt_action":
		act, _ := action.Params["action"].(string)
		var sb strings.Builder
		sb.WriteString("Ready for this Product Hunt launch action:\n\n")
		if act != "" {
			sb.WriteString(fmt.Sprintf("*Action:* %s\n", act))
		}
		if u, ok := action.Params["url"].(string); ok && u != "" {
			sb.WriteString(fmt.Sprintf("*URL:* %s\n", u))
		}
		if lid, ok := action.Params["launch_id"].(string); ok && lid != "" {
			sb.WriteString(fmt.Sprintf("*Launch ID:* %s\n", lid))
		}
		if vals, ok := action.Params["values"].(map[string]interface{}); ok {
			if name, ok := vals["name"].(string); ok && name != "" {
				sb.WriteString(fmt.Sprintf("*Product:* %s\n", name))
			}
			if tagline, ok := vals["tagline"].(string); ok && tagline != "" {
				sb.WriteString(fmt.Sprintf("*Tagline:* %s\n", tagline))
			}
			if ld, ok := vals["launchDate"].(string); ok && ld != "" {
				sb.WriteString(fmt.Sprintf("*Launch Date (PT):* %s\n", ld))
			}
		}
		sb.WriteString("\n")
		sb.WriteString(m.formatFooter(action, "proceed"))
		return sb.String()

	case "create_calendar_event", "create_event", "calendar_create_event":
		var sb strings.Builder
		sb.WriteString("Ready to put this on your calendar:\n\n")
		if title, ok := action.Params["title"].(string); ok && title != "" {
			sb.WriteString(fmt.Sprintf("*Event:* %s\n", title))
		}
		if start, ok := action.Params["start_time"].(string); ok && start != "" {
			sb.WriteString(fmt.Sprintf("*Time:* %s\n", formatTimeIST(start)))
		}
		sb.WriteString("\n")
		sb.WriteString(m.formatFooter(action, "lock it in"))
		return sb.String()

	case "update_calendar_event", "edit_calendar_event", "reschedule_calendar_event", "calendar_update_event":
		var sb strings.Builder
		sb.WriteString("Ready to update this calendar event:\n\n")
		if title, ok := action.Params["title"].(string); ok && title != "" {
			sb.WriteString(fmt.Sprintf("*Event:* %s\n", title))
		}
		if eventID, ok := action.Params["event_id"].(string); ok && eventID != "" {
			sb.WriteString(fmt.Sprintf("*Event ID:* %s\n", eventID))
		}
		if start, ok := action.Params["start_time"].(string); ok && start != "" {
			sb.WriteString(fmt.Sprintf("*New Time:* %s\n", formatTimeIST(start)))
		}
		sb.WriteString("\n")
		sb.WriteString(m.formatFooter(action, "update it"))
		return sb.String()

	case "delete_calendar_event", "delete_event", "cancel_calendar_event", "remove_calendar_event", "calendar_delete_event":
		var sb strings.Builder
		sb.WriteString("Ready to delete this calendar event:\n\n")
		if title, ok := action.Params["title"].(string); ok && title != "" {
			sb.WriteString(fmt.Sprintf("*Event:* %s\n", title))
		}
		if eventID, ok := action.Params["event_id"].(string); ok && eventID != "" {
			sb.WriteString(fmt.Sprintf("*Event ID:* %s\n", eventID))
		}
		sb.WriteString("\n")
		sb.WriteString(m.formatFooter(action, "delete it"))
		return sb.String()

	case "post_linkedin_update", "post_update", "linkedin_post_update":
		var sb strings.Builder
		sb.WriteString("Ready to post this on LinkedIn:\n\n")
		if text, ok := action.Params["text"].(string); ok && text != "" {
			sb.WriteString(fmt.Sprintf("%s\n", text))
		}
		if imgB64, ok := action.Params["image_b64"].(string); (ok && imgB64 != "") || action.Params["has_image"] == true {
			sb.WriteString("\n*Attachment:* Image included 🖼️\n")
		} else if imgURL, ok := action.Params["image_url"].(string); ok && strings.TrimSpace(imgURL) != "" {
			sb.WriteString("\n*Attachment:* Image included 🖼️\n")
		}
		sb.WriteString("\n")
		sb.WriteString(m.formatFooter(action, "publish it"))
		return sb.String()

	case "reminders_manage", "workspace_reminders":
		var sb strings.Builder
		sb.WriteString("Here's the reminder ready to set:\n\n")
		if title, ok := action.Params["title"].(string); ok && title != "" {
			sb.WriteString(fmt.Sprintf("*Title:* %s\n", title))
		}
		if due, ok := action.Params["due_at"].(string); ok && due != "" {
			sb.WriteString(fmt.Sprintf("*Due:* %s\n", FormatTimeIST(due)))
		}
		sb.WriteString("\n")
		sb.WriteString(m.formatFooter(action, "set"))
		return sb.String()

	case "memory_manage", "workspace_memory":
		var sb strings.Builder
		sb.WriteString("Here's the fact ready to remember:\n\n")
		if fact, ok := action.Params["fact"].(string); ok && fact != "" {
			sb.WriteString(fmt.Sprintf("*Fact:* %s\n", fact))
		}
		sb.WriteString("\n")
		sb.WriteString(m.formatFooter(action, "save"))
		return sb.String()

	case "workspace_drive", "drive_action":
		act, _ := action.Params["action"].(string)
		verb = "confirm"
		switch act {
		case "create_folder":
			actionTitle = "Create Google Drive Folder"
			if name, ok := action.Params["name"].(string); ok && name != "" {
				details.WriteString(fmt.Sprintf("*Folder Name:* %s\n", name))
			}
		case "move_file":
			actionTitle = "Move Google Drive File"
			if fileID, ok := action.Params["file_id"].(string); ok && fileID != "" {
				details.WriteString(fmt.Sprintf("*File ID:* %s\n", fileID))
			}
			if target, ok := action.Params["new_folder_id"].(string); ok && target != "" {
				details.WriteString(fmt.Sprintf("*Destination Folder:* %s\n", target))
			}
		case "share_file":
			actionTitle = "Share Google Drive File"
			if fileID, ok := action.Params["file_id"].(string); ok && fileID != "" {
				details.WriteString(fmt.Sprintf("*File ID:* %s\n", fileID))
			}
			if email, ok := action.Params["email"].(string); ok && email != "" {
				details.WriteString(fmt.Sprintf("*Share With:* %s\n", email))
			}
			if role, ok := action.Params["role"].(string); ok && role != "" {
				details.WriteString(fmt.Sprintf("*Access Level:* %s\n", role))
			}
		case "rename_file":
			actionTitle = "Rename Google Drive File"
			if fileID, ok := action.Params["file_id"].(string); ok && fileID != "" {
				details.WriteString(fmt.Sprintf("*File ID:* %s\n", fileID))
			}
			newName, _ := action.Params["new_name"].(string)
			if newName == "" {
				newName, _ = action.Params["name"].(string)
			}
			if newName != "" {
				details.WriteString(fmt.Sprintf("*New Name:* %s\n", newName))
			}
		case "delete_file":
			actionTitle = "Delete Google Drive File"
			verb = "delete it"
			if fileID, ok := action.Params["file_id"].(string); ok && fileID != "" {
				details.WriteString(fmt.Sprintf("*File ID:* %s\n", fileID))
			}
		default:
			actionTitle = "Google Drive Update"
		}

	case "workspace_docs", "docs_action":
		act, _ := action.Params["action"].(string)
		verb = "confirm"
		switch act {
		case "create":
			actionTitle = "Create Google Document"
			if title, ok := action.Params["title"].(string); ok && title != "" {
				details.WriteString(fmt.Sprintf("*Title:* %s\n", title))
			}
		case "append_text":
			actionTitle = "Append to Google Document"
			if docID, ok := action.Params["document_id"].(string); ok && docID != "" {
				details.WriteString(fmt.Sprintf("*Document ID:* %s\n", docID))
			}
			if text, ok := action.Params["text"].(string); ok && text != "" {
				cleanText := text
				if len(cleanText) > 100 {
					cleanText = cleanText[:97] + "..."
				}
				details.WriteString(fmt.Sprintf("*Text:* %s\n", cleanText))
			}
		case "replace_text":
			actionTitle = "Update Google Document"
			if docID, ok := action.Params["document_id"].(string); ok && docID != "" {
				details.WriteString(fmt.Sprintf("*Document ID:* %s\n", docID))
			}
			if target, ok := action.Params["target"].(string); ok && target != "" {
				details.WriteString(fmt.Sprintf("*Find:* %s\n", target))
			}
			if rep, ok := action.Params["replacement"].(string); ok && rep != "" {
				details.WriteString(fmt.Sprintf("*Replace With:* %s\n", rep))
			}
		case "delete", "delete_file":
			actionTitle = "Delete Google Document"
			verb = "delete it"
			if docID, ok := action.Params["document_id"].(string); ok && docID != "" {
				details.WriteString(fmt.Sprintf("*Document ID:* %s\n", docID))
			}
		default:
			actionTitle = "Google Document Update"
		}

	case "workspace_sheets", "sheets_action":
		act, _ := action.Params["action"].(string)
		verb = "confirm"
		switch act {
		case "create":
			actionTitle = "Create Google Spreadsheet"
			if title, ok := action.Params["title"].(string); ok && title != "" {
				details.WriteString(fmt.Sprintf("*Title:* %s\n", title))
			}
		case "write_range", "append_row", "append_rows":
			actionTitle = "Update Google Sheet"
			if sheetID, ok := action.Params["spreadsheet_id"].(string); ok && sheetID != "" {
				details.WriteString(fmt.Sprintf("*Sheet ID:* %s\n", sheetID))
			}
			if rangeName, ok := action.Params["range"].(string); ok && rangeName != "" {
				details.WriteString(fmt.Sprintf("*Target Range:* %s\n", rangeName))
			}
		case "clear_range":
			actionTitle = "Clear Google Sheet Range"
			verb = "clear it"
			if sheetID, ok := action.Params["spreadsheet_id"].(string); ok && sheetID != "" {
				details.WriteString(fmt.Sprintf("*Sheet ID:* %s\n", sheetID))
			}
			if rangeName, ok := action.Params["range"].(string); ok && rangeName != "" {
				details.WriteString(fmt.Sprintf("*Range:* %s\n", rangeName))
			}
		case "delete", "delete_file":
			actionTitle = "Delete Google Spreadsheet"
			verb = "delete it"
			if sheetID, ok := action.Params["spreadsheet_id"].(string); ok && sheetID != "" {
				details.WriteString(fmt.Sprintf("*Sheet ID:* %s\n", sheetID))
			}
		default:
			actionTitle = "Google Sheet Update"
		}

	case "workspace_slides", "slides_action":
		act, _ := action.Params["action"].(string)
		verb = "confirm"
		switch act {
		case "create":
			actionTitle = "Create Google Slides Presentation"
			if title, ok := action.Params["title"].(string); ok && title != "" {
				details.WriteString(fmt.Sprintf("*Title:* %s\n", title))
			}
		case "add_slide":
			actionTitle = "Add Slide to Presentation"
			if presID, ok := action.Params["presentation_id"].(string); ok && presID != "" {
				details.WriteString(fmt.Sprintf("*Presentation ID:* %s\n", presID))
			}
			if title, ok := action.Params["title"].(string); ok && title != "" {
				details.WriteString(fmt.Sprintf("*Slide Title:* %s\n", title))
			}
		case "delete", "delete_file":
			actionTitle = "Delete Google Slides Presentation"
			verb = "delete it"
			if presID, ok := action.Params["presentation_id"].(string); ok && presID != "" {
				details.WriteString(fmt.Sprintf("*Presentation ID:* %s\n", presID))
			}
		default:
			actionTitle = "Update Google Slides Presentation"
			if presID, ok := action.Params["presentation_id"].(string); ok && presID != "" {
				details.WriteString(fmt.Sprintf("*Presentation ID:* %s\n", presID))
			}
		}

	case "workspace_forms", "forms_action":
		act, _ := action.Params["action"].(string)
		if strings.EqualFold(act, "delete") || strings.EqualFold(act, "delete_file") {
			actionTitle = "Delete Google Form"
			verb = "delete it"
			if formID, ok := action.Params["form_id"].(string); ok && formID != "" {
				details.WriteString(fmt.Sprintf("*Form ID:* %s\n", formID))
			}
			break
		}
		verb = "create"
		var sb strings.Builder
		sb.WriteString("Here's the form ready to create:\n\n")
		if title, ok := action.Params["title"].(string); ok && title != "" {
			sb.WriteString(fmt.Sprintf("*Title:* %s\n", title))
		}
		if desc, ok := action.Params["description"].(string); ok && desc != "" {
			sb.WriteString(fmt.Sprintf("*Description:* %s\n", desc))
		}
		if qList, ok := action.Params["questions"].([]interface{}); ok && len(qList) > 0 {
			sb.WriteString(fmt.Sprintf("*Questions:* %d questions included\n", len(qList)))
		} else if qs, ok := action.Params["questions"].([]string); ok && len(qs) > 0 {
			sb.WriteString(fmt.Sprintf("*Questions:* %d questions included\n", len(qs)))
		}
		sb.WriteString("\n")
		sb.WriteString(m.formatFooter(action, verb))
		return sb.String()

	case "workspace_tasks", "tasks_action":
		act, _ := action.Params["action"].(string)
		verb = "confirm"
		switch act {
		case "complete":
			actionTitle = "Complete Google Task"
			if taskID, ok := action.Params["task_id"].(string); ok && taskID != "" {
				details.WriteString(fmt.Sprintf("*Task ID:* %s\n", taskID))
			}
		case "update":
			actionTitle = "Update Google Task"
			if taskID, ok := action.Params["task_id"].(string); ok && taskID != "" {
				details.WriteString(fmt.Sprintf("*Task ID:* %s\n", taskID))
			}
			if title, ok := action.Params["title"].(string); ok && title != "" {
				details.WriteString(fmt.Sprintf("*New Title:* %s\n", title))
			}
		case "delete":
			actionTitle = "Delete Google Task"
			verb = "delete it"
			if taskID, ok := action.Params["task_id"].(string); ok && taskID != "" {
				details.WriteString(fmt.Sprintf("*Task ID:* %s\n", taskID))
			}
		default:
			actionTitle = "Create Google Task"
			if title, ok := action.Params["title"].(string); ok && title != "" {
				details.WriteString(fmt.Sprintf("*Task Title:* %s\n", title))
			}
			if due, ok := action.Params["due"].(string); ok && due != "" {
				details.WriteString(fmt.Sprintf("*Due:* %s\n", formatTimeIST(due)))
			}
		}

	case "workspace_contacts", "contacts_action":
		actionTitle = "Add Google Contact"
		verb = "add"
		if name, ok := action.Params["name"].(string); ok && name != "" {
			details.WriteString(fmt.Sprintf("*Name:* %s\n", name))
		}
		if email, ok := action.Params["email"].(string); ok && email != "" {
			details.WriteString(fmt.Sprintf("*Email:* %s\n", email))
		}
		if phone, ok := action.Params["phone"].(string); ok && phone != "" {
			details.WriteString(fmt.Sprintf("*Phone:* %s\n", phone))
		}

	case "workspace_apps_script", "apps_script_action":
		act, _ := action.Params["action"].(string)
		verb = "confirm"
		if act == "deploy" {
			actionTitle = "Deploy Google Apps Script"
			if scriptID, ok := action.Params["script_id"].(string); ok && scriptID != "" {
				details.WriteString(fmt.Sprintf("*Script ID:* %s\n", scriptID))
			}
		} else {
			actionTitle = "Create Google Apps Script Project"
			if title, ok := action.Params["title"].(string); ok && title != "" {
				details.WriteString(fmt.Sprintf("*Project Title:* %s\n", title))
			}
		}

	case "zoho_action":
		_, zAct := NormalizeToolName(action.ToolName, action.Params)
		return fmt.Sprintf("Ready to run Zoho Workspace action *%s*. Confirm to proceed.", strings.ReplaceAll(zAct, "_", " "))

	case "dynamic_connector_action":
		connID, _ := action.Params["connector_id"].(string)
		method, _ := action.Params["method"].(string)
		path, _ := action.Params["path"].(string)
		if method == "" {
			method = "POST"
		}
		return fmt.Sprintf("Ready to call connected app *%s* (`%s %s`). Confirm to execute.", connID, strings.ToUpper(method), path)

	case "github_action":
		_, ghAct := NormalizeToolName(action.ToolName, action.Params)
		var sb strings.Builder
		switch ghAct {
		case "create_pull_request", "create_pr":
			sb.WriteString("Ready to open this GitHub pull request:\n\n")
		case "commit_file":
			sb.WriteString("Ready to commit this file to GitHub:\n\n")
		case "create_branch":
			sb.WriteString("Ready to create this GitHub branch:\n\n")
		case "create_comment", "add_comment":
			sb.WriteString("Ready to post this GitHub comment:\n\n")
		default:
			sb.WriteString("Ready to open this GitHub issue:\n\n")
		}
		if repo, ok := action.Params["repo"].(string); ok && repo != "" {
			sb.WriteString(fmt.Sprintf("*Repo:* %s\n", repo))
		}
		if filePath, ok := action.Params["path"].(string); ok && filePath != "" {
			sb.WriteString(fmt.Sprintf("*Path:* %s\n", filePath))
		}
		if branch, ok := action.Params["branch"].(string); ok && branch != "" {
			sb.WriteString(fmt.Sprintf("*Branch:* %s\n", branch))
		}
		if head, ok := action.Params["head"].(string); ok && head != "" {
			base, _ := action.Params["base"].(string)
			sb.WriteString(fmt.Sprintf("*Branches:* %s -> %s\n", head, base))
		}
		if msg, ok := action.Params["message"].(string); ok && msg != "" {
			sb.WriteString(fmt.Sprintf("*Commit Message:* %s\n", msg))
		}
		if title, ok := action.Params["title"].(string); ok && title != "" {
			sb.WriteString(fmt.Sprintf("*Title:* %s\n", title))
		}
		if body, ok := action.Params["body"].(string); ok && body != "" {
			clean := body
			if len(clean) > 120 {
				clean = clean[:117] + "..."
			}
			sb.WriteString(fmt.Sprintf("*Body:* %s\n", clean))
		}
		sb.WriteString("\n")
		sb.WriteString(m.formatFooter(action, "proceed"))
		return sb.String()

	case "notion_action":
		var sb strings.Builder
		sb.WriteString("Ready to create this Notion page:\n\n")
		if title, ok := action.Params["title"].(string); ok && title != "" {
			sb.WriteString(fmt.Sprintf("*Title:* %s\n", title))
		}
		if parent, ok := action.Params["parent_id"].(string); ok && parent != "" {
			sb.WriteString(fmt.Sprintf("*Parent ID:* %s\n", parent))
		}
		sb.WriteString("\n")
		sb.WriteString(m.formatFooter(action, "create it"))
		return sb.String()

	case "jobs_manage", "workspace_jobs", "agent_jobs":
		var sb strings.Builder
		sb.WriteString("Ready to enable autopilot automation:\n\n")
		if t, ok := action.Params["title"].(string); ok && t != "" {
			sb.WriteString(fmt.Sprintf("*Job:* %s\n", t))
		}
		if r, ok := action.Params["repeat_rule"].(string); ok && r != "" {
			sb.WriteString(fmt.Sprintf("*Cadence:* %s\n", r))
		}
		sb.WriteString("*Mode:* Auto-execute scheduled runs (no per-run confirmation)\n")
		if instr, ok := action.Params["instruction"].(string); ok && instr != "" {
			if len(instr) > 180 {
				instr = instr[:177] + "..."
			}
			sb.WriteString(fmt.Sprintf("*Task:* %s\n", instr))
		}
		sb.WriteString("\n")
		sb.WriteString(m.formatFooter(action, "enable autopilot"))
		return sb.String()

	case "slack_action":
		var sb strings.Builder
		sb.WriteString("Ready to post this on Slack:\n\n")
		if ch, ok := action.Params["channel"].(string); ok && ch != "" {
			sb.WriteString(fmt.Sprintf("*Channel:* %s\n", ch))
		}
		if txt, ok := action.Params["text"].(string); ok && txt != "" {
			sb.WriteString(fmt.Sprintf("*Message:*\n%s\n", txt))
		}
		sb.WriteString("\n")
		sb.WriteString(m.formatFooter(action, "post it"))
		return sb.String()

	case "linear_action":
		act, _ := action.Params["action"].(string)
		var sb strings.Builder
		sb.WriteString("Ready to update Linear:\n\n")
		if act != "" {
			sb.WriteString(fmt.Sprintf("*Action:* %s\n", act))
		}
		if team, ok := action.Params["team"].(string); ok && team != "" {
			sb.WriteString(fmt.Sprintf("*Team:* %s\n", team))
		}
		if id, ok := action.Params["issue_id"].(string); ok && id != "" {
			sb.WriteString(fmt.Sprintf("*Issue:* %s\n", id))
		}
		if t, ok := action.Params["title"].(string); ok && t != "" {
			sb.WriteString(fmt.Sprintf("*Title:* %s\n", t))
		}
		if st, ok := action.Params["status"].(string); ok && st != "" {
			sb.WriteString(fmt.Sprintf("*Status:* %s\n", st))
		}
		if body, ok := action.Params["body"].(string); ok && body != "" {
			sb.WriteString(fmt.Sprintf("*Comment:* %s\n", body))
		}
		sb.WriteString("\n")
		sb.WriteString(m.formatFooter(action, "apply it"))
		return sb.String()

	case "jira_action":
		act, _ := action.Params["action"].(string)
		var sb strings.Builder
		sb.WriteString("Ready to update Jira:\n\n")
		if act != "" {
			sb.WriteString(fmt.Sprintf("*Action:* %s\n", act))
		}
		if pk, ok := action.Params["project_key"].(string); ok && pk != "" {
			sb.WriteString(fmt.Sprintf("*Project:* %s\n", pk))
		}
		if key, ok := action.Params["issue_key"].(string); ok && key != "" {
			sb.WriteString(fmt.Sprintf("*Issue:* %s\n", key))
		}
		if sum, ok := action.Params["summary"].(string); ok && sum != "" {
			sb.WriteString(fmt.Sprintf("*Summary:* %s\n", sum))
		} else if t, ok := action.Params["title"].(string); ok && t != "" {
			sb.WriteString(fmt.Sprintf("*Summary:* %s\n", t))
		}
		if st, ok := action.Params["status"].(string); ok && st != "" {
			sb.WriteString(fmt.Sprintf("*Status:* %s\n", st))
		}
		if body, ok := action.Params["body"].(string); ok && body != "" {
			sb.WriteString(fmt.Sprintf("*Comment:* %s\n", body))
		}
		sb.WriteString("\n")
		sb.WriteString(m.formatFooter(action, "apply it"))
		return sb.String()

	case "travel_action":
		var sb strings.Builder
		sb.WriteString("Ready to prepare/save this travel booking:\n\n")
		if t, ok := action.Params["title"].(string); ok && t != "" {
			sb.WriteString(fmt.Sprintf("*Trip:* %s\n", t))
		}
		if orig, _ := action.Params["origin"].(string); orig != "" {
			dest, _ := action.Params["destination"].(string)
			sb.WriteString(fmt.Sprintf("*Route:* %s -> %s\n", orig, dest))
		}
		if city, ok := action.Params["city"].(string); ok && city != "" {
			sb.WriteString(fmt.Sprintf("*City:* %s\n", city))
		}
		if d, ok := action.Params["departure_date"].(string); ok && d != "" {
			sb.WriteString(fmt.Sprintf("*Date:* %s\n", d))
		} else if ci, ok := action.Params["check_in"].(string); ok && ci != "" {
			co, _ := action.Params["check_out"].(string)
			sb.WriteString(fmt.Sprintf("*Dates:* %s to %s\n", ci, co))
		}
		if price, ok := action.Params["price"].(string); ok && price != "" {
			sb.WriteString(fmt.Sprintf("*Quoted Rate:* %s\n", price))
		}
		sb.WriteString("\n")
		sb.WriteString(m.formatFooter(action, "proceed"))
		return sb.String()

	default:
		actionTitle = strings.ReplaceAll(strings.Title(strings.ReplaceAll(normTool, "_", " ")), "  ", " ")
		for k, v := range action.Params {
			if k != "action" {
				cleanKey := strings.Title(strings.ReplaceAll(k, "_", " "))
				details.WriteString(fmt.Sprintf("*%s:* %v\n", cleanKey, v))
			}
		}
	}

	if details.Len() == 0 {
		return fmt.Sprintf("Ready for *%s* — %s", FormatPendingActionSummary(action), m.formatFooter(action, verb))
	}
	return fmt.Sprintf("Ready to handle *%s*:\n\n%s\n%s",
		actionTitle, strings.TrimSpace(details.String()), m.formatFooter(action, verb))
}

// FormatExecutionResponse synthesizes a clean, warm, human WhatsApp confirmation output
// replacing raw CLI or database IDs (e.g. Task ID, JSON dumps) with natural conversational text.
func FormatExecutionResponse(action *PendingAction, rawResult string) string {
	if action == nil {
		return rawResult
	}

	normTool, normAct := NormalizeToolName(action.ToolName, action.Params)

	switch normTool {
	case "reminders_manage", "workspace_reminders":
		title, _ := action.Params["title"].(string)
		if title == "" {
			title, _ = action.Params["summary"].(string)
		}
		if title == "" {
			title = "task"
		}
		dueAt, _ := action.Params["due_at"].(string)
		if dueAt != "" {
			return fmt.Sprintf("Locked in — reminder set for %s (%s). [REACT:👍]", title, FormatTimeIST(dueAt))
		}
		return fmt.Sprintf("Locked in — reminder set for %s. [REACT:👍]", title)

	case "memory_manage", "workspace_memory":
		fact, _ := action.Params["fact"].(string)
		if fact != "" {
			return fmt.Sprintf("Locked in — remembered %q. [REACT:👍]", fact)
		}
		return "Locked in and saved to memory. [REACT:👍]"

	case "send_email", "gmail_send_email":
		to, _ := action.Params["to"].(string)
		subject, _ := action.Params["subject"].(string)
		msgIDNote := ""
		if idx := strings.Index(rawResult, "Message ID:"); idx != -1 {
			msgIDNote = " (" + strings.TrimSpace(rawResult[idx:]) + ")"
		}
		if to != "" && subject != "" {
			return fmt.Sprintf("Sent — your email to %s with subject %q has been sent%s. [REACT:📨]", to, subject, msgIDNote)
		}
		if to != "" {
			return fmt.Sprintf("Sent — your email to %s is on its way%s. [REACT:📨]", to, msgIDNote)
		}
		return fmt.Sprintf("Sent — your email is on its way%s. [REACT:📨]", msgIDNote)

	case "reply_email", "gmail_reply_email":
		if strings.TrimSpace(rawResult) != "" {
			return strings.TrimSpace(rawResult) + " [REACT:📨]"
		}
		return "Sent — your email reply has been sent. [REACT:📨]"

	case "modify_email", "gmail_modify_email":
		if strings.TrimSpace(rawResult) != "" {
			return strings.TrimSpace(rawResult) + " [REACT:✉️]"
		}
		return "Updated Gmail message. [REACT:✉️]"

	case "trash_email", "delete_email", "gmail_trash_email":
		if strings.TrimSpace(rawResult) != "" {
			return strings.TrimSpace(rawResult) + " [REACT:🗑️]"
		}
		return "Moved email to Trash. [REACT:🗑️]"

	case "create_calendar_event", "create_event":
		title, _ := action.Params["title"].(string)
		start, _ := action.Params["start_time"].(string)
		linkNote := ""
		if idx := strings.Index(rawResult, "https://"); idx != -1 {
			linkNote = "\nLink: " + strings.Fields(rawResult[idx:])[0]
		}
		if title != "" && start != "" {
			return fmt.Sprintf("Scheduled — added %q to your calendar for %s.%s [REACT:📅]", title, FormatTimeIST(start), linkNote)
		}
		if title != "" {
			return fmt.Sprintf("Scheduled — added %q to your calendar.%s [REACT:📅]", title, linkNote)
		}
		return fmt.Sprintf("Scheduled — event added to your calendar.%s [REACT:📅]", linkNote)

	case "update_calendar_event":
		if strings.TrimSpace(rawResult) != "" {
			return strings.TrimSpace(rawResult) + " [REACT:📅]"
		}
		return "Updated your calendar event. [REACT:📅]"

	case "delete_calendar_event", "delete_event":
		if strings.TrimSpace(rawResult) != "" {
			return strings.TrimSpace(rawResult) + " [REACT:🗑️]"
		}
		return "Removed event from your calendar. [REACT:🗑️]"

	case "post_linkedin_update", "post_update":
		if idx := strings.Index(rawResult, "https://"); idx != -1 {
			postURL := strings.Fields(rawResult[idx:])[0]
			return fmt.Sprintf("Published — your LinkedIn update is live: %s [REACT:🚀]", postURL)
		}
		return "Published — your LinkedIn update is live. [REACT:🚀]"

	case "workspace_drive":
		if strings.TrimSpace(rawResult) != "" && !strings.HasPrefix(strings.TrimSpace(rawResult), "{") {
			return strings.TrimSpace(rawResult) + " [REACT:📁]"
		}
		switch normAct {
		case "create_folder":
			name, _ := action.Params["name"].(string)
			if name != "" {
				return fmt.Sprintf("Created folder %q in Google Drive. [REACT:📁]", name)
			}
			return "Created folder in Google Drive. [REACT:📁]"
		case "move_file":
			return "Moved file in Google Drive. [REACT:📁]"
		case "share_file":
			email, _ := action.Params["email"].(string)
			if email != "" {
				return fmt.Sprintf("Shared Google Drive file with %s. [REACT:🔗]", email)
			}
			return "Shared Google Drive file. [REACT:🔗]"
		default:
			return "Google Drive updated successfully. [REACT:👍]"
		}

	case "workspace_docs":
		if strings.TrimSpace(rawResult) != "" && !strings.HasPrefix(strings.TrimSpace(rawResult), "{") {
			return strings.TrimSpace(rawResult) + " [REACT:📝]"
		}
		title, _ := action.Params["title"].(string)
		if title != "" {
			return fmt.Sprintf("Google Doc %q created successfully. [REACT:📝]", title)
		}
		return "Google Doc updated successfully. [REACT:📝]"

	case "workspace_sheets":
		if strings.TrimSpace(rawResult) != "" && !strings.HasPrefix(strings.TrimSpace(rawResult), "{") {
			return strings.TrimSpace(rawResult) + " [REACT:📊]"
		}
		title, _ := action.Params["title"].(string)
		if title != "" {
			return fmt.Sprintf("Google Sheet %q created successfully. [REACT:📊]", title)
		}
		return "Google Sheet updated successfully. [REACT:📊]"

	case "workspace_slides":
		if strings.TrimSpace(rawResult) != "" && !strings.HasPrefix(strings.TrimSpace(rawResult), "{") {
			return strings.TrimSpace(rawResult) + " [REACT:🎞️]"
		}
		title, _ := action.Params["title"].(string)
		if title != "" {
			return fmt.Sprintf("Google Slides %q created successfully. [REACT:🎞️]", title)
		}
		return "Google Slides updated successfully. [REACT:🎞️]"

	case "workspace_forms":
		if strings.TrimSpace(rawResult) != "" && !strings.HasPrefix(strings.TrimSpace(rawResult), "{") {
			return strings.TrimSpace(rawResult) + " [REACT:📋]"
		}
		title, _ := action.Params["title"].(string)
		if title != "" {
			return fmt.Sprintf("Google Form %q created successfully. [REACT:📋]", title)
		}
		return "Google Form created successfully. [REACT:📋]"

	case "workspace_tasks":
		if strings.TrimSpace(rawResult) != "" && !strings.HasPrefix(strings.TrimSpace(rawResult), "{") {
			return strings.TrimSpace(rawResult) + " [REACT:✅]"
		}
		title, _ := action.Params["title"].(string)
		if title != "" {
			return fmt.Sprintf("Google Task %q added successfully. [REACT:✅]", title)
		}
		return "Google Tasks updated successfully. [REACT:✅]"

	case "workspace_contacts":
		if strings.TrimSpace(rawResult) != "" && !strings.HasPrefix(strings.TrimSpace(rawResult), "{") {
			return strings.TrimSpace(rawResult) + " [REACT:👤]"
		}
		name, _ := action.Params["name"].(string)
		if name != "" {
			return fmt.Sprintf("Google Contact %q added successfully. [REACT:👤]", name)
		}
		return "Google Contact added successfully. [REACT:👤]"

	case "workspace_apps_script":
		if strings.TrimSpace(rawResult) != "" && !strings.HasPrefix(strings.TrimSpace(rawResult), "{") {
			return strings.TrimSpace(rawResult) + " [REACT:⚙️]"
		}
		return "Google Apps Script updated successfully. [REACT:⚙️]"

	default:
		// Filter out internal Scheduled Task dumps or raw JSON
		if strings.Contains(rawResult, "Scheduled Task created") {
			title, _ := action.Params["title"].(string)
			if title != "" {
				return fmt.Sprintf("Locked in — reminder set for %s. [REACT:👍]", title)
			}
			return "Locked in — reminder set. [REACT:👍]"
		}
		if strings.HasPrefix(rawResult, "{") || strings.Contains(rawResult, "Task ID:") {
			return fmt.Sprintf("Action %s completed successfully. [REACT:👍]", normTool)
		}
		return rawResult
	}
}

var approvalWords = map[string]bool{
	"yes":        true,
	"y":          true,
	"yep":        true,
	"yeah":       true,
	"yass":       true,
	"do it":      true,
	"ok do it":   true,
	"okay do it": true,
	"ok":         true,
	"okay":       true,
	"send":       true,
	"send it":    true,
	"go ahead":   true,
	"confirm":    true,
	"approve":    true,
	"approved":   true,
	"post":       true,
	"post it":    true,
	"publish":    true,
	"publish it": true,
	"ok send":    true,
	"okay send":  true,
	"sure":       true,
	"proceed":    true,
	"bhej do":    true,
	"kar do":     true,
	"daal do":    true,
	"ha":         true,
	"haan":       true,
	"sahi hai":   true,
	"theek hai":  true,
	"all good":   true,
	"looks good": true,
	"lgtm":       true,
	"👍":          true,
	"done":        true,
	"do it now":   true,
	"yes do it":   true,
	"yes do it now": true,
	"yess":        true,
	"yer":         true,
	"go for it":   true,
	"please do":   true,
	"please send": true,
	"pls send":    true,
	"plz send":    true,
	"karo":        true,
	"bhejo":       true,
	"bhej":        true,
}

var editOrNegationCueWords = map[string]bool{
	"but": true, "instead": true, "actually": true,
	"change": true, "edit": true, "modify": true, "tweak": true, "update": true, "replace": true,
	"with": true, "without": true, "except": true, "unless": true,
	"not": true, "no": true, "dont": true, "never": true,
	"later": true, "tomorrow": true, "after": true, "before": true,
	"what": true, "why": true, "how": true, "when": true, "where": true, "which": true, "who": true, "if": true,
	"make": true, "add": true, "remove": true, "delete": true, "rename": true,
	"wrong": true, "different": true, "differently": true,
	"wait": true, "hold": true, "something": true,
}

func hasEditOrNegationCue(rawText string) bool {
	if strings.ContainsAny(rawText, "?:\n") {
		return true
	}
	lower := strings.ToLower(rawText)
	if strings.Contains(lower, "don't") || strings.Contains(lower, "do not") {
		return true
	}
	fields := strings.FieldsFunc(lower, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
	})
	for _, f := range fields {
		if editOrNegationCueWords[f] {
			return true
		}
	}
	return false
}

var fuzzyLeadingFillers = map[string]bool{
	"yes": true, "y": true, "ok": true, "okay": true, "yeah": true, "yep": true, "haan": true, "ha": true, "sure": true,
}

var fuzzyTrailingFillers = map[string]bool{
	"now": true, "pls": true, "please": true, "plz": true, "fast": true, "asap": true,
}

var fuzzyCanonicalTargets = []string{
	"doit", "sendit", "postit", "publishit", "goahead", "confirm", "approve", "proceed", "goforit",
}

func damerauLevenshtein(a, b string) int {
	ra := []rune(a)
	rb := []rune(b)
	la, lb := len(ra), len(rb)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	d := make([][]int, la+1)
	for i := range d {
		d[i] = make([]int, lb+1)
		d[i][0] = i
	}
	for j := 0; j <= lb; j++ {
		d[0][j] = j
	}
	for i := 1; i <= la; i++ {
		for j := 1; j <= lb; j++ {
			cost := 0
			if ra[i-1] != rb[j-1] {
				cost = 1
			}
			del := d[i-1][j] + 1
			ins := d[i][j-1] + 1
			sub := d[i-1][j-1] + cost
			best := del
			if ins < best {
				best = ins
			}
			if sub < best {
				best = sub
			}
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				trans := d[i-2][j-2] + cost
				if trans < best {
					best = trans
				}
			}
			d[i][j] = best
		}
	}
	return d[la][lb]
}

// isFuzzyShortApproval detects genuine short confirmation typos (e.g. "Yes do i lt now", "yes doit now",
// "go ahed", "send i t") using Damerau-Levenshtein <= 1 against canonical len >= 4 targets after stripping
// at most one leading/trailing filler, while rejecting any edit, negation, digit, or punctuation cues.
func isFuzzyShortApproval(rawText string) bool {
	trimmed := strings.TrimSpace(rawText)
	if trimmed == "" || len(trimmed) > 36 {
		return false
	}
	if strings.ContainsAny(trimmed, "?:\n0123456789") || hasEditOrNegationCue(trimmed) {
		return false
	}
	cleanLower := strings.ToLower(strings.TrimSpace(strings.TrimRight(trimmed, "!.,")))
	words := strings.Fields(cleanLower)
	if len(words) == 0 || len(words) > 5 {
		return false
	}
	if len(words) > 1 && fuzzyLeadingFillers[words[0]] {
		words = words[1:]
	}
	if len(words) > 1 && fuzzyTrailingFillers[words[len(words)-1]] {
		words = words[:len(words)-1]
	}
	collapsed := strings.Join(words, "")
	if len(collapsed) < 4 {
		return false
	}
	for _, target := range fuzzyCanonicalTargets {
		if damerauLevenshtein(collapsed, target) <= 1 {
			return true
		}
	}
	return false
}

var cancellationWords = map[string]bool{
	"no":         true,
	"nope":       true,
	"nah":        true,
	"na":         true,
	"cancel":     true,
	"cancelled":  true,
	"stop":       true,
	"abort":      true,
	"drop it":    true,
	"don't":      true,
	"dont":       true,
	"don't send": true,
	"dont send":  true,
	"mat karo":   true,
	"nahi":       true,
	"discard":    true,
}

// isConfirmationCode checks if candidate string is a valid 4-hex confirmation code (e.g. "CF-3062" or "3062")
func isConfirmationCode(candidate string) bool {
	candidate = strings.ToUpper(strings.TrimSpace(candidate))
	if strings.HasPrefix(candidate, "CF-") {
		candidate = candidate[3:]
	}
	if len(candidate) != 4 {
		return false
	}
	for i := 0; i < 4; i++ {
		c := candidate[i]
		if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func normalizeConfirmationCode(candidate string) string {
	candidate = strings.ToUpper(strings.TrimSpace(candidate))
	if !strings.HasPrefix(candidate, "CF-") {
		candidate = "CF-" + candidate
	}
	return candidate
}

var (
	cfCodeRegex       = regexp.MustCompile(`(?i)\b(CF-[A-Z0-9]{4})\b`)
	directConfirmLine = regexp.MustCompile(`(?i)^\s*(?:yes|no|y|ok|okay|do it|ok do it|okay do it|cancel|stop|go ahead|sure|haan|ha|yep|yeah)\s*(CF-[A-Z0-9]{4})?\s*[!.,?]*$`)
	indexedListRegex  = regexp.MustCompile(`(?i)^\s*(yes|y|ok|okay|do|run|only|just|no|cancel|skip|drop)?\s*([0-9]+(?:\s*(?:,|and|&|\s)\s*[0-9]+)*)\s*[!.,?]*$`)
)

var batchApprovalPhrases = map[string]bool{
	"all": true, "yes all": true, "all of them": true, "yes all of them": true,
	"both": true, "for both": true, "yes both": true, "do both": true,
	"do all": true, "do them": true, "run all": true, "confirm all": true,
	"for all": true, "yes for all": true, "for all tasks yes do them": true,
	"yes do them": true, "yes do all": true, "do all tasks": true,
}

var batchCancelPhrases = map[string]bool{
	"cancel all": true, "skip all": true, "drop all": true, "no to all": true,
	"cancel everything": true, "discard all": true, "none": true,
}

// IsBatchOrIndexedConfirm returns true when text is a natural batch approval/cancel
// ("for both", "do all", "yes all", "for all tasks yes do them", "cancel all")
// or numbered selection ("yes 1", "1, 2", "cancel 2").
func IsBatchOrIndexedConfirm(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || strings.ContainsAny(trimmed, "?:\n") {
		return false
	}
	cleanLower := strings.ToLower(strings.TrimSpace(strings.TrimRight(trimmed, "!.,?")))
	if cleanLower == "" || len(cleanLower) > 50 || len(strings.Fields(cleanLower)) > 8 {
		return false
	}
	if batchApprovalPhrases[cleanLower] || batchCancelPhrases[cleanLower] {
		return true
	}
	if indexedListRegex.MatchString(cleanLower) {
		return true
	}
	if hasEditOrNegationCue(trimmed) {
		return false
	}
	if containsWord(cleanLower, "all") && (containsWord(cleanLower, "yes") || containsWord(cleanLower, "do") || containsWord(cleanLower, "run") || containsWord(cleanLower, "both")) {
		return true
	}
	if containsWord(cleanLower, "both") && (containsWord(cleanLower, "yes") || containsWord(cleanLower, "do") || containsWord(cleanLower, "for")) {
		return true
	}
	return false
}

// IsNaturalConfirmIntent returns true if text is a confirmation/cancellation candidate
// (explicit CF-XXXX, direct confirmation syntax, batch/indexed confirm, or when hasActivePending
// is true, natural approval/cancellation words or short fuzzy approval typos).
func IsNaturalConfirmIntent(text string, hasActivePending bool) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	if IsConfirmationSyntax(trimmed) || IsBatchOrIndexedConfirm(trimmed) {
		return true
	}
	if !hasActivePending {
		return false
	}
	cleanLower := strings.ToLower(strings.TrimSpace(strings.TrimRight(trimmed, "!.,?")))
	if approvalWords[cleanLower] || cancellationWords[cleanLower] {
		return true
	}
	return isFuzzyShortApproval(trimmed)
}

// ExtractConfirmationCode extracts a normalized CF-XXXX code from arbitrary text, or "" if absent.
func ExtractConfirmationCode(text string) string {
	if matches := cfCodeRegex.FindStringSubmatch(strings.ToUpper(text)); len(matches) == 2 {
		return strings.ToUpper(matches[1])
	}
	return ""
}

// IsConfirmationSyntax returns true when text matches a direct confirmation/cancellation syntax
// or contains a valid CF-XXXX code, so inbound handlers can bypass debouncing and AntiLoop.
func IsConfirmationSyntax(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	if cfCodeRegex.MatchString(trimmed) {
		return true
	}
	if directConfirmLine.MatchString(trimmed) {
		return true
	}
	cleanLower := strings.ToLower(strings.TrimRight(trimmed, "!.,?"))
	return batchApprovalPhrases[cleanLower] || batchCancelPhrases[cleanLower]
}

// ResolveConfirmation resolves natural language or swiped confirmations with zero prompt-injection regression.
func (m *ConfirmationManager) ResolveConfirmation(userID, text, quotedMsgID string) (isConfirmation bool, isYes bool, code string, errNotice string) {
	return m.ResolveConfirmationWithQuote(userID, text, quotedMsgID, "")
}

// ResolveConfirmationBatch resolves plain yes/no, batch ("for both", "yes all", "for all tasks yes do them"),
// numbered ("yes 1", "cancel 2"), swipe-to-reply, or optional CF-XXXX confirmations against active pendings.
func (m *ConfirmationManager) ResolveConfirmationBatch(userID, text, quotedMsgID, quotedText string) (isConfirmation bool, isYes bool, actions []*PendingAction, errNotice string) {
	trimmed := strings.TrimSpace(text)
	upper := strings.ToUpper(trimmed)
	cleanLower := strings.TrimSpace(strings.TrimRight(strings.ToLower(trimmed), "!.,?"))

	// 1. Explicit code detection if supplied ('NO CF-XXXX', 'YES CF-XXXX', 'NO 3062', 'YES 3062', bare 'CF-XXXX')
	if strings.HasPrefix(upper, "NO ") || strings.HasPrefix(upper, "CANCEL ") {
		parts := strings.Fields(upper)
		if len(parts) == 2 && isConfirmationCode(parts[1]) {
			norm := normalizeConfirmationCode(parts[1])
			m.mu.RLock()
			act, ok := m.pending[norm]
			m.mu.RUnlock()
			if ok && act.UserID == userID {
				return true, false, []*PendingAction{act}, ""
			}
			return true, false, []*PendingAction{{ShortCode: norm, UserID: userID}}, ""
		}
	}
	if strings.HasPrefix(upper, "YES ") || strings.HasPrefix(upper, "CONFIRM ") {
		parts := strings.Fields(upper)
		if len(parts) == 2 && isConfirmationCode(parts[1]) {
			norm := normalizeConfirmationCode(parts[1])
			m.mu.RLock()
			act, ok := m.pending[norm]
			m.mu.RUnlock()
			if ok && act.UserID == userID && !act.Consumed && time.Now().Before(act.ExpiresAt) {
				return true, true, []*PendingAction{act}, ""
			}
			if ok && time.Now().After(act.ExpiresAt) {
				return true, false, nil, "That request timed out after 10 minutes — let me know if you still want me to run it."
			}
			return true, true, []*PendingAction{{ShortCode: norm, UserID: userID}}, ""
		}
	}
	if matches := cfCodeRegex.FindStringSubmatch(upper); len(matches) == 2 {
		matchedCode := strings.ToUpper(matches[1])
		withoutCode := strings.TrimSpace(strings.ReplaceAll(cleanLower, strings.ToLower(matchedCode), ""))
		withoutCode = strings.Trim(withoutCode, " .,!?")
		wantYes := true
		if cancellationWords[withoutCode] || strings.HasPrefix(withoutCode, "no") || strings.HasPrefix(withoutCode, "cancel") || strings.HasPrefix(withoutCode, "stop") {
			wantYes = false
		}
		m.mu.RLock()
		act, ok := m.pending[matchedCode]
		m.mu.RUnlock()
		if ok && act.UserID == userID && !act.Consumed && time.Now().Before(act.ExpiresAt) {
			return true, wantYes, []*PendingAction{act}, ""
		}
		if ok && time.Now().After(act.ExpiresAt) {
			return true, false, nil, "That request timed out after 10 minutes — let me know if you still want me to run it."
		}
		return true, wantYes, []*PendingAction{{ShortCode: matchedCode, UserID: userID}}, ""
	}

	active := m.ListPendingActions(userID)

	if len(active) == 0 {
		if cancellationWords[cleanLower] && userID == "" {
			return true, false, nil, ""
		}
		return false, false, nil, ""
	}

	// 2. Numbered selection: "yes 1", "1, 2", "do 2", "cancel 1"
	if mIdx := indexedListRegex.FindStringSubmatch(cleanLower); len(mIdx) == 3 {
		verbWord := strings.TrimSpace(mIdx[1])
		numsRaw := mIdx[2]
		wantYes := !(verbWord == "no" || verbWord == "cancel" || verbWord == "skip" || verbWord == "drop")
		reNum := regexp.MustCompile(`[0-9]+`)
		numStrs := reNum.FindAllString(numsRaw, -1)
		seen := make(map[int]bool)
		var picked []*PendingAction
		for _, ns := range numStrs {
			idx := 0
			fmt.Sscanf(ns, "%d", &idx)
			if idx >= 1 && idx <= len(active) && !seen[idx] {
				seen[idx] = true
				picked = append(picked, active[idx-1])
			}
		}
		if len(picked) > 0 {
			return true, wantYes, picked, ""
		}
	}

	if !cfCodeRegex.MatchString(trimmed) {
		if len(cleanLower) > 50 || len(strings.Fields(cleanLower)) > 8 || strings.ContainsAny(trimmed, "?:\n") {
			return false, false, nil, ""
		}
	}

	isCanc := cancellationWords[cleanLower] || batchCancelPhrases[cleanLower]
	isAppr := false
	if !isCanc && !hasEditOrNegationCue(trimmed) {
		isAppr = approvalWords[cleanLower] || batchApprovalPhrases[cleanLower] ||
			(containsWord(cleanLower, "all") && (containsWord(cleanLower, "yes") || containsWord(cleanLower, "do") || containsWord(cleanLower, "run") || containsWord(cleanLower, "both"))) ||
			(containsWord(cleanLower, "both") && (containsWord(cleanLower, "yes") || containsWord(cleanLower, "do") || containsWord(cleanLower, "for")))
		if !isAppr && (len(active) == 1 || quotedMsgID != "") {
			isAppr = isFuzzyShortApproval(trimmed)
		}
	}

	if !isAppr && !isCanc {
		return false, false, nil, ""
	}

	// 3. Swipe-to-reply against a specific message (by OutboundMsgID, quoted CF code, or card title/summary match)
	if quotedMsgID != "" {
		var qMatched []*PendingAction
		for _, act := range active {
			if act.OutboundMsgID == quotedMsgID {
				qMatched = append(qMatched, act)
			}
		}
		if len(qMatched) > 0 {
			return true, isAppr, qMatched, ""
		}
	}
	if qCode := ExtractConfirmationCode(quotedText); qCode != "" {
		for _, act := range active {
			if act.ShortCode == qCode {
				return true, isAppr, []*PendingAction{act}, ""
			}
		}
	}
	if qtLower := strings.ToLower(strings.TrimSpace(quotedText)); qtLower != "" {
		var qMatches []*PendingAction
		for _, act := range active {
			title, _ := act.Params["title"].(string)
			name, _ := act.Params["name"].(string)
			if (title != "" && strings.Contains(qtLower, strings.ToLower(title))) ||
				(name != "" && strings.Contains(qtLower, strings.ToLower(name))) {
				qMatches = append(qMatches, act)
			}
		}
		if len(qMatches) == 1 {
			return true, isAppr, qMatches, ""
		}
	}

	// 4. Plain yes/no or batch phrase approves/cancels ALL pending actions cleanly without forcing codes!
	return true, isAppr, active, ""
}

// ResolveConfirmationWithQuote resolves confirmations using explicit CF codes, quoted WhatsApp message IDs,
// or CF-XXXX codes extracted from quoted WhatsApp card text when swiping to reply.
func (m *ConfirmationManager) ResolveConfirmationWithQuote(userID, text, quotedMsgID, quotedText string) (isConfirmation bool, isYes bool, code string, errNotice string) {
	isConf, wantYes, acts, errNotice := m.ResolveConfirmationBatch(userID, text, quotedMsgID, quotedText)
	if errNotice != "" || !isConf {
		return isConf, wantYes, "", errNotice
	}
	if len(acts) == 0 {
		return true, wantYes, "", ""
	}
	return true, wantYes, acts[0].ShortCode, ""
}

// CancelConfirmation cancels a single confirmation by short code.
func (m *ConfirmationManager) CancelConfirmation(userID, code string) bool {
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" {
		return false
	}

	m.mu.Lock()
	act, exists := m.pending[code]
	if exists {
		if act.UserID != userID {
			m.mu.Unlock()
			return false
		}
		act.Consumed = true
		delete(m.pending, code)
	}
	st := m.store
	m.mu.Unlock()

	if st != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, dbErr := st.ConsumeApproval(ctx, userID, code)
		cancel()
		if !exists {
			return dbErr == nil
		}
	}
	return exists
}

// ParseUserConfirmation checks if the inbound text is a confirmation ('YES CF-XXXX') or cancellation ('NO').
func (m *ConfirmationManager) ParseUserConfirmation(text string) (isConfirmation bool, isYes bool, code string) {
	isConfirm, isYes, code, _ := m.ResolveConfirmation("", text, "")
	return isConfirm, isYes, code
}

// ConsumeConfirmation validates and atomically consumes a pending confirmation.
func (m *ConfirmationManager) ConsumeConfirmation(userID, code string) (*PendingAction, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	code = strings.ToUpper(code)
	action, exists := m.pending[code]
	if !exists {
		// If not in memory (e.g. process restarted after card was generated), check DB
		if m.store != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			dbAction, err := m.store.ConsumeApproval(ctx, userID, code)
			if err == nil && dbAction != nil {
				return dbAction, nil
			}
		}
		return nil, ErrConfirmationNotFound
	}

	if action.UserID != userID {
		return nil, ErrUserMismatch
	}

	if time.Now().After(action.ExpiresAt) {
		delete(m.pending, code)
		return nil, ErrConfirmationExpired
	}

	action.Consumed = true
	delete(m.pending, code)

	if m.store != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, _ = m.store.ConsumeApproval(ctx, userID, code)
		}()
	}

	return action, nil
}

// CancelUserPending cancels any active pending confirmations for the user.
func (m *ConfirmationManager) CancelUserPending(userID string) int {
	m.mu.Lock()
	defer m.mu.Unlock()

	cancelled := 0
	for k, action := range m.pending {
		if action.UserID == userID {
			delete(m.pending, k)
			cancelled++
		}
	}
	if m.store != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = m.store.CancelUserApprovals(ctx, userID)
		}()
	}
	return cancelled
}
