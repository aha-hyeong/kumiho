package service

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/sync/singleflight"

	"github.com/aha-hyeong/kumiho/backend/internal/config"
	"github.com/aha-hyeong/kumiho/backend/internal/database"
	"github.com/aha-hyeong/kumiho/backend/internal/model"
	"github.com/aha-hyeong/kumiho/backend/internal/repository"
)

var (
	ErrUserExists         = errors.New("user already exists")
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrUserNotFound       = errors.New("user not found")
	ErrSessionNotFound    = errors.New("session not found")
	// 갱신을 거부하는 오류는 아래 둘뿐이다. 갱신 중의 다른 오류는 서버 쪽 실패다.
	ErrInvalidRefreshToken  = errors.New("invalid or expired refresh token")
	ErrRefreshTokenReplaced = errors.New("refresh token already replaced") // 세션은 살아 있지만 오래전에 새 토큰으로 바뀐 토큰이다
)

// SessionLifetime 마지막으로 로그인하거나 토큰을 갱신한 뒤 로그인이 유지되는 기간.
// 세션 만료, refresh 토큰, refresh 쿠키가 함께 쓴다.
const SessionLifetime = 14 * 24 * time.Hour

// refreshRepeatWindow refresh 토큰을 새로 준 뒤 또 바꾸지 않고, 바로 이전 토큰으로 갱신해도 같은 토큰으로 답하는 시간.
// 여러 탭이 함께 갱신해 응답이 뒤바뀌거나 사라져도 브라우저에 쓸 수 있는 토큰이 남게 한다.
// 웹은 응답 없는 갱신을 40초 뒤에 끊고 다음 요청 때 다시 보내므로 그보다 길게 둔다.
const refreshRepeatWindow = 2 * time.Minute

type AuthService struct {
	userRepo        *repository.UserRepository
	sessionRepo     *repository.SessionRepository
	config          *config.Config
	activityTouches singleflight.Group
}

func NewAuthService(userRepo *repository.UserRepository, sessionRepo *repository.SessionRepository, cfg *config.Config) *AuthService {
	return &AuthService{
		userRepo:    userRepo,
		sessionRepo: sessionRepo,
		config:      cfg,
	}
}

// RegisterRequest 회원가입 요청
type RegisterRequest struct {
	Username string `json:"username"` // 로그인 ID
	Nickname string `json:"nickname"` // 사용자명
	Password string `json:"password"`
}

// LoginRequest 로그인 요청
type LoginRequest struct {
	Username string `json:"username"` // 로그인 ID
	Password string `json:"password"`
}

// LoginContext 로그인 시 기기 정보
type LoginContext struct {
	UserAgent string
	IPAddress string
}

// TokenResponse 토큰 응답
type TokenResponse struct {
	AccessToken  string      `json:"access_token"`
	RefreshToken string      `json:"refresh_token"`
	ExpiresIn    int64       `json:"expires_in"`
	User         *model.User `json:"user"`
}

// Register 회원가입
func (s *AuthService) Register(req *RegisterRequest, ctx *LoginContext) (*TokenResponse, error) {
	// 비밀번호 길이 확인 (8자 이상)
	if len(req.Password) < 8 {
		return nil, errors.New("password must be at least 8 characters")
	}

	tx, err := database.DB.BeginTx(context.Background(), nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// ID 중복 확인
	existing, err := s.userRepo.FindByUsername(tx, req.Username)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, ErrUserExists
	}

	// 비밀번호 해시
	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}

	// 첫 번째 사용자는 MASTER
	count, err := s.userRepo.Count(tx)
	if err != nil {
		return nil, err
	}

	role := model.RoleUser
	canDownload := false
	if count == 0 {
		role = model.RoleMaster
		canDownload = true
	}

	user := &model.User{
		Username:     req.Username,
		Nickname:     req.Nickname,
		PasswordHash: string(hashedPassword),
		Role:         role,
		CanDownload:  canDownload,
	}

	err = s.userRepo.Create(tx, user)
	if err != nil {
		return nil, err
	}

	// 토큰 생성 및 세션 기록
	tokens, err := s.generateTokensWithSession(tx, user, ctx)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	// 만료 세션 정리 (트랜잭션 밖에서 부수 효과로)
	_ = s.sessionRepo.DeleteExpired(nil)

	return tokens, nil
}

