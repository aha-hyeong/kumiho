package handler

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"

	"github.com/aha-hyeong/kumiho/backend/internal/config"
	"github.com/aha-hyeong/kumiho/backend/internal/database"
	"github.com/aha-hyeong/kumiho/backend/internal/model"
	"github.com/aha-hyeong/kumiho/backend/internal/repository"
	"github.com/aha-hyeong/kumiho/backend/internal/service"
)

// newDownloadTestServer 파일을 보내는 라우트를 모두 실제 소켓으로 띄우고 주소를 돌려준다.
// 요청한 사용자는 X-Test-User 헤더로 정하고, 이름이 master로 끝나면 토큰의 역할이 MASTER인 것으로 본다.
func newDownloadTestServer(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range map[string]string{
		"Folder/Vol 1/Ch 1/001.jpg": "first page",
		"Folder/Vol 1/Ch 1/002.jpg": "second page",
		"Folder/Vol 1/.thumb.jpg":   "hidden file",
		"Folder/Vol 2.cbz":          "volume file",
		"Single.epub":               "single file series",
		"store/.9f86d081":           "linked file series",
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	linked := filepath.Join(root, "Linked.epub")
	if err := os.Symlink(filepath.Join(root, "store", ".9f86d081"), linked); err != nil {
		t.Fatal(err)
	}

	if err := database.Connect(filepath.Join(t.TempDir(), "download.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close(); database.DB = nil })
	folder := filepath.Join(root, "Folder")
	for _, row := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO users(id,username,nickname,password_hash,role,can_download) VALUES ('master','master','master','test','MASTER',0),('allowed','allowed','allowed','test','USER',1),('denied','denied','denied','test','USER',0),('outsider','outsider','outsider','test','USER',1)`, nil},
		{`INSERT INTO libraries(id,name) VALUES ('lib','Library')`, nil},
		{`INSERT INTO user_libraries(user_id,library_id) VALUES ('allowed','lib'),('denied','lib')`, nil},
		{`INSERT INTO series(id,library_id,title,path) VALUES ('folder','lib','Folder',?),('single','lib','Single',?),('linked','lib','Linked',?)`, []any{folder, filepath.Join(root, "Single.epub"), linked}},
		{`INSERT INTO volumes(id,series_id,title,volume_number,path) VALUES ('folder','folder','Vol 1',1,?),('file','folder','Vol 2',2,?)`, []any{filepath.Join(folder, "Vol 1"), filepath.Join(folder, "Vol 2.cbz")}},
		{`INSERT INTO chapters(id,volume_id,title,chapter_number,path) VALUES ('folder','folder','Ch 1',1,?),('file','file','Vol 2',1,?)`, []any{filepath.Join(folder, "Vol 1", "Ch 1"), filepath.Join(folder, "Vol 2.cbz")}},
	} {
		if _, err := database.DB.Exec(row.query, row.args...); err != nil {
			t.Fatal(err)
		}
	}

	app := fiber.New(fiber.Config{
		DisableStartupMessage: true,
		// cmd/server/main.go의 ErrorHandler와 같은 응답 형식
		ErrorHandler: func(c *fiber.Ctx, err error) error {
			code := fiber.StatusInternalServerError
			var fiberErr *fiber.Error
			if errors.As(err, &fiberErr) {
				code = fiberErr.Code
			}
			return c.Status(code).JSON(fiber.Map{"error": err.Error()})
		},
	})
	app.Use(func(c *fiber.Ctx) error {
		userID := c.Get("X-Test-User")
		role := model.RoleUser
		if strings.HasSuffix(userID, "master") {
			role = model.RoleMaster
		}
		c.Locals("userID", userID)
		c.Locals("role", role)
		return c.Next()
	})
	cfg := &config.Config{}
	authService := service.NewAuthService(repository.NewUserRepository(), repository.NewSessionRepository(), cfg)
	seriesRepo, volumeRepo, chapterRepo := repository.NewSeriesRepository(), repository.NewVolumeRepository(), repository.NewChapterRepository()
	h := NewDownloadHandler(authService, seriesRepo, volumeRepo, chapterRepo)
	app.Get("/series/:id", h.DownloadSeries)
	app.Get("/volumes/:id", h.DownloadVolume)
	app.Get("/chapters/:id", h.DownloadChapter)
	imageHandler := NewImageHandler(repository.NewPageRepository(), chapterRepo, volumeRepo, seriesRepo, authService, cfg)
	app.Get("/chapters/:chapterId/pdf", imageHandler.ServeChapterPDF)
	app.Get("/chapters/:chapterId/epub", imageHandler.ServeChapterEpub)
	app.Get("/chapters/:chapterId/audio", NewAudioHandler(chapterRepo, volumeRepo, seriesRepo, authService).GetAudioStream)
	seriesHandler := &SeriesHandler{volumeRepo: volumeRepo, chapterRepo: chapterRepo}
	app.Get("/volumes/:id/bgm/stream", seriesHandler.ServeVolumeBGM)
	app.Get("/chapters/:id/bgm/stream", seriesHandler.ServeChapterBGM)
	app.Get("/series/:id/characters/:characterId/image", NewSeriesCharacterHandler(seriesRepo, repository.NewSeriesCharacterRepository(), cfg).GetImage)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = app.Listener(ln) }()
	t.Cleanup(func() { _ = app.Shutdown() })
	return "http://" + ln.Addr().String() + "/"
}

func downloadAs(t *testing.T, userID, url string) (*http.Response, []byte) {
	t.Helper()
	return requestFileAs(t, userID, http.MethodGet, url, "")
}

// requestFileAs byteRange가 비어 있지 않으면 그 범위만 요청한다. 리다이렉트는 따라가지 않고 그대로 돌려준다.
func requestFileAs(t *testing.T, userID, method, url, byteRange string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Test-User", userID)
	if byteRange != "" {
		req.Header.Set("Range", byteRange)
	}
	client := http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, body
}

func readDownloadedZip(t *testing.T, data []byte) map[string]string {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("open downloaded zip: %v", err)
	}
	entries := make(map[string]string, len(reader.File))
	for _, file := range reader.File {
		rc, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read %q from downloaded zip: %v", file.Name, err)
		}
		entries[file.Name] = string(content)
	}
	return entries
}

// 권한 확인을 통과하지 못하면 어떤 다운로드 경로로도 파일 내용이 나가지 않아야 한다.
func TestDownloadRefusedWithoutPermission(t *testing.T) {
	for _, tt := range []struct {
		name       string
		userID     string
		breakUsers bool
		wantStatus int
		wantBody   string
	}{
		{name: "no download permission", userID: "denied", wantStatus: http.StatusForbidden, wantBody: `{"error":"download permission required"}`},
		{name: "no access to the library", userID: "outsider", wantStatus: http.StatusForbidden, wantBody: `{"error":"access denied to library"}`},
		{name: "deleted user", userID: "deleted-master", wantStatus: http.StatusUnauthorized, wantBody: `{"error":"user not found"}`},
		{name: "user lookup failure", userID: "master", breakUsers: true, wantStatus: http.StatusInternalServerError, wantBody: `{"error":"failed to check permission"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := newDownloadTestServer(t)
			if tt.breakUsers {
				if _, err := database.DB.Exec(`ALTER TABLE users RENAME TO users_unavailable`); err != nil {
					t.Fatal(err)
				}
			}
			for _, path := range []string{"volumes/file", "chapters/file", "series/folder", "series/single", "volumes/folder", "chapters/folder"} {
				t.Run(path, func(t *testing.T) {
					resp, body := downloadAs(t, tt.userID, server+path)
					if resp.StatusCode != tt.wantStatus || string(body) != tt.wantBody {
						t.Errorf("got status %d with body %q, want %d with %q", resp.StatusCode, body, tt.wantStatus, tt.wantBody)
					}
					if disposition := resp.Header.Get("Content-Disposition"); disposition != "" {
						t.Errorf("refused download has Content-Disposition %q", disposition)
					}
					if resp, _ := requestFileAs(t, tt.userID, http.MethodHead, server+path, ""); resp.StatusCode != tt.wantStatus {
						t.Errorf("HEAD: got status %d, want %d", resp.StatusCode, tt.wantStatus)
					}
				})
			}
		})
	}
}

func TestDownloadFileUnchanged(t *testing.T) {
	server := newDownloadTestServer(t)
	for _, userID := range []string{"master", "allowed"} {
		for _, path := range []string{"volumes/file", "chapters/file"} {
			t.Run(userID+"/"+path, func(t *testing.T) {
				resp, body := downloadAs(t, userID, server+path)
				if resp.StatusCode != http.StatusOK || string(body) != "volume file" {
					t.Errorf("got status %d with body %q, want the original file", resp.StatusCode, body)
				}
				if disposition := resp.Header.Get("Content-Disposition"); !strings.Contains(disposition, `filename="Vol 2.cbz"`) {
					t.Errorf("Content-Disposition = %q, want the original extension", disposition)
				}
			})
		}
	}
}

// ZIP 전송 고루틴은 핸들러가 끝난 뒤에 돌 수 있다. 그때 반납된 요청 객체를 쓰면 서버 전체가
// 종료되므로, 고루틴이 늦게 도는 경우가 섞이도록 같은 다운로드를 여러 번 반복한다.
func TestDownloadZipRepeatedly(t *testing.T) {
	server := newDownloadTestServer(t)
	for _, tt := range []struct {
		name string
		path string
		want map[string]string
	}{
		{"series", "series/folder", map[string]string{"Vol 1/Ch 1/001.jpg": "first page", "Vol 1/Ch 1/002.jpg": "second page", "Vol 2.cbz": "volume file"}},
		{"single file series", "series/single", map[string]string{"Single.epub": "single file series"}},
		{"linked single file series", "series/linked", map[string]string{"Linked.epub": "linked file series"}},
		{"volume", "volumes/folder", map[string]string{"Ch 1/001.jpg": "first page", "Ch 1/002.jpg": "second page"}},
		{"chapter", "chapters/folder", map[string]string{"001.jpg": "first page", "002.jpg": "second page"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for i := range 20 {
				resp, body := downloadAs(t, "allowed", server+tt.path)
				if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/zip" {
					t.Fatalf("download %d: got status %d with content type %q", i, resp.StatusCode, resp.Header.Get("Content-Type"))
				}
				if got := readDownloadedZip(t, body); !maps.Equal(got, tt.want) {
					t.Fatalf("download %d: zip has %q, want %q", i, got, tt.want)
				}
			}
		})
	}
}

