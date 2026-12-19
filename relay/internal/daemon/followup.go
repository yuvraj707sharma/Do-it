package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"duit.company/relay/internal/store"
)

// FollowUpStore defines the optional Phase B persistence methods implemented by *store.Store.
type FollowUpStore interface {
	ListActionLedger(ctx context.Context, userID string, since time.Time, limit int) ([]*store.ActionLedgerEntry, error)
	UpdateCommitmentStatus(ctx context.Context, userID, commitmentID, status string) error
	GetTriggerStat(ctx context.Context, userID, triggerClass string) (*store.TriggerStat, error)
	RecordTriggerDismissal(ctx context.Context, userID, triggerClass string, now time.Time) (*store.TriggerStat, error)
	ExpireStaleMemories(ctx context.Context, now time.Time) (int, error)
	MergeExtractedMemory(ctx context.Context, in *store.MemoryRecord) (*store.MemoryRecord, string, error)
	ListPeople(ctx context.Context, userID string, limit int) ([]*store.PersonRecord, error)
}

// ProactiveCandidate represents an open loop/reminder evaluated by the integer scoring engine.
type ProactiveCandidate struct {
	TriggerClass  string
	DueAt         time.Time
	IsExplicit    bool
	HasCalendar   bool
	Actionability int // 2 = approval needed, 1 = prep, 0 = FYI
}

// ScoreProactiveCandidate computes the deterministic integer interruption score:
// score = urgency*2 + confidence + actionability
// Default thresholds: push >= 7, morning brief >= 4. Demotion adds +3 when active.
func ScoreProactiveCandidate(c ProactiveCandidate, stat *store.TriggerStat, now time.Time) (score int, pushThreshold int, briefThreshold int) {
	delta := c.DueAt.Sub(now)
	urgency := 0
	switch {
	case delta <= 4*time.Hour: // overdue or due < 4h
		urgency = 3
	case delta < 24*time.Hour:
		urgency = 2
	case delta < 48*time.Hour:
		urgency = 1
	}

	confidence := 1
	if c.IsExplicit || c.HasCalendar {
		confidence = 2
	}

	act := c.Actionability
	if act < 0 {
		act = 0
	} else if act > 2 {
		act = 2
	}

	score = urgency*2 + confidence + act
	pushThreshold = 7
	briefThreshold = 4

	if stat != nil && stat.DemotedUntil != nil && now.Before(*stat.DemotedUntil) {
		pushThreshold += 3
		briefThreshold += 3
	}
	return score, pushThreshold, briefThreshold
}

func resolveUserLoc(tz string) *time.Location {
	if strings.TrimSpace(tz) != "" {
		if loc, err := time.LoadLocation(strings.TrimSpace(tz)); err == nil {
			return loc
		}
	}
	return LocIST
}

// IsQuietHoursInTZ enforces 22:00 - 08:00 quiet hours in the user's configured local timezone.
func IsQuietHoursInTZ(t time.Time, tz string) bool {
	h := t.In(resolveUserLoc(tz)).Hour()
	return h >= 22 || h < 8
}

func (sc *Scheduler) followUpStore() (FollowUpStore, bool) {
	if sc.store == nil {
		return nil, false
	}
	fs, ok := sc.store.(FollowUpStore)
	return fs, ok
}

// shouldFireCommitmentPhaseB evaluates interruption score + trigger demotion + quiet hours for implicit commitments.
func (sc *Scheduler) shouldFireCommitmentPhaseB(ctx context.Context, comm *store.Commitment, now time.Time) bool {
	if comm == nil || comm.SourceType != "implicit" {
		return true
	}
	tz := "Asia/Kolkata"
	if sc.store != nil {
		if prof, err := sc.store.GetUserProfile(ctx, comm.UserID); err == nil && prof != nil && strings.TrimSpace(prof.Timezone) != "" {
			tz = prof.Timezone
		}
	}
	if IsQuietHoursInTZ(now, tz) {
		return false
	}
	var stat *store.TriggerStat
	if fs, ok := sc.followUpStore(); ok {
		trigClass := comm.TriggerClass
		if trigClass == "" {
			trigClass = "due_commitment"
		}
		stat, _ = fs.GetTriggerStat(ctx, comm.UserID, trigClass)
	}
	score, pushThresh, _ := ScoreProactiveCandidate(ProactiveCandidate{
		TriggerClass:  comm.TriggerClass,
		DueAt:         comm.DueAt,
		IsExplicit:    false,
		Actionability: 2,
	}, stat, now)
	return score >= pushThresh
}

