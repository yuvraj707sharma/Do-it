package session

import (
	"bytes"
	"compress/zlib"
	"io"
	"regexp"
	"strings"
)

var (
	spaceRegexp = regexp.MustCompile(`\s+`)
)

// ExtractPDFText extracts human-readable text from a PDF byte slice.
// It parses both uncompressed text streams and FlateDecode (zlib) compressed streams,
// extracting text from PDF text operators (Tj, TJ, ', ") and falling back to printable ASCII runs.
func ExtractPDFText(data []byte, maxChars int) string {
	if len(data) == 0 {
		return ""
	}

	var sb strings.Builder

	// 1. Scan for stream ... endstream blocks
	streamStartTag := []byte("stream")
	streamEndTag := []byte("endstream")

	pos := 0
	for {
		startIdx := bytes.Index(data[pos:], streamStartTag)
		if startIdx == -1 {
			break
		}
		streamDataStart := pos + startIdx + len(streamStartTag)
		// Skip \r\n or \n following "stream"
		if streamDataStart < len(data) && data[streamDataStart] == '\r' {
			streamDataStart++
		}
		if streamDataStart < len(data) && data[streamDataStart] == '\n' {
			streamDataStart++
		}

		endIdx := bytes.Index(data[streamDataStart:], streamEndTag)
		if endIdx == -1 {
			break
		}
		streamDataEnd := streamDataStart + endIdx
		rawStream := data[streamDataStart:streamDataEnd]
		// PDF specification: single newline before endstream is part of the delimiter, not stream data
		if len(rawStream) > 0 && rawStream[len(rawStream)-1] == '\n' {
			rawStream = rawStream[:len(rawStream)-1]
			if len(rawStream) > 0 && rawStream[len(rawStream)-1] == '\r' {
				rawStream = rawStream[:len(rawStream)-1]
			}
		}

		// Check dictionary preceding "stream" for /FlateDecode and font/image markers
		dictStart := pos + startIdx - 500
		if dictStart < 0 {
			dictStart = 0
		}
		dictSlice := data[dictStart : pos+startIdx]
		if lastOpen := bytes.LastIndex(dictSlice, []byte("<<")); lastOpen != -1 {
			dictSlice = dictSlice[lastOpen:]
		}

		// Skip font streams (Type1, TrueType, CIDFont), font descriptors, and images
		if bytes.Contains(dictSlice, []byte("/FontFile")) ||
			bytes.Contains(dictSlice, []byte("/FontDescriptor")) ||
			bytes.Contains(dictSlice, []byte("/CIDFontType")) ||
			bytes.Contains(dictSlice, []byte("/Type1C")) ||
			bytes.Contains(dictSlice, []byte("/Type /Font")) ||
			bytes.Contains(dictSlice, []byte("/Type/Font")) ||
			bytes.Contains(dictSlice, []byte("/Subtype /Image")) ||
			bytes.Contains(dictSlice, []byte("/Subtype/Image")) ||
			bytes.Contains(dictSlice, []byte("/Subtype /CIDFontType0C")) ||
			bytes.Contains(dictSlice, []byte("/Length1")) ||
			bytes.Contains(dictSlice, []byte("/Length2")) ||
			bytes.Contains(dictSlice, []byte("/Length3")) {
			pos = streamDataEnd + len(streamEndTag)
			continue
		}

		isFlate := bytes.Contains(dictSlice, []byte("FlateDecode"))

		var decompressed []byte
		if isFlate {
			zr, err := zlib.NewReader(bytes.NewReader(rawStream))
			if err == nil {
				decompressed, _ = io.ReadAll(zr)
				_ = zr.Close()
			}
		}
		if len(decompressed) == 0 {
			decompressed = rawStream
		}

		if len(decompressed) > 0 {
			// A valid content stream MUST contain PDF text layout commands
			hasTextOp := bytes.Contains(decompressed, []byte("BT")) ||
				bytes.Contains(decompressed, []byte("Tj")) ||
				bytes.Contains(decompressed, []byte("TJ"))
			if hasTextOp {
				extractTextFromStream(decompressed, &sb, maxChars)
			}
		}

		if sb.Len() >= maxChars {
			break
		}

		pos = streamDataEnd + len(streamEndTag)
	}

	// 2. If stream parsing yielded no text, fallback to printable ASCII heuristic
	if sb.Len() == 0 {
		fallback := extractAsciiRunsFallback(data, maxChars)
		if fallback != "" {
			return fallback
		}
		return "[PDF document received, but no readable text layer found. It may be a scanned image-only PDF.]"
	}

	cleaned := spaceRegexp.ReplaceAllString(sb.String(), " ")
	cleaned = strings.TrimSpace(cleaned)
	if len(cleaned) > maxChars {
		cleaned = cleaned[:maxChars] + "..."
	}
	return cleaned
}

