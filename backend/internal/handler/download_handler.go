package handler

import (
	"archive/zip"
	"bufio"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/gofiber/fiber/v2"

	"github.com/aha-hyeong/kumiho/backend/internal/middleware"
	"github.com/aha-hyeong/kumiho/backend/internal/model"
	"github.com/aha-hyeong/kumiho/backend/internal/repository"
	"github.com/aha-hyeong/kumiho/backend/internal/service"
)

type DownloadHandler struct {
	authService *service.AuthService
	seriesRepo  *repository.SeriesRepository
	volumeRepo  *repository.VolumeRepository
	chapterRepo *repository.ChapterRepository
}

func NewDownloadHandler(authService *service.AuthService, seriesRepo *repository.SeriesRepository, volumeRepo *repository.VolumeRepository, chapterRepo *repository.ChapterRepository) *DownloadHandler {
	return &DownloadHandler{
		authService: authService,
		seriesRepo:  seriesRepo,
		volumeRepo:  volumeRepo,
		chapterRepo: chapterRepo,
	}
}

// checkPermission 다운로드 권한 확인. 거부할 때는 응답을 직접 쓰지 않고 *fiber.Error를 반환한다.
// c.JSON()은 성공하면 nil을 반환하므로, 그 값을 돌려주면 호출한 쪽이 허용으로 보고 파일을 보낸다.
func (h *DownloadHandler) checkPermission(c *fiber.Ctx) error {
	userID := middleware.GetUserID(c)
	log.Printf("Checking download permissions for userID: %s", userID)

	user, err := h.authService.GetUserByID(userID)
	if err != nil {
		log.Printf("Failed to get user by ID: %v", err)
		return fiber.NewError(fiber.StatusInternalServerError, "failed to check permission")
	}
	if user == nil {
		log.Printf("User not found: %s", userID)
		return fiber.NewError(fiber.StatusUnauthorized, "user not found")
	}

	if user.Role != model.RoleMaster && !user.CanDownload {
		log.Printf("User %s denied download (Role: %s, CanDownload: %v)", userID, user.Role, user.CanDownload)
		return fiber.NewError(fiber.StatusForbidden, "download permission required")
	}
	return nil
}

// streamDirectoryAsZip 디렉토리를 Zip으로 스트리밍 (공통 함수)
// SetBodyStreamWriter 콜백은 별도 고루틴에서 돌아, 핸들러가 끝나고 Fiber가 c를 반납한 뒤에 실행될 수 있다.
// 그때 c를 쓰면 recover 미들웨어가 잡지 못하는 패닉으로 서버가 종료되므로, 콜백과 이 함수에서는 c를 쓰지 않는다.
func (h *DownloadHandler) streamDirectoryAsZip(w *bufio.Writer, targetPath string, baseRoot string) error {
	safeBasePath, err := resolvePathWithinBase(targetPath, baseRoot)
	if err != nil {
		return err
	}

	zipWriter := zip.NewWriter(w)
	defer func() { _ = zipWriter.Close() }()

	return filepath.Walk(safeBasePath, func(path string, info os.FileInfo, err error) error {
		// 앞 파일까지 Flush하여 타임아웃을 막고, 연결이 끊겼으면 남은 파일을 읽지 않고 중단
		if flushErr := w.Flush(); flushErr != nil {
			return flushErr
		}

		if err != nil {
			log.Printf("Walk error at %s: %v", path, err)
			return nil // 에러 발생 시 건너뜀
		}
		if info.IsDir() {
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			log.Printf("Skipping symlink during zip stream: %s", path)
			return nil
		}

		// 썸네일 등 숨김 파일 제외 (선택 사항)
		if strings.HasPrefix(info.Name(), ".") {
			return nil
		}

		// 상대 경로 계산
		relPath, err := filepath.Rel(safeBasePath, path)
		if err != nil {
			log.Printf("Failed to get relative path for %s: %v", path, err)
			return nil
		}
		// 대상이 파일 하나면(단일 파일 시리즈) 상대 경로가 "."이 되므로 라이브러리에 있는 파일명을 쓴다.
		// path는 링크를 푼 경로라서 info.Name()은 다른 이름일 수 있다.
		if relPath == "." {
			relPath = filepath.Base(baseRoot)
		}

		// ZIP 내부 경로는 항상 슬래시(/) 사용 (Windows 호환성)
		relPath = filepath.ToSlash(relPath)

		// Zip 엔트리 생성
		zipFile, err := zipWriter.Create(relPath)
		if err != nil {
			log.Printf("Failed to create zip entry for %s: %v", relPath, err)
			return nil
		}

		// 파일 내용 복사
		fsFile, err := os.Open(path)
		if err != nil {
			log.Printf("Failed to open file %s: %v", path, err)
			return nil
		}
		// NOTE: 루프 내 defer 사용 시 리소스 누수 위험이 있어 명시적으로 Close 호출
		// defer fsFile.Close()

		if _, err := io.Copy(zipFile, fsFile); err != nil {
			_ = fsFile.Close() // 에러 시 즉시 닫기
			log.Printf("Failed to copy content to zip for %s: %v", relPath, err)
			return nil
		}
		_ = fsFile.Close() // 복사 완료 후 닫기
		return nil
	})
}

