package app

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/telegram/message/unpack"
	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"golang.org/x/net/proxy"

	"tg-x/internal/config"
	"tg-x/internal/transfer"
)

// 会话使用 SQLite 原子替换，避免连接中断时覆盖半个授权密钥文件。
type botSession struct {
	db  *sql.DB
	bot string
}

func (s botSession) LoadSession(ctx context.Context) ([]byte, error) {
	var data []byte
	err := s.db.QueryRowContext(ctx, "SELECT body FROM bot_sessions WHERE bot=?", s.bot).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, session.ErrNotFound
	}
	return data, err
}

func (s botSession) StoreSession(ctx context.Context, data []byte) error {
	_, err := s.db.ExecContext(ctx, "INSERT OR REPLACE INTO bot_sessions VALUES (?,?)", s.bot, data)
	return err
}

type Bot struct {
	stream func(context.Context, int64, transfer.Item, io.Writer) error
	out    chan notice
	fetch  func(context.Context, int64, transfer.Item, string) error
}

type notice struct {
	photo                []byte
	user, id, msg, reply int64
	text                 string
	keys                 buttons
	force                bool
	interval             time.Duration
	random               int64
}

func (b *Bot) push(n notice) {
	select {
	case b.out <- n:
	default:
	}
}

func markup(keys buttons) tg.ReplyMarkupClass {
	if len(keys) == 0 {
		return nil
	}
	kb := &tg.ReplyInlineMarkup{}
	for _, row := range keys {
		r := tg.KeyboardInlineButtonRow{}
		for _, btn := range row {
			r.Buttons = append(r.Buttons, tg.KeyboardInlineButton{Text: btn[0], Type: &tg.InlineButtonTypeCallback{Data: []byte(btn[1])}})
		}
		kb.Rows = append(kb.Rows, r)
	}
	return kb
}

func (a *App) send(ctx context.Context, api *tg.Client, n notice) (int64, error) {
	peer := &tg.InputPeerUser{UserID: n.user}
	a.db.QueryRowContext(ctx, "SELECT hash FROM peers WHERE user=?", n.user).Scan(&peer.AccessHash)
	if len(n.photo) > 0 {
		file, err := uploader.NewUploader(api).FromBytes(ctx, "preview.jpg", n.photo)
		if err != nil {
			return 0, err
		}
		id, err := unpack.MessageID(api.MessagesSendMedia(ctx, &tg.MessagesSendMediaRequest{Peer: peer, Media: &tg.InputMediaUploadedPhoto{File: file}, Message: n.text, RandomID: n.random}))
		return int64(id), err
	}
	if n.msg != 0 {
		_, err := api.MessagesEditMessage(ctx, &tg.MessagesEditMessageRequest{Peer: peer, ID: int(n.msg), Message: n.text, ReplyMarkup: markup(n.keys), NoWebpage: true})
		return n.msg, err
	}
	req := &tg.MessagesSendMessageRequest{Peer: peer, Message: n.text, RandomID: n.random, ReplyMarkup: markup(n.keys), NoWebpage: true}
	if n.reply > 0 {
		req.ReplyTo = &tg.InputReplyToMessage{ReplyToMsgID: int(n.reply)}
	}
	id, e := unpack.MessageID(api.MessagesSendMessage(ctx, req))
	if n.reply > 0 && tgerr.Is(e, "REPLY_MESSAGE_ID_INVALID", "MESSAGE_ID_INVALID", "REPLY_TO_INVALID") {
		// 编码过程中会设置 flags，回退必须使用全新的请求。
		id, e = unpack.MessageID(api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{Peer: peer, Message: n.text, RandomID: n.random, ReplyMarkup: markup(n.keys), NoWebpage: true}))
	}
	return int64(id), e
}

type pendingNotice struct {
	notice
	due     time.Time
	retries int
}

type messageState struct {
	last time.Time
	msg  int64
}

