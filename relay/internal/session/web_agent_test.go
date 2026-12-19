package session

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestPlanWebAgentStep_HazardPausesWithoutLLM(t *testing.T) {
	// Even with nil metaClient, deterministic security gates must pause cleanly before LLM call.
	var b DefaultBotSession
	cases := []struct {
		hazard string
	}{
		{"captcha"},
		{"otp"},
		{"login_password"},
		{"payment_submit"},
	}
	for _, tc := range cases {
		dec, err := b.PlanWebAgentStep(t.Context(), "15550000000", WebAgentStepRequest{
			Goal:    "Fill details and submit",
			Step:    1,
			URL:     "https://example.com/form",
			Hazards: []string{tc.hazard},
		})
		if err != nil {
			t.Fatalf("hazard %s returned error: %v", tc.hazard, err)
		}
		if dec.Action != "pause_hitl" || dec.Mode != "policy_guard" {
			t.Fatalf("hazard %s expected pause_hitl policy_guard, got %+v", tc.hazard, dec)
		}
	}
}

func TestParseAndValidateWebAgentDecision_ProtectsSensitiveElementsAndBadIDs(t *testing.T) {
	elements := []WebAgentElement{
		{ID: 1, Tag: "input", Type: "text", Label: "Search Jobs"},
		{ID: 2, Tag: "button", Label: "Pay Now ₹999"},
		{ID: 3, Tag: "input", Type: "password", Label: "Password"},
	}

	// Valid JS DOM click
	dec, err := parseAndValidateWebAgentDecision("```json\n{\"action\":\"type\",\"element_id\":1,\"text\":\"Go developer\",\"submit\":true}\n```", elements, "js_dom")
	if err != nil {
		t.Fatalf("unexpected error for valid decision: %v", err)
	}
	if dec.Action != "type" || dec.ElementID != 1 || dec.Text != "Go developer" || !dec.Submit {
		t.Fatalf("unexpected parsed decision: %+v", dec)
	}

	// Payment button must auto-upgrade to HITL pause
	payDec, err := parseAndValidateWebAgentDecision(`{"action":"click","element_id":2}`, elements, "js_dom")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if payDec.Action != "pause_hitl" || payDec.Mode != "policy_guard" {
		t.Fatalf("expected payment click to pause_hitl, got %+v", payDec)
	}

	// Password field must auto-upgrade to HITL pause
	pwDec, err := parseAndValidateWebAgentDecision(`{"action":"type","element_id":3,"text":"secret"}`, elements, "js_dom")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if pwDec.Action != "pause_hitl" {
		t.Fatalf("expected password type to pause_hitl, got %+v", pwDec)
	}

	// Out-of-bounds element ID must fail validation
	if _, err := parseAndValidateWebAgentDecision(`{"action":"click","element_id":99}`, elements, "js_dom"); err == nil {
		t.Fatalf("expected missing element_id to be rejected")
	}

	// javascript: navigation must fail validation
	if _, err := parseAndValidateWebAgentDecision(`{"action":"navigate","url":"javascript:alert(1)"}`, elements, "js_dom"); err == nil {
		t.Fatalf("expected javascript: scheme to be rejected")
	}

	// request_vision allowed in js_dom, stops loop if already in hybrid_pixel
	visDec, err := parseAndValidateWebAgentDecision(`{"action":"request_vision","thought":"icons unclear"}`, elements, "js_dom")
	if err != nil || visDec.Action != "request_vision" {
		t.Fatalf("expected request_vision in js_dom, got dec=%+v err=%v", visDec, err)
	}
	loopDec, err := parseAndValidateWebAgentDecision(`{"action":"request_vision","thought":"still unclear"}`, elements, "hybrid_pixel")
	if err != nil || loopDec.Action != "pause_hitl" {
		t.Fatalf("expected duplicate request_vision in hybrid_pixel to pause_hitl, got dec=%+v err=%v", loopDec, err)
	}
}

