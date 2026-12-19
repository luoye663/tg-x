package webmedia

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"tg-x/internal/config"
)

func fixture(t *testing.T, handler http.Handler) *session {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	sess, err := open(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sess.close)
	sess.transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "media.test:80" {
			return nil, ErrAddress
		}
		return new(net.Dialer).DialContext(ctx, network, server.Listener.Addr().String())
	}
	return sess
}

func TestPublicOnly(t *testing.T) {
	if referrer("https://example.org/img", "https://example.com/path?token=secret") != "https://example.com/" {
		t.Fatal("跨域来源泄漏")
	}
	for _, link := range []string{"file:///etc/passwd", "http://localhost", "http://127.0.0.1", "http://[::ffff:192.168.0.1]", "http://169.254.169.254", "http://[fd00::1]", "http://100.100.100.200", "https://a:b@example.com"} {
		if Valid(link) {
			t.Fatal(link)
		}
	}
	sess, _ := open(t.Context(), "")
	defer sess.close()
	if _, err := sess.transport.DialContext(t.Context(), "tcp", "127.0.0.1:80"); err != ErrAddress {
		t.Fatal(err)
	}
}

func TestRedirectBlocked(t *testing.T) {
	sess := fixture(t, http.RedirectHandler("http://127.0.0.1/private.mp4", http.StatusFound))
	_, err := resolve(t.Context(), sess, "http://media.test/", config.DefaultWeb(), false, nil, nil)
	if err != ErrAddress {
		t.Fatalf("未拦截内网重定向 %v", err)
	}
}

func TestLightFirst(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<title>测试</title><video src="/one.mp4"></video><script>{"src":"\/two.mp3?x=1\u0026y=2"}</script><img src="/cover.jpg">`))
		case "/cover":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<img src="/cover.jpg">`))
		case "/one.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			w.Write([]byte("video"))
		case "/two.mp3":
			w.Header().Set("Content-Type", "audio/mpeg")
			w.Write([]byte("audio"))
		default:
			http.NotFound(w, r)
		}
	})
	sess := fixture(t, mux)
	cfg := config.DefaultWeb()
	calls := 0
	browser := func(*scan, context.Context) ([]candidate, error) {
		calls++
		return []candidate{{"http://media.test/one.mp4", ""}}, nil
	}
	for _, test := range []struct {
		path        string
		manual      bool
		count, deep int
	}{{"/one.mp4", false, 1, 0}, {"/", false, 2, 0}, {"/cover", false, 1, 1}, {"/", true, 2, 2}} {
		result, err := resolve(t.Context(), sess, "http://media.test"+test.path, cfg, test.manual, nil, browser)
		if err != nil || len(result.Items) != test.count || calls != test.deep {
			t.Fatalf("%s %+v %v calls=%d", test.path, result, err, calls)
		}
	}
}

func TestTools(t *testing.T) {
	if os.Getenv("TGX_WEB_TEST") != "1" {
		t.Skip("需要 Chromium、yt-dlp 和 FFmpeg")
	}
	dir := t.TempDir()
	cmd := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=blue:s=160x90:d=2", "-c:v", "libx264", "-f", "hls", "index.m3u8")
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, output)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("master.m3u8", "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000,RESOLUTION=160x90\nindex.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=400000,RESOLUTION=80x45\nindex.m3u8?small=1\n")
	write("page.html", `<html><script>setTimeout(()=>fetch('/master.'+'m3u8'),200)</script></html>`)
	write("light.html", `<html><video src="/master.m3u8"></video></html>`)
	write("live.m3u8", "#EXTM3U\n#EXT-X-TARGETDURATION:10\n#EXTINF:2,\nindex0.ts\n")
	sess := fixture(t, http.FileServer(http.Dir(dir)))
	result, err := resolve(t.Context(), sess, "http://media.test/page.html", config.DefaultWeb(), false, nil, (*scan).browse)
	if err != nil || !result.Deep || len(result.Items) != 1 || result.Items[0].Quality() != 90 || len(result.Items[0].Heights) != 2 {
		t.Fatalf("%+v %v", result, err)
	}
	media := result.Items[0]
	media.Height = 45
	cfg := config.DefaultWeb()
	cfg.Dynamic = false
	for _, file := range []string{"light.html", "index.m3u8"} {
		light, err := resolve(t.Context(), sess, "http://media.test/"+file, cfg, false, nil, nil)
		if err != nil || len(light.Items) != 1 {
			t.Fatalf("%s %+v %v", file, light, err)
		}
	}
	if _, err := resolve(t.Context(), sess, "http://media.test/live.m3u8", cfg, false, nil, nil); err == nil {
		t.Fatal("直播不应进入下载")
	}
	if err := media.download(t.Context(), sess, filepath.Join(dir, "out.mp4")); err != nil {
		t.Fatal(err)
	}
	if data, err := media.preview(t.Context(), sess); err != nil || len(data) < 100 {
		t.Fatalf("preview %v %d", err, len(data))
	}
	cmd = exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=blue:s=160x90:d=2", "-f", "lavfi", "-i", "sine=duration=2", "-c:v", "libx264", "-c:a", "aac", "-f", "dash", "movie.mpd")
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, output)
	}
	result, err = resolve(t.Context(), sess, "http://media.test/movie.mpd", config.DefaultWeb(), false, nil, (*scan).browse)
	if err != nil || result.Deep || len(result.Items) != 1 {
		t.Fatalf("DASH %+v %v", result, err)
	}
	if err := result.Items[0].download(t.Context(), sess, filepath.Join(dir, "dash.mp4")); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("ffmpeg", "-v", "error", "-i", filepath.Join(dir, "dash.mp4"), "-map", "0:v", "-map", "0:a", "-f", "null", "-")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("DASH %v %s", err, output)
	}
}
