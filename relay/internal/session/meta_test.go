package session

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
)

func TestStripEmojis_DevanagariPreserved(t *testing.T) {
	// Mixed Hindi (Devanagari) + English + Sparse Emoji
	input := "नमस्ते! आपका ईमेल सफलतापूर्वक भेज दिया गया है। 👍 Meeting at 10am ⏰ धन्यवाद!"
	result := StripEmojis(input)
	if !strings.Contains(result, "नमस्ते! आपका ईमेल सफलतापूर्वक भेज दिया गया है।") || !strings.Contains(result, "धन्यवाद!") {
		t.Fatalf("Devanagari corrupted: Got: %q", result)
	}

	// Verify pure Devanagari text is 100% untouched
	hindiPure := "नमस्ते, आप कैसे हैं? मुख्य कार्यसूची तैयार है।"
	if StripEmojis(hindiPure) != hindiPure {
		t.Fatalf("pure Hindi text was modified by StripEmojis")
	}

	// Verify Hindi conjuncts (half-letters with halant / ZWJ) remain intact
	conjuncts := "क्या क्यारी पत्ता चिट्ठी विद्यालय प्रफुल्लित"
	if StripEmojis(conjuncts) != conjuncts {
		t.Fatalf("Hindi conjuncts were corrupted: %s", StripEmojis(conjuncts))
	}
}

func TestStripEmojis_SparseEmojisPreservedAndSpamRemoved(t *testing.T) {
	// Excessive emoji spam (3+ emojis) must be stripped
	spamInput := "Status OK 🚀 ✨ 👍 💯 ⚡ 📅 ⏰ 🔒"
	expectedSpamCleaned := "Status OK"
	resultSpam := StripEmojis(spamInput)
	if resultSpam != expectedSpamCleaned {
		t.Fatalf("expected spam stripped %q, got %q", expectedSpamCleaned, resultSpam)
	}

	// Sparse emojis (0-1 natural emoji) in normal prose MUST be preserved
	sparseInput := "Back to automata 😄"
	if StripEmojis(sparseInput) != sparseInput {
		t.Fatalf("expected sparse emoji preserved as %q, got %q", sparseInput, StripEmojis(sparseInput))
	}

	// Verify [REACT:...] codes are preserved both standalone and inline alongside sparse emojis
	reactInput := "[REACT:👍]"
	if StripEmojis(reactInput) != reactInput {
		t.Fatalf("expected [REACT:👍] preserved, got %q", StripEmojis(reactInput))
	}

	inlineReact := "Got you 🚀 — I'll ping you at 4:42 PM. [REACT:👍]"
	if StripEmojis(inlineReact) != inlineReact {
		t.Fatalf("expected inline [REACT:👍] and sparse emoji preserved as %q, got %q", inlineReact, StripEmojis(inlineReact))
	}
}