// DownloadSeries 시리즈 전체 다운로드 (Zip 스트리밍)
// GET /api/v1/download/series/:id
func (h *DownloadHandler) DownloadSeries(c *fiber.Ctx) error {
	seriesID := c.Params("id")
	log.Printf("DownloadSeries requested for ID: %s", seriesID)

	if err := h.checkPermission(c); err != nil {
		return err
	}

	userID := middleware.GetUserID(c)
	// FindByID(db, id, userID) 순서 맞춤
	series, err := h.seriesRepo.FindByID(nil, seriesID, userID)
	if err != nil {
		log.Printf("Series query error: %v", err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to query series"})
	}
	if series == nil {
		log.Printf("Series not found: %s", seriesID)
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "series not found"})
	}

	// 라이브러리 접근 권한 검증 (MASTER 가 아닌 경우)
	role := middleware.GetUserRole(c)
	if role != model.RoleMaster {
		allowedIDs, err := h.authService.GetAllowedLibraryIDs(userID)
		if err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to check permissions"})
		}
		allowed := false
		for _, aid := range allowedIDs {
			if aid == series.LibraryID {
				allowed = true
				break
			}
		}
		if !allowed {
			return c.Status(fiber.StatusForbidden).JSON(fiber.Map{"error": "access denied to library"})
		}
	}

	// 파일명 정리 (특수문자 제거 등)
	safeTitle := sanitizeFilename(series.Title)
	filename := fmt.Sprintf("%s.zip", safeTitle)
	encodedFilename := url.PathEscape(filename)

	c.Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"; filename*=UTF-8''%s", filename, encodedFilename))
	c.Set("Content-Type", "application/zip")
	// 버퍼링 방지 및 즉시 전송
	c.Set("X-Content-Type-Options", "nosniff")

	// 스트리밍 응답
	resolvedSeriesDir, dirErr := resolvePathWithinBase(series.Path, series.Path)
	if dirErr != nil {
		log.Printf("Unsafe series directory path: %v", dirErr)
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "series file/directory not found"})
	}

	c.Context().SetBodyStreamWriter(func(w *bufio.Writer) {
		if err := h.streamDirectoryAsZip(w, resolvedSeriesDir, series.Path); err != nil {
			log.Printf("Failed to stream series directory as zip: %v", err)
		}
	})

	return nil
}

// DownloadChapter 챕터 다운로드 (폴더면 Zip 스트리밍)
// GET /api/v1/download/chapters/:id
func (h *DownloadHandler) DownloadChapter(c *fiber.Ctx) error {
	chapterID := c.Params("id")
	log.Printf("DownloadChapter requested for ID: %s", chapterID)

	if err := h.checkPermission(c); err != nil {
		return err
	}

	chapter, err := h.chapterRepo.FindByID(nil, chapterID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			log.Printf("Chapter not found: %s", chapterID)
			return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "chapter not found"})
		}
		log.Printf("Chapter query error: %v", err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to query chapter"})
	}

	// 챕터가 속한 볼륨 및 시리즈 권한 확인
	volume, err := h.volumeRepo.FindByID(nil, chapter.VolumeID)
	if err != nil {
		log.Printf("Volume query error for chapter %s: %v", chapterID, err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to query volume info"})
	}
	if volume == nil {
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "volume not found for chapter"})
	}

	series, err := h.seriesRepo.FindByID(nil, volume.SeriesID, "")
	if err != nil {
		log.Printf("Series query error for chapter %s: %v", chapterID, err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to query series info"})
	}
	if series == nil {
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "series not found for chapter"})
	}

	// 라이브러리 접근 권한 검증 (MASTER 가 아닌 경우)
	userID := middleware.GetUserID(c)
	role := middleware.GetUserRole(c)
	if role != model.RoleMaster {
		allowedIDs, checkErr := h.authService.GetAllowedLibraryIDs(userID)
		if checkErr != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to check permissions"})
		}
		allowed := false
		for _, aid := range allowedIDs {
			if aid == series.LibraryID {
				allowed = true
				break
			}
		}
		if !allowed {
			return c.Status(fiber.StatusForbidden).JSON(fiber.Map{"error": "access denied to library"})
		}
	}

	resolvedChapterPath, pathErr := resolvePathWithinBase(chapter.Path, series.Path)
	if pathErr != nil {
		log.Printf("Unsafe chapter path: %v", pathErr)
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "chapter file/directory not found"})
	}

	info, err := os.Stat(resolvedChapterPath)
	if err != nil {
		log.Printf("Chapter path access error: %v", err)
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "chapter file/directory not found"})
	}

	safeTitle := sanitizeFilename(chapter.Title)

	if !info.IsDir() {
		ext := filepath.Ext(chapter.Path)
		filename := fmt.Sprintf("%s%s", safeTitle, ext)
		encodedFilename := url.PathEscape(filename)

		c.Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"; filename*=UTF-8''%s", filename, encodedFilename))
		c.Set("X-Content-Type-Options", "nosniff")
		return c.SendFile(resolvedChapterPath)
	}

	filename := fmt.Sprintf("%s.zip", safeTitle)
	encodedFilename := url.PathEscape(filename)

	c.Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"; filename*=UTF-8''%s", filename, encodedFilename))
	c.Set("Content-Type", "application/zip")
	c.Set("X-Content-Type-Options", "nosniff")

	c.Context().SetBodyStreamWriter(func(w *bufio.Writer) {
		if err := h.streamDirectoryAsZip(w, resolvedChapterPath, series.Path); err != nil {
			log.Printf("Failed to stream chapter directory as zip: %v", err)
		}
	})

	return nil
}

