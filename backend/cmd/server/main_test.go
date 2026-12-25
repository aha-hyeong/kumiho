package main

import (
	"context"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/logger"

	"github.com/aha-hyeong/kumiho/backend/internal/config"
	"github.com/aha-hyeong/kumiho/backend/internal/database"
	"github.com/aha-hyeong/kumiho/backend/internal/model"
	"github.com/aha-hyeong/kumiho/backend/internal/repository"
	"github.com/aha-hyeong/kumiho/backend/internal/service"
)

var (
	// 로그인하지 않아도 열리는 라우트
	publicRoutes = []string{
		"GET /health",
		"GET /*",
		"GET /auth/setup",
		"POST /auth/register",
		"POST /auth/login",
		"POST /auth/logout",
		"POST /auth/refresh",
	}

	// 경로의 ID가 라이브러리, 시리즈, 볼륨, 챕터, 페이지가 아닌 라우트.
	// 그 밖에 ID가 있는 라우트는 모두 라이브러리 접근 권한을 확인해야 한다.
	routesWithOtherIDs = regexp.MustCompile(`^\w+ /((auth|users|plugins|settings)(/[\w-]*|/:(id|key|userId|sessionId|field|action))+|bookmarks/:id)$`)

	// 로그인한 일반 사용자도 쓸 수 있는 라우트. 라이브러리 접근 권한을 확인하는 조회는 적지 않아도 된다.
	// 여기에 없는 라우트는 MASTER만 쓸 수 있어야 하므로, 라우트를 추가하면 누가 쓸 수 있는지 정하게 된다.
	// 좋아요도 PATCH /series/:id로 바꾸지만 빈 본문은 거절되므로 적지 않는다.
	userRoutes = []string{
		"GET /auth/me",
		"PUT /auth/me",
		"PUT /auth/me/password",
		"GET /auth/sessions",
		"DELETE /auth/sessions",
		"DELETE /auth/sessions/:id",
		"GET /plugins",
		"GET /plugins/:id",
		"GET /libraries",
		"GET /series/search",
		"GET /series/home",
		"GET /reading-progress",
		"GET /reading-progress/recent",
		"GET /settings",
		"GET /stats/personal",
		"POST /series/extensions/batch",
		"PATCH /series/:seriesId/progress",
		"POST /series/:seriesId/progress/compare",
		"DELETE /series/:seriesId/progress",
		"POST /series/:seriesId/complete",
		"POST /series/:seriesId/volumes/:volumeId/complete-previous",
		"POST /series/:seriesId/chapters/:chapterId/complete-previous",
		"PATCH /series/:id/viewer-settings",
		"DELETE /series/:id/viewer-settings/swipe-direction",
		"POST /volumes/:volumeId/complete",
		"DELETE /volumes/:volumeId/completion",
		"POST /chapters/:chapterId/analyze",
		"PATCH /chapters/:chapterId/epub-progress",
		"POST /chapters/:chapterId/complete",
		"DELETE /chapters/:chapterId/progress",
		"POST /reading-progress/sync",
		"POST /reading-progress/update",
		"POST /viewer/start",
		"POST /viewer/resume-check",
		"POST /bookmarks",
		"PUT /bookmarks/:id",
		"DELETE /bookmarks/:id",
		"PUT /settings/:key",
		"POST /stats/heartbeat",
	}
)

// 실제 서버에 등록된 라우트를 모두 호출해, 권한 확인이 빠졌거나 라우트보다 뒤에 붙은 곳이 없는지 확인한다.
// 미들웨어로 응답하는 경로(app.Use, app.Static)는 라우트 목록에 없어 확인하지 못한다.
func TestRoutePermissions(t *testing.T) {
	app, token := newRouteTestApp(t)
	notShown := `"hidden-` // 응답에 나오면 안 되는 ID
	call := func(method, path, token string) int {
		t.Helper()
		body := strings.NewReader(`{"value":"60"}`) // 설정만 쓰는 값이고, 다른 라우트에는 빈 본문과 같다.
		req := httptest.NewRequest(method, path, body)
		req.Header.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
		if token != "" {
			req.Header.Set(fiber.HeaderAuthorization, "Bearer "+token)
		}
		resp, err := app.Test(req, 10_000)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		answer, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		if strings.Contains(string(answer), notShown) {
			t.Errorf("%s %s shows an item of a library the user cannot see: %s", method, path, answer)
		}
		return resp.StatusCode
	}

	for _, route := range app.GetRoutes(true) {
		name := route.Method + " " + strings.TrimPrefix(route.Path, "/api/v1")
		// HEAD는 GET과 같은 핸들러로 함께 등록된다.
		if route.Method == fiber.MethodHead || slices.Contains(publicRoutes, name) {
			continue
		}
		openPath, hiddenPath := routePath(route, "open"), routePath(route, "hidden")

		if got := call(route.Method, openPath, ""); got != fiber.StatusUnauthorized {
			t.Errorf("%s without a login = %d, want 401", name, got)
		}
		// /sse는 응답이 끝나지 않고, /system/version은 GitHub에 접속한다.
		if name == "GET /sse" || name == "GET /system/version" {
			continue
		}
		hasLibraryID := strings.Contains(route.Path, ":") && !routesWithOtherIDs.MatchString(name)
		if hasLibraryID {
			if got := call(route.Method, hiddenPath, token); got != fiber.StatusForbidden {
				t.Errorf("%s for a user without the library = %d, want 403", name, got)
			}
		}
		// 시리즈는 볼 수 있지만 함께 적은 볼륨, 챕터, 캐릭터는 볼 수 없는 경우
		mixedPath := strings.Replace(hiddenPath, "hidden-series", "open-series", 1)
		if mixedPath != hiddenPath && strings.Contains(mixedPath, "hidden-") {
			if got := call(route.Method, mixedPath, token); got != fiber.StatusForbidden && got != fiber.StatusNotFound {
				t.Errorf("%s for an item of another library = %d, want 403 or 404", name, got)
			}
		}

		userRoute := slices.Contains(userRoutes, name) || hasLibraryID && route.Method == fiber.MethodGet
		got := call(route.Method, openPath, token)
		if !userRoute && got != fiber.StatusForbidden {
			t.Errorf("%s for a user = %d, want 403", name, got)
		}
		if userRoute && (got == fiber.StatusUnauthorized || got == fiber.StatusForbidden) {
			t.Errorf("%s for a user with the library = %d, want access", name, got)
		}
	}

	// 위에서는 쿼리와 실제 설정 키를 보내지 않으므로 따로 확인한다. en은 두 라이브러리의 제목에 모두 들어 있다.
	for _, path := range []string{"/series/search?q=en", "/series/open-series/volumes?parent_id=hidden-volumes"} {
		if got := call(fiber.MethodGet, "/api/v1"+path, token); got != fiber.StatusOK {
			t.Errorf("%s = %d, want 200", path, got)
		}
	}
	if got := call(fiber.MethodPut, "/api/v1/settings/scan_interval", token); got != fiber.StatusForbidden {
		t.Errorf("server setting for a user = %d, want 403", got)
	}
	// 이미지가 없어도 404이므로, 볼 수 있는 캐릭터의 이미지는 실제로 열리는지 확인한다.
	if got := call(fiber.MethodGet, "/api/v1/series/open-series/characters/open-characters/image", token); got != fiber.StatusOK {
		t.Errorf("character image = %d, want 200", got)
	}
	// 볼 수 있는 라이브러리가 하나도 없는 사용자에게는 두 라이브러리의 시리즈가 모두 나오지 않아야 한다.
	notShown = `-series"`
	if _, err := database.DB.Exec(`DELETE FROM user_libraries`); err != nil {
		t.Fatal(err)
	}
	if got := call(fiber.MethodGet, "/api/v1/series/search?q=en", token); got != fiber.StatusOK {
		t.Errorf("search without any library = %d, want 200", got)
	}
}