// extractTextFromStream parses PDF text operators (Tj, TJ) from decompressed stream bytes.
func extractTextFromStream(data []byte, sb *strings.Builder, maxChars int) {
	hasBT := bytes.Contains(data, []byte("BT")) && bytes.Contains(data, []byte("ET"))
	inBT := !hasBT
	inParen := false
	escaped := false
	var current strings.Builder

	for i := 0; i < len(data); i++ {
		b := data[i]

		if !inParen {
			if hasBT {
				if b == 'B' && i+1 < len(data) && data[i+1] == 'T' && (i == 0 || isPDFDelimiter(data[i-1])) && (i+2 == len(data) || isPDFDelimiter(data[i+2])) {
					inBT = true
					i++
					continue
				}
				if b == 'E' && i+1 < len(data) && data[i+1] == 'T' && (i == 0 || isPDFDelimiter(data[i-1])) && (i+2 == len(data) || isPDFDelimiter(data[i+2])) {
					inBT = false
					i++
					continue
				}
			}
			if !inBT {
				continue
			}

			if b == '(' {
				inParen = true
				escaped = false
				current.Reset()
				continue
			}
		}

		if inParen {
			if escaped {
				switch b {
				case 'n':
					current.WriteByte('\n')
				case 'r':
					current.WriteByte('\r')
				case 't':
					current.WriteByte('\t')
				case 'b':
					current.WriteByte('\b')
				case 'f':
					current.WriteByte('\f')
				case '(', ')', '\\':
					current.WriteByte(b)
				default:
					current.WriteByte(b)
				}
				escaped = false
			} else if b == '\\' {
				escaped = true
			} else if b == ')' {
				inParen = false
				str := current.String()
				trimmed := strings.TrimSpace(str)
				if len(trimmed) > 0 && isReasonablePDFText(trimmed) {
					sb.WriteString(trimmed)
					sb.WriteByte(' ')
				}
				current.Reset()
				if sb.Len() >= maxChars {
					return
				}
			} else {
				if (b >= 32 && b <= 126) || b == '\n' || b == '\r' || b == '\t' {
					current.WriteByte(b)
				}
			}
		}
	}
}

func isPDFDelimiter(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == '(' || b == ')' || b == '[' || b == ']' || b == '<' || b == '>' || b == '/' || b == '%'
}

func isReasonablePDFText(s string) bool {
	if len(s) == 0 {
		return false
	}
	printable := 0
	lettersOrDigits := 0
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			lettersOrDigits++
		}
		if r >= 32 && r <= 126 {
			printable++
		}
	}
	if len(s) > 4 && lettersOrDigits == 0 {
		return false
	}
	return float64(printable)/float64(len(s)) >= 0.70
}

// extractAsciiRunsFallback extracts continuous printable ASCII sequences as a last resort.
func extractAsciiRunsFallback(data []byte, maxChars int) string {
	var sb strings.Builder
	var run strings.Builder
	for _, b := range data {
		if b >= 32 && b < 127 {
			run.WriteByte(b)
		} else {
			if run.Len() >= 4 {
				s := run.String()
				// Skip typical PDF syntax markers
				if !strings.HasPrefix(s, "obj") && !strings.HasPrefix(s, "endobj") &&
					!strings.HasPrefix(s, "xref") && !strings.HasPrefix(s, "trailer") &&
					!strings.HasPrefix(s, "/Filter") && !strings.HasPrefix(s, "/Type") {
					sb.WriteString(s)
					sb.WriteByte(' ')
				}
			}
			run.Reset()
		}
		if sb.Len() >= maxChars {
			break
		}
	}
	return strings.TrimSpace(spaceRegexp.ReplaceAllString(sb.String(), " "))
}
