package app

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"tg-x/internal/fileutil"
	"tg-x/internal/transfer"
	"tg-x/internal/xmedia"
)

type accountStatus struct {
	Status  string
	Checked int64
	Bound   bool
}

type xSession struct {
	user    int64
	ctx     context.Context
	cancel  context.CancelFunc
	dir     string
	cookies []byte
}

func (a *App) initVault() error {
	keyfile := filepath.Join(a.data, "x.key")
	key, e := os.ReadFile(keyfile)
	if os.IsNotExist(e) {
		var n int
		if err := a.db.QueryRow("SELECT count(*) FROM x_accounts").Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			return errors.New("缺少 X 凭证密钥，请恢复 data/x.key")
		}
		key = make([]byte, 32)
		rand.Read(key)
		f, err := os.OpenFile(keyfile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, e = f.Write(key)
		if e == nil {
			e = f.Sync()
		}
		closeErr := f.Close()
		if e == nil {
			e = closeErr
		}
	}
	if e != nil {
		return e
	}
	if len(key) != 32 {
		return errors.New("X 凭证密钥无效")
	}
	block, e := aes.NewCipher(key)
	if e != nil {
		return e
	}
	a.vault, e = cipher.NewGCMWithRandomNonce(block)
	if e != nil {
		return e
	}
	a.xActive = map[*xSession]bool{}
	dir := filepath.Join(a.data, "x-work")
	if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		return fileutil.ErrInvalidPath
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, f := range entries {
		if strings.HasPrefix(f.Name(), "job-") {
			if err = os.RemoveAll(filepath.Join(dir, f.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// 只导入 X 会话所需的两个值。浏览器导出的其他站点、追踪和偏好 Cookies 均不入库。
func cleanCookies(data []byte) ([]byte, error) {
	values := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimPrefix(strings.TrimSuffix(line, "\r"), "#HttpOnly_")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 7 {
			continue
		}
		domain := strings.TrimPrefix(strings.ToLower(f[0]), ".")
		if domain != "x.com" && domain != "twitter.com" {
			continue
		}
		name, value := f[5], f[6]
		if name != "auth_token" && name != "ct0" {
			continue
		}
		expiry, e := strconv.ParseInt(f[4], 10, 64)
		if f[4] != "" && (e != nil || expiry != 0 && expiry <= now()) {
			continue
		}
		if value == "" || len(value) > 4096 || strings.IndexFunc(value, func(r rune) bool { return r <= 32 || r >= 127 || strings.ContainsRune(";,\"\\", r) }) != -1 {
			return nil, errors.New("X Cookies 格式无效")
		}
		if prev := values[name]; prev != "" && prev != value {
			return nil, errors.New("存在多份不同的 X 登录信息，请只导入一个账号")
		}
		values[name] = value
	}
	if values["auth_token"] == "" || values["ct0"] == "" {
		return nil, errors.New("请导入有效的 Netscape cookies.txt，需包含未过期的 X auth_token 和 ct0")
	}
	var buf bytes.Buffer
	buf.WriteString("# Netscape HTTP Cookie File\n")
	for _, k := range []string{"auth_token", "ct0"} {
		fmt.Fprintf(&buf, ".x.com\tTRUE\t/\tTRUE\t0\t%s\t%s\n", k, values[k])
	}
	return buf.Bytes(), nil
}

func aad(user int64) []byte { return []byte("tg-x/account/" + strconv.FormatInt(user, 10)) }

func (a *App) xStatus(user int64) accountStatus {
	var s accountStatus
	err := a.db.QueryRow("SELECT status,checked FROM x_accounts WHERE user=?", user).Scan(&s.Status, &s.Checked)
	if errors.Is(err, sql.ErrNoRows) {
		s.Status = "未绑定"
	} else if err != nil {
		s.Status = "读取失败"
	} else {
		s.Bound = true
	}
	return s
}

func (a *App) revokeX(user int64) {
	for session := range a.xActive {
		if session.user == user {
			session.cancel()
		}
	}
}

func (a *App) bindX(user int64, data []byte) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.cfg.User(user); !ok {
		return revoked
	}
	var err error
	if data == nil {
		_, err = a.db.Exec("DELETE FROM x_accounts WHERE user=?", user)
	} else {
		raw, e := cleanCookies(data)
		if e != nil {
			return e
		}
		encrypted := a.vault.Seal(nil, nil, raw, aad(user))
		_, err = a.db.Exec("INSERT OR REPLACE INTO x_accounts VALUES(?,?,'待验证',0)", user, encrypted)
	}
	if err == nil {
		a.revokeX(user)
		a.log("更新用户 %d 的 X 账号绑定", user)
	}
	return err
}

func (a *App) openX(ctx context.Context, user int64) (*xSession, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.cfg.User(user); !ok {
		return nil, revoked
	}
	var data []byte
	err := a.db.QueryRow("SELECT secret FROM x_accounts WHERE user=?", user).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w，此帖需要登录，请管理员为你导入 X Cookies 后重试", transfer.ErrPermanent)
	}
	if err != nil {
		return nil, errors.New("读取 X 账号失败")
	}
	cookies, err := a.vault.Open(nil, nil, data, aad(user))
	if err != nil {
		return nil, fmt.Errorf("%w，X 凭证解密失败，请重新绑定", transfer.ErrPermanent)
	}
	dir, err := os.MkdirTemp(filepath.Join(a.data, "x-work"), "job-")
	if err != nil {
		return nil, errors.New("创建 X 临时目录失败")
	}
	child, cancel := context.WithCancel(ctx)
	s := &xSession{user: user, dir: dir, ctx: child, cancel: cancel, cookies: cookies}
	a.xActive[s] = true
	return s, nil
}

func (a *App) closeX(s *xSession) {
	s.cancel()
	a.mu.Lock()
	delete(a.xActive, s)
	a.mu.Unlock()
	clear(s.cookies)
	if err := os.RemoveAll(s.dir); err != nil {
		a.log("X 临时目录清理失败")
	}
}

func (a *App) markX(s *xSession, status string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if s.ctx.Err() != nil || !a.xActive[s] {
		return
	}
	if _, e := a.db.Exec("UPDATE x_accounts SET status=?,checked=? WHERE user=?", status, now(), s.user); e != nil {
		a.log("保存 X 验证状态失败")
	}
}

// 只查询账号自身的设置，明确返回账号信息才算通过。禁用跳转，不向其他域发送登录态。
func (s *xSession) verify(proxy string) string {
	ctx, cancel := context.WithTimeout(s.ctx, 18*time.Second)
	defer cancel()
	token, e := command(ctx, "python3", "-c", "from yt_dlp.extractor.twitter import TwitterBaseIE;print(TwitterBaseIE._AUTH)").Output()
	if e != nil {
		return "验证工具不可用"
	}
	client, e := xmedia.Client(proxy)
	if e != nil {
		return "代理不可用"
	}
	defer client.CloseIdleConnections()
	return s.verifyAccount(ctx, client, strings.TrimSpace(string(token)))
}

// 网页接口有时只返回空的 403。仅在无法确认时再查询 X 的账号接口；
// 网络故障、网关响应和通用鉴权错误不能证明个人登录态已过期。
func (s *xSession) verifyAccount(ctx context.Context, client *http.Client, token string) string {
	status := "验证接口不可用，请稍后重试"
	for _, endpoint := range []string{"https://x.com/i/api/1.1/account/settings.json", "https://api.x.com/1.1/account/settings.json"} {
		if ctx.Err() != nil {
			break
		}
		attempt, cancel := context.WithTimeout(ctx, 8*time.Second)
		req, _ := http.NewRequestWithContext(attempt, http.MethodGet, endpoint, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Twitter-Auth-Type", "OAuth2Session")
		req.Header.Set("X-Twitter-Active-User", "yes")
		for _, line := range strings.Split(string(s.cookies), "\n") {
			f := strings.Split(line, "\t")
			if len(f) != 7 {
				continue
			}
			req.AddCookie(&http.Cookie{Name: f[5], Value: f[6]})
			if f[5] == "ct0" {
				req.Header.Set("X-Csrf-Token", f[6])
			}
		}
		res, err := client.Do(req)
		if err != nil {
			cancel()
			status = "网络异常，未能验证"
			continue
		}
		var info struct {
			Screen string `json:"screen_name"`
			Errors []struct{ Code int }
		}
		err = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&info)
		res.Body.Close()
		cancel()
		if res.StatusCode == 429 {
			return "请求限流"
		}
		if err != nil {
			continue
		}
		for _, failure := range info.Errors {
			switch failure.Code {
			case 88:
				return "请求限流"
			case 89:
				return "登录已失效"
			case 32, 215:
				status = "认证未通过，请检查 X Cookies"
			case 326:
				return "账号需要在 X 完成验证"
			}
		}
		if res.StatusCode == 200 && len(info.Errors) == 0 && info.Screen != "" {
			return "已验证"
		}
	}
	return status
}

func (a *App) accountRoutes(p chi.Router) {
	p.Route("/users/{uid}/x", func(r chi.Router) {
		id := func(req *http.Request) int64 { n, _ := strconv.ParseInt(chi.URLParam(req, "uid"), 10, 64); return n }
		r.Get("/", func(w http.ResponseWriter, r *http.Request) { reply(w, a.xStatus(id(r))) })
		r.Put("/", func(w http.ResponseWriter, r *http.Request) {
			data, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
			if e != nil || len(data) == 0 {
				http.Error(w, "请上传不超过 1 MB 的 cookies.txt", 400)
				return
			}
			if err := a.bindX(id(r), data); err != nil {
				reject(w, err)
				return
			}
			reply(w, a.xStatus(id(r)))
		})
		r.Delete("/", func(w http.ResponseWriter, r *http.Request) {
			if err := a.bindX(id(r), nil); err != nil {
				reject(w, err)
				return
			}
			reply(w, a.xStatus(id(r)))
		})
		r.Post("/verify", func(w http.ResponseWriter, r *http.Request) {
			s, e := a.openX(r.Context(), id(r))
			if e != nil {
				reject(w, e)
				return
			}
			defer a.closeX(s)
			a.mu.Lock()
			proxy := a.cfg.Proxy
			a.mu.Unlock()
			a.markX(s, s.verify(proxy))
			reply(w, a.xStatus(id(r)))
		})
	})
}
