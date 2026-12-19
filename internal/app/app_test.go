package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"tg-x/internal/config"
	"tg-x/internal/transfer"
)

func testApp(t *testing.T) *App {
	t.Helper()
	t.Setenv("TGX_SETUP_KEY", "setup")
	d := t.TempDir()
	a, e := openApp(filepath.Join(d, "data"), filepath.Join(d, "root"))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(a.close)
	return a
}

func settings(t *testing.T, a *App) {
	t.Helper()
	c := a.cfg
	c.Users = []config.User{{ID: 1, Name: "Amy", Default: "a", Allowed: []string{"a", "b"}}, {ID: 2, Name: "Bob", Default: "a", Allowed: []string{"a"}}}
	c.Stores = []config.Storage{{Name: "a", Path: "media/a"}, {Name: "b", Path: "b"}}
	c.ReserveMB = 0
	if e := a.configure(c); e != nil {
		t.Fatal(e)
	}
}

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

func TestLoginAndFiles(t *testing.T) {
	a := testApp(t)
	h := a.handler(nil)
	var cookie *http.Cookie
	request := func(method, url, body string, code int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1"+url, strings.NewReader(body))
		r.Header.Set("X-TGX", "1")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if strings.Contains(url, "preview") {
			r.Header.Set("Range", "bytes=1-3")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s %s got %d want %d %s", method, url, w.Code, code, w.Body.String())
		}
		return w
	}
	request("GET", "/files", "", 401)
	request("POST", "/auth/login", `{"Key":"wrong","Password":"correct-password"}`, 403)
	cookie = request("POST", "/auth/login", `{"Key":"setup","Password":"correct-password"}`, 200).Result().Cookies()[0]
	request("POST", "/files", `{"Action":"mkdir","Path":"media"}`, 200)
	must(t, a.root.WriteFile("media/outside.mp4", []byte("abcdefg"), 0600))
	if w := request("GET", "/files?q=outside", "", 200); !strings.Contains(w.Body.String(), "media/outside.mp4") {
		t.Fatal(w.Body)
	}
	w := request("GET", "/files/content?preview&path=media/outside.mp4", "", 206)
	if w.Body.String() != "bcd" {
		t.Fatal(w.Body)
	}
	request("POST", "/files/upload?path=media/outside.mp4", "second", 200)
	if b, e := a.root.ReadFile("media/outside (1).mp4"); e != nil || string(b) != "second" {
		t.Fatal(e, string(b))
	}
	request("POST", "/files", `{"Action":"move","Path":"media/outside.mp4","To":"media/outside (1).mp4"}`, 400)
	request("POST", "/files", `{"Action":"trash","Path":"media/outside.mp4"}`, 200)
	var trash []struct{ ID string }
	must(t, json.Unmarshal(request("GET", "/trash", "", 200).Body.Bytes(), &trash))
	op := operation{Action: "restore", Path: trash[0].ID}
	must(t, a.root.WriteFile("media/outside.mp4", []byte("conflict"), 0600))
	request("POST", "/files", encode(op), 400)
	must(t, a.root.Remove("media/outside.mp4"))
	request("POST", "/files", encode(op), 200)
	must(t, a.root.Symlink(".tgx", "secret"))
	must(t, a.root.Symlink("../data", "escape"))
	for _, p := range []string{"../data/tgx.db", "/etc/passwd", ".tgx/trash", "secret/trash", "escape/tgx.db"} {
		request("GET", "/files?path="+p, "", 400)
	}
	request("POST", "/auth/logout", "{}", 200)
	request("GET", "/state", "", 401)
}

func TestStorageAuthorizationSnapshotAndRotation(t *testing.T) {
	a := testApp(t)
	if _, e := a.create(1, "", []transfer.Item{{Name: "a"}}, false); e == nil {
		t.Fatal("missing storage")
	}
	settings(t, a)
	c := a.cfg
	c.Interval = 2
	if a.configure(c) == nil {
		t.Fatal("invalid interval")
	}
	if _, err := a.create(3, "", []transfer.Item{{Name: "a"}}, false); err == nil {
		t.Fatal("not authorized")
	}
	b := &Bot{out: make(chan notice, 20)}
	a.bridge = b
	first, e := a.create(1, "", []transfer.Item{{Name: "a"}}, false)
	must(t, e)
	a.message(b, event{User: 1, Text: fmt.Sprintf("/pick 2 %d", a.cfg.Version)})
	second, e := a.create(1, "", []transfer.Item{{Name: "b"}}, false)
	must(t, e)
	if a.jobs[first].Target.Name != "a" || a.jobs[second].Target.Name != "b" {
		t.Fatal("incorrect directory snapshot")
	}
	if e := a.action(first, 2, "cancel"); e == nil {
		t.Fatal("cross-user action allowed")
	}
	third, e := a.create(2, "", []transfer.Item{{Name: "c"}}, false)
	must(t, e)
	if a.pick().ID != first {
		t.Fatal("FIFO")
	}
	a.last = 1
	if a.pick().ID != third {
		t.Fatal("round robin")
	}
	c = a.cfg
	c.Users = c.Users[1:]
	must(t, a.configure(c))
	if !errors.Is(a.download(t.Context(), a.jobs[first], c), revoked) {
		t.Fatal("downloaded after revocation")
	}
}

