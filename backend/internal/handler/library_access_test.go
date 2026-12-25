package handler

import (
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"

	"github.com/aha-hyeong/kumiho/backend/internal/config"
	"github.com/aha-hyeong/kumiho/backend/internal/database"
	"github.com/aha-hyeong/kumiho/backend/internal/model"
	"github.com/aha-hyeong/kumiho/backend/internal/repository"
	"github.com/aha-hyeong/kumiho/backend/internal/service"
	"github.com/aha-hyeong/kumiho/backend/internal/sse"
)

// newLibraryAccessTestApp 라이브러리 open과 secret에 시리즈, 볼륨(-v), 챕터(-c)가 하나씩 들어 있다.
// 볼륨 ID를 시리즈로 찾는 것처럼 종류를 잘못 넘기는 실수가 드러나도록 ID를 서로 다르게 둔다.
// reader는 open만, other는 secret만 볼 수 있고 master는 모두 볼 수 있다. 요청한 사용자는 X-Test-User 헤더로 정한다.
func newLibraryAccessTestApp(t *testing.T) *fiber.App {
	t.Helper()
	if err := database.Connect(filepath.Join(t.TempDir(), "access.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close(); database.DB = nil })
	execLibraryAccessSQL(t,
		`INSERT INTO users(id,username,nickname,password_hash,role) VALUES ('master','master','master','test','MASTER'),('reader','reader','reader','test','USER'),('other','other','other','test','USER')`,
		`INSERT INTO libraries(id,name) VALUES ('open','Open'),('secret','Secret')`,
		`INSERT INTO user_libraries(user_id,library_id) VALUES ('reader','open'),('other','secret')`,
		`INSERT INTO series(id,library_id,title,path,extension) VALUES ('open','open','Open series','/open','TXT'),('secret','secret','Secret series','/secret','TXT')`,
		`INSERT INTO volumes(id,series_id,title,volume_number,path) VALUES ('open-v','open','Open volume',1,'/open/v'),('secret-v','secret','Secret volume',1,'/secret/v')`,
		`INSERT INTO chapters(id,volume_id,title,chapter_number,path,page_count) VALUES ('open-c','open-v','Open chapter',1,'/open/v/c.txt',10),('secret-c','secret-v','Secret chapter',1,'/secret/v/c.txt',10)`,
	)

	progressRepo, viewerSessionRepo := repository.NewReadingProgressRepository(), repository.NewViewerSessionRepository()
	seriesRepo, volumeRepo, chapterRepo := repository.NewSeriesRepository(), repository.NewVolumeRepository(), repository.NewChapterRepository()
	completionRepo, libraryRepo, settingRepo := repository.NewVolumeCompletionRepository(), repository.NewLibraryRepository(), repository.NewSettingRepository()
	auth := service.NewAuthService(repository.NewUserRepository(), repository.NewSessionRepository(), &config.Config{})
	enrich := service.NewSeriesEnrichService(seriesRepo, chapterRepo, volumeRepo)

	app := fiber.New(fiber.Config{ErrorHandler: func(c *fiber.Ctx, err error) error {
		// cmd/server/main.go의 ErrorHandler와 같은 응답 형식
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
		c.Locals("sessionID", "session")
		return c.Next()
	})
	series := &SeriesHandler{seriesRepo: seriesRepo, volumeRepo: volumeRepo, chapterRepo: chapterRepo, libraryRepo: libraryRepo, settingRepo: settingRepo, authService: auth, seriesEnrichSvc: enrich}
	app.Get("/libraries/:libraryId/series", series.ListByLibrary)
	app.Post("/series/extensions/batch", series.BatchGetExtensions)
	app.Patch("/series/:id", series.UpdateSeries)
	progress := NewProgressHandler(progressRepo, viewerSessionRepo, seriesRepo, auth, volumeRepo, chapterRepo, completionRepo, repository.NewChapterCompletionRepository(), sse.NewHub(), enrich, libraryRepo, settingRepo)
	app.Get("/series/:seriesId/progress", progress.GetProgress)
	app.Patch("/series/:seriesId/progress", progress.UpdateProgress)
	app.Post("/series/:seriesId/progress/compare", progress.CompareProgress)
	app.Post("/series/:seriesId/complete", progress.MarkSeriesComplete)
	app.Get("/reading-progress", progress.GetAllProgress)
	app.Get("/reading-progress/recent", progress.GetRecentProgress)
	app.Post("/reading-progress/update", progress.UpdateProgressWSReplacement)
	app.Post("/reading-progress/sync", progress.SyncProgress)
	app.Post("/viewer/start", progress.StartViewing)
	app.Post("/viewer/resume-check", progress.ResumeCheck)
	stats := NewStatsHandler(progressRepo, completionRepo, viewerSessionRepo, auth)
	app.Get("/stats/personal", stats.GetPersonalStats)
	app.Post("/stats/heartbeat", stats.UpdateReadingTime)
	return app
}

func execLibraryAccessSQL(t *testing.T, queries ...string) {
	t.Helper()
	for _, query := range queries {
		if _, err := database.DB.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
}

func queryLibraryAccessString(t *testing.T, query string) string {
	t.Helper()
	var value string
	if err := database.DB.QueryRow(query).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func libraryAccessRequest(t *testing.T, app *fiber.App, userID, method, path, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-User", userID)
	res, err := app.Test(req, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	content, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(content)
}

// 경로의 시리즈에 접근할 수 있어도 본문으로 다른 라이브러리의 볼륨이나 챕터를 지정할 수 없어야 한다.
func TestBodyIDsOfHiddenLibraryAreRefused(t *testing.T) {
	const progressRows = `SELECT COUNT(*) FROM reading_progress`
	for _, tt := range []struct {
		name, method, path string
		hidden             []string
		visible            string
		written            string
	}{
		{"series progress", "PATCH", "/series/open/progress", []string{
			`{"chapter_id":"secret-c","current_page":10,"total_pages":99,"progress_percent":100}`,
			`{"chapter_id":"open-c","volume_id":"secret-v","current_page":10,"total_pages":10,"progress_percent":100}`,
		}, `{"chapter_id":"open-c","volume_id":"open-v","current_page":1,"total_pages":10}`, progressRows},
		{"progress update", "POST", "/reading-progress/update", []string{
			`{"series_id":"open","chapter_id":"secret-c","current_page":10}`,
			`{"series_id":"secret","chapter_id":"open-c","current_page":10}`,
		}, `{"series_id":"open","chapter_id":"open-c","current_page":1}`, progressRows},
		{"viewer start", "POST", "/viewer/start", []string{
			`{"series_id":"secret"}`, `{"chapter_id":" secret-c "}`,
		}, `{"series_id":"open","chapter_id":"open-c"}`, `SELECT COUNT(*) FROM viewer_sessions`},
		{"viewer resume check", "POST", "/viewer/resume-check", []string{
			`{"series_id":"secret"}`, `{"chapter_id":" secret-c "}`,
		}, `{"series_id":"open","chapter_id":"open-c"}`, `SELECT COUNT(*) FROM viewer_sessions`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			app := newLibraryAccessTestApp(t)
			for _, body := range tt.hidden {
				if status, got := libraryAccessRequest(t, app, "reader", tt.method, tt.path, body); status != 403 || got != `{"error":"access denied"}` {
					t.Errorf("%s got status %d with body %q, want 403", body, status, got)
				}
			}
			if rows := queryLibraryAccessString(t, tt.written); rows != "0" {
				t.Errorf("refused requests wrote %s rows", rows)
			}
			if got := queryLibraryAccessString(t, `SELECT page_count FROM chapters WHERE id = 'secret-c'`); got != "10" {
				t.Errorf("refused request changed the page count to %s", got)
			}
			if status, got := libraryAccessRequest(t, app, "reader", tt.method, tt.path, tt.visible); status != 200 {
				t.Errorf("%s got status %d with body %q, want 200", tt.visible, status, got)
			}
			if rows := queryLibraryAccessString(t, tt.written); rows != "1" {
				t.Errorf("allowed request wrote %s rows, want 1", rows)
			}
		})
	}
}

func TestHeartbeatRefusedForHiddenLibrary(t *testing.T) {
	app := newLibraryAccessTestApp(t)
	execLibraryAccessSQL(t, `INSERT INTO reading_progress(id,user_id,series_id,volume_id,chapter_id,current_page) VALUES ('1','reader','open','open-v','open-c',1),('2','reader','secret','secret-v','secret-c',1)`)
	for _, body := range []string{`{"series_id":"secret","seconds":30}`, `{"series_id":"secret","chapter_id":"secret-c","seconds":30}`} {
		if status, got := libraryAccessRequest(t, app, "reader", "POST", "/stats/heartbeat", body); status != 403 || got != `{"error":"access denied"}` {
			t.Errorf("%s got status %d with body %q, want 403", body, status, got)
		}
	}
	if status, got := libraryAccessRequest(t, app, "reader", "POST", "/stats/heartbeat", `{"series_id":"open","chapter_id":"open-c","seconds":30}`); status != 200 {
		t.Errorf("allowed heartbeat got status %d with body %q, want 200", status, got)
	}
	if got := queryLibraryAccessString(t, `SELECT group_concat(series_id || '=' || read_time_seconds) FROM (SELECT * FROM reading_progress ORDER BY id)`); got != "open=30,secret=0" {
		t.Errorf("reading time = %s", got)
	}
}

func TestSyncProgressSkipsItemsOfHiddenLibrary(t *testing.T) {
	app := newLibraryAccessTestApp(t)
	status, got := libraryAccessRequest(t, app, "reader", "POST", "/reading-progress/sync", `{"items":[
		{"series_id":"secret","volume_id":"open-v","chapter_id":"open-c","current_page":1,"total_pages":10},
		{"series_id":"secret","volume_id":"secret-v","chapter_id":"secret-c","current_page":1,"total_pages":10},
		{"series_id":"open","volume_id":"open-v","chapter_id":"secret-c","current_page":1,"total_pages":10},
		{"series_id":"open","volume_id":"secret-v","chapter_id":"open-c","current_page":1,"total_pages":10},
		{"series_id":"open","volume_id":"open-v","chapter_id":"open-c","current_page":1,"total_pages":10}
	]}`)
	if want := `{"errors":["secret: access denied","secret: access denied","open: access denied","open: access denied"],"message":"sync completed","synced":1}`; status != 200 || got != want {
		t.Errorf("got status %d with body %s, want %s", status, got, want)
	}
	if rows := queryLibraryAccessString(t, `SELECT group_concat(series_id || volume_id || chapter_id) FROM reading_progress`); rows != "openopen-vopen-c" {
		t.Errorf("saved rows = %s", rows)
	}
}

// 접근 권한이 없어진 뒤에도 좋아요와 읽은 기록은 남으므로, 목록에서 그 라이브러리의 시리즈를 빼야 한다.
func TestListsLeaveOutHiddenLibraries(t *testing.T) {
	app := newLibraryAccessTestApp(t)
	for _, userID := range []string{"master", "reader"} {
		execLibraryAccessSQL(t,
			`INSERT INTO user_bookmarks(user_id,series_id) VALUES ('`+userID+`','open'),('`+userID+`','secret')`,
			`INSERT INTO reading_progress(id,user_id,series_id,volume_id,chapter_id,current_page,progress_percent,read_time_seconds,updated_at) VALUES
				('`+userID+`1','`+userID+`','open','open-v','open-c',1,10,60,datetime('now','-3 days')),
				('`+userID+`2','`+userID+`','secret','secret-v','secret-c',1,10,90,datetime('now','-1 day'))`,
		)
	}
	execLibraryAccessSQL(t, `INSERT INTO daily_activity(user_id,series_id,date,pages_read) SELECT user_id,series_id,strftime('%Y-%m-%d',updated_at,'localtime'),1 FROM reading_progress`)
	titles := func(items []any, key string) []string {
		result := []string{}
		for _, item := range items {
			fields, _ := item.(map[string]any)
			title, _ := fields[key].(string)
			result = append(result, title)
		}
		return result
	}
	for _, tt := range []struct {
		name, method, path, body string
		read                     func(map[string]any) []string
		master, reader           []string
	}{
		{"favorites", "GET", "/libraries/system-likes/series", "", func(body map[string]any) []string {
			list, _ := body["series"].([]any)
			return titles(list, "title")
		}, []string{"Open series", "Secret series"}, []string{"Open series"}},
		{"recent", "GET", "/reading-progress/recent", "", func(body map[string]any) []string {
			list, _ := body["recent_progress"].([]any)
			return titles(list, "series_title")
		}, []string{"Secret series", "Open series"}, []string{"Open series"}},
		{"recent is filtered before the limit", "GET", "/reading-progress/recent?limit=1", "", func(body map[string]any) []string {
			list, _ := body["recent_progress"].([]any)
			return titles(list, "series_title")
		}, []string{"Secret series"}, []string{"Open series"}},
		{"all progress", "GET", "/reading-progress", "", func(body map[string]any) []string {
			list, _ := body["reading_progress"].([]any)
			return titles(list, "series_id")
		}, []string{"secret", "open"}, []string{"open"}},
		{"top series", "GET", "/stats/personal", "", func(body map[string]any) []string {
			list, _ := body["top_series"].([]any)
			return titles(list, "title")
		}, []string{"Secret series", "Open series"}, []string{"Open series"}},
		{"daily activity", "GET", "/stats/personal", "", func(body map[string]any) []string {
			result := []string{}
			days, _ := body["daily_activity"].([]any)
			for _, day := range days {
				fields, _ := day.(map[string]any)
				list, _ := fields["series"].([]any)
				result = append(result, titles(list, "title")...)
			}
			return result
		}, []string{"Open series", "Secret series"}, []string{"Open series"}},
		{"extensions", "POST", "/series/extensions/batch", `{"series_ids":["open","secret"]}`, func(body map[string]any) []string {
			extensions, _ := body["extensions"].(map[string]any)
			result := []string{}
			for _, id := range []string{"open", "secret"} {
				if _, ok := extensions[id]; ok {
					result = append(result, id)
				}
			}
			return result
		}, []string{"open", "secret"}, []string{"open"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for userID, want := range map[string][]string{"master": tt.master, "reader": tt.reader} {
				status, content := libraryAccessRequest(t, app, userID, tt.method, tt.path, tt.body)
				var body map[string]any
				if err := json.Unmarshal([]byte(content), &body); err != nil || status != 200 {
					t.Fatalf("%s got status %d with body %q (%v)", userID, status, content, err)
				}
				if got := tt.read(body); !reflect.DeepEqual(got, want) {
					t.Errorf("%s sees %q, want %q", userID, got, want)
				}
			}
		})
	}
}

// 이어 보기와 전체 진행도 목록은 기록에 적힌 볼륨과 챕터의 정보도 보여 준다. 기록에는 서로 다른 시리즈의
// ID가 섞여 있을 수 있으므로, 하나라도 접근할 수 없는 라이브러리의 것이면 그 기록을 빼야 한다.
func TestProgressListsCheckEveryIDOfRecord(t *testing.T) {
	app := newLibraryAccessTestApp(t)
	execLibraryAccessSQL(t,
		`INSERT INTO series(id,library_id,title,path) VALUES ('other','open','Other series','/other')`,
		`INSERT INTO volumes(id,series_id,title,volume_number,path) VALUES ('other-v','other','Other volume',1,'/other/v')`,
		`INSERT INTO chapters(id,volume_id,title,chapter_number,path) VALUES ('other-c','other-v','Other chapter',1,'/other/v/c.txt')`,
	)
	for _, tt := range []struct {
		name, ids string
		visible   bool
	}{
		{"one series", `'open','open-v','open-c'`, true},
		{"no volume", `'open',NULL,'open-c'`, true},
		{"two visible series", `'open','other-v','other-c'`, true},
		{"hidden series", `'secret','open-v','open-c'`, false},
		{"hidden volume", `'open','secret-v','open-c'`, false},
		{"hidden chapter", `'open','open-v','secret-c'`, false},
		{"no volume and hidden chapter", `'open',NULL,'secret-c'`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			execLibraryAccessSQL(t,
				`DELETE FROM reading_progress`,
				`INSERT INTO reading_progress(id,user_id,series_id,volume_id,chapter_id) VALUES ('1','master',`+tt.ids+`),('2','reader',`+tt.ids+`)`,
			)
			for _, path := range []string{"/reading-progress/recent", "/reading-progress"} {
				for userID, visible := range map[string]bool{"master": true, "reader": tt.visible} {
					status, got := libraryAccessRequest(t, app, userID, "GET", path, "")
					if status != 200 || strings.Contains(got, `"chapter_id"`) != visible {
						t.Errorf("%s: %s got status %d with body %s, want the record shown: %v", path, userID, status, got, visible)
					}
				}
			}
		})
	}
}

// 화면은 시리즈의 진행도가 알려 주는 챕터를 연다. 시리즈 ID만 같고 챕터는 다른 시리즈의 것인 기록을 쓰면
// 숨긴 권과 화의 번호가 나가고, 시리즈를 열 때 접근할 수 없는 챕터로 이동한다.
func TestSeriesProgressUsesOnlyItsChapters(t *testing.T) {
	app := newLibraryAccessTestApp(t)
	execLibraryAccessSQL(t,
		`UPDATE volumes SET volume_number = 321 WHERE id = 'secret-v'`,
		`UPDATE chapters SET chapter_number = 654 WHERE id = 'secret-c'`,
		`INSERT INTO reading_progress(id,user_id,series_id,volume_id,chapter_id,current_page,updated_at) VALUES
			('1','reader','open','secret-v','open-c',7,datetime('now','-1 day')),
			('2','reader','open','secret-v','secret-c',8,datetime('now'))`,
	)
	for method, path := range map[string]string{"GET": "/series/open/progress", "POST": "/series/open/progress/compare"} {
		status, got := libraryAccessRequest(t, app, "reader", method, path, `{}`)
		if status != 200 {
			t.Errorf("%s got status %d with body %s, want 200", path, status, got)
		}
		for _, want := range []string{`"current_page":7`, `"volume_id":"open-v"`, `"chapter_id":"open-c"`} {
			if !strings.Contains(got, want) {
				t.Errorf("%s does not have %s: %s", path, want, got)
			}
		}
		for _, hidden := range []string{`secret`, `volume_number":321`, `chapter_number":654`} {
			if strings.Contains(got, hidden) {
				t.Errorf("%s shows %s of the hidden library: %s", path, hidden, got)
			}
		}
	}
}

// 시리즈를 완독 처리하면 챕터의 페이지 수를 기록에 옮긴다. 시리즈 ID만 같고 챕터는 다른 시리즈의 것인
// 기록까지 바꾸면 숨긴 챕터의 정보가 사용자의 기록에 들어간다.
func TestCompletingSeriesChangesOnlyItsChapters(t *testing.T) {
	app := newLibraryAccessTestApp(t)
	execLibraryAccessSQL(t, `INSERT INTO reading_progress(id,user_id,series_id,volume_id,chapter_id,current_page,total_pages) VALUES ('1','reader','open','open-v','open-c',1,5),('2','reader','open','secret-v','secret-c',1,5)`)
	if status, got := libraryAccessRequest(t, app, "reader", "POST", "/series/open/complete", ""); status != 200 {
		t.Fatalf("got status %d with body %q, want 200", status, got)
	}
	if got := queryLibraryAccessString(t, `SELECT group_concat(chapter_id || '=' || current_page || '/' || total_pages) FROM (SELECT * FROM reading_progress ORDER BY id)`); got != "open-c=10/10,secret-c=1/5" {
		t.Errorf("records = %s", got)
	}
}

// 좋아요는 사용자마다 따로 저장되지만 나머지 정보는 모두가 함께 보므로 MASTER만 바꿀 수 있다.
func TestUpdateSeriesSharedFieldsRequireMaster(t *testing.T) {
	app := newLibraryAccessTestApp(t)
	const title = `SELECT title FROM series WHERE id = 'open'`
	const favorites = `SELECT COUNT(*) FROM user_bookmarks WHERE user_id = 'reader'`

	if status, got := libraryAccessRequest(t, app, "reader", "PATCH", "/series/open", `{"is_bookmarked":true}`); status != 200 {
		t.Errorf("favorite got status %d with body %q, want 200", status, got)
	}
	for _, body := range []string{`{"title":"Changed"}`, `{"is_bookmarked":false,"title":"Changed"}`, `{"description":"Changed"}`, `{}`} {
		if status, got := libraryAccessRequest(t, app, "reader", "PATCH", "/series/open", body); status != 403 || got != `{"error":"access denied"}` {
			t.Errorf("%s got status %d with body %q, want 403", body, status, got)
		}
	}
	if gotTitle, gotFavorites := queryLibraryAccessString(t, title), queryLibraryAccessString(t, favorites); gotTitle != "Open series" || gotFavorites != "1" {
		t.Errorf("after refused edits title = %q and favorites = %s", gotTitle, gotFavorites)
	}

	if status, got := libraryAccessRequest(t, app, "master", "PATCH", "/series/open", `{"title":"Changed"}`); status != 200 {
		t.Errorf("master got status %d with body %q, want 200", status, got)
	}
	if got := queryLibraryAccessString(t, title); got != "Changed" {
		t.Errorf("title = %q, want the master's change", got)
	}
}
