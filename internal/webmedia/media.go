package webmedia

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/html"
	"tg-x/internal/config"
	"tg-x/internal/fileutil"
)

type Medium struct {
	Key, Name, Kind, Format string
	Heights                 []int
	Duration, Height        int
	Size                    int64
	Selected                bool
	URL, ID, Thumb, Referer string `json:",omitempty"`
	cookies                 map[string]string
}

func (media Medium) Public() Medium {
	media.URL, media.ID, media.Thumb, media.Referer = "", "", "", ""
	media.cookies = nil
	return media
}

func (media Medium) Quality() int {
	if len(media.Heights) == 0 {
		return 0
	}
	for _, height := range media.Heights {
		if media.Height == 0 || height <= media.Height {
			return height
		}
	}
	return media.Heights[len(media.Heights)-1]
}

func (media Medium) Enabled(cfg config.WebSettings) bool {
	return cfg.Enabled && (media.Kind == "视频" && cfg.Video || media.Kind == "音频" && cfg.Audio || media.Kind == "图片" && cfg.Images)
}

func stable(link string) string {
	parsed, err := url.Parse(link)
	if err != nil {
		return ""
	}
	query := parsed.Query()
	for key := range query {
		switch strings.ToLower(key) {
		case "token", "sign", "signature", "expires", "expire", "auth_key", "policy", "key-pair-id", "x-amz-signature", "x-amz-date", "x-amz-expires":
			query.Del(key)
		}
	}
	parsed.RawQuery = query.Encode()
	parsed.Fragment = ""
	return parsed.String()
}

func kind(ext string) string {
	switch ext {
	case "mp4", "webm", "mov", "mkv", "m3u8", "mpd":
		return "视频"
	case "mp3", "m4a", "aac", "flac", "ogg", "wav":
		return "音频"
	case "jpg", "jpeg", "png", "webp", "gif", "avif":
		return "图片"
	}
	return ""
}

func extension(link string) string {
	parsed, err := url.Parse(link)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(path.Ext(parsed.Path)), ".")
}

var mimeExt = map[string]string{"video/mp4": "mp4", "video/quicktime": "mov", "video/webm": "webm", "video/x-matroska": "mkv", "audio/mpeg": "mp3", "audio/mp4": "m4a", "audio/aac": "aac", "audio/flac": "flac", "audio/ogg": "ogg", "audio/wav": "wav", "audio/x-wav": "wav", "application/vnd.apple.mpegurl": "m3u8", "application/x-mpegurl": "m3u8", "audio/mpegurl": "m3u8", "application/dash+xml": "mpd"}

type result struct {
	ID, Name, Manifest, Thumb, Ext, Codec string
	Video                                 bool
	Duration                              int
	Links                                 []string
	Heights                               []int
}

//go:embed extract.py
var extractor string

type extraction struct {
	Proxy, URL, Referer, Agent, ID string
	Height, Limit                  int
	Save, Preview                  bool
	Cookies                        map[string]string
}

func process(ctx context.Context, bin string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent", "LANG=C.UTF-8"}
	return cmd
}

func (sess *session) extract(ctx context.Context, req extraction, dir string) ([]result, error) {
	if err := sess.startGateway(); err != nil {
		return nil, err
	}
	req.Proxy, req.Agent = sess.gateway, userAgent
	if req.Referer != "" {
		parsed, _ := url.Parse(req.Referer)
		if parsed != nil {
			req.Referer = parsed.Scheme + "://" + parsed.Host + "/"
		}
	}
	data, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	cmd := process(ctx, "python3", "-I", "-c", extractor)
	cmd.Stdin = bytes.NewReader(data)
	cmd.Dir = dir
	output, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	data, err = io.ReadAll(io.LimitReader(output, 4<<20))
	output.Close()
	if wait := cmd.Wait(); wait != nil || err != nil {
		return nil, errors.New("yt-dlp 无法提取或下载媒体")
	}
	var results []result
	if !req.Save {
		err = json.Unmarshal(data, &results)
	}
	return results, err
}

type scan struct {
	*session
	cfg         config.WebSettings
	page, title string
	items       []Medium
	seen        map[string]bool
}

