package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// DriveService provides compact Google Drive v3 meta-tool capabilities.
// Actions: search, list_folder, read_file, send_to_chat, create_folder*, upload_file*, move_file*, share_file*, delete_file*
type DriveService struct {
	client           *http.Client
	baseURL          string
	docTextExtractor func(data []byte, fileName string, maxPages int) string
}

func NewDriveService(client *http.Client, baseURL string) *DriveService {
	if baseURL == "" {
		baseURL = "https://www.googleapis.com/drive/v3"
	}
	return &DriveService{client: client, baseURL: strings.TrimRight(baseURL, "/")}
}

// SetDocumentTextExtractor configures optional PDF/DOCX/XLSX/PPTX text extraction for binary Drive files.
func (s *DriveService) SetDocumentTextExtractor(fn func(data []byte, fileName string, maxPages int) string) {
	s.docTextExtractor = fn
}

func escapeDriveQuery(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `'`, `\'`)
}

func randomDriveBoundary() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err == nil {
		return "DUIT_DRIVE_" + hex.EncodeToString(b[:])
	}
	return "DUIT_DRIVE_BOUNDARY_FALLBACK"
}

func sanitizeDriveMimeType(mimeType string) string {
	replacer := strings.NewReplacer("\r", "", "\n", "", "\x00", "")
	cleaned := strings.TrimSpace(replacer.Replace(mimeType))
	if cleaned == "" {
		return "text/plain"
	}
	return cleaned
}

func isTextReadableMimeType(mimeType string) bool {
	m := strings.ToLower(strings.TrimSpace(mimeType))
	if idx := strings.Index(m, ";"); idx != -1 {
		m = strings.TrimSpace(m[:idx])
	}
	if m == "" {
		return true
	}
	if strings.HasPrefix(m, "text/") {
		return true
	}
	switch m {
	case "application/json", "application/xml", "application/csv", "application/javascript", "application/x-javascript", "application/ecmascript":
		return true
	}
	return strings.HasSuffix(m, "+json") || strings.HasSuffix(m, "+xml")
}

func (s *DriveService) Execute(ctx context.Context, token string, params map[string]interface{}) (string, error) {
	action, _ := params["action"].(string)
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "search":
		query, _ := params["query"].(string)
		return s.Search(ctx, token, query)
	case "list_folder":
		folderID, _ := params["folder_id"].(string)
		return s.ListFolder(ctx, token, folderID)
	case "read_file":
		fileID, _ := params["file_id"].(string)
		sendToChat, _ := params["send_to_chat"].(bool)
		if sendToChat {
			query, _ := params["query"].(string)
			if query == "" {
				query, _ = params["name"].(string)
			}
			return s.PrepareForChat(ctx, token, fileID, query)
		}
		if strings.TrimSpace(fileID) == "" {
			if query, _ := params["query"].(string); strings.TrimSpace(query) != "" {
				resolvedID, _, rErr := s.resolveSingleFileByQuery(ctx, token, query, "")
				if rErr != nil {
					return "", rErr
				}
				fileID = resolvedID
			}
		}
		return s.ReadFile(ctx, token, fileID)
	case "send_to_chat", "download", "send_file":
		fileID, _ := params["file_id"].(string)
		query, _ := params["query"].(string)
		if query == "" {
			query, _ = params["name"].(string)
		}
		return s.PrepareForChat(ctx, token, fileID, query)
	case "create_folder":
		name, _ := params["name"].(string)
		parentID, _ := params["parent_id"].(string)
		return s.CreateFolder(ctx, token, name, parentID)
	case "upload_file":
		name, _ := params["name"].(string)
		content, _ := params["content"].(string)
		if content == "" {
			content, _ = params["text"].(string)
		}
		mimeType, _ := params["mime_type"].(string)
		parentID, _ := params["parent_id"].(string)
		return s.UploadFile(ctx, token, name, content, mimeType, parentID)
	case "move_file":
		fileID, _ := params["file_id"].(string)
		newFolderID, _ := params["new_folder_id"].(string)
		oldFolderID, _ := params["old_folder_id"].(string)
		return s.MoveFile(ctx, token, fileID, newFolderID, oldFolderID)
	case "share_file":
		fileID, _ := params["file_id"].(string)
		email, _ := params["email"].(string)
		role, _ := params["role"].(string)
		return s.ShareFile(ctx, token, fileID, email, role)
	case "rename_file":
		fileID, _ := params["file_id"].(string)
		newName, _ := params["new_name"].(string)
		if strings.TrimSpace(newName) == "" {
			newName, _ = params["name"].(string)
		}
		return s.RenameFile(ctx, token, fileID, newName)
	case "delete_file":
		fileID, _ := params["file_id"].(string)
		return s.DeleteFile(ctx, token, fileID)
	default:
		return "", fmt.Errorf("unsupported drive action: %s", action)
	}
}

