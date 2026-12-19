package session

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

func TestValidateAudioLimits(t *testing.T) {
	// 1. Valid audio: 60s, 1MB
	if err := ValidateAudioLimits(60, 1024*1024); err != nil {
		t.Fatalf("expected valid audio, got %v", err)
	}

	// 2. Audio > 2 mins (121s)
	if err := ValidateAudioLimits(121, 1024*1024); err != ErrAudioDurationExceeded {
		t.Fatalf("expected ErrAudioDurationExceeded, got %v", err)
	}

	// 3. Audio > 5MB
	if err := ValidateAudioLimits(30, 6*1024*1024); err != ErrAudioSizeExceeded {
		t.Fatalf("expected ErrAudioSizeExceeded, got %v", err)
	}
}

func TestValidateImageLimits(t *testing.T) {
	// 1. Valid image: 5MB
	if err := ValidateImageLimits(5 * 1024 * 1024); err != nil {
		t.Fatalf("expected valid image, got %v", err)
	}

	// 2. Image > 10MB
	if err := ValidateImageLimits(11 * 1024 * 1024); err != ErrImageSizeExceeded {
		t.Fatalf("expected ErrImageSizeExceeded, got %v", err)
	}
}

func TestDownscaleImageInMemory(t *testing.T) {
	// Create a 2000x1000 synthetic test image
	src := image.NewRGBA(image.Rect(0, 0, 2000, 1000))
	for y := 0; y < 1000; y++ {
		for x := 0; x < 2000; x++ {
			src.Set(x, y, color.RGBA{R: 255, G: 0, B: 0, A: 255})
		}
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, src, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode synthetic jpeg: %v", err)
	}

	downscaled, err := DownscaleImageInMemory(buf.Bytes(), 1024)
	if err != nil {
		t.Fatalf("downscale error: %v", err)
	}

	decoded, _, err := image.Decode(bytes.NewReader(downscaled))
	if err != nil {
		t.Fatalf("decode downscaled error: %v", err)
	}

	b := decoded.Bounds()
	if b.Dx() > 1024 || b.Dy() > 1024 {
		t.Fatalf("expected max dimension <= 1024, got %dx%d", b.Dx(), b.Dy())
	}
	if b.Dx() != 1024 {
		t.Fatalf("expected width to be scaled to 1024, got %d", b.Dx())
	}
}
