package handler

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
)

type fileRoute struct {
	path string
	file string
}

// addNamedFiles 이름은 name이고 확장자만 다른 파일들을 만들어 라이브러리에 등록하고, 파일을 보내는
// 라우트마다 어떤 파일을 보내야 하는지 돌려준다. 어느 파일이 나갔는지 알 수 있게 내용에 파일 이름을 쓴다.
func addNamedFiles(t *testing.T, dir, id, name string) []fileRoute {
	t.Helper()
	for _, ext := range []string{".cbz", ".pdf", ".epub", ".mp3", ".png"} {
		path := filepath.Join(dir, name+ext)
		if err := os.WriteFile(path, []byte(name+ext), 0o644); err != nil {
			t.Fatal(err)
		}
		execCoverSQL(t, `INSERT INTO volumes(id,series_id,title,volume_number,path) VALUES (?,'named',?,1,?)`, id+ext, name, path)
		execCoverSQL(t, `INSERT INTO chapters(id,volume_id,title,chapter_number,path) VALUES (?,?,?,1,?)`, id+ext, id+ext, name, path)
	}
	execCoverSQL(t, `INSERT INTO series_characters(id,series_id,name,normalized_name,image_path) VALUES (?,'named',?,?,?)`, id, name, name, filepath.Join(dir, name+".png"))
	return []fileRoute{
		{"volumes/" + id + ".cbz", name + ".cbz"},
		{"chapters/" + id + ".cbz", name + ".cbz"},
		{"chapters/" + id + ".pdf/pdf", name + ".pdf"},
		{"chapters/" + id + ".epub/epub", name + ".epub"},
		{"chapters/" + id + ".mp3/audio", name + ".mp3"},
		{"volumes/" + id + ".cbz/bgm/stream", name + ".mp3"},
		{"chapters/" + id + ".cbz/bgm/stream", name + ".mp3"},
		{"series/named/characters/" + id + "/image", name + ".png"},
	}
}

// 파일 이름을 주소로 해석하면 '#'과 '?'에서 잘리거나 "%20"이 풀려, 파일을 못 찾거나 다른 파일을 보낸다.
// 다른 파일이 나가면 드러나도록, 잘못 해석했을 때 가리키는 이름의 파일도 함께 둔다.
func TestFileRoutesSendFileByItsName(t *testing.T) {
	server := newDownloadTestServer(t)
	dir := t.TempDir()
	execCoverSQL(t, `INSERT INTO series(id,library_id,title,path) VALUES ('named','lib','Named',?)`, dir)

	var routes []fileRoute
	for i, name := range []string{
		"Batman #1", "#1", "Who?", "a%20b", "a b", "x%2f..%2fy", "y", "50% + 50%", "한글 제목 (1권) [완]",
	} {
		routes = append(routes, addNamedFiles(t, dir, strconv.Itoa(i), name)...)
	}

	for _, route := range routes {
		t.Run(route.file+" from "+route.path, func(t *testing.T) {
			resp, body := requestFileAs(t, "allowed", http.MethodGet, server+route.path, "")
			if resp.StatusCode != http.StatusOK || string(body) != route.file {
				t.Errorf("GET: got status %d with body %q, want %q", resp.StatusCode, body, route.file)
			}

			resp, body = requestFileAs(t, "allowed", http.MethodHead, server+route.path, "")
			if resp.StatusCode != http.StatusOK || resp.ContentLength != int64(len(route.file)) || len(body) != 0 {
				t.Errorf("HEAD: got status %d with length %d and body %q, want length %d", resp.StatusCode, resp.ContentLength, body, len(route.file))
			}

			resp, body = requestFileAs(t, "allowed", http.MethodGet, server+route.path, "bytes=2-")
			wantRange := fmt.Sprintf("bytes 2-%d/%d", len(route.file)-1, len(route.file))
			if resp.StatusCode != http.StatusPartialContent || resp.Header.Get("Content-Range") != wantRange || string(body) != route.file[2:] {
				t.Errorf("Range: got status %d with range %q and body %q, want %q and %q", resp.StatusCode, resp.Header.Get("Content-Range"), body, wantRange, route.file[2:])
			}
		})
	}
}

