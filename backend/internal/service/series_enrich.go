package service

import (
	"log"
	"strings"

	"github.com/aha-hyeong/kumiho/backend/internal/model"
	"github.com/aha-hyeong/kumiho/backend/internal/repository"
	"github.com/aha-hyeong/kumiho/backend/internal/util"
)

// SeriesEnrichService 시리즈 데이터 보정 (썸네일 URL, 진행도 계산) 공통 서비스
type SeriesEnrichService struct {
	seriesRepo  *repository.SeriesRepository
	chapterRepo *repository.ChapterRepository
	volumeRepo  *repository.VolumeRepository
}

func NewSeriesEnrichService(
	seriesRepo *repository.SeriesRepository,
	chapterRepo *repository.ChapterRepository,
	volumeRepo *repository.VolumeRepository,
) *SeriesEnrichService {
	return &SeriesEnrichService{
		seriesRepo:  seriesRepo,
		chapterRepo: chapterRepo,
		volumeRepo:  volumeRepo,
	}
}

// listPrefetch 목록 보정에서 미리 묶음 조회한 값. has* 플래그가 false면 해당 값은
// 시리즈별 단건 쿼리로 대신 계산한다.
type listPrefetch struct {
	displayUnits        map[string]string
	hasDisplayUnits     bool
	readProgress        map[string]repository.SeriesReadProgress
	metrics             map[string]repository.SeriesListMetrics
	hasMetrics          bool
	firstVolThumbSeries map[string]bool
}

// shortListSize 이하인 목록은 읽은 분량을 시리즈별로 조회할 수 있다. 시리즈별 쿼리는 이 개수를 넘지 않는다.
const shortListSize = 20

// EnrichList 시리즈 목록 전체를 보정
// 큰 라이브러리에서도 쿼리 수가 시리즈 수에 비례하지 않도록 집계·읽은 분량을
// 묶음으로 조회하고, 묶음 조회가 실패한 항목만 시리즈별 쿼리로 되돌아간다.
// 짧은 목록의 읽은 분량은 시리즈별 조회가 더 빠르면 처음부터 시리즈별로 조회한다.
func (svc *SeriesEnrichService) EnrichList(seriesList []model.Series, userID string) {
	if len(seriesList) == 0 {
		return
	}
	ids := make([]string, len(seriesList))
	for i := range seriesList {
		ids[i] = seriesList[i].ID
	}

	var prefetch listPrefetch
	var err error
	prefetch.displayUnits, err = svc.volumeRepo.FindRootDisplayUnitsBySeriesIDs(nil, ids)
	if err != nil {
		log.Printf("batch display units failed, falling back to per-series query: %v", err)
	}
	prefetch.hasDisplayUnits = err == nil

	prefetch.metrics, err = svc.seriesRepo.GetListMetricsBatch(nil, ids)
	if err != nil {
		log.Printf("batch list metrics failed, falling back to per-series query: %v", err)
	}
	prefetch.hasMetrics = err == nil

	if userID != "" && svc.batchesReadProgress(userID, len(ids), &prefetch) {
		var readErr error
		prefetch.readProgress, readErr = svc.seriesRepo.GetReadProgressBatch(nil, userID, ids)
		if readErr != nil {
			log.Printf("batch read progress failed, falling back to per-series query: %v", readErr)
		}
	}
	prefetch.firstVolThumbSeries = svc.findFirstVolumeThumbnailsForCoverlessTXT(seriesList)
	for i := range seriesList {
		svc.enrichSingle(&seriesList[i], userID, &prefetch)
	}
}

// batchesReadProgress 읽은 분량을 묶음으로 조회할지 정한다. 묶음 조회는 사용자의 기록을 모두 읽고,
// 시리즈별 조회는 목록에 있는 볼륨과 챕터를 모두 읽는다. 짧은 목록에서는 읽을 것이 적은 쪽을 고른다.
func (svc *SeriesEnrichService) batchesReadProgress(userID string, seriesCount int, prefetch *listPrefetch) bool {
	if seriesCount > shortListSize {
		return true
	}
	if !prefetch.hasMetrics {
		return false
	}
	volumes, chapters := 0, 0
	for _, m := range prefetch.metrics {
		volumes += m.VolumeCount
		chapters += m.ChapterCount
	}
	// 걸리는 시간과 디스크에서 읽는 양을 재서 정한 비율이다. 기록 1개는 볼륨 1개나 챕터 10개와 같게 보고,
	// 시리즈별 쿼리 한 번은 기록 10개로 본다.
	more, err := svc.seriesRepo.HasMoreRecords(nil, userID, 10*seriesCount+volumes+chapters/10)
	if err != nil {
		log.Printf("failed to count reading records for user %s: %v", userID, err)
		return false
	}
	return !more
}