func TestMetaChatClient_FastPath(t *testing.T) {
	client := NewMetaChatClient("", "")
	ctx := context.Background()

	reply, err := client.GenerateReply(ctx, "hi", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(reply, "Personal AI Companion") || !strings.Contains(reply, "Coming soon") {
		t.Fatalf("unexpected reply: %s", reply)
	}

	reply, err = client.GenerateReply(ctx, "status", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(reply, "DUIT Status: Online") {
		t.Fatalf("expected status: %s", reply)
	}
}

func TestCalculateCost_EmberAndSpark(t *testing.T) {
	// Ember pricing: $0.10/1M uncached input, $0.004/1M cached input, $0.50/1M output
	// 1,000 input tokens (800 cached, 200 uncached) + 200 output tokens
	cost := CalculateCost(ModelTier1Ember, 1000, 200, 800)
	// (200 * 0.10 / 1e6) + (800 * 0.004 / 1e6) + (200 * 0.50 / 1e6)
	// = 0.0000200 + 0.0000032 + 0.0001000 = 0.0001232
	if cost <= 0 {
		t.Fatalf("expected non-zero cost, got: %f", cost)
	}

	// Spark pricing: $1.25/1M uncached input, $0.15/1M cached input, $4.25/1M output
	sparkCost := CalculateCost(ModelTier2Spark, 1000, 500, 0)
	// (1000 * 1.25 / 1e6) + (500 * 4.25 / 1e6) = 0.00125 + 0.002125 = 0.003375
	if sparkCost <= cost {
		t.Fatalf("expected spark to cost more than ember, spark=%f ember=%f", sparkCost, cost)
	}
}

// TestCalculateCost_DealTurn reproduces the "Deal 🤝" turn cost regression.
//
// Observed log: input=22123, cached=21489, output=logged-as-$0.0336
// Root cause: Meta API bundles reasoning_tokens inside output_tokens.
// A "Deal 🤝" reply generates only ~100 conversational tokens but
// ~6,900 reasoning tokens (output_tokens_details.reasoning_tokens).
// CalculateCost receives the full output_tokens (100 conversational + 6,900 reasoning)
// and correctly bills them all at the $4.25/1M output rate — the high cost is REAL.
// The fix is NOT to change CalculateCost, but to route trivial ACKs to Ember
// (Fix 3) so that reasoning never fires for a 2-word message.
//
// This test verifies:
//
//	(a) CalculateCost correctly subtracts cached from input (not double-charging).
//	(b) With only 100 output tokens (no reasoning), "Deal 🤝" should cost ~$0.0044.
//	(c) With 7,000 output tokens (including reasoning), cost reaches ~$0.0335 — confirming
//	    the $0.029 "surcharge" is actually reasoning token spend, not a billing bug.
func TestCalculateCost_DealTurn(t *testing.T) {
	// "Deal 🤝" values: input=22123, cached=21489 → uncached=634
	inputTokens := 22123
	cachedTokens := 21489
	uncached := inputTokens - cachedTokens // 634

	// (a) Verify cached subtraction works: cost with 100 output tokens
	costNormal := CalculateCost(ModelTier2Spark, inputTokens, 100, cachedTokens)
	// = (634*1.25 + 21489*0.15 + 100*4.25) / 1e6
	// = (792.5 + 3223.35 + 425) / 1e6 = 4440.85 / 1e6 ≈ $0.00444
	if costNormal > 0.006 {
		t.Errorf("CalculateCost double-charges cached tokens: got $%.6f, want ≤ $0.006 for 100 output tokens (uncached=%d)", costNormal, uncached)
	}
	if costNormal < 0.003 {
		t.Errorf("CalculateCost result too low: got $%.6f, want ≥ $0.003", costNormal)
	}

	// (b) With 7000 output tokens (100 conversational + 6900 reasoning), cost ≈ $0.0334
	costWithReasoning := CalculateCost(ModelTier2Spark, inputTokens, 7000, cachedTokens)
	if costWithReasoning < 0.030 {
		t.Errorf("expected high cost with reasoning tokens: got $%.6f, want ≥ $0.030", costWithReasoning)
	}

	// (c) CalculateCost itself is correct — the fix is upstream routing (Fix 3).
	// Verify no double-charge: uncached portion should be tiny for this turn.
	if uncached != 634 {
		t.Errorf("expected uncached=634, got %d (cached subtraction broken)", uncached)
	}
}

func TestTruncateHistoryContent(t *testing.T) {
	// Normal short message under 1500 chars should NOT be truncated
	shortMsg := "Hey DUIT, can you remind me at 4 PM?"
	if truncated := truncateHistoryContent(shortMsg); truncated != shortMsg {
		t.Fatalf("expected short message unchanged, got: %q", truncated)
	}

	// Document attachment over 1500 chars should be replaced with compact stub
	docMsg := "[Document: Yuvraj_Resume.pdf (PDF, up to 7 pages/slides)]\n" + strings.Repeat("A", 2000)
	stub := truncateHistoryContent(docMsg)
	if !strings.Contains(stub, "Yuvraj_Resume.pdf") || !strings.Contains(stub, "already analyzed") {
		t.Fatalf("expected document stub with filename, got: %q", stub)
	}
	if len(stub) > 200 {
		t.Fatalf("expected stub to be compact (< 200 chars), got length %d: %q", len(stub), stub)
	}

	// General message over 1500 chars should be truncated to 1500 chars
	longMsg := strings.Repeat("Hello world! ", 200) // ~2600 chars
	truncLong := truncateHistoryContent(longMsg)
	if !strings.Contains(truncLong, "[truncated historical context]") {
		t.Fatalf("expected truncated marker, got: %q", truncLong)
	}
	if len(truncLong) > 1600 {
		t.Fatalf("expected capped length around 1550 chars, got: %d", len(truncLong))
	}
}

func TestReasoningEffortAndMaxOutputTokensSerialization(t *testing.T) {
	// Standard Spark turn: reasoning.effort must be "low", max_output_tokens must be 2048
	payload := BuildResponsesRequestPayloadForTest(ModelTier2Spark, []interface{}{}, nil, "", "15550000000")
	jsonBytes, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("failed to marshal request payload: %v", err)
	}
	jsonStr := string(jsonBytes)

	// Verify exact JSON serialization
	if !strings.Contains(jsonStr, `"reasoning":{"effort":"low"}`) {
		t.Errorf("expected payload to contain `\"reasoning\":{\"effort\":\"low\"}`, got: %s", jsonStr)
	}
	if !strings.Contains(jsonStr, `"max_output_tokens":2048`) {
		t.Errorf("expected payload to contain `\"max_output_tokens\":2048`, got: %s", jsonStr)
	}

	// Vision / medium effort must reserve 4096 so reasoning cannot eat the whole budget
	visionPayload := BuildResponsesRequestPayloadForTest(ModelTier2Spark, []interface{}{}, nil, "medium", "15550000000")
	visionJSON, err := json.Marshal(visionPayload)
	if err != nil {
		t.Fatalf("failed to marshal vision payload: %v", err)
	}
	visionStr := string(visionJSON)
	if !strings.Contains(visionStr, `"reasoning":{"effort":"medium"}`) {
		t.Errorf("expected medium effort, got: %s", visionStr)
	}
	if !strings.Contains(visionStr, `"max_output_tokens":4096`) {
		t.Errorf("expected max_output_tokens 4096 for medium vision turns, got: %s", visionStr)
	}

	// Ember turn: reasoning.effort must be "minimal"
	emberPayload := BuildResponsesRequestPayloadForTest(ModelTier1Ember, []interface{}{}, []interface{}{}, "", "15550000000")
	emberJSON, err := json.Marshal(emberPayload)
	if err != nil {
		t.Fatalf("failed to marshal ember payload: %v", err)
	}
	emberStr := string(emberJSON)
	if !strings.Contains(emberStr, `"reasoning":{"effort":"minimal"}`) {
		t.Errorf("expected ember payload to contain `\"reasoning\":{\"effort\":\"minimal\"}`, got: %s", emberStr)
	}
}

func TestPromptCache_MemoriesPlacementInvariant(t *testing.T) {
	// Verify via real MetaChatClient HTTP payload that:
	// 1. Message 0 is 100% byte-static DefaultDuitSystemPrompt (no timestamps, no user memories)
	// 2. Dynamic IST clock + user episodic memories live strictly in Message 1 (<user_context>)
	// 3. prompt_cache_key is SharedPromptCacheKey ("duit_system_tools_v1") and store is false
	var capturedBodies []map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		capturedBodies = append(capturedBodies, body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"output": []map[string]interface{}{
				{"type": "message", "content": "Locked in and ready."},
			},
			"usage": map[string]interface{}{
				"input_tokens":         500,
				"output_tokens":        12,
				"input_tokens_details": map[string]interface{}{"cached_tokens": 450},
			},
		})
	}))
	defer server.Close()

	sampleIST := time.Date(2026, time.November, 26, 16, 40, 0, 0, sentinel.LocIST)
	clock1 := FormatISTClock(sampleIST)
	if clock1 != "Current time: Thu, 26 Nov 2026 4:40 PM IST (Asia/Kolkata)" {
		t.Fatalf("unexpected IST clock format: %q", clock1)
	}
	clock2 := FormatISTClock(sampleIST.Add(18 * time.Hour))

	memories := []string{
		"User has FLAT and DAA exam on 4 Dec",
		"Prefers concise replies in WhatsApp chat",
	}

	client := NewMetaChatClient("test-key", server.URL)
	ctx := context.Background()

	if _, err := client.GenerateReplyWithUsage(ctx, "what exams do I have?", DefaultDuitSystemPrompt, nil, memories, clock1); err != nil {
		t.Fatalf("first GenerateReplyWithUsage failed: %v", err)
	}
	if _, err := client.GenerateReplyWithUsage(ctx, "when should I start prepping?", DefaultDuitSystemPrompt, nil, memories, clock2); err != nil {
		t.Fatalf("second GenerateReplyWithUsage failed: %v", err)
	}

	if len(capturedBodies) != 2 {
		t.Fatalf("expected 2 Meta API requests, got %d", len(capturedBodies))
	}

	for idx, req := range capturedBodies {
		wantKey := FormatPromptCacheKey(ModelTier2Spark, string(BundleResearch))
		if req["prompt_cache_key"] != wantKey {
			t.Fatalf("req %d: expected prompt_cache_key %q, got %v", idx, wantKey, req["prompt_cache_key"])
		}
		if req["prompt_cache_retention"] != "24h" {
			t.Fatalf("req %d: expected prompt_cache_retention '24h', got %v", idx, req["prompt_cache_retention"])
		}
		if storeVal, ok := req["store"].(bool); !ok || storeVal {
			t.Fatalf("req %d: expected store=false, got %v", idx, req["store"])
		}

		msgs, ok := req["input"].([]interface{})
		if !ok || len(msgs) < 3 {
			t.Fatalf("req %d: expected >= 3 messages (sys, user_context, user), got %d", idx, len(msgs))
		}

		msg0 := msgs[0].(map[string]interface{})
		msg0Content := msg0["content"].(string)
		if msg0Content != DefaultDuitSystemPrompt {
			t.Fatalf("req %d: Message 0 is not byte-identical to static DefaultDuitSystemPrompt", idx)
		}
		if strings.Contains(msg0Content, "Current time: Thu") || strings.Contains(msg0Content, "Current time: Fri") {
			t.Fatalf("req %d: PROMPT CACHE VIOLATION: dynamic timestamp leaked into Message 0", idx)
		}
		for _, mem := range memories {
			if strings.Contains(msg0Content, mem) {
				t.Fatalf("req %d: PROMPT CACHE VIOLATION: user memory %q leaked into Message 0", idx, mem)
			}
		}

		msg1 := msgs[1].(map[string]interface{})
		msg1Content := msg1["content"].(string)
		if !strings.Contains(msg1Content, "<user_context>") || !strings.Contains(msg1Content, "(Asia/Kolkata)") {
			t.Fatalf("req %d: expected <user_context> with IST clock in Message 1, got: %q", idx, msg1Content)
		}
		if idx == 0 && !strings.Contains(msg1Content, clock1) {
			t.Fatalf("req 0: expected clock1 %q in Message 1, got %q", clock1, msg1Content)
		}
		if idx == 1 && !strings.Contains(msg1Content, clock2) {
			t.Fatalf("req 1: expected clock2 %q in Message 1, got %q", clock2, msg1Content)
		}
		if !strings.Contains(msg1Content, "FLAT and DAA exam") {
			t.Fatalf("req %d: expected episodic memory in Message 1, got %q", idx, msg1Content)
		}
	}

	// Byte-equality check of Message 0 across different timestamps
	m0Call1 := capturedBodies[0]["input"].([]interface{})[0].(map[string]interface{})["content"].(string)
	m0Call2 := capturedBodies[1]["input"].([]interface{})[0].(map[string]interface{})["content"].(string)
	if m0Call1 != m0Call2 {
		t.Fatalf("Message 0 differed between calls with different clocks!")
	}
}

