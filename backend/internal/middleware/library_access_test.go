package middleware

import (
	"errors"
	"io"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gofiber/fiber/v2"

	"github.com/aha-hyeong/kumiho/backend/internal/config"
	"github.com/aha-hyeong/kumiho/backend/internal/database"
	"github.com/aha-hyeong/kumiho/backend/internal/model"
	"github.com/aha-hyeong/kumiho/backend/internal/repository"
	"github.com/aha-hyeong/kumiho/backend/internal/service"
)

// newLibraryAccessTestApp cmd/server/main.go와 같은 방식으로 권한 확인을 붙인 앱.
// 요청한 사용자는 X-Test-User 헤더로 정하고, 확인을 통과하면 핸들러가 본 ID로 200을 응답한다.
func newLibraryAccessTestApp(t *testing.T) *fiber.App {
	t.Helper()
	if err := database.Connect(filepath.Join(t.TempDir(), "access.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close(); database.DB = nil })
	for _, query := range []string{
		`INSERT INTO users(id,username,nickname,password_hash,role) VALUES ('master','master','master','test','MASTER'),('reader','reader','reader','test','USER'),('other','other','other','test','USER')`,
		`INSERT INTO libraries(id,name) VALUES ('lib','Library'),('lib2','Library 2')`,
		`INSERT INTO user_libraries(user_id,library_id) VALUES ('reader','lib'),('other','lib2')`,
		`INSERT INTO series(id,library_id,title,path) VALUES ('s','lib','Series','/s')`,
		`INSERT INTO volumes(id,series_id,title,volume_number,path) VALUES ('v','s','Volume',1,'/s/v')`,
		`INSERT INTO volumes(id,series_id,parent_id,title,volume_number,path) VALUES ('nested','s','v','Nested',1,'/s/v/n')`,
		`INSERT INTO chapters(id,volume_id,title,chapter_number,path) VALUES ('c','nested','Chapter',1,'/s/v/n/c')`,
		`INSERT INTO pages(id,chapter_id,page_number,path) VALUES ('p','c',1,'/s/v/n/c/1.jpg')`,
	} {
		if _, err := database.DB.Exec(query); err != nil {
			t.Fatal(err)
		}
	}

	auth := NewAuthMiddleware(service.NewAuthService(repository.NewUserRepository(), repository.NewSessionRepository(), &config.Config{}))
	app := fiber.New(fiber.Config{ErrorHandler: func(c *fiber.Ctx, err error) error {
		code := fiber.StatusInternalServerError
		var fiberErr *fiber.Error
		if errors.As(err, &fiberErr) {
			code = fiberErr.Code
		}
		return c.Status(code).JSON(fiber.Map{"error": err.Error()})
	}})
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("userID", c.Get("X-Test-User"))
		c.Locals("role", model.RoleUser)
		if c.Get("X-Test-User") == "master" {
			c.Locals("role", model.RoleMaster)
		}
		return c.Next()
	})
	reached := func(param string) fiber.Handler {
		return func(c *fiber.Ctx) error { return c.SendString("reached " + c.Params(param)) }
	}

	series := app.Group("/series")
	series.Use("/:id", auth.LibraryAccess(repository.LibraryResourceSeries, "id"))
	series.Get("/search", reached(""))
	series.Get("/:id", reached("id"))
	series.Patch("/:id", reached("id"))
	series.Get("/:seriesId/volumes", reached("seriesId"))
	series.Get("/:id/characters/:characterId/image", reached("id"))
	volumes := app.Group("/volumes")
	volumes.Use("/:id", auth.LibraryAccess(repository.LibraryResourceVolume, "id"))
	volumes.Get("/:volumeId/chapters", reached("volumeId"))
	chapters := app.Group("/chapters")
	chapters.Use("/:id", auth.LibraryAccess(repository.LibraryResourceChapter, "id"))
	chapters.Get("/:chapterId/pages/:pageNumber/image", reached("chapterId"))
	pages := app.Group("/pages")
	pages.Use("/:id", auth.LibraryAccess(repository.LibraryResourcePage, "id"))
	pages.Get("/:id/image", reached("id"))
	app.Get("/viewer/init/:chapterId", auth.LibraryAccess(repository.LibraryResourceChapter, "chapterId"), reached("chapterId"))
	app.Get("/wrong-param/:chapterId", auth.LibraryAccess(repository.LibraryResourceChapter, "id"), reached("chapterId"))
	return app
}

