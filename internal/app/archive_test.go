package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"tg-x/internal/config"
	"tg-x/internal/transfer"
	"tg-x/internal/xmedia"
)

func sampleAlbum() []transfer.Item {
	return []transfer.Item{{Name: "a.jpg", Message: 10, Key: "photo:10", Generated: true, Size: 3, Caption: "https://example.com\n海边日落 🌅 https://t.co/test\n下一行"}, {Name: "movie.mp4", Message: 11, Key: "doc:11", Size: 3}}
}

func mockDownloads(a *App) *int {
	n := 0
	a.bridge = &Bot{out: make(chan notice, 64), fetch: func(ctx context.Context, _ int64, it transfer.Item, tmp string) error {
		n++
		return a.root.WriteFile(tmp, []byte("abc"), 0600)
	}}
	return &n
}

func seedAlbum(t *testing.T, a *App) *Task {
	t.Helper()
	mockDownloads(a)
	id, e := a.create(1, "", sampleAlbum(), false)
	must(t, e)
	j := a.jobs[id]
	must(t, a.download(t.Context(), j, a.cfg))
	j.State = "completed"
	j.Finished = now()
	must(t, a.persist(j))
	return j
}

func TestSequenceNaming(t *testing.T) {
	policy := config.DefaultPreferences()
	policy.File = "sequence"
	cfg := config.Config{Defaults: policy, Users: []config.User{{ID: 1}, {ID: 2, Prefs: config.Preferences{File: "original"}}}}
	if !policy.Valid() || cfg.Preferences(1).File != "sequence" || cfg.Preferences(2).File != "original" {
		t.Fatal("个人偏好应能继承或覆盖编号规则")
	}
	for _, test := range []struct {
		source string
		item   transfer.Item
		want   string
	}{
		{"Telegram", transfer.Item{Name: "旅行.mp4", Caption: "附文"}, "000056_旅行.mp4"},
		{"Telegram", transfer.Item{Name: "photo_12.jpg", Generated: true}, "000056_photo_12.jpg"},
		{"Telegram", transfer.Item{Name: "000056_视频.mp4"}, "000056_000056_视频.mp4"},
		{"X", transfer.Item{Name: "X_42_01.jpg", Original: "X_42_01.jpg", Generated: true, Caption: "日落"}, "000056_日落.jpg"},
		{"Web", transfer.Item{Name: "video.mp4", Caption: "网页标题"}, "000056_网页标题.mp4"},
		{"Web", transfer.Item{Name: "video.mp4"}, "000056_video.mp4"},
	} {
		job := Task{ID: 56, Source: test.source, Policy: policy, Items: []transfer.Item{test.item}}
		for range 2 {
			job.naming()
			if job.Items[0].Name != test.want {
				t.Fatalf("%s: %q，预期 %q", test.source, job.Items[0].Name, test.want)
			}
		}
	}
}

func TestSequenceAlbumAndOverrides(t *testing.T) {
	job := Task{ID: 57, Source: "Telegram", Policy: config.DefaultPreferences(), Items: sampleAlbum()}
	job.Policy.File = "sequence"
	if got := job.nameCandidate("default"); got != "000057-01_海边日落 🌅.jpg 等 2 项" {
		t.Fatal(got)
	}
	for mode, want := range map[string]string{
		"default": "000057-02_movie.mp4", "folder": "000057-02_movie.mp4",
		"caption": "海边日落 🌅_02.mp4", "original": "movie.mp4", "file": "自定义_02.mp4", "both": "自定义_02.mp4",
	} {
		job.Items = sampleAlbum()
		job.Choice = NameChoice{Mode: mode, Text: "自定义"}
		job.naming()
		if job.Items[1].Name != want {
			t.Fatalf("%s: %s", mode, job.Items[1].Name)
		}
	}
	job.ID, job.Choice = 1000000, NameChoice{}
	job.Items = make([]transfer.Item, 100)
	for index := range job.Items {
		job.Items[index].Name = strings.Repeat("海🌅", 80) + ".mp4"
	}
	job.naming()
	for index, item := range job.Items {
		if !strings.HasPrefix(item.Name, fmt.Sprintf("1000000-%03d_", index+1)) || !strings.HasSuffix(item.Name, ".mp4") || len(item.Name) > 184 || !utf8.ValidString(item.Name) {
			t.Fatal(item.Name)
		}
	}
}

