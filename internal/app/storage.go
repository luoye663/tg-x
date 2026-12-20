package app

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"

	"tg-x/internal/config"
	"tg-x/internal/fileutil"
	"tg-x/internal/xmedia"
)

type storageInput struct {
	config.Storage
	Password string
	Version  int
}

func (a *App) initStorage() error {
	var has int
	if err := a.db.QueryRow("SELECT count(*) FROM pragma_table_info('trash') WHERE name='store'").Scan(&has); err != nil {
		return err
	}
	if has == 0 {
		if _, err := a.db.Exec("ALTER TABLE trash ADD COLUMN store TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	if _, err := a.db.Exec("CREATE TABLE IF NOT EXISTS storage_keys(id TEXT PRIMARY KEY, secret BLOB NOT NULL)"); err != nil {
		return err
	}
	keyPath := filepath.Join(a.data, "storage.key")
	key, err := os.ReadFile(keyPath)
	if os.IsNotExist(err) {
		var count int
		if err = a.db.QueryRow("SELECT count(*) FROM storage_keys").Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			return errors.New("请恢复 data/storage.key")
		}
		key = make([]byte, 32)
		rand.Read(key)
		f, e := os.OpenFile(keyPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		_, err = f.Write(key)
		if err == nil {
			err = f.Sync()
		}
		ce := f.Close()
		if err == nil {
			err = ce
		}
	}
	if err != nil {
		return err
	}
	if len(key) != 32 {
		return errors.New("存储密钥无效")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	a.storeVault, err = cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return err
	}
	dir := filepath.Join(a.data, "remote-work")
	if err = os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	if st, e := os.Lstat(dir); e != nil || !st.IsDir() {
		return fileutil.ErrInvalidPath
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, f := range files {
		if strings.HasPrefix(f.Name(), "rclone-") {
			if err = os.Remove(filepath.Join(dir, f.Name())); err != nil {
				return err
			}
		}
	}
	a.remoteSlots = make(chan struct{}, 8)
	a.remotes = map[string]*remoteDisk{}
	changed := false
	for i, s := range a.cfg.Stores {
		if s.ID == "" {
			s.ID = nonce()
			s.Type = "local"
			a.cfg.Stores[i] = s
			changed = true
		}
		if s.Remote() {
			var encrypted []byte
			if err = a.db.QueryRow("SELECT secret FROM storage_keys WHERE id=?", s.ID).Scan(&encrypted); err != nil {
				return err
			}
			raw, e := a.storeVault.Open(nil, nil, encrypted, []byte(s.ID))
			if e != nil {
				return errors.New("远程存储凭证无法解密")
			}
			a.remotes[s.ID] = a.newRemote(s, string(raw))
		}
	}
	if changed {
		if err = a.save(a.cfg); err != nil {
			return err
		}
	}
	// 老版本以名称和目录定位本地存储。写回任务 ID 后，即使存储改名并重启也能找到原位置。
	for _, s := range a.cfg.Stores {
		if !s.Remote() {
			_, e := a.db.Exec("UPDATE tasks SET body=json_set(body,'$.Target.ID',?,'$.Target.Type','local') WHERE coalesce(json_extract(body,'$.Target.ID'),'')='' AND json_extract(body,'$.Target.Name')=? AND json_extract(body,'$.Target.Path')=?", s.ID, s.Name, s.Path)
			if e != nil {
				return e
			}
		}
	}
	return nil
}

func (a *App) testStorage(ctx context.Context, in storageInput) (config.Storage, *remoteDisk, error) {
	s := in.Storage
	if err := s.Validate(); err != nil {
		return s, nil, err
	}
	if !s.Remote() {
		return s, nil, a.probe(s.Path)
	}
	if strings.ContainsAny(in.Password, "\r\n\x00") {
		return s, nil, errors.New("密码包含不支持的字符")
	}
	// 只允许在原连接上复用密码，防止把已保存的凭证发送给另一台服务器。
	a.mu.Lock()
	old := a.remotes[s.ID]
	a.mu.Unlock()
	pass := ""
	if in.Password == "" && old != nil {
		if !old.spec.SameLocation(s) {
			return s, nil, errors.New("修改连接参数时请重新输入密码")
		}
		pass = old.pass
	} else if in.Password != "" {
		cmd := command(ctx, "rclone", "obscure", "-")
		cmd.Stdin = strings.NewReader(in.Password + "\n")
		out, err := cmd.Output()
		if err != nil {
			return s, nil, errors.New("无法启动 Rclone，请检查安装")
		}
		pass = strings.TrimSpace(string(out))
	}
	r := a.newRemote(s, pass)
	e := r.probe(ctx)
	if old != nil && old.spec.SameLocation(s) && in.Password == "" {
		if e == nil {
			old.last.Store(now())
		} else {
			old.last.Store(-now())
		}
	}
	return s, r, e
}
func (a *App) mutateStorage(id string, in storageInput, s config.Storage, rd *remoteDisk, remove bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	c := a.cfg
	if c.Version != in.Version {
		return errors.New("配置已变化，请刷新")
	}
	c.Stores = slices.Clone(c.Stores)
	c.Users = slices.Clone(c.Users)
	i := slices.IndexFunc(c.Stores, func(st config.Storage) bool { return st.ID == id })
	if id != "" && i < 0 {
		return errors.New("存储不存在")
	}
	if id == "" {
		id = nonce()
	}
	s.ID = id
	for _, v := range c.Stores {
		if !remove && v.Name == s.Name && v.ID != id {
			return errors.New("存储名称重复")
		}
	}
	if i >= 0 {
		old := c.Stores[i]
		if !remove && old.Type != s.Type {
			return errors.New("更换类型请新建存储")
		}
		if current := a.remotes[id]; current != nil && current.active > 0 {
			return errors.New("存储正在使用，请稍后再试")
		}
		if remove || !old.SameLocation(s) || in.Password != "" {
			for _, j := range a.jobs {
				if j.Target.ID == id && !j.done() {
					return errors.New("存在未结束的关联任务")
				}
			}
			var n int
			if err := a.db.QueryRow("SELECT count(*) FROM trash WHERE store=?", id).Scan(&n); err != nil {
				return err
			}
			if n > 0 && (remove || !old.SameLocation(s)) {
				return errors.New("请先处理该存储的回收项")
			}
			if old.Remote() && !remove {
				before, after := old, s
				before.User = after.User
				before.Domain = after.Domain
				before.TLS = after.TLS
				if !before.SameLocation(after) {
					return errors.New("更换远程位置请新建存储，保留原任务与回收站关联")
				}
			}
		}
		for k, u := range c.Users {
			if !slices.Contains(u.Allowed, old.Name) {
				continue
			}
			if remove {
				return errors.New("请先解除用户授权")
			}
			u.Allowed = slices.Clone(u.Allowed)
			for k, v := range u.Allowed {
				if v == old.Name {
					u.Allowed[k] = s.Name
				}
			}
			if u.Default == old.Name {
				u.Default = s.Name
			}
			c.Users[k] = u
		}
		if remove {
			c.Stores = slices.Delete(c.Stores, i, i+1)
		} else {
			c.Stores[i] = s
		}
	} else {
		c.Stores = append(c.Stores, s)
	}
	c.Version++
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("INSERT OR REPLACE INTO settings VALUES(1,?)", encode(c)); err != nil {
		return err
	}
	if rd != nil {
		rd.spec = s
		secret := a.storeVault.Seal(nil, nil, []byte(rd.pass), []byte(id))
		_, err = tx.Exec("INSERT OR REPLACE INTO storage_keys VALUES(?,?)", id, secret)
	} else {
		_, err = tx.Exec("DELETE FROM storage_keys WHERE id=?", id)
	}
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	a.cfg = c
	if rd == nil {
		delete(a.remotes, id)
	} else {
		a.remotes[id] = rd
	}
	for _, j := range a.jobs {
		if j.Target.ID == id && !remove {
			j.Target.Name = s.Name
		}
	}
	a.log("管理员更新存储 %s", id)
	return nil
}

// 返回上次实际访问结果，刷新控制台时不主动连接所有远程服务器。
func (a *App) storageStatus() map[string]string {
	result := map[string]string{}
	for _, s := range a.cfg.Stores {
		if d := a.remotes[s.ID]; d != nil {
			n := d.last.Load()
			switch {
			case n < 0:
				result[s.ID] = "最近访问失败"
			case n > 0:
				result[s.ID] = "最近访问成功"
			default:
				result[s.ID] = "尚未访问"
			}
		} else {
			result[s.ID] = "本地目录"
		}
	}
	return result
}
func (a *App) storageRoutes(p chi.Router) {
	p.Get("/storages", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		status := a.storageStatus()
		stores := a.cfg.Stores
		version := a.cfg.Version
		a.mu.Unlock()
		reply(w, M{"stores": stores, "status": status, "version": version})
	})
	handle := func(test bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var in storageInput
			if !read(w, r, &in) {
				return
			}
			id := chi.URLParam(r, "id")
			if !test {
				in.ID = id
			}
			if r.Method == "DELETE" {
				if err := a.mutateStorage(id, in, config.Storage{}, nil, true); err != nil {
					reject(w, err)
					return
				}
			} else {
				ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
				defer cancel()
				s, rd, err := a.testStorage(ctx, in)
				if err == nil && !test {
					err = a.mutateStorage(id, in, s, rd, false)
				}
				if err != nil {
					reject(w, err)
					return
				}
			}
			reply(w, true)
		}
	}
	p.Post("/storages/test", handle(true))
	p.Post("/storages", handle(false))
	p.Put("/storages/{id}", handle(false))
	p.Delete("/storages/{id}", handle(false))
	p.Post("/proxy/test", a.testProxy)
}

