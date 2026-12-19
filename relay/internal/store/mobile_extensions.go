package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// MobileNotification represents a proactive important message/alert delivered to the DUIT mobile inbox.
type MobileNotification struct {
	ID         string     `json:"id"`
	UserID     string     `json:"user_id"`
	Title      string     `json:"title"`
	Body       string     `json:"body"`
	Category   string     `json:"category"`   // "alert", "reminder", "briefing", "urgent", "connector"
	Priority   string     `json:"priority"`   // "high", "normal"
	ActionHint string     `json:"action_hint,omitempty"`
	ReadAt     *time.Time `json:"read_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// CustomConnectorSpec stores a dynamically registered or user-described REST/API/MCP connector per user.
type CustomConnectorSpec struct {
	ID              string    `json:"id"`
	UserID          string    `json:"user_id"`
	Name            string    `json:"name"`
	Description     string    `json:"description"`
	BaseURL         string    `json:"base_url"`
	AuthType        string    `json:"auth_type"`        // "bearer", "header", "query", "none"
	AuthHeader      string    `json:"auth_header"`      // e.g. "Authorization", "X-Api-Key"
	AuthPrefix      string    `json:"auth_prefix"`      // e.g. "Bearer"
	SecretKeyHint   string    `json:"secret_key_hint"`  // Prompt hint shown in UI when user enters credential
	SampleEndpoints string    `json:"sample_endpoints"` // JSON summary or usage instructions
	Status          string    `json:"status"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func randomHexID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%s_%d_%s", prefix, time.Now().UnixMilli(), hex.EncodeToString(b))
}

