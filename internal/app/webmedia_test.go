package app

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/webdav"
	"tg-x/internal/config"
	"tg-x/internal/webmedia"
)

// 本地代理只返回测试数据，从不连接请求中的目标地址。
func mediaProxy(t *testing.T) string {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				var header [260]byte
				if _, err := io.ReadFull(conn, header[:2]); err != nil {
					return
				}
				io.ReadFull(conn, header[:int(header[1])])
				conn.Write([]byte{5, 0})
				if _, err := io.ReadFull(conn, header[:10]); err != nil || header[3] != 1 {
					return
				}
				conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				req, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil {
					return
				}
				mime, body := "video/mp4", req.URL.Path
				if req.URL.Query().Get("token") == "expired" {
					io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
					return
				}
				if req.URL.Path == "/" {
					mime, body = "text/html", `<video src="/first.mp4"></video><video src="/second.mp4"></video>`
				}
				fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", mime, len(body), body)
			}()
		}
	}()
	return "socks5://" + listener.Addr().String()
}

func TestWebPublish(t *testing.T) {
	for _, target := range []string{"local", "webdav"} {
		t.Run(target, func(t *testing.T) {
			app := testApp(t)
			root := app.root.Name()
			if target == "local" {
				settings(t, app)
			} else {
				if os.Getenv("TGX_WEB_TEST") != "1" {
					t.Skip("需要 rclone")
				}
				root = t.TempDir()
				srv := httptest.NewServer(&webdav.Handler{FileSystem: webdav.Dir(root), LockSystem: webdav.NewMemLS()})
				defer srv.Close()
				input := storageInput{Storage: config.Storage{Name: "test", Type: "webdav", URL: srv.URL + "/"}}
				spec, disk, err := app.testStorage(t.Context(), input)
				must(t, err)
				must(t, app.mutateStorage("", input, spec, disk, false))
				cfg := app.cfg
				cfg.Users = []config.User{{ID: 1, Default: spec.Name, Allowed: []string{spec.Name}}}
				must(t, app.configure(cfg))
			}
			cfg := app.cfg
			cfg.Exit, cfg.Proxy = "socks5", mediaProxy(t)
			must(t, app.configure(cfg))
			id, err := app.create(1, "http://8.8.8.8/", nil, false)
			must(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer func() { cancel(); app.wg.Wait() }()
			app.wg.Go(func() { app.scheduler(ctx) })
			wait := func(state string) Task {
				t.Helper()
				for ctx.Err() == nil {
					app.mu.Lock()
					job := app.jobs[id].clone()
					app.mu.Unlock()
					if job.State == state {
						return job
					}
					if job.done() {
						t.Fatalf("%s %s", job.State, job.Error)
					}
					time.Sleep(30 * time.Millisecond)
				}
				t.Fatal(state)
				return Task{}
			}
			job := wait("media_select")
			if len(job.Web.Candidates) != 2 || job.Web.Deep {
				t.Fatal(job.Web)
			}
			if target == "local" {
				app.mu.Lock()
				app.jobs[id].Web.Candidates[1].URL += "?token=expired"
				app.mu.Unlock()
			}
			must(t, app.chooseMedia(id, 1, mediaChoice{Action: "toggle", Version: job.Web.Version, Index: 1}))
			must(t, app.chooseMedia(id, 1, mediaChoice{Action: "confirm", Version: job.Web.Version + 1}))
			job = wait("completed")
			if len(job.Items) != 1 {
				t.Fatal(job.Items)
			}
			data, err := os.ReadFile(filepath.Join(root, job.Items[0].Path))
			must(t, err)
			if string(data) != "/second.mp4" {
				t.Fatal(string(data))
			}
		})
	}
}

func TestWebDirectAuto(t *testing.T) {
	app := testApp(t)
	settings(t, app)
	cfg := app.cfg
	cfg.Exit, cfg.Proxy = "socks5", mediaProxy(t)
	must(t, app.configure(cfg))
	id, err := app.create(1, "http://8.8.8.8/only.mp4", nil, false)
	must(t, err)
	job := app.jobs[id]
	must(t, app.download(t.Context(), job, app.cfg))
	if job.Web.Deep || len(job.Items) != 1 || job.Items[0].Path == "" || job.Items[0].Name != "only.mp4" {
		t.Fatal(job.Items)
	}
	job.State = "completed"
	id, err = app.create(1, "http://8.8.8.8/only.mp4?token=fresh", nil, false)
	must(t, err)
	if err := app.download(t.Context(), app.jobs[id], app.cfg); err != errDecision {
		t.Fatalf("更新签名后重复检测失败 %v", err)
	}
}

func TestWebTitleNaming(t *testing.T) {
	job := Task{ID: 42, Source: "Web", Policy: config.DefaultPreferences(), Web: &WebTask{
		Title: "海边日落", Candidates: []webmedia.Medium{{Name: "index.mp4", Selected: true}},
	}}
	must(t, job.commitMedia())
	if job.Title != "海边日落" || job.nameCandidate("default") != "海边日落.mp4" || job.nameCandidate("original") != "index.mp4" {
		t.Fatal("网页标题或原名预览不正确")
	}
	job.Items = nil
	job.Web.Candidates = append(job.Web.Candidates, webmedia.Medium{Name: "audio.mp3", Selected: true})
	must(t, job.commitMedia())
	job.naming()
	if job.Items[0].Name != "海边日落_01.mp4" || job.Items[1].Name != "海边日落_02.mp3" || job.folder() != "海边日落" {
		t.Fatal(job.Items, job.folder())
	}
	job.Policy.File = "source"
	job.naming()
	if job.Items[0].Name != "web_42_01.mp4" {
		t.Fatal(job.Items)
	}
}

func TestMediaChoice(t *testing.T) {
	app := testApp(t)
	settings(t, app)
	id, err := app.create(1, "https://example.com/video?token=secret", nil, false)
	must(t, err)
	job := app.jobs[id]
	job.State = "media_select"
	job.Next = now() + 3600
	for index := range 10 {
		job.Web.Candidates = append(job.Web.Candidates, webmedia.Medium{Key: fmt.Sprint(index), Name: fmt.Sprintf("video%d.mp4", index), Kind: "视频", Heights: []int{1080, 720}, URL: "https://media.example.com/movie?sign=secret"})
	}
	job.Web.Version = 1
	if strings.Contains(encode(job.clone()), "secret") || app.pick() != nil {
		t.Fatal("候选地址泄漏或等待任务占用名额")
	}
	if app.chooseMedia(id, 2, mediaChoice{Action: "all", Version: 1}) == nil || app.chooseMedia(id, 1, mediaChoice{Action: "confirm", Version: 1}) == nil {
		t.Fatal("跨用户或空选确认")
	}
	bot := &Bot{out: make(chan notice, 10)}
	app.message(bot, event{User: 1, Text: taskKeys(job)[0][0][1]})
	if !job.Web.Candidates[0].Selected {
		t.Fatal("Telegram 勾选失败")
	}
	must(t, app.chooseMedia(id, 1, mediaChoice{Action: "page", Index: 8, Version: 2}))
	must(t, app.chooseMedia(id, 0, mediaChoice{Action: "toggle", Index: 9, Version: 3}))
	must(t, app.chooseMedia(id, 1, mediaChoice{Action: "quality", Index: 9, Height: 720, Version: 4}))
	reopened, err := openApp(app.data, app.root.Name())
	must(t, err)
	defer reopened.close()
	restored := reopened.jobs[id]
	if restored.State != "media_select" || restored.Next != job.Next || restored.Web.Page != 1 || !strings.Contains(restored.mediaText(), "已选 2 项") {
		t.Fatal("未恢复跨页选择")
	}
	if reopened.chooseMedia(id, 1, mediaChoice{Action: "clear", Version: 4}) == nil {
		t.Fatal("接受了过期按钮")
	}
	confirm := mediaChoice{Action: "confirm", Version: 5}
	must(t, reopened.chooseMedia(id, 1, confirm))
	if reopened.chooseMedia(id, 1, confirm) == nil || len(restored.Items) != 2 || restored.Items[1].Key != "9:720" || reopened.pick() != restored {
		t.Fatal("确认后任务内容异常")
	}
}

func TestMediaTimeout(t *testing.T) {
	app := testApp(t)
	settings(t, app)
	id, err := app.create(1, "https://example.com/", nil, false)
	must(t, err)
	job := app.jobs[id]
	job.State = "media_select"
	job.Next = now() - 1
	app.expireDecisions()
	if job.State != "cancelled" || job.Finished == 0 {
		t.Fatal(job.State)
	}
}
