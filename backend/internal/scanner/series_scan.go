package scanner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/aha-hyeong/kumiho/backend/internal/database"
	"github.com/aha-hyeong/kumiho/backend/internal/model"
)

var (
	ErrSeriesNotFound       = errors.New("series not found")
	ErrSeriesPathNotFound   = errors.New("series path not found on disk")
	ErrLibraryScanInProcess = errors.New("library scan already in progress")
)

// ScanSeriesByID re-synchronizes only a single series folder/archive on disk
// without scanning the rest of the library.
func (s *Scanner) ScanSeriesByID(ctx context.Context, seriesID string) (*ScanResult, error) {
	series, err := s.seriesRepo.FindByID(nil, seriesID, "")
	if err != nil {
		return nil, fmt.Errorf("failed to find series: %w", err)
	}
	if series == nil {
		return nil, ErrSeriesNotFound
	}

	library, err := s.libraryRepo.FindByID(nil, series.LibraryID)
	if err != nil {
		return nil, fmt.Errorf("failed to find library: %w", err)
	}
	if library == nil {
		return nil, fmt.Errorf("library not found for series %s", seriesID)
	}

	// Guard against overlapping with a full library scan of the same library.
	if _, running := s.scanningCurrent.Load(library.ID); running {
		return nil, ErrLibraryScanInProcess
	}

	info, statErr := os.Stat(series.Path)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return nil, ErrSeriesPathNotFound
		}
		return nil, statErr
	}

	var excludePatterns []string
	if library.ScanExcludes != "" {
		for _, p := range strings.Split(library.ScanExcludes, ",") {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				excludePatterns = append(excludePatterns, trimmed)
			}
		}
	}

	existingMap := map[string]*model.Series{
		series.Path: series,
	}
	perf := s.getPerfConfig()

	var scanRes *ScanResult
	if info.IsDir() {
		scanRes, err = s.processSeries(
			ctx,
			library.ID,
			series.Path,
			series.Title,
			existingMap,
			excludePatterns,
			nil,
			perf,
			library.LibraryType,
		)
	} else {
		scanRes, err = s.processArchiveAsSeries(
			ctx,
			library.ID,
			series.Path,
			series.Title,
			existingMap,
			library.LibraryType,
		)
	}
	if err != nil {
		return nil, err
	}

	// Best-effort non-blocking WAL checkpoint after series resync.
	if database.DB != nil {
		if conn, connErr := database.DB.Conn(context.Background()); connErr == nil {
			_, _ = conn.ExecContext(context.Background(), "PRAGMA busy_timeout = 0")
			_, _ = conn.ExecContext(context.Background(), "PRAGMA wal_checkpoint(TRUNCATE)")
			_, _ = conn.ExecContext(context.Background(), "PRAGMA busy_timeout = 30000")
			_ = conn.Close()
		}
	}

	return scanRes, nil
}
