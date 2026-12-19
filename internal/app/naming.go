package app

import (
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"tg-x/internal/fileutil"
)

type NameChoice struct{ Mode, Text string }
type NamePrompt struct {
	Expires                                   int64
	Step, Draft, Original, Suggested, Default string
	Folder                                    bool
}

var errName = errors.New("等待命名")

func (j *Task) replyID() int64 {
	if j.Input == 0 || j.Group == 0 || len(j.Items) == 0 {
		return j.Input
	}
	for _, it := range j.Items {
		if strings.TrimSpace(it.Caption) != "" {
			return it.Message
		}
	}
	return j.Items[0].Message
}

func (j *Task) nameCandidate(mode string) string {
	candidate := *j
	candidate.Items = slices.Clone(j.Items)
	candidate.Choice = NameChoice{Mode: mode}
	candidate.naming()
	n := candidate.Items[0].Name
	if len(j.Items) > 1 {
		n += fmt.Sprintf(" 等 %d 项", len(j.Items))
	}
	return n
}

// 仅在相册收齐或 X 元数据解析完成后询问。决定持久化后，重试和重复确认均不再询问。
func (j *Task) askName() bool {
	if j.Policy.Ask != "ask" || j.Choice.Mode != "" || len(j.Items) == 0 || j.Dir != "" {
		return false
	}
	for _, it := range j.Items {
		if c := fileutil.Caption(it.Caption); c != "" {
			j.Title = c
			break
		}
	}
	if j.Title == "" {
		return false
	}
	j.Prompt = &NamePrompt{Expires: now() + 300, Step: "choose", Original: j.nameCandidate("original"), Suggested: j.nameCandidate("caption"), Default: j.nameCandidate("default"), Folder: len(j.Items) > 1 && j.Policy.Group == "on"}
	return true
}
func (j *Task) promptText() string {
	p := j.Prompt
	msg := fmt.Sprintf("#%d · 请选择保存名称\n📁 %s · %d 个文件\n说明 · %s\n原名 · %s\n说明命名 · %s\n默认 · %s", j.ID, j.Target.Name, len(j.Items), j.Title, p.Original, p.Suggested, p.Default)
	if p.Step == "input" {
		msg += "\n\n请回复本条消息，输入自定义名称。扩展名会自动保留。"
	}
	if p.Step == "scope" {
		msg += "\n\n自定义名称 · " + p.Draft + "\n请选择应用范围。"
	}
	return msg + fmt.Sprintf("\n%d 分钟内未选择将使用默认规则。", max(1, (p.Expires-now()+59)/60))
}
func (j *Task) promptKeys() buttons {
	btn := func(label, mode string) [2]string { return [2]string{label, fmt.Sprintf("/name %d %s", j.ID, mode)} }
	keys := buttons{{btn("保留原名", "original"), btn("使用说明", "caption")}, {btn("自定义名称", "input")}}
	if j.Prompt.Step == "scope" {
		keys = buttons{{btn("仅目录", "folder"), btn("仅文件", "file"), btn("目录和文件", "both")}, {btn("重新输入", "input")}}
	}
	return append(keys, [][2]string{btn("使用默认规则", "default"), {"取消", fmt.Sprintf("/cancel %d", j.ID)}})
}

func (a *App) chooseName(id, owner int64, choice NameChoice) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	j := a.jobs[id]
	if j == nil || owner != 0 && j.User != owner || j.State != "naming" || j.Prompt == nil || now() >= j.Prompt.Expires {
		return errors.New("命名选择已处理或过期")
	}
	if !a.allowed(j) {
		return revoked
	}
	next := *j
	p := *j.Prompt
	next.Prompt = &p
	switch choice.Mode {
	case "input":
		p.Step = "input"
		p.Draft = ""
	case "draft", "folder", "file", "both":
		if choice.Mode == "draft" && p.Step != "input" {
			return errors.New("请先选择自定义名称")
		}
		if (choice.Mode == "folder" || choice.Mode == "both") && !p.Folder {
			return errors.New("当前任务没有独立目录")
		}
		if choice.Text == "" && p.Step == "scope" {
			choice.Text = p.Draft
		}
		value := strings.Trim(choice.Text, " .\r\n\t")
		if value == "" {
			return errors.New("名称不能为空")
		}
		if len(j.Items) == 1 {
			ext := path.Ext(j.Items[0].Name)
			if ext != "" && strings.EqualFold(path.Ext(value), ext) {
				value = strings.TrimSuffix(value, path.Ext(value))
			}
		}
		choice.Text = fileutil.Shorten(fileutil.Filename(value), 180)
		if choice.Mode == "draft" {
			if p.Folder {
				p.Step = "scope"
				p.Draft = choice.Text
				break
			}
			choice.Mode = "file"
		}
		next.finishName(choice)
	case "original", "caption", "default":
		next.finishName(NameChoice{Mode: choice.Mode})
	default:
		return errors.New("无效的命名方式")
	}
	if err := a.persist(&next); err != nil {
		return err
	}
	*j = next
	a.notify(j, true)
	return nil
}
func (j *Task) finishName(c NameChoice) {
	j.Choice = c
	j.Prompt = nil
	j.State = "queued"
	j.Next = 0
}

func (a *App) nameReply(ev event) bool {
	if ev.Reply == 0 || len(ev.Items) > 0 {
		return false
	}
	a.mu.Lock()
	var id int64
	for _, j := range a.jobs {
		if j.User == ev.User && j.Notify == ev.Reply && j.State == "naming" && j.Prompt != nil && j.Prompt.Step == "input" {
			id = j.ID
			break
		}
	}
	a.mu.Unlock()
	if id == 0 {
		return false
	}
	if err := a.chooseName(id, ev.User, NameChoice{"draft", ev.Text}); err != nil {
		a.mu.Lock()
		if a.bridge != nil {
			a.bridge.push(notice{user: ev.User, text: err.Error()})
		}
		a.mu.Unlock()
	}
	return true
}
func (a *App) nameRoute(w http.ResponseWriter, r *http.Request) {
	var c NameChoice
	if !read(w, r, &c) {
		return
	}
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err := a.chooseName(id, 0, c); err != nil {
		reject(w, err)
		return
	}
	reply(w, true)
}
