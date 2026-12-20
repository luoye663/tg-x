package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gotd/td/tgerr"

	"tg-x/internal/config"
	"tg-x/internal/transfer"
	"tg-x/internal/webmedia"
	"tg-x/internal/xmedia"
)

type Task struct {
	Web                                        *WebTask `json:",omitempty"`
	remoteSizes                                map[string]int64
	Prompt                                     *NamePrompt
	Choice                                     NameChoice
	Policy                                     config.Preferences
	XTitleMaxLength                            int
	Title, Dir                                 string
	Conflict                                   *Conflict
	CollectUntil                               int64
	ID, User, Created, Started, Finished, Next int64
	Source, Link, State, Error                 string
	Target                                     config.Storage
	Items                                      []transfer.Item
	Current, Attempts                          int
	Bytes, Speed                               int64
	Force, XApproved                           bool
	Notify, Input, Group                       int64
}

func (j Task) done() bool {
	return slices.Contains([]string{"completed", "failed", "partial", "cancelled", "skipped"}, j.State)
}

func (j Task) totals() (int64, int64, int) {
	var total int64
	got := j.Bytes
	count := 0
	unknown := false
	for _, it := range j.Items {
		if it.Size == 0 {
			unknown = true
		}
		total += it.Size
		if it.Path != "" {
			got += it.Size
			count++
		}
	}
	if unknown {
		total = 0
	}
	return got, total, count
}

func (j Task) clone() Task {
	if j.Web != nil {
		j.Link = webOrigin(j.Link)
		if j.State == "media_select" {
			j.Web = j.Web.public()
		} else {
			j.Web = nil
		}
	}
	j.Items = slices.Clone(j.Items)
	for i := range j.Items {
		j.Items[i].Status, j.Items[i].Bytes = j.itemStatus(i)
		if j.Items[i].Status == "existing" {
			j.Items[i].Size = j.Conflict.Sizes[i]
		}
		j.Items[i].RemoteTemp = ""
		j.Items[i].Ref = nil
		j.Items[i].Pending = ""
		j.Items[i].Modified = 0
	}
	return j
}

func (a *App) loadTasks() error {
	rows, e := a.db.Query("SELECT id,body FROM tasks")
	if e != nil {
		return e
	}
	defer rows.Close()
	for rows.Next() {
		var j Task
		var body string
		var id int64
		if e = rows.Scan(&id, &body); e != nil {
			return e
		}
		if e = json.Unmarshal([]byte(body), &j); e != nil {
			return e
		}
		j.ID = id
		if j.Target.ID == "" {
			for _, s := range a.cfg.Stores {
				if !s.Remote() && s.Name == j.Target.Name && s.Path == j.Target.Path {
					j.Target = s
					break
				}
			}
		} else if s, ok := a.cfg.Store(j.Target.ID); ok {
			j.Target.Name = s.Name
		}
		// 文件已发布但任务还没落库时可能断电，只有相同 inode 才能证明是本次写入。
		for i, it := range j.Items {
			if it.Pending == "" || j.Target.Remote() {
				continue
			}
			tmp := path.Join(workdir(id), strconv.Itoa(i)+".part")
			src, se := a.root.Lstat(tmp)
			dest, de := a.root.Lstat(it.Pending)
			if se == nil && de == nil && os.SameFile(src, dest) && src.Mode().IsRegular() {
				j.Items[i].Path = it.Pending
				j.Items[i].Size = src.Size()
				j.Items[i].Modified = src.ModTime().UnixNano()
				j.Items[i].Name = path.Base(it.Pending)
			}
			j.Items[i].Pending = ""
		}
		if j.State == "cancelling" {
			a.root.RemoveAll(workdir(j.ID))
			j.State = "cancelled"
			j.Finished = now()
		} else if !j.done() && j.State != "decision" && j.State != "naming" && j.State != "xconfirm" && j.State != "media_select" {
			j.State = "queued"
			j.Speed = 0
			j.Bytes = 0
		}
		a.jobs[id] = &j
	}
	return rows.Err()
}

