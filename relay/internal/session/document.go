package session

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
)

const (
	MaxPagesDefault = 7
	// Average page is ~400-500 words or ~2500 characters; 7 pages is ~17,500 characters.
	MaxCharsPerPage = 2500
)

// ExtractDocumentText extracts human-readable text from uploaded documents (PDF, DOCX, PPTX, XLSX, TXT, CSV, DOC, PPT).
// Capped at maxPages equivalent (default 7 pages/slides).
func ExtractDocumentText(data []byte, fileName string, maxPages int) (string, error) {
	if len(data) == 0 {
		return "", fmt.Errorf("document data is empty")
	}
	if maxPages <= 0 {
		maxPages = MaxPagesDefault
	}
	maxChars := maxPages * MaxCharsPerPage

	ext := strings.ToLower(filepath.Ext(fileName))

	switch ext {
	case ".pdf":
		text := ExtractPDFText(data, maxChars)
		return formatDocOutput(fileName, "PDF", text, maxPages), nil

	case ".docx":
		text, err := extractDocxText(data, maxChars)
		if err != nil {
			// Fallback to ASCII scanner if corrupt/non-standard zip
			text = extractAsciiRunsFallback(data, maxChars)
		}
		return formatDocOutput(fileName, "Word (DOCX)", text, maxPages), nil

	case ".pptx":
		text, slidesRead, err := extractPptxText(data, maxPages, maxChars)
		if err != nil {
			text = extractAsciiRunsFallback(data, maxChars)
		}
		header := fmt.Sprintf("PowerPoint (PPTX, %d slides)", slidesRead)
		return formatDocOutput(fileName, header, text, maxPages), nil

	case ".xlsx":
		text, err := extractXlsxText(data, maxChars)
		if err != nil {
			text = extractAsciiRunsFallback(data, maxChars)
		}
		return formatDocOutput(fileName, "Excel (XLSX)", text, maxPages), nil

	case ".txt", ".csv", ".tsv", ".md", ".json":
		text := extractPlainText(data, maxChars)
		return formatDocOutput(fileName, strings.ToUpper(strings.TrimPrefix(ext, ".")), text, maxPages), nil

	case ".doc", ".ppt", ".xls":
		// Legacy binary OLE2 formats: extract printable text runs
		text := extractLegacyOfficeText(data, maxChars)
		return formatDocOutput(fileName, "Legacy "+strings.ToUpper(strings.TrimPrefix(ext, "."))+" (Recommended: export as PDF or DOCX)", text, maxPages), nil

	default:
		// Unknown or generic: try PDF first if header matches, else ASCII
		if bytes.HasPrefix(data, []byte("%PDF-")) {
			text := ExtractPDFText(data, maxChars)
			return formatDocOutput(fileName, "PDF", text, maxPages), nil
		}
		text := extractPlainText(data, maxChars)
		if text == "" {
			text = extractAsciiRunsFallback(data, maxChars)
		}
		return formatDocOutput(fileName, "Document", text, maxPages), nil
	}
}

func formatDocOutput(fileName, formatName, text string, maxPages int) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return fmt.Sprintf("[Document: %s (%s)]\n(No readable text layer found. If this is a scanned document, please share as an image or text.)", fileName, formatName)
	}
	return fmt.Sprintf("[Document: %s (%s, up to %d pages/slides)]\n%s", fileName, formatName, maxPages, text)
}

// IsMostlyGibberishDocument detects binary/encoding garbage extracts (e.g. "-27;@EJOTY^chmrw|")
// so we ask the user for a cleaner file instead of feeding noise into the model.
func IsMostlyGibberishDocument(text string) bool {
	// Strip our standard header if present
	body := text
	if idx := strings.Index(text, "]\n"); idx >= 0 && strings.HasPrefix(text, "[Document:") {
		body = text[idx+2:]
	}
	body = strings.TrimSpace(body)
	if body == "" || strings.HasPrefix(body, "(No readable") || strings.HasPrefix(body, "(Could not read") {
		return false
	}
	runes := []rune(body)
	if len(runes) < 40 {
		return false
	}
	sample := runes
	if len(sample) > 1200 {
		sample = sample[:1200]
	}
	var letters, spaces, weird, symJunk int
	for _, r := range sample {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
			letters++
		case r == ' ' || r == '\n' || r == '\t' || r == '\r':
			spaces++
		case r < 32 || r == 127 || r > 0x2FFF:
			weird++
		case strings.ContainsRune("<>=;^|~`{}[]\\", r):
			symJunk++
		default:
			// punctuation/digits count as neutral
		}
	}
	n := len(sample)
	if n == 0 {
		return false
	}
	letterRatio := float64(letters) / float64(n)
	weirdRatio := float64(weird) / float64(n)
	symJunkRatio := float64(symJunk) / float64(n)
	// Clean resumes usually have plenty of letters; binary extracts often don't.
	if letterRatio < 0.35 && weirdRatio > 0.05 {
		return true
	}
	if letterRatio < 0.22 {
		return true
	}
	if symJunkRatio >= 0.15 && letterRatio < 0.45 {
		return true
	}
	// Detect CID/font-shifted printable-ASCII PDF garbage (e.g. "-27;@EJOTY^chmrw| F 3 6 > !")
	// where almost no real 3+ letter words appear alongside heavy symbol noise.
	fields := strings.Fields(string(sample))
	if len(fields) >= 15 {
		alpha3 := 0
		for _, tok := range fields {
			cnt := 0
			for _, r := range tok {
				if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
					cnt++
				}
			}
			if cnt >= 3 {
				alpha3++
			}
		}
		alpha3Ratio := float64(alpha3) / float64(len(fields))
		if (symJunkRatio >= 0.05 && alpha3Ratio < 0.12) || (len(fields) >= 25 && alpha3Ratio < 0.06) {
			return true
		}
	}
	return false
}

