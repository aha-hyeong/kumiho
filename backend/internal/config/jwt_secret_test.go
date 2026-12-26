package config

import (
	"bytes"
	"encoding/base64"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// loadSecret은 서버를 시작할 때처럼 설정을 읽어 서명 키와 그때 남긴 로그를 돌려준다.
func loadSecret(t *testing.T, dir, value string) (secret, logs string) {
	t.Helper()
	t.Setenv("DATA_DIR", dir)
	t.Setenv("JWT_SECRET", value)
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if strings.Contains(buf.String(), cfg.JWTSecret) {
		t.Error("the log shows the key")
	}
	return cfg.JWTSecret, buf.String()
}

// assertStoredSecret은 secret이 무작위 키이고, 데이터 폴더에 그 키 파일 하나만 있는지 확인한다.
func assertStoredSecret(t *testing.T, dir, secret string) {
	t.Helper()
	if key, err := base64.StdEncoding.DecodeString(secret); err != nil || len(key) != 32 {
		t.Errorf("the key is not 32 random bytes in base64 (%d bytes, error %v)", len(key), err)
	}
	path := filepath.Join(dir, ".jwt_secret")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(data), secret+"\n") {
		t.Error("the key in use is not the one added to the file")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("key file perm = %04o, want 0600", info.Mode().Perm())
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Errorf("data folder = %v (error %v), want only the key file", entries, err)
	}
}

func TestLoadCreatesJWTSecretOnce(t *testing.T) {
	for _, value := range []string{
		"",
		" ",
		`""`,
		"''",
		"# ",
		"# only a comment",
		" # only a comment",
		`"" # quotes and a comment`,
	} {
		t.Run("JWT_SECRET="+value, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "data") // 첫 시작이라 아직 없는 폴더
			secret, logs := loadSecret(t, dir, value)
			assertStoredSecret(t, dir, secret)
			if !strings.Contains(logs, "JWT_SECRET not set") {
				t.Errorf("first start log = %q", logs)
			}

			again, logs := loadSecret(t, dir, value)
			if again != secret {
				t.Error("the key changed on restart")
			}
			if logs != "" {
				t.Errorf("restart log = %q, want nothing", logs)
			}

			if other, _ := loadSecret(t, t.TempDir(), value); other == secret {
				t.Error("two servers got the same key")
			}
		})
	}
}

func TestLoadIgnoresPublishedJWTSecret(t *testing.T) {
	for _, value := range []string{
		"your-super-secret-key-change-in-production",
		"your_secret_key",
		"change-this-to-a-long-random-secret",
		`"your_secret_key"`,
		"'your_secret_key'",
		`"your_secret_key`,
		"'your_secret_key",
		" your_secret_key\r",
		"your_secret_key # Recommended for security",
		"\"your_secret_key\" \t# Recommended for security",
		"your_secret_key #no space after the sign",
	} {
		t.Run(value, func(t *testing.T) {
			dir := t.TempDir()
			secret, logs := loadSecret(t, dir, value)
			assertStoredSecret(t, dir, secret)
			if !strings.Contains(logs, "published example value") || strings.Count(logs, "\n") != 1 {
				t.Errorf("first start log = %q, want one warning", logs)
			}

			again, logs := loadSecret(t, dir, value)
			if again != secret {
				t.Error("the key changed on restart")
			}
			if !strings.Contains(logs, "published example value") || strings.Count(logs, "\n") != 1 {
				t.Errorf("restart log = %q, want one warning", logs)
			}

			// 예시값을 지우면 같은 키를 쓰고 경고는 사라진다.
			if unset, logs := loadSecret(t, dir, ""); unset != secret || logs != "" {
				t.Errorf("after removing the example: same key = %t, log = %q", unset == secret, logs)
			}
		})
	}
}

func TestLoadKeepsOwnJWTSecret(t *testing.T) {
	for _, value := range []string{
		"my-own-secret",
		"short",
		` "spaces and quotes" `,
		"#hash first",
		" #space and hash first",
		"comment sign # inside",
		`"# quoted"`,
		`" # quoted"`,
		`"your_secret_key # quoted"`,
		"'your_secret_key # quoted'",
		`"your_secret_key # escaped \" quote"`,
		`"'your_secret_key'"`,
		"your_secret_key'",
		"'",
		"your_secret_key2",
		"your_secret_key#2",
		"not_your_secret_key",
	} {
		t.Run(value, func(t *testing.T) {
			dir := t.TempDir()
			secret, logs := loadSecret(t, dir, value)
			if secret != value {
				t.Errorf("key = %q, want %q", secret, value)
			}
			if logs != "" {
				t.Errorf("log = %q, want nothing", logs)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Errorf("data folder = %v (error %v), want no files", entries, err)
			}
		})
	}
}

