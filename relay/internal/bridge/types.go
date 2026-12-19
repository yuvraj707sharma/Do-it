package bridge

// HeaderGatewaySecret is the loopback authentication header between Relay and Brain.
const HeaderGatewaySecret = "X-Gateway-Secret"

// InboundMessage represents an incoming WhatsApp message dispatched from Relay to Brain
// via POST /api/webhooks/whatsapp.
type InboundMessage struct {
	MessageID       string           `json:"message_id"`
	ChatJID         string           `json:"chat_jid"`
	SenderJID       string           `json:"sender_jid"`
	SenderPhone     string           `json:"sender_phone"`
	PushName        string           `json:"push_name,omitempty"`
	Content         string           `json:"content"`
	Timestamp       int64            `json:"timestamp"`
	IsFromMe        bool             `json:"is_from_me"`
	IsGroup         bool             `json:"is_group"`
	QuotedMessageID string           `json:"quoted_message_id,omitempty"`
	QuotedText      string           `json:"quoted_text,omitempty"`
	MediaType       string           `json:"media_type,omitempty"`
	MediaAttachment *MediaAttachment `json:"media_attachment,omitempty"`
}

// MediaAttachment holds optional in-memory audio or image payloads.
type MediaAttachment struct {
	MediaType       string   `json:"media_type"` // "audio" or "image"
	MimeType        string   `json:"mime_type"`
	DataBase64      string   `json:"data_base64"`
	DurationSeconds *float64 `json:"duration_seconds,omitempty"`
	FileSizeBytes   int64    `json:"file_size_bytes"`
}

// OutboundMessage represents a message dispatched from Brain to Relay
// via POST /internal/send.
type OutboundMessage struct {
	Recipient        string `json:"recipient"`
	Content          string `json:"content"`
	ReplyToMessageID string `json:"reply_to_message_id,omitempty"`
}

// SendResponse represents the response from Relay for POST /internal/send.
type SendResponse struct {
	Success   bool   `json:"success"`
	MessageID string `json:"message_id"`
	Timestamp int64  `json:"timestamp"`
	Error     string `json:"error,omitempty"`
}

// HealthResponse represents service health status.
type HealthResponse struct {
	Status        string `json:"status"`
	Service       string `json:"service"`
	UptimeSeconds int64  `json:"uptime_seconds"`
	Timestamp     int64  `json:"timestamp"`
}
