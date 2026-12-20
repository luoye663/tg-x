package app

import (
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"tg-x/internal/config"
	"tg-x/internal/fileutil"
	"tg-x/internal/transfer"
)

// 调用方持有 mu。复制用户切片后保存，已有配置快照不会被就地修改。
func (a *App) setPreferences(id int64, p config.Preferences) error {
	u, ok := a.cfg.User(id)
	if !ok {
		return revoked
	}
	u.Prefs = p
	return a.savePersonal(u)
}

func (a *App) savePersonal(u config.User) error {
	if !u.Prefs.Valid() {
		return errors.New("设置无效")
	}
	c := a.cfg
	c.Users = slices.Clone(c.Users)
	for i := range c.Users {
		if c.Users[i].ID == u.ID {
			c.Users[i] = u
			return a.save(c)
		}
	}
	return revoked
}

func (j *Task) directory() string {
	if j.Dir != "" {
		return j.Dir
	}
	return j.Target.Path
}

func (j *Task) displayDir() string {
	if j.Dir != "" && j.Dir != j.Target.Path {
		return j.Target.Name + " / " + path.Base(j.Dir)
	}
	return j.Target.Name
}

// 询问预览和实际归档共用创建任务时的长度设置。旧任务没有快照，沿用原规则。
func (j *Task) readTitle() {
	for _, it := range j.Items {
		if c := fileutil.Caption(it.Caption); c != "" {
			if n := j.XTitleMaxLength; j.Source == "X" && n > 0 && len([]rune(c)) > n {
				c = strings.TrimRight(string([]rune(c)[:n]), " ._")
			}
			j.Title = c
			break
		}
	}
}

func (j *Task) naming() {
	if j.Policy.Group == "" {
		return
	}
	j.readTitle()
	multi := len(j.Items) > 1
	sequence := j.Policy.File == "sequence" && (j.Choice.Mode == "" || j.Choice.Mode == "default" || j.Choice.Mode == "folder")
	var taskNumber string
	var width int
	if sequence {
		taskNumber = fmt.Sprintf("%06d", j.ID)
		width = max(2, len(strconv.Itoa(len(j.Items))))
	}
	for i := range j.Items {
		it := &j.Items[i]
		if it.Original == "" && !it.Generated {
			it.Original = it.Name
		}
		ext := path.Ext(it.Name)
		if len(ext) > 24 {
			ext = ""
		}
		base := strings.TrimSuffix(it.Name, ext)
		prefix := ""
		if sequence {
			prefix = taskNumber + "_"
			if multi {
				prefix = fmt.Sprintf("%s-%0*d_", taskNumber, width, i+1)
			}
			// 重试时 Name 可能已带编号；有原名时从原名重建，避免误删原名自带的数字。
			if it.Original != "" {
				base = strings.TrimSuffix(fileutil.Filename(it.Original), ext)
			} else {
				base = strings.TrimPrefix(base, prefix)
			}
		}
		title := j.Title
		if j.Choice.Mode == "file" || j.Choice.Mode == "both" {
			title = j.Choice.Text
		}
		if multi && title != "" && !sequence {
			suffix := fmt.Sprintf("_%02d", i+1)
			title = fileutil.Shorten(title, 180-len(suffix)) + suffix
		}
		switch {
		case j.Choice.Mode == "original":
			if it.Original != "" {
				base = strings.TrimSuffix(fileutil.Filename(it.Original), ext)
			}
		case j.Choice.Mode == "caption" || j.Choice.Mode == "file" || j.Choice.Mode == "both":
			base = title
		case j.Policy.File == "source" && j.Source == "X" && it.Original != "":
			base = strings.TrimSuffix(it.Original, ext)
		case j.Policy.File == "source" && j.Source == "Telegram":
			base = fmt.Sprintf("telegram_%d", it.Message)
		case j.Policy.File == "source" && j.Source == "Web":
			base = fmt.Sprintf("web_%d_%02d", j.ID, i+1)
		// 网页媒体原名常是播放器生成的编号，默认优先使用网页标题。
		case title != "" && (j.Policy.File == "caption" || (j.Policy.File == "original" || sequence) && (it.Generated || j.Source == "Web")):
			base = title
		}
		it.Name = prefix + fileutil.Shorten(fileutil.Filename(base), 180-len(prefix)) + ext
	}
}