// CreateMobileNotification persists a notification for mobile push/poll delivery.
func (s *Store) CreateMobileNotification(ctx context.Context, notif *MobileNotification) (*MobileNotification, error) {
	if notif == nil {
		return nil, fmt.Errorf("notification is nil")
	}
	userID := strings.TrimSpace(notif.UserID)
	body := strings.TrimSpace(notif.Body)
	if userID == "" || body == "" {
		return nil, fmt.Errorf("user_id and body are required")
	}

	cp := *notif
	cp.UserID = userID
	cp.Body = body
	if strings.TrimSpace(cp.ID) == "" {
		cp.ID = randomHexID("notif")
	}
	cp.Title = strings.TrimSpace(cp.Title)
	if cp.Title == "" {
		cp.Title = "DUIT Update"
	}
	if len(cp.Title) > 250 {
		cp.Title = cp.Title[:250]
	}
	cp.Category = strings.TrimSpace(cp.Category)
	if cp.Category == "" {
		cp.Category = "alert"
	}
	cp.Priority = strings.TrimSpace(cp.Priority)
	if cp.Priority == "" {
		cp.Priority = "high"
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		if s.inMemoryNotifications == nil {
			s.inMemoryNotifications = make(map[string][]*MobileNotification)
		}
		list := append(s.inMemoryNotifications[userID], &cp)
		if len(list) > 100 {
			list = list[len(list)-100:]
		}
		s.inMemoryNotifications[userID] = list
		s.inMemoryMu.Unlock()
	} else {
		query := `INSERT INTO duit_mobile_notifications (id, user_id, title, body, category, priority, action_hint, created_at)
		          VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
		if _, err := s.db.ExecContext(ctx, query, cp.ID, cp.UserID, cp.Title, cp.Body, cp.Category, cp.Priority, cp.ActionHint, cp.CreatedAt); err != nil {
			return nil, err
		}
	}
	out := cp
	// Mirror into cursor-synced notification outbox for No-Firebase polling.
	if payloadBytes, jErr := json.Marshal(map[string]interface{}{
		"id":          cp.ID,
		"title":       cp.Title,
		"body":        cp.Body,
		"category":    cp.Category,
		"priority":    cp.Priority,
		"action_hint": cp.ActionHint,
		"created_at":  cp.CreatedAt.UTC().Format(time.RFC3339),
	}); jErr == nil {
		_, _ = s.EnqueueNotificationOutbox(ctx, &NotificationOutboxItem{
			ID:           cp.ID,
			UserID:       cp.UserID,
			Type:         cp.Category,
			PayloadJSON:  string(payloadBytes),
			DeliverAfter: cp.CreatedAt,
			CreatedAt:    cp.CreatedAt,
		})
	}
	return &out, nil
}

// ListMobileNotifications lists recent mobile notifications for a user (newest first).
// When unreadOnly is true, returns only notifications not yet acknowledged by the app.
func (s *Store) ListMobileNotifications(ctx context.Context, userID string, unreadOnly bool, limit int) ([]*MobileNotification, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 25
	}

	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		src := s.inMemoryNotifications[userID]
		var filtered []*MobileNotification
		for _, item := range src {
			if unreadOnly && item.ReadAt != nil {
				continue
			}
			cp := *item
			filtered = append(filtered, &cp)
		}
		sort.Slice(filtered, func(i, j int) bool {
			return filtered[i].CreatedAt.After(filtered[j].CreatedAt)
		})
		if len(filtered) > limit {
			filtered = filtered[:limit]
		}
		return filtered, nil
	}

	var (
		rows *sql.Rows
		err  error
	)
	if unreadOnly {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, user_id, title, body, category, priority, action_hint, read_at, created_at
			 FROM duit_mobile_notifications
			 WHERE user_id = ? AND read_at IS NULL
			 ORDER BY created_at DESC LIMIT ?`, userID, limit)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, user_id, title, body, category, priority, action_hint, read_at, created_at
			 FROM duit_mobile_notifications
			 WHERE user_id = ?
			 ORDER BY created_at DESC LIMIT ?`, userID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []*MobileNotification
	for rows.Next() {
		var n MobileNotification
		var actionHint sql.NullString
		var readAt sql.NullTime
		if scanErr := rows.Scan(&n.ID, &n.UserID, &n.Title, &n.Body, &n.Category, &n.Priority, &actionHint, &readAt, &n.CreatedAt); scanErr != nil {
			continue
		}
		if actionHint.Valid {
			n.ActionHint = actionHint.String
		}
		if readAt.Valid {
			t := readAt.Time
			n.ReadAt = &t
		}
		result = append(result, &n)
	}
	return result, rows.Err()
}

// AckMobileNotifications marks the specified notification IDs (or all unread if ids is empty) as read.
func (s *Store) AckMobileNotifications(ctx context.Context, userID string, ids []string) error {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil
	}
	now := time.Now().UTC()

	cleanIDs := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			cleanIDs = append(cleanIDs, id)
		}
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		for _, item := range s.inMemoryNotifications[userID] {
			if len(cleanIDs) == 0 || seen[item.ID] {
				if item.ReadAt == nil {
					t := now
					item.ReadAt = &t
				}
			}
		}
		return nil
	}

	if len(cleanIDs) == 0 {
		_, err := s.db.ExecContext(ctx,
			`UPDATE duit_mobile_notifications SET read_at = ? WHERE user_id = ? AND read_at IS NULL`,
			now, userID)
		return err
	}

	placeholders := strings.Repeat("?,", len(cleanIDs))
	placeholders = strings.TrimSuffix(placeholders, ",")
	args := make([]any, 0, len(cleanIDs)+2)
	args = append(args, now, userID)
	for _, id := range cleanIDs {
		args = append(args, id)
	}
	query := fmt.Sprintf(
		`UPDATE duit_mobile_notifications SET read_at = ? WHERE user_id = ? AND id IN (%s)`,
		placeholders,
	)
	_, err := s.db.ExecContext(ctx, query, args...)
	return err
}

// UpsertCustomConnector saves or updates a per-user dynamic API/tool connector specification.
func (s *Store) UpsertCustomConnector(ctx context.Context, spec *CustomConnectorSpec) (*CustomConnectorSpec, error) {
	if spec == nil {
		return nil, fmt.Errorf("connector spec is nil")
	}
	userID := strings.TrimSpace(spec.UserID)
	id := strings.ToLower(strings.TrimSpace(spec.ID))
	if userID == "" || id == "" {
		return nil, fmt.Errorf("user_id and id are required")
	}

	cp := *spec
	cp.UserID = userID
	cp.ID = id
	cp.Name = strings.TrimSpace(cp.Name)
	if cp.Name == "" {
		cp.Name = id
	}
	cp.Description = strings.TrimSpace(cp.Description)
	cp.BaseURL = strings.TrimRight(strings.TrimSpace(cp.BaseURL), "/")
	cp.AuthType = strings.ToLower(strings.TrimSpace(cp.AuthType))
	if cp.AuthType == "" {
		cp.AuthType = "bearer"
	}
	cp.AuthHeader = strings.TrimSpace(cp.AuthHeader)
	if cp.AuthHeader == "" {
		cp.AuthHeader = "Authorization"
	}
	cp.AuthPrefix = strings.TrimSpace(cp.AuthPrefix)
	if cp.AuthType == "bearer" && cp.AuthPrefix == "" {
		cp.AuthPrefix = "Bearer"
	}
	cp.Status = strings.TrimSpace(cp.Status)
	if cp.Status == "" {
		cp.Status = "ACTIVE"
	}
	now := time.Now().UTC()
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = now
	}
	cp.UpdatedAt = now

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if s.inMemoryCustomConnectors == nil {
			s.inMemoryCustomConnectors = make(map[string][]*CustomConnectorSpec)
		}
		list := s.inMemoryCustomConnectors[userID]
		replaced := false
		for i, existing := range list {
			if existing.ID == id {
				list[i] = &cp
				replaced = true
				break
			}
		}
		if !replaced {
			list = append(list, &cp)
		}
		s.inMemoryCustomConnectors[userID] = list
		out := cp
		return &out, nil
	}

	query := `INSERT INTO duit_custom_connectors
		(id, user_id, name, description, base_url, auth_type, auth_header, auth_prefix, secret_key_hint, sample_endpoints_json, status, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE
			name = VALUES(name),
			description = VALUES(description),
			base_url = VALUES(base_url),
			auth_type = VALUES(auth_type),
			auth_header = VALUES(auth_header),
			auth_prefix = VALUES(auth_prefix),
			secret_key_hint = VALUES(secret_key_hint),
			sample_endpoints_json = VALUES(sample_endpoints_json),
			status = VALUES(status),
			updated_at = VALUES(updated_at)`
	_, err := s.db.ExecContext(ctx, query,
		cp.ID, cp.UserID, cp.Name, cp.Description, cp.BaseURL, cp.AuthType,
		cp.AuthHeader, cp.AuthPrefix, cp.SecretKeyHint, cp.SampleEndpoints,
		cp.Status, cp.CreatedAt, cp.UpdatedAt)
	if err != nil {
		return nil, err
	}
	out := cp
	return &out, nil
}

// GetCustomConnector returns a specific dynamic connector registered by a user.
func (s *Store) GetCustomConnector(ctx context.Context, userID, id string) (*CustomConnectorSpec, error) {
	list, err := s.ListCustomConnectors(ctx, userID)
	if err != nil {
		return nil, err
	}
	target := strings.ToLower(strings.TrimSpace(id))
	for _, item := range list {
		if item.ID == target {
			return item, nil
		}
	}
	return nil, nil
}

// ListCustomConnectors lists all active dynamic connectors registered for a user.
func (s *Store) ListCustomConnectors(ctx context.Context, userID string) ([]*CustomConnectorSpec, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, nil
	}
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		src := s.inMemoryCustomConnectors[userID]
		out := make([]*CustomConnectorSpec, 0, len(src))
		for _, item := range src {
			if strings.EqualFold(item.Status, "DELETED") {
				continue
			}
			cp := *item
			out = append(out, &cp)
		}
		sort.Slice(out, func(i, j int) bool {
			return out[i].ID < out[j].ID
		})
		return out, nil
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT id, user_id, name, description, base_url, auth_type, auth_header, auth_prefix, secret_key_hint, sample_endpoints_json, status, created_at, updated_at
		 FROM duit_custom_connectors
		 WHERE user_id = ? AND status != 'DELETED'
		 ORDER BY id ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*CustomConnectorSpec
	for rows.Next() {
		var c CustomConnectorSpec
		var desc, hint, samples sql.NullString
		if scanErr := rows.Scan(&c.ID, &c.UserID, &c.Name, &desc, &c.BaseURL, &c.AuthType, &c.AuthHeader, &c.AuthPrefix, &hint, &samples, &c.Status, &c.CreatedAt, &c.UpdatedAt); scanErr != nil {
			continue
		}
		if desc.Valid {
			c.Description = desc.String
		}
		if hint.Valid {
			c.SecretKeyHint = hint.String
		}
		if samples.Valid {
			c.SampleEndpoints = samples.String
		}
		out = append(out, &c)
	}
	return out, rows.Err()
}

// DeleteCustomConnector deletes (or soft-deletes) a dynamic connector specification for a user.
func (s *Store) DeleteCustomConnector(ctx context.Context, userID, id string) error {
	userID = strings.TrimSpace(userID)
	id = strings.ToLower(strings.TrimSpace(id))
	if userID == "" || id == "" {
		return nil
	}
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		src := s.inMemoryCustomConnectors[userID]
		filtered := make([]*CustomConnectorSpec, 0, len(src))
		for _, item := range src {
			if item.ID != id {
				filtered = append(filtered, item)
			}
		}
		s.inMemoryCustomConnectors[userID] = filtered
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM duit_custom_connectors WHERE user_id = ? AND id = ?`, userID, id)
	return err
}

