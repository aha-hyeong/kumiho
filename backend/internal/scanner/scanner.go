package scanner

import (
	"archive/zip"
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"io/fs"
	"log"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/facette/natsort"
	"github.com/fsnotify/fsnotify"
	"github.com/google/uuid"

	"github.com/aha-hyeong/kumiho/backend/internal/config"
	"github.com/aha-hyeong/kumiho/backend/internal/database"
	"github.com/aha-hyeong/kumiho/backend/internal/model"
	"github.com/aha-hyeong/kumiho/backend/internal/repository"
	"github.com/aha-hyeong/kumiho/backend/internal/util"
)

// 에러 정의
var (
	ErrAlreadyScanning = errors.New("already scanning")
	ErrLibraryDeleting = errors.New("library is being deleted")
)

// 지원하는 이미지 확장자
var imageExtensions = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".gif": true, ".bmp": true, ".tif": true, ".tiff": true,
}

// 지원하는 아카이브 확장자
var archiveExtensions = map[string]bool{
	".zip": true, ".cbz": true, ".pdf": true, ".epub": true, ".txt": true,
}

// 지원하는 오디오 확장자
var audioExtensions = map[string]bool{
	".mp3": true, ".wav": true, ".ogg": true, ".oga": true, ".flac": true,
	".m4a": true, ".m4b": true, ".aac": true, ".wma": true, ".opus": true, ".mp4": true,
}

// 완결 여부 확인을 위한 정규식
var (
	completedRegex = regexp.MustCompile(`(?i)(_완|\[완결\]|\(완결\)|\(완\)|완결)$`)
	reYear         = regexp.MustCompile(`\b(19|20)\d{2}\b`)

	// 볼륨 파싱 정규식 (Global Compile)
	reVolKorean  = regexp.MustCompile(`(\d+)\s*(권|회|화|부)`)
	reVolPrefix  = regexp.MustCompile(`(?i)(?:v|vol\.?|volume|part|season)\s*(\d+)`)
	reVolChapter = regexp.MustCompile(`(?i)(?:c|ch\.?|chapter)\s*(\d+)`)
	reVolSuffix  = regexp.MustCompile(`(?:^|[\s\-_\[\(])(\d+)(?:$|[\s\-_\]\)])`)
	rePrologue   = regexp.MustCompile(`(?i)(?:prologue|프롤로그)`)
)

const manualOriginalTitleKey = "_manual_title"

func isExcluded(name string, patterns []string) bool {
	// 기본 제외 대상 (NAS 시스템 폴더 등)
	defaultExcludes := []string{"@eaDir", "#recycle", ".DS_Store", "Thumbs.db", ".git", ".idea"}
	for _, de := range defaultExcludes {
		if name == de {
			return true
		}
	}

	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		// 대소문자 무시 매칭을 위해 소문자로 변환하여 비교 시도
		matched, _ := filepath.Match(strings.ToLower(pattern), strings.ToLower(name))
		if matched {
			return true
		}
	}
	return false
}

func scanProgressDetail(entryName, path string) string {
	rootName := filepath.Base(filepath.Dir(path))
	if rootName == "." || rootName == string(os.PathSeparator) || rootName == "" || rootName == entryName {
		return entryName
	}
	return fmt.Sprintf("%s (%s)", entryName, rootName)
}

type Scanner struct {
	libraryRepo *repository.LibraryRepository
	seriesRepo  *repository.SeriesRepository
	volumeRepo  *repository.VolumeRepository
	chapterRepo *repository.ChapterRepository
	pageRepo    *repository.PageRepository
	settingRepo repository.SettingRepository
	config      *config.Config // Config 의존성 추가

	// 동시성 제어
	semaphore         chan struct{}
	scanningCurrent   sync.Map // map[string]bool (libraryID)
	deletingLibraries sync.Map // map[string]bool (libraryID)
	mu                sync.Mutex

	// 스케줄러 및 감시자
	schedulerTicker *time.Ticker
	schedulerStop   chan struct{}
	watcher         *fsnotify.Watcher
	watcherStop     chan struct{}
	watchedLibs     sync.Map // map[string][]string (libraryID -> paths)
	watchRefMu      sync.Mutex
	watchRefs       map[string]int // map[watchedPath]refCount

	// 폴링 폴백 (WSL/네트워크 드라이브 대비)
	fallbackTicker *time.Ticker
	fallbackStop   chan struct{}

	// 스캔 취소 관리
	scanCancelFuncs sync.Map // map[string]context.CancelFunc (libraryID)
}

type scanPerfConfig struct {
	SeriesConcurrent int
	VolumeConcurrent int
}

func (s *Scanner) getPerfConfig() scanPerfConfig {
	level := 2 // Default
	if s.settingRepo != nil {
		if setting, err := s.settingRepo.GetByKey(nil, "scan_performance_level"); err == nil && setting != nil {
			_, _ = fmt.Sscanf(setting.Value, "%d", &level)
		}
	}

	switch level {
	case 1: // 저사양 (Low)
		return scanPerfConfig{SeriesConcurrent: 1, VolumeConcurrent: 2}
	case 4: // 고성능 (터보)
		// SSD 및 고성능 CPU 권장
		return scanPerfConfig{SeriesConcurrent: 3, VolumeConcurrent: 8}
	case 2: // 권장 (Default)
		fallthrough
	default:
		return scanPerfConfig{SeriesConcurrent: 2, VolumeConcurrent: 4}
	}
}

func (s *Scanner) NormalizeStoredSeriesTitles() error {
	tx, err := database.DB.BeginTx(context.Background(), nil)
	if err != nil {
		return fmt.Errorf("failed to start transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := s.normalizeStoredSeriesTitles(tx); err != nil {
		return err
	}

	return tx.Commit()
}

func (s *Scanner) NormalizeStoredSeriesTitlesWithTx(tx *sql.Tx) error {
	if tx == nil {
		return fmt.Errorf("transaction is required")
	}
	return s.normalizeStoredSeriesTitles(tx)
}

func (s *Scanner) normalizeStoredSeriesTitles(tx *sql.Tx) error {
	if s == nil || s.libraryRepo == nil || s.seriesRepo == nil {
		return nil
	}

	libraries, err := s.libraryRepo.FindAll(tx)
	if err != nil {
		return err
	}

	for _, library := range libraries {
		if err := s.normalizeStoredSeriesTitlesForLibraryTx(tx, library.ID); err != nil {
			return err
		}
	}

	return nil
}

// NormalizeStoredSeriesTitlesForLibrary 특정 라이브러리의 저장 title을 path 기반 제목으로 정규화한다.
func (s *Scanner) NormalizeStoredSeriesTitlesForLibrary(libraryID string) error {
	tx, err := database.DB.BeginTx(context.Background(), nil)
	if err != nil {
		return fmt.Errorf("failed to start transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := s.normalizeStoredSeriesTitlesForLibraryTx(tx, libraryID); err != nil {
		return err
	}

	return tx.Commit()
}

func (s *Scanner) NormalizeStoredSeriesTitlesForLibraryWithTx(tx *sql.Tx, libraryID string) error {
	if tx == nil {
		return errors.New("transaction is required")
	}
	return s.normalizeStoredSeriesTitlesForLibraryTx(tx, libraryID)
}

func (s *Scanner) normalizeStoredSeriesTitlesForLibraryTx(tx *sql.Tx, libraryID string) error {
	if s == nil || s.seriesRepo == nil {
		return nil
	}

	// Stored title now remains path-based; override settings only affect display title.
	// When this flow runs, normalize any legacy rows that still have an overridden title persisted.
	seriesList, err := s.seriesRepo.FindByLibraryID(tx, libraryID, "")
	if err != nil {
		return err
	}
	for i := range seriesList {
		series := &seriesList[i]
		baseTitle := resolveSeriesTitleFromPath(series.Path, "")
		if strings.TrimSpace(baseTitle) == "" || strings.TrimSpace(series.Title) == baseTitle {
			continue
		}
		series.Title = baseTitle
		if err := s.seriesRepo.UpdatePreservingUpdatedAt(tx, series); err != nil {
			return err
		}
	}
	return nil
}

func resolveSeriesTitleFromPath(path, fallback string) string {
	base := strings.TrimSpace(fallback)
	if base == "" {
		base = filepath.Base(path)
	}
	sourceExt := strings.ToLower(filepath.Ext(path))
	if !archiveExtensions[sourceExt] {
		return base
	}
	ext := filepath.Ext(base)
	if ext == "" {
		return base
	}
	return strings.TrimSuffix(base, ext)
}

// PreferredOriginalTitleOrder returns the language lookup priority for original titles.
func PreferredOriginalTitleOrder(locale string) []string {
	normalized := strings.ToLower(strings.TrimSpace(locale))
	switch {
	case strings.HasPrefix(normalized, "ko"):
		return []string{"ko", "en", "ja"}
	case strings.HasPrefix(normalized, "ja"):
		return []string{"ja", "en", "ko"}
	default:
		return []string{"en", "ja", "ko"}
	}
}

func parseOriginalTitlesPayload(raw string) (map[string]string, string) {
	titles := make(map[string]string)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return titles, ""
	}

	var payload map[string]string
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return titles, ""
	}

	manualTitle := strings.TrimSpace(payload[manualOriginalTitleKey])
	for key, value := range payload {
		if key == manualOriginalTitleKey {
			continue
		}
		trimmedKey := strings.ToLower(strings.TrimSpace(key))
		trimmedValue := strings.TrimSpace(value)
		if trimmedKey == "" || trimmedValue == "" {
			continue
		}
		titles[trimmedKey] = trimmedValue
	}

	return titles, manualTitle
}

func EncodeOriginalTitlesPayload(titles map[string]string, manualTitle string) string {
	normalized := make(map[string]string, len(titles)+1)
	for key, value := range titles {
		trimmedKey := strings.ToLower(strings.TrimSpace(key))
		trimmedValue := strings.TrimSpace(value)
		if trimmedKey == "" || trimmedValue == "" {
			continue
		}
		normalized[trimmedKey] = trimmedValue
	}
	if manual := strings.TrimSpace(manualTitle); manual != "" {
		normalized[manualOriginalTitleKey] = manual
	}
	if len(normalized) == 0 {
		return ""
	}

	payload, err := json.Marshal(normalized)
	if err != nil {
		return ""
	}
	return string(payload)
}

func WithManualOriginalTitle(raw string, originalTitle string) string {
	titles, _ := parseOriginalTitlesPayload(raw)
	return EncodeOriginalTitlesPayload(titles, originalTitle)
}

func IsManualOriginalTitle(raw string, current string) bool {
	current = strings.TrimSpace(current)
	if current == "" {
		return false
	}

	titles, manualTitle := parseOriginalTitlesPayload(raw)
	if manualTitle != "" {
		return manualTitle == current
	}

	return !containsOriginalTitleValue(titles, current)
}

// LocalizedOriginalTitle original_titles JSON에서 locale 우선순위로 원제를 선택한다.
func LocalizedOriginalTitle(metadata *model.SeriesMetadata, locale string) string {
	if metadata == nil {
		return ""
	}

	if strings.TrimSpace(metadata.OriginalTitles) != "" {
		titles, manualTitle := parseOriginalTitlesPayload(metadata.OriginalTitles)
		if title := strings.TrimSpace(metadata.OriginalTitle); title != "" {
			if manualTitle != "" && manualTitle == title {
				return title
			}
			if !containsOriginalTitleValue(titles, title) {
				return title
			}
		}
		if len(titles) > 0 {
			for _, key := range PreferredOriginalTitleOrder(locale) {
				if title := strings.TrimSpace(titles[key]); title != "" {
					return title
				}
			}
		}
	}

	return strings.TrimSpace(metadata.OriginalTitle)
}

func containsOriginalTitleValue(titles map[string]string, target string) bool {
	target = strings.TrimSpace(target)
	if target == "" {
		return false
	}
	for _, value := range titles {
		if strings.TrimSpace(value) == target {
			return true
		}
	}
	return false
}

func ResolveSeriesTitleFromOriginalTitle(
	path, fallback string,
	metadata *model.SeriesMetadata,
	enableOriginalTitle bool,
	locale string,
) string {
	pathTitle := resolveSeriesTitleFromPath(path, fallback)
	if !enableOriginalTitle || metadata == nil {
		return pathTitle
	}
	originalTitle := LocalizedOriginalTitle(metadata, locale)
	if originalTitle == "" {
		return pathTitle
	}
	return originalTitle
}

func NewScanner(
	libraryRepo *repository.LibraryRepository,
	seriesRepo *repository.SeriesRepository,
	volumeRepo *repository.VolumeRepository,
	chapterRepo *repository.ChapterRepository,
	pageRepo *repository.PageRepository,
	settingRepo repository.SettingRepository,
	cfg *config.Config, // Config 파라미터 추가
) *Scanner {
	maxConcurrent := 2 // 기본값 2
	return &Scanner{
		libraryRepo: libraryRepo,
		seriesRepo:  seriesRepo,
		volumeRepo:  volumeRepo,
		chapterRepo: chapterRepo,
		pageRepo:    pageRepo,
		settingRepo: settingRepo,
		config:      cfg, // Config 초기화
		semaphore:   make(chan struct{}, maxConcurrent),
		watchRefs:   make(map[string]int),
	}
}

// ScanResult 스캔 결과
type ScanResult struct {
	SeriesCount  int      `json:"series_count"`
	VolumeCount  int      `json:"volume_count"`
	ChapterCount int      `json:"chapter_count"`
	PageCount    int      `json:"page_count"`
	Warnings     []string `json:"warnings,omitempty"`
	Errors       []string `json:"errors,omitempty"`
}

// DTOs for Two-Phase Scanning (Analyze -> Save)
type scannedPage struct {
	PageNumber int
	Path       string
	Width      int
	Height     int
}

type scannedChapter struct {
	Title          string
	ChapterNumber  int
	Path           string
	Pages          []scannedPage
	PageCount      int   // Added for PDFs or single-file chapters
	TotalBytes     int64 // EPUB 가상 포지션용
	TotalPositions int   // EPUB 가상 포지션용
	HasAudio       bool
	Duration       *float64 // 오디오 재생 시간 (초)
}

type scannedVolume struct {
	Title           string
	VolumeNumber    int
	Path            string
	ModTime         time.Time
	HasAudio        bool
	Unit            string // "volume" or "chapter"
	ChapterCount    int
	Extension       string
	Description     string
	Authors         string
	PublicationYear string
	Chapters        []scannedChapter
	SubVolumes      []*scannedVolume // Added for recursion
	ThumbnailPath   *string          // Added for folder-based thumbnails (e.g., cover.jpg)
}

type seriesScanTarget struct {
	Path      string
	Title     string
	IsArchive bool
}

