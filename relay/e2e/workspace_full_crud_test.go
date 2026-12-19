package e2e

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"duit.company/relay/internal/daemon"
	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/store"
	"duit.company/relay/internal/tools"
)

type recordedAPICall struct {
	Method string
	Path   string
	Query  string
	Body   string
}

type statefulGoogleMock struct {
	mu           sync.Mutex
	calls        []recordedAPICall
	emails       map[string]map[string]interface{}
	events       map[string]map[string]interface{}
	files        map[string]map[string]interface{}
	fileContents map[string]string
	docs         map[string]map[string]interface{}
	sheets       map[string][][]interface{}
	slides       map[string][]map[string]string
	forms        map[string]map[string]interface{}
	formResps    map[string][]map[string]interface{}
	tasks        map[string]map[string]interface{}
	seq          int
}

func newStatefulGoogleMock() *statefulGoogleMock {
	return &statefulGoogleMock{
		emails: map[string]map[string]interface{}{
			"msg-101": {
				"id":       "msg-101",
				"threadId": "thr-101",
				"snippet":  "Can we move our architecture sync to Thursday?",
				"headers": map[string]string{
					"From":       "Tushar <tushar@example.org>",
					"Subject":    "Architecture Sync",
					"Date":       "Thu, 03 Dec 2026 10:00:00 +0530",
					"Message-ID": "<orig-101@example.org>",
				},
			},
		},
		events:       make(map[string]map[string]interface{}),
		files:        make(map[string]map[string]interface{}),
		fileContents: make(map[string]string),
		docs:         make(map[string]map[string]interface{}),
		sheets:       make(map[string][][]interface{}),
		slides:       make(map[string][]map[string]string),
		forms:        make(map[string]map[string]interface{}),
		formResps:    make(map[string][]map[string]interface{}),
		tasks:        make(map[string]map[string]interface{}),
	}
}

func (m *statefulGoogleMock) nextID(prefix string) string {
	m.seq++
	return fmt.Sprintf("%s-%d", prefix, m.seq)
}

func (m *statefulGoogleMock) record(r *http.Request) string {
	b, _ := io.ReadAll(r.Body)
	body := string(b)
	m.mu.Lock()
	m.calls = append(m.calls, recordedAPICall{
		Method: r.Method,
		Path:   r.URL.Path,
		Query:  r.URL.RawQuery,
		Body:   body,
	})
	m.mu.Unlock()
	return body
}

