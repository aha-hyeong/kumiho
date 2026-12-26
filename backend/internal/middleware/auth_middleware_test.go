package middleware

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aha-hyeong/kumiho/backend/internal/config"
	"github.com/aha-hyeong/kumiho/backend/internal/database"
	"github.com/aha-hyeong/kumiho/backend/internal/model"
	"github.com/aha-hyeong/kumiho/backend/internal/repository"
	"github.com/aha-hyeong/kumiho/backend/internal/service"
	"github.com/gofiber/fiber/v2"
	"github.com/golang-jwt/jwt/v5"
	sqlite3 "github.com/mattn/go-sqlite3"
)

type sessionSQLCounts struct {
	armed          atomic.Bool
	selects        atomic.Int64
	updates        atomic.Int64
	ready          chan struct{}
	updateEntered  chan struct{}
	releaseUpdate  chan struct{}
	updateFinished chan struct{}
}

var sessionDriverSequence atomic.Uint64

type sessionCountDriver struct{ counts *sessionSQLCounts }

func (d sessionCountDriver) Open(name string) (driver.Conn, error) {
	conn, err := (&sqlite3.SQLiteDriver{}).Open(name)
	if err != nil {
		return nil, err
	}
	return &sessionCountConn{SQLiteConn: conn.(*sqlite3.SQLiteConn), counts: d.counts}, nil
}

type sessionCountConn struct {
	*sqlite3.SQLiteConn
	counts *sessionSQLCounts
}

func (c *sessionCountConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.counts.armed.Load() && strings.Contains(query, "FROM sessions WHERE id = ?") {
		if c.counts.selects.Add(1) == 20 {
			close(c.counts.ready)
		}
	}
	return c.SQLiteConn.QueryContext(ctx, query, args)
}

func (c *sessionCountConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.counts.armed.Load() && strings.HasPrefix(query, "UPDATE sessions SET last_active_at") {
		first := c.counts.updates.Add(1) == 1
		if first {
			close(c.counts.updateEntered)
		}
		// Hold the write until at least 20 session SELECTs have started.
		select {
		case <-c.counts.ready:
		case <-time.After(5 * time.Second):
		}
		<-c.counts.releaseUpdate
		result, err := c.SQLiteConn.ExecContext(ctx, query, args)
		if first {
			close(c.counts.updateFinished)
		}
		return result, err
	}
	return c.SQLiteConn.ExecContext(ctx, query, args)
}

