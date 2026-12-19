package guard

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var (
	// keywordBeforeOTP matches: (otp|verification code|passcode|...) followed by 4-8 digits
	keywordBeforeOTP = regexp.MustCompile(`(?i)\b(?:otp|one-time\s+password|verification\s+code|passcode|login\s+code|auth\s+code)\b(?:\s*[:=is-]+\s*|\s+)(\d{4,8})\b`)

	// digitsBeforeOTP matches: 4-8 digits followed by (is your otp|is your verification code|...)
	digitsBeforeOTP = regexp.MustCompile(`(?i)\b(\d{4,8})\b(?:\s+is\s+(?:your\s+)?(?:otp|one-time\s+password|verification\s+code|passcode|login\s+code|auth\s+code))\b`)

	// cvvPattern matches: (cvv|cvc|cvv2|cvc2|security code) followed by 3-4 digits
	cvvPattern = regexp.MustCompile(`(?i)\b(?:cvv2?|cvc2?|security\s+code)\b(?:\s*[:=is-]+\s*|\s+)(\d{3,4})\b`)

	// pinPattern matches: (pin|atm pin|secret pin|pin code|mpin) followed by 4-6 digits
	pinPattern = regexp.MustCompile(`(?i)\b(?:atm\s+pin|secret\s+pin|pin\s+code|mpin|pin)\b(?:\s*[:=is-]+\s*|\s+)(\d{4,6})\b`)

	// potentialCardPattern matches digit strings separated by spaces or hyphens (13 to 19 digits).
	// Crucially, the last element is \d so it never consumes a trailing space or punctuation.
	potentialCardPattern = regexp.MustCompile(`\b(?:\d[ -]?){12,18}\d\b`)
)

// StripInvisibleUnicode removes zero-width characters, directional formatting,
// and invisible tag characters from the input string:
// - U+200B to U+200F (ZWSP, ZWNJ, ZWJ, LRM, RLM)
// - U+202A to U+202E (LRE, RLE, PDF, LRO, RLO)
// - U+E0000 to U+E007F (Tags block)
func StripInvisibleUnicode(s string) string {
	var b strings.Builder
	b.Grow(len(s))

	for _, r := range s {
		switch {
		case r >= 0x200B && r <= 0x200F:
			// Strip Zero-Width and directional markers
			continue
		case r >= 0x202A && r <= 0x202E:
			// Strip directional formatting overrides
			continue
		case r >= 0xE0000 && r <= 0xE007F:
			// Strip invisible Unicode Tag characters
			continue
		default:
			b.WriteRune(r)
		}
	}

	return b.String()
}

// isLuhnValid checks if a digit string satisfies the Luhn formula (mod 10).
func isLuhnValid(number string) bool {
	var digits []int
	for _, r := range number {
		if unicode.IsDigit(r) {
			d, err := strconv.Atoi(string(r))
			if err != nil {
				return false
			}
			digits = append(digits, d)
		}
	}

	n := len(digits)
	if n < 13 || n > 19 {
		return false
	}

	checksum := 0
	double := false
	for i := n - 1; i >= 0; i-- {
		d := digits[i]
		if double {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		checksum += d
		double = !double
	}

	return checksum%10 == 0
}

// ScrubCards finds and redacts valid payment card numbers (13-19 digits satisfying Luhn).
func ScrubCards(s string) string {
	return potentialCardPattern.ReplaceAllStringFunc(s, func(match string) string {
		cleaned := strings.Map(func(r rune) rune {
			if unicode.IsDigit(r) {
				return r
			}
			return -1
		}, match)

		if isLuhnValid(cleaned) {
			return "[CARD REDACTED]"
		}
		return match
	})
}

// ScrubOTPs redacts OTPs formatted either keyword-first or digits-first.
func ScrubOTPs(s string) string {
	// 1. Keyword before digits: replace the matched digit group with [OTP REDACTED]
	res := keywordBeforeOTP.ReplaceAllStringFunc(s, func(match string) string {
		submatches := keywordBeforeOTP.FindStringSubmatch(match)
		if len(submatches) >= 2 {
			digitPart := submatches[1]
			idx := strings.LastIndex(match, digitPart)
			if idx != -1 {
				return match[:idx] + "[OTP REDACTED]" + match[idx+len(digitPart):]
			}
		}
		return "[OTP REDACTED]"
	})

	// 2. Digits before keyword: replace leading digits
	res = digitsBeforeOTP.ReplaceAllStringFunc(res, func(match string) string {
		submatches := digitsBeforeOTP.FindStringSubmatch(match)
		if len(submatches) >= 2 {
			digitPart := submatches[1]
			idx := strings.Index(match, digitPart)
			if idx != -1 {
				return match[:idx] + "[OTP REDACTED]" + match[idx+len(digitPart):]
			}
		}
		return "[OTP REDACTED]"
	})

	return res
}

// ScrubCVVs redacts CVV/CVC 3-4 digit codes.
func ScrubCVVs(s string) string {
	return cvvPattern.ReplaceAllStringFunc(s, func(match string) string {
		submatches := cvvPattern.FindStringSubmatch(match)
		if len(submatches) >= 2 {
			digitPart := submatches[1]
			idx := strings.LastIndex(match, digitPart)
			if idx != -1 {
				return match[:idx] + "[CVV REDACTED]" + match[idx+len(digitPart):]
			}
		}
		return "[CVV REDACTED]"
	})
}

// ScrubPINs redacts ATM and personal PINs.
func ScrubPINs(s string) string {
	return pinPattern.ReplaceAllStringFunc(s, func(match string) string {
		submatches := pinPattern.FindStringSubmatch(match)
		if len(submatches) >= 2 {
			digitPart := submatches[1]
			idx := strings.LastIndex(match, digitPart)
			if idx != -1 {
				return match[:idx] + "[PIN REDACTED]" + match[idx+len(digitPart):]
			}
		}
		return "[PIN REDACTED]"
	})
}

// Scrub applies the complete bidirectional sanitization pipeline:
// 1. Strips invisible Unicode to prevent bypass and smuggling
// 2. Redacts payment card numbers
// 3. Redacts OTPs (bidirectional: keyword before digits & digits before keyword)
// 4. Redacts CVV/CVC codes
// 5. Redacts PINs
func Scrub(text string) string {
	if text == "" {
		return ""
	}

	sanitized := StripInvisibleUnicode(text)
	sanitized = ScrubCards(sanitized)
	sanitized = ScrubOTPs(sanitized)
	sanitized = ScrubCVVs(sanitized)
	sanitized = ScrubPINs(sanitized)

	return sanitized
}
