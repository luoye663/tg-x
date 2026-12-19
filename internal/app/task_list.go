package app

import (
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"tg-x/internal/fileutil"
)

func listTitle(j *Task) string {
	if len(j.Items) == 0 {
		if j.Web != nil {
			return webOrigin(j.Link) + " " + fileutil.Shorten(j.Web.Title, 90)
		}
		if j.Source == "X" {
			return "X 帖子 " + path.Base(j.Link)
		}
		return fmt.Sprintf("任务 #%d", j.ID)
	}
	title := j.Items[0].Name
	if len(j.Items) > 1 {
		if j.Dir != "" && j.Dir != j.Target.Path {
			title = path.Base(j.Dir)
		} else if j.Title != "" {
			title = j.Title
		}
	}
	title = strings.Join(strings.Fields(title), " ")
	if len(title) > 100 {
		title = fileutil.Shorten(title, 100) + "…"
	}
	if len(j.Items) > 1 {
		title += fmt.Sprintf(" · 共 %d 个文件", len(j.Items))
	}
	return title
}

var listIcons = map[string]string{
	"media_select": "🎬",
	"completed":    "✅", "failed": "❌", "partial": "⚠️", "skipped": "⏭", "cancelled": "⛔",
	"downloading": "⬇️", "uploading": "☁️", "verifying": "🔎", "processing": "💾",
}

// 调用方已按用户过滤并倒序排列。按钮绑定任务 ID，列表变化不会打开错误的任务。
func taskList(jobs []*Task, cmd string, page int) (string, buttons) {
	const perPage = 8
	history := cmd == "/history"
	heading := "下载任务"
	if history {
		heading = "下载记录"
	}
	var matches []*Task
	for _, j := range jobs {
		if j.done() == history {
			matches = append(matches, j)
		}
	}
	if len(matches) == 0 {
		return heading + " · 暂时没有匹配的任务", menu
	}
	pages := (len(matches) + perPage - 1) / perPage
	page = max(1, min(page, pages))
	start := (page - 1) * perPage
	var text strings.Builder
	fmt.Fprintf(&text, "📋 %s · 共 %d 条 · 第 %d/%d 页", heading, len(matches), page, pages)
	var keys buttons
	for i, j := range matches[start:min(start+perPage, len(matches))] {
		got, total, _ := j.totals()
		icon := listIcons[j.State]
		if icon == "" {
			icon = "⏳"
		}
		info := ""
		if got > 0 {
			info = " · " + size(got)
		}
		if !history && total > 0 {
			info = fmt.Sprintf(" · %.1f%%", min(100, 100*float64(got)/float64(total)))
		}
		stamp := j.Created
		if j.Finished > 0 {
			stamp = j.Finished
		}
		fmt.Fprintf(&text, "\n\n%d️⃣ %s\n%s %s%s · %s\n📁 %s · %s", i+1, listTitle(j), icon, states[j.State], info, j.Source, fileutil.Shorten(j.Target.Name, 64), time.Unix(stamp, 0).UTC().Format("01-02 15:04 UTC"))
		if i%4 == 0 {
			keys = append(keys, nil)
		}
		keys[i/4] = append(keys[i/4], [2]string{strconv.Itoa(i + 1), fmt.Sprintf("/detail %d %s %d", j.ID, cmd, page)})
	}
	var nav [][2]string
	if page > 1 {
		nav = append(nav, [2]string{"上一页", fmt.Sprintf("%s %d", cmd, page-1)})
	}
	if page < pages {
		nav = append(nav, [2]string{"下一页", fmt.Sprintf("%s %d", cmd, page+1)})
	}
	if len(nav) > 0 {
		keys = append(keys, nav)
	}
	return text.String(), keys
}
