package session

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"duit.company/relay/internal/bridge"
	"duit.company/relay/internal/store"
)

// InboundTurn represents a raw user inbound turn (text or media) waiting to be processed.
type InboundTurn struct {
	MessageID         string
	ChatJID           string
	SenderPhone       string
	PushName          string
	Content           string
	MediaType         string // "text", "audio", "image"
	MediaAttachment   *bridge.MediaAttachment
	Timestamp         time.Time
	QuotedMsgID       string
	QuotedText        string
	AntiLoopChecked   bool
	PreverifiedStatus store.UserStatus
	StatusCheckedAt   time.Time
}

// CoalescedTurn merges 1 or more rapid inbound turns from the same user within the burst window.
type CoalescedTurn struct {
	SenderPhone       string
	ChatJID           string
	PushName          string
	LatestMessageID   string
	Content           string
	MediaType         string
	MediaAttachment   *bridge.MediaAttachment
	MediaAttachments  []*bridge.MediaAttachment
	Turns             []InboundTurn
	QuotedMsgID       string
	QuotedText        string
	AntiLoopChecked   bool
	PreverifiedStatus store.UserStatus
	StatusCheckedAt   time.Time
}

const (
	DefaultMediaBurstDebounce = 8000 * time.Millisecond
	DefaultMaxBurstWait       = 12 * time.Second
	DefaultMaxMediaBurstWait  = 20 * time.Second
)

// UserLane coordinates sequential turn execution and burst coalescing for one user.
type UserLane struct {
	mu            sync.Mutex
	phone         string
	burst         []InboundTurn
	debounce      time.Duration
	burstDebounce time.Duration
	mediaDebounce time.Duration
	maxBurstWait  time.Duration
	firstBurstAt  time.Time
	processing    bool
	timer         *time.Timer
	queue         chan CoalescedTurn
	lastActive    time.Time
	closed        bool
	done          chan struct{}
	doneOnce      sync.Once
}

func newUserLane(phone string, debounce, burstDebounce, mediaDebounce, maxBurstWait time.Duration, processor func(ctx context.Context, turn CoalescedTurn)) *UserLane {
	if mediaDebounce <= 0 {
		mediaDebounce = DefaultMediaBurstDebounce
	}
	if burstDebounce <= 0 {
		burstDebounce = debounce
	}
	if maxBurstWait <= 0 {
		maxBurstWait = DefaultMaxBurstWait
	}
	lane := &UserLane{
		phone:         phone,
		debounce:      debounce,
		burstDebounce: burstDebounce,
		mediaDebounce: mediaDebounce,
		maxBurstWait:  maxBurstWait,
		queue:         make(chan CoalescedTurn, 32),
		lastActive:    time.Now(),
		done:          make(chan struct{}),
	}

	go lane.worker(processor)
	return lane
}

func (l *UserLane) worker(processor func(ctx context.Context, turn CoalescedTurn)) {
	for {
		select {
		case <-l.done:
			return
		case turn, ok := <-l.queue:
			if !ok {
				return
			}
			// Execute turns sequentially for the same user so rapid follow-ups (draft creation -> edits),
			// TiDB turn history, and multi-bubble (|||) replies never race or interleave.
			// Lanes across different users run independently and concurrently in their own goroutines.
			l.mu.Lock()
			l.processing = true
			l.mu.Unlock()

			start := time.Now()
			func() {
				defer func() {
					l.mu.Lock()
					l.processing = false
					l.lastActive = time.Now()
					l.mu.Unlock()
				}()
				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer cancel()
				processor(ctx, turn)
			}()
			if dur := time.Since(start); dur > 20*time.Second {
				log.Printf("[DUIT Lane] slow turn user=%s duration=%s", l.phone, dur)
			}
		}
	}
}

func isMediaTurn(t InboundTurn) bool {
	if t.MediaAttachment != nil {
		return true
	}
	mt := strings.ToLower(strings.TrimSpace(t.MediaType))
	return mt != "" && mt != "text"
}

func endsWithContinuationCue(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	if strings.HasSuffix(trimmed, ",") || strings.HasSuffix(trimmed, "...") ||
		strings.HasSuffix(trimmed, ":") || strings.HasSuffix(trimmed, "-") {
		return true
	}
	fields := strings.Fields(strings.ToLower(strings.TrimRight(trimmed, ".!?")))
	if len(fields) == 0 {
		return false
	}
	switch fields[len(fields)-1] {
	case "and", "but", "also", "plus":
		return true
	}
	return false
}

