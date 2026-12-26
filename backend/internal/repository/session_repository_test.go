package repository

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/aha-hyeong/kumiho/backend/internal/database"
	"github.com/aha-hyeong/kumiho/backend/internal/model"
)

func newSessionTestUser(t *testing.T) string {
	t.Helper()
	if err := database.Connect(filepath.Join(t.TempDir(), "kumiho.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close(); database.DB = nil })
	user := &model.User{Username: "reader", Nickname: "Reader", PasswordHash: "unused", Role: model.RoleUser}
	if err := NewUserRepository().Create(nil, user); err != nil {
		t.Fatal(err)
	}
	return user.ID
}

// 드라이버는 시간을 값의 시간대 그대로 문자열로 저장한다. 어느 시간대의 값을 넣어도 제때 만료되어야 한다.
func TestSessionExpiresOnTimeInAnyTimeZone(t *testing.T) {
	userID := newSessionTestUser(t)
	repo := NewSessionRepository()
	for _, zone := range []*time.Location{time.UTC, time.FixedZone("UTC+9", 9*60*60), time.FixedZone("UTC-5", -5*60*60)} {
		for left, want := range map[time.Duration]error{time.Minute: nil, -time.Minute: sql.ErrNoRows} {
			expiresAt := time.Now().Add(left).In(zone)
			created := &model.Session{UserID: userID, RefreshTokenHash: "first", ExpiresAt: expiresAt}
			renewed := &model.Session{UserID: userID, RefreshTokenHash: "first", ExpiresAt: time.Now().Add(time.Hour)}
			for _, session := range []*model.Session{created, renewed} {
				if err := repo.Create(nil, session); err != nil {
					t.Fatal(err)
				}
			}
			if updated, err := repo.UpdateTokenHash(nil, renewed.ID, "first", "second", expiresAt); err != nil || !updated {
				t.Fatalf("updated = %v, err = %v", updated, err)
			}
			for name, session := range map[string]*model.Session{"created": created, "renewed": renewed} {
				if _, err := repo.FindByID(nil, session.ID); err != want {
					t.Errorf("%v: %s with %v left: err = %v, want %v", zone, name, left, err, want)
				}
			}
			// 만료된 세션은 갱신해도 되살아나지 않는다.
			if updated, err := repo.UpdateTokenHash(nil, created.ID, "first", "second", time.Now().Add(time.Hour)); err != nil || updated != (want == nil) {
				t.Errorf("%v: renewing with %v left: updated = %v, err = %v", zone, left, updated, err)
			}
		}
	}
}

func TestUpdateTokenHashKeepsTokenReplacedMeanwhile(t *testing.T) {
	repo := NewSessionRepository()
	session := &model.Session{UserID: newSessionTestUser(t), RefreshTokenHash: "first", ExpiresAt: time.Now().Add(time.Hour)}
	if err := repo.Create(nil, session); err != nil {
		t.Fatal(err)
	}
	for _, update := range []struct {
		newHash string
		want    bool
	}{{"second", true}, {"third", false}} {
		updated, err := repo.UpdateTokenHash(nil, session.ID, "first", update.newHash, time.Now().Add(time.Hour))
		if err != nil || updated != update.want {
			t.Errorf("first → %s: updated = %v, err = %v, want %v", update.newHash, updated, err, update.want)
		}
	}
	if _, err := repo.FindByTokenHash(nil, "second"); err != nil {
		t.Errorf("the token that was replaced first is gone: %v", err)
	}
}
