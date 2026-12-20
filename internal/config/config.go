package config

import "slices"

type User struct {
	XAccess       string
	Prefs         Preferences
	ID            int64
	Name, Default string
	Allowed       []string
}

type Config struct {
	ProxyDNS                                      ProxyDNS
	ChinaBypass                                   ChinaBypass
	Web                                           WebSettings
	Defaults                                      Preferences
	Users                                         []User
	Stores                                        []Storage
	Parallel, PerUser, Interval, ReserveMB, APIID int
	XTitleMaxLength                               int
	RetryCount, RetryInterval                     int
	Hash, Token, Proxy                            string
	Exit, NodeID                                  string
	Version                                       int
}

type ProxyDNS struct {
	Enabled bool
	URL     string
}

type ChinaBypass struct {
	Enabled, AutoUpdate bool
	URLs                []string
	DownloadExit        string
	IntervalHours       int
}

type WebSettings struct {
	Enabled, Dynamic, Manual, Video, Audio, Images, Auto, Preview bool
	LightSeconds, BrowserSeconds, Browsers, Limit, Hours, Height  int
}

func DefaultWeb() WebSettings {
	return WebSettings{Enabled: true, Dynamic: true, Manual: true, Video: true, Audio: true, Auto: true, Preview: true, LightSeconds: 30, BrowserSeconds: 45, Browsers: 1, Limit: 100, Hours: 24}
}

func (settings WebSettings) Valid() bool {
	return (!settings.Enabled || settings.Video || settings.Audio || settings.Images) && settings.LightSeconds >= 5 && settings.LightSeconds <= 180 && settings.BrowserSeconds >= 5 && settings.BrowserSeconds <= 180 && settings.Browsers >= 1 && settings.Browsers <= 4 && settings.Limit >= 1 && settings.Limit <= 200 && settings.Hours >= 1 && settings.Hours <= 168 && settings.Height >= 0 && settings.Height <= 8640
}

func (c Config) User(id int64) (User, bool) {
	for _, u := range c.Users {
		if u.ID == id {
			return u, true
		}
	}
	return User{}, false
}

func (c Config) Target(id int64, name string) (Storage, bool) {
	u, ok := c.User(id)
	if !ok {
		return Storage{}, false
	}
	if name == "" {
		name = u.Default
	}
	if slices.Contains(u.Allowed, name) {
		for _, s := range c.Stores {
			if s.Name == name {
				return s, true
			}
		}
	}
	return Storage{}, false
}

// 空值表示继承，任务中只保存解析后的偏好，旧任务的零值表示沿用原路径。
type Preferences struct{ Group, File, Folder, Ask string }

func DefaultPreferences() Preferences { return Preferences{"on", "original", "caption", "auto"} }

func (p Preferences) Valid() bool {
	return slices.Contains([]string{"", "auto", "ask"}, p.Ask) && slices.Contains([]string{"", "on", "off"}, p.Group) && slices.Contains([]string{"", "original", "sequence", "caption", "source"}, p.File) && slices.Contains([]string{"", "caption", "date", "source"}, p.Folder)
}

func (p Preferences) Inherit(base Preferences) Preferences {
	if p.Ask == "" {
		p.Ask = base.Ask
	}
	if p.Group == "" {
		p.Group = base.Group
	}
	if p.File == "" {
		p.File = base.File
	}
	if p.Folder == "" {
		p.Folder = base.Folder
	}
	return p
}

func (c Config) Preferences(id int64) Preferences {
	u, _ := c.User(id)
	return u.Prefs.Inherit(c.Defaults.Inherit(DefaultPreferences()))
}