// ScanLibrary 라이브러리 스캔
func (s *Scanner) ScanLibrary(ctx context.Context, library *model.Library) (result *ScanResult, err error) {
	// 시스템 라이브러리는 스캔하지 않음
	if library.Type == "SYSTEM" {
		return &ScanResult{}, nil
	}

	result = &ScanResult{}
	// 0. 중복 스캔 및 세마포어 체크
	if _, deleting := s.deletingLibraries.Load(library.ID); deleting {
		return nil, ErrLibraryDeleting
	}
	if _, loaded := s.scanningCurrent.LoadOrStore(library.ID, true); loaded {
		return nil, ErrAlreadyScanning // 이미 스캔 중
	}
	if _, deleting := s.deletingLibraries.Load(library.ID); deleting {
		s.scanningCurrent.Delete(library.ID)
		return nil, ErrLibraryDeleting
	}
	defer s.scanningCurrent.Delete(library.ID)

	// 취소 가능한 컨텍스트 생성
	scanCtx, cancel := context.WithCancel(ctx)
	s.scanCancelFuncs.Store(library.ID, cancel)
	defer func() {
		cancel()
		s.scanCancelFuncs.Delete(library.ID)
	}()

	// 세마포어 획득 (대기)
	s.semaphore <- struct{}{}
	defer func() {
		<-s.semaphore
		// 스캔이 성공적으로 끝나지 않았을 경우 (IDLE로 업데이트되지 않았을 경우) 대비
		// named return err이 nil이 아니거나 패닉이 발생했을 때 등을 위해
		if err != nil && err != ErrAlreadyScanning {
			status := "ERROR"
			summary := "스캔 중 오류 발생: " + err.Error()

			// 사용자가 강제로 취소한 경우 정상 취소로 처리
			if err == context.Canceled {
				status = "IDLE"
				summary = "스캔 취소됨"
			}

			if updateErr := s.libraryRepo.UpdateScanStatus(nil, library.ID, status, summary); updateErr != nil {
				log.Printf("Failed to update status for library %s: %v", library.ID, updateErr)
			}
		}
	}()

	// 스캔 시작 상태 업데이트
	if updateErr := s.libraryRepo.UpdateScanStatus(nil, library.ID, "SCANNING", "스캔 준비 중..."); updateErr != nil {
		log.Printf("Failed to update scan status for library %s: %v", library.ID, updateErr)
		result.Errors = append(result.Errors, updateErr.Error())
	}

	// 1. 기존 DB 시리즈 가져오기 (Map 생성)
	existingList, err := s.seriesRepo.FindByLibraryID(nil, library.ID, "")
	if err != nil {
		return nil, err
	}
	existingMap := make(map[string]*model.Series)
	for i := range existingList {
		existingMap[existingList[i].Path] = &existingList[i]
	}

	// 제외 패턴 파싱 (쉼표로 구분)
	excludePatterns := strings.Split(library.ScanExcludes, ",")

	// 2. 디스크 탐색 (멀티 경로 재귀 수집)
	var allTargets []seriesScanTarget
	readFailed := false
	if len(library.Paths) == 0 {
		readFailed = true
		result.Errors = append(result.Errors, "library has no paths configured")
	} else {
		for _, rootPath := range library.Paths {
			targets, warnings, collectErr := s.collectSeriesScanTargets(scanCtx, rootPath, excludePatterns, library.LibraryType)
			if collectErr != nil {
				for _, warning := range warnings {
					result.Warnings = append(result.Warnings, warning)
				}
				if collectErr == context.Canceled || collectErr == context.DeadlineExceeded {
					return result, collectErr
				}
				readFailed = true
				result.Errors = append(result.Errors, fmt.Sprintf("failed to collect series targets from %s: %v", rootPath, collectErr))
				continue
			}
			allTargets = append(allTargets, targets...)
			for _, warning := range warnings {
				result.Warnings = append(result.Warnings, warning)
			}
		}
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	errChan := make(chan error, len(allTargets))

	// 처리된 시리즈 Path 추적 (나중에 삭제할 것 식별용)
	processedPaths := make(map[string]bool)

	// 처리할 항목 수 계산 (진행률 표시용)
	var totalItems int
	var processedItems int32 // atomic 연산용
	totalItems = len(allTargets)

	// 3. 성능 설정 로드
	perf := s.getPerfConfig()
	// 시리즈 레벨 동시성 제어
	seriesSemaphore := make(chan struct{}, perf.SeriesConcurrent)

	for _, target := range allTargets {
		// 컨텍스트 취소 확인
		select {
		case <-scanCtx.Done():
			return result, scanCtx.Err()
		default:
		}
		mu.Lock()
		processedPaths[target.Path] = true
		mu.Unlock()

		wg.Add(1)
		go func(target seriesScanTarget) {
			defer wg.Done()

			select {
			case seriesSemaphore <- struct{}{}:
				defer func() { <-seriesSemaphore }()
			case <-scanCtx.Done():
				return
			}

			if scanCtx.Err() != nil {
				if scanCtx.Err() != context.Canceled && scanCtx.Err() != context.DeadlineExceeded {
					errChan <- scanCtx.Err()
				}
				return
			}

			updateProgress := func(detail string) {
				current := atomic.LoadInt32(&processedItems)
				percent := 0
				if totalItems > 0 {
					percent = int((float64(current) / float64(totalItems)) * 100)
				}
				if updateErr := s.libraryRepo.UpdateScanProgress(nil, library.ID, detail, percent); updateErr != nil {
					log.Printf("Failed to update progress for library %s: %v", library.ID, updateErr)
				}
			}

			updateProgress(scanProgressDetail(target.Title, target.Path))

			var (
				seriesResult *ScanResult
				processErr   error
			)
			if target.IsArchive {
				seriesResult, processErr = s.processArchiveAsSeries(
					scanCtx,
					library.ID,
					target.Path,
					target.Title,
					existingMap,
					library.LibraryType,
				)
			} else {
				seriesResult, processErr = s.processSeries(
					scanCtx,
					library.ID,
					target.Path,
					target.Title,
					existingMap,
					excludePatterns,
					updateProgress,
					perf,
					library.LibraryType,
				)
			}
			if processErr != nil {
				errChan <- processErr
				return
			}

			atomic.AddInt32(&processedItems, 1)

			mu.Lock()
			result.SeriesCount++
			result.VolumeCount += seriesResult.VolumeCount
			result.ChapterCount += seriesResult.ChapterCount
			result.PageCount += seriesResult.PageCount
			result.Errors = append(result.Errors, seriesResult.Errors...)
			mu.Unlock()
		}(target)
	}

	wg.Wait()
	if scanErr := scanCtx.Err(); scanErr == context.Canceled || scanErr == context.DeadlineExceeded {
		return result, scanErr
	}
	close(errChan)

	for err := range errChan {
		if err == context.Canceled || err == context.DeadlineExceeded {
			return result, err
		}
		result.Errors = append(result.Errors, err.Error())
	}

	// 일부 루트 경로 읽기에 실패한 경우 삭제를 건너뛴다.
	if readFailed {
		result.Errors = append(result.Errors, "skipped deleted-series cleanup because one or more library roots could not be read")
	} else {
		// 3. 디스크에 없는 DB 시리즈 삭제
		for path, series := range existingMap {
			if !processedPaths[path] {
				if err := s.seriesRepo.Delete(nil, series.ID); err != nil {
					result.Errors = append(result.Errors, err.Error())
				}
			}
		}
	}

	// 완료 결과 요약 업데이트
	status := "IDLE"
	summary := "스캔 완료"
	hasWSLPath := false
	for _, p := range library.Paths {
		if strings.HasPrefix(p, "/mnt/") {
			hasWSLPath = true
			break
		}
	}
	if hasWSLPath {
		summary += " (WSL/NTFS: 실시간 감시 제한적)"
	}
	if len(result.Errors) > 0 {
		status = "ERROR"
		summary = "스캔 완료 (일부 오류 발생)"
	} else if len(result.Warnings) > 0 {
		summary = fmt.Sprintf("스캔 완료 (경고 %d건)", len(result.Warnings))
	}
	if updateErr := s.libraryRepo.UpdateScanStatus(nil, library.ID, status, summary); updateErr != nil {
		log.Printf("Failed to update final scan status for library %s: %v", library.ID, updateErr)
		result.Errors = append(result.Errors, updateErr.Error())
	}

	// 대규모 스캔 이후 WAL 파일 비대화 방지 (다른 요청을 블로킹하지 않도록 busy_timeout=0으로 TRUNCATE 시도)
	if database.DB != nil {
		if conn, connErr := database.DB.Conn(context.Background()); connErr == nil {
			_, _ = conn.ExecContext(context.Background(), "PRAGMA busy_timeout = 0")
			_, _ = conn.ExecContext(context.Background(), "PRAGMA wal_checkpoint(TRUNCATE)")
			_, _ = conn.ExecContext(context.Background(), "PRAGMA busy_timeout = 30000")
			_ = conn.Close()
		}
	}

	return result, nil
}

func (s *Scanner) collectSeriesScanTargets(
	ctx context.Context,
	rootPath string,
	excludePatterns []string,
	libraryType string,
) ([]seriesScanTarget, []string, error) {
	entries, err := os.ReadDir(rootPath)
	if err != nil {
		return nil, nil, err
	}

	var (
		targets  []seriesScanTarget
		warnings []string
		seen     = make(map[string]struct{})
	)

	var walk func(string, []fs.DirEntry) error
	walk = func(currentPath string, entries []fs.DirEntry) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		for _, entry := range entries {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if isExcluded(entry.Name(), excludePatterns) {
				continue
			}

			entryPath := filepath.Join(currentPath, entry.Name())
			if !entry.IsDir() {
				if isArchive(entry.Name()) {
					if _, ok := seen[entryPath]; !ok {
						targets = append(targets, seriesScanTarget{
							Path:      entryPath,
							Title:     entry.Name(),
							IsArchive: true,
						})
						seen[entryPath] = struct{}{}
					}
				}
				continue
			}

			if ctx.Err() != nil {
				return ctx.Err()
			}
			directContent, childEntries, err := s.inspectSeriesCandidateFolder(entryPath, excludePatterns, libraryType)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("failed to inspect %s: %v", entryPath, err))
				continue
			}

			hasChildDir := false
			hasDirectMedia := false
			isAudiobook := libraryType == "audiobook"
			for _, childEntry := range childEntries {
				if isExcluded(childEntry.Name(), excludePatterns) {
					continue
				}
				if childEntry.IsDir() {
					hasChildDir = true
					continue
				}
				if isImage(childEntry.Name()) || isArchive(childEntry.Name()) || (isAudiobook && isAudio(childEntry.Name())) {
					hasDirectMedia = true
				}
			}
			if hasDirectMedia && hasChildDir {
				warnings = append(warnings, fmt.Sprintf("mixed folder detected (has both media and subdirs): %s", entryPath))
			}

			if directContent {
				if _, ok := seen[entryPath]; !ok {
					targets = append(targets, seriesScanTarget{
						Path:  entryPath,
						Title: entry.Name(),
					})
					seen[entryPath] = struct{}{}
				}
				continue
			}

			if err := walk(entryPath, childEntries); err != nil {
				return err
			}
		}
		return nil
	}

	if err := walk(rootPath, entries); err != nil {
		return nil, warnings, err
	}
	return targets, warnings, nil
}

func (s *Scanner) inspectSeriesCandidateFolder(
	path string,
	excludePatterns []string,
	libraryType string,
) (bool, []fs.DirEntry, error) {
	// 재귀 수집 단계에서 "이 폴더 자체를 leaf series 후보로 볼지"를 판정한다.
	// child entries를 함께 반환해 mixed folder warning, 하위 재귀 여부 결정을 한 번의 ReadDir 결과로 처리한다.
	// direct media가 있더라도 하위 디렉터리가 남아 있으면 leaf 수집을 중단하지 않고 계속 하위 폴더를 탐색한다.
	entries, err := os.ReadDir(path)
	if err != nil {
		return false, nil, err
	}

	isAudiobook := libraryType == "audiobook"
	hasDirectMedia := false
	hasChildDir := false
	for _, entry := range entries {
		if isExcluded(entry.Name(), excludePatterns) {
			continue
		}
		if entry.IsDir() {
			hasChildDir = true
			continue
		}
		if isImage(entry.Name()) || isArchive(entry.Name()) || (isAudiobook && isAudio(entry.Name())) {
			hasDirectMedia = true
		}
	}

	return hasDirectMedia && !hasChildDir, entries, nil
}

func (s *Scanner) hasDirectPageLikeSeriesContent(entries []fs.DirEntry, excludePatterns []string, libraryType string) bool {
	// 시리즈가 이미 확정된 뒤, 시리즈 루트 자체가 direct image leaf인지 판단한다.
	// inspectSeriesCandidateFolder와 비슷해 보여도 "leaf series 후보 수집"이 아니라 "series content 저장 전략 분기"용이다.
	// direct image file이 있더라도 하위 볼륨 후보(디렉터리, 아카이브, 오디오 엔트리)가 함께 있으면 일반 series 레이아웃으로 본다.
	isAudiobook := libraryType == "audiobook"
	hasDirectMedia := false
	for _, entry := range entries {
		if isExcluded(entry.Name(), excludePatterns) {
			continue
		}
		if entry.IsDir() {
			return false
		}
		if isArchive(entry.Name()) || (isAudiobook && isAudio(entry.Name())) {
			return false
		}
		if isImage(entry.Name()) {
			hasDirectMedia = true
		}
	}
	return hasDirectMedia
}

// ResetStaleScanStates 서버 시작 시 이전 실행에서 잔류한 SCANNING 상태를 IDLE로 초기화
func (s *Scanner) ResetStaleScanStates() error {
	n, err := s.libraryRepo.ResetStaleScanStates(nil)
	if err != nil {
		return fmt.Errorf("failed to reset stale scan states: %w", err)
	}
	if n > 0 {
		log.Printf("[SCANNER] %d stale SCANNING state(s) have been reset to IDLE.", n)
	}
	return nil
}

// CancelScan 진행 중인 스캔 취소. 취소가 수행되었으면 true, 진행 중인 스캔이 없었으면 false 반환.
func (s *Scanner) CancelScan(libraryID string) bool {
	if cancel, ok := s.scanCancelFuncs.Load(libraryID); ok {
		if cancelFunc, ok := cancel.(context.CancelFunc); ok {
			cancelFunc()
			log.Printf("[SCANNER] Scan for library %s has been canceled.", libraryID)
			return true
		}
	}
	return false
}

// IsScanning 라이브러리 스캔이 현재 진행 중인지 확인한다.
func (s *Scanner) IsScanning(libraryID string) bool {
	_, ok := s.scanningCurrent.Load(libraryID)
	return ok
}

// BeginLibraryDelete 라이브러리 삭제 중에는 새 스캔이 시작되지 않도록 예약한다.
func (s *Scanner) BeginLibraryDelete(libraryID string) bool {
	if _, loaded := s.deletingLibraries.LoadOrStore(libraryID, true); loaded {
		return false
	}
	return true
}

// EndLibraryDelete 라이브러리 삭제 예약 상태를 해제한다.
func (s *Scanner) EndLibraryDelete(libraryID string) {
	s.deletingLibraries.Delete(libraryID)
}

// StartScheduler 스캔 스케줄러 시작
func (s *Scanner) StartScheduler(intervalMinutes int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.stopSchedulerLocked() // 기존 스케줄러 중지

	if intervalMinutes <= 0 {
		return
	}

	s.schedulerTicker = time.NewTicker(time.Duration(intervalMinutes) * time.Minute)
	s.schedulerStop = make(chan struct{})

	go func() {
		log.Printf("Scan scheduler started (interval: %d min)", intervalMinutes)
		for {
			s.mu.Lock()
			ticker := s.schedulerTicker
			stop := s.schedulerStop
			s.mu.Unlock()

			if ticker == nil || stop == nil {
				return
			}

			select {
			case <-ticker.C:
				log.Println("Scheduled scan started")
				// 모든 라이브러리 스캔
				libraries, err := s.libraryRepo.FindAll(nil)
				if err != nil {
					log.Printf("Scheduler failed to fetch libraries: %v", err)
					continue
				}
				for _, lib := range libraries {
					// 각 라이브러리 스캔은 별도 고루틴에서 비동기 실행 (세마포어로 제어됨)
					go func(l model.Library) {
						if _, err := s.ScanLibrary(context.Background(), &l); err != nil {
							// 에러 로그는 ScanLibrary 내부에서 처리됨 (상태 업데이트 등)
							if err != ErrAlreadyScanning {
								log.Printf("Scheduled scan error for %s: %v", l.Name, err)
							}
						}
					}(lib)
				}
			case <-stop:
				log.Println("Scan scheduler stopped")
				return
			}
		}
	}()
}

// StopScheduler 스캔 스케줄러 중지
func (s *Scanner) StopScheduler() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopSchedulerLocked()
}

func (s *Scanner) stopSchedulerLocked() {
	if s.schedulerTicker != nil {
		s.schedulerTicker.Stop()
		s.schedulerTicker = nil
	}
	if s.schedulerStop != nil {
		close(s.schedulerStop)
		s.schedulerStop = nil
	}
}