// NotificationOutboxItem represents an offline-safe notification envelope stored for cursor sync.
type NotificationOutboxItem struct {
	ID           string     `json:"id"`
	UserID       string     `json:"user_id"`
	Type         string     `json:"type"`
	PayloadJSON  string     `json:"payload_json"`
	DeliverAfter time.Time  `json:"deliver_after"`
	AckedAt      *time.Time `json:"acked_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
}

// MobileScheduleItem represents an exact local alarm to schedule or cancel on Android.
type MobileScheduleItem struct {
	ID           string `json:"id"`
	CommitmentID string `json:"commitment_id,omitempty"`
	TaskID       string `json:"task_id,omitempty"`
	Title        string `json:"title"`
	Body         string `json:"body,omitempty"`
	FireAtEpochMs int64 `json:"fire_at_epoch_ms"`
	Action       string `json:"action"` // "upsert" | "cancel"
}

// RevokeMobileTokens revokes all mobile Bearer tokens issued at or before `before`.
func (s *Store) RevokeMobileTokens(ctx context.Context, userID string, before time.Time) (int64, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return 0, nil
	}
	beforeNs := before.UTC().UnixNano()
	if beforeNs <= 0 {
		beforeNs = time.Now().UTC().UnixNano()
	}

	s.inMemoryMu.Lock()
	if s.inMemoryRevocations == nil {
		s.inMemoryRevocations = make(map[string]int64)
	}
	if cur := s.inMemoryRevocations[uid]; beforeNs <= cur {
		beforeNs = cur + 1
	}
	s.inMemoryRevocations[uid] = beforeNs
	s.inMemoryMu.Unlock()

	if s.db == nil {
		return beforeNs, nil
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO duit_mobile_revocations (user_id, revoked_before_ns)
		 VALUES (?, ?)
		 ON DUPLICATE KEY UPDATE revoked_before_ns = GREATEST(revoked_before_ns, VALUES(revoked_before_ns)), updated_at = NOW()`,
		uid, beforeNs,
	)
	return beforeNs, err
}

