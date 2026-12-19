package companion

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"duit.company/relay/internal/store"
)

const (
	DefaultRingBufferCapacity = 15
	DefaultAlertTTL           = 30 * time.Minute
	DefaultDebounceWindow     = 12 * time.Second
	DefaultMaxChatDebounce    = 50
	DefaultBurstCooldown      = 10 * time.Minute
)

// TriggerType indicates how the alert was identified.
type TriggerType string

const (
	TriggerVIPMatch       TriggerType = "VIP_MATCH"
	TriggerEmergencyWord  TriggerType = "EMERGENCY_KEYWORD"
	TriggerBurst1on1      TriggerType = "RAPID_BURST_1ON1"
	TriggerCommitmentPing TriggerType = "COMMITMENT"
)

// CompanionAlert represents an extracted executive notification from personal WhatsApp.
// NOTE: Raw third-party messages are kept ONLY in RAM in the RingBuffer (30-min TTL)
// and injected into Message 1 (<user_context>) for follow-up turns. They are NEVER persisted to TiDB.
type CompanionAlert struct {
	ID              string      `json:"id"`
	Timestamp       time.Time   `json:"timestamp"`
	SenderPhone     string      `json:"sender_phone"`
	SenderName      string      `json:"sender_name"`
	ChatJID         string      `json:"chat_jid"`
	IsGroup         bool        `json:"is_group"`
	Trigger         TriggerType `json:"trigger"`
	Summary         string      `json:"summary"`
	FullContent     string      `json:"full_content"` // RAM-only
	SuggestedAction string      `json:"suggested_action"`
}

// RingBuffer stores the last N alerts in RAM with a sliding TTL.
// It is thread-safe and never written to disk or database.
type RingBuffer struct {
	mu       sync.RWMutex
	alerts   []CompanionAlert
	capacity int
	ttl      time.Duration
}

// NewRingBuffer creates a bounded RAM-only ring buffer.
func NewRingBuffer(capacity int, ttl time.Duration) *RingBuffer {
	if capacity <= 0 {
		capacity = DefaultRingBufferCapacity
	}
	if ttl <= 0 {
		ttl = DefaultAlertTTL
	}
	return &RingBuffer{
		alerts:   make([]CompanionAlert, 0, capacity),
		capacity: capacity,
		ttl:      ttl,
	}
}

// Push adds an alert to the ring buffer, evicting expired or excess entries.
func (rb *RingBuffer) Push(alert CompanionAlert) {
	rb.mu.Lock()
	defer rb.mu.Unlock()

	now := time.Now()
	// Filter out expired items
	valid := make([]CompanionAlert, 0, len(rb.alerts)+1)
	for _, a := range rb.alerts {
		if now.Sub(a.Timestamp) <= rb.ttl {
			valid = append(valid, a)
		}
	}

	valid = append(valid, alert)
	if len(valid) > rb.capacity {
		valid = valid[len(valid)-rb.capacity:]
	}
	rb.alerts = valid
}

// GetActiveAlerts returns all unexpired alerts from the buffer.
func (rb *RingBuffer) GetActiveAlerts() []CompanionAlert {
	rb.mu.RLock()
	defer rb.mu.RUnlock()

	now := time.Now()
	res := make([]CompanionAlert, 0, len(rb.alerts))
	for _, a := range rb.alerts {
		if now.Sub(a.Timestamp) <= rb.ttl {
			res = append(res, a)
		}
	}
	return res
}

// FormatForPrompt formats active alerts for dynamic injection into Message 1 (<user_context>).
// This guarantees that Message 0 (system prompt) remains byte-identical for prompt caching,
// while enabling natural follow-up conversation ("Yes, set that 10:30 AM reminder").
func (rb *RingBuffer) FormatForPrompt() string {
	active := rb.GetActiveAlerts()
	if len(active) == 0 {
		return ""
	}

	var sb strings.Builder
	for i, a := range active {
		timeAgo := time.Since(a.Timestamp).Round(time.Minute)
		if timeAgo < time.Minute {
			timeAgo = time.Minute
		}
		senderLabel := a.SenderName
		if senderLabel == "" {
			senderLabel = a.SenderPhone
		}
		sb.WriteString(fmt.Sprintf("[%d] %s ago from %s (%s): %s",
			i+1, timeAgo.String(), senderLabel, a.Trigger, a.Summary))
		if a.SuggestedAction != "" {
			sb.WriteString(fmt.Sprintf(" | Suggested: %s", a.SuggestedAction))
		}
		sb.WriteString("\n")
	}
	return strings.TrimSpace(sb.String())
}

// Clear flushes the buffer (used on logout/unlink).
func (rb *RingBuffer) Clear() {
	rb.mu.Lock()
	defer rb.mu.Unlock()
	rb.alerts = make([]CompanionAlert, 0, rb.capacity)
}

// Len returns the current number of valid alerts.
func (rb *RingBuffer) Len() int {
	rb.mu.RLock()
	defer rb.mu.RUnlock()
	return len(rb.alerts)
}

// AlertSender sends notifications to the user via the DUIT Bot.
type AlertSender interface {
	SendMessage(ctx context.Context, to, text, replyToMessageID string) (string, error)
}

// MetaClassifier evaluates ambiguous group messages with minimal reasoning effort.
type MetaClassifier interface {
	ClassifyEmergency(ctx context.Context, text string) (bool, string, error)
}

// VIPContact represents an approved personal VIP contact.
type VIPContact struct {
	ID         string    `json:"id"`
	OwnerPhone string    `json:"owner_phone"`
	Label      string    `json:"label"`
	Phone      string    `json:"phone"`
	CreatedAt  time.Time `json:"created_at"`
}

// VIPStore interface for dynamic VIP persistence.
type VIPStore interface {
	AddCompanionVIP(ctx context.Context, ownerPhone, label, vipPhone string) error
	GetCompanionVIPs(ctx context.Context, ownerPhone string) ([]*store.CompanionVIP, error)
	RemoveCompanionVIP(ctx context.Context, ownerPhone, identifier string) error
}
