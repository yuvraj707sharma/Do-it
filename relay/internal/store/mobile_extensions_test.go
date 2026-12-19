package store

import (
	"context"
	"testing"
	"time"
)

func TestInMemoryStore_MobileNotifications(t *testing.T) {
	s := NewInMemoryStore()
	ctx := context.Background()
	userID := "15550000000"

	n1, err := s.CreateMobileNotification(ctx, &MobileNotification{
		UserID:    userID,
		Title:     "Morning Briefing",
		Body:      "You have 2 meetings today.",
		Category:  "briefing",
		Priority:  "high",
		CreatedAt: time.Now().UTC().Add(-2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateMobileNotification n1 failed: %v", err)
	}
	n2, err := s.CreateMobileNotification(ctx, &MobileNotification{
		UserID:    userID,
		Title:     "Urgent Email",
		Body:      "Invoice due tomorrow.",
		Category:  "alert",
		Priority:  "high",
		CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("CreateMobileNotification n2 failed: %v", err)
	}

	unread, err := s.ListMobileNotifications(ctx, userID, true, 10)
	if err != nil {
		t.Fatalf("ListMobileNotifications failed: %v", err)
	}
	if len(unread) != 2 {
		t.Fatalf("expected 2 unread notifications, got %d", len(unread))
	}
	if unread[0].ID != n2.ID {
		t.Fatalf("expected newest notification %s first, got %s", n2.ID, unread[0].ID)
	}

	if err := s.AckMobileNotifications(ctx, userID, []string{n2.ID}); err != nil {
		t.Fatalf("AckMobileNotifications failed: %v", err)
	}

	unread, _ = s.ListMobileNotifications(ctx, userID, true, 10)
	if len(unread) != 1 || unread[0].ID != n1.ID {
		t.Fatalf("expected only %s unread after ack, got %+v", n1.ID, unread)
	}

	all, _ := s.ListMobileNotifications(ctx, userID, false, 10)
	if len(all) != 2 {
		t.Fatalf("expected 2 total notifications, got %d", len(all))
	}
}

func TestInMemoryStore_CustomConnectors(t *testing.T) {
	s := NewInMemoryStore()
	ctx := context.Background()
	userID := "15550000000"

	saved, err := s.UpsertCustomConnector(ctx, &CustomConnectorSpec{
		UserID:      userID,
		ID:          "Stripe",
		Name:        "Stripe",
		Description: "Check payments and invoices",
		BaseURL:     "https://api.stripe.com/",
		AuthType:    "bearer",
	})
	if err != nil {
		t.Fatalf("UpsertCustomConnector failed: %v", err)
	}
	if saved.ID != "stripe" || saved.BaseURL != "https://api.stripe.com" {
		t.Fatalf("unexpected normalized spec: %+v", saved)
	}

	got, err := s.GetCustomConnector(ctx, userID, "stripe")
	if err != nil || got == nil || got.Name != "Stripe" {
		t.Fatalf("GetCustomConnector failed: got=%+v err=%v", got, err)
	}

	if err := s.DeleteCustomConnector(ctx, userID, "stripe"); err != nil {
		t.Fatalf("DeleteCustomConnector failed: %v", err)
	}
	list, _ := s.ListCustomConnectors(ctx, userID)
	if len(list) != 0 {
		t.Fatalf("expected empty connectors after delete, got %d", len(list))
	}
}
