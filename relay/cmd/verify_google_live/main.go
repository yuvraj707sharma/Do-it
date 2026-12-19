package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"duit.company/relay/internal/config"
	"duit.company/relay/internal/sentinel"
	"duit.company/relay/internal/session"
	"duit.company/relay/internal/store"
	"duit.company/relay/internal/tools"
	_ "github.com/go-sql-driver/mysql"
)

func init() {
	time.Local = time.FixedZone("IST", 5*3600+1800)
	_ = os.Setenv("TZ", "Asia/Kolkata")
	if os.Getenv("SSL_CERT_FILE") == "" {
		for _, cp := range []string{
			"/data/data/com.termux/files/usr/etc/tls/cert.pem",
			"/data/data/com.termux/files/usr/var/lib/proot-distro/containers/debian/rootfs/etc/ssl/certs/ca-certificates.crt",
			"/etc/ssl/certs/ca-certificates.crt",
		} {
			if _, err := os.Stat(cp); err == nil {
				_ = os.Setenv("SSL_CERT_FILE", cp)
				break
			}
		}
	}
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			d := net.Dialer{Timeout: 5 * time.Second}
			conn, err := d.DialContext(ctx, "udp", "1.1.1.1:53")
			if err != nil {
				return d.DialContext(ctx, "udp", "8.8.8.8:53")
			}
			return conn, nil
		},
	}
}

type stepResult struct {
	Service string
	Op      string
	OK      bool
	Detail  string
}