// Enqueue adds an inbound item into the burst buffer and resets the debouncer.
// Extends to burstDebounce for multi-part bursts, in-flight turns, or continuation cues,
// and mediaDebounce for media turns, capped by maxBurstWait from firstBurstAt.
func (l *UserLane) Enqueue(turn InboundTurn) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.closed {
		return
	}

	now := time.Now()
	if len(l.burst) == 0 {
		l.firstBurstAt = now
	}
	l.lastActive = now
	l.burst = append(l.burst, turn)

	wait := l.debounce
	if len(l.burst) >= 2 || l.processing || endsWithContinuationCue(turn.Content) {
		if l.burstDebounce > wait {
			wait = l.burstDebounce
		}
	}

	hasMedia := false
	for _, b := range l.burst {
		if isMediaTurn(b) {
			hasMedia = true
			if l.mediaDebounce > wait {
				wait = l.mediaDebounce
			}
			break
		}
	}

	maxWait := l.maxBurstWait
	if hasMedia && maxWait < DefaultMaxMediaBurstWait {
		maxWait = DefaultMaxMediaBurstWait
	}
	if maxWait > 0 && !l.firstBurstAt.IsZero() {
		remaining := maxWait - now.Sub(l.firstBurstAt)
		if remaining <= 0 {
			wait = 1 * time.Millisecond
		} else if wait > remaining {
			wait = remaining
		}
	}

	if l.timer != nil {
		l.timer.Stop()
	}

	l.timer = time.AfterFunc(wait, func() {
		l.flush()
	})
}

// flush merges the pending burst items and pushes them to the sequential queue.
func (l *UserLane) flush() {
	l.mu.Lock()
	if l.closed || len(l.burst) == 0 {
		l.mu.Unlock()
		return
	}

	items := l.burst
	l.burst = nil
	l.firstBurstAt = time.Time{}
	l.timer = nil
	l.mu.Unlock()

	coalesced := CoalesceTurns(items)
	select {
	case l.queue <- coalesced:
	case <-l.done:
		// Shutdown is the only condition in which an accepted turn is discarded.
	}
}

// Stop closes the lane and its worker.
func (l *UserLane) Stop() {
	// Wake any flush blocked on a full queue before waiting for the mutex it holds.
	l.doneOnce.Do(func() { close(l.done) })
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.closed {
		return
	}
	l.closed = true
	if l.timer != nil {
		l.timer.Stop()
	}
}

// CoalesceTurns combines multiple rapid consecutive turns into a single unified turn.
func CoalesceTurns(turns []InboundTurn) CoalescedTurn {
	if len(turns) == 0 {
		return CoalescedTurn{}
	}

	if len(turns) == 1 {
		var attachments []*bridge.MediaAttachment
		if turns[0].MediaAttachment != nil {
			attachments = append(attachments, turns[0].MediaAttachment)
		}
		return CoalescedTurn{
			SenderPhone:       turns[0].SenderPhone,
			ChatJID:           turns[0].ChatJID,
			PushName:          turns[0].PushName,
			LatestMessageID:   turns[0].MessageID,
			Content:           turns[0].Content,
			MediaType:         turns[0].MediaType,
			MediaAttachment:   turns[0].MediaAttachment,
			MediaAttachments:  attachments,
			Turns:             turns,
			QuotedMsgID:       turns[0].QuotedMsgID,
			QuotedText:        turns[0].QuotedText,
			AntiLoopChecked:   turns[0].AntiLoopChecked,
			PreverifiedStatus: turns[0].PreverifiedStatus,
			StatusCheckedAt:   turns[0].StatusCheckedAt,
		}
	}

	var textParts []string
	var primaryMedia *bridge.MediaAttachment
	var mediaAttachments []*bridge.MediaAttachment
	var latestQuotedMsgID string
	var latestQuotedText string
	var preverifiedStatus store.UserStatus
	var statusCheckedAt time.Time
	mediaType := "text"
	first := turns[0]
	last := turns[len(turns)-1]

	antiLoopChecked := false
	for _, t := range turns {
		if t.AntiLoopChecked {
			antiLoopChecked = true
		}
		if t.PreverifiedStatus != "" {
			preverifiedStatus = t.PreverifiedStatus
			statusCheckedAt = t.StatusCheckedAt
		}
		if strings.TrimSpace(t.Content) != "" && t.Content != "[Image]" {
			textParts = append(textParts, strings.TrimSpace(t.Content))
		}
		if t.MediaAttachment != nil {
			primaryMedia = t.MediaAttachment
			mediaAttachments = append(mediaAttachments, t.MediaAttachment)
			mediaType = t.MediaType
		}
		if t.QuotedMsgID != "" {
			latestQuotedMsgID = t.QuotedMsgID
		}
		if t.QuotedText != "" {
			latestQuotedText = t.QuotedText
		}
	}

	combinedContent := strings.Join(textParts, "\n")
	if combinedContent == "" && primaryMedia != nil {
		combinedContent = "[Image]"
	}

	return CoalescedTurn{
		SenderPhone:       first.SenderPhone,
		ChatJID:           first.ChatJID,
		PushName:          last.PushName,
		LatestMessageID:   last.MessageID,
		Content:           combinedContent,
		MediaType:         mediaType,
		MediaAttachment:   primaryMedia,
		MediaAttachments:  mediaAttachments,
		Turns:             turns,
		QuotedMsgID:       latestQuotedMsgID,
		QuotedText:        latestQuotedText,
		AntiLoopChecked:   antiLoopChecked,
		PreverifiedStatus: preverifiedStatus,
		StatusCheckedAt:   statusCheckedAt,
	}
}

