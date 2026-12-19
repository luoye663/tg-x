package app

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"tg-x/internal/config"
	"tg-x/internal/transfer"
	"tg-x/internal/xmedia"
)

type replyRPC struct {
	requests []*tg.MessagesSendMessageRequest
}

func (rpc *replyRPC) Invoke(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
	req := input.(*tg.MessagesSendMessageRequest)
	rpc.requests = append(rpc.requests, req)
	if len(rpc.requests) == 1 {
		return tgerr.New(400, "REPLY_MESSAGE_ID_INVALID")
	}
	output.(*tg.UpdatesBox).Updates = &tg.UpdateShortSentMessage{ID: 99}
	return nil
}
func TestQuotedNoticeAndDeletedSource(t *testing.T) {
	a := testApp(t)
	j := Task{ID: 1, User: 1, Input: 17, Group: 5, Items: []transfer.Item{{Message: 11}, {Message: 12, Caption: "旅行"}}}
	if j.replyID() != 12 {
		t.Fatal("did not select album caption")
	}
	j.Items[1].Caption = ""
	if j.replyID() != 11 {
		t.Fatal("did not select earliest album message")
	}
	j.Group = 0
	rpc := &replyRPC{}
	id, e := a.send(t.Context(), tg.NewClient(rpc), notice{reply: j.replyID(), text: "test", random: 333, user: 1})
	must(t, e)
	if id != 99 || len(rpc.requests) != 2 || rpc.requests[0].ReplyTo.(*tg.InputReplyToMessage).ReplyToMsgID != 17 || rpc.requests[1].ReplyTo != nil {
		t.Fatal("fallback failed")
	}
	j.Input = 0
	if j.replyID() != 0 {
		t.Fatal("unexpected web quote")
	}
}

func TestNamingReplyIsolationExpiry(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	a.cfg.Defaults.Ask = "ask"
	a.bridge = &Bot{out: make(chan notice, 30)}
	for i := int64(1); i <= 2; i++ {
		id, e := a.create(1, "", sampleAlbum(), false)
		must(t, e)
		j := a.jobs[id]
		if !errors.Is(a.download(t.Context(), j, a.cfg), errName) || j.Dir != "" {
			t.Fatal("transferred before choice")
		}
		j.State = "naming"
		j.Notify = 100 + i
		must(t, a.persist(j))
		must(t, a.chooseName(id, 1, NameChoice{Mode: "input"}))
	}
	if a.pick() != nil || a.nameReply(event{User: 2, Reply: 101, Text: "wrong"}) {
		t.Fatal("invalid reply")
	}
	if !a.nameReply(event{User: 1, Reply: 101, Text: "旅行/夏天"}) {
		t.Fatal("lost reply")
	}
	if a.jobs[2].Prompt.Draft != "" || a.jobs[1].Prompt.Step != "scope" {
		t.Fatal("wrong job")
	}
	b, e := openApp(a.data, a.root.Name())
	must(t, e)
	defer b.close()
	must(t, b.chooseName(1, 1, NameChoice{Mode: "both"}))
	j := b.jobs[1]
	must(t, b.prepare(j))
	if j.Dir != "media/a/旅行_夏天" || j.Items[1].Name != "旅行_夏天_02.mp4" {
		t.Fatal(j)
	}
	if b.chooseName(1, 1, NameChoice{Mode: "original"}) == nil {
		t.Fatal("duplicate action accepted")
	}
	b.jobs[2].Prompt.Expires = now() - 1
	b.expireDecisions()
	if b.jobs[2].State != "queued" || b.jobs[2].Choice.Mode != "default" {
		t.Fatal("timeout")
	}
	single := Task{Policy: config.Preferences{Group: "on", Ask: "ask"}, Items: []transfer.Item{{Name: "a.mp4"}}}
	if single.askName() {
		t.Fatal("unnecessary prompt")
	}
}