func main() {
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		if _, err := os.Stat(filepath.Join(exeDir, ".env")); err == nil {
			_ = os.Chdir(exeDir)
		}
	}
	if _, err := os.Stat("/data/data/com.termux/files/usr/var/lib/proot-distro/containers/debian/rootfs/root/duit_app/.env"); err == nil {
		_ = os.Chdir("/data/data/com.termux/files/usr/var/lib/proot-distro/containers/debian/rootfs/root/duit_app")
	}

	cfg, err := config.LoadFromEnv()
	if err != nil {
		log.Fatalf("LoadFromEnv failed: %v", err)
	}
	if cfg.TiDBDSN == "" || cfg.TokenEncryptionKey == "" {
		log.Fatalf("TIDB_DSN or TOKEN_ENCRYPTION_KEY missing")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	db, err := sql.Open("mysql", cfg.TiDBDSN)
	if err != nil {
		log.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()
	if err := db.PingContext(ctx); err != nil {
		log.Fatalf("db.Ping: %v", err)
	}

	st := store.NewStore(db, store.DefaultTiDBPoolConfig(cfg.TiDBDSN))
	vault, err := sentinel.NewVaultFromSecret(cfg.TokenEncryptionKey)
	if err != nil {
		log.Fatalf("NewVaultFromSecret: %v", err)
	}
	vault.SetStore(st)

	// Find candidate users with stored Google OAuth tokens in TiDB.
	rows, err := db.QueryContext(ctx, `SELECT user_id FROM duit_vault_tokens WHERE provider = 'google' ORDER BY updated_at DESC`)
	if err != nil {
		log.Fatalf("query duit_vault_tokens: %v", err)
	}
	var users []string
	for rows.Next() {
		var u string
		if rows.Scan(&u) == nil && u != "" {
			users = append(users, u)
		}
	}
	rows.Close()
	fmt.Printf("Connected Google users in TiDB: %d -> %v\n", len(users), users)
	if len(users) == 0 {
		log.Fatalf("No Google OAuth tokens stored in duit_oauth_tokens")
	}

	targetUser := os.Getenv("VERIFY_USER")
	if targetUser == "" {
		// Prefer ADMIN_PHONE / PRIMARY_USER_PHONE if present, else first active valid token.
		for _, candidate := range []string{cfg.AdminPhone, cfg.PrimaryUserPhone} {
			for _, u := range users {
				if store.NormalizePhone(candidate) == store.NormalizePhone(u) {
					targetUser = u
					break
				}
			}
			if targetUser != "" {
				break
			}
		}
	}

	tmpBot := session.NewDefaultBotSession(nil, nil, st)
	tmpBot.SetVault(vault)
	tmpBot.SetGoogleCredentials(cfg.GoogleClientID, cfg.GoogleClientSecret)
	mgr := tmpBot.GetToolManager()

	var activeToken string
	if targetUser != "" {
		if tok, err := mgr.GetGoogleAccessToken(ctx, targetUser); err == nil && tok != "" {
			activeToken = tok
		} else {
			fmt.Printf("Preferred user %s token refresh check failed: %v\n", targetUser, err)
			targetUser = ""
		}
	}
	if targetUser == "" {
		for _, u := range users {
			tok, tErr := mgr.GetGoogleAccessToken(ctx, u)
			if tErr == nil && tok != "" {
				targetUser = u
				activeToken = tok
				break
			}
			fmt.Printf("User %s token skipped (%v)\n", u, tErr)
		}
	}
	if targetUser == "" || activeToken == "" {
		log.Fatalf("No valid refreshable Google OAuth token found for any user")
	}

	tokData, _ := vault.RetrieveOAuthToken(ctx, targetUser, "google")
	scopes := ""
	if tokData != nil {
		scopes = tokData.Scope
	}
	fmt.Printf("Testing live Google Workspace APIs using user=%s\nGranted scopes: %s\n\n", targetUser, scopes)

	// Fetch Gmail profile email (so send_email & share_file safely target owner's own address only).
	selfEmail := fetchGmailProfileEmail(ctx, activeToken)
	fmt.Printf("Resolved owner Gmail address: %s\n\n", selfEmail)

	var results []stepResult
	record := func(svc, op string, out string, err error) string {
		if err != nil {
			fmt.Printf("[FAIL] %-10s | %-24s | err=%v\n", svc, op, err)
			results = append(results, stepResult{Service: svc, Op: op, OK: false, Detail: err.Error()})
			return ""
		}
		short := strings.ReplaceAll(strings.TrimSpace(out), "\n", " | ")
		if len(short) > 150 {
			short = short[:147] + "..."
		}
		fmt.Printf("[PASS] %-10s | %-24s | %s\n", svc, op, short)
		results = append(results, stepResult{Service: svc, Op: op, OK: true, Detail: short})
		return out
	}

	var rnd [3]byte
	_, _ = rand.Read(rnd[:])
	tag := fmt.Sprintf("%x", rnd[:])

	// 1. GMAIL
	out, err := mgr.ExecuteAction(ctx, targetUser, "read_emails", map[string]interface{}{"limit": float64(3)})
	record("Gmail", "read_emails", out, err)
	if selfEmail != "" {
		out, err = mgr.ExecuteAction(ctx, targetUser, "send_email", map[string]interface{}{
			"to":      selfEmail,
			"subject": "[DUIT Live API Check " + tag + "]",
			"body":    "Automated live CRUD verification check. This message will be replied to, modified, and trashed immediately.",
		})
		sendRes := record("Gmail", "send_email (self)", out, err)
		sentID := extractField(sendRes, `Message ID:\s*([A-Za-z0-9_-]+)`)
		if sentID != "" {
			repOut, repErr := mgr.ExecuteAction(ctx, targetUser, "reply_email", map[string]interface{}{
				"message_id": sentID,
				"body":       "Automated reply check " + tag,
			})
			repRes := record("Gmail", "reply_email", repOut, repErr)
			repID := extractField(repRes, `Message ID:\s*([A-Za-z0-9_-]+)`)

			mOut, mErr := mgr.ExecuteAction(ctx, targetUser, "modify_email", map[string]interface{}{
				"message_id": sentID,
				"action":     "mark_read",
			})
			record("Gmail", "modify_email(mark_read)", mOut, mErr)

			tOut, tErr := mgr.ExecuteAction(ctx, targetUser, "trash_email", map[string]interface{}{"message_id": sentID})
			record("Gmail", "trash_email(orig)", tOut, tErr)
			if repID != "" {
				trOut, trErr := mgr.ExecuteAction(ctx, targetUser, "trash_email", map[string]interface{}{"message_id": repID})
				record("Gmail", "trash_email(reply)", trOut, trErr)
			}
		}
	}

	// 2. CALENDAR
	startTime := time.Now().In(time.FixedZone("IST", 5*3600+1800)).Add(5 * 24 * time.Hour).Format(time.RFC3339)
	calTitle := "__DUIT_LIVE_CHECK_" + tag
	out, err = mgr.ExecuteAction(ctx, targetUser, "create_calendar_event", map[string]interface{}{
		"title":       calTitle,
		"start_time":  startTime,
		"description": "Live verification event (auto-deleted)",
	})
	calCreate := record("Calendar", "create_calendar_event", out, err)
	calID := extractField(calCreate, `ID:\s*([A-Za-z0-9_-]+)`)
	out, err = mgr.ExecuteAction(ctx, targetUser, "list_calendar_events", map[string]interface{}{})
	record("Calendar", "list_calendar_events", out, err)
	if calID != "" {
		out, err = mgr.ExecuteAction(ctx, targetUser, "update_calendar_event", map[string]interface{}{
			"event_id": calID,
			"title":    calTitle + "_UPDATED",
		})
		record("Calendar", "update_calendar_event", out, err)

		out, err = mgr.ExecuteAction(ctx, targetUser, "delete_calendar_event", map[string]interface{}{
			"event_id": calID,
		})
		record("Calendar", "delete_calendar_event", out, err)
	}

	// 3. DRIVE
	folderName := "__duit_live_folder_" + tag
	out, err = mgr.ExecuteAction(ctx, targetUser, "drive_action", map[string]interface{}{
		"action": "create_folder",
		"name":   folderName,
	})
	fldOut := record("Drive", "create_folder", out, err)
	folderID := extractField(fldOut, `ID:\s*([A-Za-z0-9_-]+)`)

	fileName := "__duit_live_file_" + tag + ".txt"
	out, err = mgr.ExecuteAction(ctx, targetUser, "drive_action", map[string]interface{}{
		"action":    "upload_file",
		"name":      fileName,
		"content":   "DUIT live verification file content " + tag,
		"mime_type": "text/plain",
	})
	upOut := record("Drive", "upload_file", out, err)
	fileID := extractField(upOut, `ID:\s*([A-Za-z0-9_-]+)`)

	out, err = mgr.ExecuteAction(ctx, targetUser, "drive_action", map[string]interface{}{
		"action": "search",
		"query":  fileName,
	})
	record("Drive", "search", out, err)

	out, err = mgr.ExecuteAction(ctx, targetUser, "drive_action", map[string]interface{}{
		"action":    "list_folder",
		"folder_id": "root",
	})
	record("Drive", "list_folder(root)", out, err)

	if fileID != "" {
		out, err = mgr.ExecuteAction(ctx, targetUser, "drive_action", map[string]interface{}{
			"action":  "read_file",
			"file_id": fileID,
		})
		record("Drive", "read_file", out, err)

		out, err = mgr.ExecuteAction(ctx, targetUser, "drive_action", map[string]interface{}{
			"action":  "send_to_chat",
			"file_id": fileID,
		})
		record("Drive", "send_to_chat", out, err)

		// Also verify raw byte download works cleanly (exact production DownloadFile path).
		drv := tools.NewDriveService(tools.DefaultGoogleHTTPClient(), "")
		dlName, dlMime, rawBytes, _, dlErr := drv.DownloadFile(ctx, activeToken, fileID)
		record("Drive", "DownloadFile(raw)", fmt.Sprintf("%s (%s, %d bytes)", dlName, dlMime, len(rawBytes)), dlErr)

		out, err = mgr.ExecuteAction(ctx, targetUser, "drive_action", map[string]interface{}{
			"action":   "rename_file",
			"file_id":  fileID,
			"new_name": "__duit_live_renamed_" + tag + ".txt",
		})
		record("Drive", "rename_file", out, err)

		if folderID != "" {
			out, err = mgr.ExecuteAction(ctx, targetUser, "drive_action", map[string]interface{}{
				"action":        "move_file",
				"file_id":       fileID,
				"new_folder_id": folderID,
			})
			record("Drive", "move_file", out, err)
		}

		if selfEmail != "" {
			out, err = mgr.ExecuteAction(ctx, targetUser, "drive_action", map[string]interface{}{
				"action":  "share_file",
				"file_id": fileID,
				"email":   selfEmail,
				"role":    "reader",
			})
			record("Drive", "share_file(self)", out, err)
		}

		out, err = mgr.ExecuteAction(ctx, targetUser, "drive_action", map[string]interface{}{
			"action":  "delete_file",
			"file_id": fileID,
		})
		record("Drive", "delete_file(file)", out, err)
	}
	if folderID != "" {
		out, err = mgr.ExecuteAction(ctx, targetUser, "drive_action", map[string]interface{}{
			"action":  "delete_file",
			"file_id": folderID,
		})
		record("Drive", "delete_file(folder)", out, err)
	}

	// 4. DOCS
	out, err = mgr.ExecuteAction(ctx, targetUser, "docs_action", map[string]interface{}{
		"action": "create",
		"title":  "__DUIT_Live_Doc_" + tag,
		"text":   "Initial paragraph alpha.",
	})
	docOut := record("Docs", "create", out, err)
	docID := extractField(docOut, `https://docs\.google\.com/document/d/([A-Za-z0-9_-]+)`)
	if docID != "" {
		out, err = mgr.ExecuteAction(ctx, targetUser, "docs_action", map[string]interface{}{
			"action":      "append_text",
			"document_id": docID,
			"text":        "\nAppended line.",
		})
		record("Docs", "append_text", out, err)

		out, err = mgr.ExecuteAction(ctx, targetUser, "docs_action", map[string]interface{}{
			"action":      "replace_text",
			"document_id": docID,
			"target":      "alpha",
			"replacement": "beta",
		})
		record("Docs", "replace_text", out, err)

		out, err = mgr.ExecuteAction(ctx, targetUser, "docs_action", map[string]interface{}{
			"action":      "read",
			"document_id": docID,
		})
		record("Docs", "read", out, err)

		out, err = mgr.ExecuteAction(ctx, targetUser, "docs_action", map[string]interface{}{
			"action":      "delete",
			"document_id": docID,
		})
		record("Docs", "delete", out, err)
	}

	// 5. SHEETS
	out, err = mgr.ExecuteAction(ctx, targetUser, "sheets_action", map[string]interface{}{
		"action": "create",
		"title":  "__DUIT_Live_Sheet_" + tag,
		"values": [][]interface{}{{"Col1", "Col2"}, {"r1c1", "r1c2"}},
	})
	shOut := record("Sheets", "create", out, err)
	sheetID := extractField(shOut, `https://docs\.google\.com/spreadsheets/d/([A-Za-z0-9_-]+)`)
	if sheetID != "" {
		out, err = mgr.ExecuteAction(ctx, targetUser, "sheets_action", map[string]interface{}{
			"action":         "append_row",
			"spreadsheet_id": sheetID,
			"values":         []interface{}{"r2c1", "r2c2"},
		})
		record("Sheets", "append_row", out, err)

		out, err = mgr.ExecuteAction(ctx, targetUser, "sheets_action", map[string]interface{}{
			"action":         "read_range",
			"spreadsheet_id": sheetID,
			"range":          "Sheet1!A1:B5",
		})
		record("Sheets", "read_range", out, err)

		out, err = mgr.ExecuteAction(ctx, targetUser, "sheets_action", map[string]interface{}{
			"action":         "write_range",
			"spreadsheet_id": sheetID,
			"range":          "Sheet1!A1:B2",
			"values":         [][]interface{}{{"H1", "H2"}},
		})
		record("Sheets", "write_range", out, err)

		out, err = mgr.ExecuteAction(ctx, targetUser, "sheets_action", map[string]interface{}{
			"action":         "clear_range",
			"spreadsheet_id": sheetID,
			"range":          "Sheet1!A1:B2",
		})
		record("Sheets", "clear_range", out, err)

		out, err = mgr.ExecuteAction(ctx, targetUser, "sheets_action", map[string]interface{}{
			"action":         "delete",
			"spreadsheet_id": sheetID,
		})
		record("Sheets", "delete", out, err)
	}

	// 6. SLIDES
	out, err = mgr.ExecuteAction(ctx, targetUser, "slides_action", map[string]interface{}{
		"action": "create",
		"title":  "__DUIT_Live_Deck_" + tag,
	})
	slOut := record("Slides", "create", out, err)
	presID := extractField(slOut, `https://docs\.google\.com/presentation/d/([A-Za-z0-9_-]+)`)
	if presID != "" {
		out, err = mgr.ExecuteAction(ctx, targetUser, "slides_action", map[string]interface{}{
			"action":          "add_slide",
			"presentation_id": presID,
			"title":           "Live Slide Title",
			"body":            "Live slide body verification.",
		})
		record("Slides", "add_slide", out, err)

		out, err = mgr.ExecuteAction(ctx, targetUser, "slides_action", map[string]interface{}{
			"action":          "read",
			"presentation_id": presID,
		})
		record("Slides", "read", out, err)

		out, err = mgr.ExecuteAction(ctx, targetUser, "slides_action", map[string]interface{}{
			"action":          "delete",
			"presentation_id": presID,
		})
		record("Slides", "delete", out, err)
	}

	// 7. FORMS
	out, err = mgr.ExecuteAction(ctx, targetUser, "forms_action", map[string]interface{}{
		"action":    "create_with_questions",
		"title":     "__DUIT_Live_Form_" + tag,
		"questions": []string{"Name?"},
	})
	fmOut := record("Forms", "create_with_questions", out, err)
	formID := extractField(fmOut, `https://docs\.google\.com/forms/d/([A-Za-z0-9_-]+)/edit`)
	if formID == "" {
		formID = extractField(fmOut, `Form ID:\s*([A-Za-z0-9_-]+)`)
	}
	if formID != "" {
		out, err = mgr.ExecuteAction(ctx, targetUser, "forms_action", map[string]interface{}{
			"action":   "add_question",
			"form_id":  formID,
			"question": "Feedback? (Short Answer)",
		})
		record("Forms", "add_question", out, err)

		out, err = mgr.ExecuteAction(ctx, targetUser, "forms_action", map[string]interface{}{
			"action":  "get",
			"form_id": formID,
		})
		record("Forms", "get", out, err)

		out, err = mgr.ExecuteAction(ctx, targetUser, "forms_action", map[string]interface{}{
			"action":  "list_responses",
			"form_id": formID,
		})
		record("Forms", "list_responses", out, err)

		out, err = mgr.ExecuteAction(ctx, targetUser, "forms_action", map[string]interface{}{
			"action":  "delete",
			"form_id": formID,
		})
		record("Forms", "delete", out, err)
	}

	// 8. TASKS
	out, err = mgr.ExecuteAction(ctx, targetUser, "tasks_action", map[string]interface{}{
		"action": "create",
		"title":  "__DUIT_Live_Task_" + tag,
	})
	tkOut := record("Tasks", "create", out, err)
	taskID := extractField(tkOut, `Task ID:\s*([^,)\s]+)`)

	out, err = mgr.ExecuteAction(ctx, targetUser, "tasks_action", map[string]interface{}{
		"action": "list",
	})
	record("Tasks", "list", out, err)

	if taskID != "" {
		out, err = mgr.ExecuteAction(ctx, targetUser, "tasks_action", map[string]interface{}{
			"action":  "update",
			"task_id": taskID,
			"title":   "__DUIT_Live_Task_" + tag + "_UPDATED",
		})
		record("Tasks", "update", out, err)

		out, err = mgr.ExecuteAction(ctx, targetUser, "tasks_action", map[string]interface{}{
			"action":  "complete",
			"task_id": taskID,
		})
		record("Tasks", "complete", out, err)

		out, err = mgr.ExecuteAction(ctx, targetUser, "tasks_action", map[string]interface{}{
			"action":  "delete",
			"task_id": taskID,
		})
		record("Tasks", "delete", out, err)
	}

	// 9. PROACTIVE WATCHER SIGNAL COLLECTION (using nil-store ToolManager copy so real user watermarks remain untouched!)
	watchMgr := tools.NewToolManager(nil)
	signals, wErr := watchMgr.CollectWorkspaceChangeSignals(ctx, targetUser, activeToken, time.Now())
	record("Watcher", "CollectWorkspaceSignals", fmt.Sprintf("%d signal(s) scanned live across Drive/Cal/Tasks", len(signals)), wErr)

	passCnt, failCnt := 0, 0
	for _, r := range results {
		if r.OK {
			passCnt++
		} else {
			failCnt++
		}
	}
	fmt.Printf("\nSUMMARY: %d passed, %d failed (total %d live Google API operations)\n", passCnt, failCnt, len(results))
	if failCnt > 0 {
		os.Exit(2)
	}
}

func extractField(s, pattern string) string {
	re := regexp.MustCompile(pattern)
	m := re.FindStringSubmatch(s)
	if len(m) >= 2 {
		return m[1]
	}
	return ""
}

func fetchGmailProfileEmail(ctx context.Context, token string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://gmail.googleapis.com/gmail/v1/users/me/profile", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var prof struct {
		EmailAddress string `json:"emailAddress"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&prof)
	return strings.TrimSpace(prof.EmailAddress)
}
