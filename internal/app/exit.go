package app

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"tg-x/internal/config"
	"tg-x/internal/egress"
	"tg-x/internal/xmedia"
	"tg-x/internal/xray"
)

func normalizeExit(cfg *config.Config) error {
	if cfg.Exit == "" {
		cfg.Exit = "direct"
		if cfg.Proxy != "" {
			cfg.Exit = "socks5"
		}
	}
	switch cfg.Exit {
	case "direct":
	case "socks5":
		if cfg.Proxy == "" {
			return errors.New("请填写 SOCKS5 地址")
		}
	case "xray":
		if cfg.NodeID == "" {
			return errors.New("请选择 Xray 节点")
		}
		return nil
	default:
		return errors.New("网络出口无效")
	}
	cfg.NodeID = ""
	return nil
}

// 调用者持有 a.mu；空地址表示直连，内核离线时必须返回不可连接的本地出口。
func (a *App) effectiveProxy() string {
	if a.gate != nil && (a.cfg.Exit != "xray" || a.core.Alive()) {
		return a.gate.Proxy
	}
	switch a.cfg.Exit {
	case "direct":
		return ""
	case "xray":
		if !a.core.Alive() {
			return "socks5://127.0.0.1:0"
		}
		return a.core.Proxy
	default:
		return a.cfg.Proxy
	}
}

func (a *App) acquireProxy() (string, func()) {
	proxy := a.effectiveProxy()
	gate := a.gate
	gate.Acquire()
	if a.cfg.Exit == "xray" && a.core != nil {
		release := a.core.Acquire()
		return proxy, func() { gate.Release(); release() }
	}
	return proxy, gate.Release
}

func (a *App) restoreNode() bool {
	a.exitMu.Lock()
	defer a.exitMu.Unlock()
	a.mu.Lock()
	cfg := a.cfg
	needed := a.cfg.Exit == "xray" && !a.core.Alive()
	a.mu.Unlock()
	if !needed {
		return true
	}
	proc, _, err := a.startNode(cfg.NodeID, false, cfg)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.coreError = err.Error()
		return false
	}
	gate, err := a.newGateway(cfg, proc)
	if err != nil {
		proc.Release()
		a.coreError = err.Error()
		return false
	}
	a.gate.Release()
	a.gate = gate
	a.core.Release()
	a.core, a.coreError = proc, ""
	return true
}

func (a *App) watchNode(ctx context.Context) {
	delay := time.Second
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
			if a.restoreNode() {
				delay = time.Second
			} else {
				delay = min(30*time.Second, delay*2)
			}
		}
	}
}

func (a *App) nodeLink(id string) (string, string, error) {
	var name string
	var secret []byte
	if err := a.db.QueryRow("SELECT name,secret FROM xray_nodes WHERE id=?", id).Scan(&name, &secret); err != nil {
		return "", "", errors.New("节点不存在或无法读取")
	}
	link, err := a.vault.Open(nil, nil, secret, []byte("tg-x/node/"+id))
	if err != nil {
		return "", "", errors.New("无法解密节点，请检查 x.key")
	}
	return name, string(link), nil
}

func (a *App) startNode(id string, test bool, cfg config.Config) (*xray.Process, int64, error) {
	name, link, err := a.nodeLink(id)
	if err != nil {
		return nil, 0, err
	}
	node, err := xray.Parse(link)
	if err != nil {
		return nil, 0, err
	}
	node.Name = name
	if test {
		return a.probeNode(a.ctx, node, cfg)
	}
	proc, err := xray.Start(a.ctx, node)
	return proc, 0, err
}

func (a *App) probeNode(parent context.Context, node xray.Node, cfg config.Config) (*xray.Process, int64, error) {
	if !a.probeMu.TryLock() {
		return nil, 0, errors.New("正在检测节点，请稍后重试")
	}
	defer a.probeMu.Unlock()
	proc, err := xray.Start(a.ctx, node)
	if err != nil {
		return nil, 0, err
	}
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	start := time.Now()
	err = probeUpstream(ctx, proc.Proxy, dohURL(cfg))
	if err != nil || !proc.Alive() {
		proc.Release()
		if err == nil {
			err = errors.New("Xray 已退出")
		}
		return nil, 0, err
	}
	return proc, time.Since(start).Milliseconds(), nil
}

func probeUpstream(ctx context.Context, upstream, doh string) error {
	client, err := xmedia.Client(upstream)
	if err != nil {
		return err
	}
	if doh != "" {
		router, err := egress.NewRouter(upstream, doh, nil)
		if err != nil {
			return err
		}
		defer router.Close()
		client.Transport = &http.Transport{DialContext: router.DialContext}
	}
	defer client.CloseIdleConnections()
	return probeX(ctx, client)
}

type nodeInput struct {
	ID, Name, Link, Credential string
	Fields                     *xray.Fields
}

