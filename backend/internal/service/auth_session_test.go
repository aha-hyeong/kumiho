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

// 여러 탭이 함께 갱신하면 어떤 탭은 다른 탭이 방금 받은 새 토큰으로, 어떤 탭은 아직 이전 토큰으로 갱신한다.
// 응답이 어떤 순서로 도착해도 브라우저에 쓸 수 있는 토큰이 남으려면 모두 같은 토큰을 받아야 한다.
func TestRefreshesCloseTogetherGetTheSameToken(t *testing.T) {
	auth, tokens := newSignedInService(t)
	letTimePass(t, time.Hour)

	received := make([]string, 32)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			token := tokens.RefreshToken
			for j := range 2 {
				answer, err := auth.RefreshToken(token)
				if err != nil {
					t.Errorf("refresh %d of tab %d: %v", j+1, i+1, err)
					return
				}
				token = answer.RefreshToken
				received[2*i+j] = token
			}
		}()
	}
	wg.Wait()

	if different := slices.Compact(slices.Sorted(slices.Values(received))); len(different) != 1 || different[0] == tokens.RefreshToken {
		t.Errorf("got %d different tokens, want one new token", len(different))
	}
}

// 같은 토큰을 받은 두 요청 중 하나가 먼저 저장하면, 다른 하나도 먼저 저장된 토큰을 받아야 한다.
func TestRefreshOvertakenByAnotherGetsItsToken(t *testing.T) {
	auth, tokens := newSignedInService(t)
	letTimePass(t, time.Hour)
	claims, err := auth.ValidateToken(tokens.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	renewedAt := time.Now().Add(-10 * time.Second).UTC()
	faster, err := auth.generateTokens(tokens.User, claims["sid"].(string), repository.HashToken(tokens.RefreshToken), renewedAt)
	if err != nil {
		t.Fatal(err)
	}

	// 이 요청이 저장하려는 순간 먼저 온 요청의 저장이 끝난다.
	if _, err := database.DB.Exec(fmt.Sprintf(`
		CREATE TRIGGER overtake BEFORE UPDATE ON sessions BEGIN
			UPDATE sessions SET refresh_token_hash = '%s', expires_at = '%s';
			SELECT RAISE(IGNORE);
		END
	`, repository.HashToken(faster.RefreshToken), renewedAt.Add(SessionLifetime).Format(time.DateTime))); err != nil {
		t.Fatal(err)
	}
	if answer, err := auth.RefreshToken(tokens.RefreshToken); err != nil || answer.RefreshToken != faster.RefreshToken {
		t.Errorf("err = %v, want the token of the faster request", err)
	}
}

func TestOnlyTheLastReplacedTokenIsAccepted(t *testing.T) {
	auth, tokens := newSignedInService(t)
	issued := []string{tokens.RefreshToken}
	for range 4 {
		letTimePass(t, time.Hour)
		renewed, err := auth.RefreshToken(issued[len(issued)-1])
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(issued, renewed.RefreshToken) {
			t.Fatal("refresh returned a token issued before")
		}
		issued = append(issued, renewed.RefreshToken)
	}

	for _, older := range issued[:3] {
		if _, err := auth.RefreshToken(older); err != ErrRefreshTokenReplaced {
			t.Errorf("older token: err = %v, want %v", err, ErrRefreshTokenReplaced)
		}
	}
	if again, err := auth.RefreshToken(issued[3]); err != nil || again.RefreshToken != issued[4] {
		t.Errorf("last replaced token: err = %v, want the current token", err)
	}
}

func TestRefreshTokenStaysTheSameForTwoMinutes(t *testing.T) {
	for _, tt := range []struct {
		renewed time.Duration // 마지막으로 갱신한 뒤 지난 시간
		same    bool
	}{
		{2*time.Minute - 10*time.Second, true},
		{2*time.Minute + 10*time.Second, false},
	} {
		t.Run(tt.renewed.String(), func(t *testing.T) {
			auth, tokens := newSignedInService(t)
			replaced := tokens.RefreshToken
			claims, err := auth.ValidateToken(replaced)
			if err != nil {
				t.Fatal(err)
			}
			sessionID, hash, renewedAt := claims["sid"].(string), repository.HashToken(replaced), time.Now().Add(-tt.renewed)
			current, err := auth.generateTokens(tokens.User, sessionID, hash, renewedAt)
			if err != nil {
				t.Fatal(err)
			}
			updated, err := auth.sessionRepo.UpdateTokenHash(nil, sessionID, hash, repository.HashToken(current.RefreshToken), renewedAt.Add(SessionLifetime))
			if err != nil || !updated {
				t.Fatalf("updated = %v, err = %v", updated, err)
			}

			if !tt.same {
				if _, err := auth.RefreshToken(replaced); err != ErrRefreshTokenReplaced {
					t.Errorf("replaced token: err = %v, want %v", err, ErrRefreshTokenReplaced)
				}
				if answer, err := auth.RefreshToken(current.RefreshToken); err != nil || answer.RefreshToken == current.RefreshToken {
					t.Errorf("current token: err = %v, want a new token", err)
				}
				return
			}
			for _, token := range []string{replaced, current.RefreshToken, replaced} {
				answer, err := auth.RefreshToken(token)
				if err != nil || answer.RefreshToken != current.RefreshToken {
					t.Fatalf("err = %v, want the current token", err)
				}
				access, err := auth.ValidateToken(answer.AccessToken)
				if err != nil {
					t.Fatal(err)
				}
				if expiresAt, err := access.GetExpirationTime(); err != nil || (time.Until(expiresAt.Time)-time.Hour).Abs() > time.Minute {
					t.Errorf("access token expires at %v, err = %v, want an hour from now", expiresAt, err)
				}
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