// StartWatcher 실시간 파일 감시 시작
func (s *Scanner) StartWatcher() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.stopWatcherLocked() // 기존 감시자 중지

	// 폴링 폴백 시작
	s.startFallbackPollingLocked()

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		s.stopFallbackPollingLocked()
		return err
	}
	s.watcher = watcher
	s.watcherStop = make(chan struct{})

	// 모든 로컬 라이브러리 경로 추가
	libraries, err := s.libraryRepo.FindAll(nil)
	if err != nil {
		_ = watcher.Close()
		s.stopFallbackPollingLocked()
		return err
	}

	for _, lib := range libraries {
		if lib.Type == "LOCAL" {
			for _, p := range lib.Paths {
				log.Printf("Starting watch for library %s: %s", lib.Name, p)
				if err := s.addWatchRecursive(watcher, p); err != nil {
					log.Printf("Failed to watch %s: %v", p, err)
					continue
				}
			}
			s.watchedLibs.Store(lib.ID, lib.Paths)
		}
	}

	go func() {
		log.Println("Real-time file watcher started")
		defer func() { _ = watcher.Close() }()

		// 변경 사항 디바운싱을 위한 타이머
		// 키: 라이브러리 ID, 값: 타이머
		debounceTimers := make(map[string]*time.Timer)
		var mu sync.Mutex

		triggerScan := func(libraryID string) {
			mu.Lock()
			if t, ok := debounceTimers[libraryID]; ok {
				t.Stop()
			}
			debounceTimers[libraryID] = time.AfterFunc(5*time.Second, func() {
				// 디바운스 후 스캔 실행
				mu.Lock()
				delete(debounceTimers, libraryID)
				mu.Unlock()

				lib, err := s.libraryRepo.FindByID(nil, libraryID)
				if err != nil {
					return
				}
				if lib == nil {
					return
				}
				log.Printf("[SCANNER] Detected changes in library '%s' (%s), starting scan...", lib.Name, lib.ID)
				if _, err := s.ScanLibrary(context.Background(), lib); err != nil {
					if err != ErrAlreadyScanning {
						log.Printf("[SCANNER] Work scan error for %s: %v", lib.Name, err)
					}
				}
			})
			mu.Unlock()
		}

		for {
			select {
			case event, ok := <-watcher.Events:
				if !ok {
					return
				}
				// 시스템 파일 무시
				if strings.HasPrefix(filepath.Base(event.Name), ".") {
					continue
				}

				// log.Printf("Watcher event: %v", event) // 디버그용 (필요시 활성화)

				// 관련 이벤트만 처리 (Create, Write, Remove, Rename, Chmod)
				if event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename|fsnotify.Chmod) != 0 {
					// 해당 파일이 속한 라이브러리 찾기
					s.watchedLibs.Range(func(key, value any) bool {
						libID, _ := key.(string)
						libPaths, _ := value.([]string)

						for _, libPath := range libPaths {
							if event.Name == libPath || strings.HasPrefix(event.Name, libPath+string(os.PathSeparator)) {
								log.Printf("[SCANNER] Event match for library (ID:%s, Path:%s): %s %s", libID, libPath, event.Name, event.Op)

								// 새 디렉토리가 생성되거나 이동되어 들어오면 감시 목록에 추가
								if event.Op&(fsnotify.Create|fsnotify.Rename) != 0 {
									info, err := os.Stat(event.Name)
									if err == nil && info.IsDir() {
										log.Printf("[SCANNER] New directory detected, adding recursively: %s", event.Name)
										if err := s.addWatchRecursive(watcher, event.Name); err != nil {
											log.Printf("Failed to add watch recursive for %s: %v", event.Name, err)
										}
									}
								}
								triggerScan(libID)
								break
							}
						}
						return true
					})
				}
			case err, ok := <-watcher.Errors:
				if !ok {
					return
				}
				log.Printf("Watcher error: %v", err)
			case <-s.watcherStop:
				log.Println("Real-time file watcher stopped")
				return
			}
		}
	}()

	return nil
}

// AddLibraryWatch 새 라이브러리 감시 추가
func (s *Scanner) AddLibraryWatch(libID, path string) error {
	// 기존 경로 목록을 복사한 뒤 중복 없이 새 경로를 추가한다.
	var paths []string
	seen := make(map[string]struct{})
	if existing, ok := s.watchedLibs.Load(libID); ok {
		if ep, ok := existing.([]string); ok {
			paths = make([]string, 0, len(ep)+1)
			for _, existingPath := range ep {
				if _, ok := seen[existingPath]; ok {
					continue
				}
				seen[existingPath] = struct{}{}
				paths = append(paths, existingPath)
			}
		}
	}
	if _, ok := seen[path]; !ok {
		paths = append(paths, path)
	}
	s.watchedLibs.Store(libID, paths)

	if s.watcher != nil {
		log.Printf("Dynamically adding watch for library %s: %s", libID, path)
		return s.addWatchRecursive(s.watcher, path)
	}
	return nil
}

// RemoveLibraryWatch 라이브러리 감시 제거
func (s *Scanner) RemoveLibraryWatch(libID string) {
	if paths, ok := s.watchedLibs.LoadAndDelete(libID); ok {
		if s.watcher != nil {
			if ps, ok := paths.([]string); ok {
				watchList := s.watcher.WatchList()
				for _, p := range ps {
					for _, watchedPath := range watchList {
						if pathMatchesRoot(watchedPath, p) {
							if err := s.releaseWatchedPath(s.watcher, watchedPath); err != nil {
								log.Printf("Failed to remove watch for library %s: %s (%v)", libID, watchedPath, err)
							}
						}
					}
				}
			}
		}
	}
}

// StopWatcher 실시간 파일 감시 중지
func (s *Scanner) StopWatcher() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopWatcherLocked()
}

func (s *Scanner) stopWatcherLocked() {
	if s.watcher != nil {
		if s.watcherStop != nil {
			close(s.watcherStop) // 고루틴 종료 신호
			s.watcherStop = nil
		}
		// watcher.Close()는 고루틴 내부에서 defer로 호출되거나 명시적으로 호출
		// 여기서 닫으면 Events 채널이 닫혀 고루틴 종료됨
		_ = s.watcher.Close()
		s.watcher = nil
	}
	s.watchRefMu.Lock()
	s.watchRefs = make(map[string]int)
	s.watchRefMu.Unlock()
	s.stopFallbackPollingLocked()
}

// startFallbackPollingLocked starts the fallback polling timer.
func (s *Scanner) startFallbackPollingLocked() {
	s.stopFallbackPollingLocked()

	// 10분마다 실행
	s.fallbackTicker = time.NewTicker(10 * time.Minute)
	s.fallbackStop = make(chan struct{})

	go func() {
		log.Println("[SCANNER] Fallback polling started (interval: 10m)")
		for {
			s.mu.Lock()
			ticker := s.fallbackTicker
			stop := s.fallbackStop
			s.mu.Unlock()

			if ticker == nil || stop == nil {
				return
			}

			select {
			case <-ticker.C:
				s.watchedLibs.Range(func(key, value any) bool {
					libID, _ := key.(string)
					libPaths, _ := value.([]string)

					// /mnt/ 로 시작하는 경로가 하나라도 있으면 WSL 환경 폴백 폴링
					hasWSL := false
					for _, p := range libPaths {
						if strings.HasPrefix(p, "/mnt/") {
							hasWSL = true
							break
						}
					}
					if hasWSL {
						log.Printf("[SCANNER] Fallback poll triggering for limited filesystem: library %s", libID)
						lib, err := s.libraryRepo.FindByID(nil, libID)
						if err == nil && lib != nil {
							go func(targetLib *model.Library) {
								_, _ = s.ScanLibrary(context.Background(), targetLib)
							}(lib)
						}
					}
					return true
				})
			case <-stop:
				log.Println("[SCANNER] Fallback polling stopped")
				return
			}
		}
	}()
}

// stopFallbackPollingLocked stops the fallback polling timer.
func (s *Scanner) stopFallbackPollingLocked() {
	if s.fallbackTicker != nil {
		s.fallbackTicker.Stop()
		s.fallbackTicker = nil
	}
	if s.fallbackStop != nil {
		close(s.fallbackStop)
		s.fallbackStop = nil
	}
}

// addWatchRecursive 재귀적으로 폴더 감시 추가
func (s *Scanner) addWatchRecursive(watcher *fsnotify.Watcher, path string) error {
	return filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // 권한 문제 등으로 접근 불가해도 계속 진행
		}
		if d.IsDir() {
			// 숨김 폴더 제외
			if strings.HasPrefix(d.Name(), ".") && p != path {
				return filepath.SkipDir
			}
			return s.retainWatchedPath(watcher, p)
		}
		return nil
	})
}

func pathMatchesRoot(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+string(os.PathSeparator))
}

func (s *Scanner) retainWatchedPath(watcher *fsnotify.Watcher, path string) error {
	s.watchRefMu.Lock()
	defer s.watchRefMu.Unlock()

	if s.watchRefs == nil {
		s.watchRefs = make(map[string]int)
	}

	if count := s.watchRefs[path]; count > 0 {
		s.watchRefs[path] = count + 1
		return nil
	}

	if err := watcher.Add(path); err != nil {
		return err
	}
	s.watchRefs[path] = 1
	return nil
}

func (s *Scanner) releaseWatchedPath(watcher *fsnotify.Watcher, path string) error {
	s.watchRefMu.Lock()
	defer s.watchRefMu.Unlock()

	if s.watchRefs == nil {
		return nil
	}

	count := s.watchRefs[path]
	if count <= 1 {
		delete(s.watchRefs, path)
		return watcher.Remove(path)
	}

	s.watchRefs[path] = count - 1
	return nil
}

// processArchiveAsSeries 루트 레벨의 아카이브 파일을 단일 볼륨 시리즈로 처리
func (s *Scanner) processArchiveAsSeries(
	ctx context.Context,
	libraryID string,
	archivePath string,
	archiveTitle string,
	existingSeriesMap map[string]*model.Series,
	libraryType string,
) (*ScanResult, error) {
	// 트랜잭션 시작
	tx, err := database.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to start transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var series *model.Series
	result := &ScanResult{}

	// 파일명에서 확장자 제거하여 시리즈 제목 생성
	title := strings.TrimSuffix(archiveTitle, filepath.Ext(archiveTitle))
	isEpubArchive := strings.EqualFold(filepath.Ext(archivePath), ".epub")
	var epubMeta *util.EpubMetadata
	if isEpubArchive {
		if m, mErr := util.ExtractEpubMetadata(archivePath); mErr == nil {
			epubMeta = m
		} else {
			log.Printf("[SCANNER] Failed to extract EPUB metadata for %s: %v", archivePath, mErr)
		}
	}
	// 파일 수정 시간 확인
	var lastModified time.Time
	info, iErr := os.Stat(archivePath)
	if iErr != nil {
		return nil, iErr
	}
	lastModified = info.ModTime()

	// 기존 시리즈 확인 (경로로 매칭)
	if existing, ok := existingSeriesMap[archivePath]; ok {
		series = existing
		seriesChanged := false
		if epubMeta != nil && s.applyEpubMetadataToSeries(series, epubMeta) {
			seriesChanged = true
		}
		baseTitle := resolveSeriesTitleFromPath(archivePath, title)
		if strings.TrimSpace(series.Title) != baseTitle {
			series.Title = baseTitle
			seriesChanged = true
		}
		if seriesChanged {
			if uErr := s.seriesRepo.UpdatePreservingUpdatedAt(tx, series); uErr != nil {
				return nil, uErr
			}
		}

		// 확장자 필드 보정 (기존 시리즈 중 extension이 비어있는 경우)
		if series.Extension == "" {
			series.Extension = strings.ToUpper(strings.TrimPrefix(filepath.Ext(archivePath), "."))
			if uErr := s.seriesRepo.UpdateExtension(tx, series.ID, series.Extension); uErr != nil {
				return nil, uErr
			}
		}

		// 업데이트가 필요한 경우
		if lastModified.After(series.UpdatedAt) {
			if sErr := s.seriesRepo.UpdateUpdatedAt(tx, series.ID, lastModified); sErr != nil {
				return nil, sErr
			}
			series.UpdatedAt = lastModified

			// 기존 볼륨 삭제 (재스캔)
			if vErr := s.volumeRepo.DeleteBySeriesID(tx, series.ID); vErr != nil {
				return nil, vErr
			}
		} else {
			// 변경 없음이어도 썸네일이 없으면 추출 시도
			isPdf := strings.ToLower(filepath.Ext(archivePath)) == ".pdf"
			if isPdf {
				// Root archives skip unchanged files; repair legacy zero-count PDFs here,
				// never in a GET/list request.
				chapters, cErr := s.chapterRepo.FindBySeriesID(tx, series.ID)
				if cErr != nil {
					return nil, cErr
				}
				for _, chapter := range chapters {
					if chapter.PageCount <= 0 && strings.EqualFold(filepath.Ext(chapter.Path), ".pdf") {
						count, countErr := util.GetPdfPageCount(chapter.Path)
						if countErr != nil || count <= 0 {
							count = -1
						}
						if count != chapter.PageCount {
							if updateErr := s.chapterRepo.UpdatePageCount(tx, chapter.ID, count); updateErr != nil {
								return nil, updateErr
							}
						}
					}
				}
				// 1. 시리즈 썸네일 확인
				s.ensureSeriesPdfThumbnailIfMissing(tx, series, archivePath, title, true)

				// 2. 볼륨 썸네일 확인 (루트 레벨 아카이브는 보통 1개의 볼륨만 가짐)
				vols, vErr := s.volumeRepo.FindBySeriesID(tx, series.ID)
				if vErr == nil && len(vols) > 0 {
					for i := range vols {
						s.ensureVolumePdfThumbnailIfMissing(tx, &vols[i], vols[i].Title, true)
					}
				}
			} else if isEpubArchive {
				s.ensureSeriesEpubThumbnailIfMissing(tx, series, archivePath, title, true)
			}

			if cErr := tx.Commit(); cErr != nil {
				return nil, fmt.Errorf("failed to commit transaction: %w", cErr)
			}
			return s.buildExistingSeriesScanResult(series.ID)
		}
	} else {
		// 새 시리즈 생성
		status := "ONGOING"
		if completedRegex.MatchString(title) {
			status = "COMPLETED"
		}

		series = &model.Series{
			LibraryID: libraryID,
			Title:     resolveSeriesTitleFromPath(archivePath, title),
			Path:      archivePath,
			Metadata: &model.SeriesMetadata{
				Status: status,
			},
			CreatedAt: time.Now(),
			UpdatedAt: time.Now(),
			Extension: strings.ToUpper(strings.TrimPrefix(filepath.Ext(archivePath), ".")),
		}
		if epubMeta != nil {
			s.applyEpubMetadataToSeries(series, epubMeta)
		}

		// 해시 기반 썸네일 확인 및 연결
		hash := md5.Sum([]byte(archivePath))
		hashString := hex.EncodeToString(hash[:])
		exts := []string{".jpg", ".png", ".webp", ".gif"}
		var foundThumbnailPath string

		thumbnailsDir := filepath.Join(s.config.DataDir, "thumbnails", "series")
		for _, ext := range exts {
			checkPath := filepath.Join(thumbnailsDir, hashString+ext)
			if _, statErr := os.Stat(checkPath); statErr == nil {
				foundThumbnailPath = checkPath
				break
			}
		}

		if foundThumbnailPath != "" {
			series.ThumbnailPath = &foundThumbnailPath
			log.Printf("[SCANNER] Linked existing thumbnail for root series %s: %s", title, foundThumbnailPath)
		} else if strings.ToLower(filepath.Ext(archivePath)) == ".pdf" {
			// PDF 썸네일 새로 추출
			if newThumbPath, thumbErr := s.ensurePdfThumbnail(archivePath, thumbnailsDir); thumbErr == nil {
				series.ThumbnailPath = &newThumbPath
				log.Printf("[SCANNER] Extracted PDF thumbnail for new root series %s: %s", title, newThumbPath)
			}
		} else if isEpubArchive {
			if newThumbPath, thumbErr := s.ensureEpubThumbnail(archivePath, thumbnailsDir); thumbErr == nil {
				series.ThumbnailPath = &newThumbPath
				log.Printf("[SCANNER] Extracted EPUB cover thumbnail for new root series %s: %s", title, newThumbPath)
			}
		}

		if cErr := s.seriesRepo.Create(tx, series); cErr != nil {
			return nil, cErr
		}

		// ThumbnailURL은 고유한 ID(Create 호출 시 생성됨)가 필요함
		if series.ThumbnailPath != nil && *series.ThumbnailPath != "" {
			url := util.BuildSeriesThumbnailURL(series.ID, series.ThumbnailPath, time.Now())
			series.ThumbnailURL = &url
		}
	}

	// 아카이브를 단일 볼륨으로 스캔 (분석)
	volData, err := s.analyzeArchiveAsVolume(archivePath, title, 1, "volume")
	if err != nil {
		return nil, err
	}

	// 저장
	saveRes, err := s.saveVolumeRecursive(tx, series.ID, nil, volData)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("failed to commit transaction: %w", err)
	}

	result.VolumeCount = saveRes.VolumeCount
	result.ChapterCount = saveRes.ChapterCount
	result.PageCount = saveRes.PageCount

	return result, nil
}