func (h *DownloadHandler) DownloadVolume(c *fiber.Ctx) error {
	volumeID := c.Params("id")
	log.Printf("DownloadVolume requested for ID: %s", volumeID)

	if err := h.checkPermission(c); err != nil {
		return err
	}

	volume, err := h.volumeRepo.FindByID(nil, volumeID)
	if err != nil {
		log.Printf("Volume query error: %v", err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to query volume"})
	}
	if volume == nil {
		log.Printf("Volume not found: %s", volumeID)
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "volume not found"})
	}

	// 볼륨이 속한 시리즈 및 라이브러리 권한 확인
	series, err := h.seriesRepo.FindByID(nil, volume.SeriesID, "") // 권한 체크 없이 시리즈 정보만 조회
	if err != nil {
		log.Printf("Series query error for volume %s: %v", volumeID, err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to query series info"})
	}
	if series == nil {
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "series not found for volume"})
	}

	// 라이브러리 접근 권한 검증 (MASTER 가 아닌 경우)
	userID := middleware.GetUserID(c)
	role := middleware.GetUserRole(c)
	if role != model.RoleMaster {
		allowedIDs, checkErr := h.authService.GetAllowedLibraryIDs(userID)
		if checkErr != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to check permissions"})
		}
		allowed := false
		for _, aid := range allowedIDs {
			if aid == series.LibraryID {
				allowed = true
				break
			}
		}
		if !allowed {
			return c.Status(fiber.StatusForbidden).JSON(fiber.Map{"error": "access denied to library"})
		}
	}

	resolvedVolumePath, pathErr := resolvePathWithinBase(volume.Path, series.Path)
	if pathErr != nil {
		log.Printf("Unsafe volume path: %v", pathErr)
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "volume file/directory not found"})
	}

	info, err := os.Stat(resolvedVolumePath)
	if err != nil {
		log.Printf("Volume path access error: %v", err)
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "volume file/directory not found"})
	}

	safeTitle := sanitizeFilename(volume.Title)

	// 파일인 경우 (cbz, zip, rar 등)
	if !info.IsDir() {
		ext := filepath.Ext(volume.Path)
		filename := fmt.Sprintf("%s%s", safeTitle, ext) // 원본 확장자 유지
		encodedFilename := url.PathEscape(filename)

		c.Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"; filename*=UTF-8''%s", filename, encodedFilename))
		c.Set("X-Content-Type-Options", "nosniff")
		return c.SendFile(resolvedVolumePath)
	}

	// 디렉토리인 경우 Zip 스트리밍
	filename := fmt.Sprintf("%s.zip", safeTitle)
	encodedFilename := url.PathEscape(filename)

	c.Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"; filename*=UTF-8''%s", filename, encodedFilename))
	c.Set("Content-Type", "application/zip")
	c.Set("X-Content-Type-Options", "nosniff")

	c.Context().SetBodyStreamWriter(func(w *bufio.Writer) {
		if err := h.streamDirectoryAsZip(w, resolvedVolumePath, series.Path); err != nil {
			log.Printf("Failed to stream volume directory as zip: %v", err)
		}
	})

	return nil
}

func sanitizeFilename(name string) string {
	// HTTP header 인젝션 방지를 위해 제어 문자 제거 (CR/LF 포함)
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, name)

	// 윈도우/리눅스 파일명 금지 문자 제거
	invalid := []string{"/", "\\", ":", "*", "?", "\"", "<", ">", "|"}
	for _, char := range invalid {
		name = strings.ReplaceAll(name, char, "_")
	}

	// 공백/점만 남는 케이스 방지
	name = strings.TrimSpace(name)
	name = strings.Trim(name, ".")
	if name == "" {
		return "download"
	}

	return name
}

func resolvePathWithinBase(rawPath string, basePath string) (string, error) {
	fullPath := filepath.Clean(rawPath)
	baseDir := filepath.Clean(basePath)

	absBaseDir, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	baseDir = absBaseDir

	if filepath.IsAbs(fullPath) {
		fullPath = filepath.Clean(fullPath)
	} else {
		fullPath = filepath.Join(baseDir, fullPath)
	}

	realBaseDir, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		return "", err
	}

	realFullPath, err := filepath.EvalSymlinks(fullPath)
	if err != nil {
		return "", err
	}

	rel, err := filepath.Rel(realBaseDir, realFullPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("invalid path outside base: %s", rawPath)
	}

	return realFullPath, nil
}
