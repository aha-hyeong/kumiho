package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/golang-jwt/jwt/v5"

	"github.com/aha-hyeong/kumiho/backend/internal/config"
	"github.com/aha-hyeong/kumiho/backend/internal/database"
	"github.com/aha-hyeong/kumiho/backend/internal/middleware"
	"github.com/aha-hyeong/kumiho/backend/internal/model"
	"github.com/aha-hyeong/kumiho/backend/internal/repository"
	"github.com/aha-hyeong/kumiho/backend/internal/service"
	"github.com/aha-hyeong/kumiho/backend/internal/sse"
)

const authTestPassword = "password123"

type authTestServer struct {
	t   *testing.T
	app *fiber.App
	hub *sse.Hub
	// 이름 → 사용자 ID (admin은 MASTER, reader는 USER)
	users map[string]string
}

func newAuthTestServer(t *testing.T) *authTestServer {
	t.Helper()
	if err := database.Connect(filepath.Join(t.TempDir(), "kumiho.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close(); database.DB = nil })

	cfg := &config.Config{JWTSecret: "test-secret"}
	auth := service.NewAuthService(repository.NewUserRepository(), repository.NewSessionRepository(), cfg)
	hub := sse.NewHub()
	go hub.Run()
	server := &authTestServer{t: t, app: fiber.New(), hub: hub, users: map[string]string{}}
	for name, role := range map[string]model.Role{"admin": model.RoleMaster, "reader": model.RoleUser} {
		user, err := auth.CreateUser(name, name, authTestPassword, role, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		server.users[name] = user.ID
	}

	authHandler := NewAuthHandler(auth, cfg, hub)
	userHandler := NewUserHandler(auth, hub)
	protected := middleware.NewAuthMiddleware(auth).Protected()
	server.app.Post("/auth/login", authHandler.Login)
	server.app.Post("/auth/refresh", authHandler.Refresh)
	server.app.Post("/auth/logout", authHandler.Logout)
	server.app.Get("/auth/me", protected, authHandler.Me)
	server.app.Put("/auth/me/password", protected, authHandler.ChangePassword)
	server.app.Put("/users/:id", protected, userHandler.Update)
	return server
}

// send 요청을 보낸다. accessToken이 비어 있으면 로그인하지 않은 요청이다.
func (s *authTestServer) send(method, path, accessToken, body string) *http.Response {
	s.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if accessToken != "" {
		req.Header.Set("Authorization", "Bearer "+accessToken)
	}
	res, err := s.app.Test(req, -1)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { _ = res.Body.Close() })
	return res
}

func (s *authTestServer) login(username string) (*service.TokenResponse, *http.Response) {
	s.t.Helper()
	res := s.send(http.MethodPost, "/auth/login", "", `{"username":"`+username+`","password":"`+authTestPassword+`"}`)
	var tokens service.TokenResponse
	if err := json.NewDecoder(res.Body).Decode(&tokens); err != nil || res.StatusCode != http.StatusOK {
		s.t.Fatalf("login %s: status = %d, err = %v", username, res.StatusCode, err)
	}
	return &tokens, res
}

func (s *authTestServer) refresh(refreshToken string) *http.Response {
	s.t.Helper()
	return s.send(http.MethodPost, "/auth/refresh", "", `{"refresh_token":"`+refreshToken+`"}`)
}

// letAnHourPass 마지막 갱신이 한 시간 전이었던 것처럼 만든다. 이때 갱신하면 refresh 토큰이 바뀐다.
func (s *authTestServer) letAnHourPass() {
	s.t.Helper()
	if _, err := database.DB.Exec(`UPDATE sessions SET expires_at = datetime(expires_at, '-1 hour')`); err != nil {
		s.t.Fatal(err)
	}
}

// connect 로그인한 세션의 실시간 연결을 연다.
func (s *authTestServer) connect(tokens *service.TokenResponse) *sse.Client {
	s.t.Helper()
	claims := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(tokens.AccessToken, claims); err != nil {
		s.t.Fatal(err)
	}
	client := sse.NewClient(s.hub, claims["sub"].(string), claims["sid"].(string), "", "", "", "")
	s.hub.Register(client)
	<-client.Message // 접속자 수 알림이 오면 등록이 끝난 것이다
	return client
}

func TestAuthCookiesExpireWithTheirTokens(t *testing.T) {
	server := newAuthTestServer(t)
	tokens, loginResponse := server.login("reader")
	server.letAnHourPass()
	refresh, sameRefresh := server.refresh(tokens.RefreshToken), server.refresh(tokens.RefreshToken)
	for name, res := range map[string]*http.Response{"login": loginResponse, "refresh": refresh, "same refresh again": sameRefresh} {
		lifetimes := map[string]time.Duration{}
		for _, cookie := range res.Cookies() {
			lifetimes[cookie.Name] = time.Until(cookie.Expires)
		}
		for cookie, want := range map[string]time.Duration{"access_token": time.Hour, "refresh_token": 14 * 24 * time.Hour} {
			if (lifetimes[cookie] - want).Abs() > time.Minute {
				t.Errorf("%s: %s cookie lasts %v, want %v", name, cookie, lifetimes[cookie], want)
			}
		}
	}
}

func TestRefreshClearsCookiesOnlyWhenSignInEnded(t *testing.T) {
	asIssued := func(jwt.MapClaims) {}
	for _, tt := range []struct {
		name    string
		prepare string              // 갱신하기 전에 데이터베이스에 할 일
		change  func(jwt.MapClaims) // 로그인할 때 받은 토큰과 다른 점
		status  int
		cleared bool
	}{
		{"session was signed out", `DELETE FROM sessions`, asIssued, http.StatusUnauthorized, true},
		{"user was deleted", `DELETE FROM users`, asIssued, http.StatusUnauthorized, true},
		{"expired token", ``, func(claims jwt.MapClaims) { claims["exp"] = time.Now().Add(-time.Minute).Unix() }, http.StatusUnauthorized, true},
		{"token without a session ID", ``, func(claims jwt.MapClaims) { delete(claims, "sid") }, http.StatusUnauthorized, true},
		{"older token of a session in use", ``, func(claims jwt.MapClaims) { claims["jti"] = "older" }, http.StatusUnauthorized, false},
		{"session cannot be saved", `CREATE TRIGGER broken BEFORE UPDATE ON sessions BEGIN SELECT RAISE(ABORT, 'broken'); END`, asIssued, http.StatusInternalServerError, false},
		{"session cannot be read", `UPDATE sessions SET refresh_token_hash = 'newer', browser = NULL`, asIssued, http.StatusInternalServerError, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := newAuthTestServer(t)
			tokens, _ := server.login("reader")
			claims := jwt.MapClaims{}
			if _, _, err := jwt.NewParser().ParseUnverified(tokens.RefreshToken, claims); err != nil {
				t.Fatal(err)
			}
			tt.change(claims)
			token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("test-secret"))
			if err != nil {
				t.Fatal(err)
			}
			server.letAnHourPass()
			if _, err := database.DB.Exec(tt.prepare); err != nil {
				t.Fatal(err)
			}

			res := server.refresh(token)
			if res.StatusCode != tt.status {
				t.Errorf("status = %d, want %d", res.StatusCode, tt.status)
			}
			cleared := map[string]bool{}
			for _, cookie := range res.Cookies() {
				cleared[cookie.Name] = cookie.Value == "" && cookie.Expires.Before(time.Now())
			}
			if cleared["access_token"] != tt.cleared || cleared["refresh_token"] != tt.cleared || (!tt.cleared && len(cleared) > 0) {
				t.Errorf("cookies = %v, want cleared = %v", res.Cookies(), tt.cleared)
			}
		})
	}
}