func (m *statefulGoogleMock) serveHTTP(w http.ResponseWriter, r *http.Request) {
	body := m.record(r)
	w.Header().Set("Content-Type", "application/json")
	path := r.URL.Path

	m.mu.Lock()
	defer m.mu.Unlock()

	switch {
	// ---------------- GMAIL ----------------
	case strings.HasPrefix(path, "/gmail/v1/users/me/messages"):
		rest := strings.TrimPrefix(path, "/gmail/v1/users/me/messages")
		switch {
		case rest == "" && r.Method == http.MethodGet:
			var list []map[string]string
			for id, em := range m.emails {
				list = append(list, map[string]string{"id": id, "threadId": fmt.Sprintf("%v", em["threadId"])})
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"messages": list})
		case rest == "/send" && r.Method == http.MethodPost:
			id := m.nextID("sent-msg")
			_ = json.NewEncoder(w).Encode(map[string]string{"id": id, "threadId": "thr-101"})
		case strings.HasSuffix(rest, "/trash") && r.Method == http.MethodPost:
			msgID := strings.TrimSuffix(strings.TrimPrefix(rest, "/"), "/trash")
			if em, ok := m.emails[msgID]; ok {
				em["trashed"] = true
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": msgID, "labelIds": []string{"TRASH"}})
		case strings.HasSuffix(rest, "/untrash") && r.Method == http.MethodPost:
			msgID := strings.TrimSuffix(strings.TrimPrefix(rest, "/"), "/untrash")
			if em, ok := m.emails[msgID]; ok {
				em["trashed"] = false
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": msgID, "labelIds": []string{"INBOX"}})
		case strings.HasSuffix(rest, "/modify") && r.Method == http.MethodPost:
			msgID := strings.TrimSuffix(strings.TrimPrefix(rest, "/"), "/modify")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": msgID, "ok": true})
		default:
			msgID := strings.TrimPrefix(rest, "/")
			em, ok := m.emails[msgID]
			if !ok {
				http.NotFound(w, r)
				return
			}
			hdrMap := em["headers"].(map[string]string)
			var headers []map[string]string
			for k, v := range hdrMap {
				headers = append(headers, map[string]string{"name": k, "value": v})
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"id":       msgID,
				"threadId": em["threadId"],
				"snippet":  em["snippet"],
				"payload":  map[string]interface{}{"headers": headers},
			})
		}

	// ---------------- CALENDAR ----------------
	case strings.HasPrefix(path, "/cal/calendars/primary/events"):
		rest := strings.TrimPrefix(path, "/cal/calendars/primary/events")
		if rest == "" && r.Method == http.MethodGet {
			var items []map[string]interface{}
			for _, ev := range m.events {
				items = append(items, ev)
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"items": items})
			return
		}
		if rest == "" && r.Method == http.MethodPost {
			var payload map[string]interface{}
			_ = json.Unmarshal([]byte(body), &payload)
			id := m.nextID("cal-ev")
			payload["id"] = id
			payload["htmlLink"] = "https://calendar.google.com/calendar/event?eid=" + id
			payload["updated"] = time.Now().UTC().Format(time.RFC3339)
			m.events[id] = payload
			_ = json.NewEncoder(w).Encode(payload)
			return
		}
		evID := strings.TrimPrefix(rest, "/")
		ev, ok := m.events[evID]
		if !ok {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(ev)
		case http.MethodPatch:
			var patch map[string]interface{}
			_ = json.Unmarshal([]byte(body), &patch)
			for k, v := range patch {
				ev[k] = v
			}
			ev["updated"] = time.Now().UTC().Format(time.RFC3339)
			_ = json.NewEncoder(w).Encode(ev)
		case http.MethodDelete:
			delete(m.events, evID)
			w.WriteHeader(http.StatusNoContent)
		}

	// ---------------- DRIVE ----------------
	case strings.HasPrefix(path, "/drive/files"):
		rest := strings.TrimPrefix(path, "/drive/files")
		if rest == "" && r.Method == http.MethodGet {
			var files []map[string]interface{}
			q := r.URL.Query().Get("q")
			for _, f := range m.files {
				if strings.Contains(q, "modifiedTime >") || q == "" || strings.Contains(strings.ToLower(fmt.Sprintf("%v", f["name"])), strings.ToLower(extractQuotedQueryName(q))) || strings.Contains(q, "in parents") {
					files = append(files, f)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"files": files})
			return
		}
		if rest == "" && r.Method == http.MethodPost {
			id := m.nextID("drv-file")
			name := "Uploaded File"
			mimeType := "text/plain"
			if strings.Contains(r.Header.Get("Content-Type"), "multipart/related") {
				// Extract metadata JSON and body part cleanly for test verification
				if start := strings.Index(body, "{"); start != -1 {
					if end := strings.Index(body[start:], "}"); end != -1 {
						var meta map[string]interface{}
						if json.Unmarshal([]byte(body[start:start+end+1]), &meta) == nil {
							if n, ok := meta["name"].(string); ok && n != "" {
								name = n
							}
							if mt, ok := meta["mimeType"].(string); ok && mt != "" {
								mimeType = mt
							}
						}
					}
				}
				m.fileContents[id] = "Sample uploaded Drive file body content"
			} else {
				var meta map[string]interface{}
				_ = json.Unmarshal([]byte(body), &meta)
				if n, ok := meta["name"].(string); ok && n != "" {
					name = n
				}
				if mt, ok := meta["mimeType"].(string); ok && mt != "" {
					mimeType = mt
				}
			}
			rec := map[string]interface{}{
				"id":           id,
				"name":         name,
				"mimeType":     mimeType,
				"modifiedTime": time.Now().UTC().Format(time.RFC3339),
				"createdTime":  time.Now().UTC().Format(time.RFC3339),
				"webViewLink":  "https://drive.google.com/file/d/" + id + "/view",
			}
			m.files[id] = rec
			_ = json.NewEncoder(w).Encode(rec)
			return
		}
		if strings.HasSuffix(rest, "/permissions") && r.Method == http.MethodPost {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": "perm-1", "role": "reader", "type": "user"})
			return
		}
		fileID := strings.TrimPrefix(rest, "/")
		f, ok := m.files[fileID]
		if !ok {
			// Also allow deleting Docs/Sheets/Slides/Forms via Drive DeleteFile
			delete(m.docs, fileID)
			delete(m.sheets, fileID)
			delete(m.slides, fileID)
			delete(m.forms, fileID)
			if r.Method == http.MethodDelete {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("alt") == "media" && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", fmt.Sprintf("%v", f["mimeType"]))
			_, _ = w.Write([]byte(m.fileContents[fileID]))
			return
		}
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(f)
		case http.MethodPatch:
			var patch map[string]interface{}
			if body != "" {
				_ = json.Unmarshal([]byte(body), &patch)
				if n, ok := patch["name"].(string); ok && n != "" {
					f["name"] = n
				}
			}
			f["modifiedTime"] = time.Now().UTC().Format(time.RFC3339)
			_ = json.NewEncoder(w).Encode(f)
		case http.MethodDelete:
			delete(m.files, fileID)
			delete(m.fileContents, fileID)
			w.WriteHeader(http.StatusNoContent)
		}

	// ---------------- DOCS ----------------
	case strings.HasPrefix(path, "/docs/documents"):
		rest := strings.TrimPrefix(path, "/docs/documents")
		if rest == "" && r.Method == http.MethodPost {
			var payload map[string]interface{}
			_ = json.Unmarshal([]byte(body), &payload)
			id := m.nextID("doc")
			title, _ := payload["title"].(string)
			m.docs[id] = map[string]interface{}{"documentId": id, "title": title, "content": ""}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"documentId": id, "title": title})
			return
		}
		if strings.HasSuffix(rest, ":batchUpdate") && r.Method == http.MethodPost {
			docID := strings.TrimSuffix(strings.TrimPrefix(rest, "/"), ":batchUpdate")
			doc := m.docs[docID]
			if doc != nil {
				var req struct {
					Requests []map[string]interface{} `json:"requests"`
				}
				_ = json.Unmarshal([]byte(body), &req)
				curr, _ := doc["content"].(string)
				for _, item := range req.Requests {
					if ins, ok := item["insertText"].(map[string]interface{}); ok {
						if txt, ok := ins["text"].(string); ok {
							curr += txt
						}
					}
					if rep, ok := item["replaceAllText"].(map[string]interface{}); ok {
						newTxt, _ := rep["replaceText"].(string)
						if crit, ok := rep["containsText"].(map[string]interface{}); ok {
							oldTxt, _ := crit["text"].(string)
							curr = strings.ReplaceAll(curr, oldTxt, newTxt)
						}
					}
				}
				doc["content"] = curr
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"documentId": docID})
			return
		}
		docID := strings.TrimPrefix(rest, "/")
		doc, ok := m.docs[docID]
		if !ok {
			http.NotFound(w, r)
			return
		}
		content, _ := doc["content"].(string)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"documentId": docID,
			"title":      doc["title"],
			"body": map[string]interface{}{
				"content": []map[string]interface{}{
					{
						"endIndex": 1 + len(content),
						"paragraph": map[string]interface{}{
							"elements": []map[string]interface{}{
								{"textRun": map[string]interface{}{"content": content}},
							},
						},
					},
				},
			},
		})

	// ---------------- SHEETS ----------------
	case strings.HasPrefix(path, "/sheets"):
		rest := strings.TrimPrefix(path, "/sheets")
		if rest == "" && r.Method == http.MethodPost {
			id := m.nextID("sheet")
			var payload map[string]interface{}
			_ = json.Unmarshal([]byte(body), &payload)
			props, _ := payload["properties"].(map[string]interface{})
			title, _ := props["title"].(string)
			m.sheets[id] = [][]interface{}{}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"spreadsheetId":  id,
				"spreadsheetUrl": "https://docs.google.com/spreadsheets/d/" + id + "/edit",
				"properties":     map[string]string{"title": title},
			})
			return
		}
		trimmed := strings.TrimPrefix(rest, "/")
		parts := strings.SplitN(trimmed, "/", 2)
		sheetID := parts[0]
		sub := ""
		if len(parts) > 1 {
			sub = parts[1]
		}
		if strings.HasSuffix(sub, ":clear") && r.Method == http.MethodPost {
			m.sheets[sheetID] = [][]interface{}{}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"spreadsheetId": sheetID, "clearedRange": "Sheet1!A1:B2"})
			return
		}
		if strings.HasSuffix(sub, ":append") && r.Method == http.MethodPost {
			var payload struct {
				Values [][]interface{} `json:"values"`
			}
			_ = json.Unmarshal([]byte(body), &payload)
			m.sheets[sheetID] = append(m.sheets[sheetID], payload.Values...)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"spreadsheetId": sheetID,
				"updates":       map[string]interface{}{"updatedRows": len(payload.Values)},
			})
			return
		}
		if strings.HasPrefix(sub, "values/") && r.Method == http.MethodPut {
			var payload struct {
				Values [][]interface{} `json:"values"`
			}
			_ = json.Unmarshal([]byte(body), &payload)
			m.sheets[sheetID] = payload.Values
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"spreadsheetId": sheetID, "updatedRows": len(payload.Values)})
			return
		}
		if strings.HasPrefix(sub, "values/") && r.Method == http.MethodGet {
			rows := m.sheets[sheetID]
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"values": rows})
			return
		}

	// ---------------- SLIDES ----------------
	case strings.HasPrefix(path, "/slides"):
		rest := strings.TrimPrefix(path, "/slides")
		if rest == "" && r.Method == http.MethodPost {
			var payload map[string]interface{}
			_ = json.Unmarshal([]byte(body), &payload)
			id := m.nextID("pres")
			m.slides[id] = []map[string]string{{"slide": fmt.Sprintf("%v", payload["title"])}}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"presentationId": id, "title": payload["title"]})
			return
		}
		if strings.HasSuffix(rest, ":batchUpdate") && r.Method == http.MethodPost {
			presID := strings.TrimSuffix(strings.TrimPrefix(rest, "/"), ":batchUpdate")
			var req struct {
				Requests []map[string]interface{} `json:"requests"`
			}
			_ = json.Unmarshal([]byte(body), &req)
			for _, rq := range req.Requests {
				if ins, ok := rq["insertText"].(map[string]interface{}); ok {
					txt, _ := ins["text"].(string)
					m.slides[presID] = append(m.slides[presID], map[string]string{"slide": txt})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"presentationId": presID})
			return
		}
		presID := strings.TrimPrefix(rest, "/")
		slidesList, ok := m.slides[presID]
		if !ok {
			http.NotFound(w, r)
			return
		}
		var pageObjs []map[string]interface{}
		for _, s := range slidesList {
			pageObjs = append(pageObjs, map[string]interface{}{
				"pageElements": []map[string]interface{}{
					{
						"shape": map[string]interface{}{
							"text": map[string]interface{}{
								"textElements": []map[string]interface{}{
									{"textRun": map[string]interface{}{"content": s["slide"]}},
								},
							},
						},
					},
				},
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"presentationId": presID,
			"title":          "Deck",
			"slides":         pageObjs,
		})

	// ---------------- FORMS ----------------
	case strings.HasPrefix(path, "/forms"):
		rest := strings.TrimPrefix(path, "/forms")
		if rest == "" && r.Method == http.MethodPost {
			id := m.nextID("form")
			var payload map[string]interface{}
			_ = json.Unmarshal([]byte(body), &payload)
			info, _ := payload["info"].(map[string]interface{})
			title, _ := info["title"].(string)
			m.forms[id] = map[string]interface{}{
				"formId":       id,
				"responderUri": "https://docs.google.com/forms/d/e/" + id + "/viewform",
				"title":        title,
				"items":        []map[string]interface{}{},
			}
			_ = json.NewEncoder(w).Encode(m.forms[id])
			return
		}
		if strings.HasSuffix(rest, ":batchUpdate") && r.Method == http.MethodPost {
			formID := strings.TrimSuffix(strings.TrimPrefix(rest, "/"), ":batchUpdate")
			f := m.forms[formID]
			if f != nil {
				items := f["items"].([]map[string]interface{})
				var req struct {
					Requests []map[string]interface{} `json:"requests"`
				}
				_ = json.Unmarshal([]byte(body), &req)
				for _, rq := range req.Requests {
					if ci, ok := rq["createItem"].(map[string]interface{}); ok {
						if it, ok := ci["item"].(map[string]interface{}); ok {
							items = append(items, map[string]interface{}{"title": it["title"]})
						}
					}
				}
				f["items"] = items
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"form": f})
			return
		}
		if strings.HasSuffix(rest, ":setPublishSettings") && r.Method == http.MethodPost {
			formID := strings.TrimSuffix(strings.TrimPrefix(rest, "/"), ":setPublishSettings")
			f := m.forms[formID]
			if f != nil {
				f["published"] = true
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"responderUri": f["responderUri"]})
			return
		}
		if strings.HasSuffix(rest, "/responses") && r.Method == http.MethodGet {
			formID := strings.TrimSuffix(strings.TrimPrefix(rest, "/"), "/responses")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"responses": m.formResps[formID]})
			return
		}
		formID := strings.TrimPrefix(rest, "/")
		f, ok := m.forms[formID]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"formId":       formID,
			"responderUri": f["responderUri"],
			"info":         map[string]interface{}{"title": f["title"], "description": "Desc"},
			"items":        f["items"],
			"publishSettings": map[string]interface{}{
				"publishState": map[string]interface{}{"isPublished": true, "isAcceptingResponses": true},
			},
		})

	// ---------------- TASKS ----------------
	case strings.HasPrefix(path, "/tasks"):
		rest := strings.TrimPrefix(path, "/tasks")
		if rest == "/lists/@default/tasks" && r.Method == http.MethodGet {
			var items []map[string]interface{}
			for _, tk := range m.tasks {
				items = append(items, tk)
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"items": items})
			return
		}
		if rest == "/lists/@default/tasks" && r.Method == http.MethodPost {
			id := m.nextID("task")
			var payload map[string]interface{}
			_ = json.Unmarshal([]byte(body), &payload)
			payload["id"] = id
			payload["status"] = "needsAction"
			payload["updated"] = time.Now().UTC().Format(time.RFC3339)
			m.tasks[id] = payload
			_ = json.NewEncoder(w).Encode(payload)
			return
		}
		taskID := strings.TrimPrefix(rest, "/lists/@default/tasks/")
		tk, ok := m.tasks[taskID]
		if !ok {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodPatch:
			var patch map[string]interface{}
			_ = json.Unmarshal([]byte(body), &patch)
			for k, v := range patch {
				tk[k] = v
			}
			tk["updated"] = time.Now().UTC().Format(time.RFC3339)
			_ = json.NewEncoder(w).Encode(tk)
		case http.MethodDelete:
			delete(m.tasks, taskID)
			w.WriteHeader(http.StatusNoContent)
		}
	default:
		http.NotFound(w, r)
	}
}