func (s *Scanner) buildExistingSeriesScanResult(seriesID string) (*ScanResult, error) {
	result := &ScanResult{}

	volumeCount, err := s.volumeRepo.CountBySeriesID(nil, seriesID)
	if err != nil {
		return nil, err
	}
	result.VolumeCount = volumeCount

	chapterCount, err := s.chapterRepo.CountBySeriesID(nil, seriesID)
	if err != nil {
		return nil, err
	}
	result.ChapterCount = chapterCount

	chapters, err := s.chapterRepo.FindBySeriesID(nil, seriesID)
	if err != nil {
		return nil, err
	}
	for _, chapter := range chapters {
		if chapter.PageCount > 0 {
			result.PageCount += chapter.PageCount
		}
	}

	return result, nil
}

// processSeries 시리즈 처리 (생성 또는 업데이트 후 스캔)
func (s *Scanner) processSeries(
	ctx context.Context,
	libraryID string,
	seriesPath string,
	seriesTitle string,
	existingSeriesMap map[string]*model.Series,
	excludePatterns []string,
	updateProgress func(string),
	perf scanPerfConfig,
	libraryType string,
) (*ScanResult, error) {
	var series *model.Series
	epubPath := s.findFirstEpubInSeries(seriesPath)
	var epubMeta *util.EpubMetadata
	if epubPath != "" {
		if m, mErr := util.ExtractEpubMetadata(epubPath); mErr == nil {
			epubMeta = m
		} else {
			log.Printf("[SCANNER] Failed to extract EPUB metadata for %s: %v", epubPath, mErr)
		}
	}
	// 기존 시리즈 확인
	if existing, ok := existingSeriesMap[seriesPath]; ok {
		series = existing
		seriesChanged := false

		// 기존 PDF 시리즈인데 썸네일이 없는 경우 추출 시도
		if strings.ToLower(filepath.Ext(seriesPath)) == ".pdf" && (series.ThumbnailPath == nil || *series.ThumbnailPath == "") {
			s.ensureSeriesPdfThumbnailIfMissing(nil, series, seriesPath, seriesTitle, false)
		}
		if epubMeta != nil && s.applyEpubMetadataToSeries(series, epubMeta) {
			seriesChanged = true
		}
		baseSeriesTitle := resolveSeriesTitleFromPath(seriesPath, seriesTitle)
		if strings.TrimSpace(series.Title) != baseSeriesTitle {
			series.Title = baseSeriesTitle
			seriesChanged = true
		}
		if seriesChanged {
			if uErr := s.seriesRepo.UpdatePreservingUpdatedAt(nil, series); uErr != nil {
				return nil, uErr
			}
		}
		if series.ThumbnailPath == nil || *series.ThumbnailPath == "" {
			if epubPath != "" {
				s.ensureSeriesEpubThumbnailIfMissing(nil, series, epubPath, seriesTitle, false)
			}
		}
	} else {
		// 새 시리즈 생성
		status := "ONGOING"
		if completedRegex.MatchString(seriesTitle) {
			status = "COMPLETED"
		}

		series = &model.Series{
			LibraryID: libraryID,
			Title:     resolveSeriesTitleFromPath(seriesPath, seriesTitle),
			Path:      seriesPath,
			Metadata: &model.SeriesMetadata{
				Status: status,
			},
			CreatedAt: time.Now(),
			UpdatedAt: time.Now(), // 새 시리즈는 현재 시간으로 설정 (최상단 노출)
		}
		if epubMeta != nil {
			s.applyEpubMetadataToSeries(series, epubMeta)
		}

		// 해시 기반 썸네일 확인 및 연결
		hash := md5.Sum([]byte(seriesPath))
		hashString := hex.EncodeToString(hash[:])
		exts := []string{".jpg", ".png", ".webp", ".gif"}
		var foundThumbnailPath string

		thumbnailsDir := filepath.Join(s.config.DataDir, "thumbnails", "series")
		for _, ext := range exts {
			checkPath := filepath.Join(thumbnailsDir, hashString+ext)
			if _, err := os.Stat(checkPath); err == nil {
				foundThumbnailPath = checkPath
				break
			}
		}

		if foundThumbnailPath != "" {
			series.ThumbnailPath = &foundThumbnailPath
			log.Printf("[SCANNER] Linked existing thumbnail for series %s: %s", seriesTitle, foundThumbnailPath)
		} else if strings.ToLower(filepath.Ext(seriesPath)) == ".pdf" {
			// PDF 썸네일 새로 추출
			if newThumbPath, err := s.ensurePdfThumbnail(seriesPath, thumbnailsDir); err == nil {
				series.ThumbnailPath = &newThumbPath
				log.Printf("[SCANNER] Extracted PDF thumbnail for series %s: %s", seriesTitle, newThumbPath)
			} else {
				log.Printf("[SCANNER] Failed to extract PDF thumbnail for series %s: %v", seriesTitle, err)
			}
		} else if epubPath != "" {
			if newThumbPath, err := s.ensureEpubThumbnail(epubPath, thumbnailsDir); err == nil {
				series.ThumbnailPath = &newThumbPath
				log.Printf("[SCANNER] Extracted EPUB cover thumbnail for series %s: %s", seriesTitle, newThumbPath)
			}
		}
		if err := s.seriesRepo.Create(nil, series); err != nil {
			return nil, err
		}

		// ThumbnailURL은 고유한 ID(Create 호출 시 생성됨)가 필요함
		if series.ThumbnailPath != nil && *series.ThumbnailPath != "" {
			url := util.BuildSeriesThumbnailURL(series.ID, series.ThumbnailPath, time.Now())
			series.ThumbnailURL = &url
		}
	}

	return s.scanSeriesContent(ctx, series, excludePatterns, updateProgress, perf, libraryType)
}

// sortScanEntries applies the same natural order to volumes and nested chapters.
func sortScanEntries(names []string, entries map[string]fs.DirEntry) {
	sortNames := make(map[string]string, len(names))
	for _, name := range names {
		sortNames[name] = name
		if !entries[name].IsDir() {
			sortNames[name] = strings.TrimSuffix(name, filepath.Ext(name))
		}
	}
	sort.SliceStable(names, func(i, j int) bool {
		a, b := sortNames[names[i]], sortNames[names[j]]
		less, reverse := natsort.Compare(a, b), natsort.Compare(b, a)
		if less == reverse {
			return names[i] < names[j]
		}
		return less
	})
}

