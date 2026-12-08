package visual

import (
	"bytes"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"

	"golang.org/x/image/webp"
)

// ImageMeta describes a validated raster image artifact.
type ImageMeta struct {
	MIMEType string
	Ext      string
	Width    int
	Height   int
	Bytes    int
}

var pngMagic = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

// ValidateImageBytes verifies image size, magic bytes, and pixel dimensions for
// PNG, JPEG, GIF, and WebP payloads.
func ValidateImageBytes(data []byte) (ImageMeta, error) {
	if len(data) == 0 {
		return ImageMeta{}, fmt.Errorf("image data is empty")
	}
	if len(data) > MaxImageBytes {
		return ImageMeta{}, fmt.Errorf("image size %d bytes exceeds limit of %d bytes", len(data), MaxImageBytes)
	}

	mimeType, ext, decodeCfg, ok := sniffRasterImage(data)
	if !ok {
		return ImageMeta{}, fmt.Errorf("unsupported or invalid image format; expected PNG, JPEG, GIF, or WebP")
	}

	cfg, err := decodeCfg(bytes.NewReader(data))
	if err != nil {
		return ImageMeta{}, fmt.Errorf("decode %s header: %w", mimeType, err)
	}
	if cfg.Width < 1 || cfg.Width > MaxImageDimension || cfg.Height < 1 || cfg.Height > MaxImageDimension {
		return ImageMeta{}, fmt.Errorf(
			"image dimensions %dx%d out of allowed range 1..%d",
			cfg.Width, cfg.Height, MaxImageDimension,
		)
	}

	return ImageMeta{
		MIMEType: mimeType,
		Ext:      ext,
		Width:    cfg.Width,
		Height:   cfg.Height,
		Bytes:    len(data),
	}, nil
}

func sniffRasterImage(data []byte) (mimeType, ext string, decodeCfg func(io.Reader) (image.Config, error), ok bool) {
	switch {
	case len(data) >= len(pngMagic) && bytes.Equal(data[:len(pngMagic)], pngMagic):
		return "image/png", ".png", png.DecodeConfig, true
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		return "image/jpeg", ".jpg", jpeg.DecodeConfig, true
	case len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a"):
		return "image/gif", ".gif", gif.DecodeConfig, true
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp", ".webp", webp.DecodeConfig, true
	default:
		return "", "", nil, false
	}
}
