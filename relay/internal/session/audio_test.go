package session

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAudio_FFmpegSemaphoreSerialization(t *testing.T) {
	// Verify that ffmpegSem allows exactly 1 concurrent holder
	if cap(ffmpegSem) != 1 {
		t.Fatalf("expected ffmpegSem capacity 1, got: %d", cap(ffmpegSem))
	}

	// Acquire the single slot
	select {
	case ffmpegSem <- struct{}{}:
	default:
		t.Fatalf("expected to acquire semaphore slot")
	}

	// Second acquire must block until released
	acquiredSecond := false
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		select {
		case ffmpegSem <- struct{}{}:
			acquiredSecond = true
			<-ffmpegSem
		case <-ctx.Done():
			// Timed out as expected because semaphore was occupied
		}
	}()
	wg.Wait()

	if acquiredSecond {
		t.Fatalf("expected second concurrent acquire to be blocked by semaphore")
	}

	// Release first slot
	<-ffmpegSem
}

func TestAudio_TranscribeMultipartPayloadFormatting(t *testing.T) {
	var capturedContentType string
	var capturedAuthHeader string
	var capturedRequestJSON map[string]interface{}
	var capturedAudioBytes []byte

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedContentType = r.Header.Get("Content-Type")
		capturedAuthHeader = r.Header.Get("Authorization")

		mediaType, params, err := mime.ParseMediaType(capturedContentType)
		if err != nil || !strings.HasPrefix(mediaType, "multipart/") {
			http.Error(w, "invalid media type", http.StatusBadRequest)
			return
		}

		mr := multipart.NewReader(r.Body, params["boundary"])
		for {
			p, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}

			partName := p.FormName()
			if partName == "request" {
				var reqData map[string]interface{}
				_ = json.NewDecoder(p).Decode(&reqData)
				capturedRequestJSON = reqData
			} else if partName == "audio" {
				capturedAudioBytes, _ = io.ReadAll(p)
			}
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"text": "Schedule a meeting with the engineering team tomorrow at 10 AM",
		})
	}))
	defer server.Close()

	ctx := context.Background()
	mockWavBytes := []byte("RIFF1234WAVEfmt mock audio data")
	apiKey := "test_meta_api_key_123"

	transcript, err := TranscribeAudio(ctx, apiKey, server.URL, mockWavBytes, server.Client())
	if err != nil {
		t.Fatalf("unexpected transcription error: %v", err)
	}

	expectedTranscript := "Schedule a meeting with the engineering team tomorrow at 10 AM"
	if transcript != expectedTranscript {
		t.Fatalf("expected transcript %q, got: %q", expectedTranscript, transcript)
	}

	// Verify Auth header
	if capturedAuthHeader != "Bearer "+apiKey {
		t.Fatalf("expected Auth Bearer %s, got: %s", apiKey, capturedAuthHeader)
	}

	// Verify request JSON fields
	if capturedRequestJSON["model"] != "muse-voice-transcribe-1.0" {
		t.Fatalf("expected model muse-voice-transcribe-1.0, got: %v", capturedRequestJSON["model"])
	}
	if capturedRequestJSON["audioEncoding"] != "WAV" {
		t.Fatalf("expected audioEncoding WAV, got: %v", capturedRequestJSON["audioEncoding"])
	}
	if capturedRequestJSON["mode"] != "PUSH_TO_TALK" {
		t.Fatalf("expected mode PUSH_TO_TALK, got: %v", capturedRequestJSON["mode"])
	}

	langs := capturedRequestJSON["languageBias"].([]interface{})
	if len(langs) != 1 || langs[0] != "English" {
		t.Fatalf("expected languageBias [English], got: %v", langs)
	}

	// Verify audio part bytes
	if string(capturedAudioBytes) != string(mockWavBytes) {
		t.Fatalf("audio bytes mismatched in multipart request")
	}
}

func TestAudio_BuildWavHeader(t *testing.T) {
	pcmLen := 48000 // 1 second of 24kHz 16-bit mono
	hdr := BuildWavHeader(pcmLen, 24000, 1, 16)
	if len(hdr) != 44 {
		t.Fatalf("expected header length 44, got %d", len(hdr))
	}
	if string(hdr[0:4]) != "RIFF" {
		t.Fatalf("expected RIFF, got %s", string(hdr[0:4]))
	}
	if string(hdr[8:12]) != "WAVE" {
		t.Fatalf("expected WAVE, got %s", string(hdr[8:12]))
	}
	if string(hdr[12:16]) != "fmt " {
		t.Fatalf("expected 'fmt ', got %s", string(hdr[12:16]))
	}
	if string(hdr[36:40]) != "data" {
		t.Fatalf("expected data, got %s", string(hdr[36:40]))
	}
}

func TestVision_MultimodalPayloadFormatting(t *testing.T) {
	var capturedReq map[string]interface{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&capturedReq)

		w.Header().Set("Content-Type", "application/json")
		resp := map[string]interface{}{
			"output": []map[string]interface{}{
				{
					"type":    "message",
					"content": "The image shows a quarterly financial report with total revenue of $1.2M.",
				},
			},
			"usage": map[string]interface{}{
				"input_tokens":  240,
				"output_tokens": 45,
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	client := NewMetaChatClient("mock_api_key", server.URL)
	ctx := context.Background()
	mockBase64 := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

	res, err := client.GenerateVisionReply(ctx, "What are the numbers on this slide?", "You are DUIT assistant.", mockBase64)
	if err != nil {
		t.Fatalf("unexpected vision reply error: %v", err)
	}

	if !strings.Contains(res.Reply, "quarterly financial report") {
		t.Fatalf("unexpected reply content: %s", res.Reply)
	}

	// Verify model selection (must be muse-spark-1.3 for primary brain vision)
	if capturedReq["model"] != ModelTier2Spark {
		t.Fatalf("expected vision model %s, got: %v", ModelTier2Spark, capturedReq["model"])
	}

	// Verify reasoning effort is "medium" (Spark vision planning default)
	reasoning, ok := capturedReq["reasoning"].(map[string]interface{})
	if !ok || reasoning["effort"] != "medium" {
		t.Fatalf("expected reasoning.effort == 'medium', got: %v", reasoning)
	}

	// Verify strict privacy (store: false)
	if storeVal, ok := capturedReq["store"].(bool); !ok || storeVal {
		t.Fatalf("expected store: false for privacy, got: %v", capturedReq["store"])
	}

	// Verify input structure has text and image_url parts
	inputList := capturedReq["input"].([]interface{})
	if len(inputList) < 2 {
		t.Fatalf("expected at least 2 messages in input, got: %d", len(inputList))
	}

	userMsg := inputList[len(inputList)-1].(map[string]interface{})
	parts := userMsg["content"].([]interface{})
	if len(parts) != 2 {
		t.Fatalf("expected 2 content parts in user message, got: %d", len(parts))
	}

	part0 := parts[0].(map[string]interface{})
	if part0["type"] != "input_text" || !strings.Contains(part0["text"].(string), "What are the numbers") {
		t.Fatalf("invalid text part: %v", part0)
	}

	part1 := parts[1].(map[string]interface{})
	if part1["type"] != "input_image" {
		t.Fatalf("expected type input_image, got: %v", part1["type"])
	}
	imgURLStr, ok := part1["image_url"].(string)
	if !ok || !strings.HasPrefix(imgURLStr, "data:image/jpeg;base64,") {
		t.Fatalf("invalid image_url data url: %v", part1["image_url"])
	}
}