func TestProtectedSessionReuseAndThrottle(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "auth.db")
	if err := database.Connect(dbPath); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	counts := &sessionSQLCounts{
		ready: make(chan struct{}), updateEntered: make(chan struct{}),
		releaseUpdate: make(chan struct{}), updateFinished: make(chan struct{}),
	}
	release := sync.OnceFunc(func() { close(counts.releaseUpdate) })
	defer release()
	driverName := fmt.Sprintf("auth-session-count-%d", sessionDriverSequence.Add(1))
	sql.Register(driverName, sessionCountDriver{counts: counts})
	countDB, openErr := sql.Open(driverName, dbPath+"?_foreign_keys=on&_busy_timeout=30000&_journal_mode=WAL")
	if openErr != nil {
		t.Fatal(openErr)
	}
	database.DB = countDB
	t.Cleanup(func() { _ = database.Close(); database.DB = nil })
	auth := service.NewAuthService(repository.NewUserRepository(), repository.NewSessionRepository(), &config.Config{JWTSecret: "test-secret"})
	tokens, registerErr := auth.Register(&service.RegisterRequest{Username: "admin", Nickname: "Admin", Password: "password123"}, &service.LoginContext{UserAgent: "test", IPAddress: "127.0.0.1"})
	if registerErr != nil {
		t.Fatal(registerErr)
	}
	claims, validateErr := auth.ValidateToken(tokens.AccessToken)
	if validateErr != nil {
		t.Fatal(validateErr)
	}
	sid := claims["sid"].(string)
	app := fiber.New()
	app.Get("/protected", NewAuthMiddleware(auth).Protected(), func(c *fiber.Ctx) error {
		session, _ := c.Locals("session").(*model.Session)
		if session != nil && (session.ID != c.Locals("deviceID") || session.UserID != c.Locals("userID")) {
			return c.SendStatus(500)
		}
		return c.SendStatus(204)
	})
	request := func(token string) int {
		t.Helper()
		req := httptest.NewRequest("GET", "/protected", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := app.Test(req, -1)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	assertStatus := func(token string, want int) {
		t.Helper()
		if got := request(token); got != want {
			t.Fatalf("status = %d, want %d", got, want)
		}
	}
	readActivity := func() time.Time {
		t.Helper()
		var ts time.Time
		if err := database.DB.QueryRow(`SELECT last_active_at FROM sessions WHERE id=?`, sid).Scan(&ts); err != nil {
			t.Fatal(err)
		}
		return ts
	}
	assertStatus("", 401)
	assertStatus("malformed", 401)
	assertStatus(tokens.AccessToken, 204)
	initial := readActivity()
	assertStatus(tokens.AccessToken, 204)
	if !readActivity().Equal(initial) {
		t.Fatal("activity updated for recent session")
	}
	if _, err := database.DB.Exec(`UPDATE sessions SET last_active_at=datetime('now', '-6 minutes') WHERE id=?`, sid); err != nil {
		t.Fatal(err)
	}
	staleSession, staleErr := auth.GetSessionByID(sid)
	if staleErr != nil {
		t.Fatal(staleErr)
	}
	counts.armed.Store(true)
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := request(tokens.AccessToken); got != 204 {
				t.Errorf("concurrent status = %d", got)
			}
		}()
	}
	responsesDone := make(chan struct{})
	go func() { wg.Wait(); close(responsesDone) }()
	select {
	case <-counts.updateEntered:
	case <-time.After(5 * time.Second):
		release()
		<-responsesDone
		t.Fatal("activity UPDATE was not reached")
	}
	select {
	case <-responsesDone: // Every handler must finish while the activity UPDATE is blocked.
	case <-time.After(3 * time.Second):
		release()
		<-responsesDone
		t.Fatal("protected responses waited for activity UPDATE")
	}
	// Each request validates its session; extra SELECTs are activity freshness
	// rechecks for stale snapshots, not a replacement for validity checks.
	if got := counts.selects.Load(); got < 20 || got > 40 {
		t.Errorf("session SELECTs = %d, want 20 validity checks plus at most 20 activity rechecks", got)
	}
	if got := counts.updates.Load(); got != 1 {
		t.Errorf("activity UPDATE statements = %d, want 1", got)
	}
	t.Logf("20 protected requests: session SELECTs=%d activity UPDATEs=%d", counts.selects.Load(), counts.updates.Load())
	release()
	select {
	case <-counts.updateFinished:
	case <-time.After(5 * time.Second):
		t.Fatal("background activity UPDATE did not complete")
	}
	counts.armed.Store(false)
	// A request that validated before the first write may reach the touch later.
	// Keep trying until a new activity recheck SELECT runs (not merely a join
	// of the first flight), then ensure the old snapshot creates no new UPDATE.
	before := counts.updates.Load()
	previousSelects := counts.selects.Load()
	counts.armed.Store(true)
	deadline := time.Now().Add(2 * time.Second)
	for counts.selects.Load() == previousSelects && time.Now().Before(deadline) {
		auth.UpdateSessionLastActive(staleSession)
		time.Sleep(2 * time.Millisecond)
	}
	if counts.selects.Load() == previousSelects {
		t.Error("late stale snapshot did not recheck activity")
	}
	if got := counts.updates.Load(); got != before {
		t.Errorf("late stale snapshot issued %d additional activity UPDATEs, want 0", got-before)
	}
	counts.armed.Store(false)
	if time.Since(readActivity()) > time.Minute {
		t.Fatal("stale activity not updated")
	}
	otherClaims := jwt.MapClaims{"sub": "other-user", "sid": sid, "type": "access", "exp": time.Now().Add(time.Hour).Unix()}
	otherToken, signErr := jwt.NewWithClaims(jwt.SigningMethodHS256, otherClaims).SignedString([]byte("test-secret"))
	if signErr != nil {
		t.Fatal(signErr)
	}
	assertStatus(otherToken, 401)
	if _, err := database.DB.Exec(`UPDATE sessions SET expires_at=datetime('now', '-1 hour') WHERE id=?`, sid); err != nil {
		t.Fatal(err)
	}
	assertStatus(tokens.AccessToken, 401)
	if _, err := database.DB.Exec(`UPDATE sessions SET expires_at=datetime('now', '+1 hour') WHERE id=?`, sid); err != nil {
		t.Fatal(err)
	}
	if err := auth.RevokeSessionByAdmin(sid); err != nil {
		t.Fatal(err)
	}
	assertStatus(tokens.AccessToken, 401)
}