// RunNightlyClosurePass evaluates open commitments at 02:00 user local TZ in batches of up to 50 users
// (max 20 open commitments each), auto-closing loops resolved in recent dialogue only when confidence >= 0.85.
func (sc *Scheduler) RunNightlyClosurePass(ctx context.Context, now time.Time) {
	fs, ok := sc.followUpStore()
	if !ok || sc.store == nil {
		return
	}
	ctxStore, hasTurns := sc.store.(WorkspaceContextStore)
	if !hasTurns {
		return
	}
	sc.mu.Lock()
	genFn := sc.briefingGen
	sc.mu.Unlock()
	if genFn == nil {
		return
	}

	users, err := sc.store.GetActiveUsers(ctx)
	if err != nil || len(users) == 0 {
		return
	}

	processed := 0
	for _, userID := range users {
		if processed >= 50 {
			break
		}
		prof, _ := sc.store.GetUserProfile(ctx, userID)
		tz := "Asia/Kolkata"
		if prof != nil && strings.TrimSpace(prof.Timezone) != "" {
			tz = prof.Timezone
		}
		localNow := now.In(resolveUserLoc(tz))
		if localNow.Hour() != 2 {
			continue
		}

		markerKey := "nightly_closure:" + localNow.Format("2006-01-02")
		if has, _ := sc.store.HasProactiveMarker(ctx, userID, markerKey); has {
			continue
		}

		comms, cErr := sc.store.ListCommitments(ctx, userID)
		if cErr != nil || len(comms) == 0 {
			_ = sc.store.SetProactiveMarker(ctx, userID, markerKey, "empty")
			processed++
			continue
		}
		if len(comms) > 20 {
			comms = comms[:20]
		}
		turns, _ := ctxStore.GetRecentConversationTurns(ctx, userID, 12)
		if len(turns) == 0 {
			_ = sc.store.SetProactiveMarker(ctx, userID, markerKey, "no_turns")
			processed++
			continue
		}

		var pSb strings.Builder
		pSb.WriteString("Open commitments:\n")
		validIDs := make(map[string]bool, len(comms))
		for _, c := range comms {
			validIDs[c.ID] = true
			fmt.Fprintf(&pSb, "- id=%s | %s\n", c.ID, c.Summary)
		}
		pSb.WriteString("\nRecent conversation:\n")
		for _, t := range turns {
			fmt.Fprintf(&pSb, "%s: %s\n", t.Role, t.Content)
		}
		pSb.WriteString(`\nReturn strict JSON ONLY: {"close":[{"id":"...","confidence":0.9,"reason":"..."}]}. Only include items clearly completed/resolved in conversation with confidence >= 0.85.`)

		rawReply, gErr := genFn(ctx, "You verify whether open user commitments were resolved in dialogue. Output strict JSON only.", pSb.String())
		_ = sc.store.SetProactiveMarker(ctx, userID, markerKey, "1")
		processed++
		if gErr != nil || strings.TrimSpace(rawReply) == "" {
			continue
		}

		clean := strings.TrimSpace(rawReply)
		clean = strings.TrimPrefix(clean, "```json")
		clean = strings.TrimPrefix(clean, "```")
		clean = strings.TrimSuffix(clean, "```")
		var parsed struct {
			Close []struct {
				ID         string  `json:"id"`
				Confidence float64 `json:"confidence"`
			} `json:"close"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(clean)), &parsed) != nil {
			continue
		}
		for _, item := range parsed.Close {
			if validIDs[item.ID] && item.Confidence >= 0.85 {
				_ = fs.UpdateCommitmentStatus(ctx, userID, item.ID, "COMPLETED")
			}
		}
	}
}

// RunEveningWindDown delivers a concise daily recap at 20:30-20:59 user local TZ ONLY if the user was active today.
func (sc *Scheduler) RunEveningWindDown(ctx context.Context, now time.Time) {
	fs, ok := sc.followUpStore()
	if !ok || sc.store == nil || sc.sender == nil {
		return
	}
	sc.mu.Lock()
	genFn := sc.briefingGen
	sc.mu.Unlock()

	users, err := sc.store.GetActiveUsers(ctx)
	if err != nil || len(users) == 0 {
		return
	}

	for _, userID := range users {
		prof, _ := sc.store.GetUserProfile(ctx, userID)
		tz := "Asia/Kolkata"
		if prof != nil && strings.TrimSpace(prof.Timezone) != "" {
			tz = prof.Timezone
		}
		loc := resolveUserLoc(tz)
		localNow := now.In(loc)
		if localNow.Hour() != 20 || localNow.Minute() < 30 {
			continue
		}

		markerKey := "evening_winddown:" + localNow.Format("2006-01-02")
		if has, _ := sc.store.HasProactiveMarker(ctx, userID, markerKey); has {
			continue
		}

		startOfDay := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
		actions, _ := fs.ListActionLedger(ctx, userID, startOfDay, 8)
		comms, _ := sc.store.ListCommitments(ctx, userID)

		activeToday := len(actions) > 0
		if !activeToday {
			if memsToday, mErr := fs.ListPeople(ctx, userID, 4); mErr == nil {
				for _, p := range memsToday {
					if !p.LastMentionedAt.IsZero() && !p.LastMentionedAt.In(loc).Before(startOfDay) {
						activeToday = true
						break
					}
				}
			}
		}
		if !activeToday {
			continue
		}

		var factPack strings.Builder
		factPack.WriteString("Completed today (Action Ledger):\n")
		if len(actions) == 0 {
			factPack.WriteString("- Chat check-ins active\n")
		} else {
			for _, a := range actions {
				fmt.Fprintf(&factPack, "- %s\n", a.Summary)
			}
		}
		factPack.WriteString("Open commitments:\n")
		openCount := 0
		for _, c := range comms {
			if c.Status == "OPEN" && c.DueAt.Before(now.Add(48*time.Hour)) {
				fmt.Fprintf(&factPack, "- %s\n", c.Summary)
				openCount++
			}
		}
		if openCount == 0 {
			factPack.WriteString("- None urgent\n")
		}

		var msg string
		if genFn != nil {
			prompt := "Write a warm, <=120-token evening wind-down from these exact verified facts (2-3 crisp lines + one final question: 'Anything to carry to tomorrow?'):\n\n" + factPack.String()
			if generated, gErr := genFn(ctx, "You are DUIT giving a concise evening wind-down. Cite only provided facts.", prompt); gErr == nil && strings.TrimSpace(generated) != "" {
				msg = strings.TrimSpace(generated)
			}
		}
		if msg == "" {
			msg = fmt.Sprintf("Evening wrap-up: wrapped %d verified action(s) today with %d open follow-up(s). Anything to carry to tomorrow?", len(actions), openCount)
		}

		sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, sendErr := sc.sender.SendMessage(sendCtx, userID, msg, "")
		cancel()
		if sendErr == nil {
			_ = sc.store.SetProactiveMarker(ctx, userID, markerKey, "1")
			log.Printf("[DUIT Proactive Daemon] Delivered evening wind-down to %s", userID)
		}
	}
}

// RunWeeklyConsolidation runs on Sundays 03:00 user local TZ to sweep 90-day expired inferred memories
// and extract durable preferences/writing-style deltas from recent conversation edits.
func (sc *Scheduler) RunWeeklyConsolidation(ctx context.Context, now time.Time) {
	fs, ok := sc.followUpStore()
	if !ok || sc.store == nil {
		return
	}
	if _, err := fs.ExpireStaleMemories(ctx, now.UTC()); err != nil {
		log.Printf("[DUIT MemoryBrain] Failed sweeping expired memories: %v", err)
	}

	ctxStore, hasTurns := sc.store.(WorkspaceContextStore)
	if !hasTurns {
		return
	}
	sc.mu.Lock()
	genFn := sc.briefingGen
	sc.mu.Unlock()
	if genFn == nil {
		return
	}

	users, err := sc.store.GetActiveUsers(ctx)
	if err != nil {
		return
	}
	for _, userID := range users {
		prof, _ := sc.store.GetUserProfile(ctx, userID)
		tz := "Asia/Kolkata"
		if prof != nil && strings.TrimSpace(prof.Timezone) != "" {
			tz = prof.Timezone
		}
		localNow := now.In(resolveUserLoc(tz))
		if localNow.Weekday() != time.Sunday || localNow.Hour() != 3 {
			continue
		}
		yr, wk := localNow.ISOWeek()
		markerKey := fmt.Sprintf("weekly_consolidation:%d-W%02d", yr, wk)
		if has, _ := sc.store.HasProactiveMarker(ctx, userID, markerKey); has {
			continue
		}

		turns, _ := ctxStore.GetRecentConversationTurns(ctx, userID, 20)
		_ = sc.store.SetProactiveMarker(ctx, userID, markerKey, "1")
		if len(turns) < 4 {
			continue
		}

		var convSb strings.Builder
		for _, t := range turns {
			fmt.Fprintf(&convSb, "%s: %s\n", t.Role, t.Content)
		}
		prompt := `Consolidate durable user preferences and communication/writing-style edits (opening style, sign-off, formality, verbosity). Output strict JSON ONLY: {"items":[{"kind":"preference|style","subject":"key","content":"rule","confidence":0.82}]}` + "\n\n" + convSb.String()
		rawReply, gErr := genFn(ctx, "Extract durable preferences and style deltas cleanly as strict JSON.", prompt)
		if gErr != nil || strings.TrimSpace(rawReply) == "" {
			continue
		}
		clean := strings.TrimSpace(rawReply)
		clean = strings.TrimPrefix(clean, "```json")
		clean = strings.TrimPrefix(clean, "```")
		clean = strings.TrimSuffix(clean, "```")
		var out struct {
			Items []struct {
				Kind       string  `json:"kind"`
				Subject    string  `json:"subject"`
				Content    string  `json:"content"`
				Confidence float64 `json:"confidence"`
			} `json:"items"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(clean)), &out) != nil {
			continue
		}
		for i, item := range out.Items {
			if i >= 5 || strings.TrimSpace(item.Content) == "" {
				break
			}
			kind := item.Kind
			if kind != "style" && kind != "preference" {
				kind = "preference"
			}
			_, _, _ = fs.MergeExtractedMemory(ctx, &store.MemoryRecord{
				UserID:          userID,
				Kind:            kind,
				SubjectKey:      item.Subject,
				Content:         item.Content,
				Confidence:      item.Confidence,
				Importance:      4,
				Explicit:        false,
				LastConfirmedAt: now.UTC(),
			})
		}
	}
}