func extractQuotedQueryName(q string) string {
	start := strings.Index(q, "name contains '")
	if start == -1 {
		return ""
	}
	rest := q[start+len("name contains '"):]
	if end := strings.Index(rest, "'"); end != -1 {
		return rest[:end]
	}
	return ""
}

func setupGoogleToolTestManager(t *testing.T, st *store.Store, mock *statefulGoogleMock) (*tools.ToolManager, *sentinel.ConfirmationManager, *sentinel.Vault, *httptest.Server) {
	t.Helper()
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(mock.serveHTTP))
	t.Cleanup(srv.Close)

	vault, err := sentinel.NewVault(make([]byte, 32))
	if err != nil {
		t.Fatalf("vault init: %v", err)
	}
	vault.SetStore(st)
	vault.SetHTTPClient(srv.Client())
	if err := vault.StoreOAuthToken(ctx, testAdminPhone, "google", &sentinel.OAuthTokenData{
		AccessToken:  "valid-test-token",
		RefreshToken: "refresh-token",
		ExpiresAt:    time.Now().Add(time.Hour),
		Scope:        "https://www.googleapis.com/auth/gmail.modify https://www.googleapis.com/auth/drive https://www.googleapis.com/auth/calendar.events https://www.googleapis.com/auth/documents https://www.googleapis.com/auth/spreadsheets https://www.googleapis.com/auth/presentations https://www.googleapis.com/auth/forms.body https://www.googleapis.com/auth/forms.responses.readonly https://www.googleapis.com/auth/tasks",
	}); err != nil {
		t.Fatalf("StoreOAuthToken: %v", err)
	}

	mgr := tools.NewToolManager(vault)
	mgr.SetHTTPClient(srv.Client())
	mgr.SetStore(st)
	mgr.SetBaseURLOverrides(map[string]string{
		"gmail":    srv.URL,
		"calendar": srv.URL + "/cal",
		"drive":    srv.URL + "/drive",
		"docs":     srv.URL + "/docs",
		"sheets":   srv.URL + "/sheets",
		"slides":   srv.URL + "/slides",
		"forms":    srv.URL + "/forms",
		"tasks":    srv.URL + "/tasks",
	})

	cm := sentinel.NewConfirmationManager()
	return mgr, cm, vault, srv
}

