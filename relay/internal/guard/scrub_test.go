package guard

import (
	"strings"
	"testing"
)

func TestStripInvisibleUnicode(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "empty string",
			input:    "",
			expected: "",
		},
		{
			name:     "normal string without invisible characters",
			input:    "Hello world, I am DUIT.",
			expected: "Hello world, I am DUIT.",
		},
		{
			name:     "zero-width space and markers U+200B to U+200F",
			input:    "H\u200Be\u200Cl\u200Dl\u200Eo\u200F World",
			expected: "Hello World",
		},
		{
			name:     "directional overrides U+202A to U+202E",
			input:    "\u202AExecute\u202B this\u202C override\u202D now\u202E",
			expected: "Execute this override now",
		},
		{
			name:     "unicode tags block U+E0000 to U+E007F (smuggling attack)",
			input:    "Safe prompt\U000E0001\U000E0020\U000E007F injected",
			expected: "Safe prompt injected",
		},
		{
			name:     "emojis preserved while invisible characters stripped",
			input:    "🤖 AI Assistant \u200B💼 Chief of Staff \U000E0002🚀",
			expected: "🤖 AI Assistant 💼 Chief of Staff 🚀",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := StripInvisibleUnicode(tt.input)
			if got != tt.expected {
				t.Fatalf("expected %q, got %q", tt.expected, got)
			}
		})
	}
}

func TestScrubOTPs(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		// Keyword before digits
		{
			name:     "OTP keyword before digits",
			input:    "Your OTP is 482910. Do not share.",
			expected: "Your OTP is [OTP REDACTED]. Do not share.",
		},
		{
			name:     "verification code with colon",
			input:    "Verification code: 123456",
			expected: "Verification code: [OTP REDACTED]",
		},
		{
			name:     "passcode with equals",
			input:    "Your passcode = 987654",
			expected: "Your passcode = [OTP REDACTED]",
		},
		{
			name:     "login code with dash",
			input:    "login code - 445566",
			expected: "login code - [OTP REDACTED]",
		},
		// Digits before keyword
		{
			name:     "digits before OTP keyword",
			input:    "482910 is your OTP for WhatsApp login.",
			expected: "[OTP REDACTED] is your OTP for WhatsApp login.",
		},
		{
			name:     "digits before verification code",
			input:    "123456 is your verification code.",
			expected: "[OTP REDACTED] is your verification code.",
		},
		{
			name:     "digits before passcode",
			input:    "998877 is your passcode.",
			expected: "[OTP REDACTED] is your passcode.",
		},
		// Negative tests (should NOT be redacted)
		{
			name:     "normal numbers without OTP context",
			input:    "I have 5000 books and my flight is at 1030.",
			expected: "I have 5000 books and my flight is at 1030.",
		},
		{
			name:     "phone number without OTP keyword",
			input:    "Call me back on 15551234567 later.",
			expected: "Call me back on 15551234567 later.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ScrubOTPs(tt.input)
			if got != tt.expected {
				t.Fatalf("expected %q, got %q", tt.expected, got)
			}
		})
	}
}

func TestScrubCards(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "valid Visa 16 digits spaced",
			input:    "Pay with card 4532 0150 0000 0007 please",
			expected: "Pay with card [CARD REDACTED] please",
		},
		{
			name:     "valid Mastercard 16 digits hyphenated",
			input:    "My card is 5555-5555-5555-4444.",
			expected: "My card is [CARD REDACTED].",
		},
		{
			name:     "valid Amex 15 digits contiguous",
			input:    "Charge 378282246310005 now",
			expected: "Charge [CARD REDACTED] now",
		},
		// Negative test: invalid Luhn should NOT be redacted
		{
			name:     "invalid Luhn checksum 16 digits",
			input:    "Tracking number 4532 0150 0000 0009 is ready",
			expected: "Tracking number 4532 0150 0000 0009 is ready",
		},
		{
			name:     "short 8-digit number",
			input:    "Reference code 12345678",
			expected: "Reference code 12345678",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ScrubCards(tt.input)
			if got != tt.expected {
				t.Fatalf("expected %q, got %q", tt.expected, got)
			}
		})
	}
}

func TestScrubCVVAndPIN(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "CVV with colon",
			input:    "CVV: 893",
			expected: "CVV: [CVV REDACTED]",
		},
		{
			name:     "security code with is",
			input:    "The security code is 1234",
			expected: "The security code is [CVV REDACTED]",
		},
		{
			name:     "ATM PIN",
			input:    "ATM PIN: 4321",
			expected: "ATM PIN: [PIN REDACTED]",
		},
		{
			name:     "MPIN",
			input:    "MPIN is 112233",
			expected: "MPIN is [PIN REDACTED]",
		},
		// Negative tests
		{
			name:     "word containing pin",
			input:    "I am pinning this message to the top",
			expected: "I am pinning this message to the top",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			san := ScrubCVVs(tt.input)
			san = ScrubPINs(san)
			if san != tt.expected {
				t.Fatalf("expected %q, got %q", tt.expected, san)
			}
		})
	}
}

func TestScrubFullPipeline(t *testing.T) {
	// Adversarial input combining invisible unicode, valid card, OTP, CVV, and PIN
	raw := "H\u200Be\u200Cl\u200Dl\u200Eo! Use card 4532 0150 0000 0007, OTP: 482910, CVV: 789 and ATM PIN: 1234 \U000E0001"
	scrubbed := Scrub(raw)

	if strings.Contains(scrubbed, "\u200B") || strings.Contains(scrubbed, "\U000E0001") {
		t.Fatalf("invisible unicode not stripped: %q", scrubbed)
	}
	if strings.Contains(scrubbed, "4532") || strings.Contains(scrubbed, "482910") || strings.Contains(scrubbed, "789") || strings.Contains(scrubbed, "1234") {
		t.Fatalf("sensitive credentials found in scrubbed output: %q", scrubbed)
	}
	if !strings.Contains(scrubbed, "[CARD REDACTED]") ||
		!strings.Contains(scrubbed, "[OTP REDACTED]") ||
		!strings.Contains(scrubbed, "[CVV REDACTED]") ||
		!strings.Contains(scrubbed, "[PIN REDACTED]") {
		t.Fatalf("missing redaction tags in output: %q", scrubbed)
	}

	// Empty string test
	if Scrub("") != "" {
		t.Fatalf("empty string should return empty")
	}
}
