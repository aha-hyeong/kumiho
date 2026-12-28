package service

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/aha-hyeong/kumiho/backend/internal/database"
	"github.com/aha-hyeong/kumiho/backend/internal/model"
	"github.com/aha-hyeong/kumiho/backend/internal/repository"
)

func TestSeriesEnrichSkipsThumbnailURLForCoverlessTXTSeries(t *testing.T) {
	if err := database.Connect(filepath.Join(t.TempDir(), "txt-thumb.db")); err != nil {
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
	now := time.Date(2026, 9, 24, 1, 2, 3, 0, time.UTC)
	exec(`INSERT INTO libraries(id, name, type, library_type) VALUES ('lib', 'Books', 'LOCAL', 'book')`)
	exec(`INSERT INTO series(id, library_id, title, path, extension, thumbnail_path, updated_at, last_content_updated_at) VALUES ('txt-nocover', 'lib', 'Plain Text', '/txt1', 'TXT', NULL, ?, ?)`, now, now)
	exec(`INSERT INTO series(id, library_id, title, path, extension, thumbnail_path, updated_at, last_content_updated_at) VALUES ('txt-cover', 'lib', 'Text With Cover', '/txt2', 'txt', '/covers/txt2.jpg', ?, ?)`, now, now)
	exec(`INSERT INTO series(id, library_id, title, path, extension, thumbnail_path, updated_at, last_content_updated_at) VALUES ('zip-nocover', 'lib', 'Zip Book', '/zip1', 'ZIP', NULL, ?, ?)`, now, now)

	seriesRepo := repository.NewSeriesRepository()
	svc := NewSeriesEnrichService(seriesRepo, repository.NewChapterRepository(), repository.NewVolumeRepository())
	ids := []string{"txt-nocover", "txt-cover", "zip-nocover"}

	assertByID := func(t *testing.T, label string, list []model.Series) {
		t.Helper()
		byID := make(map[string]model.Series, len(list))
		for _, s := range list {
			byID[s.ID] = s
		}
		if byID["txt-nocover"].ThumbnailURL != nil {
			t.Errorf("%s: txt-nocover ThumbnailURL = %q, want nil", label, *byID["txt-nocover"].ThumbnailURL)
		}
		if byID["txt-cover"].ThumbnailURL == nil || *byID["txt-cover"].ThumbnailURL == "" {
			t.Errorf("%s: txt-cover ThumbnailURL = nil, want non-empty URL", label)
		}
		if byID["zip-nocover"].ThumbnailURL == nil || *byID["zip-nocover"].ThumbnailURL == "" {
			t.Errorf("%s: zip-nocover ThumbnailURL = nil, want non-empty URL", label)
		}
	}

	homeCards, err := seriesRepo.FindByIDs(nil, ids, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.EnrichHomeList(homeCards, ""); err != nil {
		t.Fatal(err)
	}
	assertByID(t, "EnrichHomeList", homeCards)

	listCards, err := seriesRepo.FindByIDs(nil, ids, "")
	if err != nil {
		t.Fatal(err)
	}
	svc.EnrichList(listCards, "")
	assertByID(t, "EnrichList", listCards)

	single, err := seriesRepo.FindByID(nil, "txt-nocover", "")
	if err != nil {
		t.Fatal(err)
	}
	svc.EnrichSingle(single, "")
	if single.ThumbnailURL != nil {
		t.Errorf("EnrichSingle: txt-nocover ThumbnailURL = %q, want nil", *single.ThumbnailURL)
	}
}