func TestGoogleResourceAPIs_FullCRUDVerification(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	mock := newStatefulGoogleMock()
	mgr, cm, _, _ := setupGoogleToolTestManager(t, st, mock)

	runGated := func(tool string, params map[string]interface{}) string {
		t.Helper()
		action, _ := params["action"].(string)
		if sentinel.CategorizeToolAction(tool, action) != sentinel.ActionGatedWrite {
			t.Fatalf("expected tool=%s action=%s to be GATED_WRITE", tool, action)
		}
		pending, card, cErr := cm.CreatePending(testAdminPhone, tool, params)
		if cErr != nil || card == "" {
			t.Fatalf("CreatePending(%s/%s) failed: %v", tool, action, cErr)
		}
		isConf, isYes, code, errNotice := cm.ResolveConfirmation(testAdminPhone, "yes "+pending.ShortCode, "")
		if !isConf || !isYes {
			t.Fatalf("ResolveConfirmation(%s/%s) failed (isConf=%v isYes=%v err=%q)", tool, action, isConf, isYes, errNotice)
		}
		resolved, consumeErr := cm.ConsumeConfirmation(testAdminPhone, code)
		if consumeErr != nil {
			t.Fatalf("ConsumeConfirmation(%s/%s) failed: %v", tool, action, consumeErr)
		}
		out, execErr := mgr.ExecuteAction(ctx, testAdminPhone, resolved.ToolName, resolved.Params)
		if execErr != nil {
			t.Fatalf("ExecuteAction(%s/%s) failed: %v", tool, action, execErr)
		}
		return out
	}

	// 1. GMAIL: Read (with ID & Open link), Send, Reply (thread + headers), Modify (mark_read, archive), Trash
	readOut, err := mgr.ExecuteAction(ctx, testAdminPhone, "read_emails", map[string]interface{}{"limit": float64(5)})
	if err != nil {
		t.Fatalf("read_emails failed: %v", err)
	}
	if !strings.Contains(readOut, "ID: msg-101") || !strings.Contains(readOut, "https://mail.google.com/mail/u/0/#all/msg-101") {
		t.Fatalf("expected message ID and open link in read_emails output, got:\n%s", readOut)
	}
	sendOut := runGated("send_email", map[string]interface{}{"to": "tushar@example.org", "subject": "Hello", "body": "Checking in"})
	if !strings.Contains(sendOut, "sent-msg-") {
		t.Fatalf("unexpected send_email output: %s", sendOut)
	}
	replyOut := runGated("reply_email", map[string]interface{}{"message_id": "msg-101", "body": "Thursday at 4 PM works!"})
	if !strings.Contains(replyOut, "Message ID:") {
		t.Fatalf("unexpected reply_email output: %s", replyOut)
	}
	// Verify reply call preserved threadId + In-Reply-To header
	foundThreadedReply := false
	for _, c := range mock.calls {
		if c.Path == "/gmail/v1/users/me/messages/send" && strings.Contains(c.Body, `"threadId":"thr-101"`) {
			var p struct {
				Raw string `json:"raw"`
			}
			_ = json.Unmarshal([]byte(c.Body), &p)
			rawDec, _ := base64.RawURLEncoding.DecodeString(p.Raw)
			if strings.Contains(string(rawDec), "In-Reply-To: <orig-101@example.org>") {
				foundThreadedReply = true
			}
		}
	}
	if !foundThreadedReply {
		t.Fatalf("expected threaded reply_email payload with threadId and In-Reply-To header")
	}
	modOut := runGated("modify_email", map[string]interface{}{"message_id": "msg-101", "action": "archive"})
	if !strings.Contains(modOut, "archive") {
		t.Fatalf("unexpected modify_email output: %s", modOut)
	}
	assertDeleteBlocked := func(toolName string, args map[string]interface{}) {
		t.Helper()
		_, err := mgr.ExecuteAction(ctx, testAdminPhone, toolName, args)
		if err == nil || !strings.Contains(err.Error(), "disabled by policy") {
			t.Fatalf("expected %s(%v) to be blocked by read/write-only policy, got err=%v", toolName, args["action"], err)
		}
	}
	assertDeleteBlocked("trash_email", map[string]interface{}{"message_id": "msg-101"})

	// 2. CALENDAR: Create (Open link), List (ID + Open link), Update (by match_title), Delete blocked by policy
	calCreate := runGated("create_calendar_event", map[string]interface{}{"title": "Design Review", "start_time": "2026-12-05T15:00:00+05:30"})
	if !strings.Contains(calCreate, "https://calendar.google.com/calendar/event?eid=") {
		t.Fatalf("expected htmlLink in create_calendar_event, got: %s", calCreate)
	}
	calList, err := mgr.ExecuteAction(ctx, testAdminPhone, "list_calendar_events", map[string]interface{}{})
	if err != nil || !strings.Contains(calList, "Design Review") || !strings.Contains(calList, "Open: https://calendar.google.com/") {
		t.Fatalf("unexpected list_calendar_events output: %v | %s", err, calList)
	}
	calUpd := runGated("update_calendar_event", map[string]interface{}{"match_title": "Design Review", "title": "Architecture Review"})
	if !strings.Contains(calUpd, "Architecture Review") {
		t.Fatalf("unexpected update_calendar_event output: %s", calUpd)
	}
	assertDeleteBlocked("delete_calendar_event", map[string]interface{}{"title": "Architecture Review"})

	// 3. DRIVE: Create folder, Upload file, Search (ID + Open link), List folder, Read, Send to chat, Rename, Move, Share, Delete
	fldOut := runGated("drive_action", map[string]interface{}{"action": "create_folder", "name": "Projects"})
	if !strings.Contains(fldOut, "Projects") {
		t.Fatalf("unexpected create_folder output: %s", fldOut)
	}
	upOut := runGated("drive_action", map[string]interface{}{"action": "upload_file", "name": "notes.txt", "content": "Hello Drive"})
	if !strings.Contains(upOut, "drv-file-") {
		t.Fatalf("unexpected upload_file output: %s", upOut)
	}
	drvSearch, err := mgr.ExecuteAction(ctx, testAdminPhone, "drive_action", map[string]interface{}{"action": "search", "query": "notes"})
	if err != nil || !strings.Contains(drvSearch, "Open: https://drive.google.com/file/d/") {
		t.Fatalf("unexpected drive search output: %v | %s", err, drvSearch)
	}
	var uploadedFileID string
	for id, f := range mock.files {
		if f["name"] == "notes.txt" {
			uploadedFileID = id
		}
	}
	if _, err := mgr.ExecuteAction(ctx, testAdminPhone, "drive_action", map[string]interface{}{"action": "list_folder", "folder_id": "root"}); err != nil {
		t.Fatalf("list_folder failed: %v", err)
	}
	drvRead, err := mgr.ExecuteAction(ctx, testAdminPhone, "drive_action", map[string]interface{}{"action": "read_file", "file_id": uploadedFileID})
	if err != nil || !strings.Contains(drvRead, "Sample uploaded Drive file") {
		t.Fatalf("drive read_file failed: %v | %s", err, drvRead)
	}
	drvSend, err := mgr.ExecuteAction(ctx, testAdminPhone, "drive_action", map[string]interface{}{"action": "send_to_chat", "file_id": uploadedFileID})
	if err != nil || !strings.Contains(drvSend, "[DRIVE_FILE:"+uploadedFileID+"]") {
		t.Fatalf("drive send_to_chat failed: %v | %s", err, drvSend)
	}
	renOut := runGated("drive_action", map[string]interface{}{"action": "rename_file", "file_id": uploadedFileID, "new_name": "renamed_notes.txt"})
	if !strings.Contains(renOut, "renamed_notes.txt") {
		t.Fatalf("rename_file failed: %s", renOut)
	}
	runGated("drive_action", map[string]interface{}{"action": "move_file", "file_id": uploadedFileID, "new_folder_id": "drv-file-1"})
	runGated("drive_action", map[string]interface{}{"action": "share_file", "file_id": uploadedFileID, "email": "peer@example.org", "role": "reader"})
	assertDeleteBlocked("drive_action", map[string]interface{}{"action": "delete_file", "file_id": uploadedFileID})

	extractID := func(prefix, s string) string {
		re := regexp.MustCompile(prefix + `-[0-9]+`)
		return re.FindString(s)
	}

	// 4. DOCS: Create, Read, Append, Replace, Delete
	docCreate := runGated("docs_action", map[string]interface{}{"action": "create", "title": "Spec Doc", "text": "Initial draft alpha."})
	docID := extractID("doc", docCreate)
	if docID == "" || !strings.Contains(docCreate, "https://docs.google.com/document/d/"+docID) {
		t.Fatalf("docs create failed: %s", docCreate)
	}
	runGated("docs_action", map[string]interface{}{"action": "append_text", "document_id": docID, "text": " Next section."})
	runGated("docs_action", map[string]interface{}{"action": "replace_text", "document_id": docID, "target": "alpha", "replacement": "beta"})
	docRead, err := mgr.ExecuteAction(ctx, testAdminPhone, "docs_action", map[string]interface{}{"action": "read", "document_id": docID})
	if err != nil || !strings.Contains(docRead, "beta") || !strings.Contains(docRead, "Next section") {
		t.Fatalf("docs read after append/replace unexpected: %v | %s", err, docRead)
	}
	assertDeleteBlocked("docs_action", map[string]interface{}{"action": "delete", "document_id": docID})

	// 5. SHEETS: Create (populated), Read, Write, Append Row/Rows, Clear Range, Delete
	shCreate := runGated("sheets_action", map[string]interface{}{
		"action": "create",
		"title":  "Tracker",
		"values": [][]interface{}{{"Name", "Status"}, {"Acme", "Applied"}},
	})
	sheetID := extractID("sheet", shCreate)
	if sheetID == "" || !strings.Contains(shCreate, "https://docs.google.com/spreadsheets/d/"+sheetID) {
		t.Fatalf("sheets create failed: %s", shCreate)
	}
	runGated("sheets_action", map[string]interface{}{
		"action":         "append_rows",
		"spreadsheet_id": sheetID,
		"values":         [][]interface{}{{"Beta", "Interview"}},
	})
	shRead, err := mgr.ExecuteAction(ctx, testAdminPhone, "sheets_action", map[string]interface{}{
		"action":         "read_range",
		"spreadsheet_id": sheetID,
		"range":          "Sheet1!A1:B5",
	})
	if err != nil || !strings.Contains(shRead, "Beta") {
		t.Fatalf("sheets read_range failed: %v | %s", err, shRead)
	}
	runGated("sheets_action", map[string]interface{}{
		"action":         "write_range",
		"spreadsheet_id": sheetID,
		"range":          "Sheet1!A1:B2",
		"values":         [][]interface{}{{"Company", "Stage"}},
	})
	shClear := runGated("sheets_action", map[string]interface{}{"action": "clear_range", "spreadsheet_id": sheetID, "range": "Sheet1!A1:B2"})
	if !strings.Contains(shClear, "Cleared range") {
		t.Fatalf("sheets clear_range failed: %s", shClear)
	}
	assertDeleteBlocked("sheets_action", map[string]interface{}{"action": "delete", "spreadsheet_id": sheetID})

	// 6. SLIDES: Create, Add Slide, Batch Update, Read, Delete
	slCreate := runGated("slides_action", map[string]interface{}{"action": "create", "title": "Seed Deck"})
	presID := extractID("pres", slCreate)
	if presID == "" || !strings.Contains(slCreate, "https://docs.google.com/presentation/d/"+presID) {
		t.Fatalf("slides create failed: %s", slCreate)
	}
	slAdd := runGated("slides_action", map[string]interface{}{"action": "add_slide", "presentation_id": presID, "title": "Problem", "body": "Manual ops waste hours"})
	if !strings.Contains(slAdd, "Added slide") {
		t.Fatalf("slides add_slide failed: %s", slAdd)
	}
	runGated("slides_action", map[string]interface{}{
		"action":          "batch_update",
		"presentation_id": presID,
		"requests":        []map[string]interface{}{{"insertText": map[string]interface{}{"objectId": "x", "text": "Traction Slide"}}},
	})
	slRead, err := mgr.ExecuteAction(ctx, testAdminPhone, "slides_action", map[string]interface{}{"action": "read", "presentation_id": presID})
	if err != nil || !strings.Contains(slRead, "Problem") || !strings.Contains(slRead, "Traction Slide") {
		t.Fatalf("slides read failed: %v | %s", err, slRead)
	}
	assertDeleteBlocked("slides_action", map[string]interface{}{"action": "delete", "presentation_id": presID})

	// 7. FORMS: Create with questions, Get, Add Question, List Responses, Delete
	fmCreate := runGated("forms_action", map[string]interface{}{
		"action":    "create_with_questions",
		"title":     "Feedback Form",
		"questions": []string{"Your Name"},
	})
	formID := extractID("form", fmCreate)
	if formID == "" || !strings.Contains(fmCreate, "https://docs.google.com/forms/d/e/"+formID) {
		t.Fatalf("forms create failed: %s", fmCreate)
	}
	runGated("forms_action", map[string]interface{}{"action": "add_question", "form_id": formID, "question": "Rating? (Multiple Choice) Options: 5, 4, 3"})
	fmGet, err := mgr.ExecuteAction(ctx, testAdminPhone, "forms_action", map[string]interface{}{"action": "get", "form_id": formID})
	if err != nil || !strings.Contains(fmGet, "Rating?") {
		t.Fatalf("forms get failed: %v | %s", err, fmGet)
	}
	mock.mu.Lock()
	mock.formResps[formID] = []map[string]interface{}{{"responseId": "r1", "respondentEmail": "tester@example.org"}}
	mock.mu.Unlock()
	fmResps, err := mgr.ExecuteAction(ctx, testAdminPhone, "forms_action", map[string]interface{}{"action": "list_responses", "form_id": formID})
	if err != nil || !strings.Contains(fmResps, "tester@example.org") {
		t.Fatalf("forms list_responses failed: %v | %s", err, fmResps)
	}
	assertDeleteBlocked("forms_action", map[string]interface{}{"action": "delete", "form_id": formID})

	// 8. TASKS: Create, List, Update, Complete, Delete
	tkCreate := runGated("tasks_action", map[string]interface{}{"action": "create", "title": "Submit Verification Video"})
	taskID := extractID("task", tkCreate)
	if taskID == "" {
		t.Fatalf("tasks create failed: %s", tkCreate)
	}
	tkList, err := mgr.ExecuteAction(ctx, testAdminPhone, "tasks_action", map[string]interface{}{"action": "list"})
	if err != nil || !strings.Contains(tkList, "Submit Verification Video") {
		t.Fatalf("tasks list failed: %v | %s", err, tkList)
	}
	runGated("tasks_action", map[string]interface{}{"action": "update", "task_id": taskID, "title": "Upload Unlisted Demo Video"})
	runGated("tasks_action", map[string]interface{}{"action": "complete", "task_id": taskID})
	assertDeleteBlocked("tasks_action", map[string]interface{}{"action": "delete", "task_id": taskID})
}

