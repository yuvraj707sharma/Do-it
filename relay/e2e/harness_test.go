package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/session"
	"duit.company/relay/internal/store"
	"duit.company/relay/internal/tools"
)

const (
	testAdminPhone  = "15550000000"
	testUserPhone   = "919876543210"
	testGatewayKey  = "e2e-gateway-shared-secret-0123456789"
	testAdminSecret = "e2e-admin-dashboard-secret-0123456789"
	testEncKey      = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

var (
	compiledRelayBin string
	relayBuildOnce   sync.Once
	relayBuildErr    error
)

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestMain(m *testing.M) {
	origTransport := http.DefaultTransport
	http.DefaultTransport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		host := req.URL.Hostname()
		if host != "127.0.0.1" && host != "::1" && host != "localhost" {
			return nil, fmt.Errorf("BLOCKED live external HTTP call in E2E: %s %s", req.Method, req.URL.String())
		}
		return origTransport.RoundTrip(req)
	})

	binDir, err := os.MkdirTemp("", "duit-e2e-relay-bin-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed creating temp bin dir: %v\n", err)
		os.Exit(1)
	}
	binName := "relay-e2e"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	compiledRelayBin = filepath.Join(binDir, binName)

	relayRoot := findRelayModuleRoot()
	buildCmd := exec.Command("go", "build", "-o", compiledRelayBin, "./cmd/relay")
	buildCmd.Dir = relayRoot
	var out bytes.Buffer
	buildCmd.Stdout = &out
	buildCmd.Stderr = &out
	if err := buildCmd.Run(); err != nil {
		relayBuildErr = fmt.Errorf("failed building ./cmd/relay: %w\n%s", err, out.String())
	}

	code := m.Run()
	http.DefaultTransport = origTransport
	_ = os.RemoveAll(binDir)
	os.Exit(code)
}

func findRelayModuleRoot() string {
	wd, err := os.Getwd()
	if err != nil {
		return ".."
	}
	if _, err := os.Stat(filepath.Join(wd, "go.mod")); err == nil {
		return wd
	}
	parent := filepath.Dir(wd)
	if _, err := os.Stat(filepath.Join(parent, "go.mod")); err == nil {
		return parent
	}
	return ".."
}

type RecordedRequest struct {
	Method      string
	Host        string
	Path        string
	EscapedPath string
	RawQuery    string
	Headers     http.Header
	Body        string
}

type mockFormState struct {
	ID                   string
	Title                string
	Description          string
	Items                []map[string]interface{}
	IsPublished          bool
	IsAcceptingResponses bool
	ResponderURI         string
}

type mockSheetState struct {
	ID     string
	Title  string
	Sheets []string
	Values map[string][][]interface{}
}

type mockAPIRouter struct {
	mu        sync.Mutex
	requests  []RecordedRequest
	overrides map[string]func(w http.ResponseWriter, r *http.Request) bool

	forms       map[string]*mockFormState
	formSeq     int
	sheets      map[string]*mockSheetState
	sheetSeq    int
	docs        map[string]string
	docSeq      int
	scripts     map[string][]string
	scriptSeq   int
	tasks       map[string]map[string]string
	taskSeq     int
	contacts    map[string]string
	contactSeq  int
	events      map[string]string
	eventSeq    int
	slackTokens map[string]string
}

func newMockAPIRouter() *mockAPIRouter {
	return &mockAPIRouter{
		overrides: make(map[string]func(w http.ResponseWriter, r *http.Request) bool),
		forms:     make(map[string]*mockFormState),
		sheets:    make(map[string]*mockSheetState),
		docs:      make(map[string]string),
		scripts:   make(map[string][]string),
		tasks:     make(map[string]map[string]string),
		contacts:  make(map[string]string),
		events:    make(map[string]string),
	}
}

func (m *mockAPIRouter) Override(host string, fn func(w http.ResponseWriter, r *http.Request) bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.overrides[host] = fn
}

func (m *mockAPIRouter) Requests() []RecordedRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]RecordedRequest, len(m.requests))
	copy(out, m.requests)
	return out
}

func (m *mockAPIRouter) RequestsForHost(host string) []RecordedRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []RecordedRequest
	for _, req := range m.requests {
		if req.Host == host {
			out = append(out, req)
		}
	}
	return out
}

func (m *mockAPIRouter) ResetRequests() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests = nil
}