func (a *App) persist(j *Task) error {
	if _, e := a.db.Exec("UPDATE tasks SET body=? WHERE id=?", encode(j), j.ID); e != nil {
		a.log("任务 #%d 保存失败 %v", j.ID, e)
		return e
	}
	return nil
}

func (a *App) create(user int64, link string, items []transfer.Item, force bool) (int64, error) {
	return a.submit(event{User: user, Text: link, Items: items}, force)
}

func (a *App) submit(ev event, force bool) (int64, error) {
	user, link, items := ev.User, ev.Text, slices.Clone(ev.Items)
	if len(items) == 1 && items[0].Caption == "" {
		items[0].Caption = ev.Text
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	dst, ok := a.cfg.Target(user, "")
	if !ok {
		return 0, errors.New("请先由管理员授权并设置存储目录")
	}
	// 重连可能重放消息。相册的每条消息先落库，短暂等待其余分片到达。
	if ev.Msg > 0 {
		var album *Task
		for _, prior := range a.jobs {
			if prior.User != user {
				continue
			}
			if prior.Input == ev.Msg {
				return prior.ID, nil
			}
			if ev.Group != 0 && ev.Group == prior.Group {
				for _, it := range prior.Items {
					if it.Message == ev.Msg {
						return prior.ID, nil
					}
				}
				if prior.State == "queued" && prior.CollectUntil != 0 && prior.Attempts == 0 && a.allowed(prior) {
					album = prior
				}
			}
		}
		if album != nil {
			next := *album
			next.Items = append(slices.Clone(album.Items), items...)
			slices.SortFunc(next.Items, func(x, y transfer.Item) int { return int(x.Message - y.Message) })
			next.Next = now() + 2
			next.CollectUntil = time.Now().Add(2 * time.Second).UnixMilli()
			if e := a.persist(&next); e != nil {
				return 0, e
			}
			*album = next
			return album.ID, nil
		}
	}
	j := &Task{Policy: a.cfg.Preferences(user), Input: ev.Msg, Group: ev.Group, User: user, Created: now(), Target: dst, Source: "Telegram", State: "queued", Items: items, Force: force}
	if ev.Group != 0 {
		j.Next = now() + 2
		j.CollectUntil = time.Now().Add(2 * time.Second).UnixMilli()
	}
	if len(items) == 0 {
		link = strings.TrimSpace(link)
		if post, ok := xmedia.PostURL(link); ok {
			j.Link, j.Source, j.XTitleMaxLength = post, "X", a.cfg.XTitleMaxLength
		} else if webmedia.Valid(link) {
			cfg := a.cfg.Web
			if !cfg.Enabled || ev.Deep && (!cfg.Dynamic || !cfg.Manual) {
				return 0, errors.New("网页解析或手动深度解析已关闭")
			}
			j.Link, j.Source, j.Web = link, "Web", &WebTask{Manual: ev.Deep}
		} else {
			return 0, errors.New("请发送文件、X 帖子或有效的公网网页链接")
		}
		j.Items = []transfer.Item{}
	}
	res, e := a.db.Exec("INSERT INTO tasks(body) VALUES(?)", encode(j))
	if e != nil {
		return 0, e
	}
	j.ID, e = res.LastInsertId()
	if e != nil {
		return 0, e
	}
	a.jobs[j.ID] = j
	if j.Group == 0 {
		a.notify(j, true)
	}
	a.log("创建任务 #%d · %s · 用户 %d", j.ID, j.Source, user)
	return j.ID, nil
}

func (a *App) action(id, owner int64, action string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	j := a.jobs[id]
	if j == nil || owner != 0 && owner != j.User {
		return errors.New("任务不存在")
	}
	original := j
	next := *j
	next.Items = slices.Clone(j.Items)
	j = &next
	switch action {
	case "xuse":
		if owner == 0 || j.State != "xconfirm" || j.Next <= now() {
			return errors.New("账号选择已处理或过期")
		}
		if !a.allowed(j) {
			return revoked
		}
		u, _ := a.cfg.User(j.User)
		if u.XAccess == "never" {
			return errors.New("已选择从不使用 X 账号，请先在 /settings 修改")
		}
		j.XApproved = true
		j.State = "queued"
		j.Next = 0
	case "skip", "copy", "fill":
		if e := a.decide(j, action); e != nil {
			return e
		}
	case "cancel":
		j.Prompt = nil
		j.Conflict = nil
		if j.done() {
			return errors.New("任务已结束")
		}
		if cancel := a.running[id]; cancel != nil {
			j.State = "cancelling"
		} else {
			j.State = "cancelled"
			j.Finished = now()
		}
	case "retry", "force":
		if action == "retry" && (j.State == "skipped" || j.State == "completed") {
			return errors.New("该任务没有失败文件")
		}
		if !j.done() {
			return errors.New("任务正在执行")
		}
		if !a.allowed(j) {
			return errors.New("目标目录已变更或无权使用")
		}
		if action == "force" {
			j.Force = true
			j.Dir = ""
			for i := range j.Items {
				j.Items[i].Path = ""
				j.Items[i].Skipped = false
				j.Items[i].Error = ""
			}
		}
		j.State = "queued"
		j.XApproved = false
		j.Attempts = 0
		j.Next = 0
		j.Started = 0
		j.Finished = 0
		j.Error = ""
		j.Bytes = 0
	default:
		return errors.New("无效操作")
	}
	if e := a.persist(j); e != nil {
		return e
	}
	if j.State == "cancelling" {
		original.State = j.State
		j = original
		a.running[id]()
	} else {
		*original = *j
		if j.State == "cancelled" || j.State == "skipped" {
			j.clearWebCache()
			a.root.RemoveAll(workdir(j.ID))
		}
	}
	a.notify(j, true)
	a.log("任务 #%d %s", id, action)
	return nil
}

func (a *App) ordered(user int64) []*Task {
	jobs := make([]*Task, 0, len(a.jobs))
	for _, j := range a.jobs {
		if user == 0 || user == j.User {
			jobs = append(jobs, j)
		}
	}
	slices.SortFunc(jobs, func(x, y *Task) int { return int(y.ID - x.ID) })
	return jobs
}

func (a *App) snapshot() M {
	a.mu.Lock()
	defer a.mu.Unlock()
	cfg := a.cfg
	proxyHost := ""
	if cfg.Exit == "xray" {
		proxyHost = "Xray · 未就绪"
		if a.core.Alive() {
			proxyHost = "Xray · " + a.core.Name
		}
	} else if u, e := url.Parse(cfg.Proxy); e == nil && cfg.Exit != "direct" {
		proxyHost = u.Host
	}
	cfg.Hash = ""
	cfg.Token = ""
	cfg.ProxyDNS.URL = "***"
	cfg.ChinaBypass.URLs = nil
	if cfg.Proxy != "" {
		cfg.Proxy = "***"
	}
	total, free := a.disk()
	var speed, volume int64
	var completed, queued, active, failed, decisions int
	daily := [7]int64{}
	out := []Task{}
	for _, j := range a.ordered(0) {
		if len(out) < 10 || !j.done() {
			out = append(out, j.clone())
		}
		speed += j.Speed
		switch j.State {
		case "completed":
			completed++
		case "failed", "partial":
			failed++
		case "queued", "waiting":
			queued++
		case "decision", "naming", "xconfirm", "media_select":
			decisions++
		case "cancelled", "skipped":
		default:
			active++
		}
		if j.Finished > 0 {
			for _, it := range j.Items {
				if it.Path != "" && !it.Skipped {
					volume += it.Size
					age := now()/86400 - j.Finished/86400
					if age >= 0 && age < 7 {
						daily[6-age] += it.Size
					}
				}
			}
		}
	}
	return M{"storageStatus": a.storageStatus(), "proxyHost": proxyHost, "config": cfg, "status": a.status, "total": total, "free": free, "active": active, "queued": queued, "decisions": decisions, "speed": speed, "completed": completed, "failed": failed, "volume": volume, "daily": daily, "tasks": out, "count": len(a.jobs)}
}

func (a *App) taskRoutes(p chi.Router) {
	a.mediaRoutes(p)
	p.Get("/tasks", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		jobs := make([]Task, 0, len(a.jobs))
		for _, j := range a.ordered(0) {
			jobs = append(jobs, j.clone())
		}
		a.mu.Unlock()
		reply(w, jobs)
	})
	p.Post("/tasks", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			User  int64
			Link  string
			Force bool
			Deep  bool
		}
		if !read(w, r, &in) {
			return
		}
		id, e := a.submit(event{User: in.User, Text: in.Link, Deep: in.Deep}, in.Force)
		if e != nil {
			reject(w, e)
			return
		}
		reply(w, id)
	})
	p.Post("/tasks/{id}/name", a.nameRoute)
	p.Post("/tasks/{id}/{action}", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
		if e := a.action(id, 0, chi.URLParam(r, "action")); e != nil {
			reject(w, e)
			return
		}
		reply(w, true)
	})
}

