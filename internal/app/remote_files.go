package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"tg-x/internal/fileutil"
)

func (a *App) remote(id string) *remoteDisk {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.remotes[id]
}

// 文件管理统一通过存储驱动访问。参数都是存储根下的相对路径，内部回收站路径只由服务生成。
type storageBackend interface {
	list(context.Context, string, string) ([]entry, bool, error)
	openFile(context.Context, string) (io.ReadSeekCloser, time.Time, error)
	upload(context.Context, string, int64, io.Reader) (string, error)
	stat(context.Context, string) (fileInfo, error)
	mkdir(context.Context, string) error
	move(context.Context, string, string) error
	remove(context.Context, string, bool) error
}

type localFiles struct{ *App }

func (l localFiles) stat(_ context.Context, p string) (fileInfo, error) {
	st, e := l.root.Lstat(p)
	if e != nil {
		return fileInfo{}, e
	}
	return fileInfo{Name: st.Name(), Path: p, IsDir: st.IsDir(), Size: st.Size(), ModTime: st.ModTime()}, nil
}
func (l localFiles) mkdir(_ context.Context, p string) error       { return l.root.MkdirAll(p, 0750) }
func (l localFiles) move(_ context.Context, src, dst string) error { return l.moveExclusive(src, dst) }
func (l localFiles) remove(_ context.Context, p string, dir bool) error {
	if dir {
		return l.root.RemoveAll(p)
	}
	return l.root.Remove(p)
}
func (l localFiles) openFile(_ context.Context, p string) (io.ReadSeekCloser, time.Time, error) {
	if e := l.check(p); e != nil {
		return nil, time.Time{}, e
	}
	f, e := l.root.Open(p)
	if e != nil {
		return nil, time.Time{}, e
	}
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, time.Time{}, fileutil.ErrInvalidPath
	}
	return f, st.ModTime(), nil
}
func (d *remoteDisk) openFile(ctx context.Context, p string) (io.ReadSeekCloser, time.Time, error) {
	st, e := d.stat(ctx, p)
	if e != nil {
		return nil, time.Time{}, e
	}
	if st.IsDir || st.Size < 0 {
		return nil, time.Time{}, fileutil.ErrInvalidPath
	}
	return &remoteReader{ctx: ctx, disk: d, path: p, size: st.Size}, st.ModTime, nil
}

func (d *remoteDisk) upload(ctx context.Context, p string, size int64, src io.Reader) (string, error) {
	tmp := ".tgx/tmp/upload-" + nonce()
	err := d.put(ctx, tmp, size, func(_ context.Context, out io.Writer) error { _, e := io.Copy(out, src); return e })
	if err != nil {
		d.cleanupTemp(tmp)
		return "", err
	}
	dest, e := d.commit(ctx, tmp, p, size, nil)
	if e != nil {
		d.cleanupTemp(tmp)
	}
	return dest, e
}

func (a *App) driver(id string) (storageBackend, func(), error) {
	if id == "" {
		return localFiles{a}, func() {}, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	d := a.remotes[id]
	if d == nil {
		return nil, nil, errors.New("存储不可用")
	}
	d.active++
	return d, func() { a.mu.Lock(); d.active--; a.mu.Unlock() }, nil
}

func (a *App) filesHandler(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		id, p := q.Get("store"), q.Get("path")
		if p == "" {
			p = "."
		}
		if !fileutil.ValidPath(p) || p == "." && action != "list" {
			reject(w, fileutil.ErrInvalidPath)
			return
		}
		d, release, e := a.driver(id)
		if e != nil {
			reject(w, e)
			return
		}
		defer release()
		timeout := 60 * time.Second
		if action != "list" {
			timeout = 6 * time.Hour
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		switch action {
		case "list":
			entries, more, err := d.list(ctx, p, q.Get("q"))
			if err != nil {
				reject(w, err)
				return
			}
			reply(w, M{"entries": entries, "truncated": more})
		case "content":
			src, mod, err := d.openFile(ctx, p)
			if err != nil {
				reject(w, err)
				return
			}
			defer src.Close()
			contentHeaders(w, r, p)
			http.ServeContent(w, r, path.Base(p), mod, src)
		case "upload":
			dest, err := d.upload(ctx, p, r.ContentLength, r.Body)
			if err != nil {
				reject(w, err)
				return
			}
			a.log("上传 %s %s", id, dest)
			reply(w, dest)
		}
	}
}

func (d *remoteDisk) cleanupTemp(tmp string) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	d.remove(ctx, tmp, false)
}

