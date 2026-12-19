package session

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
	"duit.company/relay/internal/tools"
)

func TestAutopilotLinkedInJob_GatedAtSetupThenPublishesWithImageWithoutPrompt(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	userPhone := "15550000000"
	st.SetPrimaryPhone(userPhone)
	_ = st.BootstrapAdminUser(ctx, userPhone)

	vault, _ := sentinel.NewVault(make([]byte, 32))
	vault.SetStore(st)
	_ = vault.StoreOAuthToken(ctx, userPhone, "linkedin", &sentinel.OAuthTokenData{AccessToken: "li-tok"})

	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 10, G: 120, B: 220, A: 255})
	_ = png.Encode(&pngBuf, img)
	validPNG := pngBuf.Bytes()

	var postedLinkedInText string
	var postedLinkedInMedia string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/img/ai.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(validPNG)
		case r.URL.Path == "/v2/userinfo":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sub":"sub1","name":"Yuvraj Sharma"}`))
		case r.URL.Path == "/rest/images":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"value":{"uploadUrl":"` + srv.URL + `/put-img","image":"urn:li:image:auto77"}}`))
		case r.URL.Path == "/put-img":
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == "/rest/posts" && r.Method == http.MethodPost:
			var req map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&req)
			postedLinkedInText, _ = req["commentary"].(string)
			if c, ok := req["content"].(map[string]interface{}); ok {
				if m, ok := c["media"].(map[string]interface{}); ok {
					postedLinkedInMedia, _ = m["id"].(string)
				}
			}
			w.Header().Set("X-RestLi-Id", "urn:li:share:autopilot888")
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	llmCalls := 0
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		llmCalls++
		raw, _ := json.Marshal(body)
		w.Header().Set("Content-Type", "application/json")

		// Scheduled autopilot job run -> calls post_linkedin_update with image_url directly
		if strings.Contains(string(raw), "[SCHEDULED AGENT JOB]") {
			if strings.Contains(string(raw), "urn:li:share:autopilot888") {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"model":  "muse-spark-1.3",
					"output": []map[string]interface{}{{"type": "message", "content": "Published today's AI LinkedIn post: https://www.linkedin.com/feed/update/urn:li:share:autopilot888/"}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"model": "muse-spark-1.3",
				"output": []map[string]interface{}{
					{
						"type":    "function_call",
						"call_id": "call_li_auto",
						"name":    "post_linkedin_update",
						"arguments": `{
							"text": "Why reliable AI agents need network-resilient runtimes.\n\nRead more: https://example.test\n\n#AIAgents #Startups",
							"image_url": "` + srv.URL + `/img/ai.png"
						}`,
					},
				},
			})
			return
		}

		// User setup turn -> schedules jobs_manage with auto_execute: true
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"model": "muse-spark-1.3",
			"output": []map[string]interface{}{
				{
					"type":      "function_call",
					"call_id":   "call_job_auto",
					"name":      "jobs_manage",
					"arguments": `{"action":"create","title":"Daily LinkedIn AI Post","instruction":"Research AI startup trends, find relevant image, publish post with links","repeat_rule":"daily","auto_execute":true}`,
				},
			},
		})
	}))
	defer llmSrv.Close()

	bot := NewDefaultBotSession(nil, nil, st)
	bot.SetAdminPhone(userPhone)
	bot.SetVault(vault)
	bot.SetMetaClient(NewMetaChatClient("test-key", llmSrv.URL))
	mgr := tools.NewToolManager(vault)
	mgr.SetStore(st)
	mgr.SetHTTPClient(srv.Client())
	mgr.SetBaseURLOverride("linkedin", srv.URL)
	bot.tools = mgr

	var sentMu sync.Mutex
	var sentMsgs []string
	bot.outboundHook = func(_, text string) {
		sentMu.Lock()
		sentMsgs = append(sentMsgs, text)
		sentMu.Unlock()
	}

	// 1. Asking to automate LinkedIn daily MUST require 1 upfront Sentinel confirmation card
	card, handled := bot.ProcessInboundMessage(ctx, userPhone, "Automate my LinkedIn daily at 9 AM with a relevant photo and links")
	if !handled || !strings.Contains(card, "Ready to enable autopilot automation:") {
		t.Fatalf("expected upfront autopilot confirmation card, got:\n%s", card)
	}

	// 2. Confirm "yes" once -> creates DB job with ConfirmWrites = false
	confirmReply, handled := bot.ProcessInboundMessage(ctx, userPhone, "yes")
	if !handled || !strings.Contains(confirmReply, "Autopilot enabled") {
		t.Fatalf("expected autopilot enabled confirmation, got: %s", confirmReply)
	}
	jobs, err := st.ListAgentJobs(ctx, userPhone)
	if err != nil || len(jobs) != 1 || jobs[0].ConfirmWrites {
		t.Fatalf("expected persisted job with ConfirmWrites=false, got err=%v jobs=%+v", err, jobs)
	}

	// 3. Running that autopilot job publishes directly with the downloaded image without blocking on yes/no card
	runReply, err := bot.RunScheduledAgentJob(ctx, userPhone, jobs[0].ID, jobs[0].Title, jobs[0].Instruction)
	if err != nil {
		t.Fatalf("RunScheduledAgentJob autopilot failed: %v", err)
	}
	if !strings.Contains(runReply, "urn:li:share:autopilot888") {
		t.Fatalf("expected published post URL from autopilot run, got: %s", runReply)
	}
	if postedLinkedInMedia != "urn:li:image:auto77" || !strings.Contains(postedLinkedInText, "https://example.test") {
		t.Fatalf("expected image+link posted on LinkedIn, media=%q text=%q", postedLinkedInMedia, postedLinkedInText)
	}

	// 4. Verify OnUserOAuthConnected proactively inspects workspace & sends check-in question
	bot.OnUserOAuthConnected(userPhone, "linkedin")
	sentMu.Lock()
	defer sentMu.Unlock()
	if len(sentMsgs) < 2 {
		t.Fatalf("expected proactive onboarding message sent on WhatsApp, got msgs=%+v", sentMsgs)
	}
}