func (s *DriveService) Search(ctx context.Context, token, query string) (string, error) {
	safeQuery := escapeDriveQuery(query)
	reqURL := fmt.Sprintf("%s/files?q=%s&fields=files(id,name,mimeType,modifiedTime,size,webViewLink)",
		s.baseURL, url.QueryEscape(fmt.Sprintf("name contains '%s' and trashed = false", safeQuery)))
	if query == "" {
		reqURL = fmt.Sprintf("%s/files?pageSize=10&fields=files(id,name,mimeType,modifiedTime,size,webViewLink)", s.baseURL)
	}

	data, err := DoGoogleRequest(ctx, s.client, http.MethodGet, reqURL, token, nil)
	if err != nil {
		return "", err
	}

	var resp struct {
		Files []struct {
			ID           string `json:"id"`
			Name         string `json:"name"`
			MimeType     string `json:"mimeType"`
			ModifiedTime string `json:"modifiedTime"`
			WebViewLink  string `json:"webViewLink"`
		} `json:"files"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return string(data), nil
	}

	if len(resp.Files) == 0 {
		return "No files found matching query in Google Drive.", nil
	}

	var sb strings.Builder
	sb.WriteString("Google Drive Search Results:\n")
	for i, f := range resp.Files {
		link := strings.TrimSpace(f.WebViewLink)
		if link == "" && strings.TrimSpace(f.ID) != "" {
			link = fmt.Sprintf("https://drive.google.com/file/d/%s/view", f.ID)
		}
		sb.WriteString(fmt.Sprintf("%d. %s (ID: %s, Type: %s)\n   Open: %s\n", i+1, f.Name, f.ID, f.MimeType, link))
	}
	return strings.TrimSpace(sb.String()), nil
}

func (s *DriveService) ListFolder(ctx context.Context, token, folderID string) (string, error) {
	if folderID == "" {
		folderID = "root"
	}
	safeFolder := escapeDriveQuery(folderID)
	q := fmt.Sprintf("'%s' in parents and trashed = false", safeFolder)
	reqURL := fmt.Sprintf("%s/files?q=%s&fields=files(id,name,mimeType)", s.baseURL, url.QueryEscape(q))

	data, err := DoGoogleRequest(ctx, s.client, http.MethodGet, reqURL, token, nil)
	if err != nil {
		return "", err
	}

	var resp struct {
		Files []struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			MimeType string `json:"mimeType"`
		} `json:"files"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return string(data), nil
	}

	if len(resp.Files) == 0 {
		return fmt.Sprintf("Folder %s is empty.", folderID), nil
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Contents of Folder (%s):\n", folderID))
	for i, f := range resp.Files {
		sb.WriteString(fmt.Sprintf("%d. %s (ID: %s)\n", i+1, f.Name, f.ID))
	}
	return strings.TrimSpace(sb.String()), nil
}

type driveFileMeta struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	MimeType    string `json:"mimeType"`
	Size        string `json:"size"`
	Description string `json:"description"`
	WebViewLink string `json:"webViewLink"`
}

