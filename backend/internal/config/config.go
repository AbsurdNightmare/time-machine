package config

import (
	"os"
	"strings"
)

type Config struct {
	Addr                  string
	DBPath                string
	APIKey                string
	ReadKey               string
	CallbackSecret        string
	EncryptionKey         string
	PublicBaseURL         string
	AllowOrigins          []string
	EnableDemo            bool
	AllowCallbackHosts    []string
	AllowPrivateCallbacks bool
}

func Load() Config {
	return Config{
		Addr:                  env("TM_ADDR", ":8888"),
		DBPath:                env("TM_DB", "time-machine.db"),
		APIKey:                env("TM_API_KEY", "dev-key-change-me"),
		ReadKey:               env("TM_READ_KEY", ""),
		CallbackSecret:        env("TM_CALLBACK_SECRET", ""),
		EncryptionKey:         env("TM_ENCRYPTION_KEY", ""),
		PublicBaseURL:         env("TM_PUBLIC_URL", "http://localhost:8888"),
		AllowOrigins:          splitCSV(env("TM_ALLOW_ORIGINS", "http://localhost:3100,http://127.0.0.1:3100,http://localhost:3000,http://127.0.0.1:3000")),
		EnableDemo:            env("TM_DEMO", "1") == "1",
		AllowCallbackHosts:    splitCSV(env("TM_CALLBACK_ALLOW_HOSTS", "")),
		AllowPrivateCallbacks: env("TM_ALLOW_PRIVATE_CALLBACKS", "0") == "1",
	}
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}
