package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"tg-x/internal/config"
	"tg-x/internal/fileutil"
	"tg-x/internal/transfer"
	"tg-x/internal/webmedia"
)

var errMedia = errors.New("等待媒体选择")

type WebTask struct {
	Title, Warning                 string
	Page, Version                  int
	Deep, Manual, CanDeep, Preview bool
	Browsing                       bool `json:"-"`
	Candidates                     []webmedia.Medium
	previews                       map[int][]byte
	previewCancel                  context.CancelFunc
	previewContext                 context.Context
}

func webOrigin(link string) string {
	parsed, err := url.Parse(link)
	if err != nil {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}

func (web WebTask) public() *WebTask {
	web.Candidates = slices.Clone(web.Candidates)
	for index, item := range web.Candidates {
		web.Candidates[index] = item.Public()
	}
	web.previews = nil
	web.previewCancel = nil
	web.previewContext = nil
	return &web
}

func (j *Task) clearWebCache() {
	if j.Web == nil {
		return
	}
	if j.Web.previewCancel != nil {
		j.Web.previewCancel()
		j.Web.previewCancel = nil
		j.Web.previewContext = nil
	}
	j.Web.previews = nil
	if j.done() {
		for index, item := range j.Web.Candidates {
			j.Web.Candidates[index] = item.Public()
		}
	}
}

func (j *Task) commitMedia() error {
	var selected []webmedia.Medium
	for _, item := range j.Web.Candidates {
		if !item.Selected {
			continue
		}
		selected = append(selected, item)
		key := fmt.Sprintf("%s:%d", item.Key, item.Quality())
		j.Items = append(j.Items, transfer.Item{Name: item.Name, Original: item.Name, Key: key, Size: item.Size, Caption: j.Web.Title})
	}
	if len(selected) == 0 {
		return errors.New("请至少选择一项媒体")
	}
	j.Web.Candidates = selected
	j.Web.Page = 0
	j.readTitle()
	return nil
}

func (a *App) resolveWeb(ctx context.Context, j *Task, cfg config.Config) error {
	manual := j.Web.Manual && cfg.Web.Manual
	result, err := webmedia.Resolve(ctx, j.Link, cfg.Proxy, cfg.Web, manual, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		j.Web.Browsing = true
		a.notify(j, true)
	})
	a.mu.Lock()
	defer a.mu.Unlock()
	web := j.Web
	web.Browsing = false
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !a.allowed(j) {
		return revoked
	}
	previous := len(web.Candidates) > 0
	if err != nil && !previous && len(result.Items) == 0 {
		return fmt.Errorf("%w，%s", transfer.ErrPermanent, err)
	}
	web.Warning = ""
	if err != nil {
		web.Warning = err.Error()
	}
	if result.Title != "" {
		web.Title = result.Title
	}
	web.Deep = web.Deep || result.Deep
	web.Manual = false
	web.CanDeep = cfg.Web.Dynamic && cfg.Web.Manual
	web.Preview = cfg.Web.Preview
	web.Version++
	// 深度解析只追加新资源，刷新同一媒体的临时地址时保留用户的勾选和画质。
	for _, item := range result.Items {
		index := slices.IndexFunc(web.Candidates, func(old webmedia.Medium) bool { return old.Key == item.Key })
		if index >= 0 {
			old := web.Candidates[index]
			item.Selected = old.Selected
			if old.Height == 0 || slices.Contains(item.Heights, old.Height) {
				item.Height = old.Height
			} else {
				item.Selected = false
				web.Warning = "部分画质已变化，请重新选择"
			}
			web.Candidates[index] = item
		} else if len(web.Candidates) < cfg.Web.Limit {
			web.Candidates = append(web.Candidates, item)
		}
	}
	if previous || len(web.Candidates) != 1 || !cfg.Web.Auto {
		return errMedia
	}
	web.Candidates[0].Selected = true
	if err := j.commitMedia(); err != nil {
		return err
	}
	return a.persist(j)
}

func (a *App) getWeb(ctx context.Context, j *Task, index int, tmp string, cfg config.Config) error {
	item := j.Web.Candidates[index]
	if !item.Enabled(cfg.Web) {
		return fmt.Errorf("%w，媒体类型已关闭", transfer.ErrPermanent)
	}
	dest, err := filepath.Abs(filepath.Join(a.root.Name(), tmp))
	if err != nil {
		return err
	}
	download := func(media webmedia.Medium) error {
		a.root.Remove(tmp)
		return media.Download(ctx, cfg.Proxy, dest)
	}
	if item.URL != "" {
		if err = download(item); err == nil || ctx.Err() != nil {
			return err
		}
	}
	// 签名过期时按稳定标识匹配，网页重排后不能按原列表下标下载。
	result, err := webmedia.Resolve(ctx, j.Link, cfg.Proxy, cfg.Web, j.Web.Deep, nil)
	if err != nil {
		return err
	}
	for _, fresh := range result.Items {
		if fresh.Key != item.Key || fresh.Kind != item.Kind || fresh.Format != item.Format || item.Quality() != 0 && !slices.Contains(fresh.Heights, item.Quality()) {
			continue
		}
		fresh.Height = item.Quality()
		return download(fresh)
	}
	return fmt.Errorf("%w，网页媒体或画质已变化，请重新提交并选择", transfer.ErrPermanent)
}

