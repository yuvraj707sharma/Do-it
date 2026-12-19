package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// BrainClient handles loopback HTTP communication from Relay to Brain (:8000).
type BrainClient struct {
	brainURL      string
	gatewaySecret string
	httpClient    *http.Client
}

// NewBrainClient creates a new BrainClient with explicit timeout.
func NewBrainClient(brainURL, gatewaySecret string, timeout time.Duration) *BrainClient {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &BrainClient{
		brainURL:      brainURL,
		gatewaySecret: gatewaySecret,
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}
}

// DispatchInbound sends an incoming WhatsApp message to the Brain's webhook.
func (c *BrainClient) DispatchInbound(ctx context.Context, msg InboundMessage) error {
	payload, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("failed to marshal inbound message: %w", err)
	}

	targetURL := fmt.Sprintf("%s/api/webhooks/whatsapp", c.brainURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("failed to create http request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(HeaderGatewaySecret, c.gatewaySecret)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("brain loopback dispatch failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("brain responded with status %d: %s", resp.StatusCode, string(body))
	}

	return nil
}