func TestNamesSnapshotAndFallback(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	items := sampleAlbum()
	before := time.Now()
	for i := 1; i >= 0; i-- {
		_, e := a.submit(event{User: 1, Group: 12, Msg: items[i].Message, Items: items[i : i+1]}, false)
		must(t, e)
	}
	j := a.jobs[1]
	if j.CollectUntil < before.Add(2*time.Second).UnixMilli() || a.pick() != nil {
		t.Fatal("album debounce")
	}
	a.personal(1, []string{"file", "caption"})
	a.personal(1, []string{"group", "off"})
	must(t, a.prepare(j))
	if j.Dir != "media/a/海边日落 🌅" || j.Items[0].Name != "海边日落 🌅_01.jpg" || j.Items[1].Name != "movie.mp4" {
		t.Fatal(j)
	}
	id, e := a.create(1, "", items, true)
	must(t, e)
	next := a.jobs[id]
	must(t, a.prepare(next))
	if next.Dir != "media/a" || next.Items[1].Name != "海边日落 🌅_02.mp4" || next.Items[1].Original != "movie.mp4" {
		t.Fatal(next)
	}
	a.personal(1, []string{"reset"})
	if a.cfg.Preferences(1) != config.DefaultPreferences() {
		t.Fatal("reset did not inherit")
	}
	long := strings.Repeat("🌅中", 180)
	j = &Task{Source: "X", Link: "https://x.com/i/status/42", Policy: config.Preferences{Group: "on", File: "caption", Folder: "source", Ask: "auto"}, Items: []transfer.Item{{Name: "X_42_01.mp4", Caption: "../" + long}, {Name: "X_42_02.jpg"}}}
	j.naming()
	if !utf8.ValidString(j.Items[0].Name) || len(j.Items[0].Name) > 184 || !strings.HasSuffix(j.Items[0].Name, "_01.mp4") || strings.Contains(j.Items[0].Name, "/") || j.folder() != "X_42" {
		t.Fatal(j.Items[0].Name, j.folder())
	}
}

func TestDuplicateDecisionRestartAndFill(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	original := seedAlbum(t, a)
	must(t, a.root.Remove(original.Items[0].Path))
	id, e := a.create(1, "", sampleAlbum(), false)
	must(t, e)
	j := a.jobs[id]
	if !errors.Is(a.prepare(j), errDecision) || !j.Conflict.Fill || j.Conflict.Existing != 1 {
		t.Fatal(j)
	}
	j.State = "decision"
	must(t, a.persist(j))
	b, e := openApp(a.data, a.root.Name())
	must(t, e)
	defer b.close()
	n := mockDownloads(b)
	j = b.jobs[id]
	if j.State != "decision" || b.pick() != nil || b.action(id, 2, "copy") == nil {
		t.Fatal("decision not isolated")
	}
	must(t, b.action(id, 1, "fill"))
	if b.action(id, 1, "copy") == nil {
		t.Fatal("accepted repeated choice")
	}
	must(t, b.download(t.Context(), j, b.cfg))
	if j.Dir != original.Dir || *n != 1 || !j.Items[1].Skipped || j.Items[0].Path != original.Items[0].Path {
		t.Fatal(j)
	}
	j.State = "completed"
	j.Finished = now()
	id, e = b.create(1, "", sampleAlbum(), false)
	must(t, e)
	copy := b.jobs[id]
	if !errors.Is(b.prepare(copy), errDecision) || copy.Conflict.Fill {
		t.Fatal(copy)
	}
	copy.State = "decision"
	must(t, b.action(id, 1, "copy"))
	must(t, b.download(t.Context(), copy, b.cfg))
	if copy.Dir != original.Dir+" (1)" || *n != 3 {
		t.Fatal(copy.Dir)
	}
}