// UserLaneManager orchestrates in-memory sequential lanes per user and auto-reaps idle lanes.
type UserLaneManager struct {
	mu            sync.RWMutex
	lanes         map[string]*UserLane
	debounce      time.Duration
	burstDebounce time.Duration
	mediaDebounce time.Duration
	maxBurstWait  time.Duration
	idleTTL       time.Duration
	processor     func(ctx context.Context, turn CoalescedTurn)
	stopOnce      sync.Once
	stopCh        chan struct{}
}

// NewUserLaneManager creates an in-memory UserLaneManager with burst debouncing and auto-reaping.
func NewUserLaneManager(debounce, idleTTL time.Duration, processor func(ctx context.Context, turn CoalescedTurn)) *UserLaneManager {
	if debounce <= 0 {
		debounce = 700 * time.Millisecond
	}
	if idleTTL <= 0 {
		idleTTL = 5 * time.Minute
	}

	mgr := &UserLaneManager{
		lanes:         make(map[string]*UserLane),
		debounce:      debounce,
		burstDebounce: debounce,
		mediaDebounce: DefaultMediaBurstDebounce,
		maxBurstWait:  DefaultMaxBurstWait,
		idleTTL:       idleTTL,
		processor:     processor,
		stopCh:        make(chan struct{}),
	}

	go mgr.reaper()
	return mgr
}

// SetBurstDebounce overrides the adaptive debounce window for multi-part bursts.
func (m *UserLaneManager) SetBurstDebounce(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d > 0 {
		m.burstDebounce = d
		for _, lane := range m.lanes {
			lane.mu.Lock()
			lane.burstDebounce = d
			lane.mu.Unlock()
		}
	}
}

// SetMaxBurstWait overrides the maximum total time a burst can be delayed before flushing.
func (m *UserLaneManager) SetMaxBurstWait(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d > 0 {
		m.maxBurstWait = d
		for _, lane := range m.lanes {
			lane.mu.Lock()
			lane.maxBurstWait = d
			lane.mu.Unlock()
		}
	}
}

// SetMediaDebounce overrides the media burst debounce window (defaults to 8000ms).
func (m *UserLaneManager) SetMediaDebounce(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d > 0 {
		m.mediaDebounce = d
	}
}

func (m *UserLaneManager) reaper() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-m.stopCh:
			return
		case now := <-ticker.C:
			m.reapIdle(now)
		}
	}
}

func (m *UserLaneManager) reapIdle(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for phone, lane := range m.lanes {
		lane.mu.Lock()
		idle := now.Sub(lane.lastActive) > m.idleTTL && len(lane.burst) == 0 && !lane.processing
		lane.mu.Unlock()

		if idle {
			lane.Stop()
			delete(m.lanes, phone)
		}
	}
}

// Enqueue routes an inbound turn into the user's sequential lane.
func (m *UserLaneManager) Enqueue(turn InboundTurn) {
	m.mu.Lock()
	lane, exists := m.lanes[turn.SenderPhone]
	if !exists {
		lane = newUserLane(turn.SenderPhone, m.debounce, m.burstDebounce, m.mediaDebounce, m.maxBurstWait, m.processor)
		m.lanes[turn.SenderPhone] = lane
	}
	m.mu.Unlock()

	lane.Enqueue(turn)
}

// ActiveLanes returns the current count of active user lanes (for diagnostics/tests).
func (m *UserLaneManager) ActiveLanes() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.lanes)
}

// Stop shuts down all user lanes and the reaper.
func (m *UserLaneManager) Stop() {
	m.stopOnce.Do(func() {
		close(m.stopCh)
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, l := range m.lanes {
			l.Stop()
		}
		m.lanes = make(map[string]*UserLane)
	})
}