// Login 로그인
func (s *AuthService) Login(req *LoginRequest, ctx *LoginContext) (*TokenResponse, error) {
	user, err := s.userRepo.FindByUsername(nil, req.Username)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, ErrInvalidCredentials
	}

	// 비밀번호 확인
	if err = bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(req.Password)); err != nil {
		return nil, ErrInvalidCredentials
	}

	tx, err := database.DB.BeginTx(context.Background(), nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// 토큰 생성 및 세션 기록
	tokens, err := s.generateTokensWithSession(tx, user, ctx)
	if err != nil {
		return nil, err
	}

	// 위에서 확인한 비밀번호가 그사이 바뀌었으면 거부한다. 바꾼 쪽은 이 세션을 보지 못해 지우지 못한다.
	// 세션을 저장한 뒤에는 이 트랜잭션이 끝날 때까지 다른 요청이 비밀번호를 바꿀 수 없다.
	current, err := s.userRepo.FindByID(tx, user.ID)
	if err != nil {
		return nil, err
	}
	if current == nil || current.PasswordHash != user.PasswordHash {
		return nil, ErrInvalidCredentials
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	// 만료 세션 정리 (트랜잭션 밖에서 부수 효과로)
	_ = s.sessionRepo.DeleteExpired(nil)

	return tokens, nil
}

// RefreshToken 토큰 갱신. refresh 토큰을 준 지 얼마 되지 않았으면 바꾸지 않고 같은 토큰을 다시 준다.
func (s *AuthService) RefreshToken(refreshToken string) (*TokenResponse, error) {
	claims, err := s.ValidateToken(refreshToken)
	if err != nil {
		return nil, ErrInvalidRefreshToken
	}

	// refresh 토큰인지 확인
	tokenType, ok := claims["type"].(string)
	if !ok || tokenType != "refresh" {
		return nil, ErrInvalidRefreshToken
	}

	userID, ok := claims["sub"].(string)
	if !ok {
		return nil, ErrInvalidRefreshToken
	}

	user, err := s.userRepo.FindByID(nil, userID)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, ErrInvalidRefreshToken
	}

	sessionID, _ := claims["sid"].(string)
	session, err := s.sessionRepo.FindByID(nil, sessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvalidRefreshToken
	}
	if err != nil {
		return nil, err
	}

	// 새 토큰 생성 (기존 세션 ID 유지). 보낸 토큰의 해시를 새 refresh 토큰의 ID로 써서, 어느 토큰을 바꾼 것인지 나중에 확인할 수 있게 한다.
	hash := repository.HashToken(refreshToken)
	isCurrent := hash == session.RefreshTokenHash
	now := time.Now()
	tokens, err := s.generateTokens(user, sessionID, hash, now)
	if err != nil {
		return nil, err
	}

	renewedAt := session.ExpiresAt.Add(-SessionLifetime)
	if now.Sub(renewedAt) <= refreshRepeatWindow {
		if isCurrent {
			tokens.RefreshToken = refreshToken
			return tokens, nil
		}
		// 바로 이전 토큰이면, 그것을 바꿀 때 준 토큰을 다시 만들어 돌려준다.
		var last *TokenResponse
		if last, err = s.generateTokens(user, sessionID, hash, renewedAt); err != nil {
			return nil, err
		}
		if repository.HashToken(last.RefreshToken) == session.RefreshTokenHash {
			tokens.RefreshToken = last.RefreshToken
			return tokens, nil
		}
	}
	if !isCurrent {
		return nil, ErrRefreshTokenReplaced
	}

	// 세션 업데이트 (새 토큰 해시로 바꾸고 만료를 지금부터 다시 센다)
	updated, err := s.sessionRepo.UpdateTokenHash(nil, sessionID, hash, repository.HashToken(tokens.RefreshToken), now.Add(SessionLifetime))
	if err != nil {
		return nil, err
	}
	if !updated {
		// 그사이 다른 요청이 먼저 갱신했다. 다시 확인하면 그때 준 토큰을 받는다.
		return s.RefreshToken(refreshToken)
	}

	return tokens, nil
}

// LogoutByToken 토큰 기반 로그아웃 (해당 세션만 삭제)
func (s *AuthService) LogoutByToken(refreshToken string) {
	session, err := s.GetSessionByRefreshToken(refreshToken)
	if err != nil {
		return
	}
	_ = s.sessionRepo.Delete(nil, session.ID)
}

