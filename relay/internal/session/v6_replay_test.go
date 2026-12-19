package session

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"duit.company/relay/internal/store"
)

func TestV6_BundleVersionSingleSourceOfTruth(t *testing.T) {
	orig := GetPromptBundleVersion()
	defer SetPromptBundleVersion(orig)

	SetPromptBundleVersion("")
	if got := GetPromptBundleVersion(); got != DefaultPromptBundleVersion {
		t.Fatalf("expected unset env version to equal DefaultPromptBundleVersion (%q), got %q", DefaultPromptBundleVersion, got)
	}
	if DefaultPromptBundleVersion != "v6" {
		t.Fatalf("expected DefaultPromptBundleVersion to be v6, got %q", DefaultPromptBundleVersion)
	}
	if key := FormatPromptCacheKey(ModelTier2Spark, string(BundleWorkspace)); key != "duit_spark_workspace_v6" {
		t.Fatalf("unexpected v6 cache key: %q", key)
	}
}

func TestV6_PersonaAndNowBucket(t *testing.T) {
	// Ensure static system prompt keeps chief-of-staff tone rules (no bro/broski/dude, <=1 emoji, password portal rule)
	lowerPrompt := strings.ToLower(DefaultDuitSystemPrompt)
	for _, banned := range []string{"broski", "\"bro\"", "dude"} {
		// Check banned filler phrases aren't taught in examples (except inside an explicit "Avoid ..." prohibition rule)
		if idx := strings.Index(lowerPrompt, banned); idx >= 0 {
			snippet := lowerPrompt[max(0, idx-65):min(len(lowerPrompt), idx+35)]
			if !strings.Contains(snippet, "never") && !strings.Contains(snippet, "no ") && !strings.Contains(snippet, "avoid") {
				t.Fatalf("DefaultDuitSystemPrompt must not model %s tone: %q", banned, snippet)
			}
		}
	}
	if !strings.Contains(DefaultDuitSystemPrompt, "open_portal_browser") || !strings.Contains(DefaultDuitSystemPrompt, "now_bucket") {
		t.Fatalf("expected DefaultDuitSystemPrompt to document open_portal_browser and now_bucket rules")
	}
	if !strings.Contains(DefaultDuitSystemPrompt, "Do-it (DUIT)") || !strings.Contains(DefaultDuitSystemPrompt, "NEVER say you are Muse") {
		t.Fatalf("expected DefaultDuitSystemPrompt to enforce Do-it (DUIT) identity")
	}

	ist := time.FixedZone("IST", 5*3600+30*60)
	cases := []struct {
		hour int
		want string
	}{
		{9, "morning"},
		{15, "afternoon"},
		{17, "evening"},
		{23, "night"},
	}
	for _, tc := range cases {
		ts := time.Date(2026, 12, 13, tc.hour, 0, 0, 0, ist)
		if got := ComputeNowBucket(ts, "Asia/Kolkata"); got != tc.want {
			t.Fatalf("hour=%d want=%q got=%q", tc.hour, tc.want, got)
		}
	}

	block := formatUserContextBlock(nil, UserContextExtras{
		UserName:  "Yuvraj",
		NowBucket: "afternoon",
		ISTClock:  "Sun 13 Dec 2026 17:00 IST",
	})
	if !strings.Contains(block, "now_bucket: afternoon") || !strings.Contains(block, "User's Name: Yuvraj") {
		t.Fatalf("expected afternoon bucket and cleaned name in tail context, got:\n%s", block)
	}
}