// GetMobileRevokedBeforeNs returns the timestamp (Unix nanoseconds) at or before which tokens are revoked.
func (s *Store) GetMobileRevokedBeforeNs(ctx context.Context, userID string) (int64, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return 0, nil
	}
	s.inMemoryMu.RLock()
	cached := s.inMemoryRevocations[uid]
	s.inMemoryMu.RUnlock()

	if s.db == nil {
		return cached, nil
	}
	var dbVal int64
	err := s.db.QueryRowContext(ctx, `SELECT revoked_before_ns FROM duit_mobile_revocations WHERE user_id = ? LIMIT 1`, uid).Scan(&dbVal)
	if err == sql.ErrNoRows {
		return cached, nil
	}
	if err != nil {
		return cached, err
	}
	if dbVal > cached {
		s.inMemoryMu.Lock()
		if s.inMemoryRevocations == nil {
			s.inMemoryRevocations = make(map[string]int64)
		}
		if dbVal > s.inMemoryRevocations[uid] {
			s.inMemoryRevocations[uid] = dbVal
		}
		s.inMemoryMu.Unlock()
		return dbVal, nil
	}
	return cached, nil
}

// IsMobileTokenRevoked returns true if a token issued at issuedNs has been revoked.
func (s *Store) IsMobileTokenRevoked(ctx context.Context, userID string, issuedNs int64) (bool, error) {
	revokedBeforeNs, err := s.GetMobileRevokedBeforeNs(ctx, userID)
	if revokedBeforeNs <= 0 {
		return false, err
	}
	return issuedNs <= revokedBeforeNs, err
}

