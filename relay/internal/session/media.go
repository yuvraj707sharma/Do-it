package session

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"
	"math"
	"os/exec"
	"strings"
)

const (
	MaxAudioDurationSeconds = 120              // 2 minutes
	MaxAudioFileSizeBytes   = 5 * 1024 * 1024  // 5 MB
	MaxImageFileSizeBytes   = 10 * 1024 * 1024 // 10 MB
	MaxImageDimension       = 1024             // 1024px max side
)

var stickerConvertSem = make(chan struct{}, 1)

// ConvertStickerToJPEGInMemory converts WhatsApp's WebP stickers into a vision-ready
// JPEG without writing user media to disk. Animated stickers are represented by frame 1.
func ConvertStickerToJPEGInMemory(ctx context.Context, data []byte, maxDim int) ([]byte, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("empty sticker payload")
	}
	if len(data) > MaxImageFileSizeBytes {
		return nil, ErrImageSizeExceeded
	}
	select {
	case stickerConvertSem <- struct{}{}:
		defer func() { <-stickerConvertSem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	cmd := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-loglevel", "error", "-threads", "1", "-i", "pipe:0", "-frames:v", "1", "-vf", fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease", maxDim, maxDim), "-f", "image2pipe", "-vcodec", "mjpeg", "pipe:1")
	cmd.Stdin = bytes.NewReader(data)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("sticker conversion failed: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("sticker conversion produced no image")
	}
	return out, nil
}

var (
	ErrAudioDurationExceeded = fmt.Errorf("voice note exceeds 2 minute limit")
	ErrAudioSizeExceeded     = fmt.Errorf("voice note exceeds 5 MB limit")
	ErrImageSizeExceeded     = fmt.Errorf("image exceeds 10 MB limit")
)

// ValidateAudioLimits checks duration and file size bounds for voice notes.
func ValidateAudioLimits(seconds uint32, length uint64) error {
	if seconds > MaxAudioDurationSeconds {
		return ErrAudioDurationExceeded
	}
	if length > MaxAudioFileSizeBytes {
		return ErrAudioSizeExceeded
	}
	return nil
}

// ValidateImageLimits checks file size bounds for images.
func ValidateImageLimits(length uint64) error {
	if length > MaxImageFileSizeBytes {
		return ErrImageSizeExceeded
	}
	return nil
}

// DownscaleImageInMemory resizes an image in memory so that its largest dimension
// is at most maxDim (1024px), returning JPEG-encoded bytes. Zero disk writes.
func DownscaleImageInMemory(imgBytes []byte, maxDim int) ([]byte, error) {
	if len(imgBytes) == 0 {
		return nil, fmt.Errorf("empty image bytes")
	}

	img, _, err := image.Decode(bytes.NewReader(imgBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to decode image: %w", err)
	}

	bounds := img.Bounds()
	width := bounds.Dx()
	height := bounds.Dy()

	if width <= maxDim && height <= maxDim {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}

	var newWidth, newHeight int
	if width > height {
		newWidth = maxDim
		newHeight = int(math.Round(float64(height) * float64(maxDim) / float64(width)))
	} else {
		newHeight = maxDim
		newWidth = int(math.Round(float64(width) * float64(maxDim) / float64(height)))
	}
	if newWidth < 1 {
		newWidth = 1
	}
	if newHeight < 1 {
		newHeight = 1
	}

	dst := image.NewRGBA(image.Rect(0, 0, newWidth, newHeight))
	scaleX := float64(width) / float64(newWidth)
	scaleY := float64(height) / float64(newHeight)

	for y := 0; y < newHeight; y++ {
		srcY := int(float64(y) * scaleY)
		if srcY >= height {
			srcY = height - 1
		}
		for x := 0; x < newWidth; x++ {
			srcX := int(float64(x) * scaleX)
			if srcX >= width {
				srcX = width - 1
			}
			dst.Set(x, y, img.At(bounds.Min.X+srcX, bounds.Min.Y+srcY))
		}
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 85}); err != nil {
		return nil, fmt.Errorf("failed to encode downscaled jpeg: %w", err)
	}

	return buf.Bytes(), nil
}
