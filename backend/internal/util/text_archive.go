package util

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"path"
	"path/filepath"
	"strings"

	"github.com/facette/natsort"
)

const ZipEntrySeparator = "::"

var ErrNotTextOnlyArchive = errors.New("archive is not a txt-only or epub-only archive")

func JoinZipEntryPath(archivePath, entryName string) string {
	return archivePath + ZipEntrySeparator + entryName
}

func SplitZipEntryPath(fullPath string) (string, string, bool) {
	idx := strings.Index(fullPath, ZipEntrySeparator)
	if idx <= 0 || idx+len(ZipEntrySeparator) >= len(fullPath) {
		return "", "", false
	}
	return fullPath[:idx], fullPath[idx+len(ZipEntrySeparator):], true
}

func isArchiveImageExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp", ".avif", ".tif", ".tiff":
		return true
	default:
		return false
	}
}

// ListZipBookEntries inspects a ZIP/CBZ archive and returns sorted entry names
// when the archive contains ONLY .epub files ("epub") or ONLY .txt files ("txt")
// with zero image files.
func ListZipBookEntries(archivePath string) (string, []string, error) {
	r, err := zip.OpenReader(archivePath)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = r.Close() }()

	var epubNames []string
	var txtNames []string
	for _, f := range r.File {
		if f.FileInfo().IsDir() {
			continue
		}
		cleanName := strings.ReplaceAll(f.Name, "\\", "/")
		if strings.HasPrefix(cleanName, "__MACOSX/") || strings.Contains(cleanName, "/__MACOSX/") {
			continue
		}
		base := path.Base(cleanName)
		if strings.HasPrefix(base, ".") {
			continue
		}
		ext := strings.ToLower(filepath.Ext(base))
		if isArchiveImageExt(ext) {
			return "", nil, ErrNotTextOnlyArchive
		}
		switch ext {
		case ".epub":
			epubNames = append(epubNames, f.Name)
		case ".txt":
			txtNames = append(txtNames, f.Name)
		}
	}

	if len(epubNames) > 0 && len(txtNames) == 0 {
		natsort.Sort(epubNames)
		return "epub", epubNames, nil
	}
	if len(txtNames) > 0 && len(epubNames) == 0 {
		natsort.Sort(txtNames)
		return "txt", txtNames, nil
	}
	return "", nil, ErrNotTextOnlyArchive
}

// ReadZipEntryBytes reads a single entry from a ZIP/CBZ archive by exact entry name.
func ReadZipEntryBytes(archivePath, entryName string) ([]byte, error) {
	r, err := zip.OpenReader(archivePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()

	for _, f := range r.File {
		if f.Name == entryName {
			rc, openErr := f.Open()
			if openErr != nil {
				return nil, openErr
			}
			data, readErr := io.ReadAll(rc)
			_ = rc.Close()
			return data, readErr
		}
	}
	return nil, zip.ErrFormat
}

// EstimateEpubBytesPositions estimates total bytes and virtual positions from raw EPUB bytes.
func EstimateEpubBytesPositions(epubBytes []byte) (int64, int) {
	totalBytes := int64(len(epubBytes))
	r, err := zip.NewReader(bytes.NewReader(epubBytes), totalBytes)
	if err != nil {
		return totalBytes, 1
	}
	var textBytes int64
	for _, f := range r.File {
		ext := strings.ToLower(filepath.Ext(f.Name))
		if ext == ".xhtml" || ext == ".html" || ext == ".htm" {
			textBytes += int64(f.UncompressedSize64)
		}
	}
	positions := int(textBytes / 1024)
	if positions < 1 {
		positions = 1
	}
	return totalBytes, positions
}

// ReadTextFromZipArchive extracts and concatenates all .txt files inside a txt-only ZIP/CBZ archive.
func ReadTextFromZipArchive(archivePath string) (string, int64, string, error) {
	kind, txtNames, err := ListZipBookEntries(archivePath)
	if err != nil || kind != "txt" {
		return "", 0, "", ErrNotTextOnlyArchive
	}

	var combined strings.Builder
	var totalBytes int64
	detectedEncoding := ""

	for i, name := range txtNames {
		raw, readErr := ReadZipEntryBytes(archivePath, name)
		if readErr != nil {
			return "", 0, "", readErr
		}
		decoded, enc, decErr := DecodeRawText(raw)
		if decErr != nil {
			return "", 0, "", decErr
		}
		if detectedEncoding == "" {
			detectedEncoding = enc
		}
		totalBytes += int64(len(raw))
		if i > 0 && combined.Len() > 0 {
			combined.WriteString("\n\n")
		}
		combined.WriteString(decoded)
	}

	return combined.String(), totalBytes, detectedEncoding, nil
}