func TestDuplicateOwnershipStaleAndExpiry(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	original := seedAlbum(t, a)
	id, e := a.create(2, "", sampleAlbum(), false)
	must(t, e)
	must(t, a.prepare(a.jobs[id]))
	if a.jobs[id].Dir == original.Dir {
		t.Fatal("cross-user merge")
	}
	must(t, a.root.Remove(original.Items[1].Path))
	id, e = a.create(1, "", sampleAlbum(), false)
	must(t, e)
	j := a.jobs[id]
	if !errors.Is(a.prepare(j), errDecision) {
		t.Fatal("no decision")
	}
	j.State = "decision"
	must(t, a.root.WriteFile(original.Items[0].Path, []byte("other file"), 0600))
	if a.action(id, 1, "fill") == nil {
		t.Fatal("stale choice accepted")
	}
	j.Conflict.Expires = now() - 1
	a.expireDecisions()
	if j.State != "cancelled" || j.Finished == 0 || a.action(id, 1, "copy") == nil {
		t.Fatal(j)
	}
}

func TestLegacyTasksStayFlat(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	_, err := a.db.Exec(`INSERT INTO tasks(body) VALUES(?)`, encode(Task{User: 1, State: "queued", Source: "Telegram", Target: config.Storage{Name: "a", Path: "media/a"}, Items: sampleAlbum()}))
	must(t, err)
	must(t, a.loadTasks())
	mockDownloads(a)
	j := a.jobs[1]
	must(t, a.download(t.Context(), j, a.cfg))
	if j.Items[0].Path != "media/a/a.jpg" || j.Items[1].Path != "media/a/movie.mp4" {
		t.Fatal(j)
	}
}

func TestProgressGroupAndDetails(t *testing.T) {
	j := &Task{ID: 20, State: "downloading", Current: 1, Bytes: 20, Items: []transfer.Item{{Name: "a.jpg", Size: 10, Path: "a.jpg"}, {Name: "movie.mp4", Size: 90}, {Name: "next.jpg", Size: 100}}}
	p := progressAt(j, now(), 5)
	for _, s := range []string{"15.0%", "22.2%", "✅ 01.", "⬇️ 02.", "⏳ 03."} {
		if !strings.Contains(p, s) {
			t.Fatalf("missing %s in %s", s, p)
		}
	}
	j.Items[2].Size = 0
	if p := progressAt(j, 5, 5); !strings.Contains(p, "░░░░████░░░░░░░░░░░░") || !strings.Contains(p, "已下载 30.0 B") || strings.Contains(p, "15.0%") {
		t.Fatal(p)
	}
	for range 20 {
		j.Items = append(j.Items, transfer.Item{Name: strings.Repeat("🌅", 110), Error: strings.Repeat("超时", 130)})
	}
	if len(progressAt(j, now(), 5)) >= 4096 || len(fileLines(j, 0, 8, true)) >= 4096 {
		t.Fatal("message too long")
	}
	j.State = "partial"
	j.Bytes = 0
	if p := progressAt(j, now(), 5); !strings.Contains(p, "部分成功") || strings.Contains(p, "下载完成") {
		t.Fatal(p)
	}
}

func cookieFixture(v string) []byte {
	return []byte(fmt.Sprintf("# Netscape HTTP Cookie File\n.other.org\tTRUE\t/\tTRUE\t0\tauth_token\tunrelated\n#HttpOnly_.x.com\tTRUE\t/\tTRUE\t0\tauth_token\t%s\n.x.com\tTRUE\t/\tTRUE\t0\tct0\ttest-csrf\n", v))
}

