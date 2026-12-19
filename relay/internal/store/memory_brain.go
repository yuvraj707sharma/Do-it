package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// MemoryRecord represents a structured, confidence-scored entry in DUIT's Memory Brain.
type MemoryRecord struct {
	ID              string     `json:"id"`
	UserID          string     `json:"user_id"`
	Kind            string     `json:"kind"` // fact | preference | people | procedural | style | journal
	SubjectKey      string     `json:"subject_key"`
	Content         string     `json:"content"`
	Confidence      float64    `json:"confidence"`
	Importance      int        `json:"importance"`
	LockedByUser    bool       `json:"locked_by_user"`
	Status          string     `json:"status"` // active | superseded | expired | suppressed
	SourceTurnID    string     `json:"source_turn_id,omitempty"`
	Explicit        bool       `json:"explicit"`
	LastConfirmedAt time.Time  `json:"last_confirmed_at"`
	ExpiresAt       *time.Time `json:"expires_at,omitempty"`
	ContentHash     []byte     `json:"-"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// PersonRecord represents a structured entry in the per-user People Graph.
type PersonRecord struct {
	ID              string    `json:"id"`
	UserID          string    `json:"user_id"`
	CanonicalName   string    `json:"canonical_name"`
	NormalizedName  string    `json:"normalized_name"`
	Relation        string    `json:"relation"`
	Context         string    `json:"context"`
	BirthdayMD      string    `json:"birthday_md,omitempty"`
	Importance      int       `json:"importance"`
	Aliases         []string  `json:"aliases,omitempty"`
	LastMentionedAt time.Time `json:"last_mentioned_at"`
}

// TriggerStat tracks per-user dismissal demotions for proactive scheduler trigger classes.
type TriggerStat struct {
	UserID        string     `json:"user_id"`
	TriggerClass  string     `json:"trigger_class"`
	DismissCount  int        `json:"dismiss_count"`
	LastDismissAt *time.Time `json:"last_dismiss_at,omitempty"`
	DemotedUntil  *time.Time `json:"demoted_until,omitempty"`
}

func newBrainID26() string {
	nowMs := uint64(time.Now().UnixMilli())
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	// 10 hex timestamp chars + 16 hex random chars = 26 chars (strictly <= VARCHAR(26))
	return strings.ToUpper(fmt.Sprintf("%010x%s", nowMs&0xffffffffff, hex.EncodeToString(b)))
}

// NormalizeMemorySubject creates a canonical subject_key like "person:mom" or "pref:flight_time".
func NormalizeMemorySubject(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.Join(strings.Fields(s), "_")
	if len(s) > 120 {
		s = s[:120]
	}
	if s == "" {
		return "general"
	}
	return s
}

// HashMemoryContent returns the SHA-256 digest of normalized content (punctuation-trimmed, whitespace-collapsed, lowercased).
func HashMemoryContent(content string) []byte {
	norm := strings.ToLower(strings.TrimSpace(content))
	norm = strings.Join(strings.Fields(norm), " ")
	sum := sha256.Sum256([]byte(norm))
	return sum[:]
}

func clampConfidence(c float64) float64 {
	if c < 0.05 {
		return 0.05
	}
	if c > 0.99 {
		return 0.99
	}
	return math.Round(c*100) / 100
}

func normalizeKind(k string) string {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "fact", "preference", "people", "procedural", "style", "journal":
		return strings.ToLower(strings.TrimSpace(k))
	case "person":
		return "people"
	default:
		return "fact"
	}
}

// MergeExtractedMemory applies DUIT's deterministic memory merge invariants:
// 1. Same content_hash -> bump last_confirmed_at & confidence +0.05 (cap 0.99); suppressed stays suppressed unless explicit.
// 2. Same subject_key -> explicit supersedes old active; inferred cannot overwrite locked or explicit active rows.
// 3. Inferred & confidence < 0.7 -> expires_at = now + 90 days. Locked rows never expire.
func (s *Store) MergeExtractedMemory(ctx context.Context, in *MemoryRecord) (*MemoryRecord, string, error) {
	if in == nil {
		return nil, "", errors.New("memory record is nil")
	}
	userID := NormalizePhone(in.UserID)
	content := strings.TrimSpace(in.Content)
	if userID == "" || content == "" {
		return nil, "", errors.New("user_id and content are required")
	}

	now := time.Now().UTC()
	if !in.LastConfirmedAt.IsZero() {
		now = in.LastConfirmedAt.UTC()
	}

	rec := *in
	rec.UserID = userID
	rec.Kind = normalizeKind(rec.Kind)
	rec.SubjectKey = NormalizeMemorySubject(rec.SubjectKey)
	rec.Content = content
	rec.Confidence = clampConfidence(rec.Confidence)
	if rec.Importance < 1 || rec.Importance > 5 {
		rec.Importance = 3
	}
	if rec.LockedByUser {
		rec.Explicit = true
		if rec.Confidence < 0.90 {
			rec.Confidence = 0.95
		}
	}
	if len(rec.SourceTurnID) > 26 {
		rec.SourceTurnID = rec.SourceTurnID[:26]
	}
	rec.ContentHash = HashMemoryContent(content)
	rec.Status = "active"
	rec.LastConfirmedAt = now
	rec.UpdatedAt = now
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	if !rec.Explicit && !rec.LockedByUser && rec.Confidence < 0.70 {
		exp := now.Add(90 * 24 * time.Hour)
		rec.ExpiresAt = &exp
	} else {
		rec.ExpiresAt = nil
	}
	if rec.ID == "" {
		rec.ID = newBrainID26()
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if s.inMemoryStructuredMemories == nil {
			s.inMemoryStructuredMemories = make(map[string][]*MemoryRecord)
		}
		list := s.inMemoryStructuredMemories[userID]

		// 1. Check same content_hash first
		for _, ex := range list {
			if string(ex.ContentHash) == string(rec.ContentHash) {
				if ex.Status == "suppressed" && !rec.Explicit {
					cp := *ex
					return &cp, "blocked_suppressed", nil
				}
				ex.Status = "active"
				ex.LastConfirmedAt = now
				ex.UpdatedAt = now
				ex.Confidence = clampConfidence(math.Max(ex.Confidence, rec.Confidence) + 0.05)
				if rec.Explicit {
					ex.Explicit = true
					ex.ExpiresAt = nil
				}
				if rec.LockedByUser {
					ex.LockedByUser = true
					ex.ExpiresAt = nil
				}
				cp := *ex
				return &cp, "confirmed", nil
			}
		}

		// 2. Same subject_key conflict check
		supersededAny := false
		for _, ex := range list {
			if ex.Status != "active" || ex.SubjectKey != rec.SubjectKey {
				continue
			}
			if ex.LockedByUser && !rec.Explicit {
				cp := *ex
				return &cp, "discarded", nil
			}
			if ex.Explicit && !rec.Explicit {
				cp := *ex
				return &cp, "discarded", nil
			}
			ex.Status = "superseded"
			ex.UpdatedAt = now
			supersededAny = true
			if ex.LockedByUser && rec.Explicit {
				rec.LockedByUser = true
				rec.ExpiresAt = nil
			}
		}

		s.inMemoryStructuredMemories[userID] = append(list, &rec)
		cp := rec
		if supersededAny {
			return &cp, "superseded", nil
		}
		return &cp, "inserted", nil
	}

	// TiDB path: check uq_user_hash first
	var exID, exStatus string
	var exConf float64
	var exExp, exLocked bool
	var rawCreated interface{}
	err := s.db.QueryRowContext(ctx,
		`SELECT id, status, confidence, explicit, locked_by_user, created_at FROM duit_memories WHERE user_id = ? AND content_hash = ? LIMIT 1`,
		userID, rec.ContentHash,
	).Scan(&exID, &exStatus, &exConf, &exExp, &exLocked, &rawCreated)
	if err == nil && exID != "" {
		if exStatus == "suppressed" && !rec.Explicit {
			return &MemoryRecord{ID: exID, UserID: userID, Status: "suppressed"}, "blocked_suppressed", nil
		}
		newConf := clampConfidence(math.Max(exConf, rec.Confidence) + 0.05)
		newExplicit := exExp || rec.Explicit
		newLocked := exLocked || rec.LockedByUser
		var exp interface{}
		if !newExplicit && !newLocked && newConf < 0.70 {
			exp = now.Add(90 * 24 * time.Hour)
		}
		_, updErr := s.db.ExecContext(ctx,
			`UPDATE duit_memories SET status = 'active', confidence = ?, explicit = ?, locked_by_user = ?, last_confirmed_at = ?, expires_at = ?, updated_at = ? WHERE id = ? AND user_id = ?`,
			newConf, boolToTiny(newExplicit), boolToTiny(newLocked), now, exp, now, exID, userID,
		)
		if updErr != nil {
			return nil, "", updErr
		}
		out := rec
		out.ID = exID
		out.Confidence = newConf
		out.Explicit = newExplicit
		out.LockedByUser = newLocked
		out.CreatedAt = parseFlexibleTime(rawCreated)
		return &out, "confirmed", nil
	}

	// Check same subject_key active rows
	rows, qErr := s.db.QueryContext(ctx,
		`SELECT id, explicit, locked_by_user FROM duit_memories WHERE user_id = ? AND subject_key = ? AND status = 'active'`,
		userID, rec.SubjectKey,
	)
	var toSupersede []string
	var blockedByExisting bool
	var carryLock bool
	if qErr == nil {
		defer rows.Close()
		for rows.Next() {
			var sid string
			var sExp, sLock bool
			if rows.Scan(&sid, &sExp, &sLock) == nil {
				if (sLock || sExp) && !rec.Explicit {
					blockedByExisting = true
					break
				}
				toSupersede = append(toSupersede, sid)
				if sLock && rec.Explicit {
					carryLock = true
				}
			}
		}
	}
	if blockedByExisting {
		return nil, "discarded", nil
	}
	if carryLock {
		rec.LockedByUser = true
		rec.ExpiresAt = nil
	}
	for _, sid := range toSupersede {
		_, _ = s.db.ExecContext(ctx,
			`UPDATE duit_memories SET status = 'superseded', updated_at = ? WHERE id = ? AND user_id = ?`,
			now, sid, userID,
		)
	}

	var expArg interface{}
	if rec.ExpiresAt != nil {
		expArg = rec.ExpiresAt.UTC()
	}
	_, insErr := s.db.ExecContext(ctx,
		`INSERT INTO duit_memories
		(id, user_id, kind, subject_key, content, confidence, importance, locked_by_user, status, source_turn_id, explicit, last_confirmed_at, expires_at, content_hash, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'active', ?, ?, ?, ?, ?, ?, ?)`,
		rec.ID, userID, rec.Kind, rec.SubjectKey, rec.Content, rec.Confidence, rec.Importance,
		boolToTiny(rec.LockedByUser), rec.SourceTurnID, boolToTiny(rec.Explicit),
		now, expArg, rec.ContentHash, rec.CreatedAt, now,
	)
	if insErr != nil {
		return nil, "", insErr
	}
	out := rec
	if len(toSupersede) > 0 {
		return &out, "superseded", nil
	}
	return &out, "inserted", nil
}

func boolToTiny(b bool) int {
	if b {
		return 1
	}
	return 0
}

// CorrectMemory applies an explicit user correction and locks the subject forever against inferred overwrites.
func (s *Store) CorrectMemory(ctx context.Context, userID, subjectKey, newContent, sourceTurnID string) (*MemoryRecord, error) {
	rec, _, err := s.MergeExtractedMemory(ctx, &MemoryRecord{
		UserID:       userID,
		Kind:         "fact",
		SubjectKey:   subjectKey,
		Content:      newContent,
		Confidence:   0.98,
		Importance:   5,
		LockedByUser: true,
		Explicit:     true,
		SourceTurnID: sourceTurnID,
	})
	return rec, err
}

// ForgetMemory marks active memories matching queryOrID (by exact ID, subject_key, or content tokens) as 'suppressed'.
func (s *Store) ForgetMemory(ctx context.Context, userID, queryOrID string) (int, error) {
	userID = NormalizePhone(userID)
	q := strings.ToLower(strings.TrimSpace(queryOrID))
	if userID == "" || q == "" {
		return 0, nil
	}
	now := time.Now().UTC()

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		count := 0
		for _, m := range s.inMemoryStructuredMemories[userID] {
			if m.Status != "active" {
				continue
			}
			if strings.EqualFold(m.ID, q) ||
				strings.Contains(strings.ToLower(m.SubjectKey), q) ||
				strings.Contains(strings.ToLower(m.Content), q) {
				m.Status = "suppressed"
				m.UpdatedAt = now
				count++
			}
		}
		return count, nil
	}

	res, err := s.db.ExecContext(ctx,
		`UPDATE duit_memories SET status = 'suppressed', updated_at = ?
		 WHERE user_id = ? AND status = 'active' AND (LOWER(id) = ? OR LOWER(subject_key) LIKE ? OR LOWER(content) LIKE ?)`,
		now, userID, q, "%"+q+"%", "%"+q+"%",
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// RetrieveActiveMemories loads active, non-expired structured memories ordered deterministically (updated_at DESC, id ASC).
func (s *Store) RetrieveActiveMemories(ctx context.Context, userID string, limit int) ([]*MemoryRecord, error) {
	userID = NormalizePhone(userID)
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	now := time.Now().UTC()

	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		var out []*MemoryRecord
		for _, m := range s.inMemoryStructuredMemories[userID] {
			if m.Status != "active" {
				continue
			}
			if m.ExpiresAt != nil && !m.ExpiresAt.After(now) {
				continue
			}
			cp := *m
			out = append(out, &cp)
		}
		sort.Slice(out, func(i, j int) bool {
			if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
				return out[i].UpdatedAt.After(out[j].UpdatedAt)
			}
			return out[i].ID < out[j].ID
		})
		if len(out) > limit {
			out = out[:limit]
		}
		return out, nil
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT id, user_id, kind, subject_key, content, confidence, importance, locked_by_user, status, COALESCE(source_turn_id,''), explicit, last_confirmed_at, expires_at, created_at, updated_at
		 FROM duit_memories
		 WHERE user_id = ? AND status = 'active' AND (expires_at IS NULL OR expires_at > ?)
		 ORDER BY updated_at DESC, id ASC LIMIT ?`,
		userID, now, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*MemoryRecord
	for rows.Next() {
		var m MemoryRecord
		var lockedInt, explicitInt int
		var rawLast, rawCreated, rawUpdated interface{}
		var rawExp sql.NullTime
		if scanErr := rows.Scan(&m.ID, &m.UserID, &m.Kind, &m.SubjectKey, &m.Content, &m.Confidence, &m.Importance, &lockedInt, &m.Status, &m.SourceTurnID, &explicitInt, &rawLast, &rawExp, &rawCreated, &rawUpdated); scanErr != nil {
			continue
		}
		m.LockedByUser = lockedInt != 0
		m.Explicit = explicitInt != 0
		m.LastConfirmedAt = parseFlexibleTime(rawLast)
		if rawExp.Valid {
			t := rawExp.Time
			m.ExpiresAt = &t
		}
		m.CreatedAt = parseFlexibleTime(rawCreated)
		m.UpdatedAt = parseFlexibleTime(rawUpdated)
		out = append(out, &m)
	}
	return out, rows.Err()
}

