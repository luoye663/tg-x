package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"
	"golang.org/x/sys/unix"
)

var invalid = errors.New("路径无效，禁止访问链接、特殊文件和内部目录")
var noSpace = errors.New("磁盘可用空间不足")

type localStorage struct{ root *os.Root }

func validPath(p string) bool {
	return fs.ValidPath(p) && !strings.ContainsAny(p, "\\\x00") && !strings.Contains("/"+strings.ToLower(p)+"/", "/.tgx/") && !strings.ContainsAny(p, "\r\n")
}

// os.Root 限制根目录，额外逐层拒绝符号链接，防止借用其他授权目录。
func (a localStorage) check(p string) error {
	if !validPath(p) {
		return invalid
	}
	cur := "."
	for _, part := range strings.Split(p, "/") {
		cur = path.Join(cur, part)
		info, e := a.root.Lstat(cur)
		if e != nil {
			if os.IsNotExist(e) {
				return nil
			}
			return e
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return invalid
		}
	}
	return nil
}

func (a localStorage) probe(p string) error {
	if e := a.check(p); e != nil {
		return e
	}
	if e := a.root.MkdirAll(p, 0750); e != nil {
		return e
	}
	f := path.Join(p, ".probe-"+nonce())
	h, e := a.root.OpenFile(f, os.O_WRONLY|os.O_EXCL|os.O_CREATE, 0600)
	if e != nil {
		return e
	}
	if err := h.Close(); err != nil {
		return err
	}
	// 提交依赖同卷硬链接，配置阶段即发现跨挂载点和不支持硬链接的文件系统。
	defer a.root.Remove(f)
	tmp := ".tgx/tmp/probe-" + nonce()
	if err := a.root.Link(f, tmp); err != nil {
		return fmt.Errorf("存储目录必须与临时目录位于同一支持硬链接的文件系统: %w", err)
	}
	return a.root.Remove(tmp)
}

func (a localStorage) disk() (int64, int64) {
	var st syscall.Statfs_t
	if syscall.Statfs(a.root.Name(), &st) != nil {
		return 0, 0
	}
	return int64(st.Blocks) * st.Bsize, int64(st.Bavail) * st.Bsize
}

func filename(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune("/\\:*?\"<>|", r) {
			return '_'
		}
		return r
	}, s)
	s = strings.Trim(s, ". ")
	if s == "" {
		return "file"
	}
	if len(s) > 210 {
		ext := path.Ext(s)
		if len(ext) > 24 {
			ext = ""
		}
		s = shorten(strings.TrimSuffix(s, ext), 210-len(ext)) + ext
	}
	return s
}

// 用硬链接原子发布，外部程序同时写入同名文件也不会被覆盖。
func (a localStorage) publish(tmp, dir, name string, prepare func(string) error) (string, error) {
	if e := a.check(dir); e != nil {
		return "", e
	}
	name = filename(name)
	ext := path.Ext(name)
	for i := 0; i < 10000; i++ {
		dest := path.Join(dir, name)
		if i > 0 {
			dest = path.Join(dir, fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), i, ext))
		}
		if prepare != nil {
			if err := prepare(dest); err != nil {
				return "", err
			}
		}
		e := a.root.Link(tmp, dest)
		if os.IsExist(e) {
			continue
		}
		if e != nil {
			return "", e
		}
		return dest, nil
	}
	return "", errors.New("同名文件过多")
}

type entry struct {
	Name, Path string
	Dir        bool
	Size, At   int64
}

