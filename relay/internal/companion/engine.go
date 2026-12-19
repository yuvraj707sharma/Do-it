package companion

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

var (
	ErrCompanionDisabled = errors.New("companion engine is disabled")
	ErrNotOwner          = errors.New("unauthorized: caller is not companion owner")
	ErrAlreadyLinked     = errors.New("companion device is already paired and linked")
	ErrNotLinked         = errors.New("companion device is not currently linked")
	ErrConnectTimeout    = errors.New("timed out connecting to WhatsApp websocket")
)

// EngineConfig holds configuration for the personal Companion Engine.
type EngineConfig struct {
	Enabled    bool
	OwnerPhone string
	DBPath     string
	BotJID     string
}

// Engine manages the secondary read-only WhatsApp companion session.
// NOTE: This struct intentionally contains NO SendMessage method.
// It is structurally and architecturally impossible for Engine to transmit messages.
type Engine struct {
	cfg        EngineConfig
	mu         sync.RWMutex
	container  *sqlstore.Container
	client     *whatsmeow.Client
	ringBuffer *RingBuffer
	scanner    *Scanner
	alerter    *Alerter
	vipStore   VIPStore
	connected  bool
	pairedJID  string
}

// NewEngine creates a new production-ready companion engine.
func NewEngine(
	cfg EngineConfig,
	vipStore VIPStore,
	metaClient MetaClassifier,
	alertSender AlertSender,
) *Engine {
	if cfg.DBPath == "" {
		cfg.DBPath = "duit_companion.db"
	}
	rb := NewRingBuffer(DefaultRingBufferCapacity, DefaultAlertTTL)
	alerter := NewAlerter(alertSender, rb, cfg.OwnerPhone)
	scanner := NewScanner(alerter, vipStore, metaClient, cfg.BotJID)

	return &Engine{
		cfg:        cfg,
		ringBuffer: rb,
		scanner:    scanner,
		alerter:    alerter,
		vipStore:   vipStore,
	}
}