func TestXIsolationRevokeAndCleanup(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	if _, err := a.openX(t.Context(), 1); !errors.Is(err, transfer.ErrPermanent) {
		t.Fatal(err)
	}
	if err := a.bindX(1, []byte("auth_token=bad")); err == nil {
		t.Fatal("invalid cookie file")
	}
	must(t, a.bindX(1, cookieFixture("user-one-private")))
	must(t, a.bindX(2, cookieFixture("user-two-private")))
	var cipher []byte
	must(t, a.db.QueryRow("SELECT secret FROM x_accounts WHERE user=1").Scan(&cipher))
	if strings.Contains(string(cipher), "user-one-private") || strings.Contains(encode(a.snapshot()), "user-one-private") {
		t.Fatal("plaintext exposure")
	}
	if _, err := a.vault.Open(nil, nil, cipher, aad(2)); err == nil {
		t.Fatal("wrong user could decrypt")
	}
	one, err := a.openX(t.Context(), 1)
	must(t, err)
	two, err := a.openX(t.Context(), 2)
	must(t, err)
	defer a.closeX(two)
	if one.dir == two.dir || strings.Contains(string(one.cookies), "unrelated") || strings.Contains(string(two.cookies), "user-one-private") {
		t.Fatal("cookie leakage")
	}
	// 两个工具实例同时运行，断言参数中只有凭证路径，文件仅对当前用户可读。
	tool := path.Join(t.TempDir(), "downloader")
	must(t, os.WriteFile(tool, []byte("#!/bin/sh\nset -eu\ntest \"$1\" = --cookies\ntest \"$(stat -c %a \"$2\")\" = 600\ntest \"$(dirname \"$2\")\" = \"$HOME\"\nsleep 0.05\ncat \"$2\"\n"), 0700))
	results := make(chan error, 2)
	for _, s := range []*xSession{one, two} {
		go func() {
			out, _, err := runX(s.ctx, s, "", tool, nil)
			if err == nil && string(out) != string(s.cookies) {
				err = errors.New("wrong session")
			}
			if files, _ := os.ReadDir(s.dir); len(files) != 0 {
				err = errors.New("cookie file left behind")
			}
			results <- err
		}()
	}
	for range 2 {
		must(t, <-results)
	}
	must(t, a.bindX(1, nil))
	if one.ctx.Err() == nil || two.ctx.Err() != nil {
		t.Fatal("wrong cancellation scope")
	}
	a.closeX(one)
	if _, err = os.Stat(one.dir); !os.IsNotExist(err) {
		t.Fatal("temporary directory retained")
	}
	c := a.cfg
	c.Users = c.Users[:1]
	must(t, a.configure(c))
	if two.ctx.Err() == nil || a.xStatus(2).Bound {
		t.Fatal("removed user retained credentials")
	}
	if st, err := os.Stat(path.Join(a.data, "x.key")); err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("key permissions")
	}
}

func TestXErrorPolicy(t *testing.T) {
	for _, tt := range []struct {
		reason string
		auth   bool
		want   error
	}{
		{"Authentication timed out", false, unknownX}, {"HTTP Error 403", false, unknownX}, {"HTTP Error 429", false, rateX}, {"AuthRequired", false, needsLogin}, {"Protected Tweet", true, deniedX}, {"Could not authenticate you", true, sessionExpired}, {"Tweet has been deleted", false, deletedX}, {"HTTP Error 404", false, unknownX},
	} {
		if got := xFailure(tt.reason, tt.auth); got != tt.want {
			t.Fatalf("%s: %v", tt.reason, got)
		}
	}
}

