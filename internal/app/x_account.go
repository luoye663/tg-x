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
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"tg-x/internal/fileutil"
	"tg-x/internal/transfer"
	"tg-x/internal/xmedia"
)

type verification struct {
	Status   string
	Username string `json:",omitempty"`
	Detail   string `json:",omitempty"`
}

type accountStatus struct {
	verification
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
	// 旧库只保存状态和时间，新增字段留空即可保留已有绑定。
	for _, column := range []string{"username", "detail"} {
		var exists bool
		if err := a.db.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('x_accounts') WHERE name=?)", column).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			if _, err := a.db.Exec("ALTER TABLE x_accounts ADD COLUMN " + column + " TEXT NOT NULL DEFAULT ''"); err != nil {
				return err
			}
		}
	}
	keyfile := filepath.Join(a.data, "x.key")
	key, e := os.ReadFile(keyfile)
	if os.IsNotExist(e) {
		var n int
		if err := a.db.QueryRow("SELECT (SELECT count(*) FROM x_accounts)+(SELECT count(*) FROM xray_nodes)").Scan(&n); err != nil {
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
	err := a.db.QueryRow("SELECT status,checked,username,detail FROM x_accounts WHERE user=?", user).Scan(&s.Status, &s.Checked, &s.Username, &s.Detail)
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
		_, err = a.db.Exec("INSERT OR REPLACE INTO x_accounts(user,secret,status,checked) VALUES(?,?,'待验证',0)", user, encrypted)
	}
	if err == nil {
		a.revokeX(user)
		a.log("更新用户 %d 的 X 账号绑定", user)
	}
	return err
}

// 解析和本地、远程下载统一在读取凭证前检查用户选择。确认仅适用于当前任务。
func (a *App) taskX(ctx context.Context, j *Task) (*xSession, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	u, ok := a.cfg.User(j.User)
	if !ok {
		return nil, revoked
	}
	if u.XAccess == "never" {
		return nil, fmt.Errorf("%w，此帖无法公开访问。你已选择从不使用 X 账号，可在 /settings 修改", transfer.ErrPermanent)
	}
	if u.XAccess != "auto" && !j.XApproved && a.xStatus(j.User).Bound {
		return nil, askX
	}
	return a.openXLocked(ctx, j.User)
}

func (a *App) openX(ctx context.Context, user int64) (*xSession, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.openXLocked(ctx, user)
}

func (a *App) openXLocked(ctx context.Context, user int64) (*xSession, error) {
	if _, ok := a.cfg.User(user); !ok {
		return nil, revoked
	}
	var data []byte
	err := a.db.QueryRow("SELECT secret FROM x_accounts WHERE user=?", user).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w，此帖无法公开访问，请管理员为你导入 X Cookie 后重试", transfer.ErrPermanent)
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
	a.recordVerification(s, verification{Status: status})
}

func (a *App) recordVerification(s *xSession, result verification) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if s.ctx.Err() != nil || !a.xActive[s] {
		return
	}
	if _, e := a.db.Exec("UPDATE x_accounts SET status=?,checked=?,username=?,detail=? WHERE user=?", result.Status, now(), result.Username, result.Detail, s.user); e != nil {
		a.log("保存 X 验证状态失败")
	}
}

// 只查询当前账号，明确返回账号信息才算通过。禁用跳转，不向其他域发送登录态。
func (s *xSession) verify(proxy string) verification {
	ctx, cancel := context.WithTimeout(s.ctx, 18*time.Second)
	defer cancel()
	token, e := command(ctx, "python3", "-c", "from yt_dlp.extractor.twitter import TwitterBaseIE;print(TwitterBaseIE._AUTH)").Output()
	if e != nil || len(bytes.TrimSpace(token)) == 0 {
		return verification{Status: "验证工具不可用", Detail: "请检查 Python 和 yt-dlp 安装"}
	}
	client, e := xmedia.Client(proxy)
	if e != nil {
		return verification{Status: "代理不可用", Detail: "请检查系统设置中的代理地址"}
	}
	defer client.CloseIdleConnections()
	return s.verifyAccount(ctx, client, strings.TrimSpace(string(token)))
}

// Viewer 的查询 ID 和功能参数随 X 网页版本变化，接口下线时回退到账号设置接口。
const viewerFeatures = `{
"subscriptions_upsells_api_enabled":false,
"profile_label_improvements_pcf_label_in_post_enabled":true,
"responsive_web_profile_redirect_enabled":true,
"rweb_tipjar_consumption_enabled":false,
"verified_phone_label_enabled":false,
"creator_subscriptions_tweet_preview_api_enabled":true,
"responsive_web_graphql_timeline_navigation_enabled":true
}`

