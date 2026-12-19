package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"strconv"
	"strings"
	"testing"
	"time"

	"tg-x/internal/config"
	"tg-x/internal/transfer"
)

func TestRemoteProtocols(t *testing.T) {
	if os.Getenv("TGX_REMOTE_TEST") != "1" {
		t.Skip("需要隔离的 SMB、WebDAV 和 FTP 测试服务")
	}
	port, _ := strconv.Atoi(os.Getenv("TGX_TEST_SMB_PORT"))
	for _, s := range []config.Storage{
		{Type: "webdav", URL: "http://127.0.0.1:29178/"},
		{Type: "ftp", Host: "127.0.0.1", Port: 29179},
		{Type: "smb", Host: "127.0.0.1", Share: "media", Port: port},
	} {
		t.Run(s.Type, func(t *testing.T) {
			a := testApp(t)
			s.Name = s.Type
			s.User = "tester"
			s.Root = "tgx-" + nonce()[:10]
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			in := storageInput{Storage: s, Password: "Demo12345"}
			st, d, e := a.testStorage(ctx, in)
			must(t, e)
			must(t, a.mutateStorage("", in, st, d, false))
			id := a.cfg.Stores[0].ID
			r := a.remote(id)
			p := "测试目录"
			must(t, a.fileAction(ctx, id, operation{Action: "mkdir", Path: p}))
			w := httptest.NewRecorder()
			req := httptest.NewRequest("POST", "/files/upload?store="+id+"&path="+p+"/file.txt", strings.NewReader("hello world"))
			a.filesHandler("upload")(w, req)
			if w.Code != 200 {
				t.Fatal(w.Body.String())
			}
			l, _, err := r.list(ctx, ".", "file.txt")
			must(t, err)
			if len(l) != 1 || l[0].Size != 11 {
				t.Fatal(l)
			}
			w = httptest.NewRecorder()
			req = httptest.NewRequest("GET", "/files/content?store="+id+"&path="+p+"/file.txt", nil)
			req.Header.Set("Range", "bytes=1-3")
			a.filesHandler("content")(w, req)
			if w.Code != http.StatusPartialContent || w.Body.String() != "ell" {
				t.Fatal(w.Code, w.Body.String())
			}
			dest := path.Join(p, "new.txt")
			must(t, a.fileAction(ctx, id, operation{Action: "move", Path: l[0].Path, To: dest}))
			must(t, a.fileAction(ctx, id, operation{Action: "trash", Path: dest}))
			var key string
			must(t, a.db.QueryRow("SELECT id FROM trash WHERE store=?", id).Scan(&key))
			must(t, a.fileAction(ctx, "", operation{Action: "restore", Path: key}))
			must(t, a.fileAction(ctx, id, operation{Action: "trash", Path: p}))
			must(t, a.db.QueryRow("SELECT id FROM trash WHERE store=?", id).Scan(&key))
			must(t, a.fileAction(ctx, "", operation{Action: "purge", Path: key}))
			c := a.cfg
			c.Users = []config.User{{ID: 1, Allowed: []string{s.Name}, Default: s.Name}}
			must(t, a.configure(c))
			testStream(t, a, r)
			secret := encode(a.snapshot())
			if strings.Contains(secret, in.Password) || strings.Contains(secret, r.pass) {
				t.Fatal("credential exposed in snapshot")
			}
			reopened, err := openApp(a.data, a.root.Name())
			must(t, err)
			defer reopened.close()
			recovered := reopened.remote(id)
			if recovered == nil || recovered.pass != r.pass {
				t.Fatal("credential recovery failed")
			}
			bad := s
			bad.ID = id
			bad.Root = "changed"
			if _, _, err = a.testStorage(ctx, storageInput{Storage: bad}); err == nil {
				t.Fatal("credential reused on changed location")
			}
			if s.Type == "webdav" && os.Getenv("TGX_LIVE_X") == "1" {
				jid, err := a.create(1, "https://x.com/i/status/1623274856664948736", nil, false)
				must(t, err)
				must(t, a.download(ctx, a.jobs[jid], a.cfg))
				items := a.jobs[jid].Items
				if len(items) != 3 {
					t.Fatal("missing X media")
				}
				for _, it := range items {
					st, e := recovered.stat(ctx, it.Path)
					must(t, e)
					if st.Size != it.Size || st.Size <= 0 {
						t.Fatal(it.Path)
					}
				}
			}
		})
	}
}

func testStream(t *testing.T, a *App, d *remoteDisk) {
	const size = 3 << 20
	a.bridge = &Bot{out: make(chan notice, 10), stream: func(ctx context.Context, user int64, it transfer.Item, out io.Writer) error {
		chunk := make([]byte, 64<<10)
		for range size / len(chunk) {
			if _, e := out.Write(chunk); e != nil {
				return e
			}
		}
		return nil
	}}
	items := []transfer.Item{{Message: 1, Name: "clip.mp4", Key: "doc:1", Size: size}, {Message: 2, Name: "clip.mp4", Key: "doc:2", Size: size}}
	id, err := a.create(1, "", items, false)
	must(t, err)
	j := a.jobs[id]
	must(t, a.download(t.Context(), j, a.cfg))
	if j.Dir == "." || j.Items[0].Path == j.Items[1].Path {
		t.Fatal(j)
	}
	if entries, _ := fsEntries(a.root, workdir(id)); len(entries) != 0 {
		t.Fatal("unexpected staging")
	}
	j.State = "completed"
	must(t, a.persist(j))
	original := a.bridge.stream
	a.bridge.stream = func(_ context.Context, _ int64, _ transfer.Item, out io.Writer) error {
		_, _ = out.Write([]byte("partial"))
		return errors.New("网络中断")
	}
	interrupted, e := a.create(1, "", []transfer.Item{{Name: "interrupted.mp4", Key: "doc:broken", Size: size}}, false)
	must(t, e)
	failed := a.jobs[interrupted]
	if a.download(t.Context(), failed, a.cfg) == nil {
		t.Fatal("unexpected success")
	}
	if _, err := d.stat(t.Context(), "interrupted.mp4"); !os.IsNotExist(err) {
		t.Fatal("partial file published", err)
	}
	a.bridge.stream = original
	must(t, a.download(t.Context(), failed, a.cfg))
	failed.State = "completed"

	n, err := a.create(1, "", items, false)
	must(t, err)
	if !errors.Is(a.download(t.Context(), a.jobs[n], a.cfg), errDecision) {
		t.Fatal("remote duplicate missed")
	}
}