func (scan *scan) add(media Medium, identity string) {
	if !media.Enabled(scan.cfg) || len(scan.items) >= scan.cfg.Limit || !Valid(media.URL) {
		return
	}
	media.Key = fmt.Sprintf("web:%x", sha256.Sum256([]byte(identity)))
	if scan.seen[media.Key] {
		return
	}
	scan.seen[media.Key] = true
	media.Name = fileutil.Filename(media.Name)
	media.Height = scan.cfg.Height
	if media.Height != 0 {
		media.Height = media.Quality()
	}
	media.cookies = scan.cookies(media.URL, media.Referer, media.Thumb)
	scan.items = append(scan.items, media)
}

func (sess *session) cookies(links ...string) map[string]string {
	values := map[string]string{}
	for _, link := range links {
		if Valid(link) {
			parsed, _ := url.Parse(link)
			req := &http.Request{Header: http.Header{}}
			for _, cookie := range sess.client.Jar.Cookies(parsed) {
				req.AddCookie(cookie)
			}
			if value := req.Header.Get("Cookie"); value != "" {
				values[link] = value
			}
		}
	}
	return values
}

func (scan *scan) tool(ctx context.Context, link, referer string) error {
	results, err := scan.extract(ctx, extraction{URL: link, Referer: referer, Limit: scan.cfg.Limit, Cookies: scan.cookies(link, referer)}, "")
	if err != nil {
		return err
	}
	for _, entry := range results {
		if len(entry.Links) == 0 || len(entry.Heights) == 0 {
			continue
		}
		media := Medium{URL: link, ID: entry.ID, Referer: referer, Duration: entry.Duration, Thumb: entry.Thumb, Heights: entry.Heights, Kind: "视频", Format: "MP4"}
		if !entry.Video {
			media.Kind = "音频"
			media.Format = "M4A"
		}
		if !media.Enabled(scan.cfg) {
			continue
		}
		identity := stable(link) + "#" + entry.ID
		if Valid(entry.Manifest) {
			identity = stable(entry.Manifest)
			scan.seen[entry.Manifest] = true
		}
		if len(entry.Links) == 1 && entry.Manifest == "" && entry.Links[0] != link && extension(entry.Links[0]) != "m3u8" && extension(entry.Links[0]) != "mpd" {
			scan.probe(ctx, entry.Links[0], referer, entry.Thumb, false)
			continue
		}
		if entry.ID == "" || len(entry.Heights) > 64 {
			continue
		}
		// HTML 中同一播放器的多个 source 可能已经按直链收集，优先保留带画质的组合。
		if len(entry.Links) > 1 {
			scan.items = slices.DeleteFunc(scan.items, func(old Medium) bool { return old.ID == "" && slices.Contains(entry.Links, old.URL) })
		}
		for _, child := range entry.Links {
			scan.seen[child] = true
		}
		if entry.Video && (entry.Ext == "webm" || strings.HasPrefix(entry.Codec, "vp")) {
			media.Format = "MKV"
		}
		if !entry.Video && entry.Ext == "webm" {
			media.Format = "MKA"
		}
		media.Name = entry.Name + "." + strings.ToLower(media.Format)
		if extension(entry.Manifest) == "m3u8" || extension(link) == "m3u8" {
			media.Format = "HLS"
		} else if extension(entry.Manifest) == "mpd" || extension(link) == "mpd" {
			media.Format = "DASH"
		}
		scan.add(media, identity)
	}
	return nil
}

type candidate struct{ link, poster string }

var embedded = regexp.MustCompile(`(?i)["']((?:https?://|//|/|\.{1,2}/)?[^"'<>\s]{1,1000}\.(?:mp4|webm|mov|mkv|m3u8|mpd|mp3|m4a|aac|flac|ogg|wav|jpg|jpeg|png|webp|gif|avif)(?:\?[^"'<>\s]*)?)["']`)

