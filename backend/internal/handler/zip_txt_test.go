package handler

import (
	"archive/zip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gofiber/fiber/v2"

	"github.com/aha-hyeong/kumiho/backend/internal/config"
	"github.com/aha-hyeong/kumiho/backend/internal/database"
	"github.com/aha-hyeong/kumiho/backend/internal/model"
	"github.com/aha-hyeong/kumiho/backend/internal/repository"
)

func createTestZip(t *testing.T, zipPath string, entries map[string][]byte) {
	t.Helper()
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, content := range entries {
		w, createErr := zw.Create(name)
		if createErr != nil {
			t.Fatal(createErr)
		}
		if _, writeErr := w.Write(content); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	if err = zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestServeChapterEpubSupportsTxtOnlyZipArchive(t *testing.T) {
	tmpDir := t.TempDir()
	if err := database.Connect(filepath.Join(tmpDir, "ziptxt.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = database.Close()
		database.DB = nil
	})

	txtZipPath := filepath.Join(tmpDir, "novel_001.zip")
	createTestZip(t, txtZipPath, map[string][]byte{
		"02.txt": []byte("둘째 화 본문입니다.\n재미있는 이야기."),
		"01.txt": []byte("첫째 화 본문입니다.\n시작합니다."),
	})

	imgZipPath := filepath.Join(tmpDir, "comic_001.zip")
	createTestZip(t, imgZipPath, map[string][]byte{
		"01.jpg": {0xFF, 0xD8, 0xFF, 0xD9},
		"note.txt": []byte("readme"),
	})

	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.DB.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO libraries(id, name, type, library_type) VALUES ('lib1', 'Books', 'LOCAL', 'book')`)
	exec(`INSERT INTO library_paths(id, library_id, path, sort_order) VALUES ('lp1', 'lib1', ?, 0)`, tmpDir)
	exec(`INSERT INTO series(id, library_id, title, path) VALUES ('s1', 'lib1', 'Novel', ?)`, tmpDir)
	exec(`INSERT INTO volumes(id, series_id, title, volume_number, path) VALUES ('v1', 's1', 'Vol 1', 1, ?)`, txtZipPath)
	exec(`INSERT INTO chapters(id, volume_id, title, chapter_number, path, page_count, total_positions) VALUES ('c-txt', 'v1', 'Ch 1', 1, ?, 1, 28)`, txtZipPath)
	exec(`INSERT INTO chapters(id, volume_id, title, chapter_number, path, page_count, total_positions) VALUES ('c-txt-entry', 'v1', 'Ch 1a', 2, ?, 1, 14)`, txtZipPath+"::01.txt")
	exec(`INSERT INTO chapters(id, volume_id, title, chapter_number, path, page_count, total_positions) VALUES ('c-img', 'v1', 'Ch 3', 3, ?, 1, 0)`, imgZipPath)

	h := NewImageHandler(
		repository.NewPageRepository(),
		repository.NewChapterRepository(),
		repository.NewVolumeRepository(),
		repository.NewSeriesRepository(),
		nil,
		&config.Config{DataDir: tmpDir},
	)

	app := fiber.New()
	app.Get("/chapters/:chapterId/epub", func(c *fiber.Ctx) error {
		c.Locals("userID", "u1")
		c.Locals("role", model.RoleMaster)
		return h.ServeChapterEpub(c)
	})

	// 1. TXT-only ZIP returns valid EPUB with X-Kumiho-Source-Format: txt
	resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/chapters/c-txt/epub", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("txt-only zip status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("X-Kumiho-Source-Format"); got != "txt" {
		t.Errorf("X-Kumiho-Source-Format = %q, want %q", got, "txt")
	}

	// 1b. Per-entry TXT inside ZIP (::01.txt) also returns valid EPUB
	respEntry, err := app.Test(httptest.NewRequest(http.MethodGet, "/chapters/c-txt-entry/epub", nil))
	if err != nil {
		t.Fatal(err)
	}
	if respEntry.StatusCode != http.StatusOK {
		t.Fatalf("txt entry in zip status = %d, want 200", respEntry.StatusCode)
	}
	if got := respEntry.Header.Get("X-Kumiho-Source-Format"); got != "txt" {
		t.Errorf("entry X-Kumiho-Source-Format = %q, want %q", got, "txt")
	}

	// 2. Mixed/image ZIP is rejected on /epub
	respImg, err := app.Test(httptest.NewRequest(http.MethodGet, "/chapters/c-img/epub", nil))
	if err != nil {
		t.Fatal(err)
	}
	if respImg.StatusCode != http.StatusBadRequest {
		t.Fatalf("image zip status = %d, want 400", respImg.StatusCode)
	}
}