// ValidateToken 토큰 검증
func (s *AuthService) ValidateToken(tokenString string) (jwt.MapClaims, error) {
	token, err := jwt.Parse(tokenString, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, errors.New("unexpected signing method")
		}
		return []byte(s.config.JWTSecret), nil
	})

	if err != nil {
		return nil, err
	}

	if claims, ok := token.Claims.(jwt.MapClaims); ok && token.Valid {
		return claims, nil
	}

	return nil, errors.New("invalid token")
}

// GetSessionByID 세션 ID로 세션 정보 조회
func (s *AuthService) GetSessionByID(sessionID string) (*model.Session, error) {
	if sessionID == "" {
		return nil, ErrSessionNotFound
	}
	return s.sessionRepo.FindByID(nil, sessionID)
}

// generateTokensWithSession 토큰 생성 + 세션 기록
func (s *AuthService) generateTokensWithSession(q database.Queryer, user *model.User, ctx *LoginContext) (*TokenResponse, error) {
	var sessionID string
	now := time.Now()
	expiresAt := now.Add(SessionLifetime)

	// 세션 생성
	// 로그인마다 고유 세션을 발급해 브라우저/클라이언트 단위 제어를 명확히 한다.
	// (기존 "user+browser+os+ip" 재활용은 브라우저 식별 오차 시 같은 세션으로 합쳐질 수 있음)
	if ctx != nil {
		deviceInfo := ParseUserAgent(ctx.UserAgent)

		session := &model.Session{
			UserID:     user.ID,
			DeviceName: deviceInfo.DeviceName,
			DeviceType: deviceInfo.DeviceType,
			Browser:    deviceInfo.Browser,
			OS:         deviceInfo.OS,
			IPAddress:  ctx.IPAddress,
			ExpiresAt:  expiresAt,
		}
		if err := s.sessionRepo.Create(q, session); err != nil {
			return nil, err
		}
		sessionID = session.ID
	}

	// 세션 ID를 포함한 토큰 생성
	tokens, err := s.generateTokens(user, sessionID, uuid.New().String(), now)
	if err != nil {
		return nil, err
	}

	// 세션에 refresh token 해시 업데이트
	if sessionID != "" {
		hash := repository.HashToken(tokens.RefreshToken)
		if _, err := s.sessionRepo.UpdateTokenHash(q, sessionID, "", hash, expiresAt); err != nil {
			return nil, err
		}
	}

	return tokens, nil
}

// generateTokens 토큰 생성 (sessionID: JWT에 포함할 세션 ID, refreshTokenID: 같은 초에 만들어도 refresh 토큰이 서로 다르게 하는 값)
// 같은 값으로 부르면 같은 토큰이 나온다. RefreshToken이 방금 준 refresh 토큰을 다시 만들 때 이 성질을 쓴다.
func (s *AuthService) generateTokens(user *model.User, sessionID, refreshTokenID string, now time.Time) (*TokenResponse, error) {
	// Access Token (1시간)
	accessExp := now.Add(time.Hour)
	accessClaims := jwt.MapClaims{
		"sub":  user.ID,
		"role": user.Role,
		"type": "access",
		"exp":  accessExp.Unix(),
		"iat":  now.Unix(),
	}
	if sessionID != "" {
		accessClaims["sid"] = sessionID
	}
	accessToken := jwt.NewWithClaims(jwt.SigningMethodHS256, accessClaims)

	accessTokenString, err := accessToken.SignedString([]byte(s.config.JWTSecret))
	if err != nil {
		return nil, err
	}

	// Refresh Token
	refreshExp := now.Add(SessionLifetime)
	refreshClaims := jwt.MapClaims{
		"sub":  user.ID,
		"type": "refresh",
		"exp":  refreshExp.Unix(),
		"iat":  now.Unix(),
		"jti":  refreshTokenID,
	}
	if sessionID != "" {
		refreshClaims["sid"] = sessionID
	}
	refreshToken := jwt.NewWithClaims(jwt.SigningMethodHS256, refreshClaims)

	refreshTokenString, err := refreshToken.SignedString([]byte(s.config.JWTSecret))
	if err != nil {
		return nil, err
	}

	return &TokenResponse{
		AccessToken:  accessTokenString,
		RefreshToken: refreshTokenString,
		ExpiresIn:    int64(time.Hour.Seconds()),
		User:         user,
	}, nil
}

// GetUserByID ID로 사용자 조회
func (s *AuthService) GetUserByID(id string) (*model.User, error) {
	return s.userRepo.FindByID(nil, id)
}