func TestCanonicalizeWebElements_DropsBlankNonInputsFirst(t *testing.T) {
	var raw []WebAgentElement
	for i := 0; i < 40; i++ {
		raw = append(raw, WebAgentElement{ID: i + 1, Tag: "div", Label: "   "})
	}
	raw = append(raw, WebAgentElement{ID: 41, Tag: "button", Label: "  Apply   Now  "})
	got := CanonicalizeWebElements(raw, 5)
	if len(got) != 1 || got[0].Label != "Apply Now" || got[0].ID != 41 {
		t.Fatalf("expected labeled button retained after dropping blank decorative divs, got %+v", got)
	}
}

func TestWebAgent_EmberInvalidEscalatesToSparkAndStopsOnPolicyGuard(t *testing.T) {
	ResetPromptCacheStats()
	var mu sync.Mutex
	var calls []map[string]interface{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		calls = append(calls, body)
		n := len(calls)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			// Ember returns bogus element_id 999 -> must escalate to Spark
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"output": []map[string]interface{}{
					{"type": "message", "content": `{"action":"click","element_id":999,"thought":"bad ref"}`},
				},
				"usage": map[string]interface{}{"input_tokens": 600, "output_tokens": 18},
			})
			return
		}
		// Spark retry picks valid element_id 1
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"output": []map[string]interface{}{
				{"type": "message", "content": `{"action":"click","element_id":1,"thought":"submit search"}`},
			},
			"usage": map[string]interface{}{"input_tokens": 600, "output_tokens": 20},
		})
	}))
	defer srv.Close()

	bot := NewDefaultBotSession(nil, nil, nil)
	bot.SetMetaClient(NewMetaChatClient("test-key", srv.URL))

	dec, err := bot.PlanWebAgentStep(t.Context(), "15550000000", WebAgentStepRequest{
		Goal:     "Search software jobs",
		Step:     0,
		URL:      "https://example.com",
		Elements: []WebAgentElement{{ID: 1, Tag: "button", Label: "Search Jobs"}},
	})
	if err != nil {
		t.Fatalf("PlanWebAgentStep failed: %v", err)
	}
	if dec.Action != "click" || dec.ElementID != 1 || dec.Mode != "js_dom_escalated" {
		t.Fatalf("expected Spark escalated click on #1, got %+v", dec)
	}
	if len(calls) != 2 {
		t.Fatalf("expected 2 LLM calls (Ember then Spark), got %d", len(calls))
	}
	if calls[0]["model"] != ModelTier1Ember || calls[0]["prompt_cache_key"] != FormatPromptCacheKey(ModelTier1Ember, "web") {
		t.Fatalf("call 0 expected Ember + duit_ember_web key, got model=%v key=%v", calls[0]["model"], calls[0]["prompt_cache_key"])
	}
	if calls[1]["model"] != ModelTier2Spark || calls[1]["prompt_cache_key"] != FormatPromptCacheKey(ModelTier2Spark, "web") {
		t.Fatalf("call 1 expected Spark + duit_spark_web key, got model=%v key=%v", calls[1]["model"], calls[1]["prompt_cache_key"])
	}

	// Hazard pauses MUST NOT invoke the LLM at all (calls count remains 2)
	pDec, err := bot.PlanWebAgentStep(t.Context(), "15550000000", WebAgentStepRequest{
		Goal:    "Search software jobs",
		Step:    1,
		URL:     "https://example.com",
		Hazards: []string{"otp"},
	})
	if err != nil || pDec.Action != "pause_hitl" {
		t.Fatalf("expected pause_hitl on otp hazard, got %+v err=%v", pDec, err)
	}
	if len(calls) != 2 {
		t.Fatalf("policy guard must not call LLM, but call count became %d", len(calls))
	}
	if stats := GetPromptCacheStats(); stats.WebEscalations != 1 || stats.WebPolicyPauses < 1 {
		t.Fatalf("unexpected telemetry counters: %+v", stats)
	}
}