func pageLinks(data []byte, base *url.URL, limit int) (string, []candidate) {
	var found []candidate
	seen := map[string]bool{}
	absolute := func(raw string) string {
		if raw != "" {
			if link, err := base.Parse(strings.TrimSpace(raw)); err == nil && Valid(link.String()) {
				return link.String()
			}
		}
		return ""
	}
	add := func(raw, poster string) {
		link := absolute(raw)
		if link != "" && !seen[link] && len(found) < limit {
			found = append(found, candidate{link, absolute(poster)})
			seen[link] = true
		}
	}
	tokenizer := html.NewTokenizer(bytes.NewReader(data))
	title, poster := "", ""
	for token := tokenizer.Next(); token != html.ErrorToken; token = tokenizer.Next() {
		if token != html.StartTagToken && token != html.SelfClosingTagToken && token != html.EndTagToken {
			continue
		}
		tag := tokenizer.Token()
		attrs := map[string]string{}
		for _, attr := range tag.Attr {
			attrs[attr.Key] = attr.Val
		}
		switch tag.Data {
		case "base":
			if href := absolute(attrs["href"]); href != "" {
				base, _ = url.Parse(href)
			}
		case "title":
			if token == html.StartTagToken && tokenizer.Next() == html.TextToken {
				title = fileutil.Shorten(strings.Join(strings.Fields(string(tokenizer.Text())), " "), 180)
			}
		case "video", "audio":
			poster = attrs["poster"]
			add(attrs["src"], poster)
		case "source":
			add(attrs["src"], poster)
		case "img":
			add(attrs["src"], "")
		case "meta":
			if strings.HasPrefix(attrs["property"], "og:video") || strings.HasPrefix(attrs["property"], "og:audio") || attrs["property"] == "og:image" {
				add(attrs["content"], "")
			}
		}
	}
	normalized := strings.NewReplacer(`\/`, `/`, `\u0026`, `&`, `\u002F`, `/`, `\u002f`, `/`, `&amp;`, `&`).Replace(string(data))
	for _, match := range embedded.FindAllStringSubmatch(normalized, limit) {
		add(match[1], "")
	}
	return title, found
}

func (scan *scan) probe(ctx context.Context, link, referer, thumb string, root bool) error {
	if scan.seen[link] || ctx.Err() != nil || len(scan.items) >= scan.cfg.Limit {
		return ctx.Err()
	}
	scan.seen[link] = true
	ext := extension(link)
	if !root && kind(ext) == "图片" && !scan.cfg.Images {
		return nil
	}
	response, err := scan.get(ctx, link, referer)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	mime, _, _ := strings.Cut(strings.ToLower(response.Header.Get("Content-Type")), ";")
	if root && (mime == "text/html" || mime == "application/xhtml+xml" || mime == "application/json") {
		body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
		if err != nil {
			return err
		}
		response.Body.Close()
		scan.page = response.Request.URL.String()
		title, links := pageLinks(body, response.Request.URL, scan.cfg.Limit*5)
		scan.title = title
		scan.probes(ctx, links)
		if ctx.Err() == nil && len(scan.items) < scan.cfg.Limit {
			return scan.tool(ctx, scan.page, scan.page)
		}
		return ctx.Err()
	}
	if mime == "text/html" || mime == "application/json" || response.ContentLength == 0 {
		return errors.New("未返回媒体内容")
	}
	if mapped := mimeExt[mime]; mapped != "" {
		ext = mapped
	} else if strings.HasPrefix(mime, "image/") {
		ext = strings.TrimPrefix(mime, "image/")
	}
	if ext == "m3u8" || ext == "mpd" {
		response.Body.Close()
		return scan.tool(ctx, link, referer)
	}
	if kind(ext) == "" || strings.HasPrefix(mime, "text/") {
		return errors.New("无法识别媒体格式")
	}
	parsed, _ := url.Parse(link)
	name := path.Base(parsed.Path)
	if kind(extension(link)) != kind(ext) {
		name += "." + ext
	}
	scan.add(Medium{URL: link, Referer: referer, Thumb: thumb, Name: name, Kind: kind(ext), Format: strings.ToUpper(ext), Size: max(0, response.ContentLength)}, stable(link))
	return nil
}

func (scan *scan) probes(ctx context.Context, links []candidate) {
	// 先解析主清单，避免把浏览器同时发出的各画质请求列为独立视频。
	slices.SortStableFunc(links, func(left, right candidate) int {
		rank := func(link string) int {
			switch extension(link) {
			case "m3u8", "mpd":
				return 0
			}
			if kind(extension(link)) == "图片" {
				return 2
			}
			return 1
		}
		return rank(left.link) - rank(right.link)
	})
	for _, item := range links {
		if ctx.Err() != nil || len(scan.items) >= scan.cfg.Limit {
			return
		}
		scan.probe(ctx, item.link, scan.page, item.poster, false)
	}
}