func (a localFiles) list(ctx context.Context, p, query string) ([]entry, bool, error) {
	if e := a.check(p); e != nil {
		return nil, false, e
	}
	search := strings.ToLower(query)
	out := []entry{}
	truncated := false
	e := fs.WalkDir(a.root.FS(), p, func(s string, d fs.DirEntry, e error) error {
		if ctx.Err() != nil {
			return fs.SkipAll
		}
		if s == p {
			return e
		}
		if e != nil {
			return nil
		}
		if d.Name() == ".tgx" || d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if strings.Contains(strings.ToLower(d.Name()), search) {
			info, err := d.Info()
			if err == nil && (info.Mode().IsRegular() || info.IsDir()) {
				out = append(out, entry{info.Name(), s, info.IsDir(), info.Size(), info.ModTime().Unix()})
			}
			if len(out) >= 10000 {
				truncated = true
				return fs.SkipAll
			}
		}
		if search == "" && d.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
	return out, truncated, e
}

func (a localFiles) upload(ctx context.Context, p string, length int64, body io.Reader) (string, error) {
	a.mu.Lock()
	reserve := int64(a.cfg.ReserveMB) << 20
	a.mu.Unlock()
	_, free := a.disk()
	if free < reserve || length > free-reserve {
		return "", noSpace
	}
	tmp := ".tgx/tmp/" + nonce()
	out, e := a.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0640)
	if e != nil {
		return "", e
	}
	defer a.root.Remove(tmp)
	var n int64
	for {
		_, free = a.disk()
		if free <= reserve {
			e = noSpace
			break
		}
		written, err := io.CopyN(out, body, min(4<<20, free-reserve))
		n += written
		if err == io.EOF {
			break
		}
		if err != nil {
			e = err
			break
		}
		if length >= 0 && n == length {
			break
		}
	}
	if e == nil {
		e = out.Sync()
	}
	ce := out.Close()
	if e != nil || ce != nil || length >= 0 && n != length {
		return "", errors.New("上传不完整或空间不足")
	}
	a.files.Lock()
	defer a.files.Unlock()
	dest, e := a.publish(tmp, path.Dir(p), path.Base(p), nil)
	if e != nil {
		return "", e
	}
	return dest, nil
}

// 目标目录还可能由 NAS 上的其他程序写入，检查和重命名必须在内核中一次完成。
func (a *App) moveExclusive(from, to string) error {
	src, e := a.root.Open(path.Dir(from))
	if e != nil {
		return e
	}
	defer src.Close()
	dst, e := a.root.Open(path.Dir(to))
	if e != nil {
		return e
	}
	defer dst.Close()
	return unix.Renameat2(int(src.Fd()), path.Base(from), int(dst.Fd()), path.Base(to), unix.RENAME_NOREPLACE)
}

type operation struct{ Action, Path, To string }

func (a *App) cleanup(ctx context.Context) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		rows, e := a.db.Query("SELECT id FROM trash WHERE removed<?", now()-7*86400)
		if e == nil {
			var ids []string
			for rows.Next() {
				var id string
				rows.Scan(&id)
				ids = append(ids, id)
			}
			rows.Close()
			for _, id := range ids {
				if e := a.fileAction(ctx, "", operation{Action: "purge", Path: id}); e != nil {
					a.log("清理失败 %v", e)
				}
			}
		}
		a.db.Exec("DELETE FROM logs WHERE id < (SELECT MAX(id)-5000 FROM logs)")
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (a *App) fileRoutes(p chi.Router) {
	a.emptyRoutes(p)
	p.Get("/files", a.filesHandler("list"))
	p.Get("/files/content", a.filesHandler("content"))
	p.Head("/files/content", a.filesHandler("content"))
	p.Post("/files/upload", a.filesHandler("upload"))
	p.Post("/files", func(w http.ResponseWriter, r *http.Request) {
		var op operation
		if !read(w, r, &op) {
			return
		}
		if e := a.fileAction(r.Context(), r.URL.Query().Get("store"), op); e != nil {
			reject(w, e)
			return
		}
		a.log("文件操作 %s %s %s", op.Action, op.Path, op.To)
		reply(w, true)
	})
	p.Get("/trash", func(w http.ResponseWriter, r *http.Request) {
		rows, e := a.db.Query("SELECT id,path,removed,store FROM trash ORDER BY removed DESC")
		if e != nil {
			reject(w, e)
			return
		}
		defer rows.Close()
		out := []M{}
		for rows.Next() {
			var id, p, store string
			var at int64
			rows.Scan(&id, &p, &at, &store)
			out = append(out, M{"id": id, "path": p, "at": at, "store": store})
		}
		reply(w, out)
	})
}

func contentHeaders(w http.ResponseWriter, r *http.Request, p string) {
	typ := mime.TypeByExtension(strings.ToLower(path.Ext(p)))
	mode := "attachment"
	if r.URL.Query().Has("preview") {
		if strings.HasPrefix(typ, "text/") || typ == "application/json" || typ == "" {
			typ = "text/plain; charset=utf-8"
			mode = "inline"
		}
		if (strings.HasPrefix(typ, "image/") && typ != "image/svg+xml") || strings.HasPrefix(typ, "video/") || strings.HasPrefix(typ, "audio/") {
			mode = "inline"
		}
	}
	if typ == "" {
		typ = "application/octet-stream"
	}
	w.Header().Set("Content-Type", typ)
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Content-Disposition", mime.FormatMediaType(mode, map[string]string{"filename": path.Base(p)}))
}