func (a *App) parseNode(input nodeInput) (xray.Node, string, error) {
	link := strings.TrimSpace(input.Link)
	if input.ID != "" {
		_, old, err := a.nodeLink(input.ID)
		if err != nil {
			return xray.Node{}, "", err
		}
		if link == "" {
			link = old
		}
	}
	var node xray.Node
	var err error
	if link != "" || input.Fields == nil {
		node, err = xray.Parse(link)
		if err != nil {
			return node, "", err
		}
	}
	if input.Fields != nil {
		node, link, err = input.Fields.Apply(node, input.Credential)
		if err != nil {
			return node, "", err
		}
	}
	if name := strings.TrimSpace(input.Name); name != "" {
		node.Name = name
	}
	if len(node.Name) > 160 || strings.ContainsAny(node.Name, "\r\n\x00") {
		return node, link, errors.New("节点名称过长或包含无效字符")
	}
	return node, link, err
}

func (a *App) saveNode(ctx context.Context, input nodeInput, remove bool) error {
	a.exitMu.Lock()
	defer a.exitMu.Unlock()
	a.mu.Lock()
	active := input.ID != "" && input.ID == a.cfg.NodeID
	cfg := a.cfg
	a.mu.Unlock()
	if remove {
		if active {
			return errors.New("请先切换到其他出口")
		}
		_, err := a.db.Exec("DELETE FROM xray_nodes WHERE id=?", input.ID)
		return err
	}
	node, link, err := a.parseNode(input)
	if err != nil {
		return err
	}
	if input.ID == "" {
		input.ID = nonce()
	}
	var candidate *xray.Process
	if active && (strings.TrimSpace(input.Link) != "" || input.Fields != nil) {
		candidate, _, err = a.probeNode(ctx, node, cfg)
		if err != nil {
			return err
		}
		defer func() { candidate.Release() }()
	}
	var gate *egress.Gateway
	if candidate != nil {
		gate, err = a.newGateway(cfg, candidate)
		if err != nil {
			return err
		}
		defer func() { gate.Release() }()
	}
	secret := a.vault.Seal(nil, nil, []byte(link), []byte("tg-x/node/"+input.ID))
	a.mu.Lock()
	defer a.mu.Unlock()
	_, err = a.db.Exec(`INSERT INTO xray_nodes(id,name,secret) VALUES(?,?,?)
 ON CONFLICT(id) DO UPDATE SET name=excluded.name,secret=excluded.secret`, input.ID, node.Name, secret)
	if err != nil {
		return errors.New("节点保存失败，请检查名称是否重复")
	}
	if candidate != nil {
		a.gate.Release()
		a.gate, gate = gate, nil
		a.core.Release()
		a.core, candidate, a.coreError = candidate, nil, ""
	} else if active && a.core != nil {
		a.core.Name = node.Name
	}
	return nil
}

func (a *App) listNodes(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	running, failure := a.core.Alive(), a.coreError
	a.mu.Unlock()
	rows, err := a.db.Query("SELECT id,name,secret FROM xray_nodes ORDER BY name")
	if err != nil {
		reject(w, err)
		return
	}
	defer rows.Close()
	nodes := []M{}
	for rows.Next() {
		var id, name string
		var secret []byte
		if err := rows.Scan(&id, &name, &secret); err != nil {
			reject(w, err)
			return
		}
		link, err := a.vault.Open(nil, nil, secret, []byte("tg-x/node/"+id))
		node, parseErr := xray.Parse(string(link))
		if err != nil || parseErr != nil {
			node.Protocol = "不可用"
		}
		nodes = append(nodes, M{"ID": id, "Name": name, "Protocol": node.Protocol, "Network": node.Network, "Security": node.Security})
	}
	if err := rows.Err(); err != nil {
		reject(w, err)
		return
	}
	reply(w, M{"nodes": nodes, "running": running, "error": failure})
}

func (a *App) nodeRoutes(router chi.Router) {
	router.Get("/nodes", a.listNodes)
	router.Get("/nodes/{node}", func(w http.ResponseWriter, r *http.Request) {
		node, _, err := a.parseNode(nodeInput{ID: chi.URLParam(r, "node")})
		if err != nil {
			reject(w, err)
			return
		}
		reply(w, node.Fields)
	})
	mutate := func(w http.ResponseWriter, r *http.Request) {
		var input nodeInput
		if r.Method != http.MethodDelete && !read(w, r, &input) {
			return
		}
		input.ID = chi.URLParam(r, "node")
		if err := a.saveNode(r.Context(), input, r.Method == http.MethodDelete); err != nil {
			reject(w, err)
			return
		}
		reply(w, true)
	}
	router.Post("/nodes", mutate)
	router.Put("/nodes/{node}", mutate)
	router.Delete("/nodes/{node}", mutate)
	router.Post("/nodes/parse", func(w http.ResponseWriter, r *http.Request) {
		var input nodeInput
		if !read(w, r, &input) {
			return
		}
		node, err := xray.Parse(input.Link)
		if err != nil {
			reject(w, err)
			return
		}
		reply(w, struct {
			xray.Node
			Fields xray.Fields
		}{node, node.Fields})
	})
	router.Post("/nodes/test", func(w http.ResponseWriter, r *http.Request) {
		var input nodeInput
		if !read(w, r, &input) {
			return
		}
		node, _, err := a.parseNode(input)
		if err != nil {
			reject(w, err)
			return
		}
		a.mu.Lock()
		cfg := a.cfg
		a.mu.Unlock()
		proc, latency, err := a.probeNode(r.Context(), node, cfg)
		if err != nil {
			reject(w, err)
			return
		}
		proc.Release()
		reply(w, M{"latency": latency})
	})
}
