package app

import (
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"tg-x/internal/config"
	"tg-x/internal/fileutil"
	"tg-x/internal/transfer"
)

type event struct {
	Deep                                 bool
	User, Msg, Group, Reply, CallbackMsg int64
	Text                                 string
	Items                                []transfer.Item
}

type buttons [][][2]string

var menu = buttons{{{"下载任务", "/tasks"}, {"下载记录", "/history"}}, {{"存储目录", "/storage"}, {"个人设置", "/settings"}}, {{"使用帮助", "/help"}}}

func (a *App) message(b *Bot, ev event) {
	send := func(text string, keys buttons) { b.push(notice{user: ev.User, text: text, keys: keys}) }
	a.mu.Lock()
	cfg := a.cfg
	u, ok := cfg.User(ev.User)
	a.mu.Unlock()
	if !ok {
		send(fmt.Sprintf("尚未授权，请将你的 Telegram ID %d 发给管理员。", ev.User), nil)
		return
	}
	if a.nameReply(ev) {
		return
	}
	fields := strings.Fields(ev.Text)
	cmd, arg := "", ""
	if len(fields) > 0 {
		cmd = strings.Split(fields[0], "@")[0]
	}
	if len(fields) > 1 {
		arg = fields[1]
	}
	id, _ := strconv.ParseInt(arg, 10, 64)
	if len(ev.Items) > 0 {
		cmd = ""
	}
	switch cmd {
	case "/deep":
		ev.Deep, ev.Text = true, arg
		if len(fields) != 2 {
			send("请使用 /deep 网页链接", nil)
			return
		}
		if _, err := a.submit(ev, false); err != nil {
			send(err.Error(), menu)
		}
	case "/media":
		a.mediaMessage(b, ev, id, fields)
	case "/name":
		if len(fields) == 3 {
			if err := a.chooseName(id, ev.User, NameChoice{Mode: fields[2]}); err != nil {
				send(err.Error(), nil)
			}
		}
	case "/pick":
		a.mu.Lock()
		if u, ok := a.cfg.User(ev.User); ok && id >= 1 && id <= int64(len(u.Allowed)) && len(fields) == 3 && fields[2] == strconv.Itoa(a.cfg.Version) {
			c := a.cfg
			c.Users = append([]config.User(nil), c.Users...)
			for i, v := range c.Users {
				if v.ID == ev.User {
					c.Users[i].Default = u.Allowed[id-1]
				}
			}
			if e := a.save(c); e == nil {
				send("当前目录 · "+u.Allowed[id-1], menu)
			} else {
				send("设置保存失败", nil)
			}
		} else {
			send("目录已更新，请重新选择", menu)
		}
		a.mu.Unlock()
	case "/settings", "/pref":
		var args []string
		if cmd == "/pref" {
			args = fields[1:]
		}
		send(a.personal(ev.User, args))
	case "/filemode":
		send("文件命名", buttons{
			{{"原名优先", "/pref file original"}, {"任务编号 + 原名", "/pref file sequence"}},
			{{"说明优先", "/pref file caption"}, {"来源编号", "/pref file source"}},
		})
	case "/foldermode":
		send("目录命名", buttons{{{"说明优先", "/pref folder caption"}, {"日期加说明", "/pref folder date"}, {"来源编号", "/pref folder source"}}})
	case "/xmode":
		send("公开解析提示帖子不可用或需要登录时，是否使用本人绑定的 X 账号？网络错误和限流不会使用账号。", buttons{
			{{"每次询问", "/pref x ask"}, {"自动使用", "/pref x auto"}, {"从不使用", "/pref x never"}},
			{{"返回个人设置", "/settings"}},
		})
	case "/xstatus":
		status := a.xStatus(ev.User)
		send("X 登录状态 · "+status.Status+"\n通过 /settings 选择何时使用账号。请联系管理员在网页中更新凭证。", menu)
	case "/files":
		page := 0
		if len(fields) == 3 {
			page, _ = strconv.Atoi(fields[2])
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		j := a.jobs[id]
		if j == nil || j.User != ev.User || page < 0 || page > max(0, len(j.Items)-1)/8 {
			send("任务或页码无效", nil)
			return
		}
		var actions [][2]string
		if page > 0 {
			actions = append(actions, [2]string{"上一页", fmt.Sprintf("/files %d %d", id, page-1)})
		}
		if (page+1)*8 < len(j.Items) {
			actions = append(actions, [2]string{"下一页", fmt.Sprintf("/files %d %d", id, page+1)})
		}
		keys := buttons{{{"返回任务", fmt.Sprintf("/detail %d", id)}}}
		if len(actions) > 0 {
			keys = append(keys, actions)
		}
		send(fmt.Sprintf("#%d · 文件详情 · 第 %d 页\n%s\n%s", id, page+1, j.displayDir(), fileLines(j, page*8, 8, true)), keys)
	case "/storage":
		var keys buttons
		for i, name := range u.Allowed {
			if name == u.Default {
				name = "✓ " + name
			}
			keys = append(keys, [][2]string{{name, fmt.Sprintf("/pick %d %d", i+1, cfg.Version)}})
		}
		send("选择默认存储目录，已提交任务不受影响。", keys)
	case "/start", "/menu", "/help":
		send("TG-X · 当前目录 "+u.Default+"\n\n发送文件、相册、X 帖子或网页链接即可保存。\n/deep 网址 深度解析网页\n/settings 个人设置\n/storage 切换目录\n/tasks 下载任务\n/history 下载记录", menu)
	case "/history", "/tasks":
		page := 1
		var edit int64
		// 从完成通知首次打开列表时另发消息，仅翻页和返回时编辑列表。
		if arg != "" {
			page, _ = strconv.Atoi(arg)
			edit = ev.CallbackMsg
		}
		a.mu.Lock()
		text, keys := taskList(a.ordered(ev.User), cmd, page)
		a.mu.Unlock()
		b.push(notice{user: ev.User, msg: edit, text: text, keys: keys})
	case "/detail":
		a.mu.Lock()
		defer a.mu.Unlock()
		j := a.jobs[id]
		if j == nil || j.User != ev.User {
			send("任务不存在", nil)
			return
		}
		keys := taskKeys(j)
		var edit int64
		if len(fields) == 4 && (fields[2] == "/history" || fields[2] == "/tasks") {
			if page, err := strconv.Atoi(fields[3]); err == nil && page > 0 {
				keys = append(keys, [][2]string{{"返回列表", fmt.Sprintf("%s %d", fields[2], page)}})
				edit = ev.CallbackMsg
			}
		}
		b.push(notice{user: ev.User, msg: edit, text: progressAt(j, now(), cfg.Interval), keys: keys})
	case "/xuse", "/skip", "/copy", "/fill", "/retry", "/cancel", "/force":
		if id > 0 {
			if err := a.action(id, ev.User, cmd[1:]); err != nil {
				send(err.Error(), nil)
			}
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		var keys buttons
		for _, j := range a.ordered(ev.User) {
			if j.done() != (cmd == "/retry") {
				continue
			}
			if cmd == "/retry" && (j.State == "completed" || j.State == "skipped") {
				continue
			}
			op := "/detail"
			if cmd == "/cancel" || cmd == "/retry" {
				op = cmd
			}
			keys = append(keys, [][2]string{{fmt.Sprintf("#%d · %s · %s", j.ID, states[j.State], j.Target.Name), fmt.Sprintf("%s %d", op, j.ID)}})
			if len(keys) == 10 {
				break
			}
		}
		if len(keys) == 0 {
			send("暂时没有匹配的任务", menu)
		} else {
			send("选择任务", keys)
		}
	default:
		if _, err := a.submit(ev, false); err != nil {
			send(err.Error(), menu)
		}
	}
}

var states = map[string]string{"media_select": "等待媒体选择", "xconfirm": "等待确认使用 X 账号", "naming": "等待命名", "uploading": "远程传输中", "verifying": "校验中", "existing": "已存在", "missing": "缺失", "decision": "发现重复文件，等待选择", "skipped": "已跳过", "queued": "等待下载", "resolving": "解析中", "downloading": "正在下载", "processing": "处理中", "waiting": "等待重试", "completed": "下载完成", "partial": "部分成功", "cancelled": "已取消", "cancelling": "取消中", "failed": "下载失败"}

func size(n int64) string {
	v := float64(n)
	for _, s := range []string{"B", "KB", "MB", "GB", "TB"} {
		if v < 1024 || s == "TB" {
			return fmt.Sprintf("%.1f %s", v, s)
		}
		v /= 1024
	}
	return ""
}

func fileLines(j *Task, start, limit int, full bool) string {
	var lines []string
	for i := start; i < min(start+limit, len(j.Items)); i++ {
		it := j.Items[i]
		status, n := j.itemStatus(i)
		mark := map[string]string{"existing": "📦", "missing": "⬜", "completed": "✅", "skipped": "⏭", "failed": "❌", "downloading": "⬇️", "uploading": "☁️", "verifying": "🔎", "processing": "💾", "queued": "⏳", "cancelled": "⛔"}[status]
		info := states[status]
		if it.Size > 0 {
			info = size(it.Size)
		}
		if status == "downloading" || status == "uploading" {
			if it.Size > 0 {
				info = fmt.Sprintf("%.1f%%", min(100, float64(n)*100/float64(it.Size)))
			} else {
				info = size(n)
			}
		}
		if status == "existing" {
			info = "已有 " + size(j.Conflict.Sizes[i])
		}
		if status == "failed" {
			info = fileutil.Shorten(it.Error, 100)
			if info == "" {
				info = "未完成"
			}
		}
		if status == "skipped" || status == "cancelled" {
			info = states[status]
		}
		name := fileutil.Shorten(it.Name, 90)
		if full {
			name = it.Name
		}
		lines = append(lines, fmt.Sprintf("%s %02d. %s · %s", mark, i+1, name, info))
	}
	return strings.Join(lines, "\n")
}

func transferBar(j *Task, got, total, timestamp int64, interval int) string {
	if total > 0 {
		percent := min(100, 100*float64(got)/float64(total))
		n := int(percent / 5)
		return fmt.Sprintf("\n%s%s %.1f%%\n%s / %s", strings.Repeat("█", n), strings.Repeat("░", 20-n), percent, size(got), size(total))
	}
	// 未知总量时按刷新周期左右移动，不推算百分比。
	frame := int(max(0, timestamp-j.Started) / int64(max(1, interval)) % 8)
	pos := 4 * min(frame, 8-frame)
	label := "已下载"
	if j.State == "uploading" {
		label = "已传输"
	}
	return fmt.Sprintf("\n%s████%s\n%s %s", strings.Repeat("░", pos), strings.Repeat("░", 16-pos), label, size(got))
}

func progressAt(j *Task, timestamp int64, interval int) string {
	if j.Web != nil {
		if j.State == "media_select" {
			return j.mediaText()
		}
		if j.State == "resolving" && len(j.Items) == 0 {
			if j.Web.Browsing {
				return fmt.Sprintf("#%d · 正在使用 Chromium 深度解析网页…", j.ID)
			}
			return fmt.Sprintf("#%d · 正在轻量解析网页媒体…", j.ID)
		}
	}
	if j.State == "naming" && j.Prompt != nil {
		return j.promptText()
	}
	got, total, count := j.totals()
	text := fmt.Sprintf("#%d · %s\n📁 %s", j.ID, states[j.State], j.displayDir())
	if j.State == "xconfirm" {
		return text + "\n" + j.Link + "\n公开访问未能获取媒体。是否使用你绑定的 X 账号重试？仅本任务有效，24 小时未选择将取消。共享目录中的文件对其他使用者可见。"
	}
	if delay := j.Next - timestamp; j.State == "waiting" && delay > 0 {
		text += fmt.Sprintf("\n%d 秒后重试", delay)
	}
	if c := j.Conflict; c != nil && j.State == "decision" {
		return text + fmt.Sprintf("\n共 %d 个文件 · 已存在 %d 个 · 缺少 %d 个\n已有位置 %s\n上次保存 %s UTC\n请在 24 小时内选择处理方式。", len(j.Items), c.Existing, len(j.Items)-c.Existing, fileutil.Shorten(c.Directory, 300), time.Unix(c.At, 0).UTC().Format("2006-01-02 15:04"))
	}
	if len(j.Items) == 1 {
		text += "\n📄 " + j.Items[0].Name
	} else if len(j.Items) > 1 {
		text += fmt.Sprintf("\n📦 %d/%d 个文件", count, len(j.Items))
	}
	if len(j.Items) > 0 && (j.State == "downloading" || j.State == "uploading") {
		text += transferBar(j, got, total, timestamp, interval)
	}
	if !j.done() && len(j.Items) > 1 {
		start := max(0, min(j.Current-4, len(j.Items)-10))
		text += "\n\n" + fileLines(j, start, 10, false)
		if len(j.Items) > 10 {
			text += "\n更多文件请查看详情"
		}
	}
	transferred := got
	if j.done() {
		var success, failed, skipped, photos, videos int
		for i, it := range j.Items {
			state, _ := j.itemStatus(i)
			switch state {
			case "completed":
				success++
			case "skipped":
				skipped++
				if it.Path != "" {
					transferred -= it.Size
				}
			case "failed":
				failed++
			}
			switch strings.ToLower(path.Ext(it.Name)) {
			case ".jpeg", ".jpg", ".webp", ".gif", ".png", ".avif":
				photos++
			case ".mp4", ".mov", ".webm", ".avi", ".mkv":
				videos++
			}
		}
		if len(j.Items) > 1 && photos+videos > 0 {
			text += fmt.Sprintf("\n图片 %d · 视频 %d", photos, videos)
		}
		text += fmt.Sprintf("\n成功 %d · 失败 %d · 跳过 %d\n已保存 %s", success, failed, skipped, size(transferred))
		if failed > 0 {
			n := 0
			for _, it := range j.Items {
				if it.Error != "" && n < 4 {
					text += "\n❌ " + fileutil.Shorten(it.Name, 90) + " · " + fileutil.Shorten(it.Error, 120)
					n++
				}
			}
		}
	}
	if j.Started > 0 {
		end := j.Finished
		if end == 0 {
			end = timestamp
		}
		elapsed := max(int64(1), end-j.Started)
		text += fmt.Sprintf("\n⏱ 耗时 %s", time.Duration(elapsed)*time.Second)
		if j.Speed > 0 {
			text += " · ⚡ " + size(j.Speed) + "/s"
			if !j.done() && total > got {
				text += fmt.Sprintf("\n预计剩余 %s", time.Duration((total-got)/j.Speed)*time.Second)
			}
		} else if j.done() && transferred > 0 {
			text += " · 均速 " + size(transferred/elapsed) + "/s"
		}
	}
	if j.Error != "" && !strings.Contains(text, fileutil.Shorten(j.Error, 120)) {
		text += "\n" + fileutil.Shorten(j.Error, 300)
	}
	return text
}

func taskKeys(j *Task) buttons {
	if j.State == "media_select" && j.Web != nil {
		return j.mediaKeys()
	}
	if j.State == "naming" && j.Prompt != nil {
		return j.promptKeys()
	}
	id := strconv.FormatInt(j.ID, 10)
	if j.State == "xconfirm" {
		return buttons{{{"使用我的 X 账号重试", "/xuse " + id}, {"取消", "/cancel " + id}}}
	}
	detail := [2]string{"文件详情", "/files " + id + " 0"}
	if j.State == "decision" && j.Conflict != nil {
		keys := buttons{{{"跳过下载", "/skip " + id}, {"另存一份", "/copy " + id}}}
		if j.Conflict.Fill {
			keys = append(keys, [][2]string{{"补齐缺失文件", "/fill " + id}})
		}
		return append(keys, [][2]string{detail})
	}
	if !j.done() {
		return buttons{{detail, {"取消下载", "/cancel " + id}}}
	}
	keys := buttons{{detail, {"下载记录", "/history"}}}
	if j.State == "completed" || j.State == "skipped" {
		return append(keys, [][2]string{{"重新下载", "/force " + id}})
	}
	return append(keys, [][2]string{{"重试未完成文件", "/retry " + id}})
}

func (a *App) personal(id int64, args []string) (string, buttons) {
	a.mu.Lock()
	defer a.mu.Unlock()
	c := a.cfg
	u, ok := c.User(id)
	if !ok {
		return "没有权限", nil
	}
	if len(args) > 0 {
		p := u.Prefs
		switch args[0] {
		case "reset":
			p = config.Preferences{}
			u.XAccess = ""
		case "x":
			if len(args) != 2 || args[1] != "ask" && args[1] != "auto" && args[1] != "never" {
				return "设置无效", nil
			}
			u.XAccess = args[1]
		case "group", "file", "folder", "ask":
			if len(args) != 2 {
				return "设置无效", nil
			}
			switch args[0] {
			case "ask":
				p.Ask = args[1]
			case "group":
				p.Group = args[1]
			case "file":
				p.File = args[1]
			case "folder":
				p.Folder = args[1]
			}
		default:
			return "设置无效", nil
		}
		u.Prefs = p
		if err := a.savePersonal(u); err != nil {
			return "设置保存失败", nil
		}
		c = a.cfg
	}
	p := c.Preferences(id)
	group, other := "开启", "off"
	if p.Group == "off" {
		group, other = "关闭", "on"
	}
	names := map[string]string{"original": "原名优先", "sequence": "任务编号 + 原名", "caption": "说明优先", "source": "来源编号", "date": "日期加说明"}
	status := a.xStatus(id)
	mode := map[string]string{"": "每次询问", "ask": "每次询问", "auto": "自动使用", "never": "从不使用"}[u.XAccess]
	text := fmt.Sprintf("个人设置\n存储目录 · %s\n分组保存 · %s\n文件命名 · %s\n目录命名 · %s\nX 登录状态 · %s\n归档设置仅影响新任务。", u.Default, group, names[p.File], names[p.Folder], status.Status)
	askLabel, askValue := "有说明时询问", "auto"
	if p.Ask != "ask" {
		askLabel = "默认命名"
		askValue = "ask"
	}
	return text, buttons{{{"使用 X 账号 · " + mode, "/xmode"}}, {{"下载前 · " + askLabel, "/pref ask " + askValue}}, {{"存储目录", "/storage"}, {"切换分组保存", "/pref group " + other}}, {{"文件命名", "/filemode"}, {"目录命名", "/foldermode"}}, {{"X 账号状态", "/xstatus"}}, {{"恢复默认设置", "/pref reset"}, {"返回", "/menu"}}}
}

func (a *App) notify(j *Task, force bool) {
	if a.bridge == nil {
		return
	}
	a.bridge.push(notice{reply: j.replyID(), id: j.ID, user: j.User, msg: j.Notify, text: progressAt(j, now(), a.cfg.Interval), keys: taskKeys(j), force: force, interval: time.Duration(a.cfg.Interval) * time.Second})
}