func TestStorageRenameAndMigration(t *testing.T) {
	a := testApp(t)
	_, err := a.db.Exec(`INSERT INTO settings VALUES(1,'{"Stores":[{"Name":"old","Path":"folder"}],"Users":[{"ID":10,"Default":"old","Allowed":["old"]}]}')`)
	must(t, err)
	_, err = a.db.Exec(`INSERT INTO tasks(body) VALUES('{"User":10,"Target":{"Name":"old","Path":"folder"},"State":"completed"}')`)
	must(t, err)
	b, err := openApp(a.data, a.root.Name())
	must(t, err)
	defer b.close()
	s := b.cfg.Stores[0]
	s.Name = "new"
	must(t, b.mutateStorage(s.ID, storageInput{Version: b.cfg.Version}, s, nil, false))
	c, err := openApp(a.data, a.root.Name())
	must(t, err)
	defer c.close()
	if c.jobs[1].Target.ID == "" || !c.allowed(c.jobs[1]) || c.cfg.Users[0].Default != "new" {
		t.Fatal("storage identity lost")
	}
}

func TestEmptySnapshotAndFailure(t *testing.T) {
	a := testApp(t)
	var ids []string
	for _, p := range []string{"before", "after"} {
		must(t, a.root.WriteFile(p, []byte("data"), 0600))
		must(t, a.fileAction(t.Context(), "", operation{Action: "trash", Path: p}))
		var id string
		must(t, a.db.QueryRow("SELECT id FROM trash WHERE path=?", p).Scan(&id))
		ids = append(ids, id)
	}
	offline := nonce()
	_, e := a.db.Exec("INSERT INTO trash(id,path,removed,store) VALUES(?,?,?,?)", offline, "missing", now(), "offline")
	must(t, e)
	a.sessions["demo"] = time.Now().Add(time.Hour)
	req := httptest.NewRequest("POST", "/api/v1/trash/empty", strings.NewReader(encode(M{"IDs": []string{ids[0], offline}})))
	req.AddCookie(&http.Cookie{Name: "tgx", Value: "demo"})
	req.Header.Set("X-TGX", "1")
	w := httptest.NewRecorder()
	a.handler(nil).ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	a.wg.Wait()
	if a.empty.Success != 1 || a.empty.Failed != 1 || a.empty.Running {
		t.Fatal(a.empty)
	}
	var n int
	must(t, a.db.QueryRow("SELECT count(*) FROM trash WHERE id IN (?,?)", ids[1], offline).Scan(&n))
	if n != 2 {
		t.Fatal("missing retained entries")
	}
}

// 代理只记录 SOCKS 握手，拒绝目标连接。即使请求失败也必须经过代理，不能静默直连。
func TestXProxyRouting(t *testing.T) {
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	must(t, e)
	defer listener.Close()
	requests := make(chan bool, 40)
	go func() {
		for {
			conn, e := listener.Accept()
			if e != nil {
				return
			}
			go func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(4 * time.Second))
				var buf [260]byte
				if _, err := io.ReadFull(conn, buf[:2]); err != nil || buf[0] != 5 {
					return
				}
				io.ReadFull(conn, buf[:int(buf[1])])
				conn.Write([]byte{5, 0})
				if _, err := io.ReadFull(conn, buf[:4]); err != nil {
					return
				}
				requests <- true
				conn.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
			}()
		}
	}()
	addr := "socks5://" + listener.Addr().String()
	cl, err := xmedia.Client(addr)
	must(t, err)
	defer cl.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	session := xSession{ctx: ctx}
	if session.verifyAccount(ctx, cl, "dummy").Status == "已验证" || len(requests) < 2 {
		t.Fatal("verification bypassed proxy")
	}
	before := len(requests)
	if probeX(ctx, cl) == nil || len(requests) <= before {
		t.Fatal("probe bypassed proxy")
	}
	before = len(requests)
	if len(xmedia.Embedded(ctx, "123", addr)) != 0 || len(requests) <= before {
		t.Fatal("media bypassed proxy")
	}
	if os.Getenv("TGX_PROXY_TEST") == "1" {
		for _, bin := range []string{"gallery-dl", "yt-dlp"} {
			before = len(requests)
			args := xmedia.ProxyArgs(addr)
			if bin == "gallery-dl" {
				args = append(args, "--config-ignore", "--retries", "0", "--dump-json")
			} else {
				args = append(args, "--ignore-config", "--retries", "0", "--dump-single-json")
			}
			runX(ctx, nil, "", bin, append(args, "https://x.com/i/status/1623274856664948736"))
			if len(requests) <= before {
				t.Errorf("%s did not contact proxy", bin)
			}
		}
	}
}