// 다른 탭이 갱신해 토큰이 바뀐 뒤 이전 토큰을 보내도, 로그아웃하면 그 세션이 끝나야 한다.
func TestLogoutEndsSessionAfterRefreshes(t *testing.T) {
	for refreshes := range 3 {
		t.Run(fmt.Sprintf("%d refreshes", refreshes), func(t *testing.T) {
			server := newAuthTestServer(t)
			signedOut, _ := server.login("reader")
			other, _ := server.login("reader")
			stream, otherStream := server.connect(signedOut), server.connect(other)
			latest := signedOut.RefreshToken
			for range refreshes {
				server.letAnHourPass()
				var renewed service.TokenResponse
				if err := json.NewDecoder(server.refresh(latest).Body).Decode(&renewed); err != nil || renewed.RefreshToken == latest {
					t.Fatalf("token was not replaced, err = %v", err)
				}
				latest = renewed.RefreshToken
			}

			req := httptest.NewRequest(http.MethodPost, "/auth/logout", http.NoBody)
			req.AddCookie(&http.Cookie{Name: "refresh_token", Value: signedOut.RefreshToken})
			res, err := server.app.Test(req, -1)
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()

			if !isClosedWithin(stream, 2*time.Second) {
				t.Error("realtime connection stays open")
			}
			if res := server.send(http.MethodGet, "/auth/me", signedOut.AccessToken, ""); res.StatusCode != http.StatusUnauthorized {
				t.Errorf("request status = %d, want %d", res.StatusCode, http.StatusUnauthorized)
			}
			for _, token := range []string{signedOut.RefreshToken, latest} {
				if res := server.refresh(token); res.StatusCode != http.StatusUnauthorized {
					t.Errorf("refresh status = %d, want %d", res.StatusCode, http.StatusUnauthorized)
				}
			}
			if isClosedWithin(otherStream, 50*time.Millisecond) || server.refresh(other.RefreshToken).StatusCode != http.StatusOK {
				t.Error("the sign-in on another device ended as well")
			}
		})
	}
}

