package store

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"
	"time"
)

// ActionLedgerEntry stores a durable proof/receipt for every executed external tool action.
type ActionLedgerEntry struct {
	ID        string    `json:"id"`
	UserID    string    `json:"user_id"`
	SessionID string    `json:"session_id,omitempty"`
	TurnID    string    `json:"turn_id,omitempty"`
	ToolName  string    `json:"tool_name"`
	Status    string    `json:"status"` // succeeded | failed
	TargetID  string    `json:"target_id,omitempty"`
	TargetURL string    `json:"target_url,omitempty"`
	Summary   string    `json:"summary"`
	CreatedAt time.Time `json:"created_at"`
}

// RecordActionLedger appends a verified execution receipt synchronously (~1ms indexed insert).
func (s *Store) RecordActionLedger(ctx context.Context, entry *ActionLedgerEntry) (*ActionLedgerEntry, error) {
	if entry == nil {
		return nil, errors.New("action ledger entry is nil")
	}
	userID := NormalizePhone(entry.UserID)
	toolName := strings.TrimSpace(entry.ToolName)
	if userID == "" || toolName == "" {
		return nil, errors.New("user_id and tool_name are required")
	}

	cp := *entry
	cp.UserID = userID
	cp.ToolName = toolName
	if cp.ID == "" {
		cp.ID = newBrainID26()
	}
	if cp.Status == "" {
		cp.Status = "succeeded"
	}
	if len(cp.TurnID) > 26 {
		cp.TurnID = cp.TurnID[:26]
	}
	if len(cp.TargetID) > 256 {
		cp.TargetID = cp.TargetID[:256]
	}
	if len(cp.TargetURL) > 1024 {
		cp.TargetURL = cp.TargetURL[:1024]
	}
	if len(cp.Summary) > 512 {
		cp.Summary = cp.Summary[:509] + "..."
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	} else {
		cp.CreatedAt = cp.CreatedAt.UTC()
	}

	if s.db == nil {
		s.inMemoryMu.Lock()
		defer s.inMemoryMu.Unlock()
		if s.inMemoryActionLedger == nil {
			s.inMemoryActionLedger = make(map[string][]*ActionLedgerEntry)
		}
		list := append(s.inMemoryActionLedger[userID], &cp)
		if len(list) > 500 {
			list = list[len(list)-500:]
		}
		s.inMemoryActionLedger[userID] = list
		out := cp
		return &out, nil
	}

	_, err := s.db.ExecContext(ctx,
		`INSERT INTO duit_action_ledger (id, user_id, session_id, turn_id, tool_name, status, target_id, target_url, summary, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		cp.ID, cp.UserID, cp.SessionID, cp.TurnID, cp.ToolName, cp.Status, cp.TargetID, cp.TargetURL, cp.Summary, cp.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	out := cp
	return &out, nil
}

// ListActionLedger returns recent verified action receipts ordered deterministically (created_at DESC, id ASC).
func (s *Store) ListActionLedger(ctx context.Context, userID string, since time.Time, limit int) ([]*ActionLedgerEntry, error) {
	userID = NormalizePhone(userID)
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	if s.db == nil {
		s.inMemoryMu.RLock()
		defer s.inMemoryMu.RUnlock()
		var out []*ActionLedgerEntry
		for _, e := range s.inMemoryActionLedger[userID] {
			if !since.IsZero() && e.CreatedAt.Before(since.UTC()) {
				continue
			}
			cp := *e
			out = append(out, &cp)
		}
		sort.Slice(out, func(i, j int) bool {
			if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
				return out[i].CreatedAt.After(out[j].CreatedAt)
			}
			return out[i].ID < out[j].ID
		})
		if len(out) > limit {
			out = out[:limit]
		}
		return out, nil
	}

	var (
		rows *sql.Rows
		err  error
	)
	if !since.IsZero() {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, user_id, COALESCE(session_id,''), COALESCE(turn_id,''), tool_name, status, COALESCE(target_id,''), COALESCE(target_url,''), COALESCE(summary,''), created_at
			 FROM duit_action_ledger WHERE user_id = ? AND created_at >= ?
			 ORDER BY created_at DESC, id ASC LIMIT ?`,
			userID, since.UTC(), limit,
		)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, user_id, COALESCE(session_id,''), COALESCE(turn_id,''), tool_name, status, COALESCE(target_id,''), COALESCE(target_url,''), COALESCE(summary,''), created_at
			 FROM duit_action_ledger WHERE user_id = ?
			 ORDER BY created_at DESC, id ASC LIMIT ?`,
			userID, limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*ActionLedgerEntry
	for rows.Next() {
		var e ActionLedgerEntry
		var rawCreated interface{}
		if scanErr := rows.Scan(&e.ID, &e.UserID, &e.SessionID, &e.TurnID, &e.ToolName, &e.Status, &e.TargetID, &e.TargetURL, &e.Summary, &rawCreated); scanErr != nil {
			continue
		}
		e.CreatedAt = parseFlexibleTime(rawCreated)
		out = append(out, &e)
	}
	return out, rows.Err()
}