// 相同任务只保留最新进度。限流期间仍接收更新，终态不受普通进度节流影响。
func (a *App) notifier(ctx context.Context, b *Bot, send func(context.Context, notice) (int64, error)) {
	states := map[int64]messageState{}
	queue := map[int64]pendingNotice{}
	var serial int64
	var floodUntil time.Time
	tick := time.NewTicker(60 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case n := <-b.out:
			key := n.id
			if key == 0 {
				serial--
				key = serial
			}
			old, exists := queue[key]
			if !exists && len(queue) >= 1024 {
				continue
			}
			if exists && old.force && !n.force {
				continue
			}
			var buf [8]byte
			rand.Read(buf[:])
			n.random = int64(binary.LittleEndian.Uint64(buf[:]))
			if exists {
				n.random = old.random
			}
			due := time.Now()
			if !n.force && key > 0 {
				due = states[key].last.Add(n.interval)
			}
			queue[key] = pendingNotice{notice: n, due: due}
		case t := <-tick.C:
			if t.Before(floodUntil) {
				continue
			}
			var selected int64
			for k, q := range queue {
				if !q.due.After(t) && (selected == 0 || q.due.Before(queue[selected].due)) {
					selected = k
				}
			}
			if selected == 0 {
				continue
			}
			q := queue[selected]
			delete(queue, selected)
			if state := states[selected]; state.msg != 0 {
				q.msg = state.msg
			}
			req, cancel := context.WithTimeout(ctx, 15*time.Second)
			id, e := send(req, q.notice)
			cancel()
			if d, ok := tgerr.AsFloodWait(e); ok {
				floodUntil = time.Now().Add(d + time.Second)
				queue[selected] = q
				continue
			}
			if e != nil && !tgerr.Is(e, "MESSAGE_NOT_MODIFIED") {
				if !tgerr.Is(e, "MESSAGE_ID_INVALID", "MESSAGE_EDIT_TIME_EXPIRED", "USER_IS_BLOCKED", "INPUT_USER_DEACTIVATED") && q.retries < 2 {
					q.retries++
					q.due = time.Now().Add(time.Second << q.retries)
					queue[selected] = q
				}
				continue
			}
			if selected > 0 {
				states[selected] = messageState{last: t, msg: id}
				if q.msg == 0 && id != 0 {
					a.mu.Lock()
					if j := a.jobs[selected]; j != nil {
						j.Notify = id
						a.persist(j)
					}
					a.mu.Unlock()
				}
				if len(states) > 1024 {
					for k, state := range states {
						if t.Sub(state.last) > time.Minute {
							delete(states, k)
						}
					}
				}
			}
		}
	}
}