// 每个用户只提名最早的等待任务，再按用户 ID 轮转，避免单人批量提交占满队列。
func (a *App) pick() *Task {
	if len(a.running) >= a.cfg.Parallel || a.cfg.Exit == "xray" && !a.core.Alive() {
		return nil
	}
	counts := map[int64]int{}
	for id := range a.running {
		counts[a.jobs[id].User]++
	}
	heads := map[int64]*Task{}
	for _, j := range a.jobs {
		if j.State != "queued" && j.State != "waiting" || j.Next > now() || j.CollectUntil > time.Now().UnixMilli() || counts[j.User] >= a.cfg.PerUser || j.Source == "Telegram" && a.bridge == nil {
			continue
		}
		if h := heads[j.User]; h == nil || j.ID < h.ID {
			heads[j.User] = j
		}
	}
	var first, next *Task
	for id, j := range heads {
		if first == nil || id < first.User {
			first = j
		}
		if id > a.last && (next == nil || id < next.User) {
			next = j
		}
	}
	if next != nil {
		return next
	}
	return first
}

// Attempts 包含首次尝试。Telegram 限流指定的等待时间是下限。
func retryDelay(c config.Config, attempts int, err error) int64 {
	if attempts > c.RetryCount || errors.Is(err, noSpace) || errors.Is(err, revoked) || errors.Is(err, transfer.ErrPermanent) {
		return 0
	}
	delay := int64(c.RetryInterval)
	if d, ok := tgerr.AsFloodWait(err); ok {
		return max(delay, int64(d/time.Second)+1)
	}
	return delay
}

