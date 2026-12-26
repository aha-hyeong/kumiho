package service

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/aha-hyeong/kumiho/backend/internal/config"
	"github.com/aha-hyeong/kumiho/backend/internal/database"
	"github.com/aha-hyeong/kumiho/backend/internal/repository"
)

// newSignedInService 사용자 한 명이 막 로그인한 상태를 만든다.
func newSignedInService(t *testing.T) (*AuthService, *TokenResponse) {
	t.Helper()
	if err := database.Connect(filepath.Join(t.TempDir(), "kumiho.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close(); database.DB = nil })

	auth := NewAuthService(repository.NewUserRepository(), repository.NewSessionRepository(), &config.Config{JWTSecret: "test-secret"})
	tokens, err := auth.Register(
		&RegisterRequest{Username: "admin", Nickname: "Admin", Password: "password123"},
		&LoginContext{UserAgent: "test", IPAddress: "127.0.0.1"},
	)
	if err != nil {
		t.Fatal(err)
	}
	return auth, tokens
}

// letTimePass 그동안 쓰지 않은 것처럼 세션 만료를 앞당긴다.
func letTimePass(t *testing.T, d time.Duration) {
	t.Helper()
	if _, err := database.DB.Exec(`UPDATE sessions SET expires_at = datetime(expires_at, ?)`, fmt.Sprintf("-%d seconds", int(d.Seconds()))); err != nil {
		t.Fatal(err)
	}
}

// issueOlderRefreshToken 세션의 refresh 토큰을 한 시간 전에 받은 것으로 바꾼다.
// 같은 초에 만든 토큰은 내용이 같아서, 바뀌기 전과 후의 토큰을 구분하려면 필요하다.
func issueOlderRefreshToken(t *testing.T, auth *AuthService, tokens *TokenResponse) string {
	t.Helper()
	claims, err := auth.ValidateToken(tokens.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	claims["iat"] = time.Now().Add(-time.Hour).Unix()
	older, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("test-secret"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec(`UPDATE sessions SET refresh_token_hash = ?`, repository.HashToken(older)); err != nil {
		t.Fatal(err)
	}
	return older
}

func TestSignInLastsFor14DaysAfterLastRefresh(t *testing.T) {
	// 드라이버는 time.Now()의 시간대 그대로 저장한다. 서버 시간대가 달라도 결과는 같아야 한다.
	for _, zone := range []*time.Location{time.UTC, time.FixedZone("UTC+9", 9*60*60), time.FixedZone("UTC-5", -5*60*60)} {
		t.Run(zone.String(), func(t *testing.T) {
			local := time.Local
			time.Local = zone
			t.Cleanup(func() { time.Local = local })
			auth, tokens := newSignedInService(t)

			assertLastsFor14Days := func(tokens *TokenResponse) {
				t.Helper()
				var beforeEnd, afterEnd bool
				// 저장소와 같은 비교를 14일 1분 전과 1분 후 시점으로 옮겨서 본다.
				if err := database.DB.QueryRow(`
					SELECT expires_at > datetime('now', '+14 days', '-1 minute'), expires_at > datetime('now', '+14 days', '+1 minute') FROM sessions
				`).Scan(&beforeEnd, &afterEnd); err != nil {
					t.Fatal(err)
				}
				if !beforeEnd || afterEnd {
					t.Fatalf("session valid just before 14 days = %v, just after = %v, want true, false", beforeEnd, afterEnd)
				}
				claims, err := auth.ValidateToken(tokens.RefreshToken)
				if err != nil {
					t.Fatal(err)
				}
				expiresAt, err := claims.GetExpirationTime()
				if err != nil {
					t.Fatal(err)
				}
				if left := time.Until(expiresAt.Time); (left - 14*24*time.Hour).Abs() > time.Minute {
					t.Fatalf("refresh token lasts %v, want 14 days", left)
				}
			}
			assertLastsFor14Days(tokens)

			// 14일이 되기 직전마다 쓰면 몇 번이고 다시 14일이 된다.
			for range 3 {
				letTimePass(t, 14*24*time.Hour-time.Minute)
				renewed, err := auth.RefreshToken(tokens.RefreshToken)
				if err != nil {
					t.Fatalf("refresh just before 14 days: %v", err)
				}
				tokens = renewed
				assertLastsFor14Days(tokens)
			}

			letTimePass(t, 14*24*time.Hour+time.Minute)
			if _, err := auth.RefreshToken(tokens.RefreshToken); err != ErrInvalidRefreshToken {
				t.Fatalf("refresh after 14 unused days: err = %v, want %v", err, ErrInvalidRefreshToken)
			}
			claims, err := auth.ValidateToken(tokens.AccessToken)
			if err != nil {
				t.Fatal(err)
			}
			if session, err := auth.GetSessionByID(claims["sid"].(string)); err == nil {
				t.Fatalf("session still active after 14 unused days: %+v", session)
			}
		})
	}
}

// 이전 버전은 만료를 로그인 + 7일로, 서버 현지 시각 그대로 저장했다.
func TestRefreshExtendsSessionStoredByOlderVersion(t *testing.T) {
	for _, zone := range []*time.Location{time.UTC, time.FixedZone("UTC+9", 9*60*60), time.FixedZone("UTC-5", -5*60*60)} {
		t.Run(zone.String(), func(t *testing.T) {
			auth, tokens := newSignedInService(t)
			if _, err := database.DB.Exec(`UPDATE sessions SET expires_at = ?`, time.Now().Add(6*time.Hour).In(zone)); err != nil {
				t.Fatal(err)
			}
			renewed, err := auth.RefreshToken(tokens.RefreshToken)
			if err != nil {
				t.Fatalf("session signed in before the update was dropped: %v", err)
			}
			session, err := auth.GetSessionByRefreshToken(renewed.RefreshToken)
			if err != nil {
				t.Fatal(err)
			}
			if left := time.Until(session.ExpiresAt); (left - 14*24*time.Hour).Abs() > time.Minute {
				t.Fatalf("session lasts %v after refresh, want 14 days", left)
			}
		})
	}
}

func TestConcurrentRefreshesOfOneTokenHaveOneWinner(t *testing.T) {
	auth, tokens := newSignedInService(t)
	older := issueOlderRefreshToken(t, auth, tokens)

	const requests = 16
	winners := make(chan *TokenResponse, requests)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range requests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			renewed, err := auth.RefreshToken(older)
			switch err {
			case nil:
				winners <- renewed
			case ErrRefreshTokenReplaced:
			default:
				t.Errorf("RefreshToken() error = %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()

	if len(winners) != 1 {
		t.Fatalf("%d of %d concurrent refreshes succeeded, want 1", len(winners), requests)
	}
	// 성공했다고 답한 토큰은 다음 갱신에도 쓸 수 있어야 한다.
	if _, err := auth.RefreshToken((<-winners).RefreshToken); err != nil {
		t.Fatalf("winner's token was replaced by another request: %v", err)
	}
}