// NeedsSetup 초기 설정이 필요한지 확인 (사용자가 없으면 true)
func (s *AuthService) NeedsSetup() (bool, error) {
	count, err := s.userRepo.Count(nil)
	if err != nil {
		return false, err
	}
	return count == 0, nil
}

// CreateUser 관리자가 새 사용자 생성
func (s *AuthService) CreateUser(username, nickname, password string, role model.Role, canDownload bool, libraryIDs []string) (*model.User, error) {
	// ID 중복 확인
	existing, err := s.userRepo.FindByUsername(nil, username)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, ErrUserExists
	}

	// 비밀번호 해시
	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}

	user := &model.User{
		Username:     username,
		Nickname:     nickname,
		PasswordHash: string(hashedPassword),
		Role:         role,
		CanDownload:  canDownload,
	}

	// 권한 저장이 실패하면 사용자도 만들지 않는다. 사용자만 남으면 같은 ID로 다시 만들 수 없다.
	tx, err := database.DB.BeginTx(context.Background(), nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := s.userRepo.Create(tx, user); err != nil {
		return nil, err
	}

	// 라이브러리 권한 설정
	if len(libraryIDs) > 0 {
		if err := s.userRepo.SetUserLibraries(tx, user.ID, libraryIDs); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return user, nil
}

// GetAllUsers 모든 사용자 조회 (관리자용)
func (s *AuthService) GetAllUsers() ([]model.User, error) {
	return s.userRepo.FindAll(nil)
}

// DeleteUser 사용자 삭제 (관리자용)
func (s *AuthService) DeleteUser(id string) error {
	return s.userRepo.Delete(nil, id)
}

// UpdateUser 사용자 정보 수정 (관리자용)
// 비밀번호를 바꾸면 keepSessionID를 뺀 그 사용자의 세션을 모두 삭제한다.
func (s *AuthService) UpdateUser(id, keepSessionID, nickname, password string, role model.Role, canDownload bool) (*model.User, error) {
	user, err := s.GetUserByID(id)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, ErrUserNotFound
	}

	user.Nickname = nickname
	user.Role = role
	user.CanDownload = canDownload

	if password != "" {
		err = s.updateWithNewPassword(user, password, keepSessionID)
	} else {
		err = s.userRepo.Update(nil, user)
	}
	if err != nil {
		return nil, err
	}

	return user, nil
}

// updateWithNewPassword 사용자를 새 비밀번호로 저장하고 keepSessionID를 뺀 세션을 함께 삭제한다.
func (s *AuthService) updateWithNewPassword(user *model.User, password, keepSessionID string) error {
	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	user.PasswordHash = string(hashedPassword)

	tx, err := database.DB.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := s.userRepo.Update(tx, user); err != nil {
		return err
	}
	if err := s.sessionRepo.DeleteByUserIDExcept(tx, user.ID, keepSessionID); err != nil {
		return err
	}

	return tx.Commit()
}

// UpdateProfile 프로필(닉네임) 수정
func (s *AuthService) UpdateProfile(userID, nickname string) (*model.User, error) {
	user, err := s.GetUserByID(userID)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, ErrUserNotFound
	}

	user.Nickname = nickname
	if err := s.userRepo.UpdateNickname(nil, userID, nickname); err != nil {
		return nil, err
	}

	return user, nil
}

// ChangePassword 비밀번호 변경. 지금 쓰는 세션(currentSessionID)을 뺀 나머지 세션은 삭제한다.
func (s *AuthService) ChangePassword(userID, currentSessionID, oldPassword, newPassword string) error {
	user, err := s.GetUserByID(userID)
	if err != nil {
		return err
	}
	if user == nil {
		return ErrUserNotFound
	}

	// 구 비밀번호 확인
	if cErr := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(oldPassword)); cErr != nil {
		return ErrInvalidCredentials
	}

	return s.updateWithNewPassword(user, newPassword, currentSessionID)
}

// SetUserLibraries 사용자의 접근 가능 라이브러리 설정 (관리자용)
// 저장이 실패하면 이전 설정이 그대로 남는다.
func (s *AuthService) SetUserLibraries(userID string, libraryIDs []string) error {
	tx, err := database.DB.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := s.userRepo.SetUserLibraries(tx, userID, libraryIDs); err != nil {
		return err
	}
	return tx.Commit()
}

// GetAllowedLibraryIDs 사용자의 접근 가능 라이브러리 ID 목록 조회
func (s *AuthService) GetAllowedLibraryIDs(userID string) ([]string, error) {
	return s.userRepo.GetAllowedLibraryIDs(nil, userID)
}

