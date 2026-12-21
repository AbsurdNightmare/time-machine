package main

import (
	"context"
	"log"
	"net/http"
	"time"

	"backend/internal/api"
	"backend/internal/config"
	"backend/internal/hub"
	"backend/internal/model"
	"backend/internal/store"
)

func main() {
	cfg := config.Load()

	st, err := store.OpenSQLite(cfg.DBPath, cfg.EncryptionKey)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer st.Close()

	startJanitor(st)

	h := hub.New()
	srv := api.New(cfg, st, h)

	log.Printf("🚀 Time-Machine API on %s (db=%s)", cfg.Addr, cfg.DBPath)
	if cfg.APIKey == "dev-key-change-me" {
		log.Printf("⚠️  正在使用默认开发 API Key，上线前请设置 TM_API_KEY")
	}
	if cfg.ReadKey == "" {
		log.Printf("⚠️  TM_READ_KEY 未设置：读接口目前公开。对外部署前请设置 TM_READ_KEY（前端通过 BFF 代理读取）")
	}
	if cfg.CallbackSecret == "" {
		log.Printf("⚠️  TM_CALLBACK_SECRET 未设置：回调签名暂用 API Key，建议单独设置")
	}
	if cfg.EncryptionKey != "" {
		log.Printf("🔐 已启用 checkpoint/事件/输入的静态加密（TM_ENCRYPTION_KEY）")
	}
	if cfg.EnableDemo {
		log.Printf("⚠️  内置 demo 接口已开启（TM_DEMO=1），生产请关闭")
	}
	if err := http.ListenAndServe(cfg.Addr, srv); err != nil {
		log.Fatal(err)
	}
}

func startJanitor(st *store.SQLite) {
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			_, _ = st.ReapStaleRuns(ctx, model.NowMS()-30*60*1000)             // 30 分钟无事件
			_, _ = st.DeleteRunsOlderThan(ctx, model.NowMS()-30*24*60*60*1000) // 保留 30 天
			cancel()
		}
	}()
}
