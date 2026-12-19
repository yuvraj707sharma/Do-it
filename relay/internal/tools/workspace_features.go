package tools

import (
	"context"
	"fmt"
	"strings"

	"duit.company/relay/internal/store"
)

// KnownCapabilityGaps documents product capabilities that are intentionally unavailable today.
// Keys are stable and used for dedupe + ship notifications.
var KnownCapabilityGaps = map[string]string{
	"whatsapp_group_send":          "Send or post messages into WhatsApp groups on the user's behalf",
	"whatsapp_personal_send":       "Send messages from the user's personal WhatsApp number to other people",
	"whatsapp_multi_user_link":     "Link every user's personal WhatsApp for companion scanning (owner-only today)",
	"ai_image_generation":          "Generate AI images (only real image search is available)",
	"voice_reply":                  "Speak or send voice-note replies (transcription inbound only)",
	"desktop_computer_use":         "Control a computer/desktop UI",
	"youtube_classroom_keep":       "Google YouTube Data, Classroom, or Keep integrations",
	"ticket_booking":               "Book train, flight, bus, or event tickets directly on booking portals",
	"tax_filing_submission":        "Draft and submit ITR or GST filings directly on government tax portals",
	"government_portal_automation": "Automate government portal tasks (IRCTC, DigiLocker, MCA, Passport, Parivahan, etc.)",
}

// NormalizeCapabilityKey maps free-text capability labels into stable keys when possible.
func NormalizeCapabilityKey(raw string) string {
	k := strings.ToLower(strings.TrimSpace(raw))
	k = strings.ReplaceAll(k, " ", "_")
	k = strings.ReplaceAll(k, "-", "_")
	if k == "" {
		return "general_capability"
	}
	aliases := map[string]string{
		"whatsapp_group":          "whatsapp_group_send",
		"send_to_group":           "whatsapp_group_send",
		"post_to_whatsapp_group":  "whatsapp_group_send",
		"whatsapp_groups":         "whatsapp_group_send",
		"message_group":           "whatsapp_group_send",
		"personal_whatsapp_send":  "whatsapp_personal_send",
		"send_as_me":              "whatsapp_personal_send",
		"generate_image":          "ai_image_generation",
		"ai_image":                "ai_image_generation",
		"image_generation":        "ai_image_generation",
		"voice_response":          "voice_reply",
		"tts":                     "voice_reply",
		"computer_use":            "desktop_computer_use",
		"cua":                     "desktop_computer_use",
		"book_ticket":             "ticket_booking",
		"book_tickets":            "ticket_booking",
		"train_booking":           "ticket_booking",
		"flight_booking":          "ticket_booking",
		"irctc":                   "ticket_booking",
		"tax_filing":              "tax_filing_submission",
		"file_itr":                "tax_filing_submission",
		"itr_submission":          "tax_filing_submission",
		"gst_filing":              "tax_filing_submission",
		"gov_portal":              "government_portal_automation",
		"govt_portal":             "government_portal_automation",
		"government_portal":       "government_portal_automation",
		"government_portals":      "government_portal_automation",
	}
	if mapped, ok := aliases[k]; ok {
		return mapped
	}
	if _, ok := KnownCapabilityGaps[k]; ok {
		return k
	}
	return k
}

// FeatureRequestService records unavailable capabilities as product feature requests.
type FeatureRequestService struct {
	store *store.Store
}

func NewFeatureRequestService(s *store.Store) *FeatureRequestService {
	return &FeatureRequestService{store: s}
}

func (s *FeatureRequestService) Execute(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	if s.store == nil {
		return "", fmt.Errorf("store not initialized")
	}

	action, _ := params["action"].(string)
	action = strings.ToLower(strings.TrimSpace(action))
	if action == "" {
		action = "create"
	}

	switch action {
	case "create", "request", "save":
		title, _ := params["title"].(string)
		detail, _ := params["detail"].(string)
		if detail == "" {
			if d, ok := params["description"].(string); ok {
				detail = d
			}
		}
		capability, _ := params["capability_key"].(string)
		if capability == "" {
			if c, ok := params["capability"].(string); ok {
				capability = c
			}
		}
		title = strings.TrimSpace(title)
		detail = strings.TrimSpace(detail)
		capability = NormalizeCapabilityKey(capability)
		if title == "" {
			if label, ok := KnownCapabilityGaps[capability]; ok {
				title = label
			} else {
				title = "Requested capability"
			}
		}
		if detail == "" {
			detail = title
		}

		fr, created, err := s.store.CreateFeatureRequest(ctx, userID, title, detail, capability)
		if err != nil {
			return "", err
		}
		human := title
		if label, ok := KnownCapabilityGaps[fr.CapabilityKey]; ok {
			human = label
		}
		if !created {
			return fmt.Sprintf("Already tracked as a feature request (%s). Status: %s. I will message you here when this ships.", fr.ID, fr.Status), nil
		}
		return fmt.Sprintf("Logged feature request %s for: %s. I cannot do this yet — when it ships, I will message you on WhatsApp.", fr.ID, human), nil

	case "list":
		items, err := s.store.ListFeatureRequests(ctx, userID, 10)
		if err != nil {
			return "", err
		}
		if len(items) == 0 {
			return "No open feature requests for this user.", nil
		}
		var sb strings.Builder
		sb.WriteString("Your feature requests:\n")
		for i, fr := range items {
			sb.WriteString(fmt.Sprintf("%d. [%s] %s — %s (%s)\n", i+1, fr.Status, fr.Title, fr.CapabilityKey, fr.ID))
		}
		return strings.TrimSpace(sb.String()), nil

	default:
		return "", fmt.Errorf("unsupported feature_request action: %s", action)
	}
}
