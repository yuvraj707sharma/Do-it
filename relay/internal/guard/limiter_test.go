package guard

import (
	"sync"
	"testing"
	"time"
)

func TestSlidingWindowLimiter_BasicAndThrottle(t *testing.T) {
	limit := 5
	window := 500 * time.Millisecond
	limiter := NewSlidingWindowLimiter(limit, window, false)
	defer limiter.Close()

	phone := "15551234567"

	// First 5 messages should be allowed
	for i := 0; i < limit; i++ {
		allowed, retryAfter := limiter.AllowWithRetry(phone)
		if !allowed {
			t.Fatalf("send %d should be allowed", i+1)
		}
		if retryAfter != 0 {
			t.Fatalf("expected 0 retryAfter, got %v", retryAfter)
		}
	}

	// 6th message must be throttled
	allowed, retryAfter := limiter.AllowWithRetry(phone)
	if allowed {
		t.Fatalf("6th message should be blocked under limit %d", limit)
	}
	if retryAfter <= 0 || retryAfter > window {
		t.Fatalf("unexpected retryAfter: %v", retryAfter)
	}

	// Wait for window to elapse
	time.Sleep(window + 50*time.Millisecond)

	// Now message should be allowed again
	if !limiter.Allow(phone) {
		t.Fatalf("message after window elapse should be allowed")
	}
}

func TestSlidingWindowLimiter_IndependentPhones(t *testing.T) {
	limit := 3
	window := 1 * time.Second
	limiter := NewSlidingWindowLimiter(limit, window, false)
	defer limiter.Close()

	phoneA := "15551111111"
	phoneB := "15552222222"

	// Exhaust phone A
	for i := 0; i < limit; i++ {
		if !limiter.Allow(phoneA) {
			t.Fatalf("phone A msg %d should be allowed", i)
		}
	}
	if limiter.Allow(phoneA) {
		t.Fatalf("phone A should now be throttled")
	}

	// Phone B must still be completely unthrottled
	for i := 0; i < limit; i++ {
		if !limiter.Allow(phoneB) {
			t.Fatalf("phone B msg %d should be allowed independently", i)
		}
	}
	if limiter.Allow(phoneB) {
		t.Fatalf("phone B should now be throttled")
	}
}

func TestSlidingWindowLimiter_NegativeAndEdgeCases(t *testing.T) {
	limiter := NewSlidingWindowLimiter(-1, -1, false) // Should fallback to defaults
	defer limiter.Close()

	// Empty phone should fail-safe to false
	if limiter.Allow("") {
		t.Fatalf("empty phone number must be rejected")
	}

	phone := "15559998877"
	if !limiter.Allow(phone) {
		t.Fatalf("valid phone should be allowed")
	}

	// Test Reset
	limiter.Reset(phone)
	if limiter.Size() != 0 {
		t.Fatalf("expected size 0 after reset, got %d", limiter.Size())
	}
}

func TestSlidingWindowLimiter_MemoryEviction(t *testing.T) {
	limiter := NewSlidingWindowLimiter(10, 1*time.Minute, false)
	defer limiter.Close()

	phone := "15550001122"
	limiter.Allow(phone)

	if limiter.Size() != 1 {
		t.Fatalf("expected size 1, got %d", limiter.Size())
	}

	// Simulate current time 6 minutes later
	futureTime := time.Now().Add(6 * time.Minute)
	evicted := limiter.CleanupStale(futureTime)
	if evicted != 1 {
		t.Fatalf("expected 1 evicted entry, got %d", evicted)
	}
	if limiter.Size() != 0 {
		t.Fatalf("expected size 0 after eviction, got %d", limiter.Size())
	}
}

func TestSlidingWindowLimiter_ConcurrentSafety(t *testing.T) {
	limit := 50
	window := 1 * time.Second
	limiter := NewSlidingWindowLimiter(limit, window, true)
	defer limiter.Close()

	phone := "15553334444"
	var wg sync.WaitGroup
	allowedCount := 0
	var countMu sync.Mutex

	// Fire 100 concurrent requests across goroutines
	concurrency := 100
	wg.Add(concurrency)
	for i := 0; i < concurrency; i++ {
		go func() {
			defer wg.Done()
			if limiter.Allow(phone) {
				countMu.Lock()
				allowedCount++
				countMu.Unlock()
			}
		}()
	}
	wg.Wait()

	if allowedCount > limit {
		t.Fatalf("race condition detected: allowed %d messages, max was %d", allowedCount, limit)
	}
}
