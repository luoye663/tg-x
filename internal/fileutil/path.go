package fileutil

import (
	"errors"
	"io/fs"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

var ErrInvalidPath = errors.New("路径无效，禁止访问链接、特殊文件和内部目录")

func ValidPath(p string) bool {
	return fs.ValidPath(p) && !strings.ContainsAny(p, "\\\x00") && !strings.Contains("/"+strings.ToLower(p)+"/", "/.tgx/") && !strings.ContainsAny(p, "\r\n")
}

func Filename(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune("/\\:*?\"<>|", r) {
			return '_'
		}
		return r
	}, s)
	s = strings.Trim(s, ". ")
	if s == "" {
		return "file"
	}
	if len(s) > 210 {
		ext := path.Ext(s)
		if len(ext) > 24 {
			ext = ""
		}
		s = Shorten(strings.TrimSuffix(s, ext), 210-len(ext)) + ext
	}
	return s
}

func Shorten(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

func Caption(text string) string {
	for _, line := range strings.Split(text, "\n") {
		var parts []string
		for _, part := range strings.Fields(line) {
			l := strings.ToLower(part)
			if !strings.HasPrefix(l, "https://") && !strings.HasPrefix(l, "http://") && !strings.HasPrefix(l, "www.") && !strings.HasPrefix(l, "tg://") {
				parts = append(parts, part)
			}
		}
		if line = strings.Trim(strings.Join(parts, " "), ". "); line != "" {
			if name := strings.Trim(Shorten(Filename(line), 180), " ._"); name != "" {
				return name
			}
		}
	}
	return ""
}
