package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"golang.org/x/mod/semver"
)

var (
	version  = "dev"
	revision = "unknown"
)

const repository = "luoye663/tg-x"

type releaseCache struct {
	mu     sync.Mutex
	latest string
	next   time.Time
}

func latestStable(ctx context.Context, endpoint string) (string, error) {
	var latest string
	for page := 1; ; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s?per_page=100&page=%d", endpoint, page), nil)
		if err != nil {
			return "", err
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return "", err
		}
		var releases []struct {
			Tag               string `json:"tag_name"`
			Draft, Prerelease bool
		}
		if res.StatusCode != http.StatusOK {
			res.Body.Close()
			return "", fmt.Errorf("GitHub Releases: %s", res.Status)
		}
		err = json.NewDecoder(res.Body).Decode(&releases)
		res.Body.Close()
		if err != nil {
			return "", err
		}
		for _, r := range releases {
			// 即使发布者漏选 Pre-release，也只接受完整的 vX.Y.Z 标签。
			if !r.Draft && !r.Prerelease && semver.Canonical(r.Tag) == r.Tag && semver.Prerelease(r.Tag) == "" && semver.Compare(r.Tag, latest) > 0 {
				latest = r.Tag
			}
		}
		if len(releases) < 100 {
			return latest, nil
		}
	}
}

func (c *releaseCache) get(endpoint string) string {
	// 使用独立锁合并并发刷新，单个浏览器断开不会中断其他用户的查询。
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().After(c.next) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		latest, err := latestStable(ctx, endpoint)
		if err != nil {
			c.next = time.Now().Add(15 * time.Minute)
		} else {
			c.latest = latest
			c.next = time.Now().Add(6 * time.Hour)
		}
	}
	return c.latest
}

func versionInfo(current, latest string) M {
	url := ""
	if latest != "" {
		url = "https://github.com/" + repository + "/releases/tag/" + latest
	}
	return M{"current": current, "latest": latest, "releaseUrl": url,
		"updateAvailable": semver.IsValid(current) && semver.Compare(latest, current) > 0}
}