func (m *mockAPIRouter) RoundTrip(req *http.Request) (*http.Response, error) {
	var bodyBytes []byte
	if req.Body != nil {
		bodyBytes, _ = io.ReadAll(req.Body)
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	}

	hdrCopy := make(http.Header)
	for k, v := range req.Header {
		cp := make([]string, len(v))
		copy(cp, v)
		hdrCopy[k] = cp
	}

	m.mu.Lock()
	m.requests = append(m.requests, RecordedRequest{
		Method:      req.Method,
		Host:        req.URL.Host,
		Path:        req.URL.Path,
		EscapedPath: req.URL.EscapedPath(),
		RawQuery:    req.URL.RawQuery,
		Headers:     hdrCopy,
		Body:        string(bodyBytes),
	})
	overrideFn := m.overrides[req.URL.Host]
	m.mu.Unlock()

	rec := httptest.NewRecorder()
	if overrideFn != nil && overrideFn(rec, req) {
		return rec.Result(), nil
	}

	m.serveDefault(rec, req, bodyBytes)
	return rec.Result(), nil
}

func (m *mockAPIRouter) serveDefault(w http.ResponseWriter, r *http.Request, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	host := r.URL.Host
	path := r.URL.Path

	switch host {
	case "forms.googleapis.com":
		m.handleForms(w, r, path, body)
	case "www.googleapis.com":
		if strings.HasPrefix(path, "/calendar/v3") {
			m.handleCalendar(w, r, path, body)
		} else {
			m.handleDrive(w, r, path, body)
		}
	case "script.googleapis.com":
		m.handleAppsScript(w, r, path, body)
	case "sheets.googleapis.com":
		m.handleSheets(w, r, path, body)
	case "docs.googleapis.com":
		m.handleDocs(w, r, path, body)
	case "slides.googleapis.com":
		m.handleSlides(w, r, path, body)
	case "tasks.googleapis.com":
		m.handleTasks(w, r, path, body)
	case "people.googleapis.com":
		m.handleContacts(w, r, path, body)
	case "gmail.googleapis.com":
		m.handleGmail(w, r, path, body)
	case "api.linkedin.com":
		m.handleLinkedIn(w, r, path, body)
	case "api.github.com":
		m.handleGitHub(w, r, path, body)
	case "api.notion.com":
		m.handleNotion(w, r, path, body)
	case "slack.com":
		m.handleSlack(w, r, path, body)
	default:
		w.WriteHeader(http.StatusNotImplemented)
		_, _ = fmt.Fprintf(w, `{"error":"unmocked external host blocked in E2E: %s"}`, host)
	}
}

func (m *mockAPIRouter) handleForms(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if r.Method == http.MethodPost && path == "/v1/forms" {
		var req struct {
			Info struct {
				Title string `json:"title"`
			} `json:"info"`
		}
		_ = json.Unmarshal(body, &req)
		m.formSeq++
		id := fmt.Sprintf("form-%d", m.formSeq)
		respURI := fmt.Sprintf("https://docs.google.com/forms/d/e/resp-%s/viewform", id)
		m.forms[id] = &mockFormState{
			ID:           id,
			Title:        req.Info.Title,
			ResponderURI: respURI,
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"formId":       id,
			"responderUri": "",
			"info":         map[string]string{"title": req.Info.Title},
		})
		return
	}

	if r.Method == http.MethodPost && strings.HasSuffix(path, ":batchUpdate") {
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/forms/"), ":batchUpdate")
		f := m.forms[id]
		if f == nil {
			f = &mockFormState{ID: id, ResponderURI: "https://docs.google.com/forms/d/e/resp-" + id + "/viewform"}
			m.forms[id] = f
		}
		var req struct {
			Requests []map[string]interface{} `json:"requests"`
		}
		_ = json.Unmarshal(body, &req)
		for _, item := range req.Requests {
			if upd, ok := item["updateFormInfo"].(map[string]interface{}); ok {
				if info, ok := upd["info"].(map[string]interface{}); ok {
					if d, ok := info["description"].(string); ok {
						f.Description = d
					}
				}
			}
			if ci, ok := item["createItem"].(map[string]interface{}); ok {
				if itm, ok := ci["item"].(map[string]interface{}); ok {
					f.Items = append(f.Items, itm)
				}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"form": map[string]interface{}{
				"formId":       f.ID,
				"responderUri": f.ResponderURI,
			},
		})
		return
	}

	if r.Method == http.MethodPost && strings.HasSuffix(path, ":setPublishSettings") {
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/forms/"), ":setPublishSettings")
		f := m.forms[id]
		if f == nil {
			f = &mockFormState{ID: id, ResponderURI: "https://docs.google.com/forms/d/e/resp-" + id + "/viewform"}
			m.forms[id] = f
		}
		var req struct {
			PublishSettings struct {
				PublishState struct {
					IsPublished          bool `json:"isPublished"`
					IsAcceptingResponses bool `json:"isAcceptingResponses"`
				} `json:"publishState"`
			} `json:"publishSettings"`
		}
		_ = json.Unmarshal(body, &req)
		f.IsPublished = req.PublishSettings.PublishState.IsPublished
		f.IsAcceptingResponses = req.PublishSettings.PublishState.IsAcceptingResponses
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"formId":       f.ID,
			"responderUri": f.ResponderURI,
			"publishSettings": map[string]interface{}{
				"publishState": map[string]bool{
					"isPublished":          f.IsPublished,
					"isAcceptingResponses": f.IsAcceptingResponses,
				},
			},
		})
		return
	}

	if r.Method == http.MethodGet && strings.HasSuffix(path, "/responses") {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"responses": []map[string]interface{}{
				{
					"responseId":        "resp-1",
					"lastSubmittedTime": "2026-11-30T10:00:00Z",
					"respondentEmail":   "alice@example.com",
					"answers": map[string]interface{}{
						"q1": map[string]interface{}{
							"textAnswers": map[string]interface{}{
								"answers": []map[string]string{{"value": "Very Satisfied"}},
							},
						},
					},
				},
			},
		})
		return
	}

	if r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/forms/") {
		id := strings.TrimPrefix(path, "/v1/forms/")
		f := m.forms[id]
		if f == nil {
			f = &mockFormState{
				ID:                   id,
				Title:                "Loaded Form",
				Description:          "Mock description",
				ResponderURI:         "https://docs.google.com/forms/d/e/resp-" + id + "/viewform",
				IsPublished:          true,
				IsAcceptingResponses: true,
				Items:                []map[string]interface{}{{"title": "Your Email?"}},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"formId":       f.ID,
			"responderUri": f.ResponderURI,
			"info": map[string]string{
				"title":       f.Title,
				"description": f.Description,
			},
			"items": f.Items,
			"publishSettings": map[string]interface{}{
				"publishState": map[string]bool{
					"isPublished":          f.IsPublished,
					"isAcceptingResponses": f.IsAcceptingResponses,
				},
			},
		})
		return
	}

	w.WriteHeader(http.StatusNotFound)
}

