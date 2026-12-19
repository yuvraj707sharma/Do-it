package companion

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
)

// Alerter formats executive alerts, delivers them via the DUIT bot, and manages the RAM-only ring buffer.
type Alerter struct {
	sender     AlertSender
	ringBuffer *RingBuffer
	ownerPhone string
}

// NewAlerter creates a new executive companion alerter.
func NewAlerter(sender AlertSender, ringBuffer *RingBuffer, ownerPhone string) *Alerter {
	return &Alerter{
		sender:     sender,
		ringBuffer: ringBuffer,
		ownerPhone: ownerPhone,
	}
}

// TriggerAlert records the alert in RAM and pushes an immediate WhatsApp notification to the owner.
func (a *Alerter) TriggerAlert(ctx context.Context, alert CompanionAlert) {
	if a.ringBuffer != nil {
		a.ringBuffer.Push(alert)
	}

	if a.sender == nil || a.ownerPhone == "" {
		log.Printf("[DUIT Companion Alerter] Alert received but sender or owner not configured: %+v", alert)
		return
	}

	msg := a.FormatWhatsAppMessage(alert)

	sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	msgID, err := a.sender.SendMessage(sendCtx, a.ownerPhone, msg, "")
	if err != nil {
		log.Printf("[DUIT Companion Alerter] Failed delivering companion alert to %s: %v", a.ownerPhone, err)
		return
	}

	log.Printf("[DUIT Companion Alerter] Successfully delivered companion alert (%s) to %s (msgID: %s)",
		alert.Trigger, a.ownerPhone, msgID)
}

// FormatWhatsAppMessage crafts a sharp, warm executive alert bubble.
func (a *Alerter) FormatWhatsAppMessage(alert CompanionAlert) string {
	senderLabel := alert.SenderName
	if senderLabel == "" {
		senderLabel = alert.SenderPhone
	}

	var headerEmoji string
	var badge string

	switch alert.Trigger {
	case TriggerVIPMatch:
		headerEmoji = "⭐"
		badge = "VIP PRIORITY"
	case TriggerEmergencyWord:
		headerEmoji = "🚨"
		badge = "URGENT CRISIS"
	case TriggerBurst1on1:
		headerEmoji = "⚡"
		badge = "RAPID PING"
	default:
		headerEmoji = "📩"
		badge = "PERSONAL UPDATE"
	}

	locIST := time.FixedZone("IST", 5*3600+1800)
	timeStr := alert.Timestamp.In(locIST).Format("03:04 PM")

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("%s *[%s]* %s\n", headerEmoji, badge, timeStr))
	sb.WriteString(fmt.Sprintf("*From:* %s\n\n", senderLabel))
	sb.WriteString(fmt.Sprintf("“%s”\n\n", alert.Summary))

	if alert.SuggestedAction != "" {
		sb.WriteString(fmt.Sprintf("💡 *Suggested:* %s\n", alert.SuggestedAction))
	}
	sb.WriteString("_Reply to draft a response or take action._")

	return strings.TrimSpace(sb.String())
}

// FormatRedactedAuditStub returns a privacy-preserving audit stub for TiDB turns.
// This guarantees that third-party private messages are NEVER stored in the database.
func FormatRedactedAuditStub(senderLabel, trigger string) string {
	cleanSender := strings.TrimSpace(senderLabel)
	if cleanSender == "" {
		cleanSender = "Contact"
	}
	return fmt.Sprintf("[Companion Alert delivered: %s from %q — content stored in RAM only]", trigger, cleanSender)
}
