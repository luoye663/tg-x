package app

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	_ "github.com/mattn/go-sqlite3"
	"golang.org/x/crypto/argon2"

	"tg-x/internal/config"
	"tg-x/internal/fileutil"
	"tg-x/internal/xray"
)

// 同时使用两个锁时必须先取得 mu，再取得 files。网络传输期间不持有这两个锁。
type App struct {
	networkState
	ctx         context.Context
	storeVault  cipher.AEAD
	remotes     map[string]*remoteDisk
	remoteSlots chan struct{}
	empty       emptyStatus
	vault       cipher.AEAD
	xActive     map[*xSession]bool
	localStorage
	mu                sync.Mutex
	files             sync.Mutex
	db                *sql.DB
	root              *os.Root
	data              string
	cfg               config.Config
	exitMu            sync.Mutex
	core              *xray.Process
	coreError         string
	probeMu           sync.Mutex
	setup, salt, pass string
	sessions          map[string]time.Time
	loginLock         chan struct{}
	attempts          []time.Time
	jobs              map[int64]*Task
	running           map[int64]context.CancelFunc
	last              int64
	bridge            *Bot
	status            string
	wg                sync.WaitGroup
}

func env(key, def string) string {
	if s := os.Getenv(key); s != "" {
		return s
	}
	return def
}

func nonce() string { var b [24]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }

func encode(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func now() int64 { return time.Now().Unix() }

func openApp(data, root string) (*App, error) {
	for _, dir := range []string{data, root} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	data, err := filepath.EvalSymlinks(data)
	if err != nil {
		return nil, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	data, _ = filepath.Abs(data)
	root, _ = filepath.Abs(root)
	if strings.HasPrefix(data+"/", root+"/") || strings.HasPrefix(root+"/", data+"/") {
		return nil, errors.New("数据目录和存储根目录必须分开")
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	for _, p := range []string{".tgx", ".tgx/tmp", ".tgx/trash"} {
		if err = r.Mkdir(p, 0700); err != nil && !os.IsExist(err) {
			return nil, err
		}
		st, e := r.Lstat(p)
		if e != nil || !st.IsDir() {
			return nil, errors.New("存储工作目录无效")
		}
	}
	db, err := sql.Open("sqlite3", filepath.Join(data, "tgx.db")+"?_journal_mode=WAL&_busy_timeout=5000")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS settings(id INTEGER PRIMARY KEY,body TEXT);
 CREATE TABLE IF NOT EXISTS admin(id INTEGER PRIMARY KEY,salt TEXT,pass TEXT);
 CREATE TABLE IF NOT EXISTS xray_nodes(id TEXT PRIMARY KEY,name TEXT NOT NULL UNIQUE,secret BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS network_rules(id INTEGER PRIMARY KEY,body BLOB,updated INTEGER,failed INTEGER,failure TEXT);
 CREATE TABLE IF NOT EXISTS tasks(id INTEGER PRIMARY KEY AUTOINCREMENT,body TEXT);
 CREATE TABLE IF NOT EXISTS x_accounts(user INTEGER PRIMARY KEY, secret BLOB NOT NULL, status TEXT NOT NULL, checked INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS bot_sessions(bot TEXT PRIMARY KEY,body BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS peers(user INTEGER PRIMARY KEY,hash INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS trash(id TEXT PRIMARY KEY,path TEXT,removed INTEGER);
 CREATE TABLE IF NOT EXISTS logs(id INTEGER PRIMARY KEY,at INTEGER,msg TEXT);`)
	if err != nil {
		return nil, err
	}
	a := &App{localStorage: localStorage{r}, data: data, root: r, db: db, cfg: config.Config{Defaults: config.DefaultPreferences(), Parallel: 3, PerUser: 1, Interval: 5, XTitleMaxLength: 40, RetryCount: 3, RetryInterval: 6, ReserveMB: 1024, Users: []config.User{}, Stores: []config.Storage{}}, sessions: map[string]time.Time{}, loginLock: make(chan struct{}, 1), jobs: map[int64]*Task{}, running: map[int64]context.CancelFunc{}, status: "未配置"}
	a.cfg.Web = config.DefaultWeb()
	a.ctx = context.Background()
	a.cfg.ProxyDNS = config.ProxyDNS{Enabled: true, URL: "https://cloudflare-dns.com/dns-query"}
	a.cfg.ChinaBypass = config.ChinaBypass{DownloadExit: "xray", AutoUpdate: true, IntervalHours: 24}
	if err = a.initVault(); err != nil {
		a.close()
		return nil, err
	}
	var body string
	if e := db.QueryRow("SELECT body FROM settings WHERE id=1").Scan(&body); e == nil {
		if err = json.Unmarshal([]byte(body), &a.cfg); err != nil {
			return nil, err
		}
	} else if e != sql.ErrNoRows {
		return nil, e
	}
	if e := db.QueryRow("SELECT salt,pass FROM admin WHERE id=1").Scan(&a.salt, &a.pass); e == sql.ErrNoRows {
		a.setup = env("TGX_SETUP_KEY", nonce())
		if os.Getenv("TGX_SETUP_KEY") == "" {
			log.Print("首次初始化密钥 ", a.setup)
		}
	} else if e != nil {
		return nil, e
	}
	if err = a.initStorage(); err != nil {
		a.close()
		return nil, err
	}
	if err = a.loadTasks(); err != nil {
		return nil, err
	}
	if err = a.loadNetwork(); err != nil {
		a.close()
		return nil, err
	}
	return a, nil
}

func (a *App) close() {
	a.gate.Release()
	a.core.Release()
	a.db.Close()
	a.root.Close()
}

func (a *App) log(format string, v ...any) {
	msg := fmt.Sprintf(format, v...)
	log.Print(msg)
	if _, e := a.db.Exec("INSERT INTO logs(at,msg) VALUES(?,?)", now(), msg); e != nil {
		log.Print(e)
	}
}

func (a *App) save(c config.Config) error {
	return a.saveWithRules(c, nil)
}

func (a *App) saveWithRules(c config.Config, update *ruleUpdate) error {
	c.Version++
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = update.save(tx); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT OR REPLACE INTO settings VALUES(1,?)", encode(c)); err != nil {
		return err
	}
	// 删除白名单用户时同时清除绑定，重新加入相同 ID 也不会自动取回旧会话。
	var removed []int64
	for _, u := range a.cfg.Users {
		if _, ok := c.User(u.ID); !ok {
			if _, err = tx.Exec("DELETE FROM x_accounts WHERE user=?", u.ID); err != nil {
				return err
			}
			removed = append(removed, u.ID)
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	for _, id := range removed {
		a.revokeX(id)
	}
	a.cfg = c
	if update != nil {
		a.installRules(update)
	}
	return nil
}

var tokenRE = regexp.MustCompile(`^[0-9]+:[a-zA-Z0-9_-]+$`)

func (a *App) configure(c config.Config) error {
	a.exitMu.Lock()
	defer a.exitMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if c.Users == nil {
		c.Users = []config.User{}
	}
	if c.Stores == nil {
		c.Stores = []config.Storage{}
	}
	if !c.Web.Valid() {
		return errors.New("请检查网页解析类型、超时、并发和数量限制")
	}
	if !c.Defaults.Valid() {
		return errors.New("默认归档规则无效")
	}
	c.Defaults = c.Defaults.Inherit(config.DefaultPreferences())
	if c.Version != a.cfg.Version {
		return errors.New("配置已更新，请刷新后重试")
	}
	if c.Parallel < 1 || c.Parallel > 16 || c.PerUser < 1 || c.PerUser > c.Parallel || c.Interval < 3 || c.Interval > 8 || c.ReserveMB < 0 || c.ReserveMB > 1<<30 {
		return errors.New("请检查并发数、预留空间和更新间隔")
	}
	if c.XTitleMaxLength < 5 || c.XTitleMaxLength > 100 {
		return errors.New("X 标题最大长度应为 5–100 个字符")
	}
	if c.RetryCount < 0 || c.RetryCount > 20 || c.RetryInterval < 1 || c.RetryInterval > 86400 {
		return errors.New("自动重试次数应为 0–20 次，重试间隔应为 1–86400 秒")
	}
	if c.Token == "" {
		c.Token = a.cfg.Token
	}
	if c.Hash == "" {
		c.Hash = a.cfg.Hash
	}
	if a.cfg.Token != "" && strings.Split(a.cfg.Token, ":")[0] != strings.Split(c.Token, ":")[0] {
		return errors.New("更换机器人请使用独立的数据目录，避免复用旧账号的任务和会话")
	}
	if c.APIID != 0 || c.Token != "" || c.Hash != "" {
		if c.APIID < 1 || !tokenRE.MatchString(c.Token) || len(c.Hash) != 32 {
			return errors.New("请填写有效的 API ID、API Hash 和 Bot Token")
		}
		if _, e := hex.DecodeString(c.Hash); e != nil {
			return errors.New("API Hash 格式错误")
		}
	}
	if c.Proxy == "***" {
		c.Proxy = a.cfg.Proxy
	}
	if err := normalizeExit(&c); err != nil {
		return err
	}
	if err := validateNetwork(&c, a.cfg); err != nil {
		return err
	}
	if u, e := url.Parse(c.Proxy); c.Proxy != "" && (e != nil || u.Scheme != "socks5" || u.Hostname() == "" || u.Port() == "") {
		return errors.New("请使用 socks5:// 代理地址")
	}
	// 兼容只在首轮初始化时通过旧接口添加本地目录。远程连接只能由存储接口修改。
	if len(a.cfg.Stores) > 0 && !slices.Equal(c.Stores, a.cfg.Stores) {
		return errors.New("请在存储管理中修改存储")
	}
	if len(a.cfg.Stores) == 0 {
		for i := range c.Stores {
			if c.Stores[i].Remote() {
				return errors.New("请使用存储管理创建远程存储")
			}
			c.Stores[i].ID = nonce()
			c.Stores[i].Type = "local"
		}
	}
	seen := map[string]bool{}
	for _, s := range c.Stores {
		if strings.TrimSpace(s.Name) == "" || len(s.Name) > 100 || seen[s.Name] || !fileutil.ValidPath(s.Path) {
			return errors.New("存储名称重复或相对目录无效")
		}
		seen[s.Name] = true
	}
	ids := map[int64]bool{}
	// 使用登录态的授权只能由 Telegram 用户本人更改，管理员编辑白名单时保留其选择。
	c.Users = slices.Clone(c.Users)
	for i, u := range c.Users {
		prev, _ := a.cfg.User(u.ID)
		c.Users[i].XAccess = prev.XAccess
		if !u.Prefs.Valid() {
			return errors.New("用户归档规则无效")
		}
		if u.ID < 1 || u.ID > 9007199254740991 || ids[u.ID] || !slices.Contains(u.Allowed, u.Default) {
			return errors.New("用户 ID 必须唯一，默认目录必须已授权")
		}
		ids[u.ID] = true
		for _, s := range u.Allowed {
			if !seen[s] {
				return errors.New("请先修改用户关联的存储目录")
			}
		}
	}
	// 探测期间允许调度器和状态查询继续使用旧出口，提交前重新检查配置版本。
	change := c.NodeID != a.cfg.NodeID || c.Exit == "xray" && !a.core.Alive()
	var candidate *xray.Process
	if change && c.Exit == "xray" {
		a.mu.Unlock()
		proc, _, err := a.startNode(c.NodeID, true, c)
		a.mu.Lock()
		if err != nil {
			return err
		}
		candidate = proc
		defer func() { candidate.Release() }()
		if c.Version != a.cfg.Version || !candidate.Alive() {
			return errors.New("配置或节点状态已变化，请刷新后重试")
		}
	}
	proc := a.core
	if change {
		proc = candidate
	}
	update, err := a.prepareRules(c, proc)
	if err != nil {
		return err
	}
	if c.Version != a.cfg.Version || c.Exit == "xray" && !proc.Alive() {
		return errors.New("配置或节点状态已变化，请刷新后重试")
	}
	replaceGateway := change || c.Exit != a.cfg.Exit || c.Proxy != a.cfg.Proxy || c.ProxyDNS != a.cfg.ProxyDNS || c.ChinaBypass.Enabled != a.cfg.ChinaBypass.Enabled
	gate := a.gate
	if replaceGateway {
		gate, err = a.newGateway(c, proc)
		if err != nil {
			return err
		}
		defer func() { gate.Release() }()
	}
	a.files.Lock()
	defer a.files.Unlock()
	for _, s := range c.Stores {
		if s.Remote() {
			continue
		}
		if e := a.probe(s.Path); e != nil {
			return e
		}
	}
	if e := a.saveWithRules(c, update); e != nil {
		return e
	}
	if replaceGateway {
		a.gate.Release()
		a.gate, gate = gate, nil
	}
	if change {
		a.core.Release()
		a.core, candidate, a.coreError = candidate, nil, ""
	}
	a.log("管理员更新设置 · %d 个目录 · %d 位用户", len(c.Stores), len(c.Users))
	return nil
}

type M = map[string]any

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func reject(w http.ResponseWriter, e error) { http.Error(w, e.Error(), 400) }

func read(w http.ResponseWriter, r *http.Request, v any) bool {
	if e := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v); e != nil {
		http.Error(w, "请求数据无效", 400)
		return false
	}
	return true
}

func (a *App) authorized(r *http.Request) bool {
	c, e := r.Cookie("tgx")
	if e != nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return time.Now().Before(a.sessions[c.Value])
}

func digest(p, s string) string {
	return hex.EncodeToString(argon2.IDKey([]byte(p), []byte(s), 2, 64*1024, 2, 32))
}

func (a *App) login(w http.ResponseWriter, r *http.Request) {
	var in struct{ Key, Password string }
	if !read(w, r, &in) {
		return
	}
	select {
	case a.loginLock <- struct{}{}:
		defer func() { <-a.loginLock }()
	default:
		http.Error(w, "请稍后重试", 429)
		return
	}
	t := time.Now()
	a.attempts = slices.DeleteFunc(a.attempts, func(at time.Time) bool { return t.Sub(at) > time.Minute })
	if len(a.attempts) >= 8 {
		http.Error(w, "登录失败次数过多，请稍后重试", 429)
		return
	}
	a.attempts = append(a.attempts, t)
	if a.pass == "" {
		if subtle.ConstantTimeCompare([]byte(in.Key), []byte(a.setup)) != 1 || len(in.Password) < 10 {
			http.Error(w, "初始化密钥无效或密码不足 10 位", 403)
			return
		}
		salt := nonce()
		pass := digest(in.Password, salt)
		if _, e := a.db.Exec("INSERT INTO admin VALUES(1,?,?)", salt, pass); e != nil {
			reject(w, e)
			return
		}
		a.mu.Lock()
		a.salt = salt
		a.pass = pass
		a.setup = ""
		a.mu.Unlock()
	} else if subtle.ConstantTimeCompare([]byte(digest(in.Password, a.salt)), []byte(a.pass)) != 1 {
		http.Error(w, "管理员密码错误", 403)
		return
	}
	a.attempts = nil
	id := nonce()
	exp := t.Add(24 * time.Hour)
	a.mu.Lock()
	for k, v := range a.sessions {
		if t.After(v) {
			delete(a.sessions, k)
		}
	}
	a.sessions[id] = exp
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "tgx", Value: id, Path: "/", HttpOnly: true, Expires: exp, Secure: r.TLS != nil || os.Getenv("TGX_SECURE") == "1", SameSite: http.SameSiteStrictMode})
	a.log("管理员登录")
	reply(w, true)
}

func (a *App) handler(assets fs.FS) http.Handler {
	mux := chi.NewRouter()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("X-Frame-Options", "DENY")
			if strings.HasPrefix(r.URL.Path, "/api/") {
				w.Header().Set("Cache-Control", "no-store")
				if r.Method != "GET" && r.Method != "HEAD" && r.Header.Get("X-TGX") != "1" {
					http.Error(w, "请求来源无效", 403)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	mux.Route("/api/v1", func(m chi.Router) {
		m.Get("/auth", func(w http.ResponseWriter, r *http.Request) {
			a.mu.Lock()
			first := a.pass == ""
			a.mu.Unlock()
			reply(w, M{"setup": first, "ok": a.authorized(r)})
		})
		m.Post("/auth/login", a.login)
		m.Group(func(p chi.Router) {
			p.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if !a.authorized(r) {
						http.Error(w, "需要登录", 401)
						return
					}
					next.ServeHTTP(w, r)
				})
			})
			p.Post("/auth/logout", func(w http.ResponseWriter, r *http.Request) {
				c, _ := r.Cookie("tgx")
				a.mu.Lock()
				delete(a.sessions, c.Value)
				a.mu.Unlock()
				reply(w, true)
			})
			var releases releaseCache
			p.Get("/version", func(w http.ResponseWriter, r *http.Request) {
				latest := releases.get("https://api.github.com/repos/"+repository+"/releases")
				reply(w, versionInfo(version, latest))
			})
			p.Get("/state", func(w http.ResponseWriter, r *http.Request) { reply(w, a.snapshot()) })
			p.Get("/events", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("X-Accel-Buffering", "no")
				tick := time.NewTicker(time.Second)
				defer tick.Stop()
				for {
					select {
					case <-r.Context().Done():
						return
					case <-tick.C:
						if !a.authorized(r) {
							return
						}
						if _, err := fmt.Fprintf(w, "data: %s\n\n", encode(a.snapshot())); err != nil {
							return
						}
						w.(http.Flusher).Flush()
					}
				}
			})
			p.Put("/users/{uid}/preferences", func(w http.ResponseWriter, r *http.Request) {
				var pref config.Preferences
				if !read(w, r, &pref) {
					return
				}
				id, _ := strconv.ParseInt(chi.URLParam(r, "uid"), 10, 64)
				a.mu.Lock()
				e := a.setPreferences(id, pref)
				effective := a.cfg.Preferences(id)
				a.mu.Unlock()
				if e != nil {
					reject(w, e)
					return
				}
				reply(w, effective)
			})
			// 只有进入系统设置时才读取完整配置，实时状态继续使用脱敏快照。
			p.Get("/settings", func(w http.ResponseWriter, r *http.Request) {
				a.mu.Lock()
				cfg := a.cfg
				a.mu.Unlock()
				reply(w, cfg)
			})
			p.Put("/settings", func(w http.ResponseWriter, r *http.Request) {
				var c config.Config
				if !read(w, r, &c) {
					return
				}
				if e := a.configure(c); e != nil {
					reject(w, e)
					return
				}
				reply(w, true)
			})
			a.nodeRoutes(p)
			a.networkRoutes(p)
			p.Get("/logs", func(w http.ResponseWriter, r *http.Request) {
				rows, e := a.db.Query("SELECT at,msg FROM logs ORDER BY id DESC LIMIT 300")
				if e != nil {
					reject(w, e)
					return
				}
				defer rows.Close()
				out := []M{}
				for rows.Next() {
					var at int64
					var msg string
					rows.Scan(&at, &msg)
					out = append(out, M{"at": at, "msg": msg})
				}
				reply(w, out)
			})
			p.Get("/tools", func(w http.ResponseWriter, r *http.Request) {
				out := map[string]bool{}
				for _, s := range []string{"yt-dlp", "gallery-dl", "ffmpeg", "rclone", "chromium"} {
					_, e := exec.LookPath(s)
					out[s] = e == nil
				}
				reply(w, out)
			})
			a.accountRoutes(p)
			a.taskRoutes(p)
			a.storageRoutes(p)
			a.fileRoutes(p)
		})
	})
	if assets != nil {
		mux.Handle("/*", http.FileServer(http.FS(assets)))
	}
	return http.NewCrossOriginProtection().Handler(mux)
}

func Run(assets fs.FS) {
	syscall.Umask(0077)
	a, e := openApp(env("TGX_DATA", "data"), env("TGX_ROOT", "downloads"))
	if e != nil {
		log.Fatal(e)
	}
	defer a.close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a.ctx = ctx
	a.restoreNode()
	a.wg.Go(func() { a.watchNode(ctx) })
	a.wg.Go(func() { a.watchRules(ctx) })
	a.wg.Go(func() { a.scheduler(ctx) })
	a.wg.Go(func() { a.telegram(ctx) })
	a.wg.Go(func() { a.cleanup(ctx) })
	srv := &http.Server{Addr: env("TGX_ADDR", "127.0.0.1:8080"), Handler: a.handler(assets), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	log.Printf("TG-X %s (%s) %s", version, revision, srv.Addr)
	go func() { <-ctx.Done(); srv.Close() }()
	if e = srv.ListenAndServe(); e != nil && e != http.ErrServerClosed {
		log.Fatal(e)
	}
	stop()
	a.wg.Wait()
}