// extractDocxText extracts text from word/document.xml inside a .docx zip container.
func extractDocxText(data []byte, maxChars int) (string, error) {
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", err
	}

	for _, f := range r.File {
		if f.Name == "word/document.xml" {
			rc, err := f.Open()
			if err != nil {
				return "", err
			}
			defer rc.Close()
			return parseXMLText(rc, "t", "p", maxChars)
		}
	}
	return "", fmt.Errorf("word/document.xml not found in docx")
}

// extractPptxText extracts text from ppt/slides/slide*.xml up to maxSlides.
func extractPptxText(data []byte, maxSlides, maxChars int) (string, int, error) {
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", 0, err
	}

	// Find all slide files
	var slideFiles []*zip.File
	for _, f := range r.File {
		if strings.HasPrefix(f.Name, "ppt/slides/slide") && strings.HasSuffix(f.Name, ".xml") {
			slideFiles = append(slideFiles, f)
		}
	}

	// Sort slide files by slide number: slide1.xml, slide2.xml ...
	sort.Slice(slideFiles, func(i, j int) bool {
		numI := extractSlideNumber(slideFiles[i].Name)
		numJ := extractSlideNumber(slideFiles[j].Name)
		return numI < numJ
	})

	var sb strings.Builder
	slidesProcessed := 0

	for _, f := range slideFiles {
		if slidesProcessed >= maxSlides {
			break
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		slideNum := extractSlideNumber(f.Name)
		slideText, _ := parseXMLText(rc, "t", "p", maxChars)
		_ = rc.Close()

		if strings.TrimSpace(slideText) != "" {
			slidesProcessed++
			sb.WriteString(fmt.Sprintf("\n--- Slide %d ---\n", slideNum))
			sb.WriteString(slideText)
			sb.WriteByte('\n')
		}

		if sb.Len() >= maxChars {
			break
		}
	}

	return sb.String(), slidesProcessed, nil
}

func extractSlideNumber(name string) int {
	base := filepath.Base(name)
	base = strings.TrimPrefix(base, "slide")
	base = strings.TrimSuffix(base, ".xml")
	n, _ := strconv.Atoi(base)
	return n
}

// extractXlsxText extracts text from xl/sharedStrings.xml or worksheets in .xlsx.
func extractXlsxText(data []byte, maxChars int) (string, error) {
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", err
	}

	for _, f := range r.File {
		if f.Name == "xl/sharedStrings.xml" {
			rc, err := f.Open()
			if err != nil {
				continue
			}
			defer rc.Close()
			return parseXMLText(rc, "t", "si", maxChars)
		}
	}

	// Fallback to sheet1.xml
	for _, f := range r.File {
		if strings.HasPrefix(f.Name, "xl/worksheets/sheet") && strings.HasSuffix(f.Name, ".xml") {
			rc, err := f.Open()
			if err != nil {
				continue
			}
			defer rc.Close()
			return parseXMLText(rc, "v", "row", maxChars)
		}
	}
	return "", fmt.Errorf("sharedStrings or sheets not found in xlsx")
}

// parseXMLText parses an XML stream, extracting content inside textTag elements and separating on blockTag elements.
func parseXMLText(r io.Reader, textTag, blockTag string, maxChars int) (string, error) {
	decoder := xml.NewDecoder(r)
	var sb strings.Builder
	inTextTag := false

	for {
		token, err := decoder.Token()
		if err != nil {
			if err == io.EOF {
				break
			}
			return sb.String(), err
		}

		switch se := token.(type) {
		case xml.StartElement:
			if se.Name.Local == textTag {
				inTextTag = true
			}
		case xml.EndElement:
			if se.Name.Local == textTag {
				inTextTag = false
			} else if se.Name.Local == blockTag {
				sb.WriteString("\n")
			}
		case xml.CharData:
			if inTextTag {
				sb.WriteString(string(se))
				sb.WriteByte(' ')
			}
		}

		if sb.Len() >= maxChars {
			break
		}
	}

	return strings.TrimSpace(spaceRegexp.ReplaceAllString(sb.String(), " ")), nil
}

// extractPlainText parses plain text files (TXT, CSV, MD) with length cap.
func extractPlainText(data []byte, maxChars int) string {
	if len(data) > maxChars {
		return string(data[:maxChars]) + "..."
	}
	return string(data)
}

// extractLegacyOfficeText extracts readable strings from legacy binary formats (.doc, .ppt, .xls).
// Inspects both UTF-16LE and ASCII text streams.
func extractLegacyOfficeText(data []byte, maxChars int) string {
	var sb strings.Builder

	// 1. Try UTF-16LE scanner (typical in Word 97-2003 .doc binary tables)
	var u16Words []uint16
	for i := 0; i+1 < len(data); i += 2 {
		ch := uint16(data[i]) | (uint16(data[i+1]) << 8)
		if (ch >= 32 && ch <= 126) || ch == '\n' || ch == '\r' || ch == '\t' {
			u16Words = append(u16Words, ch)
		} else {
			if len(u16Words) >= 4 {
				runes := utf16.Decode(u16Words)
				sb.WriteString(string(runes))
				sb.WriteByte(' ')
			}
			u16Words = u16Words[:0]
		}
		if sb.Len() >= maxChars {
			break
		}
	}

	if sb.Len() > 100 {
		return strings.TrimSpace(spaceRegexp.ReplaceAllString(sb.String(), " "))
	}

	// 2. Fallback to ASCII scanner
	return extractAsciiRunsFallback(data, maxChars)
}