func (j *Task) folder() string {
	if j.Choice.Mode == "folder" || j.Choice.Mode == "both" {
		return j.Choice.Text
	}
	stamp := time.Unix(j.Created, 0).UTC()
	fallback := stamp.Format("2006-01-02_150405_") + strconv.FormatInt(j.ID, 10)
	if j.Source == "X" {
		fallback = "X_" + path.Base(j.Link)
	}
	if j.Policy.Folder == "source" {
		if j.Source == "Web" {
			return fmt.Sprintf("Web_%d", j.ID)
		}
		if j.Source == "X" {
			return fallback
		}
		return fmt.Sprintf("TG_%d", j.Group)
	}
	if j.Title == "" {
		return fallback
	}
	if j.Policy.Folder == "date" {
		return fileutil.Shorten(stamp.Format("2006-01-02_")+j.Title, 180)
	}
	return j.Title
}

type Conflict struct {
	Sizes               []int64
	TaskID, At, Expires int64
	Existing            int
	Directory           string
	Fill                bool
}

var errDecision = errors.New("等待选择重复文件处理方式")
var errBusy = errors.New("等待同来源任务完成")

// 只使用一个历史任务内的文件，按媒体标识逐项匹配，不能拼接多个相册或跨用户引用路径。
func (a *App) matching(j, old *Task) (map[int]transfer.Item, bool) {
	found := map[int]transfer.Item{}
	if old == nil || old.ID == j.ID || old.User != j.User || old.Target.ID != j.Target.ID || old.Source != j.Source || !old.done() || old.State == "skipped" {
		return found, false
	}
	dir := old.directory()
	if dir != j.Target.Path && path.Dir(dir) != j.Target.Path {
		return found, false
	}
	byKey := map[string][]transfer.Item{}
	for _, it := range old.Items {
		if it.Key != "" {
			byKey[it.Key] = append(byKey[it.Key], it)
		}
	}
	exact := len(j.Items) == len(old.Items)
	for i, it := range j.Items {
		entries := byKey[it.Key]
		if len(entries) == 0 {
			exact = false
			continue
		}
		prior := entries[0]
		byKey[it.Key] = entries[1:]
		if prior.Path == "" || path.Dir(prior.Path) != dir || !fileutil.ValidPath(prior.Path) {
			continue
		}
		if j.Target.Remote() {
			if (j.remoteSizes != nil && j.remoteSizes[prior.Path] == prior.Size || j.Conflict != nil && i < len(j.Conflict.Sizes) && j.Conflict.Sizes[i] == prior.Size) && prior.Size > 0 {
				found[i] = prior
			}
			continue
		}
		if a.check(prior.Path) != nil {
			continue
		}
		st, err := a.root.Lstat(prior.Path)
		if err == nil && st.Mode().IsRegular() && st.Size() == prior.Size && (prior.Modified == 0 || prior.Modified == st.ModTime().UnixNano()) && (it.Size == 0 || it.Size == prior.Size) {
			found[i] = prior
		}
	}
	return found, exact
}

func (a *App) conflict(j *Task) *Conflict {
	var best *Conflict
	for _, old := range a.ordered(j.User) {
		present, exact := a.matching(j, old)
		n := len(present)
		if n == 0 {
			continue
		}
		fill := exact && n < len(j.Items)
		if best != nil && (best.Existing > n || best.Existing == n && (!fill || best.Fill)) {
			continue
		}
		sizes := make([]int64, len(j.Items))
		for i, file := range present {
			sizes[i] = file.Size
		}
		best = &Conflict{Sizes: sizes, TaskID: old.ID, At: old.Created, Directory: old.directory(), Existing: n, Fill: fill, Expires: now() + 86400}
		if n == len(j.Items) {
			break
		}
	}
	return best
}

// 必须在持有 mu 时调用，先完成重复检测，再独占创建目录并持久化，重试时直接复用。
func (a *App) prepare(j *Task) error {
	if !a.allowed(j) {
		return revoked
	}
	if j.Target.Remote() && j.Dir != "" {
		return nil
	}
	if j.Dir != "" || j.Policy.Group == "" {
		for i, it := range j.Items {
			if !it.Skipped || it.Path == "" {
				continue
			}
			st, e := a.root.Lstat(it.Path)
			if e != nil || !st.Mode().IsRegular() || st.Size() != it.Size || it.Modified != 0 && st.ModTime().UnixNano() != it.Modified {
				j.Items[i].Path = ""
				j.Items[i].Skipped = false
			}
		}
		if err := a.check(j.directory()); err != nil {
			return err
		}
		if j.Dir != "" && j.Dir != j.Target.Path {
			if path.Dir(j.Dir) != j.Target.Path {
				return revoked
			}
			if st, err := a.root.Lstat(j.Dir); err != nil || !st.IsDir() {
				return fmt.Errorf("%w，原分组目录不存在，请恢复目录或另存", transfer.ErrPermanent)
			}
		}
		return nil
	}
	j.naming()
	if !j.Force {
		for id := range a.running {
			old := a.jobs[id]
			if old == j || old.User != j.User || old.Dir == "" || old.Target.ID != j.Target.ID {
				continue
			}
			for _, x := range old.Items {
				for _, y := range j.Items {
					if x.Key != "" && x.Key == y.Key {
						return errBusy
					}
				}
			}
		}
		if conflict := a.conflict(j); conflict != nil {
			j.Conflict = conflict
			return errDecision
		}
	}
	if j.Target.Remote() {
		return nil
	}
	dir := j.Target.Path
	if err := a.check(dir); err != nil {
		return err
	}
	if j.Policy.Group == "on" && len(j.Items) > 1 {
		name := j.folder()
		for i := 0; ; i++ {
			if i >= 10000 {
				return errors.New("同名分组目录过多")
			}
			dir = path.Join(j.Target.Path, name)
			if i > 0 {
				dir = path.Join(j.Target.Path, fmt.Sprintf("%s (%d)", name, i))
			}
			err := a.root.Mkdir(dir, 0750)
			if os.IsExist(err) {
				continue
			}
			if err != nil {
				return err
			}
			break
		}
	}
	j.Dir = dir
	if err := a.persist(j); err != nil {
		if dir != j.Target.Path {
			a.root.Remove(dir)
		}
		j.Dir = ""
		return err
	}
	return nil
}