// scanSeriesContent 시리즈 내용 스캔 (볼륨, 챕터) - Incremental Scan 적용
func (s *Scanner) scanSeriesContent(ctx context.Context, series *model.Series, excludePatterns []string, onProgress func(string), perf scanPerfConfig, libraryType string) (*ScanResult, error) {
	result := &ScanResult{}
	seriesPath := series.Path

	// 1. 기존 DB 볼륨 가져오기
	existingVolumes, err := s.volumeRepo.FindBySeriesID(nil, series.ID)
	if err != nil {
		return nil, err
	}
	existingVolMap := make(map[string]*model.Volume)
	for i := range existingVolumes {
		existingVolMap[existingVolumes[i].Path] = &existingVolumes[i]
	}
	existingSubVolMap := make(map[string][]*model.Volume)
	for i := range existingVolumes {
		parentKey := ""
		if existingVolumes[i].ParentID != nil {
			parentKey = *existingVolumes[i].ParentID
		}
		existingSubVolMap[parentKey] = append(existingSubVolMap[parentKey], &existingVolumes[i])
	}
	existingChapterMap := make(map[string][]model.Chapter, len(existingVolumes))
	loadedChapterVolumes := make(map[string]bool, len(existingVolumes))
	for i := range existingVolumes {
		loadedChapterVolumes[existingVolumes[i].ID] = false
	}

	// excludePatterns를 방어적으로 복사해서 scanner 전용으로 사용한다.
	excludePatterns = append([]string(nil), excludePatterns...)

	// 2. 디스크 탐색
	entries, err := os.ReadDir(seriesPath)
	if err != nil {
		return nil, err
	}

	if s.hasDirectPageLikeSeriesContent(entries, excludePatterns, libraryType) {
		volData, analyzeErr := s.analyzeVolumeRecursive(seriesPath, resolveSeriesTitleFromPath(seriesPath, series.Title), 1, "volume", excludePatterns, libraryType)
		if analyzeErr != nil {
			return nil, analyzeErr
		}

		contentChanged := len(existingVolumes) == 0
		if existingRootVol, ok := existingVolMap[seriesPath]; ok {
			changed, changeErr := s.hasScannedVolumeContentChange(
				volData,
				existingRootVol,
				existingSubVolMap,
				existingChapterMap,
				loadedChapterVolumes,
			)
			if changeErr != nil {
				return nil, changeErr
			}
			contentChanged = changed
		} else if len(existingVolumes) > 0 {
			// 기존 저장 구조는 있었지만 root synthetic volume이 없으면 direct leaf 레이아웃 전환으로 보고 재구성한다.
			contentChanged = true
		}

		if !contentChanged {
			representativeExt := resolveScannedSeriesExtension(volData)
			if series.Extension != representativeExt {
				if _, upErr := database.DB.Exec(`UPDATE series SET extension = ? WHERE id = ?`, representativeExt, series.ID); upErr != nil {
					log.Printf("failed to update extension for series %s: %v", series.ID, upErr)
				} else {
					series.Extension = representativeExt
				}
			}
			return summarizeScannedVolume(volData), nil
		}

		tx, txErr := database.DB.BeginTx(ctx, nil)
		if txErr != nil {
			return nil, txErr
		}
		defer func() { _ = tx.Rollback() }()

		if deleteErr := s.volumeRepo.DeleteBySeriesID(tx, series.ID); deleteErr != nil {
			return nil, deleteErr
		}

		saveRes, saveErr := s.saveVolumeRecursive(tx, series.ID, nil, volData)
		if saveErr != nil {
			return nil, saveErr
		}

		if contentChanged {
			now := time.Now()
			if upErr := s.seriesRepo.UpdateUpdatedAt(tx, series.ID, now); upErr != nil {
				return nil, upErr
			}
			series.UpdatedAt = now
		}

		if commitErr := tx.Commit(); commitErr != nil {
			return nil, fmt.Errorf("failed to commit transaction: %w", commitErr)
		}

		if representativeExt := resolveScannedSeriesExtension(volData); series.Extension != representativeExt {
			if _, upErr := database.DB.Exec(`UPDATE series SET extension = ? WHERE id = ?`, representativeExt, series.ID); upErr != nil {
				log.Printf("failed to update extension for series %s: %v", series.ID, upErr)
			} else {
				series.Extension = representativeExt
			}
		}

		return saveRes, nil
	}

	// 자연 정렬 및 전처리 (제외 대상 미리 제거)
	names := make([]string, 0, len(entries))
	entryMap := make(map[string]fs.DirEntry)
	for _, entry := range entries {
		if isExcluded(entry.Name(), excludePatterns) {
			continue
		}
		// 디렉토리 또는 아카이브 파일 처리
		// 오디오북 라이브러리인 경우 오디오 파일도 독립적인 엔트리로 처리
		isAudiobook := libraryType == "audiobook"
		if !entry.IsDir() && !isArchive(entry.Name()) && !(isAudiobook && isAudio(entry.Name())) {
			continue
		}
		names = append(names, entry.Name())
		entryMap[entry.Name()] = entry
	}
	sortScanEntries(names, entryMap)

	// 처리된 Path 추적 (삭제 대상 식별용)
	processedPaths := make(map[string]bool)

	// 2.1. 볼륨 번호 사전 계산 (Monotonic Assignment Strategy)
	// 파일명 자연 정렬 순서(natsort)를 최우선으로 하여, 볼륨 번호가 역전되거나 중복되지 않도록 강제 할당합니다.
	volNumMap := make(map[string]int)
	volUnitMap := make(map[string]string) // Store unit type
	lastVolNum := -1                      // 0번 볼륨(Prologue) 허용을 위해 -1부터 시작
	parseRules := CompileVolumeParseRules(repository.GetVolumeParseRulesJSON(s.settingRepo))

	for _, name := range names {
		displayName := strings.TrimSuffix(name, filepath.Ext(name))

		parsedNum := 0
		parsedUnit := "volume"
		entry := entryMap[name]

		// 폴더인 경우에도 번호 및 단위 파싱 시도 (1부, 2부 등 대응)
		// 제목 자체가 숫자인 경우(예: "1984.epub", "86.zip", "2312.epub") 제목 속 숫자가 권 번호로 오인되지 않도록
		// 시리즈명/폴더명 접두사를 제거한 문자열에서 권/화 번호를 파싱한다.
		parseTarget := stripSeriesTitleForParsing(series.Title, filepath.Base(seriesPath), displayName)
		var num int
		var unit string
		var sequential bool
		var ok bool
		if parseTarget != "" {
			num, unit, sequential, ok = parseVolumeNumberWithRules(parseTarget, entry != nil && entry.IsDir(), parseRules)
		}
		if ok {
			parsedNum = num
			parsedUnit = unit
		} else {
			// 파싱 실패 시 기본값 설정
			if entry != nil && entry.IsDir() {
				parsedUnit = "volume" // 폴더는 기본적으로 볼륨(권)으로 취급
			}
		}

		// 할당할 번호 결정 (Strategy: Monotonic)
		assignNum := 0
		if ok && sequential {
			// 연속 회차 묶음(예: 001-025.zip, 026-050.zip)은 직전 권수에서 +1 순차 할당
			if lastVolNum < 0 {
				assignNum = 1
			} else {
				assignNum = lastVolNum + 1
			}
			lastVolNum = assignNum
		} else if ok && parsedNum == 0 {
			// 0번(Prologue)인 경우 강제로 0 할당, 메인 번호 흐름(lastVolNum)에 영향 주지 않음
			assignNum = 0
		} else if ok {
			if parsedNum > lastVolNum {
				assignNum = parsedNum
			} else {
				assignNum = lastVolNum + 1
			}
			lastVolNum = assignNum
		} else {
			// 번호가 없는 경우 1부터 시작하도록 유도 (단권 대응 #218)
			if lastVolNum < 0 {
				assignNum = 1
			} else {
				assignNum = lastVolNum + 1
			}
			lastVolNum = assignNum
		}

		volNumMap[name] = assignNum
		volUnitMap[name] = parsedUnit
	}

	// 2.2. 볼륨 처리 (Producer-Consumer Pipeline)
	type job struct {
		name string
	}

	jobChan := make(chan job, len(names))
	resultChan := make(chan *scannedVolume, len(names))
	// errLogChan 제거: 직접 result.Errors에 append

	// 2.3. 오디오 파일 스캔 (Pre-scan for Audio Indicator)
	// 동일 디렉토리 내에 볼륨과 같은 이름의 오디오 파일이 있는지 확인
	audioFiles := make(map[string]bool)
	for _, entry := range entries {
		if !entry.IsDir() && isAudio(entry.Name()) {
			nameWithoutExt := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
			audioFiles[nameWithoutExt] = true
		}
	}

	var wg sync.WaitGroup
	var mu sync.Mutex

	// 작업 큐 채우기 (이미 필터링됨)
	for _, name := range names {
		jobChan <- job{name: name}
	}
	close(jobChan)

	// Producer: Worker Pool (Analyze)
	wg.Add(perf.VolumeConcurrent)
	for w := 0; w < perf.VolumeConcurrent; w++ {
		go func() {
			defer wg.Done()
			for j := range jobChan {
				if ctx.Err() != nil {
					return
				}

				entryPath := filepath.Join(seriesPath, j.name)

				mu.Lock()
				processedPaths[entryPath] = true
				mu.Unlock()

				var volResult *scannedVolume
				var loopErr error // Renamed from 'err'

				entry := entryMap[j.name]

				// 볼륨 번호 및 제목 결정
				displayName := strings.TrimSuffix(j.name, filepath.Ext(j.name))

				// 사전 계산된 볼륨 번호 및 단위 사용
				volNum := volNumMap[j.name]
				volUnit := volUnitMap[j.name]
				if volNum == 0 && !entry.IsDir() && !(volUnit == "chapter" && rePrologue.MatchString(displayName)) {
					displayName = "프롤로그"
				}

				// 1. 증분 스캔 체크 (Producer 단계에서 1차 필터링)
				// 파일 시스템 메타데이터를 조회하여 변경 여부를 판단
				info, statErr := os.Stat(entryPath)
				if statErr != nil {
					// 파일 정보를 못 얻으면 최신으로 간주하고 진행
					mu.Lock()
					result.Errors = append(result.Errors, fmt.Sprintf("failed to stat %s: %v", entryPath, statErr))
					mu.Unlock()
				} else {
					modTime := info.ModTime()
					// 기존 볼륨 정보 확인 (기존 맵은 메인 스레드에서 생성되었으므로 읽기 안전)
					if existingVol, ok := existingVolMap[entryPath]; ok {
						// DB의 UpdatedAt이 파일의 ModTime보다 이후거나 같으면 변경 없음으로 간주
						// (OS ModTime 정밀도 고려하여 After로 체크, 같으면 스킵)
						// 번호/단위/제목만 달라지면 아래 무변경 경로에서 UPDATE한다.
						if !modTime.After(existingVol.UpdatedAt) {
							// 챕터 개수 확인 (0개면 내용물 인식 실패 후 수정되었을 수 있으므로 재스캔)
							var chapCount int
							chapCount, chapErr := s.volumeRepo.GetChapterCount(nil, existingVol.ID)
							if chapErr != nil {
								log.Printf("[SCANNER] Error getting chapter count for %s: %v. Continuing with forced scan.", j.name, chapErr)
								// 에러 발생 시 안전을 위해 continue하지 않고 분석 진행
							} else if chapCount > 0 || s.hasChildVolumes(existingVol.ID) {
								// page_count가 0인 비-오디오 챕터가 있으면 강제 재스캔
								hasZeroPages, zeroErr := s.volumeRepo.HasZeroPageChapters(nil, existingVol.ID)
								if zeroErr != nil {
									log.Printf("[SCANNER] Error checking zero-page chapters for %s: %v", j.name, zeroErr)
								}
								if hasZeroPages {
									log.Printf("[SCANNER] Volume %s has chapters with page_count=0, forcing rescan", j.name)
								}

								// PDF인 경우 썸네일이 있는지 추가로 확인 (디렉터리는 PDF가 아님)
								isPdf := !entry.IsDir() && strings.ToLower(filepath.Ext(entryPath)) == ".pdf"
								hasThumbnail := existingVol.ThumbnailPath != nil && *existingVol.ThumbnailPath != ""

								if !hasZeroPages && (!isPdf || hasThumbnail) {
									s.markExistingVolumeTreeProcessed(existingVol, existingSubVolMap, processedPaths, &mu)
									if entry.IsDir() || existingVol.VolumeNumber != volNum || existingVol.Unit != volUnit {
										if metadataErr := s.updateUnchangedVolumeMetadata(ctx, existingVol, displayName, volNum, volUnit, existingSubVolMap, libraryType); metadataErr != nil {
											mu.Lock()
											result.Errors = append(result.Errors, fmt.Sprintf("failed to update volume metadata %s: %v", j.name, metadataErr))
											mu.Unlock()
											continue // Never fall back to deleting readable content on an UPDATE failure.
										}
									}

									// 변경되지 않음 & 챕터도 존재함 (& PDF면 썸네일도 있음)
									// Extension 필드가 비어있으면 in-place로 업데이트 (볼륨 삭제 없이)
									if existingVol.Extension == "" {
										var ext string
										if entry.IsDir() {
											// DB의 챕터/서브볼륨 정보 기반으로 extension 산출
											ext = s.resolveVolumeExtension(existingVol.ID)
										} else {
											ext = strings.ToUpper(strings.TrimPrefix(filepath.Ext(entryPath), "."))
										}
										if ext != "" {
											log.Printf("[SCANNER] Updating extension metadata for %s: %s", j.name, ext)
											if extErr := s.volumeRepo.UpdateExtension(nil, existingVol.ID, ext); extErr != nil {
												log.Printf("[SCANNER] Failed to update extension for %s: %v", j.name, extErr)
											}
										}
									}
									// 오디오 파일이 존재하면 볼륨 및 챕터의 has_audio 업데이트
									if s.quickCheckHasAudio(entryPath, entry.IsDir(), audioFiles, j.name) {
										if !existingVol.HasAudio {
											log.Printf("[SCANNER] Updating has_audio for skipped volume %s", j.name)
											_ = s.volumeRepo.UpdateHasAudio(nil, existingVol.ID, true)
										}
										// 챕터별 has_audio도 업데이트 (미설정된 챕터만)
										s.updateChaptersHasAudio(existingVol.ID, entryPath, entry.IsDir(), audioFiles, j.name)
									}
									continue
								} else {
									// PDF이며 썸네일이 없는 경우 강제 업데이트
									log.Printf("[SCANNER] Force update for %s: Missing PDF thumbnail", j.name)
								}
							}

							if chapErr == nil {
								if chapCount == 0 {
									log.Printf("[SCANNER] Force update for %s: Volume has 0 chapters", j.name)
								} else {
									log.Printf("[SCANNER] Force update for %s: Content repair required", j.name)
								}
							}
						}
					}
				}

				// 비동기 분석 (Analyze Volume Task)
				var aErr error
				if entry.IsDir() {
					volResult, aErr = s.analyzeVolumeRecursive(entryPath, displayName, volNum, volUnit, excludePatterns, libraryType)
				} else if isArchive(j.name) {
					volResult, aErr = s.analyzeArchiveAsVolume(entryPath, displayName, volNum, volUnit)
				} else if libraryType == "audiobook" && isAudio(j.name) {
					// 오디오 파일을 단일 챕터 볼륨으로 처리
					volResult, aErr = s.analyzeAudioAsVolume(entryPath, displayName, volNum, volUnit)
				} else {
					continue
				}

				if aErr != nil {
					mu.Lock()
					result.Errors = append(result.Errors, fmt.Sprintf("failed to analyze volume %s: %v", displayName, aErr))
					mu.Unlock()
					loopErr = aErr // Assign aErr to loopErr for later check
				}

				// 오디오 파일 존재 여부 확인
				if volResult != nil {
					// 볼륨 파일명(확장자 제외)과 동일한 오디오 파일이 있는지 확인
					volNameNoExt := strings.TrimSuffix(j.name, filepath.Ext(j.name))
					if audioFiles[volNameNoExt] {
						volResult.HasAudio = true
					}
					// Unit이 비어있으면 기본값 설정 (방어 코드)
					if volResult.Unit == "" {
						volResult.Unit = "volume"
					}
				}

				if loopErr != nil { // New check for loopErr
					// 이미 aErr 단계에서 result.Errors에 추가되었거나 statErr는 보수적으로 분석 진행됨
					// 추가적인 에러 중복 append 방지 로직 필요 시 적용
					continue
				}

				if volResult != nil {
					// 모든 하위 볼륨 경로를 processedPaths에 등록하여 삭제 루프에서 제외되도록 함
					var addPaths func(v *scannedVolume)
					addPaths = func(v *scannedVolume) {
						mu.Lock()
						processedPaths[v.Path] = true
						mu.Unlock()
						for _, sv := range v.SubVolumes {
							addPaths(sv)
						}
					}
					addPaths(volResult)
					resultChan <- volResult
				}
			}
		}()
	}

	// Workers 완료 대기 및 Result 채널 닫기 (별도 고루틴)
	go func() {
		wg.Wait()
		close(resultChan)
	}()

	// Consumer: Single Thread DB Save (Sequential)
	// seriesContentChanged는 consumer 고루틴과, <-consumerDone 이후 메인 흐름에서만 쓰이며,
	// 실제 동기화는 <-consumerDone 수신으로 보장된다.
	consumerDone := make(chan struct{})
	seriesContentChanged := false
	go func() {
		defer close(consumerDone)

		// 트랜잭션 최적화를 위해 배치 처리를 할 수도 있으나,
		// 여기서는 순차적 정합성을 위해, 그리고 Volume 단위로 커밋하여
		// "부모(Series) - 자식(Volume)" 관계는 이미 Series가 커밋된 상태이므로 FK 문제 없음.
		// Volume 저장 중 에러 발생 시 해당 Volume만 실패 처리.

		canceled := false
		for volData := range resultChan {
			// context 취소 이후에는 저장 로직은 건너뛰되,
			// 채널을 끝까지 비워서 Producer 고루틴이 블록되지 않도록 한다.
			if ctx.Err() != nil {
				canceled = true
			}
			if canceled {
				continue
			}

			if onProgress != nil {
				onProgress(fmt.Sprintf("%s > %s", series.Title, volData.Title))
			}

			// Producer 단계에서 증분 스캔을 통과한 볼륨만 이곳(Consumer)에 도달하므로,
			// 여기서는 해당 볼륨들을 실제 저장 대상으로 처리한다.
			var existingVol *model.Volume

			// existingVolMap은 메인 함수 로컬 변수이므로 접근 가능하지만 동시성 주의 필요?
			// Consumer는 단일 스레드이므로 existingVolMap 읽기는 안전 (변경 없음).
			// 다만, Map이 포인터를 담고 있고 다른 곳에서 수정하지 않음.
			if vol, ok := existingVolMap[volData.Path]; ok {
				existingVol = vol
			}

			// 트랜잭션 시작
			var txErr error
			tx, txErr := database.DB.BeginTx(ctx, nil)
			if txErr != nil {
				mu.Lock()
				result.Errors = append(result.Errors, fmt.Sprintf("failed to start transaction for %s: %v", volData.Title, txErr))
				mu.Unlock()
				continue
			}

			if existingVol != nil {
				contentChanged, changeErr := s.hasScannedVolumeContentChange(
					volData,
					existingVol,
					existingSubVolMap,
					existingChapterMap,
					loadedChapterVolumes,
				)
				if changeErr != nil {
					_ = tx.Rollback()
					mu.Lock()
					result.Errors = append(result.Errors, fmt.Sprintf("failed to compare scanned volume %s: %v", volData.Title, changeErr))
					mu.Unlock()
					continue
				}
				if contentChanged {
					seriesContentChanged = true
				}

				// 기존 볼륨이 있고, 업데이트가 필요한 경우 (예: 볼륨 번호 변경, 챕터 수 변경 등)
				// 기존 볼륨을 삭제하고 새로 생성하는 방식으로 처리 (챕터/페이지도 함께 삭제됨)
				if delErr := s.volumeRepo.Delete(tx, existingVol.ID); delErr != nil {
					_ = tx.Rollback()
					mu.Lock()
					result.Errors = append(result.Errors, fmt.Sprintf("failed to delete outdated volume %s: %v", volData.Title, delErr))
					mu.Unlock()
					continue
				}
			} else {
				seriesContentChanged = true
			}

			// 저장 (Consumer Helper)
			saveRes, sErr := s.saveVolumeRecursive(tx, series.ID, nil, volData)
			if sErr != nil {
				_ = tx.Rollback()
				mu.Lock()
				result.Errors = append(result.Errors, fmt.Sprintf("failed to save volume %s: %v", volData.Title, sErr))
				mu.Unlock()
				continue
			}

			// 트랜잭션 커밋
			if cErr := tx.Commit(); cErr != nil {
				mu.Lock()
				result.Errors = append(result.Errors, fmt.Sprintf("failed to commit transaction: %v", cErr))
				mu.Unlock()
				continue
			}

			// 결과 집계
			mu.Lock()
			result.VolumeCount += saveRes.VolumeCount
			result.ChapterCount += saveRes.ChapterCount
			result.PageCount += saveRes.PageCount
			mu.Unlock()
		}
	}()

	// Wait for Consumer
	<-consumerDone

	// 3. 디스크에 없는 DB 볼륨 삭제 (Deleted Items)
	for path, vol := range existingVolMap {
		if !processedPaths[path] {
			log.Printf("Removing deleted volume: %s", path)
			seriesContentChanged = true
			if dErr := s.volumeRepo.Delete(nil, vol.ID); dErr != nil {
				result.Errors = append(result.Errors, fmt.Sprintf("failed to delete volume %s: %v", vol.Title, dErr))
			}
		}
	}

	// 4. 시리즈 대표 확장자 업데이트
	exts, err := s.volumeRepo.GetDistinctExtensions(nil, series.ID)
	if err == nil {
		representativeExt := ""
		if len(exts) > 1 {
			representativeExt = "MIX"
		} else if len(exts) == 1 {
			representativeExt = exts[0]
		}

		if series.Extension != representativeExt {
			// 메타데이터를 건드리지 않도록 extension 전용 업데이트 로직 사용
			// 증분 스캔 무결성을 위해 updated_at은 갱신하지 않음
			if _, upErr := database.DB.Exec(`UPDATE series SET extension = ? WHERE id = ?`, representativeExt, series.ID); upErr != nil {
				result.Errors = append(result.Errors, fmt.Sprintf("failed to update series extension: %v", upErr))
			} else {
				// 메모리 상의 시리즈 객체도 함께 갱신
				series.Extension = representativeExt
			}
		}
	} else {
		result.Errors = append(result.Errors, fmt.Sprintf("failed to get distinct extensions for series %s: %v", series.Title, err))
	}

	if seriesContentChanged {
		now := time.Now()
		if upErr := s.seriesRepo.UpdateUpdatedAt(nil, series.ID, now); upErr != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("failed to update series timestamp: %v", upErr))
		} else {
			series.UpdatedAt = now
		}
	}

	return result, nil
}

// updateUnchangedVolumeMetadata keeps content IDs and timestamps on parser-only changes.
func (s *Scanner) updateUnchangedVolumeMetadata(ctx context.Context, existing *model.Volume, title string, number int, unit string, subVolumes map[string][]*model.Volume, libraryType string) error {
	volume := *existing
	volume.VolumeNumber, volume.Unit = number, unit
	legacyPrologue := existing.VolumeNumber == 0 && existing.Unit == "volume" && (number != existing.VolumeNumber || unit != existing.Unit)
	// Only correct the old generated title when its parsed number/unit needs repair.
	if legacyPrologue && existing.Title == "프롤로그" {
		volume.Title = title
	}
	volumeChanged := volume.Title != existing.Title || volume.VolumeNumber != existing.VolumeNumber || volume.Unit != existing.Unit
	var chapterUpdates []model.Chapter
	var collect func(*model.Volume) error
	collect = func(current *model.Volume) error {
		chapters, queryErr := s.chapterRepo.FindByVolumeID(nil, current.ID)
		if queryErr != nil {
			return queryErr
		}
		// A terminal file/image folder has one chapter inheriting its volume title.
		if len(chapters) == 1 && chapters[0].Path == current.Path && len(subVolumes[current.ID]) == 0 {
			if current.ID == existing.ID && legacyPrologue && chapters[0].Title == "프롤로그" && chapters[0].Title != title {
				chapters[0].Title = title
				chapterUpdates = append(chapterUpdates, chapters[0])
			}
			return nil
		}
		// Audio-folder expansion has its own numbering; leave that existing policy alone.
		if libraryType == "audiobook" {
			return nil
		}
		// Only plain N권/N회/N화/N부 names prove that parsed order is natural order.
		// Keep checking DB rows so legacy prologues/duplicates are still repaired.
		needsFolderScan := false
		lastNumber := -1
		for _, chapter := range chapters {
			name := filepath.Base(chapter.Path)
			parsed, _, ok := parseVolumeNumber(name)
			if !ok || reVolKorean.FindString(name) != name || chapter.Title != name || chapter.ChapterNumber != parsed || (parsed != 0 && parsed <= lastNumber) {
				needsFolderScan = true
				break
			}
			if parsed != 0 {
				lastNumber = parsed
			}
		}
		if needsFolderScan {
			entries, readErr := os.ReadDir(current.Path)
			if readErr != nil {
				return readErr
			}
			byPath := make(map[string]model.Chapter, len(chapters))
			for _, chapter := range chapters {
				byPath[chapter.Path] = chapter
			}
			entryMap := make(map[string]fs.DirEntry)
			var names []string
			for _, entry := range entries {
				if _, ok := byPath[filepath.Join(current.Path, entry.Name())]; ok {
					names = append(names, entry.Name())
					entryMap[entry.Name()] = entry
				}
			}
			sortScanEntries(names, entryMap)
			lastChapterNum := -1
			for i, name := range names {
				chapter := byPath[filepath.Join(current.Path, name)]
				chapterTitle := strings.TrimSuffix(name, filepath.Ext(name))
				chapterNumber := i + 1
				if entryMap[name].IsDir() {
					chapterTitle = name // analyzeChapter receives the original folder name.
					if parsed, _, ok := parseVolumeNumber(name); ok {
						chapterNumber = parsed
					}
				}
				// Preserve the natural order even when folders and archives mix numbering styles.
				// Zero prologues stay outside the normal monotonic sequence, as volumes do.
				if chapterNumber != 0 {
					chapterNumber = max(chapterNumber, lastChapterNum+1)
					lastChapterNum = chapterNumber
				}
				if chapter.Title != chapterTitle || chapter.ChapterNumber != chapterNumber {
					chapter.Title, chapter.ChapterNumber = chapterTitle, chapterNumber
					chapterUpdates = append(chapterUpdates, chapter)
				}
			}
		}
		for _, child := range subVolumes[current.ID] {
			if childErr := collect(child); childErr != nil {
				return childErr
			}
		}
		return nil
	}
	// Plan from names/DB rows only: do not reopen archives or acquire a SQLite
	// read snapshot that concurrent workers would later need to upgrade to a writer.
	if collectErr := collect(&volume); collectErr != nil {
		return collectErr
	}
	if !volumeChanged && len(chapterUpdates) == 0 {
		return nil
	}
	tx, err := database.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if volumeChanged {
		if updateErr := s.volumeRepo.UpdatePreservingContentUpdatedAt(tx, &volume); updateErr != nil {
			return updateErr
		}
	}
	for _, chapter := range chapterUpdates {
		if _, updateErr := tx.Exec(`UPDATE chapters SET title = ?, chapter_number = ? WHERE id = ?`, chapter.Title, chapter.ChapterNumber, chapter.ID); updateErr != nil {
			return updateErr
		}
	}
	return tx.Commit()
}