func TestPasswordChangeEndsOtherSessions(t *testing.T) {
	all := []string{"admin 1", "admin 2", "reader 1", "reader 2"}
	for _, tt := range []struct {
		name    string
		prepare string // 요청하기 전에 데이터베이스에 할 일
		signer  string // 요청을 보낸 세션
		path    string
		body    string
		status  int
		want    []string // 남아야 하는 세션
	}{
		{"own password", ``, "reader 1", "/auth/me/password", `{"old_password":"password123","new_password":"changed-password"}`, 200, []string{"admin 1", "admin 2", "reader 1"}},
		{"own password with a wrong old password", ``, "reader 1", "/auth/me/password", `{"old_password":"wrong","new_password":"changed-password"}`, 401, all},
		{"another user's password", ``, "admin 1", "/users/reader", `{"nickname":"reader","role":"USER","password":"changed-password"}`, 200, []string{"admin 1", "admin 2"}},
		{"own password in user management", ``, "admin 1", "/users/admin", `{"nickname":"admin","role":"MASTER","password":"changed-password"}`, 200, []string{"admin 1", "reader 1", "reader 2"}},
		{"another user's nickname only", ``, "admin 1", "/users/reader", `{"nickname":"renamed","role":"USER"}`, 200, all},
		{"sessions cannot be deleted", `CREATE TRIGGER broken BEFORE DELETE ON sessions BEGIN SELECT RAISE(ABORT, 'broken'); END`, "reader 1", "/auth/me/password", `{"old_password":"password123","new_password":"changed-password"}`, 500, all},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := newAuthTestServer(t)
			tokens := map[string]*service.TokenResponse{}
			streams := map[string]*sse.Client{}
			for _, session := range all {
				username, _, _ := strings.Cut(session, " ")
				tokens[session], _ = server.login(username)
			}
			for _, session := range all {
				streams[session] = server.connect(tokens[session])
			}

			if _, err := database.DB.Exec(tt.prepare); err != nil {
				t.Fatal(err)
			}
			path := tt.path
			for name, id := range server.users {
				path = strings.Replace(path, "/users/"+name, "/users/"+id, 1)
			}
			if res := server.send(http.MethodPut, path, tokens[tt.signer].AccessToken, tt.body); res.StatusCode != tt.status {
				t.Fatalf("status = %d, want %d", res.StatusCode, tt.status)
			}

			for _, session := range all {
				kept := slices.Contains(tt.want, session)
				wantStatus, timeToClose := http.StatusUnauthorized, 2*time.Second
				if kept {
					wantStatus, timeToClose = http.StatusOK, 50*time.Millisecond
				}
				if closed := isClosedWithin(streams[session], timeToClose); closed == kept {
					t.Errorf("%s: realtime connection closed = %v, want %v", session, closed, !kept)
				}
				if res := server.send(http.MethodGet, "/auth/me", tokens[session].AccessToken, ""); res.StatusCode != wantStatus {
					t.Errorf("%s: request status = %d, want %d", session, res.StatusCode, wantStatus)
				}
				if res := server.refresh(tokens[session].RefreshToken); res.StatusCode != wantStatus {
					t.Errorf("%s: refresh status = %d, want %d", session, res.StatusCode, wantStatus)
				}
			}
			// 다른 세션이 끝난 사용자의 비밀번호만 바뀌어 있어야 한다.
			for name := range server.users {
				unchanged := slices.Contains(tt.want, name+" 1") && slices.Contains(tt.want, name+" 2")
				for password, want := range map[string]bool{authTestPassword: unchanged, "changed-password": !unchanged} {
					res := server.send(http.MethodPost, "/auth/login", "", `{"username":"`+name+`","password":"`+password+`"}`)
					if accepted := res.StatusCode == http.StatusOK; accepted != want {
						t.Errorf("%s: %q accepted = %v, want %v", name, password, accepted, want)
					}
				}
			}
		})
	}
}

// isClosedWithin 실시간 연결이 정해진 시간 안에 끊기는지 확인한다.
func isClosedWithin(client *sse.Client, limit time.Duration) bool {
	timeout := time.After(limit)
	for {
		select {
		case _, open := <-client.Message:
			if !open {
				return true
			}
		case <-timeout:
			return false
		}
	}
}