// 파일을 보내지 못할 때 라이브러리의 전체 경로가 응답에 드러나거나, 오류 내용이 첨부 파일로 나가면 안 된다.
func TestFileRoutesHideServerPathWhenFileCannotBeSent(t *testing.T) {
	for _, tt := range []struct {
		name  string
		spoil func(path string) error
		// 다른 라우트는 폴더를 ZIP으로 보내거나, 파일을 보내기 전에 따로 거른다
		skip func(route string) bool
	}{
		{name: "missing", spoil: os.Remove},
		{name: "unreadable", spoil: func(path string) error { return os.Chmod(path, 0o000) }},
		{
			name: "folder",
			spoil: func(path string) error {
				if err := os.Remove(path); err != nil {
					return err
				}
				return os.Mkdir(path, 0o755)
			},
			skip: func(route string) bool {
				return !strings.HasSuffix(route, "/pdf") && !strings.HasSuffix(route, "/epub") && !strings.HasSuffix(route, "/image")
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.name == "unreadable" && os.Geteuid() == 0 {
				t.Skip("root can read any file")
			}
			server := newDownloadTestServer(t)
			dir := t.TempDir()
			execCoverSQL(t, `INSERT INTO series(id,library_id,title,path) VALUES ('named','lib','Named',?)`, dir)
			routes := addNamedFiles(t, dir, "book", "Vol 1")
			for _, ext := range []string{".cbz", ".pdf", ".epub", ".mp3", ".png"} {
				if err := tt.spoil(filepath.Join(dir, "Vol 1"+ext)); err != nil {
					t.Fatal(err)
				}
			}
			for _, route := range routes {
				if tt.skip != nil && tt.skip(route.path) {
					continue
				}
				t.Run(route.path, func(t *testing.T) {
					resp, body := requestFileAs(t, "allowed", http.MethodGet, server+route.path, "")
					if resp.StatusCode != http.StatusNotFound {
						t.Errorf("got status %d with body %q, want 404", resp.StatusCode, body)
					}
					if response := fmt.Sprint(resp.Header, string(body)); strings.Contains(response, dir) {
						t.Errorf("response reveals the server path: %s", response)
					}
					if disposition := resp.Header.Get("Content-Disposition"); disposition != "" {
						t.Errorf("error response is an attachment: %s", disposition)
					}
				})
			}
		})
	}
}

// 파일을 보내지 못한 응답만 404로 바꾼다. 304와 416은 그대로 나가야 한다.
func TestSendFileKeepsNotModifiedAndRangeStatus(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Vol #1.pdf")
	if err := os.WriteFile(path, []byte("book"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := fiber.New()
	app.Get("/", func(c *fiber.Ctx) error { return sendFile(c, path) })

	for _, tt := range []struct {
		header string
		value  string
		want   int
	}{
		{"If-Modified-Since", time.Now().Add(time.Hour).UTC().Format(http.TimeFormat), http.StatusNotModified},
		{"Range", "bytes=100-", http.StatusRequestedRangeNotSatisfiable},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set(tt.header, tt.value)
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tt.want {
			t.Errorf("%s: got status %d, want %d", tt.header, resp.StatusCode, tt.want)
		}
	}
}

// DATA_DIR의 기본값은 상대 경로다. 서버를 실행한 폴더 이름에 '#'이 있어도 그 안의 파일을 보내야 한다.
func TestSendFileRelativePath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "C# 서버")
	relPath := filepath.Join("data", "face #1.png")
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, relPath), []byte("face"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	app := fiber.New()
	app.Get("/", func(c *fiber.Ctx) error { return sendFile(c, relPath) })
	resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || string(body) != "face" {
		t.Errorf("got status %d with body %q, want the file", resp.StatusCode, body)
	}
}