func (m *mockAPIRouter) handleDrive(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	switch {
	case r.Method == http.MethodGet && path == "/drive/v3/files":
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"files": []map[string]interface{}{
				{"id": "file-1", "name": "Roadmap.docx", "mimeType": "text/plain", "modifiedTime": "2026-11-30T10:00:00Z"},
			},
		})
	case r.Method == http.MethodPost && path == "/drive/v3/files":
		var req map[string]interface{}
		_ = json.Unmarshal(body, &req)
		name, _ := req["name"].(string)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id":          "folder-123",
			"name":        name,
			"webViewLink": "https://drive.google.com/drive/folders/folder-123",
		})
	case r.Method == http.MethodPost && path == "/upload/drive/v3/files":
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id":          "upload-456",
			"name":        "notes.txt",
			"webViewLink": "https://drive.google.com/file/d/upload-456/view",
		})
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/export"):
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("Exported Google Workspace content"))
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/drive/v3/files/"):
		id := strings.TrimPrefix(path, "/drive/v3/files/")
		if r.URL.Query().Get("alt") == "media" {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("Raw media file body for " + id))
			return
		}
		mime := "text/plain"
		if strings.Contains(id, "gdoc") {
			mime = "application/vnd.google-apps.document"
		} else if strings.Contains(id, "gsheet") {
			mime = "application/vnd.google-apps.spreadsheet"
		} else if strings.Contains(id, "gslide") {
			mime = "application/vnd.google-apps.presentation"
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id":          id,
			"name":        "File-" + id,
			"mimeType":    mime,
			"webViewLink": "https://drive.google.com/file/d/" + id + "/view",
		})
	case r.Method == http.MethodPatch && strings.HasPrefix(path, "/drive/v3/files/"):
		id := strings.TrimPrefix(path, "/drive/v3/files/")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id":          id,
			"webViewLink": "https://drive.google.com/file/d/" + id + "/view",
		})
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/permissions"):
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": "perm-1"})
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/drive/v3/files/"):
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (m *mockAPIRouter) handleAppsScript(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()

	switch {
	case r.Method == http.MethodPost && path == "/v1/projects":
		var req map[string]interface{}
		_ = json.Unmarshal(body, &req)
		title, _ := req["title"].(string)
		m.scriptSeq++
		id := fmt.Sprintf("script-%d", m.scriptSeq)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"scriptId": id,
			"title":    title,
		})
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/content"):
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"files": []map[string]interface{}{
				{"name": "appsscript", "type": "JSON", "source": `{"runtimeVersion":"V8"}`},
				{"name": "Code", "type": "SERVER_JS", "source": "function myFunction() { return 42; }"},
			},
		})
	case r.Method == http.MethodPut && strings.HasSuffix(path, "/content"):
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"files": []interface{}{}})
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/versions"):
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"versionNumber": 3,
			"description":   "v3",
		})
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/deployments"):
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"deploymentId": "AKfycb-deploy-1",
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (m *mockAPIRouter) handleSheets(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if r.Method == http.MethodPost && path == "/v4/spreadsheets" {
		var req struct {
			Properties struct {
				Title string `json:"title"`
			} `json:"properties"`
			Sheets []struct {
				Properties struct {
					Title string `json:"title"`
				} `json:"properties"`
			} `json:"sheets"`
		}
		_ = json.Unmarshal(body, &req)
		m.sheetSeq++
		id := fmt.Sprintf("sheet-%d", m.sheetSeq)
		tabs := []string{"Sheet1"}
		if len(req.Sheets) > 0 {
			tabs = nil
			for _, s := range req.Sheets {
				tabs = append(tabs, s.Properties.Title)
			}
		}
		m.sheets[id] = &mockSheetState{
			ID:     id,
			Title:  req.Properties.Title,
			Sheets: tabs,
			Values: make(map[string][][]interface{}),
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"spreadsheetId":  id,
			"spreadsheetUrl": "https://docs.google.com/spreadsheets/d/" + id + "/edit",
			"properties":     map[string]string{"title": req.Properties.Title},
		})
		return
	}

	if r.Method == http.MethodPost && strings.HasSuffix(path, ":batchUpdate") {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"replies": []interface{}{}})
		return
	}

	if r.Method == http.MethodPost && strings.HasSuffix(path, ":append") {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"updates": map[string]interface{}{"updatedRows": 1},
		})
		return
	}

	if strings.Contains(path, "/values/") {
		parts := strings.SplitN(strings.TrimPrefix(path, "/v4/spreadsheets/"), "/values/", 2)
		id := parts[0]
		rng := parts[1]
		st := m.sheets[id]
		if st == nil {
			st = &mockSheetState{ID: id, Values: make(map[string][][]interface{})}
			m.sheets[id] = st
		}

		if r.Method == http.MethodPut {
			var req struct {
				Values [][]interface{} `json:"values"`
			}
			_ = json.Unmarshal(body, &req)
			tab := "Sheet1"
			if idx := strings.Index(rng, "!"); idx > 0 {
				tab = rng[:idx]
			}
			st.Values[tab] = req.Values
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"updatedRows": len(req.Values),
			})
			return
		}

		if r.Method == http.MethodGet {
			tab := "Sheet1"
			if idx := strings.Index(rng, "!"); idx > 0 {
				tab = rng[:idx]
			}
			vals := st.Values[tab]
			if len(vals) == 0 {
				vals = [][]interface{}{{"Name", "Score"}, {"Alice", 95}}
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"range":  rng,
				"values": vals,
			})
			return
		}
	}

	w.WriteHeader(http.StatusNotFound)
}

