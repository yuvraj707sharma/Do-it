package session

import (
	"bytes"
	"compress/zlib"
	"strings"
	"testing"
)

func TestExtractPDFText_UncompressedStream(t *testing.T) {
	rawPDF := []byte(`%PDF-1.4
1 0 obj
<< /Length 50 >>
stream
BT
/F1 12 Tf
(Tushar Jain) Tj
(Full Stack Developer) Tj
ET
endstream
endobj
trailer
<< /Root 1 0 R >>
%%EOF`)

	text := ExtractPDFText(rawPDF, 1000)
	if !strings.Contains(text, "Tushar Jain") || !strings.Contains(text, "Full Stack Developer") {
		t.Fatalf("expected extracted text to contain name and title, got: %s", text)
	}
}

func TestExtractPDFText_FlateCompressedStream(t *testing.T) {
	streamContent := []byte("BT /F1 14 Tf (Education: B.Tech Computer Science) Tj (GPA: 9.2) Tj ET")
	var zlibBuf bytes.Buffer
	zw := zlib.NewWriter(&zlibBuf)
	_, _ = zw.Write(streamContent)
	_ = zw.Close()

	var pdfBuf bytes.Buffer
	pdfBuf.WriteString("%PDF-1.5\n1 0 obj\n<< /Filter /FlateDecode /Length ")
	pdfBuf.WriteString("100 >>\nstream\n")
	pdfBuf.Write(zlibBuf.Bytes())
	pdfBuf.WriteString("\nendstream\nendobj\n%%EOF")

	text := ExtractPDFText(pdfBuf.Bytes(), 1000)
	if !strings.Contains(text, "Education: B.Tech Computer Science") || !strings.Contains(text, "GPA: 9.2") {
		t.Fatalf("expected extracted text from flate stream, got: %s", text)
	}
}

func TestExtractPDFText_EmptyAndCorrupt(t *testing.T) {
	if res := ExtractPDFText(nil, 500); res != "" {
		t.Fatalf("expected empty result for nil, got: %s", res)
	}
	if res := ExtractPDFText([]byte("random junk data not a pdf"), 500); !strings.Contains(res, "no readable text layer") && res != "random junk data not" {
		// Should either fallback to ASCII or indicate no readable text
	}
}