// EnrichHomeList uses only bounded DB-backed batch lookups and skips PDF repair.
func (svc *SeriesEnrichService) EnrichHomeList(seriesList []model.Series, userID string) error {
	if len(seriesList) == 0 {
		return nil
	}
	ids := make([]string, 0, len(seriesList))
	for _, s := range seriesList {
		ids = append(ids, s.ID)
	}
	metrics, err := svc.seriesRepo.GetHomeMetrics(nil, userID, ids)
	if err != nil {
		return err
	}
	firstVolThumbSeries := svc.findFirstVolumeThumbnailsForCoverlessTXT(seriesList)
	for i := range seriesList {
		s := &seriesList[i]
		m := metrics[s.ID]
		s.TotalPageCount, s.ReadPageCount, s.ReadChapterUnits = m.TotalPageCount, m.ReadPageCount, m.ReadChapterUnits
		s.VolumeCount, s.ChapterCount, s.DisplayUnit = m.VolumeCount, m.ChapterCount, m.DisplayUnit
		assignSeriesThumbnailURL(s, firstVolThumbSeries[s.ID])
	}
	return nil
}

// EnrichSingle 단일 시리즈 데이터 보정 (썸네일 URL, 진행도 계산)
func (svc *SeriesEnrichService) EnrichSingle(s *model.Series, userID string) {
	prefetch := &listPrefetch{}
	if isCoverlessTXTSeries(s) {
		prefetch.firstVolThumbSeries = svc.findFirstVolumeThumbnailsForCoverlessTXT([]model.Series{*s})
	}
	svc.enrichSingle(s, userID, prefetch)
}

func (svc *SeriesEnrichService) enrichSingle(s *model.Series, userID string, prefetch *listPrefetch) {
	assignSeriesThumbnailURL(s, prefetch.firstVolThumbSeries[s.ID])

	if prefetch.hasMetrics {
		m := prefetch.metrics[s.ID]
		s.TotalPageCount = m.TotalUnits
		s.VolumeCount = m.VolumeCount
		s.ChapterCount = m.ChapterCount
	} else {
		// 진행도 계산
		totalPages, err := svc.seriesRepo.GetTotalProgressUnits(nil, s.ID)
		if err != nil {
			log.Printf("failed to get total pages for series %s: %v", s.ID, err)
		} else {
			s.TotalPageCount = totalPages
		}

		// 권수 및 챕터 수 보정
		if volCount, err := svc.volumeRepo.CountBySeriesID(nil, s.ID); err == nil {
			s.VolumeCount = volCount
		}
		if chapCount, err := svc.chapterRepo.CountBySeriesID(nil, s.ID); err == nil {
			s.ChapterCount = chapCount
		}
	}
	if prefetch.hasDisplayUnits {
		s.DisplayUnit = prefetch.displayUnits[s.ID]
	} else {
		svc.assignDisplayUnit(s)
	}

	if userID != "" {
		if read, ok := prefetch.readProgress[s.ID]; ok {
			s.ReadPageCount, s.ReadChapterUnits = read.Units, read.Chapters
		} else {
			read, err := svc.seriesRepo.GetReadProgress(nil, userID, s.ID)
			if err != nil {
				log.Printf("failed to get read pages for user %s, series %s: %v", userID, s.ID, err)
			} else {
				s.ReadPageCount, s.ReadChapterUnits = read.Units, read.Chapters
			}
		}
	}
}

func (svc *SeriesEnrichService) assignDisplayUnit(s *model.Series) {
	if s == nil {
		return
	}

	rootVolumes, err := svc.volumeRepo.FindRootVolumesBySeriesID(nil, s.ID)
	if err != nil || len(rootVolumes) == 0 {
		s.DisplayUnit = ""
		return
	}

	allChapterRoots := true
	for _, volume := range rootVolumes {
		if volume.Unit != "chapter" {
			allChapterRoots = false
			break
		}
	}

	if allChapterRoots {
		s.DisplayUnit = "chapter"
		return
	}

	s.DisplayUnit = "volume"
}

func isCoverlessTXTSeries(s *model.Series) bool {
	if s == nil {
		return false
	}
	hasThumbnailPath := s.ThumbnailPath != nil && strings.TrimSpace(*s.ThumbnailPath) != ""
	return !hasThumbnailPath && strings.EqualFold(strings.TrimSpace(s.Extension), "TXT")
}

func (svc *SeriesEnrichService) findFirstVolumeThumbnailsForCoverlessTXT(seriesList []model.Series) map[string]bool {
	coverlessIDs := make([]string, 0)
	for i := range seriesList {
		if isCoverlessTXTSeries(&seriesList[i]) {
			coverlessIDs = append(coverlessIDs, seriesList[i].ID)
		}
	}
	if len(coverlessIDs) == 0 || svc.volumeRepo == nil {
		return nil
	}
	hasThumb, err := svc.volumeRepo.FindSeriesIDsWithFirstVolumeThumbnail(nil, coverlessIDs)
	if err != nil {
		// On lookup failure, fall back to assigning URLs rather than hiding a valid cover.
		fallback := make(map[string]bool, len(coverlessIDs))
		for _, id := range coverlessIDs {
			fallback[id] = true
		}
		return fallback
	}
	return hasThumb
}

// assignSeriesThumbnailURL skips thumbnail URL generation for plain-text series
// without an explicit series cover or first-volume cover, avoiding repeated 404 requests.
func assignSeriesThumbnailURL(s *model.Series, firstVolumeHasThumbnail bool) {
	if s == nil {
		return
	}
	if isCoverlessTXTSeries(s) && !firstVolumeHasThumbnail {
		s.ThumbnailURL = nil
		return
	}
	url := util.SeriesCardThumbnailURL(s)
	s.ThumbnailURL = &url
}