func (m *mockAPIRouter) handleDocs(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if r.Method == http.MethodPost && path == "/v1/documents" {
		var req map[string]interface{}
		_ = json.Unmarshal(body, &req)
		title, _ := req["title"].(string)
		m.docSeq++
		id := fmt.Sprintf("doc-%d", m.docSeq)
		m.docs[id] = title
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"documentId": id,
			"title":      title,
		})
		return
	}

	if r.Method == http.MethodPost && strings.HasSuffix(path, ":batchUpdate") {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"replies": []interface{}{}})
		return
	}

	if r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/documents/") {
		id := strings.TrimPrefix(path, "/v1/documents/")
		title := m.docs[id]
		if title == "" {
			title = "Spec Document"
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"documentId": id,
			"title":      title,
			"body": map[string]interface{}{
				"content": []map[string]interface{}{
					{
						"endIndex": 15,
						"paragraph": map[string]interface{}{
							"elements": []map[string]interface{}{
								{"textRun": map[string]string{"content": "Hello Docs\n"}},
							},
						},
					},
					{
						"endIndex": 45,
						"table": map[string]interface{}{
							"tableRows": []map[string]interface{}{
								{
									"tableCells": []map[string]interface{}{
										{"content": []map[string]interface{}{{"paragraph": map[string]interface{}{"elements": []map[string]interface{}{{"textRun": map[string]string{"content": "Metric"}}}}}}},
										{"content": []map[string]interface{}{{"paragraph": map[string]interface{}{"elements": []map[string]interface{}{{"textRun": map[string]string{"content": "Value"}}}}}}},
									},
								},
								{
									"tableCells": []map[string]interface{}{
										{"content": []map[string]interface{}{{"paragraph": map[string]interface{}{"elements": []map[string]interface{}{{"textRun": map[string]string{"content": "Latency"}}}}}}},
										{"content": []map[string]interface{}{{"paragraph": map[string]interface{}{"elements": []map[string]interface{}{{"textRun": map[string]string{"content": "12ms"}}}}}}},
									},
								},
							},
						},
					},
				},
			},
		})
		return
	}

	w.WriteHeader(http.StatusNotFound)
}