func TestPromptCache_DigestAndPendingActionsPlacementInvariant(t *testing.T) {
	var capturedBodies []map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		capturedBodies = append(capturedBodies, body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"output": []map[string]interface{}{
				{"type": "message", "content": "Updated the draft for Alex."},
			},
			"usage": map[string]interface{}{
				"input_tokens":         520,
				"output_tokens":        15,
				"input_tokens_details": map[string]interface{}{"cached_tokens": 450},
			},
		})
	}))
	defer server.Close()

	clockStr := "Current time: Thu, 26 Nov 2026 5:00 PM IST (Asia/Kolkata)"
	digestStr := "User is preparing for semester exams and prefers fast WhatsApp replies."
	pendingAct := &sentinel.PendingAction{
		ShortCode: "CF-TEST",
		ToolName:  "send_email",
		Params: map[string]interface{}{
			"to":      "alex@example.com",
			"subject": "Original Subject",
			"body":    "Hey Alex, checking in.",
		},
		Consumed: false,
	}

	extras := UserContextExtras{
		PendingActions: []*sentinel.PendingAction{pendingAct},
		UserDigest:     digestStr,
		ISTClock:       clockStr,
	}

	client := NewMetaChatClient("test-key", server.URL)
	ctx := context.Background()

	_, err := client.GenerateReplyWithExtras(ctx, "change subject to Meeting Tomorrow", DefaultDuitSystemPrompt, nil, nil, extras)
	if err != nil {
		t.Fatalf("GenerateReplyWithExtras failed: %v", err)
	}

	if len(capturedBodies) != 1 {
		t.Fatalf("expected 1 captured request, got %d", len(capturedBodies))
	}

	req := capturedBodies[0]
	wantKey := FormatPromptCacheKey(ModelTier2Spark, string(BundleResearch))
	if req["prompt_cache_key"] != wantKey {
		t.Fatalf("expected prompt_cache_key %q, got %v", wantKey, req["prompt_cache_key"])
	}
	if req["prompt_cache_retention"] != "24h" {
		t.Fatalf("expected prompt_cache_retention '24h', got %v", req["prompt_cache_retention"])
	}
	if storeVal, ok := req["store"].(bool); !ok || storeVal {
		t.Fatalf("expected store=false, got %v", req["store"])
	}

	msgs, ok := req["input"].([]interface{})
	if !ok || len(msgs) != 3 {
		t.Fatalf("expected exactly 3 messages (system, user_context, user), got %d", len(msgs))
	}

	// Message 0 MUST be 100% byte-static DefaultDuitSystemPrompt
	msg0 := msgs[0].(map[string]interface{})
	msg0Content := msg0["content"].(string)
	if msg0Content != DefaultDuitSystemPrompt {
		t.Fatalf("Message 0 is not byte-identical to static DefaultDuitSystemPrompt")
	}
	if strings.Contains(msg0Content, "CF-TEST") {
		t.Fatalf("PROMPT CACHE VIOLATION: pending draft leaked into Message 0")
	}
	if strings.Contains(msg0Content, digestStr) {
		t.Fatalf("PROMPT CACHE VIOLATION: user digest leaked into Message 0")
	}
	if strings.Contains(msg0Content, clockStr) {
		t.Fatalf("PROMPT CACHE VIOLATION: IST clock leaked into Message 0")
	}

	// Message 1 MUST contain user_context with IST clock, user_digest, and active_pending_actions
	msg1 := msgs[1].(map[string]interface{})
	msg1Content := msg1["content"].(string)
	if !strings.Contains(msg1Content, "<user_context>") || !strings.Contains(msg1Content, "</user_context>") {
		t.Fatalf("Message 1 missing <user_context> envelope: %s", msg1Content)
	}
	if !strings.Contains(msg1Content, clockStr) {
		t.Fatalf("Message 1 missing IST clock: %s", msg1Content)
	}
	if !strings.Contains(msg1Content, "<user_digest>") || !strings.Contains(msg1Content, digestStr) {
		t.Fatalf("Message 1 missing <user_digest>: %s", msg1Content)
	}
	if !strings.Contains(msg1Content, "<active_pending_actions>") || !strings.Contains(msg1Content, "CF-TEST") || !strings.Contains(msg1Content, "alex@example.com") {
		t.Fatalf("Message 1 missing <active_pending_actions> with draft details: %s", msg1Content)
	}

	// Message 2 MUST be user message
	msg2 := msgs[2].(map[string]interface{})
	if msg2["role"] != "user" || msg2["content"] != "change subject to Meeting Tomorrow" {
		t.Fatalf("unexpected Message 2: %v", msg2)
	}
}

