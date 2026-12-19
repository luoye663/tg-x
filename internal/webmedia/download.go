package webmedia

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (media Medium) session(ctx context.Context, proxy string) (*session, error) {
	sess, err := open(ctx, proxy)
	if err != nil {
		return nil, err
	}
	for link, header := range media.cookies {
		parsed, _ := url.Parse(link)
		req := http.Request{Header: http.Header{"Cookie": {header}}}
		sess.client.Jar.SetCookies(parsed, req.Cookies())
	}
	return sess, nil
}

func (media Medium) tracks(ctx context.Context, sess *session, dir string, preview bool) error {
	_, err := sess.extract(ctx, extraction{URL: media.URL, ID: media.ID, Referer: media.Referer, Height: media.Quality(), Limit: 200, Save: true, Preview: preview, Cookies: media.cookies}, dir)
	return err
}

func input(name string) []string {
	// 下载器只交付本地轨道，避免 FFmpeg 把伪装成媒体的播放列表当成新网络请求。
	return []string{"-protocol_whitelist", "file,pipe", "-format_whitelist", "mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,mpegts,mp3,aac,flac,ogg,wav,jpeg_pipe,png_pipe,webp_pipe,gif,image2pipe", "-i", name}
}

func (media Medium) Download(ctx context.Context, proxy, dest string) error {
	ctx, cancel := context.WithTimeout(ctx, 24*time.Hour)
	defer cancel()
	sess, err := media.session(ctx, proxy)
	if err != nil {
		return err
	}
	defer sess.close()
	return media.download(ctx, sess, dest)
}

func (media Medium) download(ctx context.Context, sess *session, dest string) error {
	if media.ID == "" {
		response, err := sess.get(ctx, media.URL, media.Referer)
		if err != nil {
			return errors.New("媒体请求失败")
		}
		defer response.Body.Close()
		if strings.Contains(response.Header.Get("Content-Type"), "text/") {
			return errors.New("媒体地址已过期")
		}
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		count, err := io.Copy(out, response.Body)
		closeErr := out.Close()
		if err != nil || count == 0 || media.Size > 0 && count != media.Size {
			return errors.New("媒体下载不完整")
		}
		return closeErr
	}
	dir, err := os.MkdirTemp(filepath.Dir(dest), filepath.Base(dest)+"-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err = media.tracks(ctx, sess, dir, false); err != nil {
		return err
	}
	args := append([]string{"-nostdin", "-v", "error"}, input("track0")...)
	if _, err = os.Stat(filepath.Join(dir, "track1")); err == nil {
		args = append(args, input("track1")...)
		args = append(args, "-map", "0:v:0", "-map", "1:a:0")
	}
	format := "mp4"
	if strings.HasSuffix(media.Name, ".mkv") || strings.HasSuffix(media.Name, ".mka") {
		format = "matroska"
	}
	cmd := process(ctx, "ffmpeg", append(args, "-c", "copy", "-f", format, "-n", dest)...)
	cmd.Dir = dir
	if cmd.Run() != nil {
		return errors.New("FFmpeg 合并媒体失败")
	}
	return nil
}

func (media Medium) Preview(ctx context.Context, proxy string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	sess, err := media.session(ctx, proxy)
	if err != nil {
		return nil, err
	}
	defer sess.close()
	sess.limit = 48 << 20
	return media.preview(ctx, sess)
}

func (media Medium) preview(ctx context.Context, sess *session) ([]byte, error) {
	failure := errors.New("无法生成预览，可继续下载")
	for _, link := range []string{media.Thumb, media.URL} {
		if !Valid(link) {
			continue
		}
		var source io.Reader
		if link == media.URL && media.ID != "" {
			dir, err := os.MkdirTemp("", "tgx-preview-")
			if err != nil {
				return nil, failure
			}
			defer os.RemoveAll(dir)
			if media.tracks(ctx, sess, dir, true) != nil {
				return nil, failure
			}
			file, err := os.Open(filepath.Join(dir, "track0"))
			if err != nil {
				return nil, failure
			}
			defer file.Close()
			source = file
		} else {
			response, err := sess.get(ctx, link, media.Referer)
			if err != nil {
				continue
			}
			defer response.Body.Close()
			source = response.Body
		}
		args := append(input("pipe:0"), "-frames:v", "1", "-vf", "scale=640:480:force_original_aspect_ratio=decrease", "-f", "mjpeg", "pipe:1")
		cmd := process(ctx, "ffmpeg", args...)
		cmd.Stdin = io.LimitReader(source, 16<<20)
		var image bytes.Buffer
		cmd.Stdout = &image
		if cmd.Run() == nil && image.Len() > 0 {
			return image.Bytes(), nil
		}
	}
	return nil, failure
}