func (m *mockAPIRouter) handleSlides(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	if r.Method == http.MethodPost && path == "/v1/presentations" {
		var req map[string]interface{}
		_ = json.Unmarshal(body, &req)
		title, _ := req["title"].(string)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"presentationId": "pres-101",
			"title":          title,
		})
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(path, ":batchUpdate") {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"replies": []interface{}{}})
		return
	}
	if r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/presentations/") {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"presentationId": "pres-101",
			"title":          "Q4 Pitch Deck",
			"slides": []map[string]interface{}{
				{
					"objectId": "slide-1",
					"pageElements": []map[string]interface{}{
						{
							"shape": map[string]interface{}{
								"text": map[string]interface{}{
									"textElements": []map[string]interface{}{
										{"textRun": map[string]string{"content": "Quarterly Growth 42%\n"}},
									},
								},
							},
						},
					},
				},
			},
		})
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func (m *mockAPIRouter) handleTasks(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if r.Method == http.MethodGet && strings.HasSuffix(path, "/tasks") {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"items": []map[string]interface{}{
				{"id": "task-1", "title": "Ship release", "status": "needsAction", "due": "2026-12-01T00:00:00Z"},
			},
		})
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(path, "/tasks") {
		var req map[string]interface{}
		_ = json.Unmarshal(body, &req)
		title, _ := req["title"].(string)
		m.taskSeq++
		id := fmt.Sprintf("task-%d", m.taskSeq)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id":    id,
			"title": title,
		})
		return
	}
	if r.Method == http.MethodPatch && strings.Contains(path, "/tasks/") {
		parts := strings.Split(path, "/tasks/")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id":     parts[len(parts)-1],
			"status": "completed",
		})
		return
	}
	if r.Method == http.MethodDelete && strings.Contains(path, "/tasks/") {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func (m *mockAPIRouter) handleContacts(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	if r.Method == http.MethodGet && path == "/v1/people:searchContacts" {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"results": []map[string]interface{}{
				{
					"person": map[string]interface{}{
						"resourceName":   "people/c12345",
						"etag":           "%Etag123",
						"names":          []map[string]string{{"displayName": "Aarav Sharma"}},
						"emailAddresses": []map[string]string{{"value": "aarav@example.com"}},
						"phoneNumbers":   []map[string]string{{"value": "+919876543210"}},
					},
				},
			},
		})
		return
	}
	if r.Method == http.MethodPost && path == "/v1/people:createContact" {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"resourceName": "people/c999",
		})
		return
	}
	if r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/people/") {
		id := strings.TrimPrefix(path, "/v1/")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"resourceName": id,
			"etag":         "etag-v1",
		})
		return
	}
	if r.Method == http.MethodPatch && strings.HasSuffix(path, ":updateContact") {
		rn := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/"), ":updateContact")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"resourceName": rn,
		})
		return
	}
	if r.Method == http.MethodDelete && strings.HasSuffix(path, ":deleteContact") {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func (m *mockAPIRouter) handleGmail(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	if r.Method == http.MethodGet && path == "/gmail/v1/users/me/messages" {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"messages": []map[string]string{{"id": "msg-1"}},
		})
		return
	}
	if r.Method == http.MethodGet && strings.HasPrefix(path, "/gmail/v1/users/me/messages/") {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"snippet": "Quarterly metrics attached",
			"payload": map[string]interface{}{
				"headers": []map[string]string{
					{"name": "From", "value": "founder@example.com"},
					{"name": "Subject", "value": "Q4 Metrics"},
					{"name": "Date", "value": "Mon, 30 Nov 2026 10:00:00 +0530"},
				},
			},
		})
		return
	}
	if r.Method == http.MethodPost && path == "/gmail/v1/users/me/messages/send" {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id": "sent-msg-1",
		})
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func (m *mockAPIRouter) handleCalendar(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	if r.Method == http.MethodGet && path == "/calendar/v3/calendars/primary/events" {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"items": []map[string]interface{}{
				{
					"summary": "Design Sync",
					"start":   map[string]string{"dateTime": "2026-11-30T11:00:00+05:30"},
				},
			},
		})
		return
	}
	if r.Method == http.MethodPost && path == "/calendar/v3/calendars/primary/events" {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id":       "evt-101",
			"htmlLink": "https://calendar.google.com/calendar/event?eid=evt-101",
		})
		return
	}
	if r.Method == http.MethodGet && strings.HasPrefix(path, "/calendar/v3/calendars/primary/events/") {
		id := strings.TrimPrefix(path, "/calendar/v3/calendars/primary/events/")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id":       id,
			"htmlLink": "https://calendar.google.com/calendar/event?eid=" + id,
		})
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func (m *mockAPIRouter) handleLinkedIn(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	if r.Method == http.MethodGet && path == "/v2/userinfo" {
		_ = json.NewEncoder(w).Encode(map[string]string{"sub": "member-77"})
		return
	}
	if r.Method == http.MethodPost && path == "/rest/images" {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"value": map[string]string{
				"uploadUrl": "https://api.linkedin.com/media/upload/img-1",
				"image":     "urn:li:image:img-1",
			},
		})
		return
	}
	if r.Method == http.MethodPut && strings.HasPrefix(path, "/media/upload/") {
		w.WriteHeader(http.StatusCreated)
		return
	}
	if r.Method == http.MethodPost && path == "/rest/posts" {
		w.Header().Set("X-RestLi-Id", "urn:li:share:998877")
		w.WriteHeader(http.StatusCreated)
		return
	}
	if r.Method == http.MethodPost && path == "/v2/ugcPosts" {
		w.Header().Set("X-RestLi-Id", "urn:li:ugcPost:5566")
		w.WriteHeader(http.StatusCreated)
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func (m *mockAPIRouter) handleGitHub(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	if r.Method == http.MethodGet && path == "/search/repositories" {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"items": []map[string]string{
				{"full_name": "duit/relay", "description": "WhatsApp AI assistant", "html_url": "https://github.com/duit/relay"},
			},
		})
		return
	}
	if r.Method == http.MethodGet && strings.HasSuffix(path, "/issues") {
		_ = json.NewEncoder(w).Encode([]map[string]interface{}{
			{"number": 12, "title": "Fix OAuth state", "html_url": "https://github.com/duit/relay/issues/12"},
		})
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(path, "/issues") {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"number":   42,
			"html_url": "https://github.com/duit/relay/issues/42",
		})
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func (m *mockAPIRouter) handleNotion(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	switch {
	case r.Method == http.MethodPost && path == "/v1/search":
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"results": []map[string]interface{}{
				{
					"id":  "page-1",
					"url": "https://www.notion.so/page-1",
					"properties": map[string]interface{}{
						"Name": map[string]interface{}{
							"title": []map[string]string{{"plain_text": "Engineering Roadmap"}},
						},
					},
				},
			},
		})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/databases/"):
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id": strings.TrimPrefix(path, "/v1/databases/"),
			"properties": map[string]interface{}{
				"Name":   map[string]interface{}{"type": "title"},
				"Status": map[string]interface{}{"type": "select"},
			},
		})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/pages/"):
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id":  strings.TrimPrefix(path, "/v1/pages/"),
			"url": "https://www.notion.so/" + strings.TrimPrefix(path, "/v1/pages/"),
		})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/blocks/") && strings.HasSuffix(path, "/children"):
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"results": []map[string]interface{}{
				{
					"type": "paragraph",
					"paragraph": map[string]interface{}{
						"rich_text": []map[string]string{{"plain_text": "Sprint 4 priorities"}},
					},
				},
			},
			"has_more": false,
		})
	case r.Method == http.MethodPost && path == "/v1/pages":
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id":  "new-page-1",
			"url": "https://www.notion.so/new-page-1",
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (m *mockAPIRouter) handleSlack(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	switch path {
	case "/api/oauth.v2.access":
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"ok":            true,
			"access_token":  "xoxb-refreshed-bot-token",
			"refresh_token": "xoxe-1-new-refresh",
			"expires_in":    43200,
			"authed_user": map[string]interface{}{
				"access_token": "xoxp-refreshed-user-token",
			},
		})
	case "/api/search.messages":
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"ok": true,
			"messages": map[string]interface{}{
				"matches": []map[string]interface{}{
					{
						"text":      "Deploy completed cleanly",
						"permalink": "https://slack.example.com/archives/C1/p1",
						"username":  "yuvraj",
						"user_name": "yuvraj",
						"channel":   map[string]string{"name": "eng"},
					},
				},
			},
		})
	case "/api/conversations.list":
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"ok": true,
			"channels": []map[string]string{
				{"id": "C01ENG", "name": "eng"},
				{"id": "C02OPS", "name": "ops"},
			},
		})
	case "/api/chat.postMessage":
		var req map[string]string
		_ = json.Unmarshal(body, &req)
		ch := req["channel"]
		if ch == "" {
			ch = "C01ENG"
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"ok":      true,
			"channel": ch,
			"ts":      "1700000000.000100",
		})
	case "/api/chat.getPermalink":
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"ok":        true,
			"permalink": "https://slack.example.com/archives/C01ENG/p1700000000000100",
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