func (a *App) scheduler(ctx context.Context) {
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			a.mu.Lock()
			a.expireDecisions()
			// 收齐后再引用附文消息，即使并发已满也先显示排队反馈。
			for _, album := range a.jobs {
				if album.State == "queued" && album.CollectUntil != 0 && album.CollectUntil <= time.Now().UnixMilli() {
					album.CollectUntil = 0
					a.notify(album, true)
				}
			}
			for id := range a.running {
				if j := a.jobs[id]; j.State == "resolving" || j.State == "uploading" || j.State == "verifying" {
					a.notify(j, false)
				}
			}
			for {
				j := a.pick()
				if j == nil {
					break
				}
				a.last = j.User
				run, cancel := context.WithCancel(ctx)
				a.running[j.ID] = cancel
				if j.Started == 0 {
					j.Started = now()
				}
				j.CollectUntil = 0
				j.Attempts++
				j.State = "resolving"
				j.Error = ""
				if e := a.persist(j); e != nil {
					delete(a.running, j.ID)
					cancel()
					j.State = "waiting"
					j.Next = now() + 10
					j.Attempts--
					j.Error = "任务写入失败，稍后重试"
					break
				}
				a.notify(j, true)
				cfg := a.cfg
				proxy, release := a.acquireProxy()
				cfg.Proxy = proxy
				a.wg.Go(func() {
					defer release()
					defer cancel()
					e := a.download(run, j, cfg)
					a.mu.Lock()
					defer a.mu.Unlock()
					delete(a.running, j.ID)
					j.Speed = 0
					j.Bytes = 0
					switch {
					case ctx.Err() != nil && j.State != "cancelling":
						j.State = "queued"
					case j.State == "cancelling":
						j.State = "cancelled"
					case errors.Is(e, errMedia):
						j.State = "media_select"
						j.Started = 0
						j.Attempts--
						j.Next = now() + int64(cfg.Web.Hours)*3600
					case errors.Is(e, askX):
						j.State = "xconfirm"
						j.Started = 0
						j.Attempts--
						j.Next = now() + 86400
					case errors.Is(e, errName):
						j.State = "naming"
						j.Started = 0
						j.Attempts--
						j.Next = 0
					case errors.Is(e, errDecision):
						j.State = "decision"
						j.Started = 0
						j.Attempts--
						j.Next = 0
					case errors.Is(e, errBusy):
						j.State = "queued"
						j.Next = now() + 1
						j.Attempts--
					case e == nil:
						j.State = "completed"
					default:
						j.Error = e.Error()
						if delay := retryDelay(a.cfg, j.Attempts, e); delay > 0 {
							j.State = "waiting"
							j.Next = now() + delay
						} else {
							j.State = "failed"
							for _, it := range j.Items {
								if it.Path != "" {
									j.State = "partial"
									break
								}
							}
						}
					}
					if j.done() {
						j.clearWebCache()
						j.Finished = now()
					}
					if err := a.persist(j); err == nil && j.done() {
						a.root.RemoveAll(workdir(j.ID))
					}
					a.notify(j, true)
					a.log("任务 #%d %s %s", j.ID, j.State, j.Error)
				})
			}
			a.mu.Unlock()
		}
	}
}