// hasScannedVolumeContentChange는 홈의 업데이트 목록에 반영해야 하는 실제 콘텐츠 변화만 판별합니다.
func (s *Scanner) hasScannedVolumeContentChange(
	volData *scannedVolume,
	existingVol *model.Volume,
	existingSubVolMap map[string][]*model.Volume,
	existingChapterMap map[string][]model.Chapter,
	loadedChapterVolumes map[string]bool,
) (bool, error) {
	if volData == nil || existingVol == nil {
		return true, nil
	}

	if existingVol.VolumeNumber != volData.VolumeNumber || existingVol.Unit != volData.Unit || existingVol.HasAudio != volData.HasAudio {
		return true, nil
	}

	existingChapters, err := s.getCachedChaptersForVolume(existingVol.ID, existingChapterMap, loadedChapterVolumes)
	if err != nil {
		return false, err
	}
	if len(existingChapters) != len(volData.Chapters) {
		return true, nil
	}

	existingChapterByPath := make(map[string]model.Chapter, len(existingChapters))
	for _, chapter := range existingChapters {
		existingChapterByPath[chapter.Path] = chapter
	}
	for _, scannedChapter := range volData.Chapters {
		existingChapter, ok := existingChapterByPath[scannedChapter.Path]
		if !ok {
			return true, nil
		}
		scannedPageCount := normalizeScannedChapterPageCount(scannedChapter)
		if existingChapter.ChapterNumber != scannedChapter.ChapterNumber ||
			existingChapter.Title != scannedChapter.Title ||
			existingChapter.PageCount != scannedPageCount ||
			existingChapter.HasAudio != scannedChapter.HasAudio ||
			existingChapter.TotalBytes != scannedChapter.TotalBytes ||
			existingChapter.TotalPositions != scannedChapter.TotalPositions {
			return true, nil
		}
	}

	existingSubVolumes := existingSubVolMap[existingVol.ID]
	if len(existingSubVolumes) != len(volData.SubVolumes) {
		return true, nil
	}

	existingSubVolByPath := make(map[string]*model.Volume, len(existingSubVolumes))
	for _, subVol := range existingSubVolumes {
		existingSubVolByPath[subVol.Path] = subVol
	}
	for _, scannedSubVol := range volData.SubVolumes {
		existingSubVol, ok := existingSubVolByPath[scannedSubVol.Path]
		if !ok {
			return true, nil
		}
		changed, err := s.hasScannedVolumeContentChange(
			scannedSubVol,
			existingSubVol,
			existingSubVolMap,
			existingChapterMap,
			loadedChapterVolumes,
		)
		if err != nil {
			return false, err
		}
		if changed {
			return true, nil
		}
	}

	return false, nil
}

func normalizeScannedChapterPageCount(chapter scannedChapter) int {
	pageCount := chapter.PageCount
	if pageCount == 0 && len(chapter.Pages) == 0 && !chapter.HasAudio {
		return -1
	}
	return pageCount
}

func summarizeScannedVolume(vol *scannedVolume) *ScanResult {
	result := &ScanResult{}
	if vol == nil {
		return result
	}

	var walk func(*scannedVolume)
	walk = func(current *scannedVolume) {
		if current == nil {
			return
		}
		result.VolumeCount++
		result.ChapterCount += len(current.Chapters)
		for _, chapter := range current.Chapters {
			result.PageCount += len(chapter.Pages)
		}
		for _, child := range current.SubVolumes {
			walk(child)
		}
	}

	walk(vol)
	return result
}

func resolveScannedSeriesExtension(vol *scannedVolume) string {
	if vol == nil {
		return ""
	}
	// 현재 helper는 leaf-first 경로의 root scannedVolume 확장자를 시리즈 대표 확장자로 사용한다.
	// direct image leaf도 analyzeVolumeRecursive에서 page 확장자까지 합산해 MIX를 계산하므로,
	// 여기서는 root.Extension을 그대로 반환한다.
	return vol.Extension
}

func (s *Scanner) getCachedChaptersForVolume(
	volumeID string,
	existingChapterMap map[string][]model.Chapter,
	loadedChapterVolumes map[string]bool,
) ([]model.Chapter, error) {
	if loadedChapterVolumes[volumeID] {
		return existingChapterMap[volumeID], nil
	}

	chapters, err := s.chapterRepo.FindByVolumeID(nil, volumeID)
	if err != nil {
		return nil, err
	}

	existingChapterMap[volumeID] = chapters
	loadedChapterVolumes[volumeID] = true
	return chapters, nil
}

func (s *Scanner) markExistingVolumeTreeProcessed(
	volume *model.Volume,
	existingSubVolMap map[string][]*model.Volume,
	processedPaths map[string]bool,
	mu *sync.Mutex,
) {
	if volume == nil {
		return
	}

	mu.Lock()
	processedPaths[volume.Path] = true
	mu.Unlock()

	for _, childVolume := range existingSubVolMap[volume.ID] {
		s.markExistingVolumeTreeProcessed(childVolume, existingSubVolMap, processedPaths, mu)
	}
}

// analyzeVolumeRecursive scans a folder based volume recursively
func (s *Scanner) analyzeVolumeRecursive(volumePath, title string, volumeNum int, unit string, excludePatterns []string, libraryType string) (*scannedVolume, error) {
	// 파일 수정 시간 확인
	info, err := os.Stat(volumePath)
	modTime := time.Now()
	if err == nil {
		modTime = info.ModTime()
	}

	result := &scannedVolume{
		Title:        title,
		VolumeNumber: volumeNum,
		Path:         volumePath,
		ModTime:      modTime,
		Unit:         unit,
		ChapterCount: 0,
		Extension:    "",
	}

	entries, err := os.ReadDir(volumePath)
	if err != nil {
		return nil, err
	}

	var imageFiles []string
	var audioFileNames []string // 오디오 파일명 리스트 (순서 유지)
	var subEntries []fs.DirEntry
	audioFiles := make(map[string]bool) // 확장자 제거된 이름 → BGM 매칭용

	for _, entry := range entries {
		if isExcluded(entry.Name(), excludePatterns) {
			continue
		}
		if entry.IsDir() || isArchive(entry.Name()) {
			subEntries = append(subEntries, entry)
		} else if isImage(entry.Name()) {
			imageFiles = append(imageFiles, entry.Name())
		} else if isAudio(entry.Name()) {
			audioFileNames = append(audioFileNames, entry.Name())
			nameWithoutExt := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
			audioFiles[nameWithoutExt] = true
		}
	}

	// 썸네일로 사용할 이미지 찾기 (cover, folder, albumart 등 우선순위)
	if len(imageFiles) > 0 {
		natsort.Sort(imageFiles)
		var bestThumb string
		for _, img := range imageFiles {
			lower := strings.ToLower(img)
			if strings.Contains(lower, "cover") || strings.Contains(lower, "folder") || strings.Contains(lower, "front") {
				bestThumb = filepath.Join(volumePath, img)
				break
			}
		}
		if bestThumb == "" {
			bestThumb = filepath.Join(volumePath, imageFiles[0])
		}
		result.ThumbnailPath = &bestThumb
	}

	// 1. 이미지 또는 오디오가 직접 포함된 경우 (Terminal folder) -> 챕터로 취급
	// 오디오북 타입인 경우 오디오 파일만 있어도 챕터로 인정
	isAudiobook := libraryType == "audiobook"
	hasValidContent := len(imageFiles) > 0 || (isAudiobook && len(audioFileNames) > 0)

	if hasValidContent && len(subEntries) == 0 {
		if isAudiobook && len(audioFileNames) > 0 {
			// 오디오북: 각 오디오 파일을 개별 챕터로 생성
			natsort.Sort(audioFileNames)
			for i, af := range audioFileNames {
				afTitle := strings.TrimSuffix(af, filepath.Ext(af))
				afPath := filepath.Join(volumePath, af)
				result.Chapters = append(result.Chapters, scannedChapter{
					Title:         afTitle,
					ChapterNumber: i + 1,
					Path:          afPath,
					Pages:         []scannedPage{},
					PageCount:     0,
					HasAudio:      true,
					Duration:      getAudioDuration(afPath),
				})
			}
			result.ChapterCount = len(audioFileNames)
			result.HasAudio = true
		} else {
			// 일반 도서: 폴더 전체를 하나의 챕터로 처리
			var pages []scannedPage
			if len(imageFiles) > 0 {
				pages, err = s.analyzeImages(volumePath, imageFiles)
				if err != nil {
					return nil, err
				}
			}
			result.Chapters = append(result.Chapters, scannedChapter{
				Title:         title,
				ChapterNumber: 1,
				Path:          volumePath,
				Pages:         pages,
				PageCount:     len(pages),
				HasAudio:      len(audioFiles) > 0,
			})
			result.ChapterCount = 1
		}
	}

	// 2. 하위 항목(폴더/아카이브) 처리
	if len(subEntries) > 0 {
		// 이름순 정렬
		entryMap := make(map[string]fs.DirEntry)
		var names []string
		for _, e := range subEntries {
			names = append(names, e.Name())
			entryMap[e.Name()] = e
		}
		sortScanEntries(names, entryMap)

		for _, name := range names {
			entry := entryMap[name]
			entryPath := filepath.Join(volumePath, name)
			entryTitle := strings.TrimSuffix(name, filepath.Ext(name))

			// 현재까지 누적된 챕터 수를 기준으로 다음 번호 부여 (중복 방지)
			nextChapterNum := result.ChapterCount + 1

			if entry.IsDir() {
				// 폴더가 챕터인지(이미지 포함) 아니면 하위 볼륨인지 확인
				if s.isTerminalFolder(entryPath, excludePatterns, libraryType) {
					if isAudiobook {
						// 오디오북: terminal folder 안의 오디오 파일을 개별 챕터로 처리
						chapters, chapterErr := s.analyzeAudioFolder(entryPath, nextChapterNum, excludePatterns)
						if chapterErr == nil && len(chapters) > 0 {
							result.Chapters = append(result.Chapters, chapters...)
							result.ChapterCount += len(chapters)
						} else if chapterErr != nil {
							log.Printf("[SCANNER] Failed to analyze audio folder %s: %v", entryPath, chapterErr)
						}
					} else {
						// 일반 도서: 챕터로 처리
						chapter, chapterErr := s.analyzeChapter(entryPath, name, nextChapterNum, libraryType)
						if chapterErr == nil {
							// 폴더 챕터와 같은 이름의 오디오 파일이 있는지 확인
							if audioFiles[name] {
								chapter.HasAudio = true
							}
							result.Chapters = append(result.Chapters, *chapter)
							result.ChapterCount++
						} else {
							log.Printf("[SCANNER] Failed to analyze chapter folder %s: %v", entryPath, chapterErr)
						}
					}
				} else {
					// 하위 볼륨으로 처리
					subVol, subErr := s.analyzeVolumeRecursive(entryPath, entryTitle, nextChapterNum, "volume", excludePatterns, libraryType)
					if subErr == nil && subVol != nil {
						result.SubVolumes = append(result.SubVolumes, subVol)
					} else {
						log.Printf("[SCANNER] Failed to analyze sub-volume %s: %v", entryPath, subErr)
					}
				}
			} else if isArchive(name) {
				chapter, err := s.analyzeArchiveAsChapter(entryPath, entryTitle, nextChapterNum)
				if err == nil {
					// 아카이브 챕터와 같은 이름의 오디오 파일이 있는지 확인
					if audioFiles[entryTitle] {
						chapter.HasAudio = true
					}
					result.Chapters = append(result.Chapters, *chapter)
					result.ChapterCount++
				} else {
					log.Printf("[SCANNER] Failed to analyze archive %s: %v", entryPath, err)
				}
			}
		}
	}

	// As with volume assignment, persisted chapter numbers must follow natural order.
	// Keep audio-folder expansion's existing numbering policy unchanged.
	if !isAudiobook {
		lastChapterNum := -1
		for i := range result.Chapters {
			chapter := &result.Chapters[i]
			if chapter.ChapterNumber == 0 {
				continue // Preserve prologues without advancing the normal chapter sequence.
			}
			chapter.ChapterNumber = max(chapter.ChapterNumber, lastChapterNum+1)
			lastChapterNum = chapter.ChapterNumber
		}
	}

	// 챕터 중 하나라도 오디오가 있으면 볼륨에도 HasAudio 설정
	for _, ch := range result.Chapters {
		if ch.HasAudio {
			result.HasAudio = true
			break
		}
	}

	// 확장자 결정 로직 (MIX 또는 단일 확장자)
	extSet := make(map[string]bool)
	for _, ch := range result.Chapters {
		ext := strings.ToUpper(strings.TrimPrefix(filepath.Ext(ch.Path), "."))
		if ext == "" && len(ch.Pages) > 0 {
			pageExtSet := make(map[string]bool)
			for _, page := range ch.Pages {
				pageExt := strings.ToUpper(strings.TrimPrefix(filepath.Ext(page.Path), "."))
				if pageExt != "" {
					pageExtSet[pageExt] = true
				}
			}
			switch len(pageExtSet) {
			case 0:
				ext = "IMG"
			case 1:
				for pageExt := range pageExtSet {
					ext = pageExt
				}
			default:
				ext = "MIX"
			}
		}
		if ext != "" {
			extSet[ext] = true
		}
	}
	for _, sv := range result.SubVolumes {
		if sv.Extension != "" {
			extSet[sv.Extension] = true
		}
	}

	if len(extSet) > 1 {
		result.Extension = "MIX"
	} else if len(extSet) == 1 {
		for ext := range extSet {
			result.Extension = ext
		}
	}
	return result, nil
}

// isTerminalFolder checks if a folder directly contains images (making it a chapter)
// For audiobook library, it also considers audio files as valid terminal content
func (s *Scanner) isTerminalFolder(path string, excludePatterns []string, libraryType string) bool {
	entries, err := os.ReadDir(path)
	if err != nil {
		return false
	}
	isAudiobook := libraryType == "audiobook"
	for _, entry := range entries {
		if isExcluded(entry.Name(), excludePatterns) {
			continue
		}
		if !entry.IsDir() {
			if isImage(entry.Name()) {
				return true
			}
			if isAudiobook && isAudio(entry.Name()) {
				return true
			}
		}
	}
	return false
}

