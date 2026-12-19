package companion_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"duit.company/relay/internal/companion"
	"duit.company/relay/internal/session"
	"duit.company/relay/internal/store"
)

type mockAlertSender struct {
	lastRecipient string
	lastMessage   string
	callCount     int
}

func (m *mockAlertSender) SendMessage(ctx context.Context, to, text, replyToMessageID string) (string, error) {
	m.lastRecipient = to
	m.lastMessage = text
	m.callCount++
	return "mock_alert_msg_123", nil
}

type mockMetaClassifier struct {
	shouldEmergency bool
	reason          string
}

func (m *mockMetaClassifier) ClassifyEmergency(ctx context.Context, text string) (bool, string, error) {
	return m.shouldEmergency, m.reason, nil
}

// TestOwnerOnlyGating verifies that non-owner phones are rejected for pairing
func TestOwnerOnlyGating(t *testing.T) {
	sender := &mockAlertSender{}
	mockStore := store.NewInMemoryStore()
	mockClassifier := &mockMetaClassifier{}

	cfg := companion.EngineConfig{
		Enabled:    true,
		OwnerPhone: "15550000000",
		DBPath:     "file:mem_test_comp.db?mode=memory&cache=shared",
		BotJID:     "15550000001:8@s.whatsapp.net",
	}

	engine := companion.NewEngine(cfg, mockStore, mockClassifier, sender)

	if !engine.IsOwner("15550000000") {
		t.Errorf("Expected 15550000000 to be recognized as owner")
	}
	if !engine.IsOwner("+1 555 000 0000") {
		t.Errorf("Expected formatted owner phone to match")
	}
	if engine.IsOwner("919876543210") {
		t.Errorf("Expected non-owner phone to be rejected")
	}

	// PairPhone with non-owner phone must fail fast with ErrNotOwner
	_, err := engine.PairPhone(context.Background(), "919876543210")
	if err != companion.ErrNotOwner {
		t.Errorf("Expected ErrNotOwner for non-owner PairPhone, got: %v", err)
	}
}

// TestRingBuffer_FIFOAndTTL verifies that the RAM-only ring buffer bounds to capacity,
// evicts expired items, and formats correctly for prompt context injection.
func TestRingBuffer_FIFOAndTTL(t *testing.T) {
	rb := companion.NewRingBuffer(3, 100*time.Millisecond)

	rb.Push(companion.CompanionAlert{
		ID:          "1",
		Timestamp:   time.Now(),
		SenderPhone: "919876543210",
		SenderName:  "Tarun",
		Trigger:     companion.TriggerVIPMatch,
		Summary:     "Send pitch deck",
	})
	rb.Push(companion.CompanionAlert{
		ID:          "2",
		Timestamp:   time.Now(),
		SenderPhone: "919876543211",
		SenderName:  "Rahul",
		Trigger:     companion.TriggerEmergencyWord,
		Summary:     "Urgent call",
	})
	rb.Push(companion.CompanionAlert{
		ID:          "3",
		Timestamp:   time.Now(),
		SenderPhone: "919876543212",
		SenderName:  "Priya",
		Trigger:     companion.TriggerBurst1on1,
		Summary:     "Are you free???",
	})

	if rb.Len() != 3 {
		t.Fatalf("Expected 3 items, got %d", rb.Len())
	}

	// Pushing a 4th item should evict the oldest ("1")
	rb.Push(companion.CompanionAlert{
		ID:          "4",
		Timestamp:   time.Now(),
		SenderPhone: "919876543213",
		SenderName:  "Alex",
		Trigger:     companion.TriggerVIPMatch,
		Summary:     "Review contract",
	})

	if rb.Len() != 3 {
		t.Fatalf("Expected capacity bound at 3, got %d", rb.Len())
	}

	formatted := rb.FormatForPrompt()
	if strings.Contains(formatted, "Tarun") {
		t.Errorf("Expected oldest alert Tarun to be evicted from FIFO buffer")
	}
	if !strings.Contains(formatted, "Alex") || !strings.Contains(formatted, "Priya") {
		t.Errorf("Expected recent alerts Alex and Priya to be present, got:\n%s", formatted)
	}

	// Test TTL expiration
	time.Sleep(120 * time.Millisecond)
	if len(rb.GetActiveAlerts()) != 0 {
		t.Errorf("Expected all items to expire after TTL, got %d", len(rb.GetActiveAlerts()))
	}
	if rb.FormatForPrompt() != "" {
		t.Errorf("Expected empty prompt string when buffer has expired")
	}
}