// 使用隔离的下载器替身产生认证挑战，避免把测试用的登录信息发送给 X。
func TestXAuthFallback(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	must(t, a.bindX(1, cookieFixture("account-A")))
	must(t, a.bindX(2, cookieFixture("account-B")))
	tools := t.TempDir()
	gallery := `#!/bin/sh
if [ "$1" != --cookies ]; then
 echo '[[-1,{"error":"AuthRequired"}]]'
 exit 1
fi
grep -q account-A "$2" || exit 3
echo '[[3,"https://video.twimg.com/demo.mp4",{"tweet_id":42,"content":"登录可见"}]]'
`
	video := `#!/bin/sh
if [ "$1" != --cookies ]; then
 echo 'Login required' >&2
 exit 1
fi
grep -q account-A "$2" || exit 4
while [ "$#" -gt 0 ]; do
 if [ "$1" = -o ]; then printf media > "$2";exit 0;fi
 shift
done
exit 5
`
	must(t, os.WriteFile(path.Join(tools, "gallery-dl"), []byte(gallery), 0700))
	must(t, os.WriteFile(path.Join(tools, "yt-dlp"), []byte(video), 0700))
	t.Setenv("PATH", tools+":"+os.Getenv("PATH"))
	cfg := a.cfg
	cfg.Proxy = "socks5://127.0.0.1:0"
	id, err := a.create(1, "https://x.com/i/status/42", nil, false)
	must(t, err)
	j := a.jobs[id]
	if e := a.download(t.Context(), j, cfg); !errors.Is(e, askX) {
		t.Fatal("默认应先询问本人", e)
	}
	a.personal(1, []string{"x", "auto"})
	must(t, a.download(t.Context(), j, cfg))
	if len(j.Items) != 1 || j.Items[0].Size != 5 || j.Title != "登录可见" || j.Items[0].Name != "登录可见.mp4" || j.Items[0].Key != "x:X_42_01.mp4" || j.Dir != "media/a" {
		t.Fatal(j)
	}
	if dirs, _ := os.ReadDir(path.Join(a.data, "x-work")); len(dirs) != 0 {
		t.Fatal("temporary files retained")
	}
	must(t, a.bindX(1, nil))
	id, err = a.create(1, j.Link, nil, false)
	must(t, err)
	if err = a.download(t.Context(), a.jobs[id], cfg); !errors.Is(err, transfer.ErrPermanent) || !strings.Contains(err.Error(), "导入") {
		t.Fatal(err)
	}
}

type verificationTransport func(*http.Request) (*http.Response, error)

func (rt verificationTransport) RoundTrip(r *http.Request) (*http.Response, error) { return rt(r) }

func TestXVerificationFallback(t *testing.T) {
	cookies, err := cleanCookies(cookieFixture("fixture-only"))
	must(t, err)
	s := xSession{cookies: cookies}
	for _, tc := range []struct {
		code            int
		first, expected string
		requests        int
	}{
		{403, "", "已验证", 2},
		{200, "<html>gateway</html>", "已验证", 2},
		{401, `{"errors":[{"code":89}]}`, "登录已失效", 1},
		{429, "", "请求限流", 1},
		{403, `{"errors":[{"code":326}]}`, "账号需要在 X 完成验证", 1},
	} {
		calls := 0
		client, err := xmedia.Client("")
		must(t, err)
		client.Transport = verificationTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			code, body, host := tc.code, tc.first, "x.com"
			if calls == 2 {
				code, body, host = 200, `{"screen_name":"demo"}`, "api.x.com"
			}
			if r.URL.Scheme != "https" || r.Host != host || r.Header.Get("X-Csrf-Token") != "test-csrf" {
				t.Fatal("unexpected verification request")
			}
			return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
		})
		if got := s.verifyAccount(t.Context(), client, "fixture"); got.Status != tc.expected || calls != tc.requests {
			t.Fatal(got, calls)
		}
	}
}

