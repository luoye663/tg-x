package app

import (
	"strings"
	"testing"

	"tg-x/internal/config"
	"tg-x/internal/egress"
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

func TestNetworkPolicy(t *testing.T) {
	old := config.Config{ProxyDNS: config.ProxyDNS{Enabled: true, URL: "https://dns.example/query?secret"}, ChinaBypass: config.ChinaBypass{Enabled: true, AutoUpdate: true, URLs: []string{"https://rules.example/ip?secret"}, DownloadExit: "xray", IntervalHours: 24}}
	masked := old
	masked.ProxyDNS.URL, masked.ChinaBypass.URLs = "***", nil
	if err := validateNetwork(&masked, old); err != nil || masked.ProxyDNS != old.ProxyDNS || masked.ChinaBypass.URLs[0] != old.ChinaBypass.URLs[0] {
		t.Fatal("脱敏配置覆盖了原地址")
	}
	for _, raw := range []string{"http://example.org/list", "https://localhost/list", "https://[::1]/", "https://169.254.169.254/", "https://name:secret@example.org/"} {
		cfg := old
		cfg.ChinaBypass.URLs = []string{raw}
		if err := validateNetwork(&cfg, old); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("无效列表地址未被拦截或泄露了地址")
		}
	}
	app := App{cfg: old}
	index, data, err := egress.ParseRules([]byte("1.2.3.4"))
	if err != nil {
		t.Fatal(err)
	}
	app.installRules(&ruleUpdate{index: index, data: data, at: 100})
	if app.nextUpdate() != 0 {
		t.Fatal("未选择 Xray 时应暂停更新")
	}
	changed := old
	changed.ChinaBypass.URLs = []string{"https://rules.example/new"}
	if _, err := app.prepareRules(changed, nil); err == nil || app.rules.Load() != index || app.updated != 100 {
		t.Fatal("新规则获取失败时应保留已有索引")
	}
	app.cfg.ChinaBypass.DownloadExit = "direct"
	if app.nextUpdate() != 86500 {
		t.Fatal("未按设置计算更新间隔")
	}
}