// SearchMemories queries active structured memories matching query tokens, ranked by overlap + confidence + recency.
func (s *Store) SearchMemories(ctx context.Context, userID, query string, limit int) ([]*MemoryRecord, error) {
	all, err := s.RetrieveActiveMemories(ctx, userID, 150)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 10
	}
	qLower := strings.ToLower(strings.TrimSpace(query))
	if qLower == "" {
		if len(all) > limit {
			return all[:limit], nil
		}
		return all, nil
	}
	tokens := strings.Fields(qLower)
	type scored struct {
		rec   *MemoryRecord
		score int
	}
	var hits []scored
	for _, m := range all {
		hay := strings.ToLower(m.SubjectKey + " " + m.Content + " " + m.Kind)
		sc := 0
		if strings.Contains(hay, qLower) {
			sc += 10
		}
		for _, tok := range tokens {
			if len(tok) >= 2 && strings.Contains(hay, tok) {
				sc += 3
			}
		}
		if sc > 0 {
			hits = append(hits, scored{rec: m, score: sc*10 + m.Importance})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		if !hits[i].rec.UpdatedAt.Equal(hits[j].rec.UpdatedAt) {
			return hits[i].rec.UpdatedAt.After(hits[j].rec.UpdatedAt)
		}
		return hits[i].rec.ID < hits[j].rec.ID
	})
	out := make([]*MemoryRecord, 0, min(limit, len(hits)))
	for _, h := range hits {
		out = append(out, h.rec)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// ExpireStaleMemories marks active rows whose expires_at <= now as 'expired'.
func (s *Store) ExpireStaleMemories(ctx context.Context, now time.Time) (int, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		count := 0
		for _, list := range s.inMemoryStructuredMemories {
			for _, m := range list {
				if m.Status == "active" && m.LockedByUser == false && m.ExpiresAt != nil && !m.ExpiresAt.After(now) {
					m.Status = "expired"
					m.UpdatedAt = now
					count++
				}
			}
		}
		return count, nil
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE duit_memories SET status = 'expired', updated_at = ? WHERE status = 'active' AND locked_by_user = 0 AND expires_at IS NOT NULL AND expires_at <= ?`,
		now, now,
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// UpsertPerson creates or merges a person node in the per-user People Graph.
func (s *Store) UpsertPerson(ctx context.Context, p *PersonRecord) (*PersonRecord, error) {
	if p == nil {
		return nil, errors.New("person is nil")
	}
	userID := NormalizePhone(p.UserID)
	canon := strings.TrimSpace(p.CanonicalName)
	if userID == "" || canon == "" {
		return nil, errors.New("user_id and canonical_name are required")
	}
	normName := strings.ToLower(strings.Join(strings.Fields(canon), "_"))
	if len(normName) > 120 {
		normName = normName[:120]
	}
	now := time.Now().UTC()
	if !p.LastMentionedAt.IsZero() {
		now = p.LastMentionedAt.UTC()
	}

	cp := *p
	cp.UserID = userID
	cp.CanonicalName = canon
	cp.NormalizedName = normName
	cp.Relation = strings.TrimSpace(cp.Relation)
	cp.Context = strings.TrimSpace(cp.Context)
	if cp.Importance < 1 || cp.Importance > 5 {
		cp.Importance = 3
	}
	cp.LastMentionedAt = now
	if cp.ID == "" {
		cp.ID = newBrainID26()
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if s.inMemoryPeople == nil {
			s.inMemoryPeople = make(map[string][]*PersonRecord)
		}
		for _, ex := range s.inMemoryPeople[userID] {
			if ex.NormalizedName == normName {
				if cp.Relation != "" {
					ex.Relation = cp.Relation
				}
				if cp.Context != "" {
					ex.Context = cp.Context
				}
				if cp.BirthdayMD != "" {
					ex.BirthdayMD = cp.BirthdayMD
				}
				if cp.Importance > ex.Importance {
					ex.Importance = cp.Importance
				}
				ex.LastMentionedAt = now
				out := *ex
				return &out, nil
			}
		}
		s.inMemoryPeople[userID] = append(s.inMemoryPeople[userID], &cp)
		out := cp
		return &out, nil
	}

	aliasesJSON, _ := json.Marshal(cp.Aliases)
	if len(aliasesJSON) == 0 {
		aliasesJSON = []byte("[]")
	}
	var bday sql.NullString
	if strings.TrimSpace(cp.BirthdayMD) != "" {
		bday = sql.NullString{String: strings.TrimSpace(cp.BirthdayMD), Valid: true}
	}
	query := `INSERT INTO duit_people (id, user_id, canonical_name, normalized_name, relation, context, birthday_md, importance, aliases, last_mentioned_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE
			relation = IF(VALUES(relation) != '', VALUES(relation), relation),
			context = IF(VALUES(context) != '', VALUES(context), context),
			birthday_md = COALESCE(VALUES(birthday_md), birthday_md),
			importance = GREATEST(importance, VALUES(importance)),
			last_mentioned_at = VALUES(last_mentioned_at)`
	_, err := s.db.ExecContext(ctx, query, cp.ID, userID, cp.CanonicalName, normName, cp.Relation, cp.Context, bday, cp.Importance, string(aliasesJSON), now)
	if err != nil {
		return nil, err
	}
	out := cp
	return &out, nil
}

// ListPeople lists recent people nodes for a user ordered deterministically (last_mentioned_at DESC, id ASC).
func (s *Store) ListPeople(ctx context.Context, userID string, limit int) ([]*PersonRecord, error) {
	userID = NormalizePhone(userID)
	if limit <= 0 || limit > 50 {
		limit = 15
	}
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		src := s.inMemoryPeople[userID]
		out := make([]*PersonRecord, 0, len(src))
		for _, p := range src {
			cp := *p
			out = append(out, &cp)
		}
		sort.Slice(out, func(i, j int) bool {
			if !out[i].LastMentionedAt.Equal(out[j].LastMentionedAt) {
				return out[i].LastMentionedAt.After(out[j].LastMentionedAt)
			}
			return out[i].ID < out[j].ID
		})
		if len(out) > limit {
			out = out[:limit]
		}
		return out, nil
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT id, user_id, canonical_name, normalized_name, COALESCE(relation,''), COALESCE(context,''), COALESCE(birthday_md,''), importance, COALESCE(aliases,'[]'), last_mentioned_at
		 FROM duit_people WHERE user_id = ? ORDER BY last_mentioned_at DESC, id ASC LIMIT ?`,
		userID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*PersonRecord
	for rows.Next() {
		var p PersonRecord
		var rawAliases string
		var rawMention interface{}
		if scanErr := rows.Scan(&p.ID, &p.UserID, &p.CanonicalName, &p.NormalizedName, &p.Relation, &p.Context, &p.BirthdayMD, &p.Importance, &rawAliases, &rawMention); scanErr != nil {
			continue
		}
		_ = json.Unmarshal([]byte(rawAliases), &p.Aliases)
		p.LastMentionedAt = parseFlexibleTime(rawMention)
		out = append(out, &p)
	}
	return out, rows.Err()
}

// UpsertImplicitCommitment deduplicates conversational/implicit commitments within a 7-day window
// against existing OPEN commitments (including topic/window overlap) and PENDING ScheduledTasks,
// appending new follow-up notes into context_summary instead of creating duplicates.
func (s *Store) UpsertImplicitCommitment(ctx context.Context, userID, summary, extraContext, reminderPolicy string, dueAt time.Time) (*Commitment, bool, error) {
	userID = NormalizePhone(userID)
	summary = strings.TrimSpace(summary)
	if userID == "" || summary == "" {
		return nil, false, errors.New("user_id and summary are required")
	}

	// Skip creating an implicit commitment if an explicit PENDING ScheduledTask already covers this topic/day.
	if tasks, tErr := s.ListScheduledTasks(ctx, userID); tErr == nil {
		for _, t := range tasks {
			if t == nil || t.Status != "PENDING" {
				continue
			}
			dueDiff := t.DueAt.Sub(dueAt.UTC())
			if dueDiff < 0 {
				dueDiff = -dueDiff
			}
			if dueDiff <= 24*time.Hour && CommitmentTopicsMatch(t.Title, summary) {
				return nil, false, nil
			}
		}
	}

	normTarget := normalizeCommitmentSubject(summary)
	openList, err := s.ListCommitments(ctx, userID)
	if err == nil {
		cutoff := time.Now().UTC().Add(-7 * 24 * time.Hour)
		for _, c := range openList {
			if c.CreatedAt.Before(cutoff) {
				continue
			}
			dueDiff := c.DueAt.Sub(dueAt.UTC())
			if dueDiff < 0 {
				dueDiff = -dueDiff
			}
			if normalizeCommitmentSubject(c.Summary) == normTarget || (dueDiff <= 24*time.Hour && CommitmentTopicsMatch(c.Summary, summary)) {
				if extraContext != "" && !strings.Contains(strings.ToLower(c.ContextSummary), strings.ToLower(extraContext)) {
					merged := strings.TrimSpace(c.ContextSummary)
					if merged != "" {
						merged += "; " + extraContext
					} else {
						merged = extraContext
					}
					_ = s.AppendCommitmentContext(ctx, userID, c.ID, merged)
					c.ContextSummary = merged
				}
				return c, false, nil
			}
		}
	}

	comm := &Commitment{
		ID:             newBrainID26(),
		UserID:         userID,
		Summary:        summary,
		DueAt:          dueAt.UTC(),
		NextNagAt:      dueAt.UTC(),
		NagMin:         60,
		MaxNags:        2,
		AckRequired:    true,
		Status:         "OPEN",
		ContextSummary: extraContext,
		SourceType:     "implicit",
		TriggerClass:   "due_commitment",
		ReminderPolicy: reminderPolicy,
		CreatedAt:      time.Now().UTC(),
	}
	if err := s.CreateCommitment(ctx, comm); err != nil {
		return nil, false, err
	}
	return comm, true, nil
}

func normalizeCommitmentSubject(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "re:", "")
	s = strings.ReplaceAll(s, "about ", "")
	return strings.Join(strings.Fields(s), " ")
}

var commitmentStopwords = map[string]bool{
	"a": true, "an": true, "and": true, "at": true, "am": true, "pm": true, "about": true,
	"for": true, "in": true, "is": true, "it": true, "me": true, "my": true, "of": true,
	"on": true, "or": true, "re": true, "remind": true, "reminder": true, "set": true,
	"the": true, "thing": true, "things": true, "to": true, "today": true, "tomorrow": true,
	"tonight": true, "morning": true, "afternoon": true, "evening": true, "night": true,
	"user": true, "with": true, "your": true, "just": true, "please": true,
}

func commitmentTopicTokens(s string) map[string]bool {
	out := make(map[string]bool)
	var cur strings.Builder
	flush := func() {
		if cur.Len() == 0 {
			return
		}
		tok := cur.String()
		cur.Reset()
		if len(tok) <= 1 || commitmentStopwords[tok] {
			return
		}
		allDigits := true
		for _, r := range tok {
			if r < '0' || r > '9' {
				allDigits = false
				break
			}
		}
		if !allDigits {
			out[tok] = true
		}
	}
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

// CommitmentTopicsMatch returns true when two reminder/commitment descriptions refer to the same topic.
func CommitmentTopicsMatch(a, b string) bool {
	if normalizeCommitmentSubject(a) == normalizeCommitmentSubject(b) {
		return true
	}
	ta := commitmentTopicTokens(a)
	tb := commitmentTopicTokens(b)
	if len(ta) == 0 || len(tb) == 0 {
		return false
	}
	overlap := 0
	for k := range ta {
		if tb[k] {
			overlap++
		}
	}
	if overlap == 0 {
		return false
	}
	minLen := len(ta)
	if len(tb) < minLen {
		minLen = len(tb)
	}
	return overlap >= 2 || overlap*2 >= minLen
}

// AppendCommitmentContext updates context_summary on an open commitment.
func (s *Store) AppendCommitmentContext(ctx context.Context, userID, commitmentID, contextSummary string) error {
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if c, ok := s.inMemoryComms[commitmentID]; ok && c.UserID == userID {
			c.ContextSummary = contextSummary
		}
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE duit_commitments SET context_summary = ? WHERE id = ? AND user_id = ?`,
		contextSummary, commitmentID, userID,
	)
	return err
}

// UpdateCommitmentStatus transitions an existing commitment status cleanly (OPEN | COMPLETED | DISMISSED).
func (s *Store) UpdateCommitmentStatus(ctx context.Context, userID, commitmentID, status string) error {
	status = strings.ToUpper(strings.TrimSpace(status))
	if status == "" {
		return nil
	}
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if c, ok := s.inMemoryComms[commitmentID]; ok && (userID == "" || c.UserID == userID) {
			c.Status = status
		}
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE duit_commitments SET status = ? WHERE id = ? AND user_id = ?`,
		status, commitmentID, userID,
	)
	return err
}

// CloseCommitmentWithReason transitions a commitment to a terminal status (e.g. "closed", "COMPLETED")
// and persists the exact audit closed_reason (e.g. "duplicate_of:<task_id>", "fast_path:forget").
func (s *Store) CloseCommitmentWithReason(ctx context.Context, userID, commitmentID, status, closedReason string) error {
	cleanStatus := strings.TrimSpace(status)
	if cleanStatus == "" {
		cleanStatus = "closed"
	}
	cleanReason := strings.TrimSpace(closedReason)
	if len(cleanReason) > 256 {
		cleanReason = cleanReason[:256]
	}
	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if c, ok := s.inMemoryComms[commitmentID]; ok && (userID == "" || c.UserID == userID) {
			c.Status = cleanStatus
			c.ClosedReason = cleanReason
		}
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE duit_commitments SET status = ?, closed_reason = ? WHERE id = ? AND user_id = ?`,
		cleanStatus, cleanReason, commitmentID, userID,
	)
	return err
}

// CloseDuplicateOpenCommitments scans OPEN commitments and permanently closes any implicit duplicates
// that shadow a recent/pending ScheduledTask (closed_reason=duplicate_of:<task_id>) or replicate
// an earlier OPEN commitment on the same topic within ±24h.
func (s *Store) CloseDuplicateOpenCommitments(ctx context.Context) (int64, error) {
	type commRow struct {
		id         string
		userID     string
		summary    string
		dueAt      time.Time
		sourceType string
	}
	type taskRow struct {
		id    string
		title string
		dueAt time.Time
	}

	var openComms []commRow
	tasksByUser := make(map[string][]taskRow)

	if s.db == nil {
		s.inMemoryMu.RLock()
		cutoff := time.Now().UTC().Add(-7 * 24 * time.Hour)
		for _, c := range s.inMemoryComms {
			if c != nil && c.Status == "OPEN" {
				openComms = append(openComms, commRow{
					id: c.ID, userID: c.UserID, summary: c.Summary, dueAt: c.DueAt, sourceType: c.SourceType,
				})
			}
		}
		for _, t := range s.inMemoryTasks {
			if t != nil && (t.Status == "PENDING" || !t.DueAt.Before(cutoff)) {
				tasksByUser[t.UserID] = append(tasksByUser[t.UserID], taskRow{id: t.ID, title: t.Title, dueAt: t.DueAt})
			}
		}
		s.inMemoryMu.RUnlock()
	} else {
		rows, err := s.db.QueryContext(ctx,
			`SELECT id, user_id, summary, due_at, COALESCE(source_type, 'explicit')
			 FROM duit_commitments
			 WHERE status = 'OPEN'
			 ORDER BY created_at ASC`,
		)
		if err != nil {
			return 0, err
		}
		for rows.Next() {
			var r commRow
			var rawDue interface{}
			if scanErr := rows.Scan(&r.id, &r.userID, &r.summary, &rawDue, &r.sourceType); scanErr != nil {
				rows.Close()
				return 0, scanErr
			}
			r.dueAt = parseFlexibleTime(rawDue)
			openComms = append(openComms, r)
		}
		_ = rows.Close()
		if len(openComms) == 0 {
			return 0, nil
		}

		tRows, tErr := s.db.QueryContext(ctx,
			`SELECT id, user_id, title, due_at
			 FROM duit_scheduled_tasks
			 WHERE status = 'PENDING' OR due_at >= DATE_SUB(NOW(), INTERVAL 7 DAY)`,
		)
		if tErr == nil {
			for tRows.Next() {
				var tr taskRow
				var uid string
				var rawDue interface{}
				if scanErr := tRows.Scan(&tr.id, &uid, &tr.title, &rawDue); scanErr == nil {
					tr.dueAt = parseFlexibleTime(rawDue)
					tasksByUser[uid] = append(tasksByUser[uid], tr)
				}
			}
			_ = tRows.Close()
		}
	}

	var closedCount int64
	seenByUser := make(map[string][]commRow)
	for _, c := range openComms {
		reason := ""
		if c.sourceType == "implicit" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(c.summary)), "remind user ") {
			for _, tr := range tasksByUser[c.userID] {
				diff := tr.dueAt.Sub(c.dueAt)
				if diff < 0 {
					diff = -diff
				}
				if diff <= 24*time.Hour && CommitmentTopicsMatch(tr.title, c.summary) {
					reason = "duplicate_of:" + tr.id
					break
				}
			}
		}
		if reason == "" {
			for _, prev := range seenByUser[c.userID] {
				diff := prev.dueAt.Sub(c.dueAt)
				if diff < 0 {
					diff = -diff
				}
				if diff <= 24*time.Hour && CommitmentTopicsMatch(prev.summary, c.summary) {
					reason = "duplicate_of_commitment:" + prev.id
					break
				}
			}
		}
		if reason != "" {
			if err := s.CloseCommitmentWithReason(ctx, c.userID, c.id, "closed", reason); err == nil {
				closedCount++
			}
			continue
		}
		seenByUser[c.userID] = append(seenByUser[c.userID], c)
	}
	return closedCount, nil
}

// RecordTriggerDismissal increments dismissal count for triggerClass and demotes it for 14 days on >=2 dismissals.
func (s *Store) RecordTriggerDismissal(ctx context.Context, userID, triggerClass string, now time.Time) (*TriggerStat, error) {
	userID = NormalizePhone(userID)
	triggerClass = strings.ToLower(strings.TrimSpace(triggerClass))
	if triggerClass == "" {
		triggerClass = "due_commitment"
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if s.inMemoryTriggerStats == nil {
			s.inMemoryTriggerStats = make(map[string]*TriggerStat)
		}
		key := userID + "|" + triggerClass
		st := s.inMemoryTriggerStats[key]
		if st == nil {
			st = &TriggerStat{UserID: userID, TriggerClass: triggerClass}
			s.inMemoryTriggerStats[key] = st
		}
		// Reset window if previous dismissal was > 14 days ago
		if st.LastDismissAt != nil && now.Sub(*st.LastDismissAt) > 14*24*time.Hour {
			st.DismissCount = 0
		}
		st.DismissCount++
		t := now
		st.LastDismissAt = &t
		if st.DismissCount >= 2 {
			dem := now.Add(14 * 24 * time.Hour)
			st.DemotedUntil = &dem
		}
		cp := *st
		return &cp, nil
	}

	cur, _ := s.GetTriggerStat(ctx, userID, triggerClass)
	nextCount := 1
	if cur != nil && cur.LastDismissAt != nil && now.Sub(*cur.LastDismissAt) <= 14*24*time.Hour {
		nextCount = cur.DismissCount + 1
	}
	var demUntil interface{}
	var demPtr *time.Time
	if nextCount >= 2 {
		t := now.Add(14 * 24 * time.Hour)
		demUntil = t
		demPtr = &t
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO duit_trigger_stats (user_id, trigger_class, dismiss_count, last_dismiss_at, demoted_until)
		 VALUES (?, ?, ?, ?, ?)
		 ON DUPLICATE KEY UPDATE dismiss_count = VALUES(dismiss_count), last_dismiss_at = VALUES(last_dismiss_at), demoted_until = VALUES(demoted_until)`,
		userID, triggerClass, nextCount, now, demUntil,
	)
	if err != nil {
		return nil, err
	}
	return &TriggerStat{
		UserID: userID, TriggerClass: triggerClass, DismissCount: nextCount,
		LastDismissAt: &now, DemotedUntil: demPtr,
	}, nil
}

// GetTriggerStat retrieves trigger dismissal/demotion status for a user + trigger class.
func (s *Store) GetTriggerStat(ctx context.Context, userID, triggerClass string) (*TriggerStat, error) {
	userID = NormalizePhone(userID)
	triggerClass = strings.ToLower(strings.TrimSpace(triggerClass))
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		if st := s.inMemoryTriggerStats[userID+"|"+triggerClass]; st != nil {
			cp := *st
			return &cp, nil
		}
		return nil, nil
	}
	var st TriggerStat
	var lastDismiss, demoted sql.NullTime
	err := s.db.QueryRowContext(ctx,
		`SELECT user_id, trigger_class, dismiss_count, last_dismiss_at, demoted_until FROM duit_trigger_stats WHERE user_id = ? AND trigger_class = ? LIMIT 1`,
		userID, triggerClass,
	).Scan(&st.UserID, &st.TriggerClass, &st.DismissCount, &lastDismiss, &demoted)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if lastDismiss.Valid {
		t := lastDismiss.Time
		st.LastDismissAt = &t
	}
	if demoted.Valid {
		t := demoted.Time
		st.DemotedUntil = &t
	}
	return &st, nil
}