func (d *remoteDisk) commit(ctx context.Context, tmp, p string, size int64, prepare func(string) error) (string, error) {
	st, e := d.stat(ctx, tmp)
	if e != nil {
		return "", e
	}
	if st.IsDir || st.Size != size {
		return "", errors.New("远程上传大小不符")
	}
	d.writes.Lock()
	defer d.writes.Unlock()
	dest, e := d.freeName(ctx, p, false)
	if e != nil {
		return "", e
	}
	if prepare != nil {
		if e = prepare(dest); e != nil {
			return "", e
		}
	}
	if e = d.move(ctx, tmp, dest); e != nil {
		return "", e
	}
	st, e = d.stat(ctx, dest)
	if e != nil {
		return "", e
	}
	if st.Size != size {
		return "", errors.New("远程提交校验失败")
	}
	return dest, nil
}

func (a *App) fileAction(ctx context.Context, id string, op operation) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	p := op.Path
	if !fileutil.ValidPath(p) || p == "." {
		return fileutil.ErrInvalidPath
	}
	trash := op.Action == "restore" || op.Action == "purge"
	var orig string
	if trash {
		if path.Base(p) != p {
			return fileutil.ErrInvalidPath
		}
		if e := a.db.QueryRowContext(ctx, "SELECT store,path FROM trash WHERE id=?", p).Scan(&id, &orig); e != nil {
			return e
		}
	}
	d, release, e := a.driver(id)
	if e != nil {
		return e
	}
	defer release()
	local := id == ""
	if local {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.files.Lock()
		defer a.files.Unlock()
		if trash {
			if e := a.check(orig); e != nil {
				return e
			}
		} else {
			if e := a.check(p); e != nil {
				return e
			}
			if op.Action == "move" {
				if e := a.check(op.To); e != nil {
					return e
				}
			}
			for _, store := range a.cfg.Stores {
				if !store.Remote() && (store.Path == p || strings.HasPrefix(store.Path, p+"/")) {
					return errors.New("该目录关联存储，请先解除配置")
				}
			}
		}
	} else {
		rd := d.(*remoteDisk)
		rd.writes.Lock()
		defer rd.writes.Unlock()
	}
	if trash {
		if !fileutil.ValidPath(orig) || orig == "." {
			return fileutil.ErrInvalidPath
		}
		src := ".tgx/trash/" + p
		if op.Action == "restore" {
			if e := d.mkdir(ctx, path.Dir(orig)); e != nil {
				return e
			}
			if e := d.move(ctx, src, orig); e != nil {
				return e
			}
		} else {
			st, e := d.stat(ctx, src)
			if e != nil {
				return e
			}
			if e = d.remove(ctx, src, st.IsDir); e != nil {
				return e
			}
		}
		_, e := a.db.Exec("DELETE FROM trash WHERE id=? AND store=?", p, id)
		return e
	}
	if !local {
		a.mu.Lock()
	}
	busy := false
	for _, j := range a.jobs {
		if !j.done() && (local && !j.Target.Remote() || j.Target.ID == id) && (j.Dir == p || strings.HasPrefix(j.Dir, p+"/")) {
			busy = true
			break
		}
	}
	if !local {
		a.mu.Unlock()
	}
	if busy {
		return errors.New("任务正在使用该目录")
	}
	switch op.Action {
	case "mkdir":
		return d.mkdir(ctx, p)
	case "move":
		if !fileutil.ValidPath(op.To) || op.To == "." || strings.HasPrefix(op.To, p+"/") {
			return fileutil.ErrInvalidPath
		}
		if e := d.move(ctx, p, op.To); e != nil {
			return e
		}
		if !local {
			a.mu.Lock()
			defer a.mu.Unlock()
		}
		return a.updatePaths(id, p, op.To)
	case "trash":
		key := nonce()
		if _, e := a.db.Exec("INSERT INTO trash(id,path,removed,store) VALUES(?,?,?,?)", key, p, now(), id); e != nil {
			return e
		}
		if err := d.move(ctx, p, ".tgx/trash/"+key); err != nil {
			// 超时可能发生在远端已执行移动之后。只能在确认目标不存在时删除记录。
			if _, e := d.stat(ctx, ".tgx/trash/"+key); os.IsNotExist(e) {
				a.db.Exec("DELETE FROM trash WHERE id=?", key)
			}
			return err
		}
		return nil
	}
	return fileutil.ErrInvalidPath
}

