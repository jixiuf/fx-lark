package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"fx-lark/internal/bridge"
	"fx-lark/internal/config"
	"fx-lark/internal/feishu"
	"fx-lark/internal/state"
)

func main() {
	configPath := flag.String("config", "", "path to config json (default ~/.fx-lark/config.json or FX_LARK_CONFIG)")
	showVersion := flag.Bool("version", false, "print version")
	flag.Parse()

	if *showVersion {
		fmt.Println("fx-lark 0.1.0")
		return
	}

	logger := log.New(os.Stderr, "fx-lark ", log.LstdFlags)

	cfg, err := config.Load(*configPath)
	if err != nil {
		logger.Fatalf("config: %v", err)
	}
	store, err := state.Open(cfg.StatePath)
	if err != nil {
		logger.Fatalf("state: %v", err)
	}
	fc := feishu.NewClient(cfg.AppID, cfg.AppSecret, cfg.BaseURL())
	b := bridge.New(cfg, fc, store, logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger.Printf("starting fx-lark: app=%s domain=%s workspace=%s permission=%s group=%s streaming=%v",
		cfg.AppID, cfg.Domain, cfg.Workspace, cfg.PermissionMode, cfg.GroupPolicy, cfg.StreamingEnabled())

	if err := b.Run(ctx); err != nil && ctx.Err() == nil {
		logger.Fatalf("run: %v", err)
	}
	logger.Printf("stopped")
}