func TestTaskListNavigation(t *testing.T) {
	a := testApp(t)
	settings(t, a)
	for id := int64(1); id <= 9; id++ {
		a.jobs[id] = &Task{ID: id, User: 1, Source: "Telegram", State: "completed", Items: []transfer.Item{{Name: strings.Repeat("长", 90) + ".mp4"}}}
	}
	a.jobs[1].Items = sampleAlbum()
	a.jobs[1].Title = "海边相册"
	a.jobs[10] = &Task{ID: 10, User: 2, State: "completed", Items: []transfer.Item{{Name: "private.txt"}}}
	a.jobs[11] = &Task{ID: 11, User: 1, Source: "X", Link: "https://x.com/i/status/42", State: "resolving"}
	b := &Bot{out: make(chan notice, 1)}
	click := func(cmd string) notice {
		a.message(b, event{User: 1, Text: cmd, CallbackMsg: 99})
		select {
		case n := <-b.out:
			return n
		default:
			t.Fatal("未收到列表响应", cmd)
			return notice{}
		}
	}
	first := click("/history")
	if first.msg != 0 || !strings.Contains(first.text, "共 9 条 · 第 1/2 页") || strings.Contains(first.text, "private") || !strings.Contains(first.text, "…") || first.keys[0][0][1] != "/detail 9 /history 1" {
		t.Fatal(first)
	}
	last := click(first.keys[2][0][1])
	if last.msg != 99 || !strings.Contains(last.text, "海边相册 · 共 2 个文件") || last.keys[1][0][1] != "/history 1" {
		t.Fatal(last)
	}
	detail := click(last.keys[0][0][1])
	if detail.msg != 99 || !strings.Contains(detail.text, "#1 · 下载完成") || click(detail.keys[len(detail.keys)-1][0][1]).text != last.text {
		t.Fatal(detail)
	}
	if click("/history 9999").text != last.text || click("/detail 10 /history 1").text != "任务不存在" {
		t.Fatal("页码或权限校验错误")
	}
	if n := click("/tasks"); !strings.Contains(n.text, "X 帖子 42") || n.keys[0][0][1] != "/detail 11 /tasks 1" {
		t.Fatal(n)
	}
	delete(a.jobs, 11)
	if !strings.Contains(click("/tasks 1").text, "暂时没有") {
		t.Fatal("空列表")
	}
}

func TestWaitingBar(t *testing.T) {
	j := &Task{State: "downloading", Started: 100, Bytes: 1024, Speed: 128, Items: []transfer.Item{{Name: "demo.mp4"}}}
	for _, step := range []int64{0, 1, 4, 7, 8} {
		text := progressAt(j, 100+step*3, 3)
		pos := 4 * min(step, 8-step)
		bar := strings.Repeat("░", int(pos)) + "████" + strings.Repeat("░", int(16-pos))
		if !strings.Contains(text, bar) || strings.ContainsAny(text, "%") || strings.Contains(text, "预计剩余") || !strings.Contains(text, "已下载 1.0 KB") || !strings.Contains(text, "耗时") {
			t.Fatal(text)
		}
	}
	j.State = "completed"
	if strings.Contains(progressAt(j, 130, 3), "████") {
		t.Fatal("终态仍在等待")
	}
}