// 서버를 JWT_SECRET 값마다 시작해, 이 서버가 로그인할 때 발급한 토큰만 받는지 확인한다.
func TestProtectedAcceptsOnlyIssuedTokens(t *testing.T) {
	published := []string{
		"your-super-secret-key-change-in-production",
		"your_secret_key",
		"change-this-to-a-long-random-secret",
	}
	for _, value := range append([]string{"", "my-own-secret"}, published...) {
		t.Run("JWT_SECRET="+value, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("DATA_DIR", dir)
			t.Setenv("JWT_SECRET", value)
			if err := database.Connect(filepath.Join(dir, "auth.db")); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = database.Close(); database.DB = nil })
			startServer := func() (*service.AuthService, *config.Config, func(token string) int) {
				t.Helper()
				cfg, err := config.Load()
				if err != nil {
					t.Fatal(err)
				}
				auth := service.NewAuthService(repository.NewUserRepository(), repository.NewSessionRepository(), cfg)
				app := fiber.New()
				app.Get("/protected", NewAuthMiddleware(auth).Protected(), func(c *fiber.Ctx) error { return c.SendStatus(204) })
				return auth, cfg, func(token string) int {
					t.Helper()
					req := httptest.NewRequest("GET", "/protected", nil)
					req.Header.Set("Authorization", "Bearer "+token)
					res, err := app.Test(req, -1)
					if err != nil {
						t.Fatal(err)
					}
					_ = res.Body.Close()
					return res.StatusCode
				}
			}

			auth, cfg, request := startServer()
			tokens, err := auth.Register(&service.RegisterRequest{Username: "admin", Nickname: "Admin", Password: "password123"}, &service.LoginContext{})
			if err != nil {
				t.Fatal(err)
			}
			if got := request(tokens.AccessToken); got != 204 {
				t.Fatalf("issued token = %d, want 204", got)
			}

			claims, err := auth.ValidateToken(tokens.AccessToken)
			if err != nil {
				t.Fatal(err)
			}
			sign := func(key string) string {
				t.Helper()
				token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(key))
				if err != nil {
					t.Fatal(err)
				}
				return token
			}
			for _, key := range published {
				if got := request(sign(key)); got != 401 {
					t.Errorf("token signed with %q = %d, want 401", key, got)
				}
			}
			delete(claims, "sid")
			if got := request(sign(cfg.JWTSecret)); got != 401 {
				t.Errorf("token without a session ID = %d, want 401", got)
			}

			// 다시 시작해도 로그인이 유지된다.
			auth, _, request = startServer()
			if got := request(tokens.AccessToken); got != 204 {
				t.Errorf("issued token after a restart = %d, want 204", got)
			}
			if _, err := auth.RefreshToken(tokens.RefreshToken); err != nil {
				t.Errorf("renewing the login after a restart: %v", err)
			}
		})
	}
}