// DeleteUserAccount removes every row associated with userID across all DUIT tables and clears Vault tokens.
// Idempotent: calling twice on an already-deleted user returns nil. Keep token revocations intact so old tokens fail with 401.
func (s *Store) DeleteUserAccount(ctx context.Context, userID string) error {
	rawUID := strings.TrimSpace(userID)
	normUID := NormalizePhone(rawUID)
	uidSet := make([]string, 0, 2)
	if rawUID != "" {
		uidSet = append(uidSet, rawUID)
	}
	if normUID != "" && normUID != rawUID {
		uidSet = append(uidSet, normUID)
	}
	if len(uidSet) == 0 {
		return nil
	}

	s.inMemoryMu.Lock()
	for _, uid := range uidSet {
		delete(s.inMemory, uid)
		delete(s.inMemoryUsers, uid)
		delete(s.inMemoryTurns, uid)
		delete(s.inMemoryMemories, uid)
		delete(s.inMemoryDigests, uid)
		delete(s.inMemoryVIPs, uid)
		delete(s.inMemoryCaps, uid)
		delete(s.inMemorySuppress, uid)
		delete(s.inMemoryProfiles, uid)
		delete(s.inMemoryPlans, uid)
		delete(s.inMemoryFeatures, uid)
		delete(s.inMemoryArtifacts, uid)
		delete(s.inMemoryNotifications, uid)
		delete(s.inMemoryCustomConnectors, uid)
		delete(s.inMemoryStructuredMemories, uid)
		delete(s.inMemoryPeople, uid)
		delete(s.inMemoryActionLedger, uid)
		delete(s.inMemoryOutbox, uid)

		usagePrefix := uid + ":"
		for k := range s.inMemoryUsage {
			if strings.HasPrefix(k, usagePrefix) {
				delete(s.inMemoryUsage, k)
			}
		}
		for k := range s.inMemoryTokens {
			if strings.HasPrefix(k, usagePrefix) {
				delete(s.inMemoryTokens, k)
			}
		}
		markerPrefix := uid + "|"
		for k := range s.inMemoryMarkers {
			if strings.HasPrefix(k, markerPrefix) {
				delete(s.inMemoryMarkers, k)
			}
		}
		for k := range s.inMemoryTriggerStats {
			if strings.HasPrefix(k, markerPrefix) {
				delete(s.inMemoryTriggerStats, k)
			}
		}
		for k, a := range s.inMemoryAppr {
			if a != nil && a.UserID == uid {
				delete(s.inMemoryAppr, k)
			}
		}
		for k, r := range s.inMemoryOAuth {
			if r != nil && r.UserID == uid {
				delete(s.inMemoryOAuth, k)
			}
		}
		for k, t := range s.inMemoryTasks {
			if t != nil && t.UserID == uid {
				delete(s.inMemoryTasks, k)
			}
		}
		for k, c := range s.inMemoryComms {
			if c != nil && c.UserID == uid {
				delete(s.inMemoryComms, k)
			}
		}
		for k, j := range s.inMemoryAgentJobs {
			if j != nil && j.UserID == uid {
				delete(s.inMemoryAgentJobs, k)
			}
		}
	}
	s.inMemoryMu.Unlock()

	if s.db == nil {
		return nil
	}

	deleteQueries := []string{
		"DELETE FROM duit_users WHERE phone = ?",
		"DELETE FROM fastagent_users WHERE phone = ?",
		"DELETE FROM duit_daily_usage WHERE user_id = ?",
		"DELETE FROM duit_approvals WHERE user_id = ?",
		"DELETE FROM duit_vault_tokens WHERE user_id = ?",
		"DELETE FROM duit_conversation_turns WHERE user_id = ?",
		"DELETE FROM duit_feature_requests WHERE user_id = ?",
		"DELETE FROM duit_proactive_markers WHERE user_id = ?",
		"DELETE FROM duit_agent_jobs WHERE user_id = ?",
		"DELETE FROM duit_workspace_artifacts WHERE user_id = ?",
		"DELETE FROM duit_oauth_states WHERE user_id = ?",
		"DELETE FROM duit_scheduled_tasks WHERE user_id = ?",
		"DELETE FROM duit_commitments WHERE user_id = ?",
		"DELETE FROM duit_nag_suppressions WHERE user_id = ?",
		"DELETE FROM duit_user_memories WHERE user_id = ?",
		"DELETE FROM duit_user_digests WHERE user_id = ?",
		"DELETE FROM duit_companion_vips WHERE owner_phone = ?",
		"DELETE FROM duit_user_caps WHERE user_id = ?",
		"DELETE FROM duit_user_profile WHERE user_id = ?",
		"DELETE FROM duit_plans WHERE user_id = ?",
		"DELETE FROM duit_mobile_notifications WHERE user_id = ?",
		"DELETE FROM duit_notification_outbox WHERE user_id = ?",
		"DELETE FROM duit_custom_connectors WHERE user_id = ?",
		"DELETE FROM duit_memories WHERE user_id = ?",
		"DELETE FROM duit_people WHERE user_id = ?",
		"DELETE FROM duit_action_ledger WHERE user_id = ?",
		"DELETE FROM duit_trigger_stats WHERE user_id = ?",
	}
	for _, uid := range uidSet {
		for _, q := range deleteQueries {
			if _, err := s.db.ExecContext(ctx, q, uid); err != nil {
				return fmt.Errorf("delete user account (%s): %w", q, err)
			}
		}
	}
	return nil
}