type captureSender struct {
	mu   sync.Mutex
	msgs []string
}

func (s *captureSender) SendMessage(ctx context.Context, to, text, replyToMessageID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.msgs = append(s.msgs, text)
	return fmt.Sprintf("out-%d", len(s.msgs)), nil
}

func TestProactiveWorkspaceChangeIntelligence_GlobalEndToEnd(t *testing.T) {
	ctx := context.Background()
	st := store.NewInMemoryStore()
	st.SetPrimaryPhone(testAdminPhone)
	_ = st.BootstrapAdminUser(ctx, testAdminPhone)
	if err := st.UpsertUserProfile(ctx, &store.UserProfile{
		UserID:     testAdminPhone,
		Name:       "Prasad",
		Occupation: "Software Engineering Student",
	}); err != nil {
		t.Fatalf("upsert profile: %v", err)
	}
	// Ensure user appears in GetActiveUsers (recent conversation turn)
	_ = st.SaveConversationTurn(ctx, testAdminPhone, "user", "Hey DUIT I am applying for summer software internships, earlier you created my base resume.")
	_ = st.SaveConversationTurn(ctx, testAdminPhone, "assistant", "Got it! Let me know whenever you apply or want to tailor it for specific companies.")
	_ = st.SaveUserDigest(ctx, testAdminPhone, "Active goal: hunting software engineering internships; prefers direct proactive follow-ups.")
	_ = st.UpsertWorkspaceArtifact(ctx, &store.WorkspaceArtifact{
		UserID:       testAdminPhone,
		ArtifactType: "doc",
		ArtifactID:   "doc-base-resume",
		Title:        "Base Internship Resume",
		URL:          "https://docs.google.com/document/d/doc-base-resume/edit",
	})

	mock := newStatefulGoogleMock()
	mock.emails = map[string]map[string]interface{}{} // isolate Global Workspace Watcher from VIP email alert
	mgr, _, vault, srv := setupGoogleToolTestManager(t, st, mock)

	// Upload a new file into Drive just 2 minutes ago (within initial 15-min lookback window)
	nowIST := time.Date(2026, 12, 4, 14, 0, 0, 0, daemon.LocIST) // 2:00 PM IST (outside quiet hours)
	mock.mu.Lock()
	mock.files["drv-resume-deloitte"] = map[string]interface{}{
		"id":           "drv-resume-deloitte",
		"name":         "resume_deloitte_backend.pdf",
		"mimeType":     "text/plain", // readable directly in mock via alt=media
		"modifiedTime": nowIST.Add(-2 * time.Minute).UTC().Format(time.RFC3339),
		"createdTime":  nowIST.Add(-2 * time.Minute).UTC().Format(time.RFC3339),
		"webViewLink":  "https://drive.google.com/file/d/drv-resume-deloitte/view",
	}
	mock.fileContents["drv-resume-deloitte"] = "Prasad Kulkarni — Backend Engineering Intern Candidate — Skills: Go, TiDB, Distributed Systems — Tailored for Deloitte Technology Internship."
	mock.mu.Unlock()

	sender := &captureSender{}

	sc := daemon.NewScheduler(st, vault, sender, mgr, sentinel.NewBudgetManager(5.0))
	sc.SetHTTPClient(srv.Client())
	sc.SetBaseURLs(srv.URL+"/cal", srv.URL)

	var seenPrompt string
	sc.SetBriefingGenerator(func(ctx context.Context, sysPrompt, userPrompt string) (string, error) {
		seenPrompt = userPrompt
		if strings.Contains(userPrompt, "resume_deloitte_backend.pdf") && strings.Contains(userPrompt, "Deloitte Technology Internship") {
			return "Hey Prasad! I noticed you just uploaded *resume_deloitte_backend.pdf* in Drive — did you apply or are you prepping for a Deloitte backend internship? Want me to log it in your tracker or help tailor an outreach note?", nil
		}
		return "[IGNORE]", nil
	})

	// Run scheduler tick -> should inspect Drive change, match against past conversation, message user, and persist turn
	sc.RunTick(ctx, nowIST)

	sender.mu.Lock()
	if len(sender.msgs) != 1 {
		sender.mu.Unlock()
		t.Fatalf("expected 1 proactive WhatsApp insight message, got %d (%v)", len(sender.msgs), sender.msgs)
	}
	sentText := sender.msgs[0]
	sender.mu.Unlock()

	if !strings.Contains(sentText, "Deloitte") {
		t.Fatalf("expected proactive insight mentioning Deloitte context, got: %s", sentText)
	}
	if !strings.Contains(seenPrompt, "<user_context>") || !strings.Contains(seenPrompt, "<workspace_changes>") || !strings.Contains(seenPrompt, "Base Internship Resume") {
		t.Fatalf("expected rich user_context + workspace_changes prompt, got:\n%s", seenPrompt)
	}

	// Verify proactive assistant turn is persisted in conversation history for seamless follow-up reply context
	turns, err := st.GetRecentConversationTurns(ctx, testAdminPhone, 5)
	if err != nil || len(turns) < 3 {
		t.Fatalf("expected persisted proactive assistant turn, got %d turns (err=%v)", len(turns), err)
	}
	lastTurn := turns[len(turns)-1]
	if lastTurn.Role != "assistant" || !strings.Contains(lastTurn.Content, "resume_deloitte_backend.pdf") {
		t.Fatalf("expected last saved turn to be proactive assistant message, got %+v", lastTurn)
	}

	// Next tick 16 minutes later with NO new changes -> should NOT re-send
	sc.RunTick(ctx, nowIST.Add(16*time.Minute))
	sender.mu.Lock()
	if len(sender.msgs) != 1 {
		sender.mu.Unlock()
		t.Fatalf("expected no duplicate notification on second tick, got %d messages", len(sender.msgs))
	}
	sender.mu.Unlock()

	// Add unrelated noisy Drive file when LLM evaluates as [IGNORE] -> should NOT send WhatsApp message
	mock.mu.Lock()
	mock.files["drv-noise"] = map[string]interface{}{
		"id":           "drv-noise",
		"name":         "scratch_temp.txt",
		"mimeType":     "text/plain",
		"modifiedTime": nowIST.Add(30 * time.Minute).UTC().Format(time.RFC3339),
		"createdTime":  nowIST.Add(30 * time.Minute).UTC().Format(time.RFC3339),
	}
	mock.fileContents["drv-noise"] = "unrelated scratchpad"
	mock.mu.Unlock()

	sc.RunTick(ctx, nowIST.Add(32*time.Minute))
	sender.mu.Lock()
	if len(sender.msgs) != 1 {
		sender.mu.Unlock()
		t.Fatalf("expected [IGNORE] change not to send WhatsApp message, got %d messages", len(sender.msgs))
	}
	sender.mu.Unlock()
}