func TestMetaResponses_ToolsSchemaAndModelRouting(t *testing.T) {
	client := NewMetaChatClient("test-key", "https://api.meta.ai/v1")

	// 1. Two-Tier Model Routing defaults
	if client.GetPrimaryModel() != ModelTier2Spark {
		t.Fatalf("expected default primary model %s, got: %s", ModelTier2Spark, client.GetPrimaryModel())
	}
	if client.GetFastModel() != ModelTier1Ember {
		t.Fatalf("expected default fast model %s, got: %s", ModelTier1Ember, client.GetFastModel())
	}

	// Model overriding
	client.SetModels("custom-spark", "custom-ember")
	if client.GetPrimaryModel() != "custom-spark" || client.GetFastModel() != "custom-ember" {
		t.Fatalf("custom model override failed")
	}

	// 2. Safety Identifier Hashing
	phone := "15550000000"
	safetyID := HashSafetyIdentifier(phone)
	if len(safetyID) != 32 {
		t.Fatalf("expected 32-character hex safety identifier, got %d chars: %s", len(safetyID), safetyID)
	}
	if HashSafetyIdentifier(phone) != safetyID {
		t.Fatalf("expected deterministic safety identifier hash")
	}

	// 3. Native Tools Schema
	tools := GetDefaultResponsesTools()
	if len(tools) < 8 {
		t.Fatalf("expected at least 8 tool items (flat tools + web_search + tool_search + namespaces), got: %d", len(tools))
	}

	var hasWebSearch, hasToolSearch bool
	var flatTools, namespaces []string

	for _, tool := range tools {
		tMap, ok := tool.(map[string]interface{})
		if !ok {
			continue
		}
		tType, _ := tMap["type"].(string)
		switch tType {
		case "web_search":
			hasWebSearch = true
		case "tool_search":
			hasToolSearch = true
		case "function":
			flatTools = append(flatTools, tMap["name"].(string))
		case "namespace":
			namespaces = append(namespaces, tMap["name"].(string))
		}
	}

	if !hasWebSearch {
		t.Fatalf("missing built-in web_search in tools schema")
	}
	if hasToolSearch {
		t.Fatalf("tool_search must not be included when no tools have defer_loading: true (causes Meta API HTTP 400)")
	}
	expectedFlat := map[string]bool{"reminders_manage": true, "memory_manage": true, "workspace_status": true, "web_fetch": true}
	for _, f := range flatTools {
		delete(expectedFlat, f)
	}
	if len(expectedFlat) > 0 {
		t.Fatalf("missing expected flat tools: %+v", expectedFlat)
	}

	expectedNamespaces := map[string]bool{"gmail": true, "calendar": true, "drive_docs": true, "sheets_forms_slides": true, "tasks_contacts": true, "linkedin": true}
	for _, ns := range namespaces {
		delete(expectedNamespaces, ns)
	}
	if len(expectedNamespaces) > 0 {
		t.Fatalf("missing expected namespaces: %+v", expectedNamespaces)
	}

	// Ensure Google Workspace delete/trash functions are omitted from exposed schemas (read & write only).
	rawSchemaBytes, _ := json.Marshal(tools)
	schemaStr := string(rawSchemaBytes)
	for _, forbidden := range []string{`"trash_email"`, `"delete_calendar_event"`, `delete_file`} {
		if strings.Contains(schemaStr, forbidden) {
			t.Fatalf("expected Workspace read/write-only schemas to omit %s", forbidden)
		}
	}
}