func formatDriveMetadataSummary(meta driveFileMeta, raw []byte) string {
	if meta.ID == "" && meta.Name == "" && meta.MimeType == "" {
		return fmt.Sprintf("File Metadata:\n%s", string(raw))
	}
	var sb strings.Builder
	sb.WriteString("File Metadata:\n")
	if meta.Name != "" {
		sb.WriteString(fmt.Sprintf("Name: %s\n", meta.Name))
	}
	if meta.ID != "" {
		sb.WriteString(fmt.Sprintf("ID: %s\n", meta.ID))
	}
	if meta.MimeType != "" {
		sb.WriteString(fmt.Sprintf("Type: %s\n", meta.MimeType))
	}
	if meta.Size != "" {
		sb.WriteString(fmt.Sprintf("Size: %s bytes\n", meta.Size))
	}
	if meta.Description != "" {
		sb.WriteString(fmt.Sprintf("Description: %s\n", meta.Description))
	}
	if meta.WebViewLink != "" {
		sb.WriteString(fmt.Sprintf("Link: %s\n", meta.WebViewLink))
	}
	return strings.TrimSpace(sb.String())
}

func (s *DriveService) SearchByMime(ctx context.Context, token, query, mimeType string) ([]driveFileMeta, error) {
	var parts []string
	parts = append(parts, "trashed = false")
	if strings.TrimSpace(query) != "" {
		parts = append(parts, fmt.Sprintf("name contains '%s'", escapeDriveQuery(strings.TrimSpace(query))))
	}
	if strings.TrimSpace(mimeType) != "" {
		parts = append(parts, fmt.Sprintf("mimeType = '%s'", escapeDriveQuery(strings.TrimSpace(mimeType))))
	}
	reqURL := fmt.Sprintf("%s/files?pageSize=10&orderBy=%s&q=%s&fields=files(id,name,mimeType,modifiedTime,size,webViewLink)",
		s.baseURL, url.QueryEscape("modifiedTime desc"), url.QueryEscape(strings.Join(parts, " and ")))

	data, err := DoGoogleRequest(ctx, s.client, http.MethodGet, reqURL, token, nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Files []driveFileMeta `json:"files"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}
	return resp.Files, nil
}

func (s *DriveService) resolveSingleFileByQuery(ctx context.Context, token, query, mimeType string) (string, *driveFileMeta, error) {
	files, err := s.SearchByMime(ctx, token, query, mimeType)
	if err != nil {
		return "", nil, err
	}
	if len(files) == 0 {
		return "", nil, fmt.Errorf("no file found in Google Drive matching %q", query)
	}
	target := strings.ToLower(strings.TrimSpace(query))
	if target != "" {
		var exact []driveFileMeta
		for _, f := range files {
			if strings.ToLower(strings.TrimSpace(f.Name)) == target {
				exact = append(exact, f)
			}
		}
		if len(exact) == 1 {
			return exact[0].ID, &exact[0], nil
		}
	}
	// When searching for a user file to send/read, prefer the top non-folder result if exact/single or clearly top modified
	var nonFolders []driveFileMeta
	for _, f := range files {
		if f.MimeType != "application/vnd.google-apps.folder" {
			nonFolders = append(nonFolders, f)
		}
	}
	if len(nonFolders) == 1 {
		return nonFolders[0].ID, &nonFolders[0], nil
	}
	if len(nonFolders) > 1 {
		var list []string
		for i, f := range nonFolders {
			if i >= 5 {
				break
			}
			list = append(list, fmt.Sprintf("%s (ID: %s, Type: %s)", f.Name, f.ID, f.MimeType))
		}
		return "", nil, fmt.Errorf("multiple files match %q — pick a file_id: %s", query, strings.Join(list, "; "))
	}
	return files[0].ID, &files[0], nil
}

func (s *DriveService) PrepareForChat(ctx context.Context, token, fileID, query string) (string, error) {
	fileID = strings.TrimSpace(fileID)
	var meta driveFileMeta
	if fileID == "" {
		if strings.TrimSpace(query) == "" {
			return "", fmt.Errorf("file_id or query required")
		}
		resolvedID, resolvedMeta, err := s.resolveSingleFileByQuery(ctx, token, query, "")
		if err != nil {
			return "", err
		}
		fileID = resolvedID
		if resolvedMeta != nil {
			meta = *resolvedMeta
		}
	}
	if meta.Name == "" {
		metaURL := fmt.Sprintf("%s/files/%s?fields=id,name,mimeType,size,description,webViewLink", s.baseURL, url.PathEscape(fileID))
		metaData, err := DoGoogleRequest(ctx, s.client, http.MethodGet, metaURL, token, nil)
		if err != nil {
			return "", err
		}
		_ = json.Unmarshal(metaData, &meta)
	}
	if meta.MimeType == "application/vnd.google-apps.folder" {
		return "", fmt.Errorf("%q is a Google Drive folder, not a sendable file — use list_folder to inspect its files", meta.Name)
	}
	link := strings.TrimSpace(meta.WebViewLink)
	if link == "" {
		link = fmt.Sprintf("https://drive.google.com/file/d/%s/view", fileID)
	}
	name := strings.TrimSpace(meta.Name)
	if name == "" {
		name = fileID
	}
	return fmt.Sprintf("Prepared Google Drive file %q (%s) for direct WhatsApp delivery.\n[DRIVE_FILE:%s]\nLink: %s", name, meta.MimeType, fileID, link), nil
}

func isExtractableBinaryDocMime(mimeType, name string) bool {
	m := strings.ToLower(strings.TrimSpace(mimeType))
	if idx := strings.Index(m, ";"); idx != -1 {
		m = strings.TrimSpace(m[:idx])
	}
	switch m {
	case "application/pdf",
		"application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		"application/vnd.openxmlformats-officedocument.presentationml.presentation":
		return true
	}
	lowName := strings.ToLower(strings.TrimSpace(name))
	return strings.HasSuffix(lowName, ".pdf") || strings.HasSuffix(lowName, ".docx") ||
		strings.HasSuffix(lowName, ".xlsx") || strings.HasSuffix(lowName, ".pptx")
}

func (s *DriveService) ReadFile(ctx context.Context, token, fileID string) (string, error) {
	if strings.TrimSpace(fileID) == "" {
		return "", fmt.Errorf("file_id parameter required")
	}

	// Fetch metadata first to inspect mimeType and propagate auth/API errors immediately
	metaURL := fmt.Sprintf("%s/files/%s?fields=id,name,mimeType,size,description,webViewLink", s.baseURL, url.PathEscape(fileID))
	metaData, metaErr := DoGoogleRequest(ctx, s.client, http.MethodGet, metaURL, token, nil)
	if metaErr != nil {
		return "", metaErr
	}

	var meta driveFileMeta
	_ = json.Unmarshal(metaData, &meta)

	switch meta.MimeType {
	case "application/vnd.google-apps.document", "application/vnd.google-apps.presentation":
		exportURL := fmt.Sprintf("%s/files/%s/export?mimeType=%s", s.baseURL, url.PathEscape(fileID), url.QueryEscape("text/plain"))
		exportData, err := DoGoogleRequest(ctx, s.client, http.MethodGet, exportURL, token, nil)
		if err != nil {
			return "", fmt.Errorf("drive export failed: %w", err)
		}
		return string(exportData), nil
	case "application/vnd.google-apps.spreadsheet":
		exportURL := fmt.Sprintf("%s/files/%s/export?mimeType=%s", s.baseURL, url.PathEscape(fileID), url.QueryEscape("text/csv"))
		exportData, err := DoGoogleRequest(ctx, s.client, http.MethodGet, exportURL, token, nil)
		if err != nil {
			return "", fmt.Errorf("drive export failed: %w", err)
		}
		return string(exportData), nil
	}

	if strings.HasPrefix(meta.MimeType, "application/vnd.google-apps.") {
		return formatDriveMetadataSummary(meta, metaData), nil
	}

	if !isTextReadableMimeType(meta.MimeType) {
		if s.docTextExtractor != nil && isExtractableBinaryDocMime(meta.MimeType, meta.Name) {
			reqURL := fmt.Sprintf("%s/files/%s?alt=media", s.baseURL, url.PathEscape(fileID))
			if rawData, dErr := DoGoogleRequest(ctx, s.client, http.MethodGet, reqURL, token, nil); dErr == nil && len(rawData) > 0 {
				if extracted := strings.TrimSpace(s.docTextExtractor(rawData, meta.Name, 7)); extracted != "" {
					return formatDriveMetadataSummary(meta, metaData) + "\n\nExtracted Document Text:\n" + extracted, nil
				}
			}
		}
		return formatDriveMetadataSummary(meta, metaData), nil
	}

	reqURL := fmt.Sprintf("%s/files/%s?alt=media", s.baseURL, url.PathEscape(fileID))
	data, err := DoGoogleRequest(ctx, s.client, http.MethodGet, reqURL, token, nil)
	if err != nil {
		return "", err
	}

	return string(data), nil
}

// DownloadFile fetches the binary payload of a Drive file (exporting Workspace Docs/Sheets/Slides as PDF)
// for direct WhatsApp media/document delivery.
func (s *DriveService) DownloadFile(ctx context.Context, token, fileID string) (fileName, mimeType string, data []byte, webViewLink string, err error) {
	fileID = strings.TrimSpace(fileID)
	if fileID == "" {
		return "", "", nil, "", fmt.Errorf("file_id required")
	}
	metaURL := fmt.Sprintf("%s/files/%s?fields=id,name,mimeType,size,webViewLink", s.baseURL, url.PathEscape(fileID))
	metaData, metaErr := DoGoogleRequest(ctx, s.client, http.MethodGet, metaURL, token, nil)
	if metaErr != nil {
		return "", "", nil, "", metaErr
	}
	var meta driveFileMeta
	if err := json.Unmarshal(metaData, &meta); err != nil {
		return "", "", nil, "", err
	}
	if meta.MimeType == "application/vnd.google-apps.folder" {
		return "", "", nil, "", fmt.Errorf("cannot download a Google Drive folder as a file")
	}

	fileName = strings.TrimSpace(meta.Name)
	if fileName == "" {
		fileName = fileID
	}
	mimeType = strings.TrimSpace(meta.MimeType)
	webViewLink = strings.TrimSpace(meta.WebViewLink)
	if webViewLink == "" {
		webViewLink = fmt.Sprintf("https://drive.google.com/file/d/%s/view", fileID)
	}

	var dlURL string
	if strings.HasPrefix(mimeType, "application/vnd.google-apps.") {
		mimeType = "application/pdf"
		if !strings.HasSuffix(strings.ToLower(fileName), ".pdf") {
			fileName += ".pdf"
		}
		dlURL = fmt.Sprintf("%s/files/%s/export?mimeType=%s", s.baseURL, url.PathEscape(fileID), url.QueryEscape("application/pdf"))
	} else {
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
		dlURL = fmt.Sprintf("%s/files/%s?alt=media", s.baseURL, url.PathEscape(fileID))
	}

	data, err = DoGoogleRequest(ctx, s.client, http.MethodGet, dlURL, token, nil)
	if err != nil {
		return fileName, mimeType, nil, webViewLink, err
	}
	return fileName, mimeType, data, webViewLink, nil
}

func (s *DriveService) CreateFolder(ctx context.Context, token, name, parentID string) (string, error) {
	if name == "" {
		name = "New Folder"
	}

	payload := map[string]interface{}{
		"name":     name,
		"mimeType": "application/vnd.google-apps.folder",
	}
	if parentID != "" {
		payload["parents"] = []string{parentID}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("drive create_folder marshal failed: %w", err)
	}
	reqURL := fmt.Sprintf("%s/files?fields=id,name,webViewLink", s.baseURL)
	data, err := DoGoogleRequest(ctx, s.client, http.MethodPost, reqURL, token, body)
	if err != nil {
		return "", fmt.Errorf("drive create_folder failed: %w", err)
	}

	var resp struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		WebViewLink string `json:"webViewLink"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return "", fmt.Errorf("drive create_folder parse failed: %w", err)
	}
	if strings.TrimSpace(resp.ID) == "" {
		return "", fmt.Errorf("drive create_folder failed: API returned empty folder ID")
	}
	link := strings.TrimSpace(resp.WebViewLink)
	if link == "" {
		link = fmt.Sprintf("https://drive.google.com/drive/folders/%s", resp.ID)
	}

	return fmt.Sprintf("Drive folder '%s' created successfully (ID: %s).\nLink: %s", resp.Name, resp.ID, link), nil
}