// Start boots the isolated SQLite container, sets stealth device properties, and auto-connects if already paired.
func (e *Engine) Start(ctx context.Context) error {
	if !e.cfg.Enabled {
		log.Println("[DUIT Companion] Companion engine is disabled by configuration.")
		return nil
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	// 1. Enforce Low-Memory Device Properties (CRITICAL for Moto C Plus)
	// Setting RequireFullSync to false tells WhatsApp servers to NOT send multi-megabyte history sync archives.
	if store.DeviceProps != nil {
		store.DeviceProps.RequireFullSync = proto.Bool(false)
	}

	// 2. Initialize isolated SQLite container
	dbURI := fmt.Sprintf("file:%s?_pragma=foreign_keys(1)", e.cfg.DBPath)
	container, err := sqlstore.New(ctx, "sqlite", dbURI, nil)
	if err != nil {
		return fmt.Errorf("failed initializing companion SQLite container: %w", err)
	}
	e.container = container

	// 3. Load or initialize companion device
	device, err := container.GetFirstDevice(ctx)
	if err != nil || device == nil || device.ID == nil {
		log.Println("[DUIT Companion] No existing companion session found; ready for /link-whatsapp pairing.")
		device = container.NewDevice()
	} else {
		e.pairedJID = device.ID.String()
		log.Printf("[DUIT Companion] Found existing linked companion session for JID: %s", e.pairedJID)
	}

	// 4. Initialize whatsmeow client
	cli := whatsmeow.NewClient(device, nil)
	e.client = cli

	// 5. Register strict stealth event handler
	cli.AddEventHandler(func(rawEvt interface{}) {
		switch evt := rawEvt.(type) {
		case *events.HistorySync:
			// CRITICAL: Immediately discard history sync payloads without indexing.
			// Storing thousands of historic chats spikes RAM past 25MB on the Moto C Plus.
			return

		case *events.Connected:
			e.mu.Lock()
			e.connected = true
			if cli.Store != nil && cli.Store.ID != nil {
				e.pairedJID = cli.Store.ID.String()
			}
			e.mu.Unlock()
			log.Printf("[DUIT Companion] Companion connected to WhatsApp network (JID: %s)", e.pairedJID)

		case *events.Disconnected:
			e.mu.Lock()
			e.connected = false
			e.mu.Unlock()
			log.Println("[DUIT Companion] Companion disconnected from WhatsApp network.")

		case *events.LoggedOut:
			e.mu.Lock()
			e.connected = false
			e.pairedJID = ""
			e.mu.Unlock()
			e.ringBuffer.Clear()
			log.Println("[DUIT Companion] Companion session logged out by remote device.")

		case *events.Message:
			// Route live incoming messages to scanner
			e.scanner.HandleMessage(context.Background(), cli, evt)
		}
	})

	// 6. Auto-connect if already paired
	if device.ID != nil {
		go func() {
			if err := cli.Connect(); err != nil {
				log.Printf("[DUIT Companion] Error connecting existing companion session: %v", err)
			}
		}()
	}

	return nil
}

// PairPhone initiates the 8-digit phone linking procedure for the owner.
// Invariant: WebSocket connection MUST be established before calling PairPhone.
func (e *Engine) PairPhone(ctx context.Context, phone string) (string, error) {
	if !e.cfg.Enabled {
		return "", ErrCompanionDisabled
	}

	cleanPhone := cleanPhoneNumber(phone)
	if cleanPhone != e.cfg.OwnerPhone {
		return "", ErrNotOwner
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.client == nil {
		return "", fmt.Errorf("companion client not initialized")
	}

	if e.client.IsLoggedIn() {
		return "", ErrAlreadyLinked
	}

	// 1. Establish WebSocket connection if not already connected
	if !e.client.IsConnected() {
		log.Println("[DUIT Companion] Connecting websocket before PairPhone...")
		if err := e.client.Connect(); err != nil {
			return "", fmt.Errorf("failed connecting websocket: %w", err)
		}

		// Wait briefly for connection handshake
		connected := false
		for i := 0; i < 20; i++ {
			if e.client.IsConnected() {
				connected = true
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
		if !connected {
			return "", ErrConnectTimeout
		}
	}

	// 2. Request 8-digit pairing code with Chrome (Linux) user agent
	log.Printf("[DUIT Companion] Requesting PairPhone for %s...", cleanPhone)
	code, err := e.client.PairPhone(ctx, cleanPhone, true, whatsmeow.PairClientChrome, "Chrome (Linux)")
	if err != nil {
		return "", fmt.Errorf("failed generating pairing code: %w", err)
	}

	log.Printf("[DUIT Companion] Generated 8-digit pairing code successfully for %s", cleanPhone)
	return code, nil
}

// Unlink terminates the session, logs out from Meta, wipes the companion SQLite database, and clears RAM buffers.
func (e *Engine) Unlink(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.client != nil {
		if e.client.IsConnected() {
			_ = e.client.Logout(ctx)
			e.client.Disconnect()
		}
	}

	if e.container != nil {
		_ = e.container.Close()
	}

	e.ringBuffer.Clear()
	e.connected = false
	e.pairedJID = ""

	// Wipe companion DB file
	if err := os.Remove(e.cfg.DBPath); err != nil && !os.IsNotExist(err) {
		log.Printf("[DUIT Companion] Warning: failed removing companion DB file: %v", err)
	}

	// Reinitialize container with fresh device
	dbURI := fmt.Sprintf("file:%s?_pragma=foreign_keys(1)", e.cfg.DBPath)
	newContainer, err := sqlstore.New(ctx, "sqlite", dbURI, nil)
	if err == nil {
		e.container = newContainer
		newDev := newContainer.NewDevice()
		e.client = whatsmeow.NewClient(newDev, nil)
	}

	log.Println("[DUIT Companion] Successfully unlinked companion session, wiped DB, and cleared RAM buffers.")
	return nil
}

// GetStatus returns the live health and memory state of the companion engine.
func (e *Engine) GetStatus(ctx context.Context) map[string]interface{} {
	e.mu.RLock()
	defer e.mu.RUnlock()

	isLinked := e.client != nil && e.client.IsLoggedIn()
	isConnected := e.client != nil && e.client.IsConnected()
	activeAlerts := e.ringBuffer.Len()

	vipCount := 0
	if e.vipStore != nil {
		vips, err := e.vipStore.GetCompanionVIPs(ctx, e.cfg.OwnerPhone)
		if err == nil {
			vipCount = len(vips)
		}
	}

	return map[string]interface{}{
		"enabled":         e.cfg.Enabled,
		"owner_phone":     e.cfg.OwnerPhone,
		"is_linked":       isLinked,
		"is_connected":    isConnected,
		"paired_jid":      e.pairedJID,
		"buffered_alerts": activeAlerts,
		"vip_count":       vipCount,
	}
}

// GetRingBuffer returns the read-only alert buffer for prompt context injection.
func (e *Engine) GetRingBuffer() *RingBuffer {
	return e.ringBuffer
}

// IsOwner returns true if the phone matches the configured owner phone.
func (e *Engine) IsOwner(phone string) bool {
	return cleanPhoneNumber(phone) == e.cfg.OwnerPhone
}

func cleanPhoneNumber(phone string) string {
	clean := strings.TrimSpace(phone)
	var sb strings.Builder
	for _, r := range clean {
		if r >= '0' && r <= '9' {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}