func (a *App) testProxy(w http.ResponseWriter, r *http.Request) {
	var in struct{ Proxy string }
	if !read(w, r, &in) {
		return
	}
	if in.Proxy == "***" {
		a.mu.Lock()
		proxy, release := a.acquireProxy()
		in.Proxy = proxy
		a.mu.Unlock()
		defer release()
	}
	u, e := url.Parse(in.Proxy)
	if e != nil || u.Scheme != "socks5" || u.Hostname() == "" || u.Port() == "" {
		reject(w, errors.New("请先配置 SOCKS5 代理"))
		return
	}
	client, e := xmedia.Client(in.Proxy)
	if e != nil {
		reject(w, e)
		return
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	start := time.Now()
	if err := probeX(ctx, client); err != nil {
		reject(w, err)
		return
	}
	reply(w, M{"message": fmt.Sprintf("代理连接成功，已通过 %s 访问 X，耗时 %d ms", u.Host, time.Since(start).Milliseconds())})
}

// 使用公开资源测试 HTTPS 连通性，避免 CDN 根路径固定返回 404。
func probeX(ctx context.Context, client *http.Client) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://x.com/robots.txt", nil)
	res, err := client.Do(req)
	if err != nil {
		var network net.Error
		var certificate *tls.CertificateVerificationError
		msg := strings.ToLower(err.Error())
		switch {
		case errors.As(err, &network) && network.Timeout():
			return errors.New("代理连接超时，请检查地址和网络")
		case errors.As(err, &certificate):
			return errors.New("访问 X 时 TLS 证书校验失败，请检查系统时间和证书信任链")
		case strings.Contains(msg, "authentication"):
			return errors.New("代理认证失败，请检查用户名和密码")
		case errors.Is(err, syscall.ENETUNREACH), strings.Contains(msg, "network unreachable"), strings.Contains(msg, "host unreachable"):
			return errors.New("代理报告网络或目标不可达，请检查出口路由")
		case errors.Is(err, syscall.ECONNREFUSED), strings.Contains(msg, "connection refused"):
			return errors.New("连接被拒绝，请检查代理地址、端口和出口")
		case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ECONNRESET):
			return errors.New("通过代理访问 X 时连接提前关闭，请检查节点协议、凭据和 TLS 配置")
		case strings.Contains(msg, "socks"):
			return errors.New("SOCKS5 未能建立到 X 的连接，请检查节点配置和出口网络")
		default:
			return errors.New("代理连接失败，请检查地址和网络")
		}
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusForbidden:
		return errors.New("代理已连通，X 拒绝访问（HTTP 403），请检查代理出口")
	case http.StatusTooManyRequests:
		return errors.New("代理已连通，X 请求限流（HTTP 429），请稍后重试")
	default:
		return fmt.Errorf("代理已连通，X 测试地址响应异常（HTTP %d）", res.StatusCode)
	}
}