func (s *DriveService) UploadFile(ctx context.Context, token, name, content, mimeType, parentID string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", fmt.Errorf("drive upload_file failed: file name required")
	}
	mimeType = sanitizeDriveMimeType(mimeType)

	meta := map[string]interface{}{
		"name":     name,
		"mimeType": mimeType,
	}
	if parentID != "" {
		meta["parents"] = []string{parentID}
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		return "", fmt.Errorf("drive upload_file marshal failed: %w", err)
	}

	uploadBase := strings.Replace(s.baseURL, "https://www.googleapis.com/drive/v3", "https://www.googleapis.com/upload/drive/v3", 1)
	boundary := randomDriveBoundary()
	var bodyBuilder strings.Builder
	bodyBuilder.WriteString("--" + boundary + "\r\n")
	bodyBuilder.WriteString("Content-Type: application/json; charset=UTF-8\r\n\r\n")
	bodyBuilder.Write(metaBytes)
	bodyBuilder.WriteString("\r\n--" + boundary + "\r\n")
	bodyBuilder.WriteString("Content-Type: " + mimeType + "\r\n\r\n")
	bodyBuilder.WriteString(content)
	bodyBuilder.WriteString("\r\n--" + boundary + "--")

	reqURL := fmt.Sprintf("%s/files?uploadType=multipart&fields=id,name,webViewLink", uploadBase)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, strings.NewReader(bodyBuilder.String()))
	if err != nil {
		return "", fmt.Errorf("drive upload_file request failed: %w", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "multipart/related; boundary="+boundary)

	client := s.client
	if client == nil {
		client = defaultGoogleHTTPClient
	}
	httpResp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("drive upload_file failed: %w", err)
	}
	defer httpResp.Body.Close()

	respBytes, err := readBoundedBody(httpResp.Body, MaxGoogleResponseBytes)
	if err != nil {
		return "", fmt.Errorf("drive upload_file read response failed: %w", err)
	}
	if err := CheckGoogleAPIResponse(httpResp, respBytes); err != nil {
		return "", fmt.Errorf("drive upload_file failed: %w", err)
	}

	var resp struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		WebViewLink string `json:"webViewLink"`
	}
	if err := json.Unmarshal(respBytes, &resp); err != nil {
		return "", fmt.Errorf("drive upload_file parse failed: %w", err)
	}
	if strings.TrimSpace(resp.ID) == "" {
		return "", fmt.Errorf("drive upload_file failed: API returned empty file ID")
	}
	link := strings.TrimSpace(resp.WebViewLink)
	if link == "" {
		link = fmt.Sprintf("https://drive.google.com/file/d/%s/view", resp.ID)
	}
	return fmt.Sprintf("File '%s' uploaded to Google Drive (ID: %s).\nLink: %s", resp.Name, resp.ID, link), nil
}

