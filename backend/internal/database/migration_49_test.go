package database

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestVolumesParentIndexMigration(t *testing.T) {
	openRawTestDB(t)
	_, err := DB.Exec(`
		CREATE TABLE server_settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
		CREATE TABLE series (id TEXT PRIMARY KEY, title TEXT);
		CREATE TABLE series_metadata (series_id TEXT PRIMARY KEY, authors TEXT);
		CREATE TABLE volumes (id TEXT PRIMARY KEY, series_id TEXT, parent_id TEXT, unit TEXT, thumbnail_path TEXT, thumbnail_version INTEGER DEFAULT 0);
		CREATE INDEX idx_volumes_parent ON volumes(parent_id);
		INSERT INTO volumes VALUES ('root', 's1', NULL, 'volume', NULL, 0);
		INSERT INTO volumes VALUES ('child1', 's1', 'root', 'volume', NULL, 0);
		INSERT INTO volumes VALUES ('child2', 's1', 'root', 'volume', NULL, 0);
	`)
	if err != nil {
		t.Fatal(err)
	}

	for run := 1; run <= 2; run++ {
		if err = migrateVolumesParentIndex(); err != nil {
			t.Fatalf("migration run %d: %v", run, err)
		}
		var indexSQL string
		if err = DB.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'idx_volumes_parent'`).Scan(&indexSQL); err != nil {
			t.Fatalf("idx_volumes_parent missing after run %d: %v", run, err)
		}
		if !strings.Contains(strings.ToUpper(indexSQL), "WHERE PARENT_ID IS NOT NULL") {
			t.Fatalf("idx_volumes_parent is not a partial index: %s", indexSQL)
		}
		var count int
		if err = DB.QueryRow(`SELECT COUNT(*) FROM volumes WHERE parent_id = 'root'`).Scan(&count); err != nil || count != 2 {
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

	var indexSQL string
	if err := DB.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'idx_volumes_parent'`).Scan(&indexSQL); err != nil {
		t.Fatalf("idx_volumes_parent missing on fresh database: %v", err)
	}
	if !strings.Contains(strings.ToUpper(indexSQL), "WHERE PARENT_ID IS NOT NULL") {
		t.Fatalf("idx_volumes_parent is not a partial index: %s", indexSQL)
	}

	var syncMode int
	if err := DB.QueryRow(`PRAGMA synchronous`).Scan(&syncMode); err != nil {
		t.Fatalf("PRAGMA synchronous query error = %v", err)
	}
	if syncMode != 1 {
		t.Errorf("PRAGMA synchronous = %d, want 1 (NORMAL)", syncMode)
	}
}

// journal_size_limit은 연결마다 따로 적용되므로, 동시에 열린 여러 연결을 모두 확인한다.
func TestConnectLimitsWALSizeOnEveryConnection(t *testing.T) {
	if err := Connect(filepath.Join(t.TempDir(), "kumiho.db")); err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	t.Cleanup(func() {
		if err := Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
		DB = nil
	})

	for i := 1; i <= 4; i++ {
		// 연결을 반납하지 않아 매번 새 연결이 열리게 한다.
		conn, err := DB.Conn(t.Context())
		if err != nil {
			t.Fatalf("connection %d: %v", i, err)
		}
		defer func() { _ = conn.Close() }()

		var limit int
		if err = conn.QueryRowContext(t.Context(), `PRAGMA journal_size_limit`).Scan(&limit); err != nil {
			t.Fatalf("connection %d: PRAGMA journal_size_limit query error = %v", i, err)
		}
		if limit != walSizeLimitBytes {
			t.Errorf("connection %d: journal_size_limit = %d, want %d", i, limit, walSizeLimitBytes)
		}
	}
}

func TestVolumesParentPartialIndexQueryPlans(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "plan.db")
	if err := Connect(dbPath); err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	t.Cleanup(func() {
		_ = Close()
		DB = nil
	})

	// Seed >= 12 series with root volumes so SQLite faces the IN (>=9) planner choice.
	if _, err := DB.Exec(`INSERT INTO libraries(id, name, type, library_type) VALUES ('lib1', 'Lib', 'LOCAL', 'book')`); err != nil {
		t.Fatal(err)
	}
	seriesIDs := make([]string, 0, 12)
	for i := 0; i < 12; i++ {
		sid := fmt.Sprintf("s%02d", i)
		vid := fmt.Sprintf("v%02d", i)
		seriesIDs = append(seriesIDs, fmt.Sprintf("'%s'", sid))
		if _, err := DB.Exec(`INSERT INTO series(id, library_id, title, path) VALUES (?, 'lib1', ?, ?)`, sid, sid, "/"+sid); err != nil {
			t.Fatal(err)
		}
		if _, err := DB.Exec(`INSERT INTO volumes(id, series_id, title, volume_number, path, parent_id, unit) VALUES (?, ?, 'v', 1, ?, NULL, 'volume')`, vid, sid, "/"+sid+"/1"); err != nil {
			t.Fatal(err)
		}
	}

	// 1) FindRootDisplayUnitsBySeriesIDs must NOT choose idx_volumes_parent; it should use idx_volumes_series_metrics.
	rows, err := DB.Query(fmt.Sprintf(`
		EXPLAIN QUERY PLAN
		SELECT series_id, unit FROM volumes
		WHERE parent_id IS NULL AND series_id IN (%s)
		GROUP BY series_id
	`, strings.Join(seriesIDs, ",")))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var rootPlan strings.Builder
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if scanErr := rows.Scan(&id, &parent, &notused, &detail); scanErr != nil {
			t.Fatal(scanErr)
		}
		rootPlan.WriteString(detail)
		rootPlan.WriteByte('\n')
	}
	if strings.Contains(rootPlan.String(), "idx_volumes_parent") {
		t.Fatalf("root display units query unexpectedly used idx_volumes_parent:\n%s", rootPlan.String())
	}
	if !strings.Contains(rootPlan.String(), "idx_volumes_series_metrics") {
		t.Fatalf("root display units query did not use idx_volumes_series_metrics:\n%s", rootPlan.String())
	}

	// 2) Child volume lookup / recursive CTE must use idx_volumes_parent.
	rows2, err := DB.Query(`
		EXPLAIN QUERY PLAN
		WITH RECURSIVE descendant_volumes(root_id, id) AS (
			SELECT id, id FROM volumes WHERE id IN ('v00')
			UNION ALL
			SELECT dv.root_id, v.id FROM volumes v JOIN descendant_volumes dv ON v.parent_id = dv.id
		)
		SELECT root_id, id FROM descendant_volumes
	`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows2.Close() }()
	var ctePlan strings.Builder
	for rows2.Next() {
		var id, parent, notused int
		var detail string
		if scanErr := rows2.Scan(&id, &parent, &notused, &detail); scanErr != nil {
			t.Fatal(scanErr)
		}
		ctePlan.WriteString(detail)
		ctePlan.WriteByte('\n')
	}
	if !strings.Contains(ctePlan.String(), "idx_volumes_parent") {
		t.Fatalf("recursive CTE did not use idx_volumes_parent:\n%s", ctePlan.String())
	}
}
