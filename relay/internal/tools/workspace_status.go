package tools

import (
	"context"
	"strings"
	"time"

	"duit.company/relay/internal/sentinel"
)

// WorkspaceStatusService inspects Vault OAuth records and active built-in capabilities.
type WorkspaceStatusService struct {
	vault            *sentinel.Vault
	enabledProviders map[string]bool
	travelProviders  []string
	researchSerpAPI  bool
}

// NewWorkspaceStatusService creates a new workspace status inspector.
func NewWorkspaceStatusService(vault *sentinel.Vault) *WorkspaceStatusService {
	return &WorkspaceStatusService{vault: vault}
}

// SetEnabledProviders configures which optional connectors have OAuth credentials on this server.
func (s *WorkspaceStatusService) SetEnabledProviders(providers map[string]bool) {
	s.enabledProviders = make(map[string]bool, len(providers))
	for k, v := range providers {
		s.enabledProviders[k] = v
	}
}

// SetTravelProviders configures which live travel inventory APIs are enabled.
func (s *WorkspaceStatusService) SetTravelProviders(providers []string) {
	s.travelProviders = append([]string(nil), providers...)
}

// SetResearchEnabled configures whether SerpAPI live search is enabled for internships/recruiting research.
func (s *WorkspaceStatusService) SetResearchEnabled(enabled bool) {
	s.researchSerpAPI = enabled
}

// Execute performs the connection check and returns clean formatted status.
// Zero secrets or raw tokens are ever exposed to the user or model.
func (s *WorkspaceStatusService) Execute(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	var sb strings.Builder
	sb.WriteString("DUIT Workspace Connections & Capabilities Status:\n\n")

	// 1. Google Workspace
	if s.vault != nil {
		googleCreds, err := s.vault.RetrieveOAuthToken(ctx, userID, "google")
		if err == nil && googleCreds != nil && googleCreds.AccessToken != "" {
			scopes := strings.ToLower(googleCreds.Scope)
			hasFullWrite := hasGoogleWriteScope(scopes, "spreadsheets") || (hasGoogleWriteScope(scopes, "drive") && hasGoogleWriteScope(scopes, "documents"))
			if hasFullWrite {
				sb.WriteString("• Google Workspace: Connected (Full Access - Gmail, Calendar, Drive, Docs, Sheets, Slides, Forms, Tasks)\n")
			} else {
				sb.WriteString("• Google Workspace: Connected (Core Access - Gmail, Calendar, Drive, Tasks; send 'connect google full' for Sheets/Docs write access)\n")
			}
			if !googleCreds.ExpiresAt.IsZero() && time.Now().After(googleCreds.ExpiresAt) && googleCreds.RefreshToken == "" {
				sb.WriteString("  (Notice: Access token expired and no refresh token available. Reconnect via 'connect google')\n")
			}
		} else {
			sb.WriteString("• Google Workspace: Not connected (Connect via 'connect google' or 'connect google full')\n")
		}

		// 2. LinkedIn
		liCreds, err := s.vault.RetrieveOAuthToken(ctx, userID, "linkedin")
		if err == nil && liCreds != nil && liCreds.AccessToken != "" {
			sb.WriteString("• LinkedIn: Connected (Post publishing active)\n")
		} else {
			sb.WriteString("• LinkedIn: Not connected (Connect via 'connect linkedin')\n")
		}
		for _, provider := range []struct{ id, label string }{{"github", "GitHub"}, {"claude", "Claude"}, {"codex", "Codex"}, {"antigravity", "Antigravity"}, {"notion", "Notion"}, {"slack", "Slack"}, {"linear", "Linear"}, {"jira", "Jira"}, {"zoho", "Zoho Workspace"}} {
			creds, err := s.vault.RetrieveOAuthToken(ctx, userID, provider.id)
			if err == nil && creds != nil && creds.AccessToken != "" {
				sb.WriteString("• " + provider.label + ": Connected\n")
			} else if s.enabledProviders[provider.id] || provider.id == "github" || provider.id == "claude" || provider.id == "codex" || provider.id == "antigravity" {
				sb.WriteString("• " + provider.label + ": Not connected (use 'connect " + provider.id + "')\n")
			}
		}
		if phCreds, err := s.vault.RetrieveOAuthToken(ctx, userID, "producthunt"); err == nil && phCreds != nil && phCreds.AccessToken != "" {
			sb.WriteString("• Product Hunt: Connected (Research, leaderboards, and launch drafts active)\n")
		} else if s.enabledProviders["producthunt"] {
			sb.WriteString("• Product Hunt: Public research & leaderboards active (use 'connect producthunt' for launch management)\n")
		}
	} else {
		sb.WriteString("• Google Workspace: Vault uninitialized\n")
		sb.WriteString("• LinkedIn: Vault uninitialized\n")
	}

	// 3. Always-available core capabilities & upcoming roadmap
	sb.WriteString("• Reminders & Commitments: Active (Local persistent scheduler & nag loops)\n")
	sb.WriteString("• Recurring Agent Jobs & Study Plans: Active (Scheduled daily/weekly workflows & Google Doc syllabus plans)\n")
	sb.WriteString("• Episodic Memory: Active (Persistent fact extraction & older chat search)\n")
	sb.WriteString("• Multimodal Docs, Vision & Voice: Active (Voice-note ASR, photo/receipt analysis & PDF/DOCX/XLSX/PPTX reading)\n")
	if len(s.travelProviders) > 0 {
		sb.WriteString("• Travel & Booking Assistant: Active (" + strings.Join(s.travelProviders, ", ") + " live flights, hotels, holds & itineraries)\n")
	} else {
		sb.WriteString("• Travel & Booking Assistant: Search links & saved itineraries active (add AMADEUS/DUFFEL/SERPAPI key for live rates & holds)\n")
	}
	if s.researchSerpAPI {
		sb.WriteString("• Internship, Recruiting & Deep Research: Active (SerpAPI Google Jobs + Company Careers/Team Crawl + Product Hunt)\n")
	} else {
		sb.WriteString("• Internship, Recruiting & Deep Research: Active (Product Hunt + Priority Careers/Team Crawl; add SERPAPI_API_KEY for live Google Jobs)\n")
	}
	sb.WriteString("• Live Web, Product Hunt & Image Search: Active (web search, SSRF-protected fetch, Product Hunt research & chat photo delivery)\n")
	sb.WriteString("• Coming Soon (Roadmap): WhatsApp group/contact messaging, personal WhatsApp companion sync, voice-note replies, AI image generation, direct ticket/ITR/govt portal & desktop automation, plus YouTube, Classroom & Keep (ask anytime to log a feature request and get notified when it ships)")

	return WrapUntrustedWorkspace(sb.String()), nil
}

func hasGoogleWriteScope(scopes, resource string) bool {
	target := "auth/" + resource
	for _, s := range strings.Fields(scopes) {
		if strings.HasSuffix(s, target) {
			return true
		}
	}
	return false
}