type e2eEnv struct {
	st     *store.Store
	vault  *sentinel.Vault
	mgr    *tools.ToolManager
	router *mockAPIRouter
}

func newE2EEnv(t *testing.T) *e2eEnv {
	t.Helper()
	ctx := context.Background()
	st := store.NewInMemoryStore()
	st.SetPrimaryPhone(testAdminPhone)
	_ = st.BootstrapAdminUser(ctx, testAdminPhone)

	vault, err := sentinel.NewVault(make([]byte, 32))
	if err != nil {
		t.Fatalf("NewVault failed: %v", err)
	}
	vault.SetStore(st)

	seedAllTokens(t, vault, testAdminPhone)

	router := newMockAPIRouter()
	mgr := tools.NewToolManager(vault)
	mgr.SetStore(st)
	mgr.SetHTTPClient(&http.Client{Transport: router})
	mgr.SetGoogleCredentials("test-google-cid", "test-google-csec")
	mgr.SetExternalOAuthCredentials(map[string][2]string{
		"slack": {"slack-cid", "slack-csec"},
	})
	mgr.SetEnabledOAuthProviders(map[string]bool{
		"google":   true,
		"linkedin": true,
		"github":   true,
		"notion":   true,
		"slack":    true,
	})

	return &e2eEnv{
		st:     st,
		vault:  vault,
		mgr:    mgr,
		router: router,
	}
}

