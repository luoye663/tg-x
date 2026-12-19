package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"tg-x/internal/transfer"
	"tg-x/internal/xmedia"
)

// 使用独立进程组，取消任务时一并终止下载器启动的 FFmpeg。
func command(ctx context.Context, bin string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 3 * time.Second
	return cmd
}

var (
	needsLogin     = errors.New("X 要求登录")
	sessionExpired = fmt.Errorf("%w，X 登录已失效，请管理员更新 Cookies 后重试", transfer.ErrPermanent)
	deniedX        = fmt.Errorf("%w，当前 X 账号没有查看该帖的权限", transfer.ErrPermanent)
	deletedX       = fmt.Errorf("%w，帖子已删除", transfer.ErrPermanent)
	rateX          = errors.New("X 请求限流，请稍后重试")
	askX           = errors.New("等待本人确认使用 X 账号")
	unavailableX   = errors.New("X 未公开此帖的媒体")
	unknownX       = errors.New("无法解析 X 媒体，请检查链接或网络")
)

// 仅匹配工具输出的明确错误，不能把网络错误、普通 403 或帖子正文当作登录要求。
func xFailure(msg string, auth bool) error {
	msg = strings.ToLower(msg)
	has := func(parts ...string) bool {
		for _, s := range parts {
			if strings.Contains(msg, s) {
				return true
			}
		}
		return false
	}
	switch {
	case has("http error 429", "status 429", "429 too many", "rate limit", "rate-limit", "too many requests"):
		return rateX
	case has("tweet has been deleted", "post has been deleted", "tweetdeleted", "tweet was deleted"):
		return deletedX
	case auth && has("could not authenticate", "token has expired", "invalid or expired token", "invalid cookies", "cookies are no longer valid", "session expired", "http error 401"):
		return sessionExpired
	case has("protected tweet", "tweets are protected", "not authorized to view", "not permitted to view", "nsfwviewerhasnostatedage"):
		if auth {
			return deniedX
		}
		return needsLogin
	case has("authrequired", "login required", "requires authentication", "requires login", "log in to view", "sign in to view", "authenticated cookies", "nsfwloggedout"):
		if auth {
			return sessionExpired
		}
		return needsLogin
	}
	return unknownX
}

// 每次命令使用独立的文件；下载工具可能在退出时回写 Cookies，不共享工作目录或缓存。
func runX(ctx context.Context, s *xSession, dir, bin string, args []string) ([]byte, string, error) {
	if s != nil {
		if err := s.ctx.Err(); err != nil {
			return nil, "", err
		}
		file, err := os.CreateTemp(s.dir, "cookies-*.txt")
		if err != nil {
			return nil, "", err
		}
		defer os.Remove(file.Name())
		_, err = file.Write(s.cookies)
		ce := file.Close()
		if err != nil || ce != nil {
			return nil, "", errors.New("写入 X 临时凭证失败")
		}
		args = append([]string{"--cookies", file.Name()}, args...)
	}
	cmd := command(ctx, bin, args...)
	cmd.Dir = dir
	if s != nil {
		cmd.Env = append(os.Environ(), "HOME="+s.dir, "XDG_CACHE_HOME="+s.dir, "XDG_CONFIG_HOME="+s.dir, "TMPDIR="+s.dir)
	}
	var diag bytes.Buffer
	cmd.Stderr = &diag
	data, err := cmd.Output()
	return data, diag.String(), err
}

