package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Config is the fx-lark configuration. Values are read from
// ~/.fx-lark/config.json (or -config) and can be overridden by FX_LARK_*
// environment variables. When AppID/AppSecret are still empty, the pi feishu
// bridge config (~/.pi/agent/feishu/config.pi.json) is used as a fallback.
type Config struct {
	AppID          string `json:"appId"`
	AppSecret      string `json:"appSecret"`
	Domain         string `json:"domain"`
	Workspace      string `json:"workspace"`
	PermissionMode string `json:"permissionMode"`
	GroupPolicy    string `json:"groupPolicy"`
	Streaming      *bool  `json:"streaming,omitempty"`
	ReactEmoji     string `json:"reactEmoji,omitempty"`
	FXBin          string `json:"fxBin"`
	StatePath      string `json:"statePath"`
	Debug          bool   `json:"debug,omitempty"`
}

const (
	DomainFeishu = "feishu"
	DomainLark   = "lark"
)

func HomeDir() string {
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return h
	}
	return "."
}

func DefaultConfigPath() string {
	return filepath.Join(HomeDir(), ".fx-lark", "config.json")
}

func DefaultStatePath() string {
	return filepath.Join(HomeDir(), ".fx-lark", "state.json")
}

func piFeishuConfigPath() string {
	return filepath.Join(HomeDir(), ".pi", "agent", "feishu", "config.pi.json")
}

// Load resolves the effective configuration.
func Load(path string) (*Config, error) {
	cfg := &Config{
		PermissionMode: "auto",
		GroupPolicy:    "mention",
		FXBin:          "fx",
		StatePath:      DefaultStatePath(),
	}

	if path == "" {
		path = os.Getenv("FX_LARK_CONFIG")
	}
	if path == "" {
		path = DefaultConfigPath()
	}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	// Reuse the existing pi feishu app credentials when our own config lacks them.
	if cfg.AppID == "" || cfg.AppSecret == "" {
		if data, err := os.ReadFile(piFeishuConfigPath()); err == nil {
			var pi struct {
				AppID       string `json:"appId"`
				AppSecret   string `json:"appSecret"`
				Domain      string `json:"domain"`
				GroupPolicy string `json:"groupPolicy"`
				ReactEmoji  string `json:"reactEmoji"`
			}
			if json.Unmarshal(data, &pi) == nil {
				if cfg.AppID == "" {
					cfg.AppID = pi.AppID
				}
				if cfg.AppSecret == "" {
					cfg.AppSecret = pi.AppSecret
				}
				if cfg.Domain == "" {
					cfg.Domain = pi.Domain
				}
				if cfg.ReactEmoji == "" {
					cfg.ReactEmoji = pi.ReactEmoji
				}
			}
		}
	}

	applyEnv(cfg)

	if cfg.ReactEmoji == "" {
		cfg.ReactEmoji = "Get"
	}
	if cfg.Domain == "" {
		cfg.Domain = DomainFeishu
	}
	cfg.Domain = strings.ToLower(cfg.Domain)
	if cfg.Domain != DomainFeishu && cfg.Domain != DomainLark {
		return nil, fmt.Errorf("invalid domain %q (want feishu or lark)", cfg.Domain)
	}
	if cfg.PermissionMode == "" {
		cfg.PermissionMode = "auto"
	}
	switch cfg.PermissionMode {
	case "auto", "ask", "full-access", "yolo":
	default:
		return nil, fmt.Errorf("invalid permissionMode %q (want auto, ask, or full-access)", cfg.PermissionMode)
	}
	if cfg.GroupPolicy == "" {
		cfg.GroupPolicy = "mention"
	}
	if cfg.GroupPolicy != "mention" && cfg.GroupPolicy != "open" {
		return nil, fmt.Errorf("invalid groupPolicy %q (want mention or open)", cfg.GroupPolicy)
	}
	if cfg.Workspace == "" {
		wd, err := os.Getwd()
		if err != nil {
			wd = HomeDir()
		}
		cfg.Workspace = wd
	}
	abs, err := filepath.Abs(cfg.Workspace)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace: %w", err)
	}
	cfg.Workspace = abs
	if cfg.FXBin == "" {
		cfg.FXBin = "fx"
	}
	if cfg.StatePath == "" {
		cfg.StatePath = DefaultStatePath()
	}
	if strings.HasPrefix(cfg.StatePath, "~") {
		cfg.StatePath = filepath.Join(HomeDir(), strings.TrimPrefix(cfg.StatePath, "~"))
	}
	if cfg.AppID == "" || cfg.AppSecret == "" {
		return nil, fmt.Errorf("feishu appId/appSecret not configured: set them in %s, FX_LARK_APP_ID/FX_LARK_APP_SECRET, or ~/.pi/agent/feishu/config.pi.json", DefaultConfigPath())
	}
	return cfg, nil
}

func applyEnv(cfg *Config) {
	if v := os.Getenv("FX_LARK_APP_ID"); v != "" {
		cfg.AppID = v
	}
	if v := os.Getenv("FX_LARK_APP_SECRET"); v != "" {
		cfg.AppSecret = v
	}
	if v := os.Getenv("FX_LARK_DOMAIN"); v != "" {
		cfg.Domain = v
	}
	if v := os.Getenv("FX_LARK_WORKSPACE"); v != "" {
		cfg.Workspace = v
	}
	if v := os.Getenv("FX_LARK_PERMISSION_MODE"); v != "" {
		cfg.PermissionMode = v
	}
	if v := os.Getenv("FX_LARK_GROUP_POLICY"); v != "" {
		cfg.GroupPolicy = v
	}
	if v := os.Getenv("FX_LARK_FX_BIN"); v != "" {
		cfg.FXBin = v
	}
	if v := os.Getenv("FX_LARK_REACT_EMOJI"); v != "" {
		cfg.ReactEmoji = v
	}
	if v := os.Getenv("FX_LARK_STATE_PATH"); v != "" {
		cfg.StatePath = v
	}
	if v := os.Getenv("FX_LARK_DEBUG"); v == "1" || strings.EqualFold(v, "true") {
		cfg.Debug = true
	}
}

func (c *Config) StreamingEnabled() bool {
	if c.Streaming == nil {
		return true
	}
	return *c.Streaming
}

func (c *Config) BaseURL() string {
	if c.Domain == DomainLark {
		return "https://open.larksuite.com"
	}
	return "https://open.feishu.cn"
}
