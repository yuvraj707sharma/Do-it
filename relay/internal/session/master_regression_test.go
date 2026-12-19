package session

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"duit.company/relay/internal/companion"
	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
)

// TestMasterRegression_AllFeaturesAndTools serves as the automated safety lock for DUIT.
// It exercises all core feature contracts: Document analysis, Sentinel gating, Tools dispatch,
// OAuth connect links, and Companion RAM alert isolation.
func TestMasterRegression_AllFeaturesAndTools(t *testing.T) {
	ctx := context.Background()
	adminPhone := "15550000000"
	betaUserPhone := "15550000002"

	// 1. Setup in-memory stores and Sentinel Vault
	inMemStore := store.NewInMemoryStore()
	inMemStore.SetPrimaryPhone(adminPhone)
	_ = inMemStore.BootstrapAdminUser(ctx, adminPhone)
	_ = inMemStore.BootstrapAdminUser(ctx, betaUserPhone)

	key := make([]byte, 32)
	vault, err := sentinel.NewVault(key)
	if err != nil {
		t.Fatalf("failed to create sentinel vault: %v", err)
	}
	vault.SetStore(inMemStore)

	bot := NewDefaultBotSession(nil, nil, inMemStore)
	bot.SetAdminPhone(adminPhone)
	bot.SetVault(vault)
	bot.SetBaseURL("https://example.test")

	// ==========================================
	// FEATURE 1: Document Parsing (PDF, DOCX, PPTX up to 7 slides)
	// ==========================================
	t.Run("Document_MultiFormat_Analysis", func(t *testing.T) {
		// Test PDF
		pdfData := []byte("%PDF-1.4\n1 0 obj\n<< /Length 40 >>\nstream\nBT /F1 12 Tf (Resume: Tushar Jain) Tj ET\nendstream\nendobj\n%%EOF")
		docText, err := ExtractDocumentText(pdfData, "Tushar_Resume.pdf", 7)
		if err != nil || !strings.Contains(docText, "Tushar Jain") {
			t.Fatalf("PDF extraction failed: %v, text: %s", err, docText)
		}

		// Test DOCX
		var docxBuf bytes.Buffer
		zw := zip.NewWriter(&docxBuf)
		f, _ := zw.Create("word/document.xml")
		_, _ = f.Write([]byte(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:t>Project Architecture Spec</w:t></w:p></w:body></w:document>`))
		_ = zw.Close()
		docxText, err := ExtractDocumentText(docxBuf.Bytes(), "spec.docx", 7)
		if err != nil || !strings.Contains(docxText, "Project Architecture Spec") {
			t.Fatalf("DOCX extraction failed: %v, text: %s", err, docxText)
		}

		// Test PPTX (Caps at 7 slides)
		var pptxBuf bytes.Buffer
		pw := zip.NewWriter(&pptxBuf)
		for i := 1; i <= 9; i++ {
			sf, _ := pw.Create(fmt.Sprintf("ppt/slides/slide%d.xml", i))
			_, _ = sf.Write([]byte(fmt.Sprintf(`<p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><p:txBody><a:p><a:t>Slide %d: Growth Strategy</a:t></a:p></p:txBody></p:sld>`, i)))
		}
		_ = pw.Close()
		pptxText, err := ExtractDocumentText(pptxBuf.Bytes(), "deck.pptx", 7)
		if err != nil || !strings.Contains(pptxText, "Slide 7: Growth Strategy") || strings.Contains(pptxText, "Slide 8") {
			t.Fatalf("PPTX 7-slide cap contract failed: %s", pptxText)
		}
	})

	// ==========================================
	// FEATURE 2: One-Tap Connect Links Generation
	// ==========================================
	t.Run("OAuth_Connect_Links_Generation", func(t *testing.T) {
		reply, handled := bot.ProcessInboundMessage(ctx, betaUserPhone, "connect google")
		if !handled || !strings.Contains(reply, "auth/google/start?t=") {
			t.Fatalf("expected google connect link, got: %s", reply)
		}

		replyLI, handledLI := bot.ProcessInboundMessage(ctx, betaUserPhone, "connect linkedin")
		if !handledLI || !strings.Contains(replyLI, "auth/linkedin/start?t=") {
			t.Fatalf("expected linkedin connect link, got: %s", replyLI)
		}
	})

	// ==========================================
	// FEATURE 3: Sentinel Gated Write Safety
	// ==========================================
	t.Run("Sentinel_Gated_Write_Invariants", func(t *testing.T) {
		cm := bot.GetConfirmationManager()
		pending, card, err := cm.CreatePending(adminPhone, "send_email", map[string]interface{}{
			"to":      "investor@example.com",
			"subject": "Sync with Investor at 4pm",
			"body":    "Here is the pitch deck update.",
		})
		if err != nil || pending == nil {
			t.Fatalf("failed to create pending confirmation: %v", err)
		}

		if !strings.Contains(card, "I've got this email draft ready:") {
			t.Fatalf("confirmation card format invalid: %s", card)
		}

		// Direct confirmation through confirmation manager
		action, err := cm.ConsumeConfirmation(adminPhone, pending.ShortCode)
		if err != nil {
			t.Fatalf("failed to consume confirmation: %v", err)
		}
		if action.ToolName != "send_email" {
			t.Fatalf("expected tool send_email, got: %s", action.ToolName)
		}

		// Replay of same confirmation token must fail
		_, replayErr := cm.ConsumeConfirmation(adminPhone, pending.ShortCode)
		if replayErr == nil {
			t.Fatalf("replayed token should have been rejected")
		}
	})

	// ==========================================
	// FEATURE 4: LinkedIn Publishing Integration
	// ==========================================
	t.Run("LinkedIn_Publishing_Contract", func(t *testing.T) {
		cm := bot.GetConfirmationManager()
		pending, card, err := cm.CreatePending(adminPhone, "post_linkedin_update", map[string]interface{}{
			"text": "Launching DUIT Beta today!",
		})
		if err != nil || pending == nil {
			t.Fatalf("failed to create pending linkedin action: %v", err)
		}

		if !strings.Contains(card, "Ready to post this on LinkedIn:") || !strings.Contains(card, "Launching DUIT Beta today!") {
			t.Fatalf("expected LinkedIn confirmation card, got: %s", card)
		}

		resp := sentinel.FormatExecutionResponse(pending, `{"status":"published"}`)
		if !strings.Contains(resp, "Published — your LinkedIn update is live") {
			t.Fatalf("expected published success message, got: %s", resp)
		}
	})

	// ==========================================
	// FEATURE 5: Companion RAM-Only Alert Bridge & Gating
	// ==========================================
	t.Run("Companion_RAM_Alert_Isolation_And_Gating", func(t *testing.T) {
		ring := companion.NewRingBuffer(15, 30*time.Minute)

		// Non-owner gating: betaUserPhone must receive private alpha notice
		bot.SetCompanionEngine(nil) // Engine not linked for beta user
		reply, handled := bot.ProcessInboundMessage(ctx, betaUserPhone, "/link-whatsapp")
		if !handled || !strings.Contains(reply, "private Alpha testing") {
			t.Fatalf("expected private alpha notice for non-owner, got: %s", reply)
		}

		// Push alert to owner ring buffer
		ring.Push(companion.CompanionAlert{
			ChatJID:     "919876543210@s.whatsapp.net",
			SenderPhone: "919876543210",
			SenderName:  "Dheemant",
			Summary:     "Urgent: Let's meet at 10:30 AM tomorrow for JIC review",
			Timestamp:   time.Now(),
		})

		ctxExtra := ring.FormatForPrompt()
		if !strings.Contains(ctxExtra, "Dheemant") || !strings.Contains(ctxExtra, "10:30 AM") {
			t.Fatalf("expected companion alert in prompt extra, got: %s", ctxExtra)
		}

		// Verify byte-static prompt caching invariant on Message 0
		msgs := BuildInputMessagesForTest(DefaultDuitSystemPrompt, "Set the 10:30 reminder", nil, nil, UserContextExtras{
			RecentCompanionAlerts: ctxExtra,
		})

		if len(msgs) < 2 {
			t.Fatalf("expected at least 2 messages (system + user), got: %d", len(msgs))
		}
		m0, ok0 := msgs[0].(map[string]interface{})
		m1, ok1 := msgs[1].(map[string]interface{})
		if !ok0 || !ok1 {
			t.Fatalf("expected map[string]interface{} messages")
		}

		content0 := m0["content"].(string)
		content1 := m1["content"].(string)

		// Message 0 (system prompt) must NOT contain the companion alerts (keeps prompt caching invariant)
		if strings.Contains(content0, "Dheemant") {
			t.Fatalf("Message 0 violated prompt cache invariance by including transient companion alerts")
		}
		// Message 1 (user context) MUST contain the companion alerts
		if !strings.Contains(content1, "<recent_companion_alerts>") || !strings.Contains(content1, "Dheemant") {
			t.Fatalf("Message 1 failed to include companion alerts for follow-up grounding")
		}
	})

	// ==========================================
	// FEATURE 6: Admin Command Security
	// ==========================================
	t.Run("Admin_Command_Security", func(t *testing.T) {
		// Unauthorized user trying /admin must be silently dropped
		reply, handled := bot.ProcessInboundMessage(ctx, betaUserPhone, "/admin list")
		if handled && reply != "" {
			t.Fatalf("unauthorized /admin command from non-admin should produce no reply, got: %s", reply)
		}

		// Admin user executing /admin list succeeds
		adminReply := bot.HandleAdminCommand(ctx, adminPhone, "/admin list")
		if !strings.Contains(adminReply, "DUIT Users:") {
			t.Fatalf("expected admin status response, got: %s", adminReply)
		}
	})
}
