package repository

import (
	"encoding/json"
	"math"

	"github.com/aha-hyeong/kumiho/backend/internal/database"
)

// GetReadProgressBatch applies the scalar progress calculation (GetReadProgress) to
// a list of series. Missing series or chapters have zero read progress.
func (r *SeriesRepository) GetReadProgressBatch(q database.Queryer, userID string, ids []string) (map[string]SeriesReadProgress, error) {
	result := make(map[string]SeriesReadProgress, len(ids))
	for _, id := range ids {
		result[id] = SeriesReadProgress{}
	}
	if len(ids) == 0 {
		return result, nil
	}
	// A JSON array passes a list of any length to one query, so the user's records are read once.
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	q = database.GetQueryer(q)
	// CROSS JOIN keeps the current user's records ahead of the chapter and volume lookups.
	// +v.series_id keeps the list out of the volume lookup. Without the +, SQLite searches for
	// the volume of each finished chapter once per listed series instead of once by its ID.
	rows, err := q.Query(`WITH progress_chapters AS (
		SELECT v.series_id, c.has_audio, rp.duration, rp.current_time, rp.current_cfi,
			rp.progress_percent, rp.total_pages, rp.current_page,
			CASE WHEN c.duration > 0 THEN c.duration
				WHEN c.page_count > 0 THEN c.page_count
				WHEN c.total_positions > 0 THEN c.total_positions ELSE 0 END AS unit_total
		FROM reading_progress rp INDEXED BY idx_progress_user
		CROSS JOIN chapters c ON c.id = rp.chapter_id
		CROSS JOIN volumes v ON v.id = c.volume_id AND v.series_id = rp.series_id
		WHERE rp.user_id = ?1 AND rp.series_id IN (SELECT value FROM json_each(?2))
			AND NOT EXISTS (
				SELECT 1 FROM chapter_completions cc WHERE cc.user_id = rp.user_id AND cc.chapter_id = rp.chapter_id
			)
	), series_units AS (
		SELECT v.series_id, SUM(
			CASE WHEN c.duration > 0 THEN c.duration
				WHEN c.page_count > 0 THEN c.page_count
				WHEN c.total_positions > 0 THEN c.total_positions ELSE 0 END
		) AS value, COUNT(*) AS chapters
		FROM chapter_completions cc
		CROSS JOIN chapters c ON c.id = cc.chapter_id
		CROSS JOIN volumes v ON v.id = c.volume_id
		WHERE cc.user_id = ?1 AND +v.series_id IN (SELECT value FROM json_each(?2))
		GROUP BY v.series_id
		UNION ALL
		SELECT pr.series_id, SUM(pr.unit_total * pr.ratio) AS value, SUM(pr.ratio) AS chapters
		FROM (
			SELECT pc.series_id, pc.unit_total,
				CASE WHEN pc.has_audio = 1 AND COALESCE(NULLIF(pc.duration, 0), pc.unit_total) > 0 THEN
					MIN(1.0, MAX(0.0, COALESCE(pc.current_time, 0.0) / COALESCE(NULLIF(pc.duration, 0), pc.unit_total)))
					WHEN pc.current_cfi IS NOT NULL AND pc.current_cfi <> '' THEN MIN(1.0, MAX(0.0, pc.progress_percent / 100.0))
					WHEN pc.total_pages > 0 THEN MIN(1.0, MAX(0.0, CAST(pc.current_page AS REAL) / CAST(pc.total_pages AS REAL)))
					ELSE MIN(1.0, MAX(0.0, pc.progress_percent / 100.0)) END AS ratio
			FROM progress_chapters pc
		) pr
		GROUP BY pr.series_id
	)
	SELECT series_id, COALESCE(SUM(value), 0), COALESCE(SUM(chapters), 0)
	FROM series_units GROUP BY series_id`, userID, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var read, chapters float64
		if err := rows.Scan(&id, &read, &chapters); err != nil {
			return nil, err
		}
		if read < 0 {
			read = 0
		}
		progress := SeriesReadProgress{Units: int(math.Round(read))}
		if chapters > 0 && !math.IsNaN(chapters) && !math.IsInf(chapters, 0) {
			progress.Chapters = chapters
		}
		result[id] = progress
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// HasMoreRecords reports whether the user has more than limit finished chapters and reading
// progress records, which GetReadProgressBatch reads all. It stops counting there, so the
// check stays cheap for a long history.
func (r *SeriesRepository) HasMoreRecords(q database.Queryer, userID string, limit int) (bool, error) {
	var more bool
	err := database.GetQueryer(q).QueryRow(
		`SELECT COUNT(*) > ?2 FROM (
			SELECT 1 FROM chapter_completions WHERE user_id = ?1
			UNION ALL
			SELECT 1 FROM reading_progress WHERE user_id = ?1
			LIMIT ?2 + 1
		)`,
		userID, limit,
	).Scan(&more)
	return more, err
}