func TestViewerVerification(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	must(t, a.bindX(1, cookieFixture("test-only")))
	s, err := a.openX(t.Context(), 1)
	must(t, err)
	defer a.closeX(s)
	for _, tc := range []struct {
		code         int
		body, detail string
	}{
		{200, `{"data":{"viewer":{"user_results":{"result":{"rest_id":"123","core":{"screen_name":"demo"}}}}}}`, ""},
		{200, `{"data":{"viewer":{}}}`, "HTTP 200"},
		{403, "<html>blocked</html>", "HTTP 403"},
		{404, "", "HTTP 404"},
		{0, "", "超时"},
	} {
		calls := 0
		client := &http.Client{Transport: verificationTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 && (!strings.HasSuffix(r.URL.Path, "/Viewer") || r.URL.Query().Get("features") == "" || r.Header.Get("X-Csrf-Token") != "test-csrf") {
				t.Fatal("Viewer 请求不完整")
			}
			if tc.code == 0 {
				return nil, context.DeadlineExceeded
			}
			return &http.Response{StatusCode: tc.code, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}
		result := s.verifyAccount(t.Context(), client, "fixture")
		a.recordVerification(s, result)
		got := a.xStatus(1)
		if !got.Bound || got.Checked == 0 || got.verification != result {
			t.Fatal(got)
		}
		if tc.detail == "" {
			if calls != 1 || got.Status != "已验证" || got.Username != "demo" {
				t.Fatal(calls, got)
			}
		} else if calls != 3 || got.Status != "未能验证" || got.Username != "" || !strings.Contains(got.Detail, tc.detail) {
			t.Fatal(calls, got)
		}
	}
	must(t, a.bindX(1, cookieFixture("replacement")))
	a.recordVerification(s, verification{Status: "已验证", Username: "old_user"})
	if got := a.xStatus(1); got.Status != "待验证" || got.Username != "" || got.Detail != "" {
		t.Fatal(got)
	}
}

func TestProxyProbe(t *testing.T) {
	for cause, want := range map[error]string{
		io.EOF: "提前关闭",
		errors.New("socks connect: host unreachable"):         "不可达",
		errors.New("socks connect: general SOCKS failure"):    "SOCKS5",
		errors.New("socks authentication failed: private-id"): "认证失败",
	} {
		client := &http.Client{Transport: verificationTransport(func(*http.Request) (*http.Response, error) {
			return nil, cause
		})}
		err := probeX(t.Context(), client)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "private-id") {
			t.Fatal(cause, err)
		}
	}
	for code, want := range map[int]string{200: "", 403: "拒绝访问", 404: "HTTP 404", 429: "限流", 0: "超时"} {
		client := &http.Client{Transport: verificationTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != "https://x.com/robots.txt" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
				t.Fatal("代理探测请求不符合预期")
			}
			if code == 0 {
				return nil, context.DeadlineExceeded
			}
			return &http.Response{StatusCode: code, Body: http.NoBody}, nil
		})}
		err := probeX(t.Context(), client)
		if (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Fatal(code, err)
		}
	}
}

// 公开查询返回空 Tombstone 时，两个工具报告不同错误，只有任务本人的确认才能继续。
func TestXConfirmUnavailable(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	a.cfg.Proxy = "socks5://127.0.0.1:0"
	a.cfg.RetryCount = 0
	must(t, a.bindX(1, cookieFixture("owner")))
	tools := t.TempDir()
	must(t, os.WriteFile(path.Join(tools, "gallery-dl"), []byte(`#!/bin/sh
if [ "$1" != --cookies ]; then
 echo "[[-1,{\"error\":\"AbortExtraction\",\"message\":\"'Unavailable'\"}]]"
 exit 1
fi
grep -q owner "$2" || exit 3
echo '[[3,"https://video.twimg.com/demo.mp4",{"tweet_id":42}]]'
`), 0700))
	must(t, os.WriteFile(path.Join(tools, "yt-dlp"), []byte(`#!/bin/sh
if [ "$1" != --cookies ]; then
 echo "ERROR: [twitter] 42: No video could be found in this tweet" >&2
 exit 1
fi
while [ "$#" -gt 0 ]; do
 if [ "$1" = -o ]; then printf media > "$2";exit 0;fi
 shift
done
exit 1
`), 0700))
	t.Setenv("PATH", tools+":"+os.Getenv("PATH"))
	b := &Bot{out: make(chan notice, 32)}
	a.bridge = b
	a.message(b, event{User: 1, Text: "https://x.com/i/status/42"})
	ctx, cancel := context.WithCancel(t.Context())
	a.wg.Go(func() { a.scheduler(ctx) })
	defer func() { cancel(); a.wg.Wait() }()
	timeout := time.After(6 * time.Second)
	for {
		select {
		case n := <-b.out:
			if strings.Contains(n.text, "等待确认使用 X 账号") {
				if n.keys[0][0][1] != "/xuse 1" || a.action(1, 2, "xuse") == nil || a.action(1, 0, "xuse") == nil {
					t.Fatal(n.keys)
				}
				a.message(b, event{User: 1, Text: n.keys[0][0][1]})
				if a.action(1, 1, "xuse") == nil {
					t.Fatal("重复确认")
				}
			}
			if strings.Contains(n.text, "下载完成") {
				a.mu.Lock()
				defer a.mu.Unlock()
				if j := a.jobs[1]; j.Attempts != 1 || len(j.Items) != 1 || j.Items[0].Size != 5 || j.Items[0].Name != "X_42_01.mp4" {
					t.Fatal(j)
				}
				return
			}
		case <-timeout:
			t.Fatal("未完成本人确认及下载")
		}
	}
}