// SeedDemoReviewer idempotently initializes demo_reviewer so Google Play reviewers
// see a populated, realistic assistant immediately (profile, 3 memories, 1 commitment, 1 receipt).
func (s *Store) SeedDemoReviewer(ctx context.Context) error {
	const uid = DemoReviewerUserID
	if err := s.SetUserStatus(ctx, uid, UserStatusActive); err != nil {
		return err
	}
	now := time.Now().UTC()

	if s.db == nil {
		s.inMemoryMu.Lock()
		if s.inMemoryUsers == nil {
			s.inMemoryUsers = make(map[string]*FastagentUser)
		}
		s.inMemoryUsers[uid] = &FastagentUser{
			Phone:     uid,
			Name:      "Demo Reviewer",
			Source:    "play_review",
			State:     "ACTIVE",
			CreatedAt: now,
			UpdatedAt: now,
		}
		s.inMemoryMu.Unlock()
	} else {
		_, err := s.db.ExecContext(ctx,
			`INSERT INTO fastagent_users (phone, name, source, state, approved_at)
			 VALUES (?, 'Demo Reviewer', 'play_review', 'ACTIVE', NOW())
			 ON DUPLICATE KEY UPDATE name='Demo Reviewer', state='ACTIVE', updated_at=NOW()`,
			uid,
		)
		if err != nil {
			return err
		}
	}

	_ = s.UpsertUserProfile(ctx, &UserProfile{
		UserID:          uid,
		Name:            "Demo Reviewer",
		Timezone:        "Asia/Kolkata",
		WakeTime:        "08:00",
		OnboardingStage: "COMPLETE",
	})

	demoMemories := []MemoryRecord{
		{
			ID:         "demomem0000000000000000001",
			UserID:     uid,
			Kind:       "preference",
			SubjectKey: "pref:summary_style",
			Content:    "Prefers concise bullet summaries with clear action items first",
			Confidence: 0.95,
			Importance: 4,
			Explicit:   true,
		},
		{
			ID:         "demomem0000000000000000002",
			UserID:     uid,
			Kind:       "fact",
			SubjectKey: "fact:timezone",
			Content:    "Works in Asia/Kolkata timezone and prefers morning briefings at 08:00",
			Confidence: 0.92,
			Importance: 3,
			Explicit:   true,
		},
		{
			ID:         "demomem0000000000000000003",
			UserID:     uid,
			Kind:       "people",
			SubjectKey: "person:mom",
			Content:    "Follow up with Mom regarding clinic lab reports",
			Confidence: 0.90,
			Importance: 4,
			Explicit:   true,
		},
	}
	existingMem, _ := s.RetrieveActiveMemories(ctx, uid, 10)
	if len(existingMem) == 0 {
		for _, m := range demoMemories {
			mc := m
			_, _, _ = s.MergeExtractedMemory(ctx, &mc)
		}
	}

	existingComms, _ := s.ListCommitments(ctx, uid)
	if len(existingComms) == 0 {
		tomorrow9am := time.Now().In(tidbLocIST).AddDate(0, 0, 1)
		dueIST := time.Date(tomorrow9am.Year(), tomorrow9am.Month(), tomorrow9am.Day(), 9, 0, 0, 0, tidbLocIST).UTC()
		_ = s.CreateCommitment(ctx, &Commitment{
			ID:             "demo_comm_001",
			UserID:         uid,
			Summary:        "Call Mom about dad's reports",
			DueAt:          dueIST,
			NagMin:         60,
			AckRequired:    true,
			MaxNags:        2,
			Status:         "OPEN",
			SourceType:     "explicit",
			TriggerClass:   "due_commitment",
			ReminderPolicy: "at_due",
		})
	}

	existingLedger, _ := s.ListActionLedger(ctx, uid, now.Add(-24*time.Hour), 5)
	if len(existingLedger) == 0 {
		_, _ = s.RecordActionLedger(ctx, &ActionLedgerEntry{
			ID:        "demoact0000000000000000001",
			UserID:    uid,
			ToolName:  "workspace_calendar",
			Status:    "succeeded",
			TargetID:  "demo_cal_001",
			TargetURL: "",
			Summary:   "Reviewed upcoming schedule for tomorrow morning",
			CreatedAt: now.Add(-15 * time.Minute),
		})
	}

	return nil
}