// routePath는 경로의 파라미터를 open 또는 hidden 라이브러리에 있는 항목의 ID로 채운다. /series/:id는 /series/open-series가 된다.
// 항목마다 ID가 달라서, 볼륨 ID를 시리즈에서 찾는 것처럼 엉뚱한 항목으로 확인하면 드러난다.
func routePath(route fiber.Route, library string) string {
	parts := strings.Split(route.Path, "/")
	for i, part := range parts {
		if !strings.HasPrefix(part, ":") {
			continue
		}
		kind := parts[i-1]
		if part == ":chapterId" {
			kind = "chapters" // /viewer/init/:chapterId
		}
		parts[i] = library + "-" + kind
	}
	return strings.Join(parts, "/")
}

// newRouteTestApp은 서버를 만들고, open 라이브러리만 볼 수 있는 일반 사용자의 토큰을 함께 돌려준다.
func newRouteTestApp(t *testing.T) (*fiber.App, string) {
	t.Helper()
	dir := t.TempDir()
	if err := database.Connect(filepath.Join(dir, "kumiho.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close(); database.DB = nil })
	for _, library := range []string{"open", "hidden"} {
		for _, query := range []string{
			`INSERT INTO libraries(id,name) VALUES (?1||'-libraries',?1)`,
			`INSERT INTO series(id,library_id,title,path) VALUES (?1||'-series',?1||'-libraries',?1,'/'||?1)`,
			`INSERT INTO volumes(id,series_id,title,volume_number,path) VALUES (?1||'-volumes',?1||'-series',?1,1,'/'||?1||'/v')`,
			`INSERT INTO volumes(id,series_id,parent_id,title,volume_number,path) VALUES (?1||'-nested',?1||'-series',?1||'-volumes',?1,2,'/'||?1||'/v/n')`,
			`INSERT INTO chapters(id,volume_id,title,chapter_number,path,page_count) VALUES (?1||'-chapters',?1||'-volumes',?1,1,'/'||?1||'/v/c.cbz',1)`,
			`INSERT INTO pages(id,chapter_id,page_number,path) VALUES (?1||'-pages',?1||'-chapters',1,'1.jpg')`,
		} {
			if _, err := database.DB.Exec(query, library); err != nil {
				t.Fatal(err)
			}
		}
	}
	image := filepath.Join(dir, "character.jpg")
	if err := os.WriteFile(image, []byte("image"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec(`INSERT INTO series_characters(id,series_id,name,normalized_name,image_path) SELECT title||'-characters',id,title,title,? FROM series`, image); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{DataDir: dir, PluginDir: filepath.Join(dir, "plugins"), JWTSecret: "test-secret"}
	auth := service.NewAuthService(repository.NewUserRepository(), repository.NewSessionRepository(), cfg)
	if _, err := auth.CreateUser("reader", "Reader", "password123", model.RoleUser, true, []string{"open-libraries"}); err != nil {
		t.Fatal(err)
	}
	tokens, err := auth.Login(&service.LoginRequest{Username: "reader", Password: "password123"}, &service.LoginContext{})
	if err != nil {
		t.Fatal(err)
	}

	logger.ConfigDefault.Next = func(*fiber.Ctx) bool { return true } // 요청 로그를 출력하지 않는다.
	ctx, cancel := context.WithCancel(context.Background())
	app, fileScanner := newApp(ctx, cfg)
	t.Cleanup(func() {
		cancel()
		fileScanner.StopWatcher()
		fileScanner.StopScheduler()
	})
	return app, tokens.AccessToken
}
