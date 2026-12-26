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

// 설정 파일에 따라 따옴표와 뒤에 붙인 주석까지 값으로 들어온다. 아래 모양만 빈 값이나 예시값으로 보고,
// 나머지는 모두 직접 정한 값으로 둔다. 따옴표 안의 #는 값의 일부다.
var (
	emptyValue = regexp.MustCompile(`^(""|'')?(\s+#.*)?$|^#(\s.*)?$`)
	// 앞 따옴표만 남은 예시값은 Compose 목록에 "예시값 # 주석"처럼 적었을 때 YAML이 주석부터 잘라 내서 생긴다.
	exampleValue = regexp.MustCompile(strings.ReplaceAll(`^(X|"X"|'X')(\s+#.*)?$|^["']X$`,
		"X", "("+strings.Join(publishedJWTSecrets, "|")+")"))
)

var errNoJWTSecret = errors.New("no usable key")

// loadJWTSecret은 로그인 토큰에 서명할 키를 정한다. 직접 정한 값은 그대로 쓰고,
// 값이 없거나 공개된 예시값이면 데이터 폴더에 저장한 무작위 키를 쓴다.
func loadJWTSecret(value, dataDir string) (string, error) {
	trimmed := strings.TrimSpace(value)
	published := exampleValue.MatchString(trimmed)
	if !published && !emptyValue.MatchString(trimmed) {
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
// 새 키는 파일 끝에 덧붙이기만 하고, 언제나 파일에서 처음 나오는 키를 쓴다.
// 그래서 서버 여러 개가 동시에 시작해 각자 키를 만들어도 모두 같은 키를 쓴다.
func storedJWTSecret(path string) (secret string, created bool, err error) {
	secret, err = readJWTSecret(path)
	damaged := errors.Is(err, errNoJWTSecret)
	if !damaged && !errors.Is(err, fs.ErrNotExist) {
		return secret, false, err
	}

	key := make([]byte, jwtSecretSize)
	if _, err = rand.Read(key); err != nil {
		return "", false, fmt.Errorf("generate JWT secret: %w", err)
	}
	added := base64.StdEncoding.EncodeToString(key)
	if err = appendJWTSecret(path, added); err != nil {
		return "", false, fmt.Errorf("save JWT secret: %w", err)
	}

	secret, err = readJWTSecret(path)
	created = secret == added
	if damaged && created {
		log.Printf("WARN: %s was empty or damaged — added a new key, all users must sign in again", path)
	}
	return secret, created, err
}

func appendJWTSecret(path, secret string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	// 전부터 있던 파일을 다른 사용자가 읽을 수 있으면 권한부터 좁힌다. 좁히지 못하면 새 키가 노출되므로 시작을 멈춘다.
	if info, err := os.Stat(path); err == nil && info.Mode().Perm()&0077 != 0 {
		if err := os.Chmod(path, 0600); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	// 앞에 줄바꿈 없이 끝난 내용이 있어도 키가 한 줄을 온전히 차지하게 한다.
	_, err = f.WriteString("\n" + secret + "\n")
	return errors.Join(err, f.Sync(), f.Close())
}

// readJWTSecret은 파일에서 처음 나오는 키를 읽는다. 파일은 있는데 쓸 수 있는 키가 없으면 errNoJWTSecret이다.
func readJWTSecret(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read JWT secret: %w", err)
	}
	for _, word := range strings.Fields(string(data)) {
		if key, err := base64.StdEncoding.DecodeString(word); err == nil && len(key) >= jwtSecretSize {
			return word, nil
		}
	}
	return "", fmt.Errorf("read JWT secret: %w in %s", errNoJWTSecret, path)
}