// 웹은 HEAD로 받을 수 있는지 먼저 확인한다. 그때마다 ZIP을 만들면 파일을 헛되이 읽는다.
func TestDownloadZipHeadDoesNotCreateZip(t *testing.T) {
	server := newDownloadTestServer(t)
	for _, path := range []string{"series/folder", "volumes/folder", "chapters/folder"} {
		t.Run(path, func(t *testing.T) {
			resp, _ := requestFileAs(t, "allowed", http.MethodHead, server+path, "")
			if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/zip" {
				t.Errorf("got status %d with content type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
			}
			// ZIP을 만들기 시작하면 길이를 몰라 chunked로 응답한다
			if len(resp.TransferEncoding) != 0 {
				t.Errorf("transfer encoding = %q, want none", resp.TransferEncoding)
			}
		})
	}
}

// 받는 쪽이 떠난 뒤에도 남은 파일을 계속 압축하면, 취소한 다운로드가 서버를 계속 붙잡는다.
func TestStreamDirectoryAsZipStopsWhenConnectionIsLost(t *testing.T) {
	page := make([]byte, 64<<10)
	_, _ = rand.Read(page) // 압축되지 않아야 버퍼를 넘겨 실제로 전송을 시도한다
	for _, names := range [][]string{{"001.jpg"}, {"001.jpg", "002.jpg", "003.jpg"}} {
		t.Run(strings.Join(names, ","), func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range names {
				if err := os.WriteFile(filepath.Join(dir, name), page, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			connectionLost := errors.New("connection lost")
			reader, writer := io.Pipe()
			_ = reader.CloseWithError(connectionLost)

			err := new(DownloadHandler).streamDirectoryAsZip(bufio.NewWriter(writer), dir, dir)
			if !errors.Is(err, connectionLost) {
				t.Errorf("streamDirectoryAsZip() error = %v, want it to stop with %q", err, connectionLost)
			}
		})
	}
}

// 열 수 없는 파일 하나 때문에 전체를 못 받거나, 그 파일이 빈 항목으로 남으면 안 된다.
func TestStreamDirectoryAsZipSkipsFileItCannotOpen(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"001.jpg", "002.jpg", "003.jpg"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	locked := filepath.Join(dir, "002.jpg")
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(locked); err == nil {
		t.Skip("requires file permissions to block opening")
	}

	var sent bytes.Buffer
	if err := new(DownloadHandler).streamDirectoryAsZip(bufio.NewWriter(&sent), dir, dir); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"001.jpg": "001.jpg", "003.jpg": "003.jpg"}
	if got := readDownloadedZip(t, sent.Bytes()); !maps.Equal(got, want) {
		t.Errorf("zip has %q, want %q", got, want)
	}
}

// 읽다가 실패한 파일이 있는데도 ZIP이 정상으로 열리면, 받은 사람은 내용이 빠진 것을 알 수 없다.
func TestStreamDirectoryAsZipDoesNotOpenAfterReadFailure(t *testing.T) {
	const unreadable = "/proc/self/mem" // 열리지만 처음부터 읽으면 실패하는 파일
	var pathErr *os.PathError
	if _, err := os.ReadFile(unreadable); !errors.As(err, &pathErr) || pathErr.Op != "read" {
		t.Skipf("requires a file that opens but fails to read: %v", err)
	}
	var sent bytes.Buffer
	w := bufio.NewWriter(&sent)
	if err := new(DownloadHandler).streamDirectoryAsZip(w, unreadable, unreadable); err == nil {
		t.Error("streamDirectoryAsZip() error = nil, want the read failure")
	}
	_ = w.Flush() // fasthttp도 콜백이 끝나면 남은 버퍼를 보낸다
	if _, err := zip.NewReader(bytes.NewReader(sent.Bytes()), int64(sent.Len())); err == nil {
		t.Error("the incomplete zip opens normally")
	}
}
