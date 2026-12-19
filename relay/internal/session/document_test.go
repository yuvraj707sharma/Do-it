package session

import (
	"archive/zip"
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func TestExtractDocumentText_PDF(t *testing.T) {
	pdfData := []byte(`%PDF-1.4
1 0 obj
<< /Length 60 >>
stream
BT
/F1 12 Tf
(Quarterly Revenue Report) Tj
(Total ARR: $1.2M) Tj
ET
endstream
endobj
%%EOF`)

	text, err := ExtractDocumentText(pdfData, "financials.pdf", 7)
	if err != nil {
		t.Fatalf("unexpected error for PDF: %v", err)
	}
	if !strings.Contains(text, "Quarterly Revenue Report") || !strings.Contains(text, "Total ARR: $1.2M") {
		t.Fatalf("expected extracted text to contain PDF contents, got: %s", text)
	}
}

func TestExtractDocumentText_DOCX(t *testing.T) {
	// Build a valid in-memory DOCX zip container
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)

	docXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p><w:r><w:t>Executive Summary</w:t></w:r></w:p>
    <w:p><w:r><w:t>DUIT is an autonomous companion for founders.</w:t></w:r></w:p>
  </w:body>
</w:document>`

	f, err := w.Create("word/document.xml")
	if err != nil {
		t.Fatalf("failed to create zip entry: %v", err)
	}
	_, _ = f.Write([]byte(docXML))
	_ = w.Close()

	text, err := ExtractDocumentText(buf.Bytes(), "pitch_summary.docx", 7)
	if err != nil {
		t.Fatalf("unexpected error for DOCX: %v", err)
	}
	if !strings.Contains(text, "Executive Summary") || !strings.Contains(text, "autonomous companion for founders") {
		t.Fatalf("expected extracted DOCX text, got: %s", text)
	}
}

func TestExtractDocumentText_PPTX_UpTo7Slides(t *testing.T) {
	// Build a valid in-memory PPTX zip container with 10 slides
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)

	for i := 1; i <= 10; i++ {
		slideXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main">
  <p:cSld>
    <p:spTree>
      <p:sp>
        <p:txBody>
          <a:p><a:r><a:t>Slide %d Content: Key Metric #%d</a:t></a:r></a:p>
        </p:txBody>
      </p:sp>
    </p:spTree>
  </p:cSld>
</p:sld>`, i, i)

		f, err := w.Create(fmt.Sprintf("ppt/slides/slide%d.xml", i))
		if err != nil {
			t.Fatalf("failed to create slide %d: %v", i, err)
		}
		_, _ = f.Write([]byte(slideXML))
	}
	_ = w.Close()

	// Request with maxPages = 7
	text, err := ExtractDocumentText(buf.Bytes(), "investor_deck.pptx", 7)
	if err != nil {
		t.Fatalf("unexpected error for PPTX: %v", err)
	}

	// Must contain slides 1 through 7
	for i := 1; i <= 7; i++ {
		expected := fmt.Sprintf("Slide %d Content", i)
		if !strings.Contains(text, expected) {
			t.Fatalf("expected text to contain %s, got:\n%s", expected, text)
		}
	}

	// Must NOT contain slide 8, 9, or 10 due to 7-slide cap
	if strings.Contains(text, "Slide 8 Content") || strings.Contains(text, "Slide 10 Content") {
		t.Fatalf("expected PPTX to cap at 7 slides, but found slide 8/10 in output:\n%s", text)
	}
}

func TestExtractDocumentText_XLSX(t *testing.T) {
	// Build a valid in-memory XLSX zip container
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)

	sharedStringsXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <si><t>Q1 Revenue</t></si>
  <si><t>$450,000</t></si>
  <si><t>Q2 Revenue</t></si>
  <si><t>$620,000</t></si>
</sst>`

	f, err := w.Create("xl/sharedStrings.xml")
	if err != nil {
		t.Fatalf("failed to create xlsx shared strings: %v", err)
	}
	_, _ = f.Write([]byte(sharedStringsXML))
	_ = w.Close()

	text, err := ExtractDocumentText(buf.Bytes(), "metrics.xlsx", 7)
	if err != nil {
		t.Fatalf("unexpected error for XLSX: %v", err)
	}
	if !strings.Contains(text, "Q1 Revenue") || !strings.Contains(text, "$620,000") {
		t.Fatalf("expected extracted XLSX text, got: %s", text)
	}
}

func TestExtractDocumentText_PlainTextAndCSV(t *testing.T) {
	csvData := []byte("Name,Role,Email\nTushar,Developer,tushar@example.com\nYuvraj,Founder,yuvraj@duit.company")
	text, err := ExtractDocumentText(csvData, "team.csv", 7)
	if err != nil {
		t.Fatalf("unexpected error for CSV: %v", err)
	}
	if !strings.Contains(text, "tushar@example.com") || !strings.Contains(text, "yuvraj@duit.company") {
		t.Fatalf("expected extracted CSV data, got: %s", text)
	}
}

func TestExtractDocumentText_EmptyAndNil(t *testing.T) {
	_, err := ExtractDocumentText(nil, "empty.pdf", 7)
	if err == nil {
		t.Fatalf("expected error on nil document data")
	}
}