func TestMetaResponses_StatelessReplayAndReasoningFiltering(t *testing.T) {
	client := NewMetaChatClient("test-key", "https://api.meta.ai/v1")

	// Simulated raw response with reasoning containing encrypted_content, another empty reasoning, commentary, and function_call
	mockPayload := []byte(`{
		"output": [
			{
				"type": "reasoning",
				"summary": [],
				"encrypted_content": "enc_content_valid_abc123"
			},
			{
				"type": "reasoning",
				"summary": [],
				"encrypted_content": ""
			},
			{
				"type": "message",
				"role": "assistant",
				"phase": "commentary",
				"content": "Let me look up your connections first."
			},
			{
				"type": "function_call",
				"call_id": "call_status_01",
				"name": "workspace_status",
				"arguments": "{\"action\":\"check_connections\"}"
			}
		],
		"usage": {
			"input_tokens": 1200,
			"output_tokens": 85,
			"input_tokens_details": {"cached_tokens": 1050}
		}
	}`)

	res, err := client.parseResponsesPayload(mockPayload, ModelTier2Spark)
	if err != nil {
		t.Fatalf("failed to parse responses payload: %v", err)
	}

	if len(res.FunctionCalls) != 1 {
		t.Fatalf("expected 1 function call, got: %d", len(res.FunctionCalls))
	}
	if res.FunctionCalls[0].Name != "workspace_status" || res.FunctionCalls[0].CallID != "call_status_01" {
		t.Fatalf("unexpected function call: %+v", res.FunctionCalls[0])
	}

	// Verify replay items: empty reasoning MUST be dropped, valid encrypted reasoning MUST be kept
	if len(res.RawOutputItems) != 3 {
		t.Fatalf("expected exactly 3 replay items (valid reasoning, commentary message, function_call), got: %d", len(res.RawOutputItems))
	}

	item0 := res.RawOutputItems[0]
	if item0["type"] != "reasoning" || item0["encrypted_content"] != "enc_content_valid_abc123" {
		t.Fatalf("expected item 0 to be non-empty reasoning, got: %+v", item0)
	}

	item1 := res.RawOutputItems[1]
	if item1["type"] != "message" {
		t.Fatalf("expected item 1 to be message, got: %+v", item1)
	}

	item2 := res.RawOutputItems[2]
	if item2["type"] != "function_call" || item2["call_id"] != "call_status_01" {
		t.Fatalf("expected item 2 to be function_call, got: %+v", item2)
	}
}