func (s *DriveService) MoveFile(ctx context.Context, token, fileID, newFolderID, oldFolderID string) (string, error) {
	if fileID == "" || newFolderID == "" {
		return "", fmt.Errorf("file_id and new_folder_id are required")
	}

	reqURL := fmt.Sprintf("%s/files/%s?addParents=%s&fields=id,name,webViewLink", s.baseURL, url.PathEscape(fileID), url.QueryEscape(newFolderID))
	if oldFolderID != "" {
		reqURL += fmt.Sprintf("&removeParents=%s", url.QueryEscape(oldFolderID))
	}

	data, err := DoGoogleRequest(ctx, s.client, http.MethodPatch, reqURL, token, nil)
	if err != nil {
		return "", fmt.Errorf("drive move_file failed: %w", err)
	}
	var resp struct {
		ID          string `json:"id"`
		WebViewLink string `json:"webViewLink"`
	}
	_ = json.Unmarshal(data, &resp)
	link := strings.TrimSpace(resp.WebViewLink)
	if link == "" {
		link = fmt.Sprintf("https://drive.google.com/file/d/%s/view", fileID)
	}

	return fmt.Sprintf("File %s moved successfully to folder %s.\nLink: %s", fileID, newFolderID, link), nil
}

func (s *DriveService) ShareFile(ctx context.Context, token, fileID, email, role string) (string, error) {
	if fileID == "" || email == "" {
		return "", fmt.Errorf("file_id and email are required")
	}
	if role == "" {
		role = "reader"
	}

	payload := map[string]interface{}{
		"role":         role,
		"type":         "user",
		"emailAddress": email,
	}

	body, _ := json.Marshal(payload)
	reqURL := fmt.Sprintf("%s/files/%s/permissions?fields=id,role,type,emailAddress", s.baseURL, url.PathEscape(fileID))
	_, err := DoGoogleRequest(ctx, s.client, http.MethodPost, reqURL, token, body)
	if err != nil {
		return "", fmt.Errorf("drive share_file failed: %w", err)
	}

	link := fmt.Sprintf("https://drive.google.com/file/d/%s/view", fileID)
	return fmt.Sprintf("File %s shared successfully with %s (role: %s).\nLink: %s", fileID, email, role, link), nil
}