func libraryAccessRequest(t *testing.T, app *fiber.App, userID, method, path string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("X-Test-User", userID)
	res, err := app.Test(req, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(body)
}

func TestLibraryAccess(t *testing.T) {
	app := newLibraryAccessTestApp(t)
	for _, tt := range []struct{ method, path, id string }{
		{"GET", "/series/s", "s"},
		{"PATCH", "/series/s", "s"},
		{"GET", "/series/s/volumes", "s"},
		{"GET", "/series/s/characters/any/image", "s"},
		{"GET", "/volumes/v/chapters", "v"},
		{"GET", "/volumes/nested/chapters", "nested"},
		{"GET", "/chapters/c/pages/1/image", "c"},
		{"GET", "/pages/p/image", "p"},
		{"GET", "/viewer/init/c", "c"},
	} {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			for _, userID := range []string{"master", "reader"} {
				if status, body := libraryAccessRequest(t, app, userID, tt.method, tt.path); status != 200 || body != "reached "+tt.id {
					t.Errorf("%s got status %d with body %q, want the handler to run", userID, status, body)
				}
			}
			for _, userID := range []string{"other", "unknown", ""} {
				if status, body := libraryAccessRequest(t, app, userID, tt.method, tt.path); status != 403 || body != `{"error":"access denied"}` {
					t.Errorf("%q got status %d with body %q, want 403", userID, status, body)
				}
			}
		})
	}
}

// 없는 ID와 고정 경로는 핸들러가 원래대로 응답해야 한다.
func TestLibraryAccessLeavesUnknownIDsToHandler(t *testing.T) {
	app := newLibraryAccessTestApp(t)
	for path, want := range map[string]string{
		"/series/search":              "reached ",
		"/series/missing":             "reached missing",
		"/volumes/missing/chapters":   "reached missing",
		"/chapters/v/pages/1/image":   "reached v",
		"/pages/missing/image":        "reached missing",
		"/viewer/init/missing":        "reached missing",
		"/series/missing/volumes":     "reached missing",
		"/chapters/s/pages/any/image": "reached s",
	} {
		if status, body := libraryAccessRequest(t, app, "other", "GET", path); status != 200 || body != want {
			t.Errorf("GET %s got status %d with body %q, want %q", path, status, body, want)
		}
	}
}

// 라우트와 다른 파라미터 이름을 적으면 확인할 ID가 없으므로, 누구에게도 열리지 않아야 한다.
func TestLibraryAccessRefusesUnknownParam(t *testing.T) {
	app := newLibraryAccessTestApp(t)
	for _, userID := range []string{"master", "reader", "other"} {
		if status, body := libraryAccessRequest(t, app, userID, "GET", "/wrong-param/c"); status != 500 || body != `{"error":"failed to check permissions"}` {
			t.Errorf("%s got status %d with body %q, want 500", userID, status, body)
		}
	}
}

func TestLibraryAccessRefusesWhenCheckFails(t *testing.T) {
	app := newLibraryAccessTestApp(t)
	if _, err := database.DB.Exec(`ALTER TABLE user_libraries RENAME TO user_libraries_unavailable`); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/series/s", "/volumes/v/chapters", "/chapters/c/pages/1/image", "/pages/p/image", "/viewer/init/c"} {
		if status, body := libraryAccessRequest(t, app, "reader", "GET", path); status != 500 || body != `{"error":"failed to check permissions"}` {
			t.Errorf("GET %s got status %d with body %q, want 500", path, status, body)
		}
	}
}
