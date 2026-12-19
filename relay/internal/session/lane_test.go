package session

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"duit.company/relay/internal/bridge"
)

func TestUserLane_BurstCoalescing(t *testing.T) {
	var coalescedList []CoalescedTurn
	var mu sync.Mutex
	done := make(chan struct{})

	mgr := NewUserLaneManager(80*time.Millisecond, 2*time.Minute, func(ctx context.Context, turn CoalescedTurn) {
		mu.Lock()
		coalescedList = append(coalescedList, turn)
		mu.Unlock()
		close(done)
	})
	defer mgr.Stop()

	// Rapidly send 3 messages within 20ms
	mgr.Enqueue(InboundTurn{
		MessageID:   "m1",
		SenderPhone: "15550000000",
		ChatJID:     "15550000000@s.whatsapp.net",
		Content:     "Hello DUIT",
		Timestamp:   time.Now(),
	})
	time.Sleep(10 * time.Millisecond)

	mgr.Enqueue(InboundTurn{
		MessageID:   "m2",
		SenderPhone: "15550000000",
		ChatJID:     "15550000000@s.whatsapp.net",
		Content:     "What's on my schedule today?",
		Timestamp:   time.Now(),
	})
	time.Sleep(10 * time.Millisecond)

	mgr.Enqueue(InboundTurn{
		MessageID:   "m3",
		SenderPhone: "15550000000",
		ChatJID:     "15550000000@s.whatsapp.net",
		Content:     "And check my unread emails too",
		Timestamp:   time.Now(),
	})

	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatalf("timeout waiting for coalesced turn")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(coalescedList) != 1 {
		t.Fatalf("expected exactly 1 coalesced turn, got %d", len(coalescedList))
	}

	turn := coalescedList[0]
	if turn.LatestMessageID != "m3" {
		t.Fatalf("expected latest message ID m3, got %s", turn.LatestMessageID)
	}
	expectedContent := "Hello DUIT\nWhat's on my schedule today?\nAnd check my unread emails too"
	if turn.Content != expectedContent {
		t.Fatalf("expected coalesced content:\n%q\ngot:\n%q", expectedContent, turn.Content)
	}
}