// EnqueueNotificationOutbox writes an outbox item for cursor-based mobile polling without Firebase.
func (s *Store) EnqueueNotificationOutbox(ctx context.Context, item *NotificationOutboxItem) (*NotificationOutboxItem, error) {
	if item == nil || strings.TrimSpace(item.UserID) == "" {
		return nil, nil
	}
	cp := *item
	cp.UserID = strings.TrimSpace(cp.UserID)
	if cp.ID == "" {
		cp.ID = randomHexID("outbox")
	}
	if cp.Type == "" {
		cp.Type = "alert"
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}
	if cp.DeliverAfter.IsZero() {
		cp.DeliverAfter = cp.CreatedAt
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if s.inMemoryOutbox == nil {
			s.inMemoryOutbox = make(map[string][]*NotificationOutboxItem)
		}
		list := append(s.inMemoryOutbox[cp.UserID], &cp)
		if len(list) > 100 {
			list = list[len(list)-100:]
		}
		s.inMemoryOutbox[cp.UserID] = list
		out := cp
		return &out, nil
	}

	_, err := s.db.ExecContext(ctx,
		`INSERT INTO duit_notification_outbox (id, user_id, type, payload_json, deliver_after, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON DUPLICATE KEY UPDATE payload_json = VALUES(payload_json), deliver_after = VALUES(deliver_after)`,
		cp.ID, cp.UserID, cp.Type, cp.PayloadJSON, cp.DeliverAfter.UTC(), cp.CreatedAt.UTC(),
	)
	if err != nil {
		return nil, err
	}
	out := cp
	return &out, nil
}