var viewerURL = "https://x.com/i/api/graphql/TpQxQtWMTMnIAMPlMGMqNw/Viewer?variables=" +
	url.QueryEscape(`{"withCommunitiesMemberships":false}`) + "&features=" + url.QueryEscape(viewerFeatures)

var screenName = regexp.MustCompile(`^[A-Za-z0-9_]{1,15}$`)

// 网页接口可能返回空的 403 或网关页面。只在没有明确结论时尝试备用接口，
// 并保留各次响应的诊断，避免把接口拒绝访问误判为 Cookie 已失效。
func (s *xSession) verifyAccount(ctx context.Context, client *http.Client, token string) verification {
	var diagnostics []string
	for _, endpoint := range []string{
		viewerURL,
		"https://api.x.com/1.1/account/settings.json",
		"https://x.com/i/api/1.1/account/settings.json",
	} {
		if ctx.Err() != nil {
			diagnostics = append(diagnostics, "验证超时，请检查网络或代理")
			break
		}
		attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
		result := s.checkAccount(attempt, client, token, endpoint)
		cancel()
		if result.Status != "" {
			return result
		}
		if len(diagnostics) == 0 || diagnostics[len(diagnostics)-1] != result.Detail {
			diagnostics = append(diagnostics, result.Detail)
		}
	}
	return verification{Status: "未能验证", Detail: strings.Join(diagnostics, "；")}
}

func (s *xSession) checkAccount(ctx context.Context, client *http.Client, token, endpoint string) verification {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Twitter-Auth-Type", "OAuth2Session")
	req.Header.Set("X-Twitter-Active-User", "yes")
	req.Header.Set("X-Twitter-Client-Language", "en")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", "https://x.com/")
	req.Header.Set("Origin", "https://x.com")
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
		if errors.Is(err, context.DeadlineExceeded) {
			return verification{Detail: "连接 X 超时，请检查网络或代理"}
		}
		return verification{Detail: "连接 X 失败，请检查网络或代理"}
	}
	defer res.Body.Close()
	if res.StatusCode == 429 {
		return verification{Status: "请求限流", Detail: "X 请求过于频繁（HTTP 429），请稍后重试"}
	}
	type profile struct {
		Screen string `json:"screen_name"`
	}
	var info struct {
		profile
		Data struct {
			Viewer struct {
				User struct {
					Result struct {
						ID   string `json:"rest_id"`
						Core profile
					}
				} `json:"user_results"`
			}
		}
		Errors []struct{ Code int }
	}
	err = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&info)
	if errors.Is(err, context.DeadlineExceeded) {
		return verification{Detail: "连接 X 超时，请检查网络或代理"}
	}
	if err == nil {
		for _, failure := range info.Errors {
			switch failure.Code {
			case 88:
				return verification{Status: "请求限流", Detail: "X 请求过于频繁，请稍后重试"}
			case 89:
				return verification{Status: "登录已失效", Detail: "请重新导入 Cookie"}
			case 326:
				return verification{Status: "账号需要在 X 完成验证"}
			case 32, 215, 353:
				return verification{Detail: fmt.Sprintf("X 认证未通过（HTTP %d，代码 %d），请检查 Cookie", res.StatusCode, failure.Code)}
			}
		}
		name := info.Screen
		if endpoint == viewerURL {
			user := info.Data.Viewer.User.Result
			name = user.Core.Screen
			if user.ID == "" {
				name = ""
			}
		}
		if res.StatusCode == 200 && len(info.Errors) == 0 && screenName.MatchString(name) {
			return verification{Status: "已验证", Username: name}
		}
	}
	switch res.StatusCode {
	case 403:
		return verification{Detail: "X 拒绝访问（HTTP 403），请检查网络或代理出口"}
	case 401:
		return verification{Detail: "X 认证未通过（HTTP 401），请检查 Cookie"}
	default:
		return verification{Detail: fmt.Sprintf("X 验证接口响应异常（HTTP %d），请稍后重试", res.StatusCode)}
	}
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
			proxy, release := a.acquireProxy()
			a.mu.Unlock()
			defer release()
			a.recordVerification(s, s.verify(proxy))
			reply(w, a.xStatus(id(r)))
		})
	})
}
