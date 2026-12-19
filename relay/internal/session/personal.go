package session

import (
	"context"
	"errors"
)

var (
	// ErrPersonalSessionNotImplemented is returned for Milestone 2 features until activated.
	ErrPersonalSessionNotImplemented = errors.New("personal 8-digit PairPhone session linking is scheduled for Milestone 2")
)

// PersonalSessionConfig holds linking preferences for Milestone 2 8-digit PairPhone linking.
type PersonalSessionConfig struct {
	PhoneNumber string
	ClientName  string
}

// PersonalSessionState represents the active status of the personal WhatsApp link.
type PersonalSessionState struct {
	Linked    bool
	PairCode  string
	PushName  string
	ExpiresIn int64
}

// PersonalSessionManager defines the interface hook for Milestone 2 user personal
// WhatsApp 8-digit PairPhone linking.
// Invariant: Keep clean decoupling from main BotSession (QR bot).
type PersonalSessionManager interface {
	// RequestPairCode initiates 8-digit phone linking via whatsmeow PairPhone protocol.
	RequestPairCode(ctx context.Context, phone string) (pairCode string, err error)

	// GetState returns whether the user's personal session is authenticated and linked.
	GetState(ctx context.Context) (PersonalSessionState, error)

	// Disconnect tears down the user's personal companion session without affecting the main Bot session.
	Disconnect(ctx context.Context) error
}
