package config

import (
	"errors"
	"net"
	"net/url"
	"slices"
	"strings"

	"tg-x/internal/fileutil"
)

type Storage struct {
	ID, Name, Type, Path                      string
	Host, URL, Share, Domain, User, Root, TLS string
	Port                                      int
}

func (s Storage) Remote() bool { return s.Type != "" && s.Type != "local" }

func (s Storage) SameLocation(t Storage) bool {
	s.Name = ""
	t.Name = ""
	return s == t
}

func (c Config) Store(id string) (Storage, bool) {
	for _, s := range c.Stores {
		if s.ID == id {
			return s, true
		}
	}
	return Storage{}, false
}

func (s *Storage) Validate() error {
	s.Name = strings.TrimSpace(s.Name)
	if s.Name == "" || len(s.Name) > 100 {
		return errors.New("存储名称无效")
	}
	for _, v := range []string{s.Name, s.Host, s.URL, s.Share, s.Domain, s.User, s.Root, s.Path} {
		if strings.ContainsAny(v, "\x00\r\n") {
			return fileutil.ErrInvalidPath
		}
	}
	if !s.Remote() {
		if s.Path == "" {
			s.Path = "."
		}
		if !fileutil.ValidPath(s.Path) {
			return fileutil.ErrInvalidPath
		}
		*s = Storage{ID: s.ID, Name: s.Name, Type: "local", Path: s.Path}
		return nil
	}
	s.Root = strings.Trim(s.Root, "/")
	if s.Root == "" {
		s.Root = "."
	}
	if !fileutil.ValidPath(s.Root) {
		return fileutil.ErrInvalidPath
	}
	s.Path = "."
	switch s.Type {
	case "webdav":
		u, err := url.Parse(s.URL)
		if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && u.Scheme != "http" {
			return errors.New("请填写有效的 WebDAV HTTP(S) 地址，凭证请单独填写")
		}
	case "smb", "ftp":
		if s.Host == "" || strings.ContainsAny(s.Host, " /\\@") || strings.Contains(s.Host, ":") && net.ParseIP(s.Host) == nil {
			return errors.New("主机名或 IP 地址无效")
		}
		if s.Type == "smb" {
			if !fileutil.ValidPath(s.Share) || s.Share == "." || strings.Contains(s.Share, "/") {
				return errors.New("请填写 SMB 共享名")
			}
			if s.Port == 0 {
				s.Port = 445
			}
		} else {
			if !slices.Contains([]string{"", "explicit", "implicit"}, s.TLS) {
				return errors.New("FTP 加密模式无效")
			}
			if s.Port == 0 {
				s.Port = 21
				if s.TLS == "implicit" {
					s.Port = 990
				}
			}
		}
		if s.Port < 1 || s.Port > 65535 {
			return errors.New("端口无效")
		}
	default:
		return errors.New("存储类型无效")
	}
	return nil
}
