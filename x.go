package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

var statusURL = regexp.MustCompile(`(?i)^https?://(?:(?:mobile|www)\.)?(?:x\.com|twitter\.com)/(?:[a-z0-9_]+|i/web)/status/([0-9]{1,22})(?:/(?:photo|video)/\d+)?/?(?:[?#]\S*)?$`)

func postURL(s string) (string, bool) {
	m := statusURL.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", false
	}
	return "https://x.com/i/status/" + m[1], true
}

type medium struct {
	Name, URL, Caption string
	Photo              bool
	Index              int
}

func parseGallery(data []byte, link string) []medium {
	var rows [][]json.RawMessage
	if json.Unmarshal(data, &rows) != nil {
		return nil
	}
	var out []medium
	seen := map[string]bool{}
	for _, row := range rows {
		if len(row) < 3 || string(row[0]) != "3" {
			continue
		}
		var raw string
		var meta struct {
			Content   string
			Extension string
			TweetID   json.Number `json:"tweet_id"`
		}
		json.Unmarshal(row[1], &raw)
		json.Unmarshal(row[2], &meta)
		if meta.TweetID != "" && meta.TweetID.String() != path.Base(link) {
			continue
		}
		u, e := url.Parse(raw)
		if e != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || seen[raw] {
			continue
		}
		photo := u.Hostname() == "pbs.twimg.com" && strings.HasPrefix(u.Path, "/media/")
		if !photo && u.Hostname() != "video.twimg.com" {
			continue
		}
		ext := "mp4"
		if photo {
			ext = meta.Extension
			if ext == "" {
				ext = u.Query().Get("format")
			}
			switch ext {
			case "jpg", "jpeg", "webp", "png", "gif":
			default:
				ext = "jpg"
			}
		}
		seen[raw] = true
		out = append(out, medium{Name: fmt.Sprintf("X_%s_%02d.%s", path.Base(link), len(out)+1, ext), Photo: photo, URL: raw, Caption: meta.Content})
	}
	return out
}

// 使用独立进程组，取消任务时一并终止下载器启动的 FFmpeg。
func command(ctx context.Context, bin string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 3 * time.Second
	return cmd
}

func proxyArgs(proxy string) []string {
	if proxy == "" {
		return nil
	}
	return []string{"--proxy", proxy}
}

// 混合帖可能只解析出第一项，优先取嵌入页面的完整媒体列表。转帖会返回原帖 ID。
type tweet struct {
	Text  string
	ID    string `json:"id_str"`
	Media []struct {
		Kind  string `json:"type"`
		URL   string `json:"media_url_https"`
		Video struct {
			Variants []struct {
				Content string `json:"content_type"`
				URL     string
				Bitrate int
			}
		} `json:"video_info"`
	} `json:"mediaDetails"`
}

func publicMedia(id string, t tweet) []medium {
	if t.ID == "" {
		return nil
	}
	var out []medium
	for i, m := range t.Media {
		photo := m.Kind == "photo"
		raw, ext := m.URL, "mp4"
		if !photo {
			best := -1
			for _, v := range m.Video.Variants {
				if v.Content == "video/mp4" && v.Bitrate > best {
					best = v.Bitrate
					raw = v.URL
				}
			}
			if best < 0 {
				return nil
			}
		}
		u, e := url.Parse(raw)
		if e != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
			return nil
		}
		if photo {
			if u.Host != "pbs.twimg.com" || !strings.HasPrefix(u.Path, "/media/") {
				return nil
			}
			ext = strings.TrimPrefix(path.Ext(u.Path), ".")
			switch ext {
			case "jpg", "png", "jpeg", "webp", "gif":
			default:
				return nil
			}
			u.RawQuery = "name=orig"
		} else if u.Host != "video.twimg.com" {
			return nil
		}
		out = append(out, medium{Name: fmt.Sprintf("X_%s_%02d.%s", id, i+1, ext), URL: u.String(), Caption: t.Text, Photo: photo})
	}
	return out
}

func xClient(proxy string) (*http.Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 20 * time.Second
	if proxy != "" {
		u, e := url.Parse(proxy)
		if e != nil {
			return nil, errors.New("代理设置无效")
		}
		tr.Proxy = http.ProxyURL(u)
	}
	return &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

func embedded(ctx context.Context, id, proxy string) []medium {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	client, e := xClient(proxy)
	if e != nil {
		return nil
	}
	defer client.CloseIdleConnections()
	req, e := http.NewRequestWithContext(ctx, "GET", "https://cdn.syndication.twimg.com/tweet-result?id="+id+"&token=1", nil)
	if e != nil {
		return nil
	}
	res, e := client.Do(req)
	if e != nil {
		return nil
	}
	defer res.Body.Close()
	var t tweet
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&t) != nil {
		return nil
	}
	return publicMedia(id, t)
}

var (
	needsLogin     = errors.New("X 要求登录")
	sessionExpired = fmt.Errorf("%w，X 登录已失效，请管理员更新 Cookies 后重试", permanent)
	deniedX        = fmt.Errorf("%w，当前 X 账号没有查看该帖的权限", permanent)
	deletedX       = fmt.Errorf("%w，帖子已删除", permanent)
	rateX          = errors.New("X 请求限流，请稍后重试")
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

func galleryFailure(data []byte) string {
	var rows [][]json.RawMessage
	if json.Unmarshal(data, &rows) == nil {
		for _, r := range rows {
			if len(r) > 1 && string(r[0]) == "-1" {
				return string(r[1])
			}
		}
	}
	return ""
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

func resolve(ctx context.Context, link, proxy string, s *xSession) ([]medium, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if s == nil {
		if items := embedded(ctx, path.Base(link), proxy); len(items) > 0 {
			return items, nil
		}
	}
	args := append(proxyArgs(proxy), "--config-ignore", "--dump-json", "-o", "extractor.twitter.videos=true", "-o", "extractor.twitter.quoted=false", link)
	data, diag, _ := runX(ctx, s, "", "gallery-dl", args)
	if items := parseGallery(data, link); len(items) > 0 {
		return items, nil
	}
	galleryErr := xFailure(diag+" "+galleryFailure(data), s != nil)
	args = append(proxyArgs(proxy), "--ignore-config", "--no-cache-dir", "--dump-single-json", "--skip-download", link)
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
			return nil, fmt.Errorf("%w，缺少 yt-dlp", permanent)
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
		return nil, fmt.Errorf("%w，未找到可下载的媒体", permanent)
	}
	var out []medium
	for i := 1; i <= count; i++ {
		m := medium{Name: fmt.Sprintf("X_%s_%02d.mp4", path.Base(link), i), URL: link, Caption: meta.Description}
		if len(meta.Entries) > 0 {
			m.Index = i
		}
		out = append(out, m)
	}
	return out, nil
}

func (a *App) getX(ctx context.Context, m medium, tmp, proxy string, s *xSession) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Hour)
	defer cancel()
	if m.Photo {
		client, e := xClient(proxy)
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
	args := append(proxyArgs(proxy), "--ignore-config", "--no-cache-dir", "--no-progress", "--no-simulate", "--merge-output-format", "mp4", "--no-mtime", "--retries", "2", "-o", filepath.Base(tmp)+".mp4")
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