func TestQueueRestart(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	id, e := a.create(1, "https://twitter.com/user/status/123?t=1", nil, false)
	must(t, e)
	j := a.jobs[id]
	j.State = "downloading"
	j.Items = []transfer.Item{{Name: "done", Path: "media/a/done"}, {Name: "not done"}}
	a.persist(j)
	b, e := openApp(a.data, a.root.Name())
	must(t, e)
	defer b.close()
	if j = b.pick(); j == nil || j.State != "queued" || j.Items[0].Path == "" || j.Target.Path != "media/a" {
		t.Fatal(j)
	}
	must(t, b.action(id, 1, "cancel"))
	if b.pick() != nil {
		t.Fatal("scheduled cancelled task")
	}
}

func TestAlbumWorker(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	b := &Bot{out: make(chan notice, 64)}
	calls := 0
	b.fetch = func(ctx context.Context, user int64, it transfer.Item, path string) error {
		calls++
		if err := a.root.WriteFile(path, []byte("123"), 0600); err != nil {
			return err
		}
		if calls == 1 {
			time.Sleep(1250 * time.Millisecond)
		}
		return a.root.WriteFile(path, []byte("123456"), 0600)
	}
	a.bridge = b
	a.message(b, event{User: 1, Items: []transfer.Item{{Message: 5, Key: "doc:123", Size: 6, Name: "a.txt"}, {Message: 6, Key: "doc:124", Size: 6, Name: "a.txt"}}})
	if len(a.jobs) != 1 {
		t.Fatal("not grouped")
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.wg.Go(func() { a.scheduler(ctx) })
	defer func() { cancel(); a.wg.Wait() }()

	timeout := time.After(8 * time.Second)
	var progressSeen bool
	for {
		select {
		case req := <-b.out:
			text := req.text
			if strings.Contains(text, "25.0%") {
				progressSeen = true
			}
			if req.id == 2 && strings.Contains(text, "等待选择") {
				must(t, a.action(req.id, 1, "skip"))
				continue
			}
			if req.id == 2 && strings.Contains(text, "已跳过") {
				if calls != 2 {
					t.Fatal("duplicate download")
				}
				return
			}
			if !strings.Contains(text, "下载完成") {
				continue
			}
			if !progressSeen {
				t.Fatal("missing byte progress")
			}
			if calls != 2 {
				t.Fatal("unexpected downloads", calls)
			}
			a.mu.Lock()
			dir := a.jobs[1].Dir
			a.mu.Unlock()
			if dir == "media/a" || dir == "" {
				t.Fatal("missing album folder")
			}
			if _, e := a.root.Stat(dir + "/a (1).txt"); e != nil {
				t.Fatal(e)
			}
			if req.id == 1 {
				_, e := a.create(1, "", []transfer.Item{{Message: 5, Key: "doc:123", Size: 6, Name: "a.txt"}}, false)
				must(t, e)
				continue
			}
			t.Fatal("unexpected completion", text)
		case <-timeout:
			t.Fatal("queue timed out")
		}
	}
}

func TestSpaceAndBrokenSymlink(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	must(t, os.Symlink("missing", filepath.Join(a.root.Name(), "broken")))
	if e := a.check("broken/file"); e == nil {
		t.Fatal("symlink accepted")
	}
	id, e := a.create(1, "", []transfer.Item{{Name: "large", Size: 1 << 60}}, false)
	must(t, e)
	if !errors.Is(a.download(t.Context(), a.jobs[id], a.cfg), noSpace) {
		t.Fatal("reserve ignored")
	}
}

func TestLiveMixedPost(t *testing.T) {
	if os.Getenv("TGX_LIVE_X") != "1" {
		t.Skip("设置 TGX_LIVE_X=1 运行公开混合帖下载")
	}
	a := testApp(t)
	settings(t, a)
	id, err := a.create(1, "https://x.com/i/status/1623274856664948736", nil, false)
	must(t, err)
	j := a.jobs[id]
	err = a.download(t.Context(), j, a.cfg)
	for _, it := range j.Items {
		t.Log(it.Name, it.Size, it.Error)
	}
	must(t, err)
	if len(j.Items) != 3 {
		t.Fatalf("期望 3 项，收到 %d", len(j.Items))
	}
	for i, it := range j.Items {
		f, err := a.root.Open(it.Path)
		must(t, err)
		var buf [512]byte
		_, err = f.Read(buf[:])
		f.Close()
		must(t, err)
		kind := http.DetectContentType(buf[:])
		if i == 0 && string(buf[4:8]) != "ftyp" || i > 0 && !strings.HasPrefix(kind, "image/") {
			t.Errorf("媒体类型异常 %s", kind)
		}
	}
}

func TestTelegramAlbumReplayAndPrivateReferences(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	photo, ok := transfer.Attachment(&tg.Message{ID: 12, Media: &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: 80, FileReference: []byte("PRIVATE"), AccessHash: 87654321, Sizes: []tg.PhotoSizeClass{&tg.PhotoSize{Type: "s", Size: 100}, &tg.PhotoSizeProgressive{Type: "y", Sizes: []int{100, 3000, 5900}}}}}})
	if !ok || photo.Size != 5900 || photo.Ref.Thumb != "y" {
		t.Fatal(photo)
	}
	doc, ok := transfer.Attachment(&tg.Message{ID: 11, Media: &tg.MessageMediaDocument{Document: &tg.Document{ID: 81, Size: 3 << 30, Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: "../../input.mp4"}}}}})
	if !ok || doc.Size != 3<<30 || strings.Contains(doc.Name, "/") {
		t.Fatal(doc)
	}
	for _, it := range []transfer.Item{photo, doc, photo, doc} {
		id, e := a.submit(event{User: 1, Group: 47, Msg: it.Message, Items: []transfer.Item{it}}, false)
		must(t, e)
		if id != 1 {
			t.Fatal(id)
		}
	}
	j := a.jobs[1]
	if len(j.Items) != 2 || j.Items[0].Message != 11 || j.Next == 0 {
		t.Fatal(j)
	}
	if strings.Contains(encode(a.snapshot()), "87654321") {
		t.Fatal("exposed credentials")
	}
	b, e := openApp(a.data, a.root.Name())
	must(t, e)
	defer b.close()
	if b.jobs[1].Items[1].Ref.Hash != 87654321 {
		t.Fatal("file location lost after restart")
	}
}

