package bridge

import (
	"encoding/json"
	"testing"
)

func TestInboundMessage_Serialization(t *testing.T) {
	msg := InboundMessage{
		MessageID:       "WA-MSG-1001",
		ChatJID:         "15551234567@s.whatsapp.net",
		SenderJID:       "15551234567@s.whatsapp.net",
		SenderPhone:     "15551234567",
		PushName:        "Chief User",
		Content:         "Schedule meeting tomorrow at 10am with Alex",
		Timestamp:       1771923600,
		IsFromMe:        false,
		IsGroup:         false,
		QuotedMessageID: "WA-MSG-1000",
		MediaType:       "text",
	}

	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("failed to marshal InboundMessage: %v", err)
	}

	var parsed InboundMessage
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("failed to unmarshal InboundMessage: %v", err)
	}

	if parsed.MessageID != msg.MessageID || parsed.SenderPhone != msg.SenderPhone || parsed.Content != msg.Content {
		t.Fatalf("mismatched InboundMessage fields: %+v vs %+v", parsed, msg)
	}
}

func TestOutboundMessage_Serialization(t *testing.T) {
	out := OutboundMessage{
		Recipient:        "15551234567@s.whatsapp.net",
		Content:          "I have scheduled your meeting with Alex.",
		ReplyToMessageID: "WA-MSG-1001",
	}

	data, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("failed to marshal OutboundMessage: %v", err)
	}

	var parsed OutboundMessage
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("failed to unmarshal OutboundMessage: %v", err)
	}

	if parsed.Recipient != out.Recipient || parsed.Content != out.Content {
		t.Fatalf("mismatched OutboundMessage fields: %+v vs %+v", parsed, out)
	}
}

func TestSendResponse_Serialization(t *testing.T) {
	resp := SendResponse{
		Success:   true,
		MessageID: "WA-OUT-9999",
		Timestamp: 1771923605,
	}

	data, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("failed to marshal SendResponse: %v", err)
	}

	var parsed SendResponse
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("failed to unmarshal SendResponse: %v", err)
	}

	if !parsed.Success || parsed.MessageID != resp.MessageID {
		t.Fatalf("mismatched SendResponse fields: %+v vs %+v", parsed, resp)
	}
}