// analyzeArchiveAsVolume scans an archive as a volume
func (s *Scanner) analyzeArchiveAsVolume(archivePath, title string, volumeNum int, unit string) (*scannedVolume, error) {

	info, err := os.Stat(archivePath)
	modTime := time.Now()
	if err == nil {
		modTime = info.ModTime()
	}

	result := &scannedVolume{
		Title:        title,
		VolumeNumber: volumeNum,
		Path:         archivePath,
		ModTime:      modTime,
		Unit:         unit,
		ChapterCount: 1, // 아카이브는 단일 챕터로 간주
		Extension:    strings.ToUpper(strings.TrimPrefix(filepath.Ext(archivePath), ".")),
	}

	// ZIP/CBZ 내부에 이미지가 없고 .epub 리스트만 또는 .txt 리스트만 있는 경우 각 항목을 개별 챕터로 등록
	extLower := strings.ToLower(filepath.Ext(archivePath))
	if extLower == ".zip" || extLower == ".cbz" {
		if kind, bookEntries, bookErr := util.ListZipBookEntries(archivePath); bookErr == nil && len(bookEntries) > 0 {
			chapters := make([]scannedChapter, 0, len(bookEntries))
			for idx, entryName := range bookEntries {
				rawBytes, readErr := util.ReadZipEntryBytes(archivePath, entryName)
				if readErr != nil {
					continue
				}
				baseName := filepath.Base(strings.ReplaceAll(entryName, "\\", "/"))
				entryTitle := strings.TrimSuffix(baseName, filepath.Ext(baseName))
				if len(bookEntries) == 1 && title != "" {
					entryTitle = title
				}
				entryPath := util.JoinZipEntryPath(archivePath, entryName)

				if kind == "epub" {
					totalBytes, totalPositions := util.EstimateEpubBytesPositions(rawBytes)
					chapters = append(chapters, scannedChapter{
						Title:          entryTitle,
						ChapterNumber:  idx + 1,
						Path:           entryPath,
						Pages:          []scannedPage{},
						PageCount:      totalPositions,
						TotalBytes:     totalBytes,
						TotalPositions: totalPositions,
					})
				} else if kind == "txt" {
					decodedStr, _, decErr := util.DecodeRawText(rawBytes)
					if decErr != nil || strings.TrimSpace(decodedStr) == "" {
						continue
					}
					runeCount := utf8.RuneCountInString(decodedStr)
					chapters = append(chapters, scannedChapter{
						Title:          entryTitle,
						ChapterNumber:  idx + 1,
						Path:           entryPath,
						Pages:          []scannedPage{},
						PageCount:      int(math.Max(1, math.Ceil(float64(runeCount)/1000.0))),
						TotalBytes:     int64(len(rawBytes)),
						TotalPositions: runeCount,
					})
				}
			}
			if len(chapters) > 0 {
				result.Chapters = chapters
				result.ChapterCount = len(chapters)
				return result, nil
			}
		}
	}

	// 아카이브를 챕터로 분석하여 추가 (Chapter 1)
	chapter, err := s.analyzeArchiveAsChapter(archivePath, title, 1)
	if err != nil {
		return nil, err
	}
	result.Chapters = append(result.Chapters, *chapter)

	return result, nil
}

// analyzeArchiveAsChapter scans an archive as a chapter
func (s *Scanner) analyzeArchiveAsChapter(archivePath, title string, chapterNum int) (*scannedChapter, error) {
	if strings.ToLower(filepath.Ext(archivePath)) == ".txt" {
		raw, err := os.ReadFile(archivePath)
		if err != nil {
			return nil, fmt.Errorf("failed to read txt file: %w", err)
		}

		decodedStr, _, err := util.DecodeRawText(raw)
		if err != nil {
			return nil, fmt.Errorf("unsupported text encoding: %w", err)
		}

		runeCount := utf8.RuneCountInString(decodedStr)

		return &scannedChapter{
			Title:          title,
			ChapterNumber:  chapterNum,
			Path:           archivePath,
			Pages:          []scannedPage{},
			PageCount:      int(math.Max(1, math.Ceil(float64(runeCount)/1000.0))),
			TotalBytes:     int64(len(raw)),
			TotalPositions: runeCount,
		}, nil
	}

	if strings.ToLower(filepath.Ext(archivePath)) == ".pdf" {
		pageCount, err := util.GetPdfPageCount(archivePath)
		if err != nil {
			log.Printf("[SCANNER] Failed to get PDF page count for %s: %v", archivePath, err)
		}

		return &scannedChapter{
			Title:         title,
			ChapterNumber: chapterNum,
			Path:          archivePath,
			Pages:         []scannedPage{}, // PDF pages are calculated on the frontend via pdf.js
			PageCount:     pageCount,
		}, nil
	}

	if strings.ToLower(filepath.Ext(archivePath)) == ".epub" {
		totalBytes, totalPositions, err := util.CalculateEpubVirtualPositions(archivePath)
		if err != nil {
			return nil, fmt.Errorf("failed to calculate epub virtual positions for %s: %w", archivePath, err)
		}

		return &scannedChapter{
			Title:          title,
			ChapterNumber:  chapterNum,
			Path:           archivePath,
			Pages:          []scannedPage{},     // EPUB pagination is handled on the frontend via epub.js
			PageCount:      int(totalPositions), // EPUB은 가상 포지션을 페이지 수로 취급
			TotalBytes:     totalBytes,
			TotalPositions: totalPositions,
		}, nil
	}

	// ZIP 파일 열기
	r, err := zip.OpenReader(archivePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()

	var imageFiles []string
	for _, f := range r.File {
		if !f.FileInfo().IsDir() && isImage(f.Name) {
			imageFiles = append(imageFiles, f.Name)
		}
	}
	natsort.Sort(imageFiles)

	// 이미지가 없고 .txt 파일만 들어있는 ZIP/CBZ 아카이브는 텍스트 챕터(EPUB 뷰어 대상)로 처리
	if len(imageFiles) == 0 {
		decodedStr, totalBytes, _, txtErr := util.ReadTextFromZipArchive(archivePath)
		if txtErr == nil && strings.TrimSpace(decodedStr) != "" {
			runeCount := utf8.RuneCountInString(decodedStr)
			return &scannedChapter{
				Title:          title,
				ChapterNumber:  chapterNum,
				Path:           archivePath,
				Pages:          []scannedPage{},
				PageCount:      int(math.Max(1, math.Ceil(float64(runeCount)/1000.0))),
				TotalBytes:     totalBytes,
				TotalPositions: runeCount,
			}, nil
		}
	}

	// 이미지 크기 추출 (Lazy Analysis)
	pages := make([]scannedPage, len(imageFiles))
	for i, imgPath := range imageFiles {
		// Lazy Analysis: Scan 단계에서는 크기를 측정하지 않음 (0, 0)
		pages[i] = scannedPage{
			PageNumber: i + 1,
			Path:       imgPath,
			Width:      0,
			Height:     0,
		}
	}

	return &scannedChapter{
		Title:         title,
		ChapterNumber: chapterNum,
		Path:          archivePath,
		Pages:         pages,
		PageCount:     len(pages),
	}, nil
}

// analyzeChapter scans a folder as a chapter
func (s *Scanner) analyzeChapter(chapterPath, title string, chapterNum int, libraryType string) (*scannedChapter, error) {
	// 폴더명으로부터 챕터 번호 추출 시도
	if num, _, ok := parseVolumeNumber(title); ok {
		chapterNum = num
	}
	// 이미지 파일 스캔
	entries, err := os.ReadDir(chapterPath)
	if err != nil {
		return nil, err
	}

	var imageFiles []string
	var hasAudio bool
	isAudiobook := libraryType == "audiobook"

	for _, entry := range entries {
		if !entry.IsDir() {
			if isImage(entry.Name()) {
				imageFiles = append(imageFiles, entry.Name())
			} else if isAudiobook && isAudio(entry.Name()) {
				hasAudio = true
			}
		}
	}

	if len(imageFiles) == 0 {
		if isAudiobook && hasAudio {
			// 오디오북인 경우 이미지가 없어도 오디오 파일이 있으면 유효한 챕터로 인정
			return &scannedChapter{
				Title:         title,
				ChapterNumber: chapterNum,
				Path:          chapterPath,
				Pages:         []scannedPage{},
				PageCount:     0,
				HasAudio:      true,
				Duration:      getAudioDuration(chapterPath),
			}, nil
		}
		return nil, fmt.Errorf("no image files found in %s", chapterPath)
	}

	pages, err := s.analyzeImages(chapterPath, imageFiles)
	if err != nil {
		return nil, err
	}

	return &scannedChapter{
		Title:         title,
		ChapterNumber: chapterNum,
		Path:          chapterPath,
		Pages:         pages,
		PageCount:     len(pages),
		HasAudio:      hasAudio,
	}, nil
}

// analyzeImages performs lazy analysis (dimensions initialized to 0)
// Actual dimensions are extracted when the image is requested
func (s *Scanner) analyzeImages(basePath string, imageFiles []string) ([]scannedPage, error) {
	natsort.Sort(imageFiles)

	pages := make([]scannedPage, len(imageFiles))

	for i, imgFile := range imageFiles {
		// Lazy Analysis: Scan 단계에서는 크기를 측정하지 않음
		pages[i] = scannedPage{
			PageNumber: i + 1,
			Path:       filepath.Join(basePath, imgFile),
			Width:      0,
			Height:     0,
		}
	}

	return pages, nil
}

// quickCheckHasAudio 볼륨에 대응하는 오디오 파일이 존재하는지 빠르게 확인
// 파일 볼륨: top-level audioFiles 맵에서 확인
// 폴더 볼륨: 폴더 내부를 스캔하여 오디오 파일 존재 여부 확인
func (s *Scanner) quickCheckHasAudio(entryPath string, isDir bool, audioFiles map[string]bool, name string) bool {
	if !isDir {
		// 파일(아카이브) 볼륨: 같은 디렉토리에 동일 이름의 오디오 파일이 있는지
		volNameNoExt := strings.TrimSuffix(name, filepath.Ext(name))
		return audioFiles[volNameNoExt]
	}
	// 폴더 볼륨: 폴더 내부에 오디오 파일이 있는지 확인
	entries, err := os.ReadDir(entryPath)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && isAudio(e.Name()) {
			return true
		}
	}
	return false
}

// hasChildVolumes 볼륨에 하위 볼륨이 존재하는지 확인
// DB 에러 시 보수적으로 true를 반환하여 강제 재스캔(진행도 삭제)을 방지
func (s *Scanner) hasChildVolumes(volumeID string) bool {
	count, err := s.volumeRepo.CountByParentID(nil, volumeID)
	if err != nil {
		log.Printf("[SCANNER] Failed to count child volumes for %s: %v (assuming exists to prevent data loss)", volumeID, err)
		return true
	}
	return count > 0
}

// resolveVolumeExtension DB의 챕터/서브볼륨 정보를 기반으로 디렉터리 볼륨의 extension을 산출
// DB 조회 실패 시 빈 문자열을 반환하여 호출부에서 업데이트를 스킵하도록 함
func (s *Scanner) resolveVolumeExtension(volumeID string) string {
	visited := make(map[string]bool)
	return s.resolveVolumeExtensionRecursive(volumeID, visited)
}

// isKnownArchiveExt 알려진 아카이브 확장자인지 확인 (대문자)
func isKnownArchiveExt(ext string) bool {
	return archiveExtensions["."+strings.ToLower(ext)]
}

func (s *Scanner) resolveVolumeExtensionRecursive(volumeID string, visited map[string]bool) string {
	// 순환 방지
	if visited[volumeID] {
		return ""
	}
	visited[volumeID] = true

	extSet := make(map[string]bool)
	var hasError bool

	// 챕터 경로 기반 확장자 수집
	chapters, err := s.chapterRepo.FindByVolumeID(nil, volumeID)
	if err != nil {
		log.Printf("[SCANNER] Failed to query chapters for extension resolution (volume %s): %v", volumeID, err)
		hasError = true
	} else {
		for _, ch := range chapters {
			ext := strings.ToUpper(strings.TrimPrefix(filepath.Ext(ch.Path), "."))
			// 알려진 아카이브 확장자만 사용, 아니면 폴더 챕터로 간주
			if ext == "" || !isKnownArchiveExt(ext) {
				ext = "IMG"
			}
			extSet[ext] = true
		}
	}

	// 서브볼륨 확장자 수집
	subVols, err := s.volumeRepo.FindByParentID(nil, volumeID)
	if err != nil {
		log.Printf("[SCANNER] Failed to query sub-volumes for extension resolution (volume %s): %v", volumeID, err)
		hasError = true
	} else {
		for _, sv := range subVols {
			ext := strings.ToUpper(sv.Extension)
			if ext == "" {
				// 서브볼륨의 extension도 비어있으면 (업그레이드 직후) 경로/챕터 기반으로 산출
				pathExt := strings.ToUpper(strings.TrimPrefix(filepath.Ext(sv.Path), "."))
				// 확장자가 아카이브로 보여도 실제 디렉터리일 수 있으므로 파일 여부 확인
				if isKnownArchiveExt(pathExt) {
					if info, statErr := os.Stat(sv.Path); statErr == nil && !info.IsDir() {
						ext = pathExt
					} else {
						// stat 실패 또는 디렉터리: 재귀로 산출
						ext = s.resolveVolumeExtensionRecursive(sv.ID, visited)
					}
				} else {
					// 디렉터리 서브볼륨 또는 점 포함 폴더명: 재귀적으로 확인
					ext = s.resolveVolumeExtensionRecursive(sv.ID, visited)
				}
			}
			if ext != "" {
				extSet[ext] = true
			}
		}
	}

	// DB 조회 에러가 하나라도 있으면 불완전한 데이터로 잘못된 extension을 저장할 수 있으므로 스킵
	if hasError {
		return ""
	}

	if len(extSet) > 1 {
		return "MIX"
	}
	if len(extSet) == 1 {
		for ext := range extSet {
			return ext
		}
	}
	return ""
}

// updateChaptersHasAudio 스킵된 볼륨의 챕터별 has_audio 플래그를 업데이트
func (s *Scanner) updateChaptersHasAudio(volumeID, entryPath string, isDir bool, topAudioFiles map[string]bool, name string) {
	chapters, err := s.chapterRepo.FindByVolumeID(nil, volumeID)
	if err != nil {
		return
	}

	// 오디오 파일 맵 구성: 폴더 볼륨이면 내부 스캔, 파일 볼륨이면 top-level 맵 사용
	localAudioFiles := topAudioFiles
	if isDir {
		localAudioFiles = make(map[string]bool)
		entries, err := os.ReadDir(entryPath)
		if err != nil {
			return
		}
		for _, e := range entries {
			if !e.IsDir() && isAudio(e.Name()) {
				nameWithoutExt := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
				localAudioFiles[nameWithoutExt] = true
			}
		}
	}

	for _, ch := range chapters {
		if ch.HasAudio {
			continue // 이미 설정됨
		}
		// 챕터 경로에서 파일명 추출 후 확장자 제거
		chFileName := filepath.Base(ch.Path)
		chNameNoExt := strings.TrimSuffix(chFileName, filepath.Ext(chFileName))
		if localAudioFiles[chNameNoExt] {
			log.Printf("[SCANNER] Updating has_audio for chapter %s (%s)", ch.Title, ch.ID)
			_ = s.chapterRepo.UpdateHasAudio(nil, ch.ID, true)
		}
	}
}

// isImage 이미지 파일 여부 확인
func isImage(filename string) bool {
	ext := strings.ToLower(filepath.Ext(filename))
	return imageExtensions[ext]
}

// isArchive 아카이브 파일 여부 확인
func isArchive(filename string) bool {
	ext := strings.ToLower(filepath.Ext(filename))
	return archiveExtensions[ext]
}

// isAudio 오디오 파일 여부 확인
func isAudio(filename string) bool {
	ext := strings.ToLower(filepath.Ext(filename))
	return audioExtensions[ext]
}

