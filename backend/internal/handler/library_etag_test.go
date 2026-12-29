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
	exec(`INSERT INTO users(id, username, nickname, password_hash, role) VALUES ('u2', 'reader', 'Reader', 'hash', 'USER')`)
	exec(`INSERT INTO libraries(id, name, type, library_type, updated_at) VALUES ('lib1', 'Books', 'LOCAL', 'book', ?)`, now)
	exec(`INSERT INTO libraries(id, name, type, library_type, updated_at) VALUES ('lib2', 'Comics', 'LOCAL', 'comic', ?)`, now)
	exec(`INSERT INTO user_libraries(user_id, library_id) VALUES ('u2', 'lib1')`)
	exec(`INSERT INTO series(id, library_id, title, path, extension, updated_at, last_content_updated_at) VALUES ('s1', 'lib1', 'Book 1', '/s1', 'TXT', ?, ?)`, now, now)
	exec(`INSERT INTO series_metadata(series_id, original_title) VALUES ('s1', 'Orig 1')`)

	seriesRepo := repository.NewSeriesRepository()
	volumeRepo := repository.NewVolumeRepository()
	chapterRepo := repository.NewChapterRepository()
	enrichSvc := service.NewSeriesEnrichService(seriesRepo, chapterRepo, volumeRepo)
	h := NewSeriesHandler(
		seriesRepo,
		nil,
		repository.NewLibraryRepository(),
		service.NewAuthService(repository.NewUserRepository(), repository.NewSessionRepository(), &config.Config{}),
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
		uid := c.Get("X-Test-User")
		if uid == "" {
			uid = "u1"
		}
		role := c.Get("X-Test-Role")
		if role == "" {
			role = string(model.RoleMaster)
		}
		c.Locals("userID", uid)
		c.Locals("role", model.Role(role))
		return h.ListByLibrary(c)
	})

	doReq := func(path, ifNoneMatch, uid, role string) *http.Response {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		if uid != "" {
			req.Header.Set("X-Test-User", uid)
		}
		if role != "" {
			req.Header.Set("X-Test-Role", role)
		}
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 1. Initial 200 + ETag, then 304 when unchanged
	resp1 := doReq("/libraries/lib1/series", "", "u1", "MASTER")
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("first status = %d, want 200", resp1.StatusCode)
	}
	etag1 := resp1.Header.Get("ETag")
	if etag1 == "" {
		t.Fatal("expected non-empty ETag header")
	}

	resp2 := doReq("/libraries/lib1/series", etag1, "u1", "MASTER")
	if resp2.StatusCode != http.StatusNotModified {
		t.Fatalf("unchanged status = %d, want 304", resp2.StatusCode)
	}

	// Proxy/CDN gzip compression may weaken strong ETags to W/"..."; must still return 304.
	resp2Weak := doReq("/libraries/lib1/series", "W/"+etag1, "u1", "MASTER")
	if resp2Weak.StatusCode != http.StatusNotModified {
		t.Fatalf("weak If-None-Match status = %d, want 304", resp2Weak.StatusCode)
	}

	// 2. UpdatePreservingUpdatedAt (title/metadata change without touching updated_at) must invalidate ETag
	s, err := seriesRepo.FindByID(nil, "s1", "u1")
	if err != nil || s == nil {
		t.Fatalf("FindByID failed: %v", err)
	}
	s.Title = "Book 1 Renamed"
	if err = seriesRepo.UpdatePreservingUpdatedAt(nil, s); err != nil {
		t.Fatal(err)
	}
	resp3 := doReq("/libraries/lib1/series", etag1, "u1", "MASTER")
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("status after UpdatePreservingUpdatedAt = %d, want 200", resp3.StatusCode)
	}
	etag3 := resp3.Header.Get("ETag")
	if etag3 == "" || etag3 == etag1 {
		t.Fatalf("ETag did not change after UpdatePreservingUpdatedAt: %q", etag3)
	}

	// 3. original_title_locale setting change must invalidate ETag
	exec(`INSERT INTO server_settings(key, value) VALUES ('original_title_locale', 'ja') ON CONFLICT(key) DO UPDATE SET value = excluded.value`)
	resp4 := doReq("/libraries/lib1/series", etag3, "u1", "MASTER")
	if resp4.StatusCode != http.StatusOK {
		t.Fatalf("status after original_title_locale change = %d, want 200", resp4.StatusCode)
	}
	etag4 := resp4.Header.Get("ETag")
	if etag4 == "" || etag4 == etag3 {
		t.Fatalf("ETag did not change after original_title_locale change: %q", etag4)
	}

	// 4. SYSTEM likes library: changing user library permissions or source library settings must invalidate ETag
	respSys1 := doReq("/libraries/system-likes/series", "", "u2", "USER")
	if respSys1.StatusCode != http.StatusOK {
		t.Fatalf("system-likes initial status = %d, want 200", respSys1.StatusCode)
	}
	etagSys1 := respSys1.Header.Get("ETag")

	exec(`INSERT INTO user_libraries(user_id, library_id) VALUES ('u2', 'lib2')`)
	respSys2 := doReq("/libraries/system-likes/series", etagSys1, "u2", "USER")
	if respSys2.StatusCode != http.StatusOK {
		t.Fatalf("system-likes status after permission change = %d, want 200", respSys2.StatusCode)
	}
	etagSys2 := respSys2.Header.Get("ETag")
	if etagSys2 == "" || etagSys2 == etagSys1 {
		t.Fatalf("system-likes ETag did not change after permission change: %q", etagSys2)
	}

	exec(`UPDATE libraries SET original_title_override = 1, library_type = 'novel' WHERE id = 'lib1'`)
	respSys3 := doReq("/libraries/system-likes/series", etagSys2, "u2", "USER")
	if respSys3.StatusCode != http.StatusOK {
		t.Fatalf("system-likes status after source library setting change = %d, want 200", respSys3.StatusCode)
	}
}
