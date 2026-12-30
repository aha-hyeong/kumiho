package repository

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/aha-hyeong/kumiho/backend/internal/database"
	"github.com/aha-hyeong/kumiho/backend/internal/model"
)

type SeriesRepository struct{}

// SQLite has one writer. Drop optional cache fills while another fill is in flight.
var coverPageWriter sync.Mutex

type TranslationTarget struct {
	ID                    string
	Description           string
	DescriptionTranslated string
}

func NewSeriesRepository() *SeriesRepository {
	return &SeriesRepository{}
}

func normalizeLibraryType(libraryType sql.NullString) string {
	if libraryType.Valid && strings.TrimSpace(libraryType.String) != "" {
		return libraryType.String
	}
	return "book"
}

// Create 새 시리즈 생성
func (r *SeriesRepository) Create(db database.Queryer, series *model.Series) error {
	db = database.GetQueryer(db)
	series.ID = uuid.New().String()
	now := time.Now()
	if series.CreatedAt.IsZero() {
		series.CreatedAt = now
	}
	if series.UpdatedAt.IsZero() {
		series.UpdatedAt = now
	}
	if series.LastContentUpdatedAt.IsZero() {
		series.LastContentUpdatedAt = series.UpdatedAt
	}

	// 1. series 테이블 저장
	_, err := db.Exec(
		`INSERT INTO series (id, library_id, title, path, thumbnail_path, extension, created_at, updated_at, last_content_updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		series.ID, series.LibraryID, series.Title, series.Path, series.ThumbnailPath, series.Extension,
		series.CreatedAt, series.UpdatedAt, series.LastContentUpdatedAt,
	)
	if err != nil {
		return err
	}

	// 2. series_metadata 테이블 저장
	if series.Metadata == nil {
		series.Metadata = &model.SeriesMetadata{}
	}
	_, err = db.Exec(
		`INSERT INTO series_metadata (
			series_id, description, description_translated, is_bookmarked, status, authors, tags, publication_year,
			original_title, original_titles, publisher, published_at, isbn
		)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		series.ID, series.Description, series.Metadata.DescriptionTranslated, series.IsBookmarked, series.Metadata.Status, series.Metadata.Authors, series.Metadata.Tags, series.Metadata.PublicationYear,
		series.Metadata.OriginalTitle, series.Metadata.OriginalTitles, series.Metadata.Publisher, series.Metadata.PublishedAt, series.Metadata.ISBN,
	)
	return err
}

// FindByLibraryID 라이브러리 ID로 시리즈 목록 조회 (사용자별 북마크 정보 포함)
func (r *SeriesRepository) FindByLibraryID(db database.Queryer, libraryID string, userID string) ([]model.Series, error) {
	return r.findByLibraryID(db, libraryID, userID, true)
}

// FindListByLibraryID 라이브러리 목록 화면용 조회. 카드에 쓰지 않는 설명(description,
// description_translated)은 읽지 않아 큰 라이브러리에서 DB 읽기와 응답 크기를 줄인다.
func (r *SeriesRepository) FindListByLibraryID(db database.Queryer, libraryID string, userID string) ([]model.Series, error) {
	return r.findByLibraryID(db, libraryID, userID, false)
}

// GetLibraryListETag computes a lightweight ETag fingerprint for GET /libraries/:id/series
// so unchanged library lists can return 304 Not Modified without loading or serializing all cards.
func (r *SeriesRepository) GetLibraryListETag(db database.Queryer, library *model.Library, userID string, isMaster bool) (string, error) {
	db = database.GetQueryer(db)

	var seriesRevision string
	if err := db.QueryRow(
		`SELECT COALESCE((SELECT value FROM server_settings WHERE key = 'series_list_revision'), '0')`,
	).Scan(&seriesRevision); err != nil {
		return "", err
	}

	var originalTitleLocale string
	if err := db.QueryRow(
		`SELECT COALESCE((SELECT value FROM server_settings WHERE key = 'original_title_locale'), '')`,
	).Scan(&originalTitleLocale); err != nil {
		return "", err
	}

	var librariesState string
	if err := db.QueryRow(
		`SELECT COALESCE(GROUP_CONCAT(entry, ','), '')
		 FROM (
			 SELECT id || ':' || COALESCE(type, '') || ':' || COALESCE(library_type, '') || ':' ||
			        COALESCE(original_title_override, 0) || ':' || COALESCE(updated_at, '') AS entry
			 FROM libraries
			 ORDER BY id
		 )`,
	).Scan(&librariesState); err != nil {
		return "", err
	}

	allowedLibrariesState := "master"
	if !isMaster {
		if err := db.QueryRow(
			`SELECT COALESCE(GROUP_CONCAT(library_id, ','), '')
			 FROM (SELECT library_id FROM user_libraries WHERE user_id = ? ORDER BY library_id)`,
			userID,
		).Scan(&allowedLibrariesState); err != nil {
			return "", err
		}
	}

	var bookmarkCount int
	var maxBookmarkCreated string
	if err := db.QueryRow(
		`SELECT COUNT(*), COALESCE(MAX(created_at), '') FROM user_bookmarks WHERE user_id = ?`,
		userID,
	).Scan(&bookmarkCount, &maxBookmarkCreated); err != nil {
		return "", err
	}

	var progressCount int
	var maxProgressUpdated string
	if err := db.QueryRow(
		`SELECT COUNT(*), COALESCE(MAX(updated_at), '') FROM reading_progress WHERE user_id = ?`,
		userID,
	).Scan(&progressCount, &maxProgressUpdated); err != nil {
		return "", err
	}

	var volCompCount, chapCompCount int
	var maxVolComp, maxChapComp string
	if err := db.QueryRow(
		`SELECT COUNT(*), COALESCE(MAX(completed_at), '') FROM volume_completions WHERE user_id = ?`,
		userID,
	).Scan(&volCompCount, &maxVolComp); err != nil {
		return "", err
	}
	if err := db.QueryRow(
		`SELECT COUNT(*), COALESCE(MAX(completed_at), '') FROM chapter_completions WHERE user_id = ?`,
		userID,
	).Scan(&chapCompCount, &maxChapComp); err != nil {
		return "", err
	}

	raw := fmt.Sprintf(
		"v2|%s|%s|%s|%s|%s|%s|%d|%s|%d|%s|%d|%s|%d|%s",
		library.ID,
		library.Type,
		seriesRevision,
		originalTitleLocale,
		librariesState,
		allowedLibrariesState,
		bookmarkCount,
		maxBookmarkCreated,
		progressCount,
		maxProgressUpdated,
		volCompCount,
		maxVolComp,
		chapCompCount,
		maxChapComp,
	)
	sum := sha256.Sum256([]byte(raw))
	return `"` + hex.EncodeToString(sum[:12]) + `"`, nil
}