func TestPublishInterruptedBeforeCommit(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	id, err := a.create(1, "", []transfer.Item{{Name: "test", Size: 4, Key: "doc:1"}}, false)
	must(t, err)
	j := a.jobs[id]
	dir := workdir(id)
	must(t, a.root.MkdirAll(dir, 0700))
	tmp := dir + "/0.part"
	must(t, a.root.WriteFile(tmp, []byte("data"), 0600))
	_, err = a.publish(tmp, j.Target.Path, "test", func(dest string) error { j.Items[0].Pending = dest; return a.persist(j) })
	must(t, err)
	b, err := openApp(a.data, a.root.Name())
	must(t, err)
	defer b.close()
	got := b.jobs[id].Items[0]
	if got.Path != "media/a/test" || got.Pending != "" {
		t.Fatal(got)
	}
	must(t, b.download(t.Context(), b.jobs[id], b.cfg))
	if _, err = b.root.Stat("media/a/test (1)"); !os.IsNotExist(err) {
		t.Fatal("duplicate after crash")
	}
}

func TestCancelActiveTransfer(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	started := make(chan struct{})
	a.bridge = &Bot{out: make(chan notice, 12), fetch: func(ctx context.Context, _ int64, _ transfer.Item, tmp string) error {
		if e := a.root.WriteFile(tmp, []byte("incomplete"), 0600); e != nil {
			return e
		}
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}}
	id, e := a.create(1, "", []transfer.Item{{Name: "file", Size: 123}}, false)
	must(t, e)
	ctx, stop := context.WithCancel(t.Context())
	a.wg.Go(func() { a.scheduler(ctx) })
	defer func() { stop(); a.wg.Wait() }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("download never started")
	}
	must(t, a.action(id, 1, "cancel"))
	deadline := time.After(3 * time.Second)
	for {
		select {
		case n := <-a.bridge.out:
			if strings.Contains(n.text, "已取消") {
				if _, e = a.root.Stat("media/a/file"); !os.IsNotExist(e) {
					t.Fatal("incomplete file published")
				}
				if _, e = a.root.Stat(workdir(id)); !os.IsNotExist(e) {
					t.Fatal("work dir not removed")
				}
				return
			}
		case <-deadline:
			t.Fatal("cancel timeout")
		}
	}
}