// saveVolume saves the analyzed volume data to the database
func (s *Scanner) saveVolumeRecursive(tx database.Queryer, seriesID string, parentID *string, volData *scannedVolume) (*ScanResult, error) {
	result := &ScanResult{}

	// 볼륨 생성
	// 해시 기반 썸네일 확인 및 연결
	hash := md5.Sum([]byte(volData.Path))
	hashString := hex.EncodeToString(hash[:])

	// 지원하는 확장자 확인
	exts := []string{".jpg", ".png", ".webp", ".gif"}
	var foundThumbnailPath string

	thumbnailsDir := filepath.Join(s.config.DataDir, "thumbnails", "volumes")
	for _, ext := range exts {
		checkPath := filepath.Join(thumbnailsDir, hashString+ext)
		if _, err := os.Stat(checkPath); err == nil {
			foundThumbnailPath = checkPath
			break
		}
	}

	volume := &model.Volume{
		ID:              uuid.New().String(),
		SeriesID:        seriesID,
		Title:           volData.Title,
		VolumeNumber:    volData.VolumeNumber,
		Path:            volData.Path,
		Description:     volData.Description,
		Authors:         volData.Authors,
		PublicationYear: volData.PublicationYear,
		Extension:       volData.Extension,
		UpdatedAt:       volData.ModTime,
		HasAudio:        volData.HasAudio,
		Unit:            volData.Unit,
		ChapterCount:    volData.ChapterCount,
		ParentID:        parentID,
	}

	if foundThumbnailPath != "" {
		volume.ThumbnailPath = &foundThumbnailPath
		url := util.BuildVolumeThumbnailURL(volume.ID, volume.ThumbnailPath, time.Now())
		volume.ThumbnailURL = &url
		log.Printf("[SCANNER] Linked existing thumbnail for volume %s: %s", volData.Title, foundThumbnailPath)
	} else if volData.ThumbnailPath != nil && *volData.ThumbnailPath != "" {
		volume.ThumbnailPath = volData.ThumbnailPath
		url := util.BuildVolumeThumbnailURL(volume.ID, volume.ThumbnailPath, time.Now())
		volume.ThumbnailURL = &url
		log.Printf("[SCANNER] Linked folder cover for volume %s: %s", volData.Title, *volData.ThumbnailPath)
	} else if strings.ToLower(filepath.Ext(volData.Path)) == ".pdf" {
		if newThumbPath, err := s.ensurePdfThumbnail(volData.Path, thumbnailsDir); err == nil {
			volume.ThumbnailPath = &newThumbPath
			url := util.BuildVolumeThumbnailURL(volume.ID, volume.ThumbnailPath, time.Now())
			volume.ThumbnailURL = &url
			log.Printf("[SCANNER] Extracted PDF thumbnail for volume %s: %s", volData.Title, newThumbPath)
		} else {
			log.Printf("[SCANNER] Failed to extract PDF thumbnail for volume %s: %v", volData.Title, err)
		}
	} else {
		// 실제 썸네일이 없으면 nil로 두어 프론트엔드에서 기본 아이콘/이미지를 보여주게 함
		volume.ThumbnailURL = nil
		log.Printf("[SCANNER] No thumbnail found for volume %s, using frontend default", volData.Title)
	}

	if err := s.volumeRepo.Create(tx, volume); err != nil {
		return nil, fmt.Errorf("failed to create volume: %w", err)
	}
	result.VolumeCount++

	// 하위 볼륨 저장 (재귀)
	for _, subVol := range volData.SubVolumes {
		subRes, err := s.saveVolumeRecursive(tx, seriesID, &volume.ID, subVol)
		if err != nil {
			return nil, err
		}
		result.VolumeCount += subRes.VolumeCount
		result.ChapterCount += subRes.ChapterCount
		result.PageCount += subRes.PageCount
	}
	// 챕터 및 페이지 생성
	for _, chData := range volData.Chapters {
		pageCount := chData.PageCount
		// 이미지가 없고 오디오도 없는데 페이지가 0인 경우에만 sentinel(-1) 사용 (분석 실패 가능성)
		if pageCount == 0 && len(chData.Pages) == 0 && !chData.HasAudio {
			pageCount = -1
		}

		chapter := &model.Chapter{
			ID:             uuid.New().String(),
			VolumeID:       volume.ID,
			Title:          chData.Title,
			ChapterNumber:  chData.ChapterNumber,
			Path:           chData.Path,
			PageCount:      pageCount,
			TotalBytes:     chData.TotalBytes,
			TotalPositions: chData.TotalPositions,
			HasAudio:       chData.HasAudio,
			Duration:       chData.Duration,
			CreatedAt:      time.Now(),
			UpdatedAt:      time.Now(),
		}
		if err := s.chapterRepo.Create(tx, chapter); err != nil {
			return nil, fmt.Errorf("failed to create chapter: %w", err)
		}
		result.ChapterCount++

		pages := make([]model.Page, len(chData.Pages))
		for i, pData := range chData.Pages {
			pages[i] = model.Page{
				ID:         uuid.New().String(),
				ChapterID:  chapter.ID,
				PageNumber: pData.PageNumber,
				Path:       pData.Path,
				Width:      pData.Width,
				Height:     pData.Height,
			}
		}
		if len(pages) > 0 {
			if err := s.pageRepo.CreateBatch(tx, pages); err != nil {
				return nil, fmt.Errorf("failed to create pages: %w", err)
			}
			result.PageCount += len(pages)
		}
	}

	return result, nil
}

// parseVolumeNumber extracts volume number from filename and infers unit
func parseVolumeNumber(name string) (int, string, bool) {
	// Prologues without an explicit Korean episode marker remain volume 0.
	if rePrologue.MatchString(name) {
		for _, match := range reVolKorean.FindAllStringSubmatch(name, -1) {
			if match[2] == "화" || match[2] == "회" {
				if n, err := strconv.Atoi(match[1]); err == nil {
					return n, "chapter", true
				}
			}
		}
		return 0, "volume", true
	}

	// Pattern 1: v000, vol000, volume 000 -> Volume
	m := reVolPrefix.FindStringSubmatch(name)
	if len(m) > 1 {
		n, err := strconv.Atoi(m[1])
		if err == nil {
			return n, "volume", true
		}
	}

	// Pattern 2: c000, ch000, chapter 000 -> Chapter
	mCh := reVolChapter.FindStringSubmatch(name)
	if len(mCh) > 1 {
		n, err := strconv.Atoi(mCh[1])
		if err == nil {
			return n, "chapter", true
		}
	}

	// Pattern 0: Korean "권", "화", "회", "부" (e.g. 01권, 1권, 1화, 1부) -> Volume or Chapter
	// 명시적 c/v 패턴보다 우선순위가 낮다. (예: "열렙전사 1부 - c001"은 챕터로 해석)
	// reVolKorean is `(\d+)\s*(권|회|화|부)` so mKor[1] is number, mKor[2] is unit ("권"/"부" as volume, "회"/"화" as chapter)
	mKor := reVolKorean.FindStringSubmatch(name)
	if len(mKor) > 2 {
		n, err := strconv.Atoi(mKor[1])
		if err == nil {
			unitStr := mKor[2]
			unit := "volume"
			if unitStr == "회" || unitStr == "화" {
				unit = "chapter"
			}
			return n, unit, true
		}
	}

	// Pattern 2: Ends with number (e.g. "Series - 000") -> Default to Volume
	matches := reVolSuffix.FindAllStringSubmatch(name, -1)
	if len(matches) > 0 {
		lastMatch := matches[len(matches)-1]
		if len(lastMatch) > 1 {
			n, err := strconv.Atoi(lastMatch[1])
			if err == nil {
				return n, "volume", true
			}
		}
	}

	return 0, "volume", false
}

func (s *Scanner) findFirstEpubInSeries(seriesPath string) string {
	entries, err := os.ReadDir(seriesPath)
	if err != nil {
		return ""
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.EqualFold(filepath.Ext(name), ".epub") {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		// 하위 폴더에만 EPUB이 있는 구조 대응
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			subPath := filepath.Join(seriesPath, entry.Name())
			subEntries, subErr := os.ReadDir(subPath)
			if subErr != nil {
				continue
			}
			subNames := make([]string, 0, len(subEntries))
			for _, sub := range subEntries {
				if sub.IsDir() {
					continue
				}
				if strings.EqualFold(filepath.Ext(sub.Name()), ".epub") {
					subNames = append(subNames, sub.Name())
				}
			}
			if len(subNames) == 0 {
				continue
			}
			natsort.Sort(subNames)
			return filepath.Join(subPath, subNames[0])
		}
		return ""
	}
	natsort.Sort(names)
	return filepath.Join(seriesPath, names[0])
}

func (s *Scanner) applyEpubMetadataToSeries(series *model.Series, meta *util.EpubMetadata) bool {
	if series == nil || meta == nil {
		return false
	}
	if series.Metadata == nil {
		series.Metadata = &model.SeriesMetadata{SeriesID: series.ID}
	}

	changed := false
	setIfProvided := func(target *string, value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		if strings.TrimSpace(*target) != value {
			*target = value
			changed = true
		}
	}

	setIfProvided(&series.Metadata.OriginalTitle, meta.Title)
	setIfProvided(&series.Metadata.Publisher, meta.Publisher)
	setIfProvided(&series.Metadata.PublishedAt, meta.Date)
	setIfProvided(&series.Metadata.ISBN, meta.ISBN)
	setIfProvided(&series.Metadata.Authors, meta.Creator)

	desc := strings.TrimSpace(meta.Description)
	if desc != "" && strings.TrimSpace(series.Description) != desc {
		series.Description = desc
		changed = true
	}
	if len(meta.Subjects) > 0 {
		subjects := strings.Join(meta.Subjects, ", ")
		if strings.TrimSpace(series.Metadata.Tags) != subjects {
			series.Metadata.Tags = subjects
			changed = true
		}
	}
	if year := reYear.FindString(meta.Date); year != "" && strings.TrimSpace(series.Metadata.PublicationYear) != year {
		series.Metadata.PublicationYear = year
		changed = true
	}

	return changed
}

func (s *Scanner) ensureEpubThumbnail(epubPath, thumbnailsDir string) (string, error) {
	hash := md5.Sum([]byte(epubPath))
	if err := os.MkdirAll(thumbnailsDir, 0755); err != nil {
		return "", err
	}

	coverBytes, mediaType, err := util.ExtractEpubCover(epubPath)
	if err != nil {
		return "", err
	}

	ext := ".jpg"
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "image/png":
		ext = ".png"
	case "image/gif":
		ext = ".gif"
	case "image/webp":
		ext = ".webp"
	case "image/jpeg", "image/jpg":
		ext = ".jpg"
	case "image/svg+xml":
		ext = ".svg"
	}

	thumbPath := filepath.Join(thumbnailsDir, hex.EncodeToString(hash[:])+ext)
	if writeErr := os.WriteFile(thumbPath, coverBytes, 0644); writeErr != nil {
		return "", writeErr
	}
	return thumbPath, nil
}

// ensurePdfThumbnail PDF 파일에서 썸네일을 추출하여 thumbnailsDir에 저장합니다.
// pdfPath의 MD5 해시값을 파일명으로 사용하며, 생성된 썸네일 경로를 반환합니다.
func (s *Scanner) ensurePdfThumbnail(pdfPath, thumbnailsDir string) (string, error) {
	hash := md5.Sum([]byte(pdfPath))
	if err := os.MkdirAll(thumbnailsDir, 0755); err != nil {
		return "", err
	}
	thumbPath := filepath.Join(thumbnailsDir, hex.EncodeToString(hash[:])+".jpg")
	if err := util.ExtractPdfThumbnail(pdfPath, thumbPath); err != nil {
		return "", err
	}
	return thumbPath, nil
}

func (s *Scanner) ensureSeriesPdfThumbnailIfMissing(
	tx database.Queryer,
	series *model.Series,
	pdfPath string,
	logTitle string,
	isRoot bool,
) {
	if series == nil || series.ThumbnailPath != nil && *series.ThumbnailPath != "" {
		return
	}

	seriesThumbnailsDir := filepath.Join(s.config.DataDir, "thumbnails", "series")
	newThumbPath, thumbErr := s.ensurePdfThumbnail(pdfPath, seriesThumbnailsDir)
	if thumbErr != nil {
		return
	}

	series.ThumbnailPath = &newThumbPath
	url := util.BuildSeriesThumbnailURL(series.ID, series.ThumbnailPath, time.Now())
	series.ThumbnailURL = &url
	if uErr := s.seriesRepo.UpdatePreservingUpdatedAt(tx, series); uErr != nil {
		log.Printf("[SCANNER] Failed to update series thumbnail: %v", uErr)
		return
	}

	if isRoot {
		log.Printf("[SCANNER] Extracted missing PDF thumbnail for existing root series %s: %s", logTitle, newThumbPath)
	} else {
		log.Printf("[SCANNER] Extracted missing PDF thumbnail for existing series %s: %s", logTitle, newThumbPath)
	}
}

func (s *Scanner) ensureSeriesEpubThumbnailIfMissing(
	tx database.Queryer,
	series *model.Series,
	epubPath string,
	logTitle string,
	isRoot bool,
) {
	if series == nil || series.ThumbnailPath != nil && *series.ThumbnailPath != "" {
		return
	}

	seriesThumbnailsDir := filepath.Join(s.config.DataDir, "thumbnails", "series")
	newThumbPath, thumbErr := s.ensureEpubThumbnail(epubPath, seriesThumbnailsDir)
	if thumbErr != nil {
		return
	}

	series.ThumbnailPath = &newThumbPath
	url := util.BuildSeriesThumbnailURL(series.ID, series.ThumbnailPath, time.Now())
	series.ThumbnailURL = &url
	if uErr := s.seriesRepo.UpdatePreservingUpdatedAt(tx, series); uErr != nil {
		log.Printf("[SCANNER] Failed to update series thumbnail: %v", uErr)
		return
	}

	if isRoot {
		log.Printf("[SCANNER] Extracted missing EPUB thumbnail for existing root series %s: %s", logTitle, newThumbPath)
	} else {
		log.Printf("[SCANNER] Extracted missing EPUB thumbnail for existing series %s: %s", logTitle, newThumbPath)
	}
}

func (s *Scanner) ensureVolumePdfThumbnailIfMissing(
	tx database.Queryer,
	volume *model.Volume,
	logTitle string,
	isRoot bool,
) {
	if volume == nil || volume.ThumbnailPath != nil && *volume.ThumbnailPath != "" {
		return
	}

	volumeThumbnailsDir := filepath.Join(s.config.DataDir, "thumbnails", "volumes")
	newThumbPath, thumbErr := s.ensurePdfThumbnail(volume.Path, volumeThumbnailsDir)
	if thumbErr != nil {
		return
	}

	volume.ThumbnailPath = &newThumbPath
	url := util.BuildVolumeThumbnailURL(volume.ID, volume.ThumbnailPath, time.Now())
	volume.ThumbnailURL = &url
	if uErr := s.volumeRepo.UpdatePreservingContentUpdatedAt(tx, volume); uErr != nil {
		log.Printf("[SCANNER] Failed to update volume thumbnail: %v", uErr)
		return
	}

	if isRoot {
		log.Printf("[SCANNER] Extracted missing PDF thumbnail for existing volume %s: %s", logTitle, newThumbPath)
	} else {
		log.Printf("[SCANNER] Extracted missing PDF thumbnail for existing series volume %s: %s", logTitle, newThumbPath)
	}
}

// analyzeAudioFolder 폴더 안의 오디오 파일들을 개별 챕터로 분석
func (s *Scanner) analyzeAudioFolder(folderPath string, startChapterNum int, excludePatterns []string) ([]scannedChapter, error) {
	entries, err := os.ReadDir(folderPath)
	if err != nil {
		return nil, err
	}

	var audioFileNames []string
	for _, entry := range entries {
		if entry.IsDir() || isExcluded(entry.Name(), excludePatterns) {
			continue
		}
		if isAudio(entry.Name()) {
			audioFileNames = append(audioFileNames, entry.Name())
		}
	}

	if len(audioFileNames) == 0 {
		return nil, nil
	}

	natsort.Sort(audioFileNames)

	var chapters []scannedChapter
	for i, af := range audioFileNames {
		afTitle := strings.TrimSuffix(af, filepath.Ext(af))
		afPath := filepath.Join(folderPath, af)
		chapters = append(chapters, scannedChapter{
			Title:         afTitle,
			ChapterNumber: startChapterNum + i,
			Path:          afPath,
			Pages:         []scannedPage{},
			PageCount:     0,
			HasAudio:      true,
			Duration:      getAudioDuration(afPath),
		})
	}
	return chapters, nil
}

// analyzeAudioAsVolume 오디오 파일을 하나의 챕터를 가진 볼륨으로 처리
func (s *Scanner) analyzeAudioAsVolume(audioPath, title string, volumeNum int, unit string) (*scannedVolume, error) {
	// 오디오 파일을 단일 볼륨으로 인식하기 위해 정보 수집
	info, err := os.Stat(audioPath)
	if err != nil {
		return nil, err
	}

	dur := getAudioDuration(audioPath)
	return &scannedVolume{
		Title:        title,
		VolumeNumber: volumeNum,
		Path:         audioPath,
		ModTime:      info.ModTime(),
		HasAudio:     true,
		Unit:         unit,
		Extension:    strings.ToUpper(strings.TrimPrefix(filepath.Ext(audioPath), ".")),
		ChapterCount: 1,
		Chapters: []scannedChapter{
			{
				Title:         title,
				ChapterNumber: 1,
				Path:          audioPath,
				PageCount:     0,
				HasAudio:      true,
				Duration:      dur,
			},
		},
	}, nil
}
