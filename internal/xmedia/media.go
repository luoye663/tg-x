package xmedia

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

var statusURL = regexp.MustCompile(`(?i)^https?://(?:(?:mobile|www)\.)?(?:x\.com|twitter\.com)/(?:[a-z0-9_]+|i/web)/status/([0-9]{1,22})(?:/(?:photo|video)/\d+)?/?(?:[?#]\S*)?$`)

func PostURL(s string) (string, bool) {
	m := statusURL.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", false
	}
	return "https://x.com/i/status/" + m[1], true
}

type Medium struct {
	Name, URL, Caption string
	Photo              bool
	Index              int
}

func ParseGallery(data []byte, link string) []Medium {
	var rows [][]json.RawMessage
	if json.Unmarshal(data, &rows) != nil {
		return nil
	}
	var out []Medium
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
		out = append(out, Medium{Name: fmt.Sprintf("X_%s_%02d.%s", path.Base(link), len(out)+1, ext), Photo: photo, URL: raw, Caption: meta.Content})
	}
	return out
}

func ProxyArgs(proxy string) []string {
	if proxy == "" {
		return nil
	}
	return []string{"--proxy", strings.Replace(proxy, "socks5://", "socks5h://", 1)}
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

func publicMedia(id string, t tweet) []Medium {
	if t.ID == "" {
		return nil
	}
	var out []Medium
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
		out = append(out, Medium{Name: fmt.Sprintf("X_%s_%02d.%s", id, i+1, ext), URL: u.String(), Caption: t.Text, Photo: photo})
	}
	return out
}

func Client(proxy string) (*http.Client, error) {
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

func Embedded(ctx context.Context, id, proxy string) []Medium {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	client, e := Client(proxy)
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

func GalleryFailure(data []byte) string {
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
