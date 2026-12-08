package visual

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
)

// makeMinimalLosslessWebP constructs a valid VP8L 1-bit WebP header with the
// given width and height (1..16384), decodable by golang.org/x/image/webp.DecodeConfig.
func makeMinimalLosslessWebP(w, h int) []byte {
	// VP8L bitstream header: 1-byte signature 0x2f, followed by 4 little-endian bytes:
	// bits 0..13 = width-1, bits 14..27 = height-1, bit 28 = alpha, bits 29..31 = version (0).
	bits := uint32(w-1) | (uint32(h-1) << 14)
	vp8l := make([]byte, 5)
	vp8l[0] = 0x2f
	binary.LittleEndian.PutUint32(vp8l[1:5], bits)

	// RIFF container: "RIFF" + chunkSize + "WEBP" + "VP8L" + payloadLen + payload (+ pad byte to even length)
	paddedPayload := append(append([]byte(nil), vp8l...), 0x00)
	riffSize := uint32(4 + 8 + len(paddedPayload))
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, riffSize)
	buf.WriteString("WEBP")
	buf.WriteString("VP8L")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(vp8l)))
	buf.Write(paddedPayload)
	return buf.Bytes()
}

func TestValidateImageBytesSupportedFormats(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 12, 8))
	img.Set(0, 0, color.RGBA{R: 0x10, G: 0x80, B: 0xf0, A: 0xff})

	var pngBuf, jpgBuf, gifBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(&jpgBuf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	if err := gif.Encode(&gifBuf, img, nil); err != nil {
		t.Fatal(err)
	}
	webpBytes := makeMinimalLosslessWebP(12, 8)

	cases := []struct {
		name     string
		data     []byte
		wantMIME string
		wantExt  string
	}{
		{"png", pngBuf.Bytes(), "image/png", ".png"},
		{"jpeg", jpgBuf.Bytes(), "image/jpeg", ".jpg"},
		{"gif", gifBuf.Bytes(), "image/gif", ".gif"},
		{"webp", webpBytes, "image/webp", ".webp"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			meta, err := ValidateImageBytes(tc.data)
			if err != nil {
				t.Fatalf("ValidateImageBytes(%s) failed: %v", tc.name, err)
			}
			if meta.MIMEType != tc.wantMIME || meta.Ext != tc.wantExt {
				t.Fatalf("got (%q, %q), want (%q, %q)", meta.MIMEType, meta.Ext, tc.wantMIME, tc.wantExt)
			}
			if meta.Width != 12 || meta.Height != 8 || meta.Bytes != len(tc.data) {
				t.Fatalf("unexpected meta: %+v", meta)
			}
		})
	}
}

func TestValidateImageBytesRejections(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		if _, err := ValidateImageBytes(nil); err == nil {
			t.Fatal("expected error for empty bytes")
		}
	})

	t.Run("invalid magic bytes", func(t *testing.T) {
		if _, err := ValidateImageBytes([]byte("<html>not an image</html>")); err == nil {
			t.Fatal("expected error for invalid magic bytes")
		}
	})

	t.Run("oversized payload bytes", func(t *testing.T) {
		big := make([]byte, MaxImageBytes+1)
		copy(big, pngMagic)
		_, err := ValidateImageBytes(big)
		if err == nil || !strings.Contains(err.Error(), "exceeds limit") {
			t.Fatalf("expected size limit error, got %v", err)
		}
	})

	t.Run("oversized dimensions", func(t *testing.T) {
		tooWide := makeMinimalLosslessWebP(MaxImageDimension+1, 16)
		_, err := ValidateImageBytes(tooWide)
		if err == nil || !strings.Contains(err.Error(), "dimensions") {
			t.Fatalf("expected WebP dimension error, got %v", err)
		}

		// Valid-CRC PNG IHDR chunk declaring width=4097, height=16.
		var ihdr bytes.Buffer
		ihdr.WriteString("IHDR")
		_ = binary.Write(&ihdr, binary.BigEndian, uint32(MaxImageDimension+1))
		_ = binary.Write(&ihdr, binary.BigEndian, uint32(16))
		ihdr.Write([]byte{8, 2, 0, 0, 0})
		var pngHdr bytes.Buffer
		pngHdr.Write(pngMagic)
		_ = binary.Write(&pngHdr, binary.BigEndian, uint32(13))
		pngHdr.Write(ihdr.Bytes())
		_ = binary.Write(&pngHdr, binary.BigEndian, crc32.ChecksumIEEE(ihdr.Bytes()))
		if _, err := ValidateImageBytes(pngHdr.Bytes()); err == nil || !strings.Contains(err.Error(), "dimensions") {
			t.Fatalf("expected PNG dimension error, got %v", err)
		}
	})
}
