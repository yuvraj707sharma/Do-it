package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
)

func tinyPNGPayload(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 12, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 12; x++ {
			img.Set(x, y, color.RGBA{R: 35, G: 110, B: 230, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png encode failed: %v", err)
	}
	return buf.Bytes()
}

func TestLinkedInPublish_ImageURLDownloadAndUpload(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	vault, _ := sentinel.NewVault(make([]byte, 32))
	vault.SetStore(st)
	_ = vault.StoreOAuthToken(ctx, "u1", "linkedin", &sentinel.OAuthTokenData{AccessToken: "li-tok"})

	pngBytes := tinyPNGPayload(t)
	var uploadedImage bool
	var postedMediaURN string

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/media/photo.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case r.URL.Path == "/v2/userinfo":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sub":"member123","name":"Yuvraj Sharma","email":"yuvraj@example.com"}`))
		case r.URL.Path == "/rest/images" && r.URL.Query().Get("action") == "initializeUpload":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"value":{"uploadUrl":"` + srv.URL + `/upload-img","image":"urn:li:image:img999"}}`))
		case r.URL.Path == "/upload-img" && r.Method == http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			if len(body) == len(pngBytes) {
				uploadedImage = true
			}
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == "/rest/posts" && r.Method == http.MethodPost:
			var postReq map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&postReq)
			if content, ok := postReq["content"].(map[string]interface{}); ok {
				if med, ok := content["media"].(map[string]interface{}); ok {
					postedMediaURN, _ = med["id"].(string)
				}
			}
			w.Header().Set("X-RestLi-Id", "urn:li:share:post_img_777")
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mgr := NewToolManager(vault)
	mgr.SetStore(st)
	mgr.SetHTTPClient(srv.Client())
	mgr.SetBaseURLOverride("linkedin", srv.URL)

	res, err := mgr.ExecuteAction(ctx, "u1", "post_linkedin_update", map[string]interface{}{
		"text":      "AI infrastructure lesson from deploying on 2GB RAM.\n\nDetails: https://example.test\n\n#AI #Engineering",
		"image_url": srv.URL + "/media/photo.png",
	})
	if err != nil {
		t.Fatalf("post_linkedin_update with image_url failed: %v", err)
	}
	if !uploadedImage || postedMediaURN != "urn:li:image:img999" {
		t.Fatalf("expected image downloaded and uploaded to LinkedIn, uploaded=%v urn=%q", uploadedImage, postedMediaURN)
	}
	if !strings.Contains(res, "https://www.linkedin.com/feed/update/urn:li:share:post_img_777/") {
		t.Fatalf("expected verified post URL, got %q", res)
	}
}

func TestCollectOnboardingSnapshot_GoogleAndLinkedIn(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	vault, _ := sentinel.NewVault(make([]byte, 32))
	vault.SetStore(st)
	_ = vault.StoreOAuthToken(ctx, "u1", "google", &sentinel.OAuthTokenData{AccessToken: "g-tok"})
	_ = vault.StoreOAuthToken(ctx, "u1", "linkedin", &sentinel.OAuthTokenData{AccessToken: "l-tok"})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/drive/files"):
			_, _ = w.Write([]byte(`{"files":[{"id":"f1","name":"Investor Pitch Q1.pdf","mimeType":"application/pdf","modifiedTime":"2026-12-07T10:00:00Z"}]}`))
		case strings.HasPrefix(r.URL.Path, "/calendar/calendars/primary/events"):
			_, _ = w.Write([]byte(`{"items":[{"summary":"Investor Sync","start":{"dateTime":"2026-12-08T11:00:00+05:30"}}]}`))
		case strings.HasPrefix(r.URL.Path, "/gmail/gmail/v1/users/me/messages") && r.URL.Path == "/gmail/gmail/v1/users/me/messages":
			_, _ = w.Write([]byte(`{"messages":[{"id":"m1"}]}`))
		case strings.HasPrefix(r.URL.Path, "/gmail/gmail/v1/users/me/messages/m1"):
			_, _ = w.Write([]byte(`{"id":"m1","snippet":"Confirming tomorrow call","payload":{"headers":[{"name":"Subject","value":"Seed Round Call"},{"name":"From","value":"vc@fund.com"}]}}`))
		case strings.HasPrefix(r.URL.Path, "/tasks/users/@me/lists"):
			_, _ = w.Write([]byte(`{"items":[{"id":"@default","title":"My Tasks"}]}`))
		case strings.HasPrefix(r.URL.Path, "/tasks/lists/@default/tasks"):
			_, _ = w.Write([]byte(`{"items":[{"id":"t1","title":"Send updated deck","status":"needsAction"}]}`))
		case r.URL.Path == "/linkedin/v2/userinfo":
			_, _ = w.Write([]byte(`{"sub":"m123","name":"Yuvraj Sharma","email":"yuvraj@example.com"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	mgr := NewToolManager(vault)
	mgr.SetStore(st)
	mgr.SetHTTPClient(srv.Client())
	mgr.SetBaseURLOverrides(map[string]string{
		"drive":    srv.URL + "/drive",
		"calendar": srv.URL + "/calendar",
		"gmail":    srv.URL + "/gmail",
		"tasks":    srv.URL + "/tasks",
		"linkedin": srv.URL + "/linkedin",
	})

	gSnap := mgr.CollectOnboardingSnapshot(ctx, "u1", "google")
	if !strings.Contains(gSnap, "Investor Pitch Q1.pdf") || !strings.Contains(gSnap, "Investor Sync") || !strings.Contains(gSnap, "Seed Round Call") || !strings.Contains(gSnap, "Send updated deck") {
		t.Fatalf("expected full Google onboarding snapshot, got:\n%s", gSnap)
	}

	liSnap := mgr.CollectOnboardingSnapshot(ctx, "u1", "linkedin")
	if !strings.Contains(liSnap, "Yuvraj Sharma") {
		t.Fatalf("expected LinkedIn profile in onboarding snapshot, got:\n%s", liSnap)
	}
}