var revoked = errors.New("存储授权已失效")

func workdir(id int64) string { return fmt.Sprintf(".tgx/tmp/job-%d", id) }

func (a *App) allowed(j *Task) bool {
	s, ok := a.cfg.Store(j.Target.ID)
	if !ok {
		return false
	}
	_, ok = a.cfg.Target(j.User, s.Name)
	return ok && s.Type == j.Target.Type && s.Path == j.Target.Path && s.Root == j.Target.Root
}

func (a *App) download(ctx context.Context, j *Task, c config.Config) error {
	a.mu.Lock()
	ok := a.allowed(j)
	complete := len(j.Items) > 0
	for _, it := range j.Items {
		if it.Path == "" || it.Skipped {
			complete = false
			break
		}
	}
	a.mu.Unlock()
	if !ok {
		return revoked
	}
	if complete {
		return nil
	}
	dir := workdir(j.ID)
	if err := a.root.MkdirAll(dir, 0700); err != nil {
		return err
	}
	var media []xmedia.Medium
	if j.Source == "Web" {
		if !c.Web.Enabled {
			return fmt.Errorf("%w，网页解析已关闭", transfer.ErrPermanent)
		}
		if len(j.Items) == 0 {
			if err := a.resolveWeb(ctx, j, c); err != nil {
				return err
			}
		}
	}
	var auth *xSession
	defer func() {
		if auth != nil {
			a.closeX(auth)
		}
	}()
	if j.Source == "X" {
		var err error
		// 首次解析失败后本人已确认，可直接登录解析。已有媒体清单时仍从公开路径核对顺序。
		if !j.XApproved || len(j.Items) != 0 {
			media, err = resolve(ctx, j.Link, c.Proxy, nil)
		} else {
			err = needsLogin
		}
		if errors.Is(err, needsLogin) || errors.Is(err, unavailableX) {
			auth, err = a.taskX(ctx, j)
			if err != nil {
				return err
			}
			ctx = auth.ctx
			media, err = resolve(ctx, j.Link, c.Proxy, auth)
			if errors.Is(err, sessionExpired) {
				a.markX(auth, "登录已失效")
			}
			if ctx.Err() != nil {
				return fmt.Errorf("%w，X 绑定已变更或任务已取消", transfer.ErrPermanent)
			}
		}
		if err != nil {
			return err
		}
		a.mu.Lock()
		// 不同解析路径可能返回不同的媒体顺序，重试时不能把图片当作原视频发布。
		if len(j.Items) > 0 && len(j.Items) != len(media) {
			a.mu.Unlock()
			return fmt.Errorf("%w，帖子媒体列表已变化，请重新提交", transfer.ErrPermanent)
		}
		for i, m := range media {
			if i < len(j.Items) && j.Items[i].Key != "x:"+m.Name {
				a.mu.Unlock()
				return fmt.Errorf("%w，帖子媒体列表已变化，请重新提交", transfer.ErrPermanent)
			}
			if i >= len(j.Items) {
				// X 编号用于去重和手动保留原名。升级前提交的任务没有长度快照，继续按旧规则命名。
				j.Items = append(j.Items, transfer.Item{Name: m.Name, Original: m.Name, Generated: j.XTitleMaxLength > 0, Caption: m.Caption, Key: "x:" + m.Name})
			}
		}
		err = a.persist(j)
		a.mu.Unlock()
		if err != nil {
			return err
		}
	}
	a.mu.Lock()
	if ctx.Err() != nil {
		a.mu.Unlock()
		return ctx.Err()
	}
	if j.askName() {
		a.mu.Unlock()
		return errName
	}
	if j.Target.Remote() {
		d := a.remotes[j.Target.ID]
		a.mu.Unlock()
		if d == nil {
			return revoked
		}
		return a.downloadRemote(ctx, j, d, media, c, auth)
	}
	err := a.prepare(j)
	a.mu.Unlock()
	if err != nil {
		return err
	}
	var failure error
	for i := 0; ; i++ {
		a.mu.Lock()
		if ctx.Err() != nil {
			a.mu.Unlock()
			return ctx.Err()
		}
		if i >= len(j.Items) {
			a.mu.Unlock()
			break
		}
		if !a.allowed(j) {
			a.mu.Unlock()
			return revoked
		}
		it := j.Items[i]
		if it.Path != "" {
			a.mu.Unlock()
			continue
		}
		j.Current = i
		j.State = "downloading"
		j.Speed = 0
		j.Bytes = 0
		j.Items[i].Error = ""
		a.notify(j, false)
		bridge := a.bridge
		a.mu.Unlock()
		tmp := path.Join(dir, strconv.Itoa(i)+".part")
		_, free := a.disk()
		reserve := int64(c.ReserveMB) << 20
		var existing int64
		if st, err := a.root.Stat(tmp); err == nil && j.Source == "Telegram" && strings.HasPrefix(it.Key, "doc:") && st.Size() < it.Size {
			existing = st.Size() / transfer.BlockSize * transfer.BlockSize
		}
		if free-reserve < it.Size-existing {
			return noSpace
		}
		task, stop := context.WithCancel(ctx)
		result := make(chan error, 1)
		go func() {
			if j.Source == "Telegram" {
				if bridge == nil {
					result <- errors.New("Telegram 连接中断")
					return
				}
				result <- bridge.fetch(task, j.User, it, tmp)
			} else if j.Source == "Web" {
				result <- a.getWeb(task, j, i, tmp, c)
			} else if i < len(media) {
				result <- a.getX(task, media[i], tmp, c.Proxy, auth)
			} else {
				result <- errors.New("帖子媒体已变化")
			}
		}()
		e := a.monitor(task, j, tmp, reserve, existing, result, stop)
		stop()
		if errors.Is(e, sessionExpired) && auth != nil {
			a.markX(auth, "登录已失效")
		}
		if errors.Is(e, needsLogin) && auth == nil {
			auth, e = a.taskX(ctx, j)
			if errors.Is(e, askX) {
				return e
			}
			if e == nil {
				ctx = auth.ctx
				retry, halt := context.WithCancel(ctx)
				go func() { result <- a.getX(retry, media[i], tmp, c.Proxy, auth) }()
				e = a.monitor(retry, j, tmp, reserve, 0, result, halt)
				halt()
				if errors.Is(e, sessionExpired) {
					a.markX(auth, "登录已失效")
				}
			}
		}
		a.mu.Lock()
		if ctx.Err() != nil {
			a.mu.Unlock()
			return ctx.Err()
		}
		if !a.allowed(j) {
			a.mu.Unlock()
			return revoked
		}
		if e == nil {
			if _, free := a.disk(); free < reserve {
				e = noSpace
			}
		}
		if e == nil {
			st, err := a.root.Lstat(tmp)
			if err != nil || !st.Mode().IsRegular() || st.Size() == 0 || it.Size != 0 && st.Size() != it.Size {
				e = errors.New("下载文件大小校验失败")
			} else {
				it.Size = st.Size()
				it.Modified = st.ModTime().UnixNano()
				j.State = "processing"
				a.files.Lock()
				it.Path, e = a.publish(tmp, j.directory(), it.Name, func(dest string) error {
					j.Items[i].Pending = dest
					return a.persist(j)
				})
				if e == nil {
					it.Name = path.Base(it.Path)
				}
				a.files.Unlock()
			}
		}
		if e != nil {
			failure = e
			it.Error = e.Error()
		} else {
			it.Error = ""
		}
		j.Items[i] = it
		j.Bytes = 0
		j.Speed = 0
		saveErr := a.persist(j)
		if saveErr == nil && it.Path != "" {
			a.root.Remove(tmp)
		}
		a.mu.Unlock()
		if saveErr != nil {
			return saveErr
		}
		if errors.Is(e, noSpace) || errors.Is(e, transfer.ErrPermanent) || errors.Is(e, rateX) {
			return e
		}
	}
	return failure
}