// ListNotificationOutboxSince returns due unacked (or post-cursor) outbox items and cleans acked items >7d old.
func (s *Store) ListNotificationOutboxSince(ctx context.Context, userID string, since time.Time, limit int) ([]*NotificationOutboxItem, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	now := time.Now().UTC()

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		src := s.inMemoryOutbox[uid]
		kept := make([]*NotificationOutboxItem, 0, len(src))
		var out []*NotificationOutboxItem
		cutoffClean := now.Add(-7 * 24 * time.Hour)
		for _, item := range src {
			if item.AckedAt != nil && item.AckedAt.Before(cutoffClean) {
				continue
			}
			kept = append(kept, item)
			if item.AckedAt != nil || item.DeliverAfter.After(now) {
				continue
			}
			if !since.IsZero() && !item.CreatedAt.After(since) {
				continue
			}
			cp := *item
			out = append(out, &cp)
		}
		s.inMemoryOutbox[uid] = kept
		sort.Slice(out, func(i, j int) bool {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		})
		if len(out) > limit {
			out = out[:limit]
		}
		return out, nil
	}

	// Best-effort 7-day acked cleanup
	_, _ = s.db.ExecContext(ctx, `DELETE FROM duit_notification_outbox WHERE user_id = ? AND acked_at IS NOT NULL AND acked_at < ?`, uid, now.Add(-7*24*time.Hour))

	var rows *sql.Rows
	var err error
	if since.IsZero() {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, user_id, type, payload_json, deliver_after, acked_at, created_at
			 FROM duit_notification_outbox
			 WHERE user_id = ? AND acked_at IS NULL AND deliver_after <= ?
			 ORDER BY created_at ASC LIMIT ?`,
			uid, now, limit,
		)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, user_id, type, payload_json, deliver_after, acked_at, created_at
			 FROM duit_notification_outbox
			 WHERE user_id = ? AND acked_at IS NULL AND deliver_after <= ? AND created_at > ?
			 ORDER BY created_at ASC LIMIT ?`,
			uid, now, since.UTC(), limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*NotificationOutboxItem
	for rows.Next() {
		var item NotificationOutboxItem
		var acked sql.NullTime
		if scanErr := rows.Scan(&item.ID, &item.UserID, &item.Type, &item.PayloadJSON, &item.DeliverAfter, &acked, &item.CreatedAt); scanErr != nil {
			continue
		}
		if acked.Valid {
			t := acked.Time
			item.AckedAt = &t
		}
		out = append(out, &item)
	}
	return out, rows.Err()
}

// AckNotificationOutbox marks outbox items as delivered/acknowledged.
func (s *Store) AckNotificationOutbox(ctx context.Context, userID string, ids []string) error {
	uid := strings.TrimSpace(userID)
	if uid == "" || len(ids) == 0 {
		return nil
	}
	now := time.Now().UTC()
	seen := make(map[string]bool, len(ids))
	cleanIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			cleanIDs = append(cleanIDs, id)
		}
	}
	if len(cleanIDs) == 0 {
		return nil
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		for _, item := range s.inMemoryOutbox[uid] {
			if seen[item.ID] && item.AckedAt == nil {
				t := now
				item.AckedAt = &t
			}
		}
		return nil
	}

	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(cleanIDs)), ",")
	args := make([]any, 0, len(cleanIDs)+2)
	args = append(args, now, uid)
	for _, id := range cleanIDs {
		args = append(args, id)
	}
	query := fmt.Sprintf(`UPDATE duit_notification_outbox SET acked_at = ? WHERE user_id = ? AND id IN (%s)`, placeholders)
	_, err := s.db.ExecContext(ctx, query, args...)
	return err
}

// CollectMobileScheduleDelta returns upcoming local exact-alarm schedule items (tasks + open commitments) for userID.
func (s *Store) CollectMobileScheduleDelta(ctx context.Context, userID string, limit int) []MobileScheduleItem {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return nil
	}
	if limit <= 0 || limit > 40 {
		limit = 20
	}
	now := time.Now().UTC()
	var out []MobileScheduleItem
	if tasks, err := s.ListScheduledTasks(ctx, uid); err == nil {
		for _, t := range tasks {
			if t == nil || t.Status != "PENDING" || !t.DueAt.After(now.Add(-5*time.Minute)) {
				continue
			}
			out = append(out, MobileScheduleItem{
				ID:            "task:" + t.ID,
				TaskID:        t.ID,
				Title:         t.Title,
				Body:          "Scheduled reminder from DUIT",
				FireAtEpochMs: t.DueAt.UnixMilli(),
				Action:        "upsert",
			})
		}
	}
	if comms, err := s.ListCommitments(ctx, uid); err == nil {
		for _, c := range comms {
			if c == nil || c.Status != "OPEN" || !c.DueAt.After(now.Add(-5*time.Minute)) {
				continue
			}
			out = append(out, MobileScheduleItem{
				ID:            "comm:" + c.ID,
				CommitmentID:  c.ID,
				Title:         c.Summary,
				Body:          "Open commitment due",
				FireAtEpochMs: c.DueAt.UnixMilli(),
				Action:        "upsert",
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].FireAtEpochMs < out[j].FireAtEpochMs
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