func TestXAccessPreference(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	must(t, a.bindX(1, cookieFixture("test")))
	a.personal(1, []string{"x", "never"})
	cfg := a.cfg
	cfg.Users = append([]config.User(nil), cfg.Users...)
	cfg.Users[0].XAccess = "auto"
	must(t, a.configure(cfg))
	j := &Task{User: 1, XApproved: true}
	if _, e := a.taskX(t.Context(), j); !errors.Is(e, transfer.ErrPermanent) {
		t.Fatal("从不使用应优先于旧授权", e)
	}
	a.personal(1, []string{"reset"})
	j.XApproved = false
	if _, e := a.taskX(t.Context(), j); !errors.Is(e, askX) {
		t.Fatal("重置后应恢复询问", e)
	}
}

func TestXConfirmationRestartAndExpiry(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	id, err := a.create(1, "https://x.com/i/status/42", nil, false)
	must(t, err)
	j := a.jobs[id]
	j.State = "xconfirm"
	j.Next = now() + 86400
	must(t, a.persist(j))
	b, err := openApp(a.data, a.root.Name())
	must(t, err)
	defer b.close()
	j = b.jobs[id]
	if j.State != "xconfirm" || b.pick() != nil || j.XApproved {
		t.Fatal(j)
	}
	j.Next = now() - 1
	if b.action(id, 1, "xuse") == nil {
		t.Fatal("过期后不能确认")
	}
	b.expireDecisions()
	if j.State != "cancelled" || j.XApproved {
		t.Fatal(j)
	}
}

func TestXTitleSnapshotAndOverrides(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	c := a.cfg
	for _, n := range []int{4, 101} {
		c.XTitleMaxLength = n
		if a.configure(c) == nil {
			t.Fatal(n)
		}
	}
	c.XTitleMaxLength = 5
	must(t, a.configure(c))
	id, err := a.create(1, "https://x.com/i/status/42", nil, false)
	must(t, err)
	c = a.cfg
	c.XTitleMaxLength = 100
	must(t, a.configure(c))
	must(t, a.loadTasks())
	j := a.jobs[id]
	j.Items = []transfer.Item{
		{Name: "X_42_01.jpg", Original: "X_42_01.jpg", Generated: true, Caption: "https://t.co/demo\n海边🌅日落与晚霞"},
		{Name: "X_42_02.mp4", Original: "X_42_02.mp4", Generated: true},
	}
	j.Policy.Ask = "ask"
	if !j.askName() || j.Prompt.Default != "海边🌅日落_01.jpg 等 2 项" {
		t.Fatal(j.Prompt)
	}
	j.naming()
	if j.folder() != "海边🌅日落" || j.Items[1].Name != "海边🌅日落_02.mp4" || j.nameCandidate("original") != "X_42_01.jpg 等 2 项" {
		t.Fatal(j)
	}
	j.Policy.File = "source"
	if got := j.nameCandidate("default"); got != "X_42_01.jpg 等 2 项" {
		t.Fatal(got)
	}
	j.Choice = NameChoice{Mode: "file", Text: "不受限制的名称"}
	j.naming()
	if j.Items[0].Name != "不受限制的名称_01.jpg" {
		t.Fatal(j.Items)
	}
}

func TestXPlaylistCaptionFallback(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(path.Join(dir, "gallery-dl"), []byte("#!/bin/sh\nexit 1\n"), 0700))
	must(t, os.WriteFile(path.Join(dir, "yt-dlp"), []byte(`#!/bin/sh
echo '{"entries":[{"description":"海边日落"},{}]}'
`), 0700))
	t.Setenv("PATH", dir)
	items, err := resolve(t.Context(), "https://x.com/i/status/42", "", &xSession{ctx: t.Context(), dir: dir})
	must(t, err)
	if len(items) != 2 || items[0].Caption != "海边日落" || items[1].Index != 2 {
		t.Fatal(items)
	}
}