func (a *App) telegram(ctx context.Context) {
	delay := time.Second
	for ctx.Err() == nil {
		a.mu.Lock()
		c := a.cfg
		c.Proxy = a.effectiveProxy()
		a.mu.Unlock()
		if c.APIID > 0 {
			started := time.Now()
			err := a.connect(ctx, c)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				a.mu.Lock()
				a.status = "连接失败"
				a.mu.Unlock()
				reason := "请检查网络及登录凭证"
				if rpc, ok := tgerr.As(err); ok {
					reason = rpc.Type
				}
				a.log("Telegram 连接失败 · %s", reason)
				delay = min(30*time.Second, delay*2)
				if d, ok := tgerr.AsFloodWait(err); ok {
					delay = d + time.Second
				}
			} else {
				delay = time.Second
			}
			if _, flood := tgerr.AsFloodWait(err); !flood && time.Since(started) > time.Minute {
				delay = time.Second
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func (a *App) connect(parent context.Context, c config.Config) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	dispatcher := tg.NewUpdateDispatcher()
	botID := strings.Split(c.Token, ":")[0]
	opts := telegram.Options{SessionStorage: botSession{a.db, botID}, UpdateHandler: dispatcher, AllowCDN: true}
	if c.Proxy != "" {
		u, e := url.Parse(c.Proxy)
		if e != nil {
			return e
		}
		d, e := proxy.FromURL(u, &net.Dialer{Timeout: 10 * time.Second})
		if e != nil {
			return e
		}
		p, ok := d.(proxy.ContextDialer)
		if !ok {
			return errors.New("代理不支持超时控制")
		}
		opts.Resolver = dcs.Plain(dcs.PlainOptions{Dial: p.DialContext})
	}
	client := telegram.NewClient(c.APIID, c.Hash, opts)
	b := &Bot{out: make(chan notice, 1024)}
	b.stream = func(task context.Context, user int64, it transfer.Item, out io.Writer) error {
		transferCtx, stop := context.WithTimeout(task, 24*time.Hour)
		defer stop()
		detach := context.AfterFunc(ctx, stop)
		defer detach()
		return transfer.StreamTelegram(transferCtx, client, user, it, 0, out)
	}
	b.fetch = func(task context.Context, user int64, it transfer.Item, tmp string) error {
		transferCtx, stop := context.WithTimeout(task, 24*time.Hour)
		defer stop()
		detach := context.AfterFunc(ctx, stop)
		defer detach()
		return transfer.DownloadTelegram(transferCtx, client, a.root, user, it, tmp)
	}
	remember := func(e tg.Entities, id int64) {
		if u := e.Users[id]; u != nil && u.AccessHash != 0 && !u.Min {
			if _, err := a.db.Exec("INSERT OR REPLACE INTO peers VALUES(?,?)", id, u.AccessHash); err != nil {
				a.log("会话保存失败 %v", err)
			}
		}
	}
	dispatcher.OnNewMessage(func(_ context.Context, e tg.Entities, up *tg.UpdateNewMessage) error {
		m, ok := up.Message.(*tg.Message)
		if !ok || m.Out {
			return nil
		}
		p, ok := m.PeerID.(*tg.PeerUser)
		if !ok {
			return nil
		}
		remember(e, p.UserID)
		ev := event{User: p.UserID, Msg: int64(m.ID), Text: m.Message}
		if reply, ok := m.ReplyTo.(*tg.MessageReplyHeader); ok {
			ev.Reply = int64(reply.ReplyToMsgID)
		}
		if it, ok := transfer.Attachment(m); ok {
			ev.Items = []transfer.Item{it}
			ev.Group = m.GroupedID
		}
		a.message(b, ev)
		return nil
	})
	dispatcher.OnBotCallbackQuery(func(call context.Context, e tg.Entities, up *tg.UpdateBotCallbackQuery) error {
		p, ok := up.Peer.(*tg.PeerUser)
		if !ok || p.UserID != up.UserID {
			return nil
		}
		remember(e, p.UserID)
		a.message(b, event{User: up.UserID, CallbackMsg: int64(up.MsgID), Text: string(up.Data)})
		_, err := client.API().MessagesSetBotCallbackAnswer(call, &tg.MessagesSetBotCallbackAnswerRequest{QueryID: up.QueryID})
		return err
	})
	a.mu.Lock()
	a.status = "连接中"
	a.mu.Unlock()
	defer func() { a.mu.Lock(); a.bridge = nil; a.status = "离线"; a.mu.Unlock() }()
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				a.mu.Lock()
				n := a.cfg
				n.Proxy = a.effectiveProxy()
				a.mu.Unlock()
				if n.APIID != c.APIID || n.Token != c.Token || n.Hash != c.Hash || n.Proxy != c.Proxy {
					cancel()
					return
				}
			}
		}
	}()
	err := client.Run(ctx, func(run context.Context) error {
		status, e := client.Auth().Status(run)
		if e != nil {
			return e
		}
		if !status.Authorized {
			if _, e = client.Auth().Bot(run, c.Token); e != nil {
				return e
			}
		}
		me, e := client.Self(run)
		if e != nil {
			return e
		}
		if !me.Bot || strconv.FormatInt(me.ID, 10) != botID {
			return errors.New("机器人身份与 Token 不符")
		}
		a.mu.Lock()
		a.bridge = b
		a.status = "在线"
		a.mu.Unlock()
		a.log("Telegram 已连接 · @%s", me.Username)
		a.notifier(run, b, func(ctx context.Context, n notice) (int64, error) { return a.send(ctx, client.API(), n) })
		return run.Err()
	})
	if ctx.Err() != nil {
		return nil
	}
	return err
}