func (s *DriveService) RenameFile(ctx context.Context, token, fileID, newName string) (string, error) {
	if strings.TrimSpace(fileID) == "" || strings.TrimSpace(newName) == "" {
		return "", fmt.Errorf("file_id and new_name are required")
	}
	payload := map[string]interface{}{"name": strings.TrimSpace(newName)}
	body, _ := json.Marshal(payload)
	reqURL := fmt.Sprintf("%s/files/%s?fields=id,name,webViewLink", s.baseURL, url.PathEscape(fileID))
	data, err := DoGoogleRequest(ctx, s.client, http.MethodPatch, reqURL, token, body)
	if err != nil {
		return "", fmt.Errorf("drive rename_file failed: %w", err)
	}
	var resp struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		WebViewLink string `json:"webViewLink"`
	}
	_ = json.Unmarshal(data, &resp)
	link := strings.TrimSpace(resp.WebViewLink)
	if link == "" {
		link = fmt.Sprintf("https://drive.google.com/file/d/%s/view", fileID)
	}
	finalName := strings.TrimSpace(resp.Name)
	if finalName == "" {
		finalName = strings.TrimSpace(newName)
	}
	return fmt.Sprintf("Renamed file %s to '%s'.\nLink: %s", fileID, finalName, link), nil
}

func (s *DriveService) DeleteFile(ctx context.Context, token, fileID string) (string, error) {
	if strings.TrimSpace(fileID) == "" {
		return "", fmt.Errorf("file_id is required")
	}
	reqURL := fmt.Sprintf("%s/files/%s", s.baseURL, url.PathEscape(fileID))
	if _, err := DoGoogleRequest(ctx, s.client, http.MethodDelete, reqURL, token, nil); err != nil {
		return "", fmt.Errorf("drive delete_file failed: %w", err)
	}
	return fmt.Sprintf("File %s deleted from Google Drive.", fileID), nil
}