type mediaChoice struct {
	Action                 string
	Version, Index, Height int
}

func (a *App) mediaTask(id, owner int64, version int) (*Task, error) {
	job := a.jobs[id]
	if job == nil || job.Web == nil || owner != 0 && job.User != owner || job.State != "media_select" || job.Next <= now() || job.Web.Version != version {
		return nil, errors.New("媒体列表已更新或选择已过期，请查看最新任务")
	}
	if !a.allowed(job) || !a.cfg.Web.Enabled {
		return nil, revoked
	}
	return job, nil
}

func (a *App) chooseMedia(id, owner int64, choice mediaChoice) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	job, err := a.mediaTask(id, owner, choice.Version)
	if err != nil {
		return err
	}
	next, web := *job, *job.Web
	next.Web = &web
	web.Candidates = slices.Clone(web.Candidates)
	items := web.Candidates
	index := choice.Index
	if index < 0 || index >= len(items) {
		return errors.New("媒体编号无效")
	}
	switch choice.Action {
	case "all", "invert", "clear":
		for pos, item := range items {
			items[pos].Selected = choice.Action == "all" || choice.Action == "invert" && !item.Selected
		}
	case "toggle":
		items[index].Selected = !items[index].Selected
	case "page":
		web.Page = index / 8
	case "quality":
		if choice.Height != 0 && !slices.Contains(items[index].Heights, choice.Height) {
			return errors.New("画质无效")
		}
		items[index].Height = choice.Height
	case "deep":
		if !a.cfg.Web.Dynamic || !a.cfg.Web.Manual {
			return errors.New("手动深度解析已关闭")
		}
		web.Manual = true
		next.State = "queued"
		next.Next = 0
	case "confirm":
		for _, item := range items {
			if item.Selected && !item.Enabled(a.cfg.Web) {
				return errors.New("所选媒体类型已关闭")
			}
		}
		if err := next.commitMedia(); err != nil {
			return err
		}
		next.State = "queued"
		next.Next = 0
	default:
		return errors.New("操作无效")
	}
	web.Version++
	if err := a.persist(&next); err != nil {
		return err
	}
	*job = next
	if job.State != "media_select" {
		job.clearWebCache()
	}
	a.notify(job, true)
	return nil
}

func (j *Task) mediaText() string {
	web := j.Web
	mode := "轻量解析"
	if web.Deep {
		mode = "深度解析"
	}
	count, unknown, total := 0, 0, int64(0)
	for _, item := range web.Candidates {
		if item.Selected {
			count++
			total += item.Size
			if item.Size == 0 {
				unknown++
			}
		}
	}
	text := fmt.Sprintf("#%d · %s · %s\n%s\n共 %d 项 · 已选 %d 项 · %s", j.ID, mode, webOrigin(j.Link), web.Title, len(web.Candidates), count, size(total))
	if unknown > 0 {
		text += fmt.Sprintf(" + %d 项大小未知", unknown)
	}
	text += fmt.Sprintf("\n第 %d/%d 页 · 剩余 %d 分钟", web.Page+1, (len(web.Candidates)+7)/8, max(1, (j.Next-now()+59)/60))
	if web.Warning != "" {
		text += "\n" + web.Warning
	}
	return text
}

func mediaLabel(item webmedia.Medium) string {
	label := item.Kind + " · " + item.Format
	if item.Quality() > 0 {
		label += fmt.Sprintf(" · %dP", item.Quality())
	}
	if item.Duration > 0 {
		label += " · " + (time.Duration(item.Duration) * time.Second).String()
	}
	if item.Size > 0 {
		label += " · " + size(item.Size)
	}
	return label
}

func (j *Task) mediaKeys() buttons {
	web := j.Web
	button := func(label, action string, index int) [2]string {
		return [2]string{label, fmt.Sprintf("/media %d %d %s %d", j.ID, web.Version, action, index)}
	}
	var rows buttons
	start := web.Page * 8
	count := 0
	for index, item := range web.Candidates {
		mark := "☐"
		if item.Selected {
			mark = "☑"
			count++
		}
		if index < start || index >= start+8 {
			continue
		}
		label := fmt.Sprintf("%s %02d %s · %s", mark, index+1, fileutil.Shorten(item.Name, 30), mediaLabel(item))
		row := [][2]string{button(label, "toggle", index)}
		if web.Preview && item.Kind != "音频" {
			row = append(row, button("预览", "preview", index))
		}
		if len(item.Heights) > 1 {
			row = append(row, button("画质", "options", index))
		}
		rows = append(rows, row)
	}
	rows = append(rows, [][2]string{button("全选", "all", 0), button("反选", "invert", 0), button("清空", "clear", 0)})
	var nav [][2]string
	if start > 0 {
		nav = append(nav, button("上一页", "page", start-8))
	}
	if web.CanDeep {
		nav = append(nav, button("深度解析", "deep", 0))
	}
	if start+8 < len(web.Candidates) {
		nav = append(nav, button("下一页", "page", start+8))
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}
	return append(rows, [][2]string{button(fmt.Sprintf("下载选中 (%d)", count), "confirm", 0), {"取消", fmt.Sprintf("/cancel %d", j.ID)}})
}

