package config

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	jwtSecretFile = ".jwt_secret"
	jwtSecretSize = 32 // 바이트
)

// 기본값이나 예시로 저장소에 공개된 적이 있어 서명 키로 쓸 수 없는 값
var publishedJWTSecrets = []string{
	"your-super-secret-key-change-in-production", // 이전 코드의 기본값
	"your_secret_key",                     // 이전 README
	"change-this-to-a-long-random-secret", // 이전 .env.example
}

// 값 뒤에 적은 주석. 값이 비어 있으면 주석만 남는다.
var trailingComment = regexp.MustCompile(`(^#\s|\s#).*$`)

// loadJWTSecret은 로그인 토큰에 서명할 키를 정한다. 직접 정한 값은 그대로 쓰고,
// 값이 없거나 공개된 예시값이면 데이터 폴더에 저장한 무작위 키를 쓴다.
func loadJWTSecret(value, dataDir string) (string, error) {
	// 설정 파일에 따라 뒤에 붙은 주석과 따옴표도 값에 들어온다.
	plain := trailingComment.ReplaceAllString(strings.TrimSpace(value), "")
	plain = strings.Trim(plain, "\"' \t")
	published := slices.Contains(publishedJWTSecrets, plain)
	if plain != "" && !published {
		return value, nil
	}

	path := filepath.Join(dataDir, jwtSecretFile)
	secret, created, err := storedJWTSecret(path)
	if err != nil {
		return "", err
	}
	reason := "JWT_SECRET not set"
	if published {
		reason = "JWT_SECRET is a published example value and is ignored (clear it or set your own)"
	}
	if created {
		log.Printf("WARN: %s — auto-generated key saved to %s (back this up)", reason, path)
	} else if published {
		log.Printf("WARN: %s — using the key saved in %s", reason, path)
	}
	return secret, nil
}

// storedJWTSecret은 path에 저장된 키를 돌려준다. 쓸 수 있는 키가 없으면 새로 만들어 저장한다.
func storedJWTSecret(path string) (secret string, created bool, err error) {
	secret, err = readJWTSecret(path)
	if err != nil || secret != "" {
		return secret, false, err
	}

	key := make([]byte, jwtSecretSize)
	if _, err = rand.Read(key); err != nil {
		return "", false, fmt.Errorf("generate JWT secret: %w", err)
	}
	secret = base64.StdEncoding.EncodeToString(key)

	// 쓰다가 멈춰도 불완전한 키 파일이 남지 않도록, 임시 파일에 모두 쓴 뒤 제자리에 둔다.
	dir := filepath.Dir(path)
	if err = os.MkdirAll(dir, 0755); err != nil {
		return "", false, fmt.Errorf("create data dir for JWT secret: %w", err)
	}
	tmp, err := os.CreateTemp(dir, jwtSecretFile+"-*") // 권한은 0600이다.
	if err != nil {
		return "", false, fmt.Errorf("save JWT secret: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.WriteString(secret)
	if err = errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return "", false, fmt.Errorf("save JWT secret: %w", err)
	}

	// Link는 파일이 이미 있으면 실패한다. 서버 여러 개가 동시에 처음 시작해도 먼저 저장된 키를 함께 쓴다.
	linkErr := os.Link(tmp.Name(), path)
	if linkErr == nil {
		return secret, true, nil
	}
	stored, err := readJWTSecret(path)
	if err != nil || stored != "" {
		return stored, false, err
	}
	if errors.Is(linkErr, fs.ErrExist) {
		log.Printf("WARN: %s is empty or damaged — replacing it, all users must sign in again", path)
	}
	// 손상된 파일을 바꾸거나, 하드 링크를 쓸 수 없는 파일 시스템에 저장한다.
	if err = os.Rename(tmp.Name(), path); err != nil {
		return "", false, fmt.Errorf("save JWT secret: %w", err)
	}
	return secret, true, nil
}

// readJWTSecret은 저장된 키를 읽는다. 파일이 없거나 비었거나 손상됐으면 빈 문자열을 돌려준다.
func readJWTSecret(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("read JWT secret: %w", err)
	}
	secret := strings.TrimSpace(string(data))
	if key, err := base64.StdEncoding.DecodeString(secret); err != nil || len(key) < jwtSecretSize {
		return "", nil
	}
	return secret, nil
}