// IsLibraryAllowed 사용자의 라이브러리 접근 권한 여부 확인
func (s *AuthService) IsLibraryAllowed(userID, libraryID string) (bool, error) {
	// MASTER 권한 확인
	user, err := s.GetUserByID(userID)
	if err != nil {
		return false, err
	}
	if user != nil && user.Role == model.RoleMaster {
		return true, nil
	}

	allowedIDs, err := s.GetAllowedLibraryIDs(userID)
	if err != nil {
		return false, err
	}

	for _, id := range allowedIDs {
		if id == libraryID {
			return true, nil
		}
	}
	return false, nil
}

// IsHiddenFromUser 시리즈, 볼륨, 챕터, 페이지가 사용자에게 허용되지 않은 라이브러리에 있는지 확인
func (s *AuthService) IsHiddenFromUser(userID string, resource repository.LibraryResource, id string) (bool, error) {
	return s.userRepo.IsHiddenFromUser(nil, userID, resource, id)
}

// === 세션 관리 ===

// GetUserSessions 유저의 활성 세션 목록 조회
func (s *AuthService) GetUserSessions(userID string) ([]model.Session, error) {
	return s.sessionRepo.FindByUserID(nil, userID)
}

// GetAllSessions 모든 활성 세션 조회 (관리자용)
func (s *AuthService) GetAllSessions() ([]model.Session, error) {
	return s.sessionRepo.FindAll(nil)
}

// RevokeSession 특정 세션 삭제
func (s *AuthService) RevokeSession(sessionID, userID string) error {
	session, err := s.sessionRepo.FindByID(nil, sessionID)
	if err != nil {
		return ErrSessionNotFound
	}
	if session.UserID != userID {
		return ErrSessionNotFound
	}
	return s.sessionRepo.Delete(nil, sessionID)
}

// RevokeSessionByAdmin 관리자가 특정 세션을 강제 삭제
func (s *AuthService) RevokeSessionByAdmin(sessionID string) error {
	return s.sessionRepo.Delete(nil, sessionID)
}

// RevokeOtherSessions 현재 세션을 제외한 모든 세션 삭제
func (s *AuthService) RevokeOtherSessions(userID, currentSessionID string) error {
	if currentSessionID == "" {
		return errors.New("current session not identified")
	}
	return s.sessionRepo.DeleteByUserIDExcept(nil, userID, currentSessionID)
}

// UpdateSessionLastActive 오래된 활동 시간만 갱신 (인증 시 이미 읽은 세션 재사용)
func (s *AuthService) UpdateSessionLastActive(session *model.Session) {
	if time.Since(session.LastActiveAt) < 5*time.Minute {
		return
	}
	// Only the activity write is coalesced in the background. Every request has
	// already checked session validity; a stale snapshot can outlive an earlier
	// touch, so recheck current activity before the conditional UPDATE.
	// DoChan starts one goroutine per in-flight session ID; joined calls do not
	// block the protected handler or create waiting goroutines.
	_ = s.activityTouches.DoChan(session.ID, func() (any, error) {
		current, err := s.sessionRepo.FindByID(nil, session.ID)
		if err != nil || time.Since(current.LastActiveAt) < 5*time.Minute {
			return nil, err
		}
		return nil, s.sessionRepo.UpdateLastActive(nil, session.ID)
	})
}

// GetCurrentSessionID 현재 토큰으로 세션 ID 조회
func (s *AuthService) GetCurrentSessionID(refreshToken string) string {
	if refreshToken == "" {
		return ""
	}
	hash := repository.HashToken(refreshToken)
	session, err := s.sessionRepo.FindByTokenHash(nil, hash)
	if err != nil || session == nil {
		return ""
	}
	return session.ID
}

// GetSessionByRefreshToken refresh 토큰으로 세션 조회 (로그아웃용)
// 다른 탭이 갱신해 이미 바뀐 토큰이어도 찾을 수 있게, 해시가 아니라 토큰에 든 세션 ID로 찾는다.
func (s *AuthService) GetSessionByRefreshToken(refreshToken string) (*model.Session, error) {
	claims, err := s.ValidateToken(refreshToken)
	if err != nil || claims["type"] != "refresh" {
		return nil, ErrSessionNotFound
	}
	sessionID, _ := claims["sid"].(string)
	return s.sessionRepo.FindByID(nil, sessionID)
}
