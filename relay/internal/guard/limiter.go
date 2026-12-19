package guard

import (
	"sync"
	"time"
)

// Default limits for DUIT WhatsApp outbound messaging
const (
	DefaultRateLimit = 10              // Max 10 messages
	DefaultWindow    = 1 * time.Minute // Per 1 minute sliding window
	DefaultStaleTTL  = 5 * time.Minute // Evict phone entries idle for > 5 minutes
)

// phoneHistory stores the monotonic timestamps of messages sent to a specific phone.
type phoneHistory struct {
	timestamps []time.Time
	lastAccess time.Time
}

// SlidingWindowLimiter provides per-phone outbound rate limiting using a sliding window.
// It is fully thread-safe and periodically evicts stale phone entries to preserve RAM.
type SlidingWindowLimiter struct {
	mu         sync.Mutex
	limit      int
	window     time.Duration
	staleTTL   time.Duration
	histories  map[string]*phoneHistory
	stopChan   chan struct{}
	stopOnce   sync.Once
	janitorRun bool
}

// NewSlidingWindowLimiter creates a new limiter with custom limit, window, and background eviction.
func NewSlidingWindowLimiter(limit int, window time.Duration, enableJanitor bool) *SlidingWindowLimiter {
	if limit <= 0 {
		limit = DefaultRateLimit
	}
	if window <= 0 {
		window = DefaultWindow
	}

	limiter := &SlidingWindowLimiter{
		limit:     limit,
		window:    window,
		staleTTL:  DefaultStaleTTL,
		histories: make(map[string]*phoneHistory),
		stopChan:  make(chan struct{}),
	}

	if enableJanitor {
		limiter.janitorRun = true
		go limiter.janitorLoop()
	}

	return limiter
}

// Allow checks if sending to the given phone number is currently allowed under the rate limit.
// If allowed, it records the message timestamp and returns true.
func (l *SlidingWindowLimiter) Allow(phone string) bool {
	allowed, _ := l.AllowWithRetry(phone)
	return allowed
}

// AllowWithRetry checks the rate limit for a phone number.
// If allowed, it records the timestamp and returns (true, 0).
// If rejected, it returns (false, waitDuration) indicating how long until the oldest message falls out of window.
func (l *SlidingWindowLimiter) AllowWithRetry(phone string) (bool, time.Duration) {
	if phone == "" {
		return false, 0
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-l.window)

	h, exists := l.histories[phone]
	if !exists {
		l.histories[phone] = &phoneHistory{
			timestamps: []time.Time{now},
			lastAccess: now,
		}
		return true, 0
	}

	h.lastAccess = now

	// Prune timestamps older than cutoff
	validIdx := 0
	for _, ts := range h.timestamps {
		if ts.After(cutoff) {
			h.timestamps[validIdx] = ts
			validIdx++
		}
	}
	h.timestamps = h.timestamps[:validIdx]

	// Check if current count exceeds or equals limit
	if len(h.timestamps) >= l.limit {
		oldest := h.timestamps[0]
		retryAfter := oldest.Add(l.window).Sub(now)
		if retryAfter < 0 {
			retryAfter = 0
		}
		return false, retryAfter
	}

	// Record current send
	h.timestamps = append(h.timestamps, now)
	return true, 0
}

// Reset clears the rate limit history for a specific phone number.
func (l *SlidingWindowLimiter) Reset(phone string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.histories, phone)
}

// CleanupStale removes entries that have not been accessed within the stale duration.
// Returns the number of evicted entries.
func (l *SlidingWindowLimiter) CleanupStale(now time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()

	evicted := 0
	cutoff := now.Add(-l.staleTTL)
	for phone, h := range l.histories {
		if h.lastAccess.Before(cutoff) {
			delete(l.histories, phone)
			evicted++
		}
	}
	return evicted
}

// Size returns the current number of tracked phone numbers.
func (l *SlidingWindowLimiter) Size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.histories)
}

// janitorLoop periodically evicts idle entries to prevent unbounded memory growth on 32-bit ARM.
func (l *SlidingWindowLimiter) janitorLoop() {
	ticker := time.NewTicker(2 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			l.CleanupStale(time.Now())
		case <-l.stopChan:
			return
		}
	}
}

// Close stops the background janitor goroutine.
func (l *SlidingWindowLimiter) Close() {
	if l.janitorRun {
		l.stopOnce.Do(func() {
			close(l.stopChan)
		})
	}
}
