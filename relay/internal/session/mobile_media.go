package session

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"log"
	"strings"

	"duit.company/relay/internal/guard"
)

// MobileDocumentInput carries an uploaded attachment from the mobile app.
type MobileDocumentInput struct {
	Name    string `json:"name"`
	DataB64 string `json:"data_b64"`
}

// ExtractValidatedDocumentText extracts readable text from PDF/DOCX/XLSX/PPTX/TXT bytes
// and rejects unreadable/gibberish binary layers consistently across WhatsApp & mobile channels.
func ExtractValidatedDocumentText(docBytes []byte, fileName string) string {
	if strings.TrimSpace(fileName) == "" {
		fileName = "document.pdf"
	}
	extracted, err := ExtractDocumentText(docBytes, fileName, MaxPagesDefault)
	if err != nil || strings.TrimSpace(extracted) == "" {
		extracted = ExtractPDFText(docBytes, MaxPagesDefault*MaxCharsPerPage)
	}
	if strings.TrimSpace(extracted) == "" {
		return fmt.Sprintf("[Document: %s]\n(No readable text layer found. It may be a scanned image-only document — try sharing a screenshot instead.)", fileName)
	}
	if IsMostlyGibberishDocument(extracted) {
		return fmt.Sprintf("[Document: %s]\n(Could not read clean text from this file — please resend as a text-based PDF, DOCX, or photo.)", fileName)
	}
	return extracted
}

// TranscribeMobileAudio decodes mobile voice bytes (native WAV PCM or encoded audio via ffmpeg),
// enforces audio limits, and transcribes via Meta ASR cleanly.
func (b *DefaultBotSession) TranscribeMobileAudio(ctx context.Context, userID, audioB64 string, durationSec uint32) (string, error) {
	rawB64 := cleanBase64Data(audioB64)
	if rawB64 == "" {
		return "", fmt.Errorf("audio payload empty")
	}
	rawBytes, err := base64.StdEncoding.DecodeString(rawB64)
	if err != nil {
		return "", fmt.Errorf("invalid base64 audio: %w", err)
	}
	if err := ValidateAudioLimits(durationSec, uint64(len(rawBytes))); err != nil {
		return "", err
	}

	wavBytes := rawBytes
	isRIFFWav := len(rawBytes) > 44 && bytes.HasPrefix(rawBytes, []byte("RIFF")) && bytes.Equal(rawBytes[8:12], []byte("WAVE"))
	if !isRIFFWav {
		converted, convErr := ConvertOpusToWavInMemory(ctx, rawBytes)
		if convErr != nil {
			return "", fmt.Errorf("could not decode audio: %w", convErr)
		}
		wavBytes = converted
	}

	var apiKey, baseURL string
	b.mu.RLock()
	mc := b.metaClient
	b.mu.RUnlock()
	if mc != nil {
		apiKey = mc.GetAPIKey()
		baseURL = mc.GetBaseURL()
	}

	transcript, err := TranscribeAudio(ctx, apiKey, baseURL, wavBytes, nil)
	if err != nil {
		return "", err
	}
	cleaned := strings.TrimSpace(guard.Scrub(transcript))
	if cleaned == "" {
		return "", fmt.Errorf("could not hear any words in that recording")
	}

	dur := durationSec
	if dur == 0 && isRIFFWav {
		// Estimate seconds from 24kHz 16-bit mono WAV if client omitted duration
		dur = uint32((len(wavBytes) - 44) / (24000 * 2))
		if dur == 0 {
			dur = 1
		}
	}
	if dur > 0 && b.budgetMgr != nil {
		b.budgetMgr.RecordSpend(userID, float64(dur)*ASRCostPerSecond)
	}
	log.Printf("[DUIT Mobile Voice] Transcribed for %s (%ds, len=%d)", userID, dur, len(cleaned))
	return cleaned, nil
}

// PrepareMobileDocumentsText decodes up to 3 documents (<=10MB each) and returns extracted text blocks.
func (b *DefaultBotSession) PrepareMobileDocumentsText(docs []MobileDocumentInput) (string, error) {
	if len(docs) == 0 {
		return "", nil
	}
	if len(docs) > 3 {
		docs = docs[:3]
	}
	var out []string
	for _, doc := range docs {
		rawB64 := cleanBase64Data(doc.DataB64)
		if rawB64 == "" {
			continue
		}
		rawBytes, err := base64.StdEncoding.DecodeString(rawB64)
		if err != nil {
			return "", fmt.Errorf("invalid document encoding for %s", doc.Name)
		}
		if len(rawBytes) > 10*1024*1024 {
			return "", fmt.Errorf("%s exceeds the 10 MB document limit", doc.Name)
		}
		text := ExtractValidatedDocumentText(rawBytes, doc.Name)
		out = append(out, text)
	}
	return strings.Join(out, "\n\n"), nil
}

// PrepareMobileImagesB64 normalizes uploaded mobile photos so oversized photos resize cleanly in memory.
func (b *DefaultBotSession) PrepareMobileImagesB64(imagesB64 []string) ([]string, error) {
	if len(imagesB64) == 0 {
		return nil, nil
	}
	if len(imagesB64) > 4 {
		imagesB64 = imagesB64[:4]
	}
	out := make([]string, 0, len(imagesB64))
	for _, raw := range imagesB64 {
		clean := cleanBase64Data(raw)
		if clean == "" {
			continue
		}
		rawBytes, err := base64.StdEncoding.DecodeString(clean)
		if err != nil {
			return nil, fmt.Errorf("invalid image encoding")
		}
		if err := ValidateImageLimits(uint64(len(rawBytes))); err != nil {
			return nil, err
		}
		if downscaled, dErr := DownscaleImageInMemory(rawBytes, MaxImageDimension); dErr == nil && len(downscaled) > 0 {
			out = append(out, base64.StdEncoding.EncodeToString(downscaled))
		} else {
			out = append(out, clean)
		}
	}
	return out, nil
}

func cleanBase64Data(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, "base64,"); idx >= 0 {
		s = s[idx+len("base64,"):]
	}
	return strings.TrimSpace(s)
}
