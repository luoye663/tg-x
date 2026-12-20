package webmedia

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/chromedp"
	"tg-x/internal/config"
	"tg-x/internal/fileutil"
)

var browsers struct {
	sync.Mutex
	active int
}

func (scan *scan) browse(ctx context.Context) ([]candidate, error) {
	binary, err := exec.LookPath("chromium")
	if err != nil {
		return nil, errors.New("未安装 Chromium，无法深度解析")
	}
	for {
		browsers.Lock()
		if browsers.active < scan.cfg.Browsers {
			browsers.active++
			browsers.Unlock()
			break
		}
		browsers.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	defer func() { browsers.Lock(); browsers.active--; browsers.Unlock() }()
	if err := scan.startGateway(); err != nil {
		return nil, errors.New("无法启动网页访问代理")
	}
	// 移除浏览器内置的本机直连例外，并禁止 QUIC、WebRTC 绕开任务代理。
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(binary), chromedp.ProxyServer(scan.gateway), chromedp.UserAgent(userAgent),
		chromedp.Flag("proxy-bypass-list", "<-loopback>"), chromedp.Flag("disable-quic", true),
		chromedp.Flag("host-resolver-rules", "MAP * ~NOTFOUND, EXCLUDE 127.0.0.1"),
		chromedp.Flag("force-webrtc-ip-handling-policy", "disable_non_proxied_udp"),
		chromedp.Flag("disable-popup-blocking", false), chromedp.Flag("autoplay-policy", "no-user-gesture-required"),
		chromedp.Env("TGX_SETUP_KEY=", "TGX_DATA=", "TGX_ROOT=", "HTTP_PROXY=", "HTTPS_PROXY=", "ALL_PROXY="),
	)
	allocator, release := chromedp.NewExecAllocator(ctx, opts...)
	defer release()
	tab, closeTab := chromedp.NewContext(allocator, chromedp.WithErrorf(func(string, ...any) {}))
	defer closeTab()
	var lock sync.Mutex
	var links []candidate
	seen := map[string]bool{}
	chromedp.ListenTarget(tab, func(event any) {
		response, ok := event.(*network.EventResponseReceived)
		if !ok || response.Response == nil {
			return
		}
		link, mime := response.Response.URL, response.Response.MimeType
		if !Valid(link) || response.Response.Status >= 400 || extension(link) == "ts" || extension(link) == "m4s" {
			return
		}
		if kind(extension(link)) == "" && mimeExt[mime] == "" && !(scan.cfg.Images && strings.HasPrefix(mime, "image/")) {
			return
		}
		lock.Lock()
		defer lock.Unlock()
		if !seen[link] && len(links) < 5*scan.cfg.Limit {
			links = append(links, candidate{link, ""})
			seen[link] = true
		}
	})
	var title string
	var cookies []*network.Cookie
	var sources []string
	err = chromedp.Run(tab, network.Enable(), browser.SetDownloadBehavior(browser.SetDownloadBehaviorBehaviorDeny),
		chromedp.Navigate(scan.page), chromedp.Sleep(time.Second),
		chromedp.Evaluate(`document.querySelectorAll('video,audio').forEach(el=>{el.muted=true; el.play().catch(()=>{})})`, nil),
		chromedp.Sleep(3*time.Second), chromedp.Title(&title),
		chromedp.Evaluate(`Array.from(document.querySelectorAll('video,audio,source')).slice(0,500).map(el=>el.currentSrc||el.src)`, &sources),
		chromedp.ActionFunc(func(ctx context.Context) error {
			var err error
			cookies, err = storage.GetCookies().Do(ctx)
			return err
		}))
	lock.Lock()
	defer lock.Unlock()
	if err != nil && len(links) == 0 {
		return nil, errors.New("Chromium 启动或页面加载失败")
	}
	for _, cookie := range cookies {
		origin := &url.URL{Scheme: "https", Host: strings.TrimPrefix(cookie.Domain, ".")}
		value := &http.Cookie{Name: cookie.Name, Value: cookie.Value, Path: cookie.Path, Secure: cookie.Secure}
		if strings.HasPrefix(cookie.Domain, ".") {
			value.Domain = cookie.Domain
		}
		scan.client.Jar.SetCookies(origin, []*http.Cookie{value})
	}
	if title != "" {
		scan.title = fileutil.Shorten(strings.Join(strings.Fields(title), " "), 180)
	}
	for _, link := range sources {
		if Valid(link) && !seen[link] {
			links = append(links, candidate{link, ""})
		}
	}
	return append([]candidate(nil), links...), nil
}

type Result struct {
	Title string
	Deep  bool
	Items []Medium
}

func Resolve(ctx context.Context, link, proxy string, cfg config.WebSettings, manual bool, onDeep func()) (Result, error) {
	if !Valid(link) {
		return Result{}, ErrAddress
	}
	sess, err := open(ctx, proxy)
	if err != nil {
		return Result{}, err
	}
	defer sess.close()
	sess.limit = 96 << 20
	return resolve(ctx, sess, link, cfg, manual, onDeep, (*scan).browse)
}

func resolve(ctx context.Context, sess *session, link string, cfg config.WebSettings, manual bool, onDeep func(), browse func(*scan, context.Context) ([]candidate, error)) (Result, error) {
	if !cfg.Enabled {
		return Result{}, errors.New("网页解析已关闭")
	}
	current := &scan{session: sess, page: link, cfg: cfg, seen: map[string]bool{}}
	light, cancel := context.WithTimeout(ctx, time.Duration(cfg.LightSeconds)*time.Second)
	err := current.probe(light, link, "", "", true)
	cancel()
	if errors.Is(err, ErrAddress) {
		return Result{}, ErrAddress
	}
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		err = errors.New("轻量解析未获取有效媒体，请检查链接、网络和媒体类型")
	}
	deep := cfg.Dynamic && (manual || len(current.items) == 0)
	if deep && ctx.Err() == nil {
		if onDeep != nil {
			onDeep()
		}
		dynamic, stop := context.WithTimeout(ctx, time.Duration(cfg.BrowserSeconds)*time.Second)
		defer stop()
		links, failure := browse(current, dynamic)
		// 动态会话可能新设置了 Cookie，允许重新验证轻量阶段失败的候选项。
		current.seen = map[string]bool{}
		for _, item := range current.items {
			current.seen[item.Key] = true
			current.seen[item.URL] = true
		}
		current.probes(dynamic, links)
		err = failure
		if dynamic.Err() != nil {
			err = errors.New("深度解析超时")
		}
	}
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	result := Result{current.title, deep, current.items}
	if len(current.items) == 0 && err == nil {
		err = errors.New("没有找到符合设置的公开点播媒体")
	}
	if len(current.items) > 0 && !manual {
		err = nil
	}
	return result, err
}
