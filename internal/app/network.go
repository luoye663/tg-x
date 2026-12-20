package app

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"

	"tg-x/internal/config"
	"tg-x/internal/egress"
	"tg-x/internal/xray"
)

type networkState struct {
	gate    *egress.Gateway
	rules   atomic.Pointer[egress.Rules]
	updated int64
	failed  int64
	failure string
	loading bool
}

type ruleUpdate struct {
	index *egress.Rules
	data  []byte
	at    int64
}

func (a *App) loadNetwork() error {
	var data []byte
	err := a.db.QueryRow("SELECT body,updated,failed,failure FROM network_rules WHERE id=1").Scan(&data, &a.updated, &a.failed, &a.failure)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if len(data) != 0 && a.cfg.ChinaBypass.Enabled {
		rules, _, err := egress.ParseRules(data)
		if err == nil {
			a.rules.Store(rules)
		} else {
			a.updated, a.failure = 0, "规则缓存无效，请重新更新"
		}
	}
	if a.cfg.Exit != "xray" {
		a.gate, err = a.newGateway(a.cfg, nil)
		return err
	}
	return nil
}

func validateNetwork(cfg *config.Config, old config.Config) error {
	// 用户管理使用脱敏状态提交整个配置，不能用占位符覆盖包含访问令牌的地址。
	if cfg.ProxyDNS.URL == "***" {
		cfg.ProxyDNS.URL = old.ProxyDNS.URL
	}
	if cfg.ProxyDNS.Enabled && !egress.ValidHTTPS(cfg.ProxyDNS.URL) {
		return errors.New("请填写有效的 HTTPS DoH 地址")
	}
	settings := &cfg.ChinaBypass
	if settings.URLs == nil {
		settings.URLs = old.ChinaBypass.URLs
	}
	if settings.IntervalHours == 0 && settings.DownloadExit == "" {
		*settings = old.ChinaBypass
	}
	if settings.IntervalHours < 1 || settings.IntervalHours > 720 || settings.DownloadExit != "direct" && settings.DownloadExit != "xray" {
		return errors.New("请选择规则下载出口及 1–720 小时的更新间隔")
	}
	if len(settings.URLs) > 16 || settings.Enabled && len(settings.URLs) == 0 {
		return errors.New("请填写 1–16 个大陆 IP 列表地址")
	}
	for _, raw := range settings.URLs {
		if !egress.ValidHTTPS(raw) {
			return errors.New("规则地址必须是公网 HTTPS URL")
		}
	}
	return nil
}

func dohURL(cfg config.Config) string {
	if cfg.ProxyDNS.Enabled {
		return cfg.ProxyDNS.URL
	}
	return ""
}

func (a *App) newGateway(cfg config.Config, proc *xray.Process) (*egress.Gateway, error) {
	var rules *atomic.Pointer[egress.Rules]
	upstream := cfg.Proxy
	if cfg.Exit == "xray" {
		if !proc.Alive() {
			return nil, errors.New("Xray 未就绪")
		}
		upstream = proc.Proxy
		if cfg.ChinaBypass.Enabled {
			rules = &a.rules
		}
	} else if cfg.Exit == "direct" || upstream == "" {
		return nil, nil
	}
	if !cfg.ProxyDNS.Enabled && rules == nil {
		return nil, nil
	}
	router, err := egress.NewRouter(upstream, dohURL(cfg), rules)
	if err != nil {
		return nil, err
	}
	return egress.Listen(router)
}

func (a *App) installRules(update *ruleUpdate) {
	a.rules.Store(update.index)
	a.updated, a.failed, a.failure = update.at, 0, ""
}

type ruleWriter interface {
	Exec(string, ...any) (sql.Result, error)
}

func (update *ruleUpdate) save(db ruleWriter) error {
	if update == nil {
		return nil
	}
	_, err := db.Exec("INSERT OR REPLACE INTO network_rules(id,body,updated,failed,failure) VALUES(1,?,?,0,'')", update.data, update.at)
	return err
}

// 调用者持有 exitMu 和 mu。下载期间只保留出口变更锁，不阻塞任务调度和状态查询。
func (a *App) fetchLocked(parent context.Context, cfg config.Config, proc *xray.Process) (*ruleUpdate, error) {
	var upstream, doh string
	if cfg.ChinaBypass.DownloadExit == "xray" {
		if cfg.Exit != "xray" || !proc.Alive() {
			return nil, errors.New("请先选择可用的 Xray 节点，或将规则下载出口改为直连")
		}
		upstream, doh = proc.Proxy, dohURL(cfg)
	}
	a.loading = true
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(parent, 60*time.Second)
	index, data, err := egress.Fetch(ctx, cfg.ChinaBypass.URLs, upstream, doh)
	cancel()
	a.mu.Lock()
	a.loading = false
	if err != nil {
		return nil, err
	}
	return &ruleUpdate{index: index, data: data, at: now()}, nil
}

func (a *App) prepareRules(cfg config.Config, proc *xray.Process) (*ruleUpdate, error) {
	settings := cfg.ChinaBypass
	previous := a.cfg.ChinaBypass
	if !settings.Enabled {
		if previous.Enabled {
			return &ruleUpdate{}, nil
		}
		return nil, nil
	}
	if previous.Enabled && a.rules.Load() != nil && slices.Equal(settings.URLs, previous.URLs) {
		return nil, nil
	}
	return a.fetchLocked(a.ctx, cfg, proc)
}

func (a *App) paused() bool {
	return a.cfg.ChinaBypass.DownloadExit == "xray" && (a.cfg.Exit != "xray" || !a.core.Alive())
}

func (a *App) nextUpdate() int64 {
	settings := a.cfg.ChinaBypass
	if !settings.Enabled || !settings.AutoUpdate || a.paused() {
		return 0
	}
	if a.failed > 0 {
		return a.failed + 900
	}
	return a.updated + int64(settings.IntervalHours)*3600
}

func (a *App) refreshRules(ctx context.Context, automatic bool) error {
	if !a.exitMu.TryLock() {
		return errors.New("正在变更网络设置，请稍后重试")
	}
	defer a.exitMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if next := a.nextUpdate(); automatic && (next == 0 || next > now()) {
		return nil
	}
	if !a.cfg.ChinaBypass.Enabled {
		return errors.New("请先保存并启用大陆绕过")
	}
	update, err := a.fetchLocked(ctx, a.cfg, a.core)
	if err == nil {
		if err = update.save(a.db); err == nil {
			a.installRules(update)
			return nil
		}
		err = errors.New("规则缓存写入失败")
	}
	a.failed, a.failure = now(), err.Error()
	a.db.Exec("UPDATE network_rules SET failed=?,failure=? WHERE id=1", a.failed, a.failure)
	return err
}

func (a *App) watchRules(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		a.refreshRules(ctx, true)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (a *App) networkRoutes(router chi.Router) {
	router.Get("/network/rules", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		status := M{"updated": a.updated, "next": a.nextUpdate(), "failure": a.failure, "loading": a.loading, "paused": a.paused(), "ipv4": 0, "ipv6": 0}
		if index := a.rules.Load(); index != nil {
			status["ipv4"], status["ipv6"] = index.IPv4, index.IPv6
		}
		a.mu.Unlock()
		reply(w, status)
	})
	router.Post("/network/rules/refresh", func(w http.ResponseWriter, r *http.Request) {
		if err := a.refreshRules(r.Context(), false); err != nil {
			reject(w, err)
			return
		}
		reply(w, true)
	})
}
