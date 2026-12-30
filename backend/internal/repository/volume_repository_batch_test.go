package repository

import (
	"path/filepath"
	"testing"

	"github.com/aha-hyeong/kumiho/backend/internal/database"
)

func TestVolumeRepositoryCountByParentIDBatch(t *testing.T) {
	if err := database.Connect(filepath.Join(t.TempDir(), "volumes.db")); err != nil {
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
	exec(`INSERT INTO libraries(id, name, type, library_type) VALUES ('lib1', 'Books', 'LOCAL', 'book')`)
	exec(`INSERT INTO series(id, library_id, title, path) VALUES ('s1', 'lib1', 'Series 1', '/s1')`)
	exec(`INSERT INTO volumes(id, series_id, title, volume_number, path, parent_id) VALUES ('v1', 's1', 'Vol 1', 1, '/s1/v1', NULL)`)
	exec(`INSERT INTO volumes(id, series_id, title, volume_number, path, parent_id) VALUES ('v2', 's1', 'Vol 2', 2, '/s1/v2', NULL)`)
	exec(`INSERT INTO volumes(id, series_id, title, volume_number, path, parent_id) VALUES ('v3', 's1', 'Vol 3', 3, '/s1/v3', NULL)`)
	exec(`INSERT INTO volumes(id, series_id, title, volume_number, path, parent_id) VALUES ('v1a', 's1', 'Vol 1a', 1, '/s1/v1/a', 'v1')`)
	exec(`INSERT INTO volumes(id, series_id, title, volume_number, path, parent_id) VALUES ('v1b', 's1', 'Vol 1b', 2, '/s1/v1/b', 'v1')`)
	exec(`INSERT INTO volumes(id, series_id, title, volume_number, path, parent_id) VALUES ('v2a', 's1', 'Vol 2a', 1, '/s1/v2/a', 'v2')`)

	repo := NewVolumeRepository()

	emptyCounts, err := repo.CountByParentIDBatch(nil, nil)
	if err != nil {
		t.Fatalf("CountByParentIDBatch(nil) error = %v", err)
	}
	if len(emptyCounts) != 0 {
		t.Fatalf("CountByParentIDBatch(nil) len = %d, want 0", len(emptyCounts))
	}

	counts, err := repo.CountByParentIDBatch(nil, []string{"v1", "v2", "v3", "missing"})
	if err != nil {
		t.Fatalf("CountByParentIDBatch() error = %v", err)
	}
	if counts["v1"] != 2 {
		t.Errorf("counts[v1] = %d, want 2", counts["v1"])
	}
	if counts["v2"] != 1 {
		t.Errorf("counts[v2] = %d, want 1", counts["v2"])
	}
	if counts["v3"] != 0 {
		t.Errorf("counts[v3] = %d, want 0", counts["v3"])
	}
	if counts["missing"] != 0 {
		t.Errorf("counts[missing] = %d, want 0", counts["missing"])
	}
}
