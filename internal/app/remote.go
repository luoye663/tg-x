package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tg-x/internal/config"
	"tg-x/internal/fileutil"
)

type remoteDisk struct {
	last       atomic.Int64
	active     int
	spec       config.Storage
	pass, work string
	slots      chan struct{}
	// 串行化同一存储的最终命名、移动与回收操作，网络等待不占用应用全局锁。
	writes sync.Mutex
}

func (a *App) newRemote(s config.Storage, pass string) *remoteDisk {
	return &remoteDisk{spec: s, pass: pass, slots: a.remoteSlots, work: filepath.Join(a.data, "remote-work")}
}

func (d *remoteDisk) config() string {
	s := d.spec
	var b strings.Builder
	fmt.Fprintf(&b, "[target]\ntype = %s\nuser = %s\npass = %s\n", s.Type, s.User, d.pass)
	if s.Type == "webdav" {
		fmt.Fprintf(&b, "url = %s\nvendor = other\n", s.URL)
	} else {
		fmt.Fprintf(&b, "host = %s\nport = %d\n", s.Host, s.Port)
		if s.Type == "smb" && s.Domain != "" {
			fmt.Fprintf(&b, "domain = %s\n", s.Domain)
		}
		if s.Type == "ftp" {
			fmt.Fprintf(&b, "tls = %t\nexplicit_tls = %t\n", s.TLS == "implicit", s.TLS == "explicit")
		}
	}
	return b.String()
}
func (d *remoteDisk) name(p string) string {
	prefix := ""
	if d.spec.Type == "smb" {
		prefix = d.spec.Share
	}
	full := path.Join(prefix, d.spec.Root, p)
	if full == "." {
		full = ""
	}
	return "target:" + full
}