func TestLoadReusesStoredJWTSecret(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("a"), 32))
	other := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("b"), 32))
	for name, content := range map[string]string{
		"no line break":      key,
		"Windows line break": key + "\r\n",
		"two keys":           key + "\r\n" + other + "\n",
		"cut key in front":   other[:21] + "\n" + key + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, ".jwt_secret")
			if err := os.WriteFile(path, []byte(content), 0400); err != nil {
				t.Fatal(err)
			}
			if secret, logs := loadSecret(t, dir, ""); secret != key || logs != "" {
				t.Errorf("stored key used = %t, log = %q", secret == key, logs)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != content {
				t.Errorf("the key file has changed (error %v)", err)
			}
		})
	}
}

func TestLoadRenewsDamagedJWTSecret(t *testing.T) {
	for name, content := range map[string]string{
		"empty":       "",
		"zero bytes":  strings.Repeat("\x00", 44),
		"cut short":   base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))[:20],
		"not a key":   "your_secret_key",
		"short value": "c2hvcnQ=",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, ".jwt_secret"), []byte(content), 0644); err != nil {
				t.Fatal(err)
			}
			secret, logs := loadSecret(t, dir, "")
			assertStoredSecret(t, dir, secret)
			if !strings.Contains(logs, "empty or damaged") {
				t.Errorf("log = %q, want the reason for the new key", logs)
			}
			if again, logs := loadSecret(t, dir, ""); again != secret || logs != "" {
				t.Errorf("restart: same key = %t, log = %q", again == secret, logs)
			}
		})
	}
}

// 키를 읽거나 저장할 수 없으면 공개된 값이나 새 키로 넘어가지 않고 오류를 돌려준다.
func TestLoadFailsWithoutUsableJWTSecret(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}
	for name, prepare := range map[string]func(dir string) error{
		"cannot read": func(dir string) error { return os.WriteFile(filepath.Join(dir, ".jwt_secret"), []byte("key"), 0) },
		"cannot save": func(dir string) error { return os.Chmod(dir, 0500) },
	} {
		for _, value := range []string{"", "your_secret_key"} {
			t.Run(name+" "+value, func(t *testing.T) {
				dir := t.TempDir()
				if err := prepare(dir); err != nil {
					t.Fatal(err)
				}
				t.Setenv("DATA_DIR", dir)
				t.Setenv("JWT_SECRET", value)
				cfg, err := Load()
				if err == nil || cfg != nil {
					t.Fatalf("Load() = %v, %v, want only an error", cfg, err)
				}
				if !strings.Contains(err.Error(), filepath.Join(dir, ".jwt_secret")) {
					t.Errorf("error = %q, want it to name the key file", err)
				}
			})
		}
	}
}

// 키가 없는 것을 확인하고 새 키를 쓰는 사이에 다른 키가 저장돼도 먼저 저장된 키를 쓴다.
func TestAppendJWTSecretKeepsEarlierKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), jwtSecretFile)
	earlier := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("a"), 32))
	if err := os.WriteFile(path, []byte(earlier), 0600); err != nil { // 줄바꿈 없이 끝난다.
		t.Fatal(err)
	}
	if err := appendJWTSecret(path, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("b"), 32))); err != nil {
		t.Fatal(err)
	}
	if secret, err := readJWTSecret(path); err != nil || secret != earlier {
		t.Errorf("key = %q (error %v), want the earlier one", secret, err)
	}
}

func TestStoredJWTSecretWithSimultaneousStarts(t *testing.T) {
	for name, content := range map[string][]byte{
		"no file":      nil,
		"empty file":   {},
		"damaged file": []byte("damaged"),
	} {
		t.Run(name, func(t *testing.T) {
			for range 20 {
				path := filepath.Join(t.TempDir(), jwtSecretFile)
				if content != nil {
					if err := os.WriteFile(path, content, 0600); err != nil {
						t.Fatal(err)
					}
				}
				secrets := make([]string, 16)
				var createdCount atomic.Int32
				start := make(chan struct{})
				var wg sync.WaitGroup
				for i := range secrets {
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						secret, created, err := storedJWTSecret(path)
						if err != nil {
							t.Error(err)
						}
						if created {
							createdCount.Add(1)
						}
						secrets[i] = secret
					}()
				}
				close(start)
				wg.Wait()

				restarted, created, err := storedJWTSecret(path)
				if err != nil || created {
					t.Fatalf("restart: created = %t, error = %v", created, err)
				}
				for _, secret := range secrets {
					if secret != restarted {
						t.Fatal("servers started at the same time use different keys")
					}
				}
				if n := createdCount.Load(); n != 1 {
					t.Fatalf("%d servers say that they created the key, want 1", n)
				}
			}
		})
	}
}
