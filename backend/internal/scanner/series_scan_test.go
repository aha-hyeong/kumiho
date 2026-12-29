package scanner

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/aha-hyeong/kumiho/backend/internal/config"
	"github.com/aha-hyeong/kumiho/backend/internal/database"
	"github.com/aha-hyeong/kumiho/backend/internal/repository"
)

func writeZipFile(t *testing.T, zipPath string, entries map[string][]byte) {
	t.Helper()
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, data := range entries {
		w, createErr := zw.Create(name)
		if createErr != nil {
			t.Fatal(createErr)
		}
		if _, writeErr := w.Write(data); writeErr != nil {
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

func TestScanSeriesByIDUpdatesSingleSeriesAndZipTxtList(t *testing.T) {
	tmpDir := t.TempDir()
	if err := database.Connect(filepath.Join(tmpDir, "series-scan.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = database.Close()
		database.DB = nil
	})

	libDir := filepath.Join(tmpDir, "books")
	seriesDir := filepath.Join(libDir, "My Novel")
	if err := os.MkdirAll(seriesDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Create a ZIP containing multiple .txt files
	vol1Path := filepath.Join(seriesDir, "Vol 01.zip")
	writeZipFile(t, vol1Path, map[string][]byte{
		"01화.txt": []byte("첫 번째 화입니다."),
		"02화.txt": []byte("두 번째 화입니다."),
	})

	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.DB.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO libraries(id, name, type, library_type) VALUES ('lib1', 'Books', 'LOCAL', 'book')`)
	exec(`INSERT INTO library_paths(id, library_id, path, sort_order) VALUES ('lp1', 'lib1', ?, 0)`, libDir)
	exec(`INSERT INTO series(id, library_id, title, path) VALUES ('s1', 'lib1', 'My Novel', ?)`, seriesDir)

	sc := NewScanner(
		repository.NewLibraryRepository(),
		repository.NewSeriesRepository(),
		repository.NewVolumeRepository(),
		repository.NewChapterRepository(),
		repository.NewPageRepository(),
		repository.NewSettingRepository(),
		&config.Config{DataDir: tmpDir},
	)

	// 1. Scan only series s1 -> should pick up Vol 01.zip with 2 txt chapters
	res1, err := sc.ScanSeriesByID(context.Background(), "s1")
	if err != nil {
		t.Fatalf("ScanSeriesByID #1 error = %v", err)
	}
	if res1.VolumeCount != 1 || res1.ChapterCount != 2 {
		t.Fatalf("ScanSeriesByID #1 got volumes=%d chapters=%d, want 1 and 2", res1.VolumeCount, res1.ChapterCount)
	}

	// 2. Add Vol 02.zip containing 2 .epub files and resync only s1
	vol2Path := filepath.Join(seriesDir, "Vol 02.zip")
	epub1 := filepath.Join(tmpDir, "dummy1.epub")
	writeZipFile(t, epub1, map[string][]byte{"OEBPS/ch1.xhtml": []byte("<html><body>Hello EPUB 1</body></html>")})
	epubBytes, err := os.ReadFile(epub1)
	if err != nil {
		t.Fatal(err)
	}
	writeZipFile(t, vol2Path, map[string][]byte{
		"01권.epub": epubBytes,
		"02권.epub": epubBytes,
	})

	if _, err = sc.ScanSeriesByID(context.Background(), "s1"); err != nil {
		t.Fatalf("ScanSeriesByID #2 error = %v", err)
	}

	var volCount, chapCount int
	if err = database.DB.QueryRow(`SELECT COUNT(*) FROM volumes WHERE series_id = 's1'`).Scan(&volCount); err != nil {
		t.Fatal(err)
	}
	if err = database.DB.QueryRow(`SELECT COUNT(*) FROM chapters c JOIN volumes v ON v.id = c.volume_id WHERE v.series_id = 's1'`).Scan(&chapCount); err != nil {
		t.Fatal(err)
	}
	if volCount != 2 || chapCount != 4 {
		t.Fatalf("after resync: volumes=%d chapters=%d, want 2 and 4", volCount, chapCount)
	}
}