func (a *App) mediaMessage(bot *Bot, ev event, id int64, fields []string) {
	if len(fields) < 5 {
		return
	}
	version, err := strconv.Atoi(fields[2])
	if err != nil {
		return
	}
	index, err := strconv.Atoi(fields[4])
	if err != nil {
		return
	}
	choice := mediaChoice{Version: version, Action: fields[3], Index: index}
	if choice.Action == "quality" {
		if len(fields) != 6 {
			return
		}
		choice.Height, err = strconv.Atoi(fields[5])
		if err != nil {
			return
		}
	}
	send := func(text string, keys buttons) { bot.push(notice{user: ev.User, text: text, keys: keys}) }
	switch choice.Action {
	case "options":
		a.mu.Lock()
		defer a.mu.Unlock()
		job, err := a.mediaTask(id, ev.User, version)
		if err != nil || index < 0 || index >= len(job.Web.Candidates) {
			send("媒体选择已过期", nil)
			return
		}
		item := job.Web.Candidates[index]
		var rows buttons
		for _, height := range append([]int{0}, item.Heights...) {
			if height == 0 && len(rows) > 0 {
				continue
			}
			text := fmt.Sprintf("%dP", height)
			if height == 0 {
				text = "自动最高"
			}
			if item.Height == height {
				text = "✓ " + text
			}
			rows = append(rows, [][2]string{{text, fmt.Sprintf("/media %d %d quality %d %d", id, version, index, height)}})
		}
		send(item.Name, rows)
	case "preview":
		a.wg.Go(func() {
			data, err := a.mediaPreview(a.ctx, id, ev.User, version, index)
			if err != nil {
				send(err.Error(), nil)
				return
			}
			bot.push(notice{user: ev.User, photo: data, text: fmt.Sprintf("#%d · 媒体 %02d", id, index+1)})
		})
	default:
		if err := a.chooseMedia(id, ev.User, choice); err != nil {
			send(err.Error(), nil)
		}
	}
}

func (a *App) mediaPreview(ctx context.Context, id, owner int64, version, index int) ([]byte, error) {
	a.mu.Lock()
	job, err := a.mediaTask(id, owner, version)
	if err != nil || !a.cfg.Web.Preview || index < 0 || index >= len(job.Web.Candidates) {
		a.mu.Unlock()
		return nil, errors.New("预览不可用或选择已过期")
	}
	if data := job.Web.previews[index]; data != nil {
		a.mu.Unlock()
		return data, nil
	}
	if job.Web.previewCancel != nil {
		a.mu.Unlock()
		return nil, errors.New("正在生成预览，请稍后重试")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	job.Web.previewCancel = cancel
	job.Web.previewContext = ctx
	item := job.Web.Candidates[index]
	proxy, release := a.acquireProxy()
	a.mu.Unlock()
	defer release()
	data, err := item.Preview(ctx, proxy)
	a.mu.Lock()
	defer a.mu.Unlock()
	if job.Web.previewContext == ctx {
		job.Web.previewCancel = nil
		job.Web.previewContext = nil
	}
	if ctx.Err() != nil || job.State != "media_select" {
		return nil, errors.New("预览已取消")
	}
	if err == nil && a.allowed(job) {
		if job.Web.previews == nil || len(job.Web.previews) >= 8 {
			job.Web.previews = map[int][]byte{}
		}
		job.Web.previews[index] = data
		return data, nil
	}
	return nil, errors.New("无法生成预览，可继续下载")
}

func (a *App) mediaRoutes(router chi.Router) {
	router.Post("/tasks/{id}/media", func(writer http.ResponseWriter, request *http.Request) {
		id, _ := strconv.ParseInt(chi.URLParam(request, "id"), 10, 64)
		var choice mediaChoice
		if !read(writer, request, &choice) {
			return
		}
		if err := a.chooseMedia(id, 0, choice); err != nil {
			reject(writer, err)
			return
		}
		reply(writer, true)
	})
	router.Get("/tasks/{id}/media/{index}", func(writer http.ResponseWriter, request *http.Request) {
		id, _ := strconv.ParseInt(chi.URLParam(request, "id"), 10, 64)
		index, err := strconv.Atoi(chi.URLParam(request, "index"))
		if err != nil {
			reject(writer, err)
			return
		}
		version, _ := strconv.Atoi(strings.TrimSpace(request.URL.Query().Get("version")))
		data, err := a.mediaPreview(request.Context(), id, 0, version, index)
		if err != nil {
			reject(writer, err)
			return
		}
		writer.Header().Set("Content-Type", "image/jpeg")
		writer.Write(data)
	})
}
