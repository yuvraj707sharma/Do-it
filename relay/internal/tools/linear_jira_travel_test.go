package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
)

func TestLinearConnector_ReadCreateUpdateAndComment(t *testing.T) {
	ctx := context.Background()
	vault, _ := sentinel.NewVault(make([]byte, 32))
	st := store.NewInMemoryStore()
	vault.SetStore(st)
	_ = vault.StoreOAuthToken(ctx, "u1", "linear", &sentinel.OAuthTokenData{AccessToken: "lin-tok"})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer lin-tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			Query     string                 `json:"query"`
			Variables map[string]interface{} `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(req.Query, "teams(first:"):
			_, _ = w.Write([]byte(`{"data":{"teams":{"nodes":[{"id":"team-uuid-1","key":"ENG","name":"Engineering","states":{"nodes":[{"id":"st-todo","name":"Todo","type":"unstarted"},{"id":"st-done","name":"Done","type":"completed"}]}}]}}}`))
		case strings.Contains(req.Query, "searchIssues"):
			_, _ = w.Write([]byte(`{"data":{"searchIssues":{"nodes":[{"id":"iss-1","identifier":"ENG-42","title":"Fix DNS switch recovery","url":"https://linear.app/duit/issue/ENG-42","priority":1,"state":{"name":"In Progress"},"assignee":{"name":"Yuvraj"},"team":{"key":"ENG"}}]}}}`))
		case strings.Contains(req.Query, "issueCreate"):
			_, _ = w.Write([]byte(`{"data":{"issueCreate":{"success":true,"issue":{"id":"iss-2","identifier":"ENG-99","title":"Add Jira sync","url":"https://linear.app/duit/issue/ENG-99"}}}}`))
		case strings.Contains(req.Query, "issue(id:") && strings.Contains(req.Query, "team { states"):
			_, _ = w.Write([]byte(`{"data":{"issue":{"id":"iss-uuid-42","team":{"states":{"nodes":[{"id":"st-todo","name":"Todo"},{"id":"st-done","name":"Done"}]}}}}}`))
		case strings.Contains(req.Query, "issueUpdate"):
			_, _ = w.Write([]byte(`{"data":{"issueUpdate":{"success":true,"issue":{"identifier":"ENG-42","title":"Fix DNS switch recovery","url":"https://linear.app/duit/issue/ENG-42","state":{"name":"Done"}}}}}`))
		case strings.Contains(req.Query, "commentCreate"):
			_, _ = w.Write([]byte(`{"data":{"commentCreate":{"success":true,"comment":{"url":"https://linear.app/duit/issue/ENG-42#comment-1"}}}}`))
		default:
			http.Error(w, "unexpected query: "+req.Query, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	mgr := NewToolManager(vault)
	mgr.SetStore(st)
	mgr.SetHTTPClient(srv.Client())
	mgr.SetBaseURLOverride("linear", srv.URL)

	res, err := mgr.ExecuteAction(ctx, "u1", "linear_action", map[string]interface{}{"action": "search_issues", "query": "DNS"})
	if err != nil || !strings.Contains(res, "ENG-42") || !strings.Contains(res, "Yuvraj") {
		t.Fatalf("linear search failed: res=%q err=%v", res, err)
	}

	created, err := mgr.ExecuteAction(ctx, "u1", "linear_action", map[string]interface{}{"action": "create_issue", "team": "ENG", "title": "Add Jira sync"})
	if err != nil || !strings.Contains(created, "ENG-99") {
		t.Fatalf("linear create failed: res=%q err=%v", created, err)
	}

	updated, err := mgr.ExecuteAction(ctx, "u1", "linear_action", map[string]interface{}{"action": "update_issue", "issue_id": "ENG-42", "status": "Done"})
	if err != nil || !strings.Contains(updated, "[Done]") {
		t.Fatalf("linear update failed: res=%q err=%v", updated, err)
	}

	commented, err := mgr.ExecuteAction(ctx, "u1", "linear_action", map[string]interface{}{"action": "add_comment", "issue_id": "ENG-42", "body": "Shipped cleanly"})
	if err != nil || !strings.Contains(commented, "comment-1") {
		t.Fatalf("linear comment failed: res=%q err=%v", commented, err)
	}
}

func TestJiraConnector_AccessibleResourcesSearchCreateAndTransition(t *testing.T) {
	ctx := context.Background()
	vault, _ := sentinel.NewVault(make([]byte, 32))
	st := store.NewInMemoryStore()
	vault.SetStore(st)
	_ = vault.StoreOAuthToken(ctx, "u1", "jira", &sentinel.OAuthTokenData{AccessToken: "jira-tok"})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer jira-tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/oauth/token/accessible-resources":
			_, _ = w.Write([]byte(`[{"id":"cloud-123","name":"DUIT Org","url":"https://duit.atlassian.net"}]`))
		case r.URL.Path == "/ex/jira/cloud-123/rest/api/3/search/jql":
			_, _ = w.Write([]byte(`{"issues":[{"key":"DUIT-7","fields":{"summary":"Ship WhatsApp ticket planner","status":{"name":"In Progress"},"assignee":{"displayName":"Yuvraj Sharma"}}}]}`))
		case r.URL.Path == "/ex/jira/cloud-123/rest/api/3/issue" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"key":"DUIT-8"}`))
		case r.URL.Path == "/ex/jira/cloud-123/rest/api/3/issue/DUIT-7/transitions" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"transitions":[{"id":"31","name":"Done","to":{"name":"Done"}}]}`))
		case r.URL.Path == "/ex/jira/cloud-123/rest/api/3/issue/DUIT-7/transitions" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected jira request: "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mgr := NewToolManager(vault)
	mgr.SetHTTPClient(srv.Client())
	mgr.SetBaseURLOverride("jira", srv.URL)

	listRes, err := mgr.ExecuteAction(ctx, "u1", "jira_action", map[string]interface{}{"action": "search_issues", "query": "WhatsApp"})
	if err != nil || !strings.Contains(listRes, "DUIT-7") || !strings.Contains(listRes, "https://duit.atlassian.net/browse/DUIT-7") {
		t.Fatalf("jira search failed: res=%q err=%v", listRes, err)
	}

	createRes, err := mgr.ExecuteAction(ctx, "u1", "jira_action", map[string]interface{}{"action": "create_issue", "project_key": "DUIT", "summary": "Verify Live DNS"})
	if err != nil || !strings.Contains(createRes, "DUIT-8") {
		t.Fatalf("jira create failed: res=%q err=%v", createRes, err)
	}

	trRes, err := mgr.ExecuteAction(ctx, "u1", "jira_action", map[string]interface{}{"action": "transition_issue", "issue_key": "DUIT-7", "status": "Done"})
	if err != nil || !strings.Contains(trRes, "Transitioned Jira issue DUIT-7 to Done") {
		t.Fatalf("jira transition failed: res=%q err=%v", trRes, err)
	}
}

func TestTravelService_AmadeusFlightsHotelsAndDuffelHold(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()

	amadeusSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/security/oauth2/token":
			_, _ = w.Write([]byte(`{"access_token":"ama-tok","expires_in":1800}`))
		case "/v1/reference-data/locations":
			kw := strings.ToLower(r.URL.Query().Get("keyword"))
			if strings.Contains(kw, "jaipur") {
				_, _ = w.Write([]byte(`{"data":[{"name":"JAIPUR","subType":"CITY","iataCode":"JAI","address":{"cityName":"Jaipur","countryName":"India"}}]}`))
			} else {
				_, _ = w.Write([]byte(`{"data":[{"name":"BENGALURU","subType":"CITY","iataCode":"BLR","address":{"cityName":"Bengaluru","countryName":"India"}}]}`))
			}
		case "/v2/shopping/flight-offers":
			_, _ = w.Write([]byte(`{"data":[{"id":"1","price":{"currency":"INR","total":"4850.00"},"itineraries":[{"duration":"PT2H35M","segments":[{"carrierCode":"6E","number":"512","departure":{"iataCode":"JAI","at":"2026-12-15T08:15:00"},"arrival":{"iataCode":"BLR","at":"2026-12-15T10:50:00"}}]}]}]}`))
		case "/v1/reference-data/locations/hotels/by-city":
			_, _ = w.Write([]byte(`{"data":[{"hotelId":"HOTEL1","name":"Taj Bengaluru"}]}`))
		case "/v3/shopping/hotel-offers":
			_, _ = w.Write([]byte(`{"data":[{"hotel":{"name":"Taj Bengaluru"},"offers":[{"price":{"currency":"INR","total":"11200.00"}}]}]}`))
		default:
			http.Error(w, "unexpected amadeus path: "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer amadeusSrv.Close()

	mgr := NewToolManager(nil)
	mgr.SetStore(st)
	mgr.SetHTTPClient(amadeusSrv.Client())
	mgr.SetTravelCredentials("cid", "csec", amadeusSrv.URL, "", "")

	flights, err := mgr.ExecuteAction(ctx, "u1", "travel_action", map[string]interface{}{
		"action":         "search_flights",
		"origin":         "Jaipur",
		"destination":    "Bengaluru",
		"departure_date": "2026-12-15",
	})
	if err != nil || !strings.Contains(flights, "INR 4850.00") || !strings.Contains(flights, "6E512") || !strings.Contains(flights, "JAI") || !strings.Contains(flights, "BLR") {
		t.Fatalf("expected live Amadeus flight result, got res=%q err=%v", flights, err)
	}

	hotels, err := mgr.ExecuteAction(ctx, "u1", "travel_action", map[string]interface{}{
		"action":    "search_hotels",
		"city":      "Bengaluru",
		"check_in":  "2026-12-15",
		"check_out": "2026-12-17",
	})
	if err != nil || !strings.Contains(hotels, "Taj Bengaluru") || !strings.Contains(hotels, "INR 11200.00") {
		t.Fatalf("expected live Amadeus hotel result, got res=%q err=%v", hotels, err)
	}

	// Test Duffel hold booking + itinerary persistence
	duffelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/air/orders" && r.Method == http.MethodPost {
			_, _ = w.Write([]byte(`{"data":{"id":"ord_123","booking_reference":"XYZ987","payment_status":{"price_guarantee_expires_at":"2026-12-14T18:00:00Z"}}}`))
			return
		}
		http.Error(w, "unexpected duffel path", http.StatusNotFound)
	}))
	defer duffelSrv.Close()

	mgr.SetHTTPClient(duffelSrv.Client())
	mgr.SetTravelCredentials("", "", "", "duf-tok", "")
	mgr.SetBaseURLOverride("duffel", duffelSrv.URL)

	booked, err := mgr.ExecuteAction(ctx, "u1", "travel_action", map[string]interface{}{
		"action":               "prepare_booking",
		"origin":               "JAI",
		"destination":          "BLR",
		"departure_date":       "2026-12-15",
		"offer_id":             "off_1",
		"price":                "INR 4850",
		"passenger_first_name": "Yuvraj",
		"passenger_last_name":  "Sharma",
		"passenger_email":      "yuvraj@example.com",
	})
	if err != nil || !strings.Contains(booked, "PNR XYZ987") || !strings.Contains(booked, "ord_123") {
		t.Fatalf("expected Duffel hold + itinerary output, got res=%q err=%v", booked, err)
	}

	trips, err := mgr.ExecuteAction(ctx, "u1", "travel_action", map[string]interface{}{"action": "list_itineraries"})
	if err != nil || !strings.Contains(trips, "Trip JAI -> BLR") {
		t.Fatalf("expected saved trip itinerary, got res=%q err=%v", trips, err)
	}

	// Unconfigured travel service must never fabricate prices
	mgrUnconf := NewToolManager(nil)
	unconfRes, err := mgrUnconf.ExecuteAction(ctx, "u1", "travel_action", map[string]interface{}{
		"action":         "search_flights",
		"origin":         "DEL",
		"destination":    "BLR",
		"departure_date": "2026-12-20",
	})
	if err != nil || !strings.Contains(unconfRes, "not configured yet") || !strings.Contains(unconfRes, "google.com/travel/flights") {
		t.Fatalf("expected honest unconfigured fallback with Google Flights search link, got %q (err=%v)", unconfRes, err)
	}
}