func resolve(ctx context.Context, link, proxy string, s *xSession) ([]xmedia.Medium, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if s == nil {
		if items := xmedia.Embedded(ctx, path.Base(link), proxy); len(items) > 0 {
			return items, nil
		}
	}
	args := append(xmedia.ProxyArgs(proxy), "--config-ignore", "--dump-json", "-o", "extractor.twitter.videos=true", "-o", "extractor.twitter.quoted=false", link)
	data, diag, _ := runX(ctx, s, "", "gallery-dl", args)
	if items := xmedia.ParseGallery(data, link); len(items) > 0 {
		return items, nil
	}
	galleryFailure := xmedia.GalleryFailure(data)
	galleryErr := xFailure(diag+" "+galleryFailure, s != nil)
	args = append(xmedia.ProxyArgs(proxy), "--ignore-config", "--no-cache-dir", "--dump-single-json", "--skip-download", link)
	data, diag, e := runX(ctx, s, "", "yt-dlp", args)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var meta struct {
		Entries          []json.RawMessage
		URL, Description string
		Formats          []json.RawMessage
	}
	if e != nil || json.Unmarshal(data, &meta) != nil || bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		ytErr := xFailure(diag, s != nil)
		if ytErr != unknownX {
			return nil, ytErr
		}
		if galleryErr != unknownX {
			return nil, galleryErr
		}
		if errors.Is(e, exec.ErrNotFound) {
			return nil, fmt.Errorf("%w，缺少 yt-dlp", transfer.ErrPermanent)
		}
		// X 对部分未登录请求仅返回空的 TweetTombstone，两个下载器分别报
		// Unavailable 和没有视频。只有这组明确结果才能触发账号选择，网络错误继续走重试。
		if strings.Contains(galleryFailure, "'Unavailable'") && strings.Contains(diag, "No video could be found in this tweet") {
			if s == nil {
				return nil, unavailableX
			}
			return nil, fmt.Errorf("%w，当前账号无法查看此帖或帖子没有可下载的媒体", transfer.ErrPermanent)
		}
		return nil, unknownX
	}
	count := len(meta.Entries)
	if count == 0 && (meta.URL != "" || len(meta.Formats) > 0) {
		count = 1
	}
	if count == 0 {
		if galleryErr != unknownX {
			return nil, galleryErr
		}
		return nil, fmt.Errorf("%w，未找到可下载的媒体", transfer.ErrPermanent)
	}
	var out []xmedia.Medium
	for i := 1; i <= count; i++ {
		m := xmedia.Medium{Name: fmt.Sprintf("X_%s_%02d.mp4", path.Base(link), i), URL: link, Caption: meta.Description}
		if len(meta.Entries) > 0 {
			m.Index = i
			if strings.TrimSpace(m.Caption) == "" {
				var entry struct{ Description string }
				if json.Unmarshal(meta.Entries[i-1], &entry) == nil {
					m.Caption = entry.Description
				}
			}
		}
		out = append(out, m)
	}
	return out, nil
}

func (a *App) getX(ctx context.Context, m xmedia.Medium, tmp, proxy string, s *xSession) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Hour)
	defer cancel()
	if m.Photo {
		client, e := xmedia.Client(proxy)
		if e != nil {
			return e
		}
		defer client.CloseIdleConnections()
		req, e := http.NewRequestWithContext(ctx, "GET", m.URL, nil)
		if e != nil {
			return e
		}
		res, e := client.Do(req)
		if e != nil {
			return errors.New("X 图片请求失败")
		}
		defer res.Body.Close()
		if res.StatusCode == 429 {
			return rateX
		}
		if res.StatusCode == 401 {
			if s != nil {
				return deniedX
			}
			return needsLogin
		}
		if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "image/") {
			return errors.New("X 图片不可用")
		}
		f, e := a.root.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0640)
		if e != nil {
			return e
		}
		_, e = io.Copy(f, res.Body)
		ce := f.Close()
		if e != nil {
			return e
		}
		return ce
	}
	args := append(xmedia.ProxyArgs(proxy), "--ignore-config", "--no-cache-dir", "--no-progress", "--no-simulate", "--merge-output-format", "mp4", "--no-mtime", "--retries", "2", "-o", filepath.Base(tmp)+".mp4")
	if m.Index != 0 {
		args = append(args, "--playlist-items", fmt.Sprint(m.Index))
	}
	_, diag, e := runX(ctx, s, filepath.Join(a.root.Name(), path.Dir(tmp)), "yt-dlp", append(args, "--", m.URL))
	if e != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return xFailure(diag, s != nil)
	}
	return a.root.Rename(tmp+".mp4", tmp)
}
