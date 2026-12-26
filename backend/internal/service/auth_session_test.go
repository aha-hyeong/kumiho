package service

import (
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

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

// 여러 탭이 같은 토큰으로 갱신하면 모두 같은 새 토큰을 받고, 그 토큰은 다음 갱신에 쓸 수 있어야 한다.
func TestConcurrentRefreshesOfOneTokenGetTheSameToken(t *testing.T) {
	auth, tokens := newSignedInService(t)

	renewed := make([]string, 16)
	var wg sync.WaitGroup
	for i := range renewed {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answer, err := auth.RefreshToken(tokens.RefreshToken)
			if err != nil {
				t.Errorf("RefreshToken() error = %v", err)
				return
			}
			renewed[i] = answer.RefreshToken
		}()
	}
	wg.Wait()

	if different := slices.Compact(slices.Sorted(slices.Values(renewed))); len(different) != 1 {
		t.Fatalf("refreshes of one token got %d different tokens, want 1", len(different))
	}
	if _, err := auth.RefreshToken(renewed[0]); err != nil {
		t.Fatalf("refresh with the new token: %v", err)
	}
}

func TestOnlyTheLastReplacedTokenIsAnsweredAgain(t *testing.T) {
	auth, tokens := newSignedInService(t)

	// 1초 안에 여러 번 갱신해도 토큰은 매번 바뀐다.
	issued := []string{tokens.RefreshToken}
	for range 5 {
		renewed, err := auth.RefreshToken(issued[len(issued)-1])
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(issued, renewed.RefreshToken) {
			t.Fatal("refresh returned a token issued before")
		}
		issued = append(issued, renewed.RefreshToken)
	}

	current, replaced, older := issued[5], issued[4], issued[:4]
	for _, token := range older {
		if _, err := auth.RefreshToken(token); err != ErrRefreshTokenReplaced {
			t.Errorf("older token: err = %v, want %v", err, ErrRefreshTokenReplaced)
		}
	}
	if again, err := auth.RefreshToken(replaced); err != nil || again.RefreshToken != current {
		t.Errorf("last replaced token: err = %v, want the current token again", err)
	}
}

func TestReplacedTokenIsAnsweredAgainForTwoMinutes(t *testing.T) {
	for age, want := range map[time.Duration]error{
		2*time.Minute - 10*time.Second: nil,
		2*time.Minute + 10*time.Second: ErrRefreshTokenReplaced,
	} {
		t.Run(age.String(), func(t *testing.T) {
			auth, tokens := newSignedInService(t)
			claims, err := auth.ValidateToken(tokens.RefreshToken)
			if err != nil {
				t.Fatal(err)
			}
			// age 전에 갱신한 상태로 만든다.
			sessionID, oldHash, renewedAt := claims["sid"].(string), repository.HashToken(tokens.RefreshToken), time.Now().Add(-age)
			renewed, err := auth.generateTokens(tokens.User, sessionID, oldHash, renewedAt)
			if err != nil {
				t.Fatal(err)
			}
			updated, err := auth.sessionRepo.UpdateTokenHash(nil, sessionID, oldHash, repository.HashToken(renewed.RefreshToken), renewedAt.Add(SessionLifetime))
			if err != nil || !updated {
				t.Fatalf("updated = %v, err = %v", updated, err)
			}

			again, err := auth.RefreshToken(tokens.RefreshToken)
			if err != want {
				t.Errorf("refresh with the replaced token: err = %v, want %v", err, want)
			}
			if err == nil {
				if again.RefreshToken != renewed.RefreshToken {
					t.Error("refresh with the replaced token returned another refresh token")
				}
				access, err := auth.ValidateToken(again.AccessToken)
				if err != nil {
					t.Fatal(err)
				}
				if expiresAt, err := access.GetExpirationTime(); err != nil || (time.Until(expiresAt.Time)-time.Hour).Abs() > time.Minute {
					t.Errorf("access token expires at %v, err = %v, want an hour from now", expiresAt, err)
				}
			}
			if _, err := auth.RefreshToken(renewed.RefreshToken); err != nil {
				t.Errorf("refresh with the new token: %v", err)
			}
		})
	}
}

// 비밀번호를 바꾸면 다른 로그인이 모두 끝나야 하므로, 그때 진행 중이던 로그인도 이전 비밀번호로는 성공하면 안 된다.
func TestLoginFailsWhenPasswordChangesMeanwhile(t *testing.T) {
	auth, _ := newSignedInService(t)
	// 로그인이 비밀번호를 확인한 뒤 세션을 저장할 때 비밀번호가 바뀐다.
	if _, err := database.DB.Exec(`CREATE TRIGGER change_password AFTER INSERT ON sessions BEGIN UPDATE users SET password_hash = 'changed'; END`); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.Login(&LoginRequest{Username: "admin", Password: "password123"}, &LoginContext{UserAgent: "test", IPAddress: "127.0.0.1"}); err != ErrInvalidCredentials {
		t.Errorf("Login() error = %v, want %v", err, ErrInvalidCredentials)
	}
	var sessions int
	if err := database.DB.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&sessions); err != nil || sessions != 1 {
		t.Errorf("sessions = %d, err = %v, want only the one from before", sessions, err)
	}
}
