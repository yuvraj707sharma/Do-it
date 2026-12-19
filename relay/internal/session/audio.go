package session

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os/exec"
	"strings"
	"time"
)

// ffmpegSem limits concurrent ffmpeg execution to 1 to prevent OOM on low-memory ARM hardware.
var ffmpegSem = make(chan struct{}, 1)

// BuildWavHeader creates a standard 44-byte RIFF/WAV header with exact byte lengths for 16-bit PCM.
// This prevents non-seekable pipe:1 from emitting invalid or -1 WAV chunk sizes.
func BuildWavHeader(pcmLen int, sampleRate uint32, channels, bitsPerSample uint16) []byte {
	hdr := make([]byte, 44)
	// 0..3: "RIFF"
	copy(hdr[0:4], "RIFF")
	// 4..7: ChunkSize = 36 + pcmLen
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(36+pcmLen))
	// 8..11: "WAVE"
	copy(hdr[8:12], "WAVE")
	// 12..15: "fmt "
	copy(hdr[12:16], "fmt ")
	// 16..19: Subchunk1Size = 16 (for uncompressed PCM)
	binary.LittleEndian.PutUint32(hdr[16:20], 16)
	// 20..21: AudioFormat = 1 (PCM)
	binary.LittleEndian.PutUint16(hdr[20:22], 1)
	// 22..23: NumChannels
	binary.LittleEndian.PutUint16(hdr[22:24], channels)
	// 24..27: SampleRate
	binary.LittleEndian.PutUint32(hdr[24:28], sampleRate)
	// 28..31: ByteRate = SampleRate * NumChannels * BitsPerSample / 8
	byteRate := sampleRate * uint32(channels) * uint32(bitsPerSample) / 8
	binary.LittleEndian.PutUint32(hdr[28:32], byteRate)
	// 32..33: BlockAlign = NumChannels * BitsPerSample / 8
	blockAlign := channels * bitsPerSample / 8
	binary.LittleEndian.PutUint16(hdr[32:34], blockAlign)
	// 34..35: BitsPerSample
	binary.LittleEndian.PutUint16(hdr[34:36], bitsPerSample)
	// 36..39: "data"
	copy(hdr[36:40], "data")
	// 40..43: Subchunk2Size = pcmLen
	binary.LittleEndian.PutUint32(hdr[40:44], uint32(pcmLen))
	return hdr
}

// ConvertOpusToWavInMemory pipes accepted OGG/Opus bytes purely in memory through ffmpeg
// producing engine-native 16-bit mono raw PCM at 24000 Hz, then prepends a valid 44-byte WAV header.
// Zero disk writes.
func ConvertOpusToWavInMemory(ctx context.Context, opusBytes []byte) ([]byte, error) {
	if len(opusBytes) == 0 {
		return nil, fmt.Errorf("empty audio input")
	}

	// Acquire semaphore (max 1 concurrent ffmpeg process)
	select {
	case ffmpegSem <- struct{}{}:
		defer func() { <-ffmpegSem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-i", "pipe:0",
		"-ac", "1",
		"-ar", "24000",
		"-f", "s16le",
		"pipe:1",
	)

	cmd.Stdin = bytes.NewReader(opusBytes)
	var outBuf bytes.Buffer
	var errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("ffmpeg audio conversion error: %w (stderr: %s)", err, strings.TrimSpace(errBuf.String()))
	}

	pcmBytes := outBuf.Bytes()
	wavHeader := BuildWavHeader(len(pcmBytes), 24000, 1, 16)
	wavBytes := make([]byte, 0, len(wavHeader)+len(pcmBytes))
	wavBytes = append(wavBytes, wavHeader...)
	wavBytes = append(wavBytes, pcmBytes...)

	return wavBytes, nil
}

// TranscribeAudio sends multipart/form-data to POST https://api.meta.ai/v1/asr/transcribe:
// Part 1: "request" (application/json): {"model":"muse-voice-transcribe-1.0","audioEncoding":"WAV","mode":"PUSH_TO_TALK","languageBias":["English"]}
// Part 2: "audio" (audio/wav): wavBytes
func TranscribeAudio(ctx context.Context, apiKey, baseURL string, wavBytes []byte, client *http.Client) (string, error) {
	if len(wavBytes) == 0 {
		return "", fmt.Errorf("empty wav bytes for transcription")
	}
	if apiKey == "" {
		return "", fmt.Errorf("missing Meta API key for ASR")
	}
	if baseURL == "" {
		baseURL = "https://api.meta.ai/v1"
	}
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}

	var bodyBuf bytes.Buffer
	mpWriter := multipart.NewWriter(&bodyBuf)

	// Part 1: request JSON
	requestHeader := make(map[string][]string)
	requestHeader["Content-Disposition"] = []string{`form-data; name="request"`}
	requestHeader["Content-Type"] = []string{"application/json"}
	reqPart, err := mpWriter.CreatePart(requestHeader)
	if err != nil {
		return "", fmt.Errorf("failed creating request part: %w", err)
	}

	// languageBias: strictly ["English"] to avoid English phrases turning into Hindi Devanagari
	requestJSON := map[string]interface{}{
		"model":         "muse-voice-transcribe-1.0",
		"audioEncoding": "WAV",
		"mode":          "PUSH_TO_TALK",
		"languageBias":  []string{"English"},
	}
	if err := json.NewEncoder(reqPart).Encode(requestJSON); err != nil {
		return "", fmt.Errorf("failed encoding request part json: %w", err)
	}

	// Part 2: audio WAV file
	audioHeader := make(map[string][]string)
	audioHeader["Content-Disposition"] = []string{`form-data; name="audio"; filename="audio.wav"`}
	audioHeader["Content-Type"] = []string{"audio/wav"}
	audioPart, err := mpWriter.CreatePart(audioHeader)
	if err != nil {
		return "", fmt.Errorf("failed creating audio part: %w", err)
	}

	if _, err := audioPart.Write(wavBytes); err != nil {
		return "", fmt.Errorf("failed writing wav bytes to audio part: %w", err)
	}

	if err := mpWriter.Close(); err != nil {
		return "", fmt.Errorf("failed closing multipart writer: %w", err)
	}

	asrURL := strings.TrimRight(baseURL, "/") + "/asr/transcribe"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, asrURL, &bodyBuf)
	if err != nil {
		return "", fmt.Errorf("failed creating ASR http request: %w", err)
	}

	httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	httpReq.Header.Set("Content-Type", mpWriter.FormDataContentType())

	resp, err := client.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("ASR transcription request failed: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed reading ASR response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ASR error (HTTP %d): %s", resp.StatusCode, string(respBytes))
	}

	var asrResp struct {
		Text       string `json:"text"`
		Transcript string `json:"transcript"`
	}
	if err := json.Unmarshal(respBytes, &asrResp); err != nil {
		return "", fmt.Errorf("failed to parse ASR json response: %w", err)
	}

	transcript := strings.TrimSpace(asrResp.Transcript)
	if transcript == "" {
		transcript = strings.TrimSpace(asrResp.Text)
	}

	return transcript, nil
}
