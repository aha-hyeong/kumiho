package repository

import (
	"fmt"

	"github.com/aha-hyeong/kumiho/backend/internal/database"
)

// LibraryResource 라이브러리에 속한 리소스 종류
type LibraryResource string

const (
	LibraryResourceSeries  LibraryResource = "series"
	LibraryResourceVolume  LibraryResource = "volume"
	LibraryResourceChapter LibraryResource = "chapter"
	LibraryResourcePage    LibraryResource = "page"
)

// resourceLibraryQueries 리소스 ID로 그 리소스가 속한 라이브러리를 찾는 쿼리
var resourceLibraryQueries = map[LibraryResource]string{
	LibraryResourceSeries:  `SELECT s.library_id FROM series s WHERE s.id = ?`,
	LibraryResourceVolume:  `SELECT s.library_id FROM volumes v JOIN series s ON s.id = v.series_id WHERE v.id = ?`,
	LibraryResourceChapter: `SELECT s.library_id FROM chapters c JOIN volumes v ON v.id = c.volume_id JOIN series s ON s.id = v.series_id WHERE c.id = ?`,
	LibraryResourcePage:    `SELECT s.library_id FROM pages p JOIN chapters c ON c.id = p.chapter_id JOIN volumes v ON v.id = c.volume_id JOIN series s ON s.id = v.series_id WHERE p.id = ?`,
}

// IsHiddenFromUser 리소스가 사용자에게 허용되지 않은 라이브러리에 있는지 확인한다.
// 없는 리소스는 숨길 것이 없으므로 false다.
func (r *UserRepository) IsHiddenFromUser(q database.Queryer, userID string, resource LibraryResource, id string) (bool, error) {
	query, ok := resourceLibraryQueries[resource]
	if !ok {
		return false, fmt.Errorf("unknown library resource: %q", resource)
	}

	var hidden bool
	err := database.GetQueryer(q).QueryRow(
		`SELECT EXISTS (
			SELECT 1 FROM (`+query+`) AS found
			WHERE NOT EXISTS (SELECT 1 FROM user_libraries ul WHERE ul.user_id = ? AND ul.library_id = found.library_id)
		)`,
		id, userID,
	).Scan(&hidden)
	return hidden, err
}