func TestV6_ReplayScript_LiveUtterances(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	userID := "15550000000"
	_ = st.BootstrapAdminUser(ctx, userID)
	_ = st.UpsertUserProfile(ctx, &store.UserProfile{
		UserID:     userID,
		Name:       "My name is yuvraj", // should sanitize on write/read to "Yuvraj"
		Occupation: "My name is yuvraj", // should be blanked
		BusyHours:  "Don't you know about me 😭",
		Timezone:   "Asia/Kolkata",
	})

	prof, err := st.GetUserProfile(ctx, userID)
	if err != nil || prof == nil || prof.Name != "Yuvraj" || prof.Occupation != "" || prof.BusyHours != "" {
		t.Fatalf("expected sanitized profile Name=Yuvraj with blanked garbage fields, got: %+v err=%v", prof, err)
	}

	// Track requests made to mock Meta API
	var sparkRound atomic.Int32
	var sawToolOutputs atomic.Bool
	var toolErrorSeen atomic.Bool

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		rawBytes, _ := json.Marshal(body)
		bodyStr := string(rawBytes)

		if model == ModelTier1Ember {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"model": model,
				"output": []map[string]interface{}{
					{"type": "message", "content": `{"memories":[],"people":[],"commitments":[]}`},
				},
			})
			return
		}

		// Inspect if previous tool output returned an error during ReAct
		if strings.Contains(bodyStr, "function_call_output") {
			sawToolOutputs.Store(true)
			if strings.Contains(bodyStr, "invalid due_at") || strings.Contains(bodyStr, "RFC3339 format") {
				toolErrorSeen.Store(true)
			}
		}

		step := sparkRound.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch step {
		case 1:
			// Utterance 1: "ola" -> verify profile & now_bucket injected in tail context
			if !strings.Contains(bodyStr, "User's Name: Yuvraj") || !strings.Contains(bodyStr, "now_bucket:") {
				t.Errorf("expected cleaned Name=Yuvraj and now_bucket in request body")
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"model": model,
				"output": []map[string]interface{}{
					{"type": "message", "content": "Hey Yuvraj — what are we tackling right now?"},
				},
			})
		case 2:
			// Utterance 2 (tool call 1, single step): natural due_at "tomorrow 9:00"
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"model": model,
				"output": []map[string]interface{}{
					{
						"type":      "function_call",
						"call_id":   "call_rem_1",
						"name":      "reminders_manage",
						"arguments": `{"action":"create","title":"Call mom about your reports","due_at":"tomorrow 9:00","note":"Ask about test status"}`,
					},
				},
			})
		case 3:
			// Utterance 2 final summary after single successful tool call
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"model": model,
				"output": []map[string]interface{}{
					{"type": "message", "content": "Confirmed reminder: Call mom about your reports for tomorrow at 9:00 AM IST. Want to add anything specific?"},
				},
			})
		case 4:
			// Utterance 3: follow-up "Just the clinic timing things" updates existing reminder cleanly
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"model": model,
				"output": []map[string]interface{}{
					{
						"type":      "function_call",
						"call_id":   "call_rem_2",
						"name":      "reminders_manage",
						"arguments": `{"action":"create_task","title":"Call mom about reports - clinic timing things","due_at":"tomorrow morning"}`,
					},
				},
			})
		case 5:
			// Confirm the tool output returned BOTH "reports" and "clinic timing"
			if !strings.Contains(strings.ToLower(bodyStr), "reports") || !strings.Contains(strings.ToLower(bodyStr), "clinic timing") {
				t.Errorf("expected tool confirmation in ReAct observation to retain both reports & clinic timing: %s", bodyStr)
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"model": model,
				"output": []map[string]interface{}{
					{"type": "message", "content": "Updated your reminder to Call mom about reports - clinic timing things for tomorrow 9:00 AM IST."},
				},
			})
		case 6:
			// Utterance 4: Classroom request -> open_portal_browser
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"model": model,
				"output": []map[string]interface{}{
					{
						"type":      "function_call",
						"call_id":   "call_portal_1",
						"name":      "open_portal_browser",
						"arguments": `{"url":"https://classroom.google.com","goal":"Submit the assignment"}`,
					},
				},
			})
		case 7:
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"model": model,
				"output": []map[string]interface{}{
					{"type": "message", "content": "Opening Google Classroom in the app browser. Sign in directly on your phone — I never see your password. Tell me which assignment it is once you're in."},
				},
			})
		case 8:
			// Same Classroom request on WhatsApp surface (no mobile callback)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"model": model,
				"output": []map[string]interface{}{
					{
						"type":      "function_call",
						"call_id":   "call_portal_2",
						"name":      "open_portal_browser",
						"arguments": `{"url":"https://classroom.google.com","goal":"Submit the assignment"}`,
					},
				},
			})
		default:
			if !strings.Contains(bodyStr, "duitchat") && !strings.Contains(bodyStr, "/app/portal") && !strings.Contains(bodyStr, "WhatsApp") {
				t.Errorf("expected honest deep-link guidance observation on non-app channel, got: %s", bodyStr)
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"model": model,
				"output": []map[string]interface{}{
					{"type": "message", "content": "Open Classroom in the DUIT Android app browser using the link so you can log in safely on your phone."},
				},
			})
		}
	}))
	defer llmSrv.Close()

	bot := NewDefaultBotSession(nil, nil, st)
	bot.SetAdminPhone(userID)
	bot.SetBaseURL("https://example.test")
	bot.SetMetaClient(NewMetaChatClient("test-key", llmSrv.URL))

	// 1. "ola"
	r1, ok1 := bot.ProcessInboundMessage(ctx, userID, "ola")
	if !ok1 || !strings.Contains(r1, "Yuvraj") {
		t.Fatalf("utterance 1 failed: ok=%v reply=%q", ok1, r1)
	}

	// 2. "Remind me tomorrow morning to call mom about my reports" -> 1-step natural due_at
	r2, ok2 := bot.ProcessInboundMessage(ctx, userID, "Remind me tomorrow morning to call mom about my reports")
	if !ok2 || !strings.Contains(strings.ToLower(r2), "reports") {
		t.Fatalf("utterance 2 failed: ok=%v reply=%q", ok2, r2)
	}
	if toolErrorSeen.Load() {
		t.Fatalf("expected ZERO due_at parse errors/retries on natural date")
	}

	// 3. "Just the clinic timing things"
	r3, ok3 := bot.ProcessInboundMessage(ctx, userID, "Just the clinic timing things")
	if !ok3 || !strings.Contains(strings.ToLower(r3), "reports") || !strings.Contains(strings.ToLower(r3), "clinic timing") {
		t.Fatalf("utterance 3 lossless confirmation failed: ok=%v reply=%q", ok3, r3)
	}

	// 4. Mobile surface Classroom request -> emits open_web_portal client action
	var capturedActions []MobileClientAction
	mobCtx := WithMobileClientActionCallback(ctx, func(a MobileClientAction) {
		capturedActions = append(capturedActions, a)
	})
	r4, ok4 := bot.ProcessInboundMessage(mobCtx, userID, "can you submit the assignment on Google Classroom?")
	if !ok4 || len(capturedActions) != 1 || capturedActions[0].Type != "open_web_portal" || capturedActions[0].URL != "https://classroom.google.com" {
		t.Fatalf("expected open_web_portal client action on mobile channel, ok=%v reply=%q actions=%+v", ok4, r4, capturedActions)
	}

	// 5. WhatsApp surface Classroom request -> zero client actions emitted, honest deep link observation
	r5, ok5 := bot.ProcessInboundMessage(ctx, userID, "open Google Classroom")
	if !ok5 || len(capturedActions) != 1 {
		t.Fatalf("expected WhatsApp fallback without emitting mobile client action, ok=%v reply=%q", ok5, r5)
	}

	// 6. Password offer -> ShouldSkipExtraction skips storage completely
	if !ShouldSkipExtraction("I can give you my password for classroom") {
		t.Fatalf("expected password offer to skip memory extraction")
	}
	if !ShouldSkipExtraction("here is my otp 123456") {
		t.Fatalf("expected OTP offer to skip memory extraction")
	}
	if !sawToolOutputs.Load() {
		t.Fatalf("expected tool outputs during replay")
	}
}

