package app

import (
	"testing"

	"tg-x/internal/config"
)

func TestExitSelection(t *testing.T) {
	const saved = "socks5://proxy.example:1080"
	for _, test := range []struct {
		cfg           config.Config
		mode, address string
	}{
		{config.Config{}, "direct", ""},
		{config.Config{Proxy: saved}, "socks5", saved},
		{config.Config{Proxy: saved, Exit: "direct", NodeID: "old"}, "direct", ""},
		{config.Config{Proxy: saved, Exit: "xray", NodeID: "offline"}, "xray", "socks5://127.0.0.1:0"},
	} {
		app := App{cfg: test.cfg}
		if err := normalizeExit(&app.cfg); err != nil {
			t.Fatal(err)
		}
		if app.cfg.Exit != test.mode || app.effectiveProxy() != test.address || app.cfg.Proxy != test.cfg.Proxy || test.mode != "xray" && app.cfg.NodeID != "" {
			t.Errorf("出口选择错误：%s", test.mode)
		}
	}
	for _, mode := range []string{"xray", "socks5", "unknown"} {
		if normalizeExit(&config.Config{Exit: mode}) == nil {
			t.Errorf("接受了不完整的出口配置：%s", mode)
		}
	}
}
