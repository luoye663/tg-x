package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/net/webdav"

	"tg-x/internal/config"
	"tg-x/internal/transfer"
)

// 在来源数据尚未生成完时检查 WebDAV 已实际收到文件内容，防止退化成整文件缓冲。
func TestLargeWebDAVStream(t *testing.T) {
	if os.Getenv("TGX_STREAM_TEST") != "1" {
		t.Skip("需安装 rclone，并为隔离的 WebDAV 服务预留 512 MiB")
	}
	root := t.TempDir()
	srv := httptest.NewServer(&webdav.Handler{FileSystem: webdav.Dir(root), LockSystem: webdav.NewMemLS()})
	defer srv.Close()
	a := testApp(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	in := storageInput{Storage: config.Storage{Name: "test", Type: "webdav", URL: srv.URL + "/"}}
	spec, d, err := a.testStorage(ctx, in)
	must(t, err)
	must(t, a.mutateStorage("", in, spec, d, false))
	c := a.cfg
	c.Users = []config.User{{ID: 1, Default: spec.Name, Allowed: []string{spec.Name}}}
	must(t, a.configure(c))
	const size int64 = 512 << 20
	id, err := a.create(1, "", []transfer.Item{{Name: "stream.bin", Size: size, Message: 123, Key: "doc:123"}}, false)
	must(t, err)
	j := a.jobs[id]
	a.bridge = &Bot{out: make(chan notice, 8), stream: func(ctx context.Context, _ int64, _ transfer.Item, w io.Writer) error {
		chunk := make([]byte, 64<<10)
		for sent := int64(0); sent < size; sent += int64(len(chunk)) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if sent == 8<<20 {
				deadline := time.Now().Add(5 * time.Second)
				for {
					var received int64
					err := filepath.WalkDir(root, func(p string, d os.DirEntry, e error) error {
						if e != nil {
							return e
						}
						if !d.IsDir() {
							st, e := d.Info()
							if e != nil {
								return e
							}
							received += st.Size()
						}
						return nil
					})
					if err != nil {
						return err
					}
					if received > 0 {
						t.Logf("生成 8 MiB 时，远端已写入 %d 字节", received)
						break
					}
					if time.Now().After(deadline) {
						return errors.New("远端尚未收到流式数据")
					}
					time.Sleep(20 * time.Millisecond)
				}
			}
			if sent%(8<<20) == 0 {
				entries, e := fsEntries(a.root, workdir(id))
				if e != nil {
					return e
				}
				if len(entries) != 0 {
					return fmt.Errorf("出现本地暂存文件 %s", entries[0].Name())
				}
			}
			chunk[0] = byte(sent >> 16)
			if _, e := w.Write(chunk); e != nil {
				return e
			}
		}
		return nil
	}}
	must(t, a.download(ctx, j, c))
	f, e := os.Open(filepath.Join(root, j.Items[0].Path))
	must(t, e)
	defer f.Close()
	st, e := f.Stat()
	must(t, e)
	if st.Size() != size {
		t.Fatal(st.Size())
	}
	for _, offset := range []int64{0, 199 << 16, size - 65536} {
		var b [1]byte
		_, err := f.ReadAt(b[:], offset)
		must(t, err)
		if b[0] != byte(offset>>16) {
			t.Fatalf("分块错位 %d", offset)
		}
	}
}