func (a *App) monitor(ctx context.Context, j *Task, tmp string, reserve, prev int64, result <-chan error, cancel context.CancelFunc) error {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()

	for {
		select {
		case err := <-result:
			return err
		case <-ctx.Done():
			<-result
			return ctx.Err()
		case <-tick.C:
			_, free := a.disk()
			if free < reserve {
				cancel()
				<-result
				return noSpace
			}
			var size int64
			entries, _ := fsEntries(a.root, path.Dir(tmp))
			for _, f := range entries {
				if strings.HasPrefix(f.Name(), path.Base(tmp)) {
					if f.IsDir() && j.Source == "Web" {
						tracks, _ := fsEntries(a.root, path.Join(path.Dir(tmp), f.Name()))
						for _, track := range tracks {
							if st, err := track.Info(); err == nil && st.Mode().IsRegular() {
								size += st.Size()
							}
						}
						continue
					}
					if st, e := f.Info(); e == nil {
						size += st.Size()
					}
				}
			}
			a.mu.Lock()
			if !a.allowed(j) {
				a.mu.Unlock()
				cancel()
				<-result
				return revoked
			}
			j.Bytes = size
			delta := max(int64(0), size-prev)
			if j.Speed == 0 {
				j.Speed = delta
			} else {
				j.Speed = (3*j.Speed + delta) / 4
			}
			prev = size
			a.notify(j, false)
			a.mu.Unlock()
		}
	}
}

func fsEntries(root *os.Root, dir string) ([]os.DirEntry, error) {
	d, e := root.Open(dir)
	if e != nil {
		return nil, e
	}
	defer d.Close()
	return d.ReadDir(-1)
}