func (a *App) updatePaths(store, from, to string) error {
	for _, j := range a.jobs {
		if store == "" && j.Target.Remote() || store != "" && j.Target.ID != store {
			continue
		}
		changed := false
		if j.Dir == from || strings.HasPrefix(j.Dir, from+"/") {
			j.Dir = to + strings.TrimPrefix(j.Dir, from)
			changed = true
		}
		for i, it := range j.Items {
			if it.Path == from || strings.HasPrefix(it.Path, from+"/") {
				j.Items[i].Path = to + strings.TrimPrefix(it.Path, from)
				changed = true
			}
		}
		if changed {
			if err := a.persist(j); err != nil {
				return err
			}
		}
	}
	return nil
}

type emptyStatus struct {
	Running                bool
	Total, Success, Failed int
}

func (a *App) emptyRoutes(p chi.Router) {
	p.Get("/trash/empty", func(w http.ResponseWriter, r *http.Request) { a.mu.Lock(); s := a.empty; a.mu.Unlock(); reply(w, s) })
	p.Post("/trash/empty", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ IDs []string }
		if !read(w, r, &in) {
			return
		}
		if len(in.IDs) == 0 {
			reject(w, errors.New("没有可清空的记录"))
			return
		}
		unique := map[string]bool{}
		for _, id := range in.IDs {
			if unique[id] || len(id) != 48 || !fileutil.ValidPath(id) || path.Base(id) != id {
				reject(w, fileutil.ErrInvalidPath)
				return
			}
			unique[id] = true
		}
		a.mu.Lock()
		if a.empty.Running {
			a.mu.Unlock()
			reject(w, errors.New("清空任务正在运行"))
			return
		}
		s := emptyStatus{Running: true, Total: len(unique)}
		a.empty = s
		a.mu.Unlock()
		// 只处理确认弹窗中的 ID 快照。离线端一次失败后暂缓本批次后续请求。
		a.wg.Go(func() {
			failed := map[string]bool{}
			for _, key := range in.IDs {
				var id string
				err := a.db.QueryRow("SELECT store FROM trash WHERE id=?", key).Scan(&id)
				if err == nil {
					if failed[id] {
						err = errors.New("本批次存储不可用")
					} else {
						err = a.fileAction(a.lifecycle(), id, operation{Action: "purge", Path: key})
					}
				}
				a.mu.Lock()
				if err != nil {
					a.empty.Failed++
					if id != "" && !os.IsNotExist(err) {
						failed[id] = true
					}
				} else {
					a.empty.Success++
				}
				a.mu.Unlock()
			}
			a.mu.Lock()
			a.empty.Running = false
			result := a.empty
			a.mu.Unlock()
			a.log("清空回收站 · 成功 %d · 失败 %d", result.Success, result.Failed)
		})
		reply(w, s)
	})
}

func (a *App) lifecycle() context.Context {
	if a.ctx != nil {
		return a.ctx
	}
	return context.Background()
}