func (r *SeriesRepository) findByLibraryID(db database.Queryer, libraryID string, userID string, withDescriptions bool) ([]model.Series, error) {
	db = database.GetQueryer(db)
	descriptionColumns := "sm.description, sm.description_translated"
	if !withDescriptions {
		descriptionColumns = "NULL, NULL"
	}
	rows, err := db.Query(
		`SELECT s.id, s.library_id, s.title, s.path, s.thumbnail_path, s.extension, s.created_at, s.updated_at, s.last_content_updated_at, s.thumbnail_version,
		        `+descriptionColumns+`, (ub.series_id IS NOT NULL) AS is_bookmarked, sm.status, sm.authors, sm.tags, sm.publication_year,
				sm.original_title, sm.original_titles, sm.publisher, sm.published_at, sm.isbn,
				l.library_type
		 FROM series s
		 JOIN libraries l ON s.library_id = l.id
		 LEFT JOIN series_metadata sm ON s.id = sm.series_id
		 LEFT JOIN user_bookmarks ub ON s.id = ub.series_id AND ub.user_id = ?
		 WHERE s.library_id = ? ORDER BY s.title`,
		userID, libraryID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var seriesList []model.Series
	for rows.Next() {
		var s model.Series
		var m model.SeriesMetadata
		var thumbnail, ext sql.NullString
		var lastContentUpdatedAt sql.NullTime
		var desc, descTranslated, status, authors, tags, pubYear, originalTitle, originalTitles, publisher, publishedAt, isbn sql.NullString
		var isBookmarked sql.NullBool
		var libraryType sql.NullString

		err := rows.Scan(
			&s.ID, &s.LibraryID, &s.Title, &s.Path, &thumbnail, &ext, &s.CreatedAt, &s.UpdatedAt, &lastContentUpdatedAt, &s.ThumbnailVersion,
			&desc, &descTranslated, &isBookmarked, &status, &authors, &tags, &pubYear, &originalTitle, &originalTitles, &publisher, &publishedAt, &isbn,
			&libraryType,
		)
		if err != nil {
			return nil, err
		}

		if thumbnail.Valid {
			s.ThumbnailPath = &thumbnail.String
		}
		if ext.Valid {
			s.Extension = ext.String
		}
		s.LibraryType = normalizeLibraryType(libraryType)
		if lastContentUpdatedAt.Valid {
			s.LastContentUpdatedAt = lastContentUpdatedAt.Time
		} else {
			s.LastContentUpdatedAt = s.UpdatedAt
		}

		m.SeriesID = s.ID
		if desc.Valid {
			s.Description = desc.String
			m.Description = desc.String
		}
		if descTranslated.Valid {
			m.DescriptionTranslated = descTranslated.String
		}
		if isBookmarked.Valid {
			s.IsBookmarked = isBookmarked.Bool
			m.IsBookmarked = isBookmarked.Bool
		}
		if status.Valid {
			m.Status = status.String
		}
		if authors.Valid {
			m.Authors = authors.String
		}
		if tags.Valid {
			m.Tags = tags.String
		}
		if pubYear.Valid {
			m.PublicationYear = pubYear.String
		}
		if originalTitle.Valid {
			m.OriginalTitle = originalTitle.String
		}
		if originalTitles.Valid {
			m.OriginalTitles = originalTitles.String
		}
		if publisher.Valid {
			m.Publisher = publisher.String
		}
		if publishedAt.Valid {
			m.PublishedAt = publishedAt.String
		}
		if isbn.Valid {
			m.ISBN = isbn.String
		}
		s.Metadata = &m

		seriesList = append(seriesList, s)
	}
	return seriesList, nil
}

// FindBookmarked 북마크된(좋아요) 특정 사용자의 시리즈 목록 조회
// isMaster가 아니면 접근할 수 있는 라이브러리의 시리즈만 돌려준다.
func (r *SeriesRepository) FindBookmarked(db database.Queryer, userID string, isMaster bool) ([]model.Series, error) {
	db = database.GetQueryer(db)
	rows, err := db.Query(
		`SELECT s.id, s.library_id, s.title, s.path, s.thumbnail_path, s.extension, s.created_at, s.updated_at, s.last_content_updated_at, s.thumbnail_version,
		        sm.description, sm.description_translated, 1 AS is_bookmarked, sm.status, sm.authors, sm.tags, sm.publication_year,
				sm.original_title, sm.original_titles, sm.publisher, sm.published_at, sm.isbn,
				l.library_type
		 FROM series s
		 JOIN libraries l ON s.library_id = l.id
		 JOIN user_bookmarks ub ON s.id = ub.series_id
		 LEFT JOIN series_metadata sm ON s.id = sm.series_id
		 WHERE ub.user_id = ?
		   AND (? OR s.library_id IN (SELECT library_id FROM user_libraries WHERE user_id = ?))
		 ORDER BY s.title`,
		userID, isMaster, userID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var seriesList []model.Series
	for rows.Next() {
		var s model.Series
		var m model.SeriesMetadata
		var thumbnail, ext sql.NullString
		var lastContentUpdatedAt sql.NullTime
		var desc, descTranslated, status, authors, tags, pubYear, originalTitle, originalTitles, publisher, publishedAt, isbn sql.NullString
		var isBookmarked sql.NullBool
		var libraryType sql.NullString

		err := rows.Scan(
			&s.ID, &s.LibraryID, &s.Title, &s.Path, &thumbnail, &ext, &s.CreatedAt, &s.UpdatedAt, &lastContentUpdatedAt, &s.ThumbnailVersion,
			&desc, &descTranslated, &isBookmarked, &status, &authors, &tags, &pubYear, &originalTitle, &originalTitles, &publisher, &publishedAt, &isbn,
			&libraryType,
		)
		if err != nil {
			return nil, err
		}

		if thumbnail.Valid {
			s.ThumbnailPath = &thumbnail.String
		}
		if ext.Valid {
			s.Extension = ext.String
		}
		s.LibraryType = normalizeLibraryType(libraryType)
		if lastContentUpdatedAt.Valid {
			s.LastContentUpdatedAt = lastContentUpdatedAt.Time
		} else {
			s.LastContentUpdatedAt = s.UpdatedAt
		}

		m.SeriesID = s.ID
		if desc.Valid {
			s.Description = desc.String
			m.Description = desc.String
		}
		if descTranslated.Valid {
			m.DescriptionTranslated = descTranslated.String
		}
		if isBookmarked.Valid {
			s.IsBookmarked = isBookmarked.Bool
			m.IsBookmarked = isBookmarked.Bool
		}
		if status.Valid {
			m.Status = status.String
		}
		if authors.Valid {
			m.Authors = authors.String
		}
		if tags.Valid {
			m.Tags = tags.String
		}
		if pubYear.Valid {
			m.PublicationYear = pubYear.String
		}
		if originalTitle.Valid {
			m.OriginalTitle = originalTitle.String
		}
		if originalTitles.Valid {
			m.OriginalTitles = originalTitles.String
		}
		if publisher.Valid {
			m.Publisher = publisher.String
		}
		if publishedAt.Valid {
			m.PublishedAt = publishedAt.String
		}
		if isbn.Valid {
			m.ISBN = isbn.String
		}
		s.Metadata = &m

		seriesList = append(seriesList, s)
	}
	return seriesList, nil
}

// FindByID ID로 시리즈 상세 조회 (사용자별 북마크 정보 포함)
func (r *SeriesRepository) FindByID(db database.Queryer, id string, userID string) (*model.Series, error) {
	db = database.GetQueryer(db)
	var s model.Series
	var m model.SeriesMetadata
	var thumbnail, ext sql.NullString
	var desc, descTranslated, status, authors, tags, pubYear, originalTitle, originalTitles, publisher, publishedAt, isbn sql.NullString
	var isBookmarked sql.NullBool
	var lastContentUpdatedAt sql.NullTime

	var libraryType sql.NullString
	err := db.QueryRow(
		`SELECT s.id, s.library_id, s.title, s.path, s.thumbnail_path, s.extension, s.created_at, s.updated_at, s.last_content_updated_at,
		        sm.description, sm.description_translated, (ub.series_id IS NOT NULL) AS is_bookmarked, sm.status, sm.authors, sm.tags, sm.publication_year,
				sm.original_title, sm.original_titles, sm.publisher, sm.published_at, sm.isbn,
				l.library_type, s.thumbnail_version
		 FROM series s
		 JOIN libraries l ON s.library_id = l.id
		 LEFT JOIN series_metadata sm ON s.id = sm.series_id
		 LEFT JOIN user_bookmarks ub ON s.id = ub.series_id AND ub.user_id = ?
		 WHERE s.id = ?`,
		userID, id,
	).Scan(
		&s.ID, &s.LibraryID, &s.Title, &s.Path, &thumbnail, &ext, &s.CreatedAt, &s.UpdatedAt, &lastContentUpdatedAt,
		&desc, &descTranslated, &isBookmarked, &status, &authors, &tags, &pubYear, &originalTitle, &originalTitles, &publisher, &publishedAt, &isbn,
		&libraryType, &s.ThumbnailVersion,
	)

	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	if thumbnail.Valid {
		s.ThumbnailPath = &thumbnail.String
	}
	if ext.Valid {
		s.Extension = ext.String
	}
	s.LibraryType = normalizeLibraryType(libraryType)
	if lastContentUpdatedAt.Valid {
		s.LastContentUpdatedAt = lastContentUpdatedAt.Time
	} else {
		s.LastContentUpdatedAt = s.UpdatedAt
	}

	m.SeriesID = s.ID
	if desc.Valid {
		s.Description = desc.String
		m.Description = desc.String
	}
	if descTranslated.Valid {
		m.DescriptionTranslated = descTranslated.String
	}
	if isBookmarked.Valid {
		s.IsBookmarked = isBookmarked.Bool
		m.IsBookmarked = isBookmarked.Bool
	}
	if status.Valid {
		m.Status = status.String
	}
	if authors.Valid {
		m.Authors = authors.String
	}
	if tags.Valid {
		m.Tags = tags.String
	}
	if pubYear.Valid {
		m.PublicationYear = pubYear.String
	}
	if originalTitle.Valid {
		m.OriginalTitle = originalTitle.String
	}
	if originalTitles.Valid {
		m.OriginalTitles = originalTitles.String
	}
	if publisher.Valid {
		m.Publisher = publisher.String
	}
	if publishedAt.Valid {
		m.PublishedAt = publishedAt.String
	}
	if isbn.Valid {
		m.ISBN = isbn.String
	}
	s.Metadata = &m

	return &s, nil
}

// FindByPath 경로로 시리즈 상세 조회 (사용자별 북마크 정보 포함)
func (r *SeriesRepository) FindByPath(db database.Queryer, path string, userID string) (*model.Series, error) {
	db = database.GetQueryer(db)
	var s model.Series
	var m model.SeriesMetadata
	var thumbnail, ext sql.NullString
	var desc, descTranslated, status, authors, tags, pubYear, originalTitle, originalTitles, publisher, publishedAt, isbn sql.NullString
	var isBookmarked sql.NullBool
	var lastContentUpdatedAt sql.NullTime
	var libraryType sql.NullString

	err := db.QueryRow(
		`SELECT s.id, s.library_id, s.title, s.path, s.thumbnail_path, s.extension, s.created_at, s.updated_at, s.last_content_updated_at,
		        sm.description, sm.description_translated, (ub.series_id IS NOT NULL) AS is_bookmarked, sm.status, sm.authors, sm.tags, sm.publication_year,
				sm.original_title, sm.original_titles, sm.publisher, sm.published_at, sm.isbn,
				l.library_type
		 FROM series s
		 JOIN libraries l ON s.library_id = l.id
		 LEFT JOIN series_metadata sm ON s.id = sm.series_id
		 LEFT JOIN user_bookmarks ub ON s.id = ub.series_id AND ub.user_id = ?
		 WHERE s.path = ?`,
		userID, path,
	).Scan(
		&s.ID, &s.LibraryID, &s.Title, &s.Path, &thumbnail, &ext, &s.CreatedAt, &s.UpdatedAt, &lastContentUpdatedAt,
		&desc, &descTranslated, &isBookmarked, &status, &authors, &tags, &pubYear, &originalTitle, &originalTitles, &publisher, &publishedAt, &isbn,
		&libraryType,
	)

	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	if thumbnail.Valid {
		s.ThumbnailPath = &thumbnail.String
	}
	if ext.Valid {
		s.Extension = ext.String
	}
	s.LibraryType = normalizeLibraryType(libraryType)
	if lastContentUpdatedAt.Valid {
		s.LastContentUpdatedAt = lastContentUpdatedAt.Time
	} else {
		s.LastContentUpdatedAt = s.UpdatedAt
	}

	m.SeriesID = s.ID
	if desc.Valid {
		s.Description = desc.String
		m.Description = desc.String
	}
	if descTranslated.Valid {
		m.DescriptionTranslated = descTranslated.String
	}
	if isBookmarked.Valid {
		s.IsBookmarked = isBookmarked.Bool
		m.IsBookmarked = isBookmarked.Bool
	}
	if status.Valid {
		m.Status = status.String
	}
	if authors.Valid {
		m.Authors = authors.String
	}
	if tags.Valid {
		m.Tags = tags.String
	}
	if pubYear.Valid {
		m.PublicationYear = pubYear.String
	}
	if originalTitle.Valid {
		m.OriginalTitle = originalTitle.String
	}
	if originalTitles.Valid {
		m.OriginalTitles = originalTitles.String
	}
	if publisher.Valid {
		m.Publisher = publisher.String
	}
	if publishedAt.Valid {
		m.PublishedAt = publishedAt.String
	}
	if isbn.Valid {
		m.ISBN = isbn.String
	}
	s.Metadata = &m

	return &s, nil
}

// DeleteByLibraryID 라이브러리 ID로 모든 시리즈 삭제
func (r *SeriesRepository) DeleteByLibraryID(db database.Queryer, libraryID string) error {
	db = database.GetQueryer(db)
	_, err := db.Exec(`DELETE FROM series WHERE library_id = ?`, libraryID)
	return err
}

// Delete ID로 시리즈 삭제
func (r *SeriesRepository) Delete(db database.Queryer, id string) error {
	db = database.GetQueryer(db)
	_, err := db.Exec(`DELETE FROM series WHERE id = ?`, id)
	return err
}

// Update 시리즈 정보 업데이트
func (r *SeriesRepository) Update(db database.Queryer, series *model.Series) error {
	db = database.GetQueryer(db)
	return r.updateSeries(db, series, true, false)
}

// UpdateThumbnail records an official cover replacement. If the file path is
// reused, bump the DB cache key explicitly; a changed path bumps via trigger.
func (r *SeriesRepository) UpdateThumbnail(db database.Queryer, series *model.Series) error {
	db = database.GetQueryer(db)
	return r.updateSeries(db, series, true, true)
}

// UpdatePreservingUpdatedAt updates series fields without modifying updated_at.
func (r *SeriesRepository) UpdatePreservingUpdatedAt(db database.Queryer, series *model.Series) error {
	db = database.GetQueryer(db)
	return r.updateSeries(db, series, false, false)
}

// UpdatePreservingUpdatedAtWithThumbnail records a metadata cover replacement
// without changing the series content timestamp.
func (r *SeriesRepository) UpdatePreservingUpdatedAtWithThumbnail(db database.Queryer, series *model.Series) error {
	db = database.GetQueryer(db)
	return r.updateSeries(db, series, false, true)
}

func (r *SeriesRepository) updateSeries(db database.Queryer, series *model.Series, updateTimestamp, replaceThumbnail bool) error {
	var (
		err error
	)
	versionClause := ""
	args := []any{series.Title, series.Path, series.ThumbnailPath, series.Extension}
	if updateTimestamp {
		args = append(args, series.UpdatedAt)
	}
	if replaceThumbnail {
		// SET reads the old path. The trigger handles a changed path; this
		// explicitly bumps only when replacement keeps the same path.
		versionClause = ", thumbnail_version = thumbnail_version + CASE WHEN thumbnail_path IS ? THEN 1 ELSE 0 END"
		args = append(args, series.ThumbnailPath)
	}
	args = append(args, series.ID)
	if updateTimestamp {
		_, err = db.Exec(`UPDATE series SET title = ?, path = ?, thumbnail_path = ?, extension = ?, updated_at = ?`+versionClause+` WHERE id = ?`, args...)
	} else {
		_, err = db.Exec(`UPDATE series SET title = ?, path = ?, thumbnail_path = ?, extension = ?`+versionClause+` WHERE id = ?`, args...)
	}
	if err != nil {
		return err
	}

	if replaceThumbnail {
		// AFTER triggers may increment the version on a changed path.
		if scanErr := db.QueryRow(`SELECT thumbnail_version FROM series WHERE id = ?`, series.ID).Scan(&series.ThumbnailVersion); scanErr != nil {
			return scanErr
		}
	}

	if series.Metadata == nil {
		return nil
	}

	_, err = db.Exec(
		`UPDATE series_metadata
		 SET description = ?, description_translated = ?, is_bookmarked = ?, status = ?, authors = ?, tags = ?, publication_year = ?,
		     original_title = ?, original_titles = ?, publisher = ?, published_at = ?, isbn = ?
		 WHERE series_id = ?`,
		series.Description, series.Metadata.DescriptionTranslated, series.IsBookmarked, series.Metadata.Status, series.Metadata.Authors, series.Metadata.Tags, series.Metadata.PublicationYear,
		series.Metadata.OriginalTitle, series.Metadata.OriginalTitles, series.Metadata.Publisher, series.Metadata.PublishedAt, series.Metadata.ISBN, series.ID,
	)
	return err
}

// UpdateBookmark 사용자별 시리즈 북마크 상태 업데이트
func (r *SeriesRepository) UpdateBookmark(db database.Queryer, userID, seriesID string, isBookmarked bool) error {
	db = database.GetQueryer(db)
	var query string
	if isBookmarked {
		query = `INSERT OR IGNORE INTO user_bookmarks (user_id, series_id) VALUES (?, ?)`
	} else {
		query = `DELETE FROM user_bookmarks WHERE user_id = ? AND series_id = ?`
	}
	_, err := db.Exec(query, userID, seriesID)
	return err
}

// UpdateUpdatedAt 시리즈의 업데이트 시간 수정
func (r *SeriesRepository) UpdateUpdatedAt(db database.Queryer, id string, updatedAt time.Time) error {
	db = database.GetQueryer(db)
	_, err := db.Exec(`UPDATE series SET updated_at = ? WHERE id = ?`, updatedAt, id)
	return err
}

func (r *SeriesRepository) UpdateDescriptionTranslated(db database.Queryer, seriesID string, translated string) error {
	db = database.GetQueryer(db)
	_, err := db.Exec(
		`UPDATE series_metadata
		 SET description_translated = ?
		 WHERE series_id = ?`,
		translated, seriesID,
	)
	return err
}

func (r *SeriesRepository) ResetMetadataByLibrary(db database.Queryer, libraryID string) (int64, error) {
	db = database.GetQueryer(db)
	var targetCount int64
	if err := db.QueryRow(`SELECT COUNT(*) FROM series WHERE library_id = ?`, libraryID).Scan(&targetCount); err != nil {
		return 0, err
	}

	_, err := db.Exec(
		`UPDATE series_metadata
			 SET description = '',
			     description_translated = '',
			     status = 'ONGOING',
		     authors = '',
		     tags = '',
		     publication_year = '',
		     original_title = '',
		     original_titles = '',
		     publisher = '',
		     published_at = '',
		     isbn = ''
		 WHERE series_id IN (SELECT id FROM series WHERE library_id = ?)`,
		libraryID,
	)
	if err != nil {
		return 0, err
	}
	_, err = db.Exec(
		`UPDATE series
		 SET thumbnail_path = NULL, updated_at = ?
		 WHERE library_id = ?`,
		time.Now(), libraryID,
	)
	if err != nil {
		return 0, err
	}
	return targetCount, nil
}

func (r *SeriesRepository) FindUntranslatedSeriesForTranslation(db database.Queryer) ([]TranslationTarget, error) {
	db = database.GetQueryer(db)
	rows, err := db.Query(
		`SELECT s.id, sm.description, sm.description_translated
		 FROM series s
		 JOIN series_metadata sm ON s.id = sm.series_id
		 WHERE TRIM(COALESCE(sm.description, '')) != ''
		   AND COALESCE(sm.description_translated, '') = ''
		 ORDER BY s.id`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var targets []TranslationTarget
	for rows.Next() {
		var target TranslationTarget
		if err := rows.Scan(&target.ID, &target.Description, &target.DescriptionTranslated); err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return targets, nil
}

func (r *SeriesRepository) ResetMetadataBySeriesID(db database.Queryer, seriesID string) error {
	db = database.GetQueryer(db)
	if _, err := db.Exec(
		`UPDATE series_metadata
			 SET description = '',
			     description_translated = '',
			     status = 'ONGOING',
		     authors = '',
		     tags = '',
		     publication_year = '',
		     original_title = '',
		     original_titles = '',
		     publisher = '',
		     published_at = '',
		     isbn = ''
		 WHERE series_id = ?`,
		seriesID,
	); err != nil {
		return err
	}
	_, err := db.Exec(
		`UPDATE series
		 SET thumbnail_path = NULL, updated_at = ?
		 WHERE id = ?`,
		time.Now(), seriesID,
	)
	return err
}

// FindCoverPage reads one snapshot and schedules a best-effort cache fill on a miss.
func (r *SeriesRepository) FindCoverPage(seriesID string) (*model.Page, error) {
	db := database.DB
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var page model.Page
	err = tx.QueryRow(`SELECT p.id, p.chapter_id, p.page_number, p.path, p.width, p.height
		FROM series s JOIN pages p ON p.id = s.cover_page_id WHERE s.id = ?`, seriesID).
		Scan(&page.ID, &page.ChapterID, &page.PageNumber, &page.Path, &page.Width, &page.Height)
	if err == nil {
		return &page, nil
	}
	if err != sql.ErrNoRows {
		return nil, err
	}
	id, err := r.GetFirstPageID(tx, seriesID)
	if err != nil {
		return nil, err
	}
	found, err := NewPageRepository().FindByID(tx, id)
	if err != nil {
		return nil, err
	}
	if coverPageWriter.TryLock() {
		go func() {
			defer coverPageWriter.Unlock()
			// Recompute under the write lock in case a scan changed page order after our read.
			_, _ = db.Exec(`UPDATE series SET cover_page_id = `+firstPageIDExpr+`
				WHERE id = ?1 AND (cover_page_id IS NULL OR NOT EXISTS (
					SELECT 1 FROM pages WHERE id = series.cover_page_id))`, seriesID)
		}()
	}
	return found, nil
}

// 최소 권 번호에서 페이지를 찾으면 뒤 권의 페이지는 정렬할 필요가 없다.
const firstPageIDExpr = `COALESCE((
	SELECT p.id FROM pages p
	WHERE p.chapter_id = (
		SELECT c.id FROM volumes v
		JOIN chapters c ON c.volume_id = v.id
		WHERE v.series_id = ?1
		  AND v.volume_number = (SELECT MIN(volume_number) FROM volumes WHERE series_id = ?1)
		  AND EXISTS (SELECT 1 FROM pages p2 WHERE p2.chapter_id = c.id)
		ORDER BY c.chapter_number, v.id, c.id LIMIT 1
	)
	ORDER BY p.page_number, p.id LIMIT 1
), (
	SELECT p.id
	FROM pages p
	JOIN chapters c ON p.chapter_id = c.id
	JOIN volumes v ON c.volume_id = v.id
	WHERE v.series_id = ?1
	ORDER BY v.volume_number, c.chapter_number, v.id, c.id, p.page_number, p.id
	LIMIT 1
))`

// GetFirstPageID 시리즈의 첫 번째 페이지 ID 조회 (썸네일용)
// 같은 권·화 번호가 겹칠 때도 GetFirstPageIDsBatch와 같은 페이지를 고르도록 ID로 동순위를 정한다.
func (r *SeriesRepository) GetFirstPageID(db database.Queryer, seriesID string) (string, error) {
	db = database.GetQueryer(db)
	var pageID sql.NullString
	if err := db.QueryRow(`SELECT `+firstPageIDExpr, seriesID).Scan(&pageID); err != nil {
		return "", err
	}
	if !pageID.Valid {
		return "", sql.ErrNoRows
	}
	return pageID.String, nil
}

// GetTotalPages 시리즈의 전체 페이지 수 조회
// page_count > 0인 챕터: 실제 page_count
// page_count <= 0 이면서 total_positions > 0인 챕터(예: EPUB): total_positions 반영
func (r *SeriesRepository) GetTotalPages(db database.Queryer, seriesID string) (int, error) {
	db = database.GetQueryer(db)
	var totalPages float64
	err := db.QueryRow(
		`SELECT COALESCE(SUM(
			CASE 
				WHEN c.page_count > 0 THEN c.page_count 
				WHEN c.page_count <= 0 AND c.total_positions > 0 THEN c.total_positions
				ELSE 0 
			END), 0)
		 FROM chapters c
		 JOIN volumes v ON c.volume_id = v.id
		 WHERE v.series_id = ?`,
		seriesID,
	).Scan(&totalPages)
	if err != nil {
		return 0, err
	}
	if totalPages < 0 {
		return 0, nil
	}
	return int(math.Round(totalPages)), nil
}

// GetReadPages 사용자가 시리즈에서 읽은 총 페이지 수 조회
// 1. 시리즈 내 모든 완독된 챕터들의 페이지 수 합산
// 2. 시리즈 내 모든 진행 중인(완독되지 않은) 챕터들의 현재 페이지 합산
// 3. EPUB 등 page_count=0인 챕터는 progress_percent 기반 가상 페이지(100 스케일) 사용
func (r *SeriesRepository) GetReadPages(db database.Queryer, userID, seriesID string) (int, error) {
	db = database.GetQueryer(db)

	// 1. 완독된 챕터들의 페이지 수 합계
	// page_count > 0인 챕터: 실제 page_count 사용
	// page_count <= 0인 챕터(EPUB 등): total_positions 사용
	var completedPages float64
	err := db.QueryRow(
		`SELECT COALESCE(SUM(
			CASE 
				WHEN c.page_count > 0 THEN c.page_count 
				WHEN c.page_count <= 0 AND c.total_positions > 0 THEN c.total_positions
				ELSE 0 
			END), 0)
		 FROM chapter_completions cc
		 JOIN chapters c ON cc.chapter_id = c.id
		 JOIN volumes v ON c.volume_id = v.id
		 WHERE cc.user_id = ? AND v.series_id = ?`,
		userID, seriesID,
	).Scan(&completedPages)
	if err != nil {
		return 0, err
	}

	// 2. 진행 중인(완독되지 않은) 챕터들의 현재 페이지 합계
	// page_count > 0인 챕터: current_page 사용
	// page_count <= 0인 챕터(EPUB 등): progress_percent를 100 스케일로 변환 (예: 50% → 50)
	var progressPages float64
	err = db.QueryRow(
		`SELECT COALESCE(SUM(
			CASE 
				WHEN c.page_count > 0 THEN rp.current_page
				WHEN c.page_count <= 0 AND c.total_positions > 0 THEN rp.current_page
				WHEN c.has_audio = 1 THEN 0
				ELSE rp.progress_percent
			END
		), 0)
		 FROM reading_progress rp
		 JOIN chapters c ON rp.chapter_id = c.id
		 WHERE rp.user_id = ? AND rp.series_id = ?
		 AND rp.chapter_id NOT IN (
			 SELECT chapter_id FROM chapter_completions WHERE user_id = ?
		 )`,
		userID, seriesID, userID,
	).Scan(&progressPages)
	if err != nil {
		return 0, err
	}

	totalRead := completedPages + progressPages
	if totalRead < 0 {
		return 0, nil
	}
	return int(math.Round(totalRead)), nil
}

// GetTotalProgressUnits 시리즈 진행률 표시용 총량(용량 기반 단위) 조회
// - page_count > 0: page_count 사용 (ZIP/PDF/일반 TXT 등 고정 파일 단위)
// - 그 외 total_positions > 0: total_positions 사용 (EPUB 등 가상 위치 단위)
func (r *SeriesRepository) GetTotalProgressUnits(db database.Queryer, seriesID string) (int, error) {
	db = database.GetQueryer(db)
	var total float64
	err := db.QueryRow(
		`SELECT COALESCE(SUM(
			CASE
				WHEN c.duration > 0 THEN c.duration
				WHEN c.page_count > 0 THEN c.page_count
				WHEN c.total_positions > 0 THEN c.total_positions
				ELSE 0
			END
		), 0)
		FROM chapters c
		JOIN volumes v ON c.volume_id = v.id
		WHERE v.series_id = ?`,
		seriesID,
	).Scan(&total)
	if err != nil {
		return 0, err
	}
	if math.IsNaN(total) || math.IsInf(total, 0) || total < 0 {
		return 0, nil
	}
	return int(math.Round(total)), nil
}

// SeriesReadProgress 시리즈에서 읽은 분량.
// Units는 용량(페이지·위치·재생 시간) 가중 합계로 GetTotalProgressUnits와 짝을 이루고,
// Chapters는 챕터마다 같은 비중(완독 1, 읽는 중이면 진행 비율)으로 더한 값이라 챕터 수와 짝을 이룬다.
type SeriesReadProgress struct {
	Units    int
	Chapters float64
}

// GetReadProgress 시리즈 진행률 표시용 완료량 조회
// - 완독 챕터: 해당 챕터 총량을 100% 반영
// - 미완독 챕터: EPUB/CFI는 progress_percent, 일반 파일은 current_page/total_pages 비율만큼 반영
func (r *SeriesRepository) GetReadProgress(db database.Queryer, userID, seriesID string) (SeriesReadProgress, error) {
	db = database.GetQueryer(db)
	var read, chapters float64
	err := db.QueryRow(
		`WITH chapter_units AS (
			SELECT
				c.id AS chapter_id,
				c.has_audio AS has_audio,
				CASE
					WHEN c.duration > 0 THEN c.duration
					WHEN c.page_count > 0 THEN c.page_count
					WHEN c.total_positions > 0 THEN c.total_positions
					ELSE 0
				END AS unit_total
			FROM chapters c
			JOIN volumes v ON c.volume_id = v.id
			WHERE v.series_id = ?
		),
		completed_units AS (
			SELECT COALESCE(SUM(cu.unit_total), 0) AS value, COUNT(*) AS chapters
			FROM chapter_units cu
			JOIN chapter_completions cc ON cc.chapter_id = cu.chapter_id
			WHERE cc.user_id = ?
		),
		inprogress_ratios AS (
			SELECT cu.unit_total AS unit_total,
				CASE
					WHEN cu.has_audio = 1 AND COALESCE(NULLIF(rp.duration, 0), cu.unit_total) > 0 THEN
						MIN(1.0, MAX(0.0, COALESCE(rp.current_time, 0.0) / COALESCE(NULLIF(rp.duration, 0), cu.unit_total)))
					WHEN rp.current_cfi IS NOT NULL AND rp.current_cfi <> '' THEN MIN(1.0, MAX(0.0, rp.progress_percent / 100.0))
					WHEN rp.total_pages > 0 THEN MIN(1.0, MAX(0.0, CAST(rp.current_page AS REAL) / CAST(rp.total_pages AS REAL)))
					ELSE MIN(1.0, MAX(0.0, rp.progress_percent / 100.0))
				END AS ratio
			FROM chapter_units cu
			JOIN reading_progress rp ON rp.chapter_id = cu.chapter_id
			LEFT JOIN chapter_completions cc ON cc.chapter_id = cu.chapter_id AND cc.user_id = rp.user_id
			WHERE rp.user_id = ?
			  AND rp.series_id = ?
			  AND cc.chapter_id IS NULL
		),
		inprogress_units AS (
			SELECT COALESCE(SUM(unit_total * ratio), 0) AS value, COALESCE(SUM(ratio), 0) AS chapters
			FROM inprogress_ratios
		)
		SELECT completed_units.value + inprogress_units.value,
			completed_units.chapters + inprogress_units.chapters
		FROM completed_units, inprogress_units`,
		seriesID, userID, userID, seriesID,
	).Scan(&read, &chapters)
	if err != nil {
		return SeriesReadProgress{}, err
	}
	if read < 0 {
		read = 0
	}
	result := SeriesReadProgress{Units: int(math.Round(read))}
	if chapters > 0 && !math.IsNaN(chapters) && !math.IsInf(chapters, 0) {
		result.Chapters = chapters
	}
	return result, nil
}

// Search 검색어로 시리즈 조회
func (r *SeriesRepository) Search(db database.Queryer, query string, userID string, allowedLibraryIDs []string, isMaster bool) ([]model.Series, error) {
	db = database.GetQueryer(db)

	// 띄어쓰기 및 특수문자 무시 검색을 위해 검색어 전처리
	var sb strings.Builder
	for _, char := range query {
		if char != ' ' && char != '-' && char != '_' {
			// 입력된 검색어의 %, _ 문자는 이스케이프 처리
			if char == '%' || char == '_' {
				sb.WriteRune('\\')
			}
			sb.WriteRune(char)
		}
	}
	// ESCAPE '\' 구문은 SQLite에서 기본값이 아닐 수 있으므로 쿼리에 명시하거나 기본 동작 확인 필요
	// 여기서는 표준적인 방식(%와 _ 이스케이프)을 적용
	searchPattern := "%" + sb.String() + "%"

	// SQLite에서 공백, 하이픈, 언더바를 모두 제거하고 비교 (중첩 REPLACE)
	sqlStr := `SELECT s.id, s.library_id, s.title, s.path, s.thumbnail_path, s.extension, s.created_at, s.updated_at, s.last_content_updated_at, s.thumbnail_version,
		        sm.description, (ub.series_id IS NOT NULL) AS is_bookmarked, sm.status, sm.authors, sm.tags, sm.publication_year,
				sm.original_title, sm.original_titles, sm.publisher, sm.published_at, sm.isbn
		 FROM series s
		 LEFT JOIN series_metadata sm ON s.id = sm.series_id
		 LEFT JOIN user_bookmarks ub ON s.id = ub.series_id AND ub.user_id = ?
		 WHERE (REPLACE(REPLACE(REPLACE(s.title, ' ', ''), '-', ''), '_', '') LIKE ? ESCAPE '\'
		    OR REPLACE(REPLACE(REPLACE(sm.description, ' ', ''), '-', ''), '_', '') LIKE ? ESCAPE '\'
		    OR REPLACE(REPLACE(REPLACE(sm.authors, ' ', ''), '-', ''), '_', '') LIKE ? ESCAPE '\'
		    OR REPLACE(REPLACE(REPLACE(sm.tags, ' ', ''), '-', ''), '_', '') LIKE ? ESCAPE '\')`

	args := []interface{}{userID}
	args = append(args, searchPattern, searchPattern, searchPattern, searchPattern)

	if !isMaster {
		// SYSTEM 라이브러리는 항상 접근 가능하다고 가정하거나, 명시적으로 포함해야 함
		// 여기서는 권한이 부여된 라이브러리만 검색하도록 함
		if len(allowedLibraryIDs) == 0 {
			// 권한이 하나도 없음 (SYSTEM 라이브러리가 없는 경우를 위해 보수적으로 처리)
			return []model.Series{}, nil
		}
		sqlStr += " AND (s.library_id IN ("
		for i, id := range allowedLibraryIDs {
			if i > 0 {
				sqlStr += ", "
			}
			sqlStr += "?"
			args = append(args, id)
		}
		sqlStr += ") OR s.library_id IN (SELECT id FROM libraries WHERE type = 'SYSTEM'))"
	}

	sqlStr += " ORDER BY s.title LIMIT 100"

	rows, err := db.Query(sqlStr, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var seriesList []model.Series
	for rows.Next() {
		var s model.Series
		var m model.SeriesMetadata
		var thumbnail, ext sql.NullString
		var lastContentUpdatedAt sql.NullTime
		var desc, status, authors, tags, pubYear, originalTitle, originalTitles, publisher, publishedAt, isbn sql.NullString
		var isBookmarked sql.NullBool

		err := rows.Scan(
			&s.ID, &s.LibraryID, &s.Title, &s.Path, &thumbnail, &ext, &s.CreatedAt, &s.UpdatedAt, &lastContentUpdatedAt, &s.ThumbnailVersion,
			&desc, &isBookmarked, &status, &authors, &tags, &pubYear, &originalTitle, &originalTitles, &publisher, &publishedAt, &isbn,
		)
		if err != nil {
			return nil, err
		}

		if thumbnail.Valid {
			s.ThumbnailPath = &thumbnail.String
		}
		if ext.Valid {
			s.Extension = ext.String
		}
		if lastContentUpdatedAt.Valid {
			s.LastContentUpdatedAt = lastContentUpdatedAt.Time
		} else {
			s.LastContentUpdatedAt = s.UpdatedAt
		}

		m.SeriesID = s.ID
		if desc.Valid {
			s.Description = desc.String
			m.Description = desc.String
		}
		if isBookmarked.Valid {
			s.IsBookmarked = isBookmarked.Bool
			m.IsBookmarked = isBookmarked.Bool
		}
		if status.Valid {
			m.Status = status.String
		}
		if authors.Valid {
			m.Authors = authors.String
		}
		if tags.Valid {
			m.Tags = tags.String
		}
		if pubYear.Valid {
			m.PublicationYear = pubYear.String
		}
		if originalTitle.Valid {
			m.OriginalTitle = originalTitle.String
		}
		if originalTitles.Valid {
			m.OriginalTitles = originalTitles.String
		}
		if publisher.Valid {
			m.Publisher = publisher.String
		}
		if publishedAt.Valid {
			m.PublishedAt = publishedAt.String
		}
		if isbn.Valid {
			m.ISBN = isbn.String
		}
		s.Metadata = &m

		seriesList = append(seriesList, s)
	}
	return seriesList, nil
}

// UpdateExtension 시리즈의 확장자 정보만 업데이트
func (r *SeriesRepository) UpdateExtension(db database.Queryer, seriesID string, extension string) error {
	db = database.GetQueryer(db)
	_, err := db.Exec(
		"UPDATE series SET extension = ? WHERE id = ?",
		extension, seriesID,
	)
	return err
}

// GetExtensionsByIDs 여러 시리즈의 확장자 정보 조회
// isMaster가 아니면 접근할 수 있는 라이브러리의 시리즈만 돌려준다.
func (r *SeriesRepository) GetExtensionsByIDs(db database.Queryer, ids []string, userID string, isMaster bool) (map[string]string, error) {
	if len(ids) == 0 {
		return make(map[string]string), nil
	}
	db = database.GetQueryer(db)

	placeholders := make([]string, len(ids))
	args := make([]interface{}, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	args = append(args, isMaster, userID)

	query := "SELECT id, extension FROM series WHERE id IN (" + strings.Join(placeholders, ",") + ")" +
		" AND (? OR library_id IN (SELECT library_id FROM user_libraries WHERE user_id = ?))"
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	results := make(map[string]string)
	for rows.Next() {
		var id, ext string
		if err := rows.Scan(&id, &ext); err != nil {
			return nil, err
		}
		results[id] = ext
	}
	return results, nil
}

// FindByIDs 여러 시리즈 ID 목록으로 시리즈 상세 조회 (사용자별 북마크 정보 포함)
func (r *SeriesRepository) FindByIDs(db database.Queryer, ids []string, userID string) ([]model.Series, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	db = database.GetQueryer(db)

	placeholders := make([]string, len(ids))
	args := make([]interface{}, 0, len(ids)+1)
	args = append(args, userID) // for ub.user_id = ?
	for i, id := range ids {
		placeholders[i] = "?"
		args = append(args, id)
	}

	query := fmt.Sprintf(`
		SELECT s.id, s.library_id, s.title, s.path, s.thumbnail_path, s.extension, s.created_at, s.updated_at, s.last_content_updated_at,
		        sm.description, sm.description_translated, (ub.series_id IS NOT NULL) AS is_bookmarked, sm.status, sm.authors, sm.tags, sm.publication_year,
				sm.original_title, sm.original_titles, sm.publisher, sm.published_at, sm.isbn,
				l.library_type, s.thumbnail_version, COALESCE(l.original_title_override,0)
		 FROM series s
		 JOIN libraries l ON s.library_id = l.id
		 LEFT JOIN series_metadata sm ON s.id = sm.series_id
		 LEFT JOIN user_bookmarks ub ON s.id = ub.series_id AND ub.user_id = ?
		 WHERE s.id IN (%s)
	`, strings.Join(placeholders, ","))

	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var seriesList []model.Series
	for rows.Next() {
		var s model.Series
		var m model.SeriesMetadata
		var thumbnail, ext sql.NullString
		var lastContentUpdatedAt sql.NullTime
		var desc, descTranslated, status, authors, tags, pubYear, originalTitle, originalTitles, publisher, publishedAt, isbn sql.NullString
		var isBookmarked sql.NullBool
		var libraryType sql.NullString

		err := rows.Scan(
			&s.ID, &s.LibraryID, &s.Title, &s.Path, &thumbnail, &ext, &s.CreatedAt, &s.UpdatedAt, &lastContentUpdatedAt,
			&desc, &descTranslated, &isBookmarked, &status, &authors, &tags, &pubYear, &originalTitle, &originalTitles, &publisher, &publishedAt, &isbn,
			&libraryType, &s.ThumbnailVersion, &s.LibraryOriginalTitleOverride,
		)
		if err != nil {
			return nil, err
		}

		if thumbnail.Valid {
			s.ThumbnailPath = &thumbnail.String
		}
		if ext.Valid {
			s.Extension = ext.String
		}
		s.LibraryType = normalizeLibraryType(libraryType)
		if lastContentUpdatedAt.Valid {
			s.LastContentUpdatedAt = lastContentUpdatedAt.Time
		} else {
			s.LastContentUpdatedAt = s.UpdatedAt
		}

		m.SeriesID = s.ID
		if desc.Valid {
			s.Description = desc.String
			m.Description = desc.String
		}
		if descTranslated.Valid {
			m.DescriptionTranslated = descTranslated.String
		}
		if isBookmarked.Valid {
			s.IsBookmarked = isBookmarked.Bool
			m.IsBookmarked = isBookmarked.Bool
		}
		if status.Valid {
			m.Status = status.String
		}
		if authors.Valid {
			m.Authors = authors.String
		}
		if tags.Valid {
			m.Tags = tags.String
		}
		if pubYear.Valid {
			m.PublicationYear = pubYear.String
		}
		if originalTitle.Valid {
			m.OriginalTitle = originalTitle.String
		}
		if originalTitles.Valid {
			m.OriginalTitles = originalTitles.String
		}
		if publisher.Valid {
			m.Publisher = publisher.String
		}
		if publishedAt.Valid {
			m.PublishedAt = publishedAt.String
		}
		if isbn.Valid {
			m.ISBN = isbn.String
		}
		s.Metadata = &m

		seriesList = append(seriesList, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return seriesList, nil
}

// GetFirstPageIDsBatch 여러 시리즈의 첫 번째 페이지 ID 배치 조회 (썸네일용)
func (r *SeriesRepository) GetFirstPageIDsBatch(db database.Queryer, seriesIDs []string) (map[string]string, error) {
	if len(seriesIDs) == 0 {
		return make(map[string]string), nil
	}
	db = database.GetQueryer(db)

	placeholders := make([]string, len(seriesIDs))
	args := make([]interface{}, len(seriesIDs))
	for i, id := range seriesIDs {
		placeholders[i] = "?"
		args[i] = id
	}

	// 시리즈의 모든 페이지를 정렬하지 않고, 페이지가 있는 첫 챕터(권 번호 → 화 번호 순)를
	// 먼저 고른 뒤 그 챕터의 첫 페이지만 읽는다. 결과는 GetFirstPageID와 같다.
	query := fmt.Sprintf(`
		WITH FirstChapters AS (
			SELECT series_id, chapter_id FROM (
				SELECT v.series_id, c.id AS chapter_id,
				       ROW_NUMBER() OVER (PARTITION BY v.series_id ORDER BY v.volume_number, c.chapter_number, v.id, c.id) AS rn
				FROM volumes v
				JOIN chapters c ON c.volume_id = v.id
				WHERE v.series_id IN (%s)
				  AND EXISTS (SELECT 1 FROM pages p WHERE p.chapter_id = c.id)
			) WHERE rn = 1
		)
		SELECT fc.series_id,
		       (SELECT p.id FROM pages p WHERE p.chapter_id = fc.chapter_id ORDER BY p.page_number, p.id LIMIT 1)
		FROM FirstChapters fc
	`, strings.Join(placeholders, ","))

	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	results := make(map[string]string)
	for rows.Next() {
		var seriesID, pageID string
		if err := rows.Scan(&seriesID, &pageID); err != nil {
			return nil, err
		}
		results[seriesID] = pageID
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}
