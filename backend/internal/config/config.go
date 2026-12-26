package config

import (
	"os"
	"path/filepath"
)

const defaultPluginRegistryURL = "https://raw.githubusercontent.com/kumiho-plugin/kumiho-plugin-registry/main/index.json"

type Config struct {
	Port              string
	DatabasePath      string
	JWTSecret         string
	PluginSecretKey   string
	DataDir           string
	PluginDir         string
	PluginRegistryURL string
	CookieDomain      string // 쿠키 도메인 (빈 값 = 현재 도메인)
	CookieSecure      bool   // HTTPS 전용 쿠키 여부
}

// Load는 환경변수에서 설정을 읽는다. JWT_SECRET이 없으면 서명 키를 만들어 데이터 폴더에 저장한다.
func Load() (*Config, error) {
	env := getEnv("ENVIRONMENT", "development")
	dataDir := getEnv("DATA_DIR", "./data")
	jwtSecret, err := loadJWTSecret(os.Getenv("JWT_SECRET"), dataDir)
	if err != nil {
		return nil, err
	}
	return &Config{
		Port:              getEnv("PORT", "9999"),
		DatabasePath:      getEnv("DATABASE_PATH", filepath.Join(dataDir, "kumiho.db")),
		JWTSecret:         jwtSecret,
		PluginSecretKey:   getEnv("PLUGIN_SECRET_KEY", ""),
		DataDir:           dataDir,
		PluginDir:         getEnv("PLUGIN_DIR", filepath.Join(dataDir, "plugins")),
		PluginRegistryURL: getEnv("PLUGIN_REGISTRY_URL", defaultPluginRegistryURL),
		CookieDomain:      getEnv("COOKIE_DOMAIN", ""),
		CookieSecure:      env == "production", // 프로덕션에서만 Secure 쿠키
	}, nil
}

func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}