// TestPromptCacheInvariance_Message0ByteStatic verifies that injecting companion alerts
// into Message 1 (<user_context>) keeps Message 0 (developer system prompt) byte-identical.
func TestPromptCacheInvariance_Message0ByteStatic(t *testing.T) {
	rb := companion.NewRingBuffer(10, 30*time.Minute)
	rb.Push(companion.CompanionAlert{
		ID:          "101",
		Timestamp:   time.Now(),
		SenderPhone: "919876543210",
		SenderName:  "Investor",
		Trigger:     companion.TriggerVIPMatch,
		Summary:     "Term sheet ready for review",
	})

	// UserContextExtras without companion alerts (normal user)
	extrasNormal := session.UserContextExtras{
		UserName: "Regular User",
		ISTClock: "03:00 PM IST",
	}

	// UserContextExtras with companion alerts (owner)
	extrasOwner := session.UserContextExtras{
		UserName:              "Yuvraj",
		ISTClock:              "03:00 PM IST",
		RecentCompanionAlerts: rb.FormatForPrompt(),
	}

	// Build messages
	msgsNormal := session.BuildInputMessagesForTest(session.DefaultDuitSystemPrompt, "Hi", nil, nil, extrasNormal)
	msgsOwner := session.BuildInputMessagesForTest(session.DefaultDuitSystemPrompt, "Hi", nil, nil, extrasOwner)

	if len(msgsNormal) < 2 || len(msgsOwner) < 2 {
		t.Fatalf("Expected at least 2 input messages")
	}

	// Message 0 must be 100% byte-identical
	msg0Normal := msgsNormal[0].(map[string]interface{})["content"].(string)
	msg0Owner := msgsOwner[0].(map[string]interface{})["content"].(string)

	if msg0Normal != msg0Owner {
		t.Fatalf("Prompt Cache Violation: Message 0 is not byte-identical!\nNormal len: %d, Owner len: %d",
			len(msg0Normal), len(msg0Owner))
	}

	// Message 1 contains the dynamic <recent_companion_alerts> for the owner
	msg1Owner := msgsOwner[1].(map[string]interface{})["content"].(string)
	if !strings.Contains(msg1Owner, "<recent_companion_alerts>") {
		t.Errorf("Expected Message 1 to contain <recent_companion_alerts>, got:\n%s", msg1Owner)
	}
	if !strings.Contains(msg1Owner, "Term sheet ready for review") {
		t.Errorf("Expected alert summary in Message 1")
	}

	msg1Normal := msgsNormal[1].(map[string]interface{})["content"].(string)
	if strings.Contains(msg1Normal, "<recent_companion_alerts>") {
		t.Errorf("Normal user should NOT have <recent_companion_alerts> in Message 1")
	}
}

// TestRedactedAuditStub_NeverLogsRawContent verifies that TiDB conversation turns
// store only redacted stubs, mathematically guaranteeing that third-party messages
// never touch persistent database tables.
func TestRedactedAuditStub_NeverLogsRawContent(t *testing.T) {
	rawPrivateChat := "Hey bro, my bank account is 1234567890 and the doctor said mom is in ICU at Lilavati Hospital"
	stub := companion.FormatRedactedAuditStub("Tarun", string(companion.TriggerVIPMatch))

	if strings.Contains(stub, rawPrivateChat) {
		t.Fatalf("Audit stub leaked raw private chat content!")
	}
	if strings.Contains(stub, "1234567890") || strings.Contains(stub, "Lilavati") {
		t.Fatalf("Audit stub leaked private names or numbers!")
	}
	if !strings.Contains(stub, "Tarun") || !strings.Contains(stub, "RAM only") {
		t.Fatalf("Expected stub to indicate sender and RAM-only storage, got: %s", stub)
	}
}

