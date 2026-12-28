package handler

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"

	"github.com/aha-hyeong/kumiho/backend/internal/config"
	"github.com/aha-hyeong/kumiho/backend/internal/database"
	"github.com/aha-hyeong/kumiho/backend/internal/model"
	"github.com/aha-hyeong/kumiho/backend/internal/repository"
	"github.com/aha-hyeong/kumiho/backend/internal/service"
)

func TestListByLibraryETagAndNotModified(t *testing.T) {
	if err := database.Connect(filepath.Join(t.TempDir(), "etag.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = database.Close()
		database.DB = nil
	})

	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.DB.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	exec(`INSERT INTO users(id, username, nickname, password_hash, role) VALUES ('u1', 'master', 'Master', 'hash', 'MASTER')`)
	exec(`INSERT INTO libraries(id, name, type, library_type, updated_at) VALUES ('lib1', 'Books', 'LOCAL', 'book', ?)`, now)
	exec(`INSERT INTO series(id, library_id, title, path, extension, updated_at, last_content_updated_at) VALUES ('s1', 'lib1', 'Book 1', '/s1', 'TXT', ?, ?)`, now, now)

	seriesRepo := repository.NewSeriesRepository()
	volumeRepo := repository.NewVolumeRepository()
	chapterRepo := repository.NewChapterRepository()
	enrichSvc := service.NewSeriesEnrichService(seriesRepo, chapterRepo, volumeRepo)
	h := NewSeriesHandler(
		seriesRepo,
		nil,
		repository.NewLibraryRepository(),
		nil,
		volumeRepo,
		chapterRepo,
		repository.NewPageRepository(),
		repository.NewVolumeCompletionRepository(),
		repository.NewChapterCompletionRepository(),
		nil,
		nil,
		repository.NewReadingProgressRepository(),
		nil,
		&config.Config{},
		enrichSvc,
	)

	app := fiber.New()
	app.Get("/libraries/:libraryId/series", func(c *fiber.Ctx) error {
		c.Locals("userID", "u1")
		c.Locals("role", model.RoleMaster)
		return h.ListByLibrary(c)
	})

	req1 := httptest.NewRequest(http.MethodGet, "/libraries/lib1/series", nil)
	resp1, err := app.Test(req1)
	if err != nil {
		t.Fatal(err)
	}
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("first status = %d, want 200", resp1.StatusCode)
	}
	etag1 := resp1.Header.Get("ETag")
	if etag1 == "" {
		t.Fatal("expected non-empty ETag header")
	}

	req2 := httptest.NewRequest(http.MethodGet, "/libraries/lib1/series", nil)
	req2.Header.Set("If-None-Match", etag1)
	resp2, err := app.Test(req2)
	if err != nil {
		t.Fatal(err)
	}
	if resp2.StatusCode != http.StatusNotModified {
		t.Fatalf("second status with matching If-None-Match = %d, want 304", resp2.StatusCode)
	}

	// Mutating bookmark state must invalidate the ETag
	exec(`INSERT INTO user_bookmarks(user_id, series_id, created_at) VALUES ('u1', 's1', ?)`, now.Add(time.Second))
	req3 := httptest.NewRequest(http.MethodGet, "/libraries/lib1/series", nil)
	req3.Header.Set("If-None-Match", etag1)
	resp3, err := app.Test(req3)
	if err != nil {
		t.Fatal(err)
	}
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("third status after bookmark mutation = %d, want 200", resp3.StatusCode)
	}
	etag3 := resp3.Header.Get("ETag")
	if etag3 == "" || etag3 == etag1 {
		t.Fatalf("expected updated ETag after mutation, got %q (prev %q)", etag3, etag1)
	}
}