func seedAllTokens(t *testing.T, vault *sentinel.Vault, userID string) {
	t.Helper()
	ctx := context.Background()
	exp := time.Now().Add(2 * time.Hour)
	providers := map[string]*sentinel.OAuthTokenData{
		"google": {
			AccessToken:  "goog-access-tok",
			RefreshToken: "goog-refresh-tok",
			TokenType:    "Bearer",
			ExpiresIn:    7200,
			ExpiresAt:    exp,
			Scope:        "full",
		},
		"linkedin": {
			AccessToken: "li-access-tok",
			TokenType:   "Bearer",
			ExpiresIn:   7200,
			ExpiresAt:   exp,
		},
		"github": {
			AccessToken: "gh-access-tok",
			TokenType:   "Bearer",
			Scope:       "public_repo",
		},
		"notion": {
			AccessToken: "notion-access-tok",
			TokenType:   "Bearer",
		},
		"slack": {
			AccessToken:     "xoxb-bot-tok",
			RefreshToken:    "xoxe-refresh-tok",
			UserAccessToken: "xoxp-user-tok",
			TokenType:       "Bearer",
			ExpiresIn:       7200,
			ExpiresAt:       exp,
			Scope:           "chat:write,channels:read",
		},
	}
	for p, tok := range providers {
		if err := vault.StoreOAuthToken(ctx, userID, p, tok); err != nil {
			t.Fatalf("failed seeding %s token: %v", p, err)
		}
	}
}

type recordedMetaRequest struct {
	Raw     map[string]interface{}
	Input   []interface{}
	Tools   []interface{}
	Model   string
	Payload string
}

type mockMetaServer struct {
	srv      *httptest.Server
	mu       sync.Mutex
	requests []recordedMetaRequest
	step     int
}

func newMockMetaServer(t *testing.T, handler func(step int, req recordedMetaRequest) map[string]interface{}) *mockMetaServer {
	t.Helper()
	ms := &mockMetaServer{}
	ms.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		var raw map[string]interface{}
		_ = json.Unmarshal(bodyBytes, &raw)

		rec := recordedMetaRequest{
			Raw:     raw,
			Payload: string(bodyBytes),
		}
		if inp, ok := raw["input"].([]interface{}); ok {
			rec.Input = inp
		}
		if tls, ok := raw["tools"].([]interface{}); ok {
			rec.Tools = tls
		}
		if mod, ok := raw["model"].(string); ok {
			rec.Model = mod
		}

		ms.mu.Lock()
		step := ms.step
		ms.step++
		ms.requests = append(ms.requests, rec)
		ms.mu.Unlock()

		respPayload := handler(step, rec)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(respPayload)
	}))
	t.Cleanup(ms.srv.Close)
	return ms
}

func (m *mockMetaServer) Requests() []recordedMetaRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]recordedMetaRequest, len(m.requests))
	copy(out, m.requests)
	return out
}

func metaFunctionCallResponse(callID, name, argsJSON string) map[string]interface{} {
	return map[string]interface{}{
		"output": []map[string]interface{}{
			{
				"type":      "function_call",
				"call_id":   callID,
				"name":      name,
				"arguments": argsJSON,
			},
		},
		"usage": map[string]interface{}{
			"input_tokens":  120,
			"output_tokens": 35,
		},
	}
}