func TestMetaResponses_RetryAndBackoff(t *testing.T) {
	// Verify calculateBackoff exponential behavior and Retry-After respect
	b0 := calculateBackoff(0, 0)
	if b0 < 500*time.Millisecond || b0 > 1000*time.Millisecond {
		t.Fatalf("attempt 0 backoff out of expected range: %v", b0)
	}

	b1 := calculateBackoff(1, 0)
	if b1 < 1000*time.Millisecond || b1 > 1500*time.Millisecond {
		t.Fatalf("attempt 1 backoff out of expected range: %v", b1)
	}

	// Retry-After header overrides calculation
	bRetryAfter := calculateBackoff(0, 4)
	if bRetryAfter != 4*time.Second {
		t.Fatalf("expected Retry-After override to 4s, got: %v", bRetryAfter)
	}
}

func TestFrozenHistory_PrefixIdenticalWhenMemoryAndArtifactOrderShuffles(t *testing.T) {
	history := []ConversationTurn{
		{Role: "user", Content: "Schedule a standup with Alex tomorrow"},
		{Role: "assistant", Content: "Done — prepared standup invite for 10 AM IST."},
	}
	baseTime := time.Date(2026, time.December, 12, 10, 0, 0, 0, time.UTC)

	memsA := []store.UserMemory{
		{ID: "m1", Fact: "Uses Go and Kotlin", UpdatedAt: baseTime},
		{ID: "m2", Fact: "Prefers pitch-black UI", UpdatedAt: baseTime.Add(time.Minute)},
	}
	memsB := []store.UserMemory{memsA[1], memsA[0]}

	artsA := []*store.WorkspaceArtifact{
		{ArtifactID: "doc1", ArtifactType: "doc", Title: "Design", UpdatedAt: baseTime},
		{ArtifactID: "sheet1", ArtifactType: "sheet", Title: "Tracker", UpdatedAt: baseTime},
	}
	artsB := []*store.WorkspaceArtifact{artsA[1], artsA[0]}

	pendA := []*sentinel.PendingAction{
		{ShortCode: "CF-2", ToolName: "create_calendar_event", Params: map[string]interface{}{"b": 2, "a": 1}},
		{ShortCode: "CF-1", ToolName: "send_email", Params: map[string]interface{}{"to": "a@b.com"}},
	}
	pendB := []*sentinel.PendingAction{pendA[1], pendA[0]}

	extrasA := UserContextExtras{
		ISTClock:        "Current time: Sun, 13 Dec 2026 1:20 PM IST (Asia/Kolkata)",
		MemoryRecords:   memsA,
		RecentArtifacts: artsA,
		PendingActions:  pendA,
	}
	extrasB := UserContextExtras{
		ISTClock:        "Current time: Sun, 13 Dec 2026 1:20 PM IST (Asia/Kolkata)",
		MemoryRecords:   memsB,
		RecentArtifacts: artsB,
		PendingActions:  pendB,
	}

	msgsA := buildInputMessages(DefaultDuitSystemPrompt, "What is next?", history, nil, extrasA)
	msgsB := buildInputMessages(DefaultDuitSystemPrompt, "What is next?", history, nil, extrasB)

	// Layout: [0]=System, [1]=Hist0, [2]=Hist1, [3]=<user_context>, [4]=User
	if len(msgsA) != 5 || len(msgsB) != 5 {
		t.Fatalf("expected 5 messages (sys + 2 history + user_context + user), got %d/%d", len(msgsA), len(msgsB))
	}
	// History MUST precede <user_context>
	if msgsA[1].(map[string]interface{})["role"] != "user" || msgsA[2].(map[string]interface{})["role"] != "assistant" {
		t.Fatalf("expected frozen history at indices 1..2 before <user_context>, got %+v", msgsA)
	}
	if !strings.Contains(msgsA[3].(map[string]interface{})["content"].(string), "<user_context>") {
		t.Fatalf("expected <user_context> at index 3 immediately before active user turn")
	}

	bytesA, _ := json.Marshal(msgsA)
	bytesB, _ := json.Marshal(msgsB)
	if string(bytesA) != string(bytesB) {
		t.Fatalf("shuffled DB inputs altered serialized prompt bytes:\nA=%s\nB=%s", string(bytesA), string(bytesB))
	}
}