func TestUserLane_StrictPerUserSequentialOrdering(t *testing.T) {
	var executionOrder []string
	var mu sync.Mutex
	var activeWorkers int32

	doneChan := make(chan struct{})
	var processedCount int32

	mgr := NewUserLaneManager(30*time.Millisecond, 2*time.Minute, func(ctx context.Context, turn CoalescedTurn) {
		currentActive := atomic.AddInt32(&activeWorkers, 1)
		if currentActive > 1 {
			t.Errorf("concurrency violation: %d workers executing simultaneously for same user", currentActive)
		}

		// Simulate turn execution time (e.g. LLM + tool execution)
		time.Sleep(50 * time.Millisecond)

		mu.Lock()
		executionOrder = append(executionOrder, turn.LatestMessageID)
		mu.Unlock()

		atomic.AddInt32(&activeWorkers, -1)
		if atomic.AddInt32(&processedCount, 1) == 2 {
			close(doneChan)
		}
	})
	defer mgr.Stop()

	// Send Turn 1
	mgr.Enqueue(InboundTurn{
		MessageID:   "turn_1",
		SenderPhone: "15550000000",
		Content:     "First query",
		Timestamp:   time.Now(),
	})

	// Wait past debounce so Turn 1 starts processing
	time.Sleep(60 * time.Millisecond)

	// Send Turn 2 while Turn 1 is running
	mgr.Enqueue(InboundTurn{
		MessageID:   "turn_2",
		SenderPhone: "15550000000",
		Content:     "Second query",
		Timestamp:   time.Now(),
	})

	select {
	case <-doneChan:
	case <-time.After(2 * time.Second):
		t.Fatalf("timeout waiting for sequential turns to finish")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(executionOrder) != 2 || executionOrder[0] != "turn_1" || executionOrder[1] != "turn_2" {
		t.Fatalf("expected strict sequential order [turn_1, turn_2], got: %v", executionOrder)
	}
}

func TestUserLane_AutoReapIdleLanes(t *testing.T) {
	mgr := NewUserLaneManager(20*time.Millisecond, 50*time.Millisecond, func(ctx context.Context, turn CoalescedTurn) {})
	defer mgr.Stop()

	mgr.Enqueue(InboundTurn{
		MessageID:   "m1",
		SenderPhone: "15550000000",
		Content:     "Hi",
		Timestamp:   time.Now(),
	})

	// Wait past 20ms debounce so burst buffer flushes to worker
	time.Sleep(35 * time.Millisecond)

	if mgr.ActiveLanes() != 1 {
		t.Fatalf("expected 1 active lane, got %d", mgr.ActiveLanes())
	}

	// Trigger reap manually with simulated future time
	mgr.reapIdle(time.Now().Add(1 * time.Minute))

	if mgr.ActiveLanes() != 0 {
		t.Fatalf("expected 0 active lanes after idle reap, got %d", mgr.ActiveLanes())
	}
}

func TestUserLane_MultiImageBurstPreservation(t *testing.T) {
	t1 := InboundTurn{
		MessageID:       "m1",
		SenderPhone:     "15550000000",
		ChatJID:         "15550000000@s.whatsapp.net",
		Content:         "Here is my syllabus",
		MediaType:       "image",
		MediaAttachment: &bridge.MediaAttachment{MediaType: "image", DataBase64: "img1_base64"},
		Timestamp:       time.Now(),
	}
	t2 := InboundTurn{
		MessageID:       "m2",
		SenderPhone:     "15550000000",
		ChatJID:         "15550000000@s.whatsapp.net",
		Content:         "[Image]",
		MediaType:       "image",
		MediaAttachment: &bridge.MediaAttachment{MediaType: "image", DataBase64: "img2_base64"},
		Timestamp:       time.Now(),
	}
	t3 := InboundTurn{
		MessageID:       "m3",
		SenderPhone:     "15550000000",
		ChatJID:         "15550000000@s.whatsapp.net",
		Content:         "Page 2",
		MediaType:       "image",
		MediaAttachment: &bridge.MediaAttachment{MediaType: "image", DataBase64: "img3_base64"},
		Timestamp:       time.Now(),
	}

	coalesced := CoalesceTurns([]InboundTurn{t1, t2, t3})

	if len(coalesced.MediaAttachments) != 3 {
		t.Fatalf("expected 3 preserved media attachments in burst, got %d", len(coalesced.MediaAttachments))
	}
	if coalesced.MediaAttachments[0].DataBase64 != "img1_base64" ||
		coalesced.MediaAttachments[1].DataBase64 != "img2_base64" ||
		coalesced.MediaAttachments[2].DataBase64 != "img3_base64" {
		t.Fatalf("media attachments data corrupted: %+v", coalesced.MediaAttachments)
	}
	if coalesced.Content != "Here is my syllabus\nPage 2" {
		t.Fatalf("unexpected combined content: %q", coalesced.Content)
	}
}

func TestUserLane_CrossUserConcurrencyAndPerUserSequential(t *testing.T) {
	var mu sync.Mutex
	activePerUser := make(map[string]int32)
	var maxTotalConcurrent int32
	var currentTotal int32
	var sameUserViolation bool

	var userAExecutionOrder []string
	done := make(chan struct{})
	var completedCount int32

	mgr := NewUserLaneManager(30*time.Millisecond, 2*time.Minute, func(ctx context.Context, turn CoalescedTurn) {
		// Track per-user active workers
		mu.Lock()
		activePerUser[turn.SenderPhone]++
		if activePerUser[turn.SenderPhone] > 1 {
			sameUserViolation = true
		}
		mu.Unlock()

		// Track cross-user total active workers
		tot := atomic.AddInt32(&currentTotal, 1)
		for {
			oldMax := atomic.LoadInt32(&maxTotalConcurrent)
			if tot <= oldMax || atomic.CompareAndSwapInt32(&maxTotalConcurrent, oldMax, tot) {
				break
			}
		}

		// Simulate turn work
		time.Sleep(60 * time.Millisecond)

		mu.Lock()
		if turn.SenderPhone == "user_A" {
			userAExecutionOrder = append(userAExecutionOrder, turn.LatestMessageID)
		}
		activePerUser[turn.SenderPhone]--
		mu.Unlock()

		atomic.AddInt32(&currentTotal, -1)
		if atomic.AddInt32(&completedCount, 1) == 3 {
			close(done)
		}
	})
	defer mgr.Stop()

	// 1. Enqueue Turn 1A for user A
	mgr.Enqueue(InboundTurn{
		MessageID:   "turn_1A",
		SenderPhone: "user_A",
		Content:     "Hello from A1",
		Timestamp:   time.Now(),
	})

	// Wait past 30ms debounce so turn 1A enters processor worker
	time.Sleep(45 * time.Millisecond)

	// 2. While Turn 1A is actively executing, enqueue Turn 1B for user A, AND Turn 2 for user B
	mgr.Enqueue(InboundTurn{
		MessageID:   "turn_1B",
		SenderPhone: "user_A",
		Content:     "Hello from A2",
		Timestamp:   time.Now(),
	})

	mgr.Enqueue(InboundTurn{
		MessageID:   "turn_2",
		SenderPhone: "user_B",
		Content:     "Hello from B",
		Timestamp:   time.Now(),
	})

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout waiting for all turns to complete")
	}

	mu.Lock()
	defer mu.Unlock()

	if sameUserViolation {
		t.Errorf("violation: same user executed turns concurrently")
	}

	if len(userAExecutionOrder) != 2 || userAExecutionOrder[0] != "turn_1A" || userAExecutionOrder[1] != "turn_1B" {
		t.Errorf("user A turns did not execute in strict sequential order: %v", userAExecutionOrder)
	}

	maxConc := atomic.LoadInt32(&maxTotalConcurrent)
	if maxConc < 2 {
		t.Errorf("expected cross-user concurrency (max concurrent >= 2), got %d", maxConc)
	}
}

