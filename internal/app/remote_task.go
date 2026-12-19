package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"tg-x/internal/config"
	"tg-x/internal/fileutil"
	"tg-x/internal/transfer"
	"tg-x/internal/xmedia"
)

// 仅把命中来源标识的候选路径带出锁做网络查询，回到锁内再按授权和任务状态决定是否询问。
func (a *App) prepareRemote(ctx context.Context, j *Task, d *remoteDisk) error {
	d.writes.Lock()
	defer d.writes.Unlock()
	a.mu.Lock()
	if !a.allowed(j) {
		a.mu.Unlock()
		return revoked
	}
	dirs := map[string]bool{}
	keys := map[string]bool{}
	for _, it := range j.Items {
		keys[it.Key] = true
	}
	if !j.Force && j.Dir == "" {
		for _, old := range a.jobs {
			if old.User != j.User || old.Target.ID != j.Target.ID || !old.done() {
				continue
			}
			for _, it := range old.Items {
				if keys[it.Key] && it.Path != "" && fileutil.ValidPath(it.Path) {
					dirs[path.Dir(it.Path)] = true
				}
			}
		}
	}
	prevDir := j.Dir
	if prevDir != "" {
		dirs[prevDir] = true
	}
	a.mu.Unlock()
	sizes := map[string]int64{}
	for dir := range dirs {
		if !fileutil.ValidPath(dir) {
			return fileutil.ErrInvalidPath
		}
		entries, truncated, err := d.list(ctx, dir, "")
		if os.IsNotExist(err) && dir != prevDir {
			continue
		}
		if err != nil {
			return err
		}
		if truncated {
			return errors.New("远程目录过大，无法可靠核对重复文件")
		}
		for _, e := range entries {
			if !e.Dir {
				sizes[e.Path] = e.Size
			}
		}
	}
	a.mu.Lock()
	if ctx.Err() != nil {
		a.mu.Unlock()
		return ctx.Err()
	}
	j.remoteSizes = sizes
	err := a.prepare(j)
	j.remoteSizes = nil
	if err != nil {
		a.mu.Unlock()
		return err
	}
	if prevDir != "" {
		defer a.mu.Unlock()
		for _, it := range j.Items {
			if it.Skipped && sizes[it.Path] != it.Size {
				return fmt.Errorf("%w，原分组已变更，请另存", transfer.ErrPermanent)
			}
		}
		return nil
	}
	dir := "."
	grouped := j.Policy.Group == "on" && len(j.Items) > 1
	name := j.folder()
	a.mu.Unlock()
	if grouped {
		dir, err = d.freeName(ctx, name, true)
		if err != nil {
			return err
		}
		if err = d.mkdir(ctx, dir); err != nil {
			return err
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.allowed(j) {
		return revoked
	}
	j.Dir = dir
	return a.persist(j)
}

type trackedWriter struct {
	app               *App
	job               *Task
	dest              io.Writer
	written, previous int64
	last              time.Time
}

func (w *trackedWriter) Write(p []byte) (int, error) {
	n, e := w.dest.Write(p)
	w.written += int64(n)
	if elapsed := time.Since(w.last); elapsed >= time.Second {
		w.app.mu.Lock()
		defer w.app.mu.Unlock()
		if !w.app.allowed(w.job) {
			return n, revoked
		}
		w.job.Bytes = w.written
		w.job.Speed = int64(float64(w.written-w.previous) / elapsed.Seconds())
		w.previous = w.written
		w.last = time.Now()
	}
	return n, e
}

func (a *App) downloadRemote(ctx context.Context, j *Task, d *remoteDisk, media []xmedia.Medium, c config.Config, auth *xSession) error {
	ctx, cancel := context.WithTimeout(ctx, 24*time.Hour)
	defer cancel()
	if err := a.prepareRemote(ctx, j, d); err != nil {
		return err
	}
	var failure error
	for i := 0; ; i++ {
		a.mu.Lock()
		if i >= len(j.Items) {
			a.mu.Unlock()
			break
		}
		if ctx.Err() != nil || !a.allowed(j) {
			a.mu.Unlock()
			return revoked
		}
		it := j.Items[i]
		if it.Path != "" {
			a.mu.Unlock()
			continue
		}
		bridge := a.bridge
		j.Current = i
		j.State = "uploading"
		j.Bytes = 0
		j.Speed = 0
		j.Items[i].Error = ""
		it.Error = ""
		dir := j.directory()
		a.mu.Unlock()
		tmp := path.Join(workdir(j.ID), strconv.Itoa(i)+".part")
		err := a.transferRemote(ctx, j, i, &it, d, dir, tmp, bridge, media, c, auth)
		if errors.Is(err, needsLogin) && auth == nil {
			s, e := a.taskX(ctx, j)
			if errors.Is(e, askX) {
				return e
			}
			if e != nil {
				err = e
			} else {
				auth = s
				defer a.closeX(s)
				ctx = s.ctx
				err = a.transferRemote(ctx, j, i, &it, d, dir, tmp, bridge, media, c, auth)
			}
		}
		if errors.Is(err, sessionExpired) && auth != nil {
			a.markX(auth, "登录已失效")
		}
		if err != nil {
			it.Error = err.Error()
			failure = err
		}
		a.mu.Lock()
		j.Items[i] = it
		j.Bytes = 0
		j.Speed = 0
		saved := a.persist(j)
		a.mu.Unlock()
		if saved != nil {
			return saved
		}
		if err == nil {
			a.root.Remove(tmp)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, revoked) || errors.Is(err, noSpace) || errors.Is(err, transfer.ErrPermanent) || errors.Is(err, rateX) {
			return err
		}
	}
	return failure
}

func (a *App) transferRemote(ctx context.Context, j *Task, i int, it *transfer.Item, d *remoteDisk, dir, tmp string, bridge *Bot, media []xmedia.Medium, c config.Config, auth *xSession) error {
	// 重启时若远端移动已完成且临时对象已消失，先核对最终对象，防止重复发布。
	if it.RemoteTemp != "" {
		if it.Pending != "" {
			st, e := d.stat(ctx, it.Pending)
			if e != nil && !os.IsNotExist(e) {
				return e
			}
			if e == nil && st.Size == it.Size && !st.IsDir {
				if _, e = d.stat(ctx, it.RemoteTemp); os.IsNotExist(e) {
					it.Path = it.Pending
					it.Name = path.Base(it.Path)
					it.Pending = ""
					it.RemoteTemp = ""
					return nil
				} else if e != nil {
					return e
				}
			}
		}
		d.cleanupTemp(it.RemoteTemp)
		it.RemoteTemp = ""
		it.Pending = ""
	}
	var source producer
	if j.Source == "Telegram" {
		if bridge == nil {
			return errors.New("Telegram 连接中断")
		}
		if it.Size > 0 && bridge.stream != nil {
			source = func(ctx context.Context, w io.Writer) error { return bridge.stream(ctx, j.User, *it, w) }
		}
	} else if i < len(media) {
		m := media[i]
		u, err := url.Parse(m.URL)
		if err == nil && u.Scheme == "https" && (m.Photo && u.Host == "pbs.twimg.com" || u.Host == "video.twimg.com" && strings.HasSuffix(u.Path, ".mp4")) {
			client, e := xmedia.Client(c.Proxy)
			if e != nil {
				return e
			}
			defer client.CloseIdleConnections()
			req, e := http.NewRequestWithContext(ctx, "GET", m.URL, nil)
			if e != nil {
				return e
			}
			resp, e := client.Do(req)
			if e == nil {
				defer resp.Body.Close()
				typ := resp.Header.Get("Content-Type")
				if resp.StatusCode == 200 && resp.ContentLength > 0 && (m.Photo && strings.HasPrefix(typ, "image/") || !m.Photo && strings.HasPrefix(typ, "video/")) {
					it.Size = resp.ContentLength
					source = func(sub context.Context, w io.Writer) error {
						stop := context.AfterFunc(sub, func() { resp.Body.Close() })
						defer stop()
						_, e := io.Copy(w, resp.Body)
						return e
					}
				} else {
					resp.Body.Close()
				}
			}
		}
	}
	// 未知大小及需要合并的媒体用本地临时文件。已验证的暂存文件可直接重试上传。
	if source == nil {
		st, e := a.root.Lstat(tmp)
		if e != nil || st.Size() == 0 || st.Size() != it.Size {
			_, free := a.disk()
			if free-int64(c.ReserveMB<<20) < it.Size {
				return noSpace
			}
			a.mu.Lock()
			if ctx.Err() != nil {
				a.mu.Unlock()
				return ctx.Err()
			}
			j.State = "downloading"
			a.mu.Unlock()
			sub, stop := context.WithCancel(ctx)
			result := make(chan error, 1)
			go func() {
				if j.Source == "Telegram" {
					result <- bridge.fetch(sub, j.User, *it, tmp)
				} else if j.Source == "Web" {
					result <- a.getWeb(sub, j, i, tmp, c)
				} else {
					result <- a.getX(sub, media[i], tmp, c.Proxy, auth)
				}
			}()
			e = a.monitor(sub, j, tmp, int64(c.ReserveMB)<<20, 0, result, stop)
			stop()
			if e != nil {
				return e
			}
			st, e = a.root.Lstat(tmp)
			if e != nil || !st.Mode().IsRegular() || st.Size() == 0 || it.Size > 0 && st.Size() != it.Size {
				return errors.New("临时文件校验失败")
			}
			it.Size = st.Size()
		}
		source = func(_ context.Context, w io.Writer) error {
			f, e := a.root.Open(tmp)
			if e != nil {
				return e
			}
			defer f.Close()
			_, e = io.Copy(w, f)
			return e
		}
	}
	a.mu.Lock()
	if ctx.Err() != nil || !a.allowed(j) {
		a.mu.Unlock()
		return revoked
	}
	it.RemoteTemp = ".tgx/tmp/" + nonce()
	j.Items[i] = *it
	j.State = "uploading"
	j.Bytes = 0
	j.Speed = 0
	err := a.persist(j)
	a.mu.Unlock()
	if err != nil {
		return err
	}
	temp := it.RemoteTemp
	// 传输错误只清理本次随机临时对象，未确认提交的目标留给恢复逻辑核对。
	err = d.put(ctx, temp, it.Size, func(sub context.Context, w io.Writer) error {
		track := &trackedWriter{app: a, job: j, dest: w, last: time.Now()}
		if e := source(sub, track); e != nil {
			return e
		}
		if track.written != it.Size {
			return errors.New("传输字节数不匹配")
		}
		return nil
	})
	if err != nil {
		d.cleanupTemp(temp)
		it.RemoteTemp = ""
		return err
	}
	a.mu.Lock()
	if ctx.Err() != nil || !a.allowed(j) {
		a.mu.Unlock()
		d.cleanupTemp(temp)
		return revoked
	}
	j.State = "verifying"
	j.Bytes = it.Size
	j.Speed = 0
	a.mu.Unlock()
	dest, e := d.commit(ctx, temp, path.Join(dir, it.Name), it.Size, func(p string) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		if !a.allowed(j) || ctx.Err() != nil {
			return revoked
		}
		it.Pending = p
		j.Items[i].Pending = p
		return a.persist(j)
	})
	if e != nil {
		if it.Pending == "" || ctx.Err() != nil {
			d.cleanupTemp(temp)
		}
		return e
	}
	it.RemoteTemp = ""
	it.Pending = ""
	it.Path = dest
	it.Name = path.Base(dest)
	return nil
}