func metaMessageResponse(text string) map[string]interface{} {
	return map[string]interface{}{
		"output": []map[string]interface{}{
			{
				"type":    "message",
				"content": text,
			},
		},
		"usage": map[string]interface{}{
			"input_tokens":  150,
			"output_tokens": 40,
		},
	}
}

func newE2EBot(t *testing.T, metaSrv *mockMetaServer) (*session.DefaultBotSession, *e2eEnv) {
	t.Helper()
	env := newE2EEnv(t)
	bot := session.NewDefaultBotSession(nil, nil, env.st)
	bot.SetAdminPhone(testAdminPhone)
	// CRITICAL: SetVault overwrites bot.tools, so configure ToolManager AFTER SetVault.
	bot.SetVault(env.vault)
	tm := bot.GetToolManager()
	tm.SetHTTPClient(&http.Client{Transport: env.router})
	tm.SetGoogleCredentials("test-google-cid", "test-google-csec")
	tm.SetExternalOAuthCredentials(map[string][2]string{
		"slack": {"slack-cid", "slack-csec"},
	})
	tm.SetEnabledOAuthProviders(map[string]bool{
		"google":   true,
		"linkedin": true,
		"github":   true,
		"notion":   true,
		"slack":    true,
	})
	if metaSrv != nil {
		bot.SetMetaClient(session.NewMetaChatClient("test-meta-key", metaSrv.srv.URL))
	}
	env.mgr = tm
	return bot, env
}

func makeTestPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{R: 30, G: 140, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode failed: %v", err)
	}
	return buf.Bytes()
}

func freeLocalPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed reserving free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func startRelaySubprocess(t *testing.T, extraEnv map[string]string) string {
	t.Helper()
	if relayBuildErr != nil {
		t.Fatalf("cmd/relay build failed in TestMain: %v", relayBuildErr)
	}
	port := freeLocalPort(t)
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	workDir := t.TempDir()

	envMap := map[string]string{
		"PORT_RELAY":             strconv.Itoa(port),
		"PORT_BRAIN":             "8000",
		"BRAIN_URL":              "http://127.0.0.1:8000",
		"BASE_URL":               baseURL,
		"TIDB_DSN":               "",
		"MYSQL_DSN":              "",
		"SESSION_ENCRYPTION_KEY": testEncKey,
		"TOKEN_ENCRYPTION_KEY":   testEncKey,
		"GATEWAY_SHARED_SECRET":  testGatewayKey,
		"ADMIN_DASHBOARD_SECRET": testAdminSecret,
		"PRIMARY_USER_PHONE":     testAdminPhone,
		"ADMIN_PHONE":            testAdminPhone,
		"GOOGLE_CLIENT_ID":       "test-google-cid",
		"GOOGLE_CLIENT_SECRET":   "test-google-csec",
		"LINKEDIN_CLIENT_ID":     "test-linkedin-cid",
		"LINKEDIN_CLIENT_SECRET": "test-linkedin-csec",
		"GITHUB_CLIENT_ID":       "test-github-cid",
		"GITHUB_CLIENT_SECRET":   "test-github-csec",
		"NOTION_CLIENT_ID":       "test-notion-cid",
		"NOTION_CLIENT_SECRET":   "test-notion-csec",
		"SLACK_CLIENT_ID":        "test-slack-cid",
		"SLACK_CLIENT_SECRET":    "test-slack-csec",
		"HTTP_PROXY":             "http://127.0.0.1:1",
		"HTTPS_PROXY":            "http://127.0.0.1:1",
		"NO_PROXY":               "127.0.0.1,localhost",
	}
	for k, v := range extraEnv {
		envMap[k] = v
	}

	var envSlice []string
	for _, kv := range os.Environ() {
		key := strings.SplitN(kv, "=", 2)[0]
		if _, overridden := envMap[key]; !overridden {
			envSlice = append(envSlice, kv)
		}
	}
	for k, v := range envMap {
		envSlice = append(envSlice, k+"="+v)
	}

	cmd := exec.Command(compiledRelayBin)
	cmd.Dir = workDir
	cmd.Env = envSlice
	var logs bytes.Buffer
	cmd.Stdout = &logs
	cmd.Stderr = &logs

	if err := cmd.Start(); err != nil {
		t.Fatalf("failed starting cmd/relay subprocess: %v", err)
	}

	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})

	client := &http.Client{Timeout: 500 * time.Millisecond}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := client.Get(baseURL + "/health")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return baseURL
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("cmd/relay subprocess did not become ready on %s/health; logs:\n%s", baseURL, logs.String())
	return ""
}