func TestUserLane_MediaBurstExtendsDebounceTo8s(t *testing.T) {
	var coalescedList []CoalescedTurn
	var mu sync.Mutex
	done := make(chan struct{})

	// Manager configured with 60ms text debounce; default media debounce MUST be 8000ms
	mgr := NewUserLaneManager(60*time.Millisecond, 2*time.Minute, func(ctx context.Context, turn CoalescedTurn) {
		mu.Lock()
		coalescedList = append(coalescedList, turn)
		mu.Unlock()
		close(done)
	})
	defer mgr.Stop()

	if mgr.mediaDebounce != 8000*time.Millisecond {
		t.Fatalf("expected default mediaDebounce 8000ms, got %v", mgr.mediaDebounce)
	}

	// Override media debounce to 300ms (> 60ms text debounce) to verify mid-burst timer extension fast
	mgr.SetMediaDebounce(300 * time.Millisecond)

	// Text first, then 3 images spaced 100ms apart (> 60ms text debounce!)
	mgr.Enqueue(InboundTurn{
		MessageID:   "m_txt",
		SenderPhone: "user_media",
		Content:     "exam on Dec 4",
		MediaType:   "text",
		Timestamp:   time.Now(),
	})
	time.Sleep(20 * time.Millisecond)
	for i := 1; i <= 3; i++ {
		mgr.Enqueue(InboundTurn{
			MessageID:       string(rune('0' + i)),
			SenderPhone:     "user_media",
			Content:         "[Image]",
			MediaType:       "image",
			MediaAttachment: &bridge.MediaAttachment{MediaType: "image", DataBase64: "img"},
			Timestamp:       time.Now(),
		})
		time.Sleep(110 * time.Millisecond)
	}

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("timeout waiting for media burst coalesce")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(coalescedList) != 1 {
		t.Fatalf("expected 3 images + text to coalesce into 1 turn, got %d turns", len(coalescedList))
	}
	if len(coalescedList[0].MediaAttachments) != 3 {
		t.Fatalf("expected 3 media attachments in single coalesced turn, got %d", len(coalescedList[0].MediaAttachments))
	}
}

func TestUserLane_StopDoesNotDeadlockWhenQueueFull(t *testing.T) {
	gate := make(chan struct{})
	lane := newUserLane("user_deadlock", 5*time.Millisecond, 5*time.Millisecond, 5*time.Millisecond, 20*time.Millisecond, func(ctx context.Context, turn CoalescedTurn) {
		<-gate
	})

	// Fill worker + queue (capacity 32) so subsequent flush blocks on l.queue <- coalesced
	lane.Enqueue(InboundTurn{MessageID: "w0", SenderPhone: "user_deadlock", Content: "msg 0"})
	time.Sleep(15 * time.Millisecond)
	for i := 1; i <= 33; i++ {
		lane.Enqueue(InboundTurn{MessageID: fmt.Sprintf("w%d", i), SenderPhone: "user_deadlock", Content: fmt.Sprintf("msg %d", i)})
		time.Sleep(10 * time.Millisecond)
	}

	stopped := make(chan struct{})
	go func() {
		lane.Stop()
		close(stopped)
	}()

	select {
	case <-stopped:
	case <-time.After(1 * time.Second):
		close(gate)
		t.Fatalf("UserLane.Stop() deadlocked while flush() was blocked on full queue")
	}
	close(gate)
}