func (a *App) decide(j *Task, action string) error {
	c := j.Conflict
	if j.State != "decision" || c == nil || now() >= c.Expires {
		return errors.New("选择已处理或过期，请刷新任务")
	}
	if !a.allowed(j) {
		return revoked
	}
	switch action {
	case "skip":
		for i := range j.Items {
			j.Items[i].Skipped = true
		}
		j.State = "skipped"
		j.Finished = now()
	case "copy":
		j.Force = true
	case "fill":
		old := a.jobs[c.TaskID]
		found, exact := a.matching(j, old)
		if !c.Fill || !exact || len(found) != c.Existing || len(found) == 0 || len(found) >= len(j.Items) || old.directory() != c.Directory {
			return errors.New("原分组已变化，请另存或跳过")
		}
		for _, other := range a.jobs {
			if other.ID != j.ID && !other.done() && other.Target.ID == j.Target.ID && other.User == j.User && other.Dir == c.Directory {
				for _, x := range other.Items {
					for _, y := range j.Items {
						if x.Key == y.Key {
							return errors.New("该分组正在补齐，请等待完成")
						}
					}
				}
			}
		}
		j.Dir = c.Directory
		for i, prev := range found {
			it := &j.Items[i]
			it.Path = prev.Path
			it.Name = path.Base(prev.Path)
			it.Size = prev.Size
			it.Modified = prev.Modified
			it.Skipped = true
		}
	}
	if action != "skip" {
		j.State = "queued"
		j.Started = 0
		j.Attempts = 0
		j.Next = 0
	}
	j.Conflict = nil
	return nil
}

func (a *App) expireDecisions() {
	for _, j := range a.jobs {
		if j.State == "naming" && j.Prompt != nil && now() >= j.Prompt.Expires {
			next := *j
			next.finishName(NameChoice{Mode: "default"})
			if a.persist(&next) == nil {
				*j = next
				a.notify(j, true)
			}
			continue
		}
		expiredX := j.State == "xconfirm" && now() >= j.Next
		expiredConflict := j.State == "decision" && j.Conflict != nil && now() >= j.Conflict.Expires
		expiredMedia := j.State == "media_select" && now() >= j.Next
		if !expiredX && !expiredConflict && !expiredMedia {
			continue
		}
		next := *j
		next.State = "cancelled"
		next.Error = "等待选择超过 24 小时"
		if expiredMedia {
			next.Error = "等待媒体选择已超时"
		}
		next.Conflict = nil
		next.Finished = now()
		if a.persist(&next) == nil {
			*j = next
			j.clearWebCache()
			a.root.RemoveAll(workdir(j.ID))
			a.notify(j, true)
		}
	}
}

func (j *Task) itemStatus(i int) (string, int64) {
	it := j.Items[i]
	if j.State == "decision" && j.Conflict != nil && i < len(j.Conflict.Sizes) {
		if j.Conflict.Sizes[i] > 0 {
			return "existing", 0
		}
		return "missing", 0
	}
	switch {
	case it.Skipped:
		return "skipped", 0
	case it.Path != "":
		return "completed", it.Size
	case it.Error != "":
		return "failed", 0
	case j.State == "cancelled":
		return "cancelled", 0
	case i == j.Current && (j.State == "downloading" || j.State == "uploading" || j.State == "verifying" || j.State == "processing"):
		return j.State, j.Bytes
	case j.State == "failed" || j.State == "partial":
		return "failed", 0
	default:
		return "queued", 0
	}
}