func TestV6_NoDuplicateCommitments_StopPortal_AndForgetPath(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	userID := "15550000000"
	_ = st.BootstrapAdminUser(ctx, userID)

	// 1. Scheduled job system prompts must skip memory extraction.
	if !ShouldSkipExtraction("[SCHEDULED AGENT JOB]\nJob ID: job_1\nTitle: Quote") {
		t.Fatalf("expected scheduled agent job prompt to skip memory extraction")
	}

	// 2. When explicit stop phrase is used, open_portal_browser must NOT emit open_web_portal.
	var stopCalled int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stopCalled++
		w.Header().Set("Content-Type", "application/json")
		if stopCalled == 1 {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"model": ModelTier2Spark,
				"output": []map[string]interface{}{
					{
						"type":      "function_call",
						"call_id":   "call_stop_portal",
						"name":      "open_portal_browser",
						"arguments": `{"url":"https://classroom.google.com","goal":"Submit"}`,
					},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"model": ModelTier2Spark,
			"output": []map[string]interface{}{
				{"type": "message", "content": "Got it, stopped — not opening anything."},
			},
		})
	}))
	defer llmSrv.Close()

	bot := NewDefaultBotSession(nil, nil, st)
	bot.SetAdminPhone(userID)
	bot.SetMetaClient(NewMetaChatClient("test-key", llmSrv.URL))

	var captured []MobileClientAction
	mobCtx := WithMobileClientActionCallback(ctx, func(a MobileClientAction) {
		captured = append(captured, a)
	})
	reply, ok := bot.ProcessInboundMessage(mobCtx, userID, "stop nigga")
	if !ok || !strings.Contains(strings.ToLower(reply), "stop") {
		t.Fatalf("unexpected stop reply: ok=%v reply=%q", ok, reply)
	}
	if len(captured) != 0 {
		t.Fatalf("expected ZERO portal launches when user said stop, got %+v", captured)
	}

	// 3. Skip commitments when reminder tool already ran, yet preserve memories/people.
	_ = bot.ApplyExtractedMemoryJSONWithOptions(ctx, userID, "", `{
		"memories":[{"kind":"fact","subject":"dad_reports","content":"Mom needs Dad's report clinic timing","confidence":0.9,"explicit":true,"importance":4}],
		"people":[{"name":"Mom","relation":"mother","context":"Clinic timing","explicit":true}],
		"commitments":[{"subject":"Call mom about reports","due_text":"tomorrow morning","explicit":true}]
	}`, time.Now(), true)
	commsAfterSkip, _ := st.ListCommitments(ctx, userID)
	if len(commsAfterSkip) != 0 {
		t.Fatalf("expected 0 commitments when skipCommitments=true, got %+v", commsAfterSkip)
	}

	// 4. "Done now forget about it" fast-path closes duplicate active commitments + today's task, leaving 2027 future tasks intact.
	now := time.Now().UTC()
	_ = st.CreateCommitment(ctx, &store.Commitment{
		ID: "comm_dup_1", UserID: userID, Summary: "Remind user tomorrow morning to call mom about reports",
		DueAt: now.Add(-15 * time.Minute), NextNagAt: now, NagCount: 1, MaxNags: 2, Status: "OPEN", CreatedAt: now,
	})
	_ = st.CreateCommitment(ctx, &store.Commitment{
		ID: "comm_dup_2", UserID: userID, Summary: "Remind user tomorrow morning at 9 AM to call mom about clinic timing things",
		DueAt: now.Add(-15 * time.Minute), NextNagAt: now, NagCount: 1, MaxNags: 2, Status: "OPEN", CreatedAt: now,
	})
	_ = st.CreateScheduledTask(ctx, &store.ScheduledTask{
		ID: "task_today_mom", UserID: userID, Title: "Call mom about reports",
		DueAt: now.Add(-5 * time.Minute), Status: "PENDING", CreatedAt: now,
	})
	_ = st.CreateScheduledTask(ctx, &store.ScheduledTask{
		ID: "task_future_2027", UserID: userID, Title: "Monthly batch due - notify 5 monthly members",
		DueAt: now.Add(400 * 24 * time.Hour), Status: "PENDING", CreatedAt: now,
	})

	forgetReply, handledForget := bot.ProcessInboundMessage(ctx, userID, "Done now forget about it")
	if !handledForget || !strings.Contains(strings.ToLower(forgetReply), "cleared") {
		t.Fatalf("expected fast-path forget confirmation, got handled=%v reply=%q", handledForget, forgetReply)
	}
	remComms, _ := st.ListCommitments(ctx, userID)
	if len(remComms) != 0 {
		t.Fatalf("expected all duplicate nudged commitments closed, remaining: %+v", remComms)
	}
	remTasks, _ := st.ListScheduledTasks(ctx, userID)
	if len(remTasks) != 1 || remTasks[0].ID != "task_future_2027" {
		t.Fatalf("expected only future 2027 task remaining PENDING, got: %+v", remTasks)
	}
}