// Rclone 只接收固定命令和受限相对路径，连接凭证仅写入独立的 0600 配置文件。
func (d *remoteDisk) run(ctx context.Context, stdin *os.File, out io.Writer, args ...string) error {
	if stdin != nil {
		defer stdin.Close()
	}
	select {
	case d.slots <- struct{}{}:
		defer func() { <-d.slots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	f, e := os.CreateTemp(d.work, "rclone-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	_, e = io.WriteString(f, d.config())
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	flags := []string{"--config", f.Name(), "--retries", "1", "--low-level-retries", "1", "--contimeout", "8s", "--timeout", "45s", "--transfers", "1", "--checkers", "2", "--log-level", "ERROR"}
	cmd := command(ctx, "rclone", append(flags, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + d.work, "LANG=C.UTF-8"}
	cmd.Stdin = stdin
	cmd.Stdout = out
	var diag bytes.Buffer
	cmd.Stderr = &diag
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && (exit.ExitCode() == 3 || exit.ExitCode() == 4) {
			return os.ErrNotExist
		}
		d.last.Store(-now())
		lower := strings.ToLower(diag.String())
		switch {
		case errors.Is(err, exec.ErrNotFound):
			return errors.New("未安装 Rclone")
		case strings.Contains(lower, "denied") || strings.Contains(lower, "401") || strings.Contains(lower, "authentication") || strings.Contains(lower, "login"):
			return errors.New("远程认证失败或权限不足")
		case strings.Contains(lower, "certificate"):
			return errors.New("远端 TLS 证书无效")
		case strings.Contains(lower, "space") || strings.Contains(lower, "quota"):
			return errors.New("远程空间不足")
		default:
			return fmt.Errorf("远程 %s 失败，请检查连接及权限", args[0])
		}
	}
	d.last.Store(now())
	return nil
}

type fileInfo struct {
	Path, Name string
	Size       int64
	ModTime    time.Time
	IsDir      bool
}

func (d *remoteDisk) stat(ctx context.Context, p string) (fileInfo, error) {
	var out bytes.Buffer
	var st fileInfo
	err := d.run(ctx, nil, &out, "lsjson", "--stat", d.name(p))
	if err != nil {
		return st, err
	}
	err = json.Unmarshal(out.Bytes(), &st)
	return st, err
}
func (d *remoteDisk) mkdir(ctx context.Context, p string) error {
	return d.run(ctx, nil, nil, "mkdir", d.name(p))
}
func (d *remoteDisk) remove(ctx context.Context, p string, dir bool) error {
	op := "deletefile"
	if dir {
		op = "purge"
	}
	return d.run(ctx, nil, nil, op, d.name(p))
}
func (d *remoteDisk) move(ctx context.Context, src, dest string) error {
	if _, e := d.stat(ctx, dest); !os.IsNotExist(e) {
		if e != nil {
			return e
		}
		return os.ErrExist
	}
	if err := d.run(ctx, nil, nil, "moveto", d.name(src), d.name(dest), "--ignore-existing"); err != nil {
		return err
	}
	if _, e := d.stat(ctx, src); !os.IsNotExist(e) {
		if e != nil {
			return e
		}
		return errors.New("移动未完成，源文件已保留")
	}
	_, e := d.stat(ctx, dest)
	return e
}
func (d *remoteDisk) freeName(ctx context.Context, p string, folder bool) (string, error) {
	ext := path.Ext(p)
	if folder {
		ext = ""
	}
	for n := 0; n < 10000; n++ {
		dest := p
		if n > 0 {
			dest = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(p, ext), n, ext)
		}
		if _, e := d.stat(ctx, dest); os.IsNotExist(e) {
			return dest, nil
		} else if e != nil {
			return "", e
		}
	}
	return "", errors.New("远程同名文件过多")
}
func (d *remoteDisk) probe(ctx context.Context) error {
	if e := d.mkdir(ctx, "."); e != nil {
		return fmt.Errorf("连接或创建根目录失败: %w", e)
	}
	if e := d.run(ctx, nil, io.Discard, "lsf", d.name("."), "--max-depth", "1"); e != nil {
		return fmt.Errorf("读取目录失败: %w", e)
	}
	for _, p := range []string{".tgx/tmp", ".tgx/trash"} {
		if err := d.mkdir(ctx, p); err != nil {
			return err
		}
	}
	p := ".tgx/tmp/probe-" + nonce()
	defer func() {
		if ctx.Err() == nil {
			return
		}
		clean, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		d.remove(clean, p, false)
		d.remove(clean, p+"-moved", false)
	}()
	if e := d.put(ctx, p, 3, func(_ context.Context, w io.Writer) error { _, err := io.WriteString(w, "tgx"); return err }); e != nil {
		d.remove(ctx, p, false)
		return fmt.Errorf("写入检测失败: %w", e)
	}
	if e := d.move(ctx, p, p+"-moved"); e != nil {
		d.remove(ctx, p, false)
		d.remove(ctx, p+"-moved", false)
		return fmt.Errorf("重命名检测失败: %w", e)
	}
	if e := d.remove(ctx, p+"-moved", false); e != nil {
		return fmt.Errorf("删除检测失败: %w", e)
	}
	return nil
}

type producer func(context.Context, io.Writer) error

func (d *remoteDisk) put(ctx context.Context, p string, size int64, produce producer) error {
	if size < 0 {
		return errors.New("上传需要明确的文件大小")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// 使用操作系统管道直接接入子进程 stdin，背压限制内存，远端退出时写端收到 EPIPE。
	r, w, e := os.Pipe()
	if e != nil {
		return e
	}
	done := make(chan error, 1)
	go func() {
		err := d.run(ctx, r, nil, "rcat", d.name(p), "--size", strconv.FormatInt(size, 10))
		done <- err
		if err != nil {
			cancel()
		}
	}()
	err := produce(ctx, w)
	w.Close()
	if err != nil {
		cancel()
	}
	uploadErr := <-done
	if uploadErr != nil && !errors.Is(uploadErr, context.Canceled) {
		return uploadErr
	}
	if err != nil {
		return err
	}
	return uploadErr
}

func (d *remoteDisk) list(ctx context.Context, p, query string) ([]entry, bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	args := []string{"lsjson", d.name(p), "--exclude", "/.tgx/**"}
	if query != "" {
		args = append(args, "--recursive")
	}
	r, w := io.Pipe()
	defer r.Close()
	go func() { w.CloseWithError(d.run(ctx, nil, w, args...)) }()
	decoder := json.NewDecoder(r)
	if _, err := decoder.Token(); err != nil {
		return nil, false, err
	}
	out := []entry{}
	for decoder.More() {
		var f fileInfo
		if err := decoder.Decode(&f); err != nil {
			return nil, false, err
		}
		if !fileutil.ValidPath(f.Path) || f.Path == "." || !strings.Contains(strings.ToLower(f.Name), strings.ToLower(query)) {
			continue
		}
		out = append(out, entry{f.Name, path.Join(p, f.Path), f.IsDir, f.Size, f.ModTime.Unix()})
		if len(out) >= 10000 {
			return out, true, nil
		}
	}
	if _, err := decoder.Token(); err != nil {
		return nil, false, err
	}
	_, err := io.Copy(io.Discard, r)
	return out, false, err
}

// ServeContent 会先定位到末尾再回到目标区间。第一次 Read 才启动进程，HEAD 不传输媒体。
type remoteReader struct {
	ctx       context.Context
	disk      *remoteDisk
	path      string
	size, pos int64
	stream    *io.PipeReader
	stop      context.CancelFunc
}

func (r *remoteReader) Close() error {
	if r.stream != nil {
		r.stop()
		r.stream.Close()
		r.stream = nil
	}
	return nil
}
func (r *remoteReader) Seek(n int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		n += r.pos
	case io.SeekEnd:
		n += r.size
	case io.SeekStart:
	default:
		return 0, fileutil.ErrInvalidPath
	}
	if n < 0 {
		return 0, fileutil.ErrInvalidPath
	}
	r.Close()
	r.pos = n
	return n, nil
}
func (r *remoteReader) Read(b []byte) (int, error) {
	if r.pos >= r.size {
		return 0, io.EOF
	}
	if r.stream == nil {
		ctx, stop := context.WithCancel(r.ctx)
		r.stop = stop
		pipe, w := io.Pipe()
		r.stream = pipe
		offset := strconv.FormatInt(r.pos, 10)
		go func() { w.CloseWithError(r.disk.run(ctx, nil, w, "cat", r.disk.name(r.path), "--offset", offset)) }()
	}
	n, e := r.stream.Read(b)
	r.pos += int64(n)
	return n, e
}