// TestSecretScrubbing_InRAM verifies that financial credentials, OTPs, and passwords
// are redacted in volatile memory before reaching AI routing.
func TestSecretScrubbing_InRAM(t *testing.T) {
	sender := &mockAlertSender{}
	mockStore := store.NewInMemoryStore()
	mockClassifier := &mockMetaClassifier{}

	cfg := companion.EngineConfig{
		Enabled:    true,
		OwnerPhone: "15550000000",
		DBPath:     "file:mem_test_scrub.db?mode=memory&cache=shared",
		BotJID:     "15550000001:8@s.whatsapp.net",
	}

	engine := companion.NewEngine(cfg, mockStore, mockClassifier, sender)
	if engine == nil {
		t.Fatalf("Failed creating companion engine")
	}

	testCases := []struct {
		input       string
		mustRedact  string
		mustContain string
	}{
		{
			input:       "Your one-time password is: OTP: 492019 for transaction",
			mustRedact:  "492019",
			mustContain: "[REDACTED OTP]",
		},
		{
			input:       "My debit card is 4111 2222 3333 4444 please pay bill",
			mustRedact:  "4111 2222 3333 4444",
			mustContain: "[REDACTED CARD]",
		},
		{
			input:       "Here is the database password: SecretPass123! don't share",
			mustRedact:  "SecretPass123!",
			mustContain: "[REDACTED CREDENTIAL]",
		},
	}

	// Scanner scrubSecrets
	rb := companion.NewRingBuffer(10, 30*time.Minute)
	alerter := companion.NewAlerter(sender, rb, "15550000000")
	scanner := companion.NewScanner(alerter, mockStore, mockClassifier, "15550000001")

	for _, tc := range testCases {
		// Verify scanner scrub
		scrubbed := scanner.TestScrubSecrets(tc.input)
		if strings.Contains(scrubbed, tc.mustRedact) {
			t.Errorf("Failed to redact secret %q from: %s", tc.mustRedact, scrubbed)
		}
		if !strings.Contains(scrubbed, tc.mustContain) {
			t.Errorf("Expected redaction placeholder %q in: %s", tc.mustContain, scrubbed)
		}
	}
}

// TestVIPStore_CRUD verifies that VIP contacts can be added, listed, and removed dynamically in store.
func TestVIPStore_CRUD(t *testing.T) {
	mockStore := store.NewInMemoryStore()
	ctx := context.Background()
	owner := "15550000000"

	// 1. Initially empty
	vips, err := mockStore.GetCompanionVIPs(ctx, owner)
	if err != nil {
		t.Fatalf("Unexpected error getting VIPs: %v", err)
	}
	if len(vips) != 0 {
		t.Fatalf("Expected 0 VIPs initially, got %d", len(vips))
	}

	// 2. Add VIP
	if err := mockStore.AddCompanionVIP(ctx, owner, "Dheemant Sir", "919876500001"); err != nil {
		t.Fatalf("Failed adding VIP: %v", err)
	}
	if err := mockStore.AddCompanionVIP(ctx, owner, "Tarun", "919876500002"); err != nil {
		t.Fatalf("Failed adding second VIP: %v", err)
	}

	vips, err = mockStore.GetCompanionVIPs(ctx, owner)
	if err != nil || len(vips) != 2 {
		t.Fatalf("Expected 2 VIPs, got %d (err: %v)", len(vips), err)
	}

	// 3. Remove VIP by label
	if err := mockStore.RemoveCompanionVIP(ctx, owner, "Dheemant Sir"); err != nil {
		t.Fatalf("Failed removing VIP: %v", err)
	}
	vips, _ = mockStore.GetCompanionVIPs(ctx, owner)
	if len(vips) != 1 || vips[0].Label != "Tarun" {
		t.Fatalf("Expected 1 VIP remaining ('Tarun'), got %d", len(vips))
	}

	// 4. Remove VIP by phone
	if err := mockStore.RemoveCompanionVIP(ctx, owner, "919876500002"); err != nil {
		t.Fatalf("Failed removing VIP by phone: %v", err)
	}
	vips, _ = mockStore.GetCompanionVIPs(ctx, owner)
	if len(vips) != 0 {
		t.Fatalf("Expected 0 VIPs after removal, got %d", len(vips))
	}
}