func TestProgressThrottleAndFlood(t *testing.T) {
	a := testApp(t)
	b := &Bot{out: make(chan notice, 32)}
	ctx, stop := context.WithCancel(t.Context())
	defer func() { stop(); a.wg.Wait() }()
	sent := make(chan notice, 8)
	count := 0
	a.wg.Go(func() {
		a.notifier(ctx, b, func(ctx context.Context, n notice) (int64, error) {
			count++
			sent <- n
			if count == 1 {
				return 0, tgerr.New(420, "FLOOD_WAIT_1")
			}
			return 123, nil
		})
	})
	receive := func() notice {
		t.Helper()
		select {
		case n := <-sent:
			return n
		case <-time.After(4 * time.Second):
			t.Fatal("timeout")
			return notice{}
		}
	}
	b.push(notice{id: 1, text: "start", force: true})
	first := receive()
	start := time.Now()
	again := receive()
	if first.random != again.random || time.Since(start) < 1900*time.Millisecond {
		t.Fatal("flood retry")
	}
	for _, txt := range []string{"old", "new"} {
		b.push(notice{id: 1, text: txt, interval: 3 * time.Second})
	}
	n := receive()
	if n.msg != 123 || n.text != "new" || time.Since(start) < 4700*time.Millisecond {
		t.Fatal(n)
	}
	b.push(notice{id: 1, text: "stale", interval: 8 * time.Second})
	b.push(notice{id: 1, text: "done", force: true})
	if n = receive(); n.text != "done" || n.msg != 123 {
		t.Fatal(n)
	}
}

func TestSettingsSecretsOnlyForAdmin(t *testing.T) {
	a := testApp(t)
	a.cfg.Hash = "private-hash"
	a.cfg.Token = "private-token"
	a.cfg.Proxy = "socks5://user:private-password@localhost:1080"
	a.sessions["admin"] = time.Now().Add(time.Minute)
	h := a.handler(nil)
	get := func(path, session string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/"+path, nil)
		req.AddCookie(&http.Cookie{Name: "tgx", Value: session})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if w := get("settings", "unknown"); w.Code != 401 || strings.Contains(w.Body.String(), "private-") {
		t.Fatal("未登录也能读取配置")
	}
	w := get("settings", "admin")
	var cfg config.Config
	must(t, json.Unmarshal(w.Body.Bytes(), &cfg))
	if w.Header().Get("Cache-Control") != "no-store" || cfg.Hash != a.cfg.Hash || cfg.Token != a.cfg.Token || cfg.Proxy != a.cfg.Proxy {
		t.Fatal("管理员配置回显或缓存策略错误")
	}
	if state := get("state", "admin"); state.Code != 200 || strings.Contains(state.Body.String(), "private-") {
		t.Fatal("实时状态泄露配置")
	}
}

func TestTaskRetryPolicy(t *testing.T) {
	a := testApp(t)
	c := a.cfg
	if c.RetryCount != 3 || c.RetryInterval != 6 {
		t.Fatal("重试默认值错误")
	}
	c.RetryCount, c.RetryInterval = 2, 15
	must(t, a.configure(c))
	temporary := errors.New("temporary")
	for _, tc := range []struct {
		attempts int
		err      error
		delay    int64
	}{
		{1, temporary, 15}, {2, temporary, 15}, {3, temporary, 0},
		{1, tgerr.New(420, "FLOOD_WAIT_30"), 31}, {1, tgerr.New(420, "FLOOD_WAIT_5"), 15},
		{1, noSpace, 0}, {1, revoked, 0}, {1, fmt.Errorf("failed: %w", transfer.ErrPermanent), 0},
	} {
		if d := retryDelay(c, tc.attempts, tc.err); d != tc.delay {
			t.Fatal(tc, d)
		}
	}
	c = a.cfg
	c.RetryCount = 0
	must(t, a.configure(c))
	if retryDelay(c, 1, temporary) != 0 {
		t.Fatal("未关闭自动重试")
	}
	for _, v := range [][2]int{{-1, 5}, {21, 5}, {1, 0}, {1, 86401}} {
		c = a.cfg
		c.RetryCount, c.RetryInterval = v[0], v[1]
		if a.configure(c) == nil {
			t.Fatal("无效配置", v)
		}
	}
}
