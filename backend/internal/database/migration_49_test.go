package database

import (
	"path/filepath"
	"testing"
)

func TestVolumesParentIndexMigration(t *testing.T) {
	openRawTestDB(t)
	_, err := DB.Exec(`
		CREATE TABLE volumes (id TEXT PRIMARY KEY, series_id TEXT, parent_id TEXT);
		INSERT INTO volumes VALUES ('root', 's1', NULL);
		INSERT INTO volumes VALUES ('child1', 's1', 'root');
		INSERT INTO volumes VALUES ('child2', 's1', 'root');
	`)
	if err != nil {
		t.Fatal(err)
	}
	if objectExists(t, "index", "idx_volumes_parent") {
		t.Fatal("idx_volumes_parent already exists before migration")
	}

	for run := 1; run <= 2; run++ {
		if err := migrateVolumesParentIndex(); err != nil {
			t.Fatalf("migration run %d: %v", run, err)
		}
		if !objectExists(t, "index", "idx_volumes_parent") {
			t.Fatalf("idx_volumes_parent missing after run %d", run)
		}
		var count int
		if err := DB.QueryRow(`SELECT COUNT(*) FROM volumes WHERE parent_id = 'root'`).Scan(&count); err != nil || count != 2 {
			t.Fatalf("child count after run %d = %d, err = %v", run, count, err)
		}
	}
}

func TestConnectFreshDatabaseCreatesParentIndexAndPragmas(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "kumiho.db")
	if err := Connect(dbPath); err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	t.Cleanup(func() {
		if err := Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
		DB = nil
	})

	if !objectExists(t, "index", "idx_volumes_parent") {
		t.Fatal("idx_volumes_parent was not created on fresh database")
	}

	var syncMode int
	if err := DB.QueryRow(`PRAGMA synchronous`).Scan(&syncMode); err != nil {
		t.Fatalf("PRAGMA synchronous query error = %v", err)
	}
	if syncMode != 1 {
		t.Errorf("PRAGMA synchronous = %d, want 1 (NORMAL)", syncMode)
	}

	var cacheSize int
	if err := DB.QueryRow(`PRAGMA cache_size`).Scan(&cacheSize); err != nil {
		t.Fatalf("PRAGMA cache_size query error = %v", err)
	}
	if cacheSize != -64000 {
		t.Errorf("PRAGMA cache_size = %d, want -64000", cacheSize)
	}
}
