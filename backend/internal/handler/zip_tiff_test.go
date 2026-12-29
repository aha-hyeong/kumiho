package handler

import (
	"archive/zip"
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/image/tiff"
)

func TestReadImageFromArchive_TiffTranscodesToPNG(t *testing.T) {
	tmpDir := t.TempDir()
	zipPath := filepath.Join(tmpDir, "tiff-sample.zip")

	srcImg := image.NewRGBA(image.Rect(0, 0, 16, 12))
	srcImg.Set(0, 0, color.RGBA{R: 10, G: 20, B: 30, A: 255})

	var tiffBuf bytes.Buffer
	if err := tiff.Encode(&tiffBuf, srcImg, &tiff.Options{Compression: tiff.Deflate}); err != nil {
		t.Fatalf("tiff.Encode failed: %v", err)
	}

	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("os.Create failed: %v", err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("page_001.tif")
	if err != nil {
		t.Fatalf("zw.Create failed: %v", err)
	}
	if _, err := w.Write(tiffBuf.Bytes()); err != nil {
		t.Fatalf("w.Write failed: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zw.Close failed: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("f.Close failed: %v", err)
	}

	h := &ImageHandler{}
	data, contentType, err := h.readImageFromArchive(zipPath, "page_001.tif")
	if err != nil {
		t.Fatalf("readImageFromArchive failed: %v", err)
	}
	if contentType != "image/png" {
		t.Fatalf("expected contentType image/png, got %q", contentType)
	}

	decoded, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("expected valid PNG output, decode failed: %v", err)
	}
	if decoded.Bounds().Dx() != 16 || decoded.Bounds().Dy() != 12 {
		t.Fatalf("unexpected decoded dimensions: %dx%d", decoded.Bounds().Dx(), decoded.Bounds().Dy())
	}
}
