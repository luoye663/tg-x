package webmedia

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/net/proxy"
	"golang.org/x/net/publicsuffix"
)

var ErrAddress = errors.New("仅支持公网 HTTP / HTTPS 地址")

var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("168.63.129.16/32"), netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
}

func public(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip) {
		return false
	}
	for _, block := range reserved {
		if block.Contains(ip) {
			return false
		}
	}
	return true
}

func Valid(link string) bool {
	parsed, err := url.Parse(link)
	if err != nil || len(link) > 16384 || parsed.User != nil || parsed.Hostname() == "" || parsed.Scheme != "http" && parsed.Scheme != "https" {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	if ip, err := netip.ParseAddr(host); err == nil {
		return public(ip)
	}
	return strings.Contains(host, ".") && !strings.HasSuffix(host, ".localhost") && !strings.HasSuffix(host, ".local")
}

type session struct {
	client    *http.Client
	transport *http.Transport
	gateway   string
	server    *http.Server
	ctx       context.Context
	cancel    context.CancelFunc
	limit     int64
	received  atomic.Int64
}

// 解析阶段限制整个任务的代理流量，避免播放器预加载大文件。正式下载不设此上限。
func (sess *session) relay(dst io.Writer, src io.Reader) {
	if sess.limit == 0 {
		io.Copy(dst, src)
		return
	}
	buffer := make([]byte, 32<<10)
	for sess.received.Load() < sess.limit {
		count, err := src.Read(buffer)
		if sess.received.Add(int64(count)) > sess.limit {
			return
		}
		if count > 0 {
			if _, writeErr := dst.Write(buffer[:count]); writeErr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func open(ctx context.Context, upstream string) (*session, error) {
	direct := &net.Dialer{Timeout: 12 * time.Second}
	var dialer proxy.ContextDialer = direct
	if upstream != "" {
		address, err := url.Parse(upstream)
		if err != nil || address.Scheme != "socks5" {
			return nil, ErrAddress
		}
		socks, err := proxy.FromURL(address, direct)
		if err != nil {
			return nil, ErrAddress
		}
		var ok bool
		dialer, ok = socks.(proxy.ContextDialer)
		if !ok {
			return nil, ErrAddress
		}
	}
	// 直接连接和 SOCKS5 均只拨号到已核验的具体 IP，避免二次解析改变目标。
	transport := &http.Transport{ResponseHeaderTimeout: 15 * time.Second, TLSHandshakeTimeout: 10 * time.Second, MaxResponseHeaderBytes: 1 << 20, IdleConnTimeout: 30 * time.Second, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, ErrAddress
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		for _, ip := range ips {
			if !public(ip) {
				return nil, ErrAddress
			}
		}
		for _, ip := range ips {
			conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.Unmap().String(), port))
			if err == nil {
				return conn, nil
			}
		}
		return nil, errors.New("媒体服务器连接失败")
	}}
	jar, _ := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	client := &http.Client{Transport: transport, Jar: jar, CheckRedirect: func(req *http.Request, previous []*http.Request) error {
		if len(previous) > 8 || !Valid(req.URL.String()) {
			return ErrAddress
		}
		return nil
	}}
	ctx, cancel := context.WithCancel(ctx)
	return &session{ctx: ctx, cancel: cancel, client: client, transport: transport}, nil
}

func (sess *session) close() {
	sess.cancel()
	if sess.server != nil {
		sess.server.Close()
	}
	sess.transport.CloseIdleConnections()
}

// 外部工具使用任务独享的回环代理，HTTPS 隧道和明文请求共用拨号限制。
func (sess *session) startGateway() error {
	if sess.server != nil {
		return nil
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	sess.gateway = "http://" + listener.Addr().String()
	sess.server = &http.Server{Handler: sess, ReadHeaderTimeout: 5 * time.Second, BaseContext: func(net.Listener) context.Context { return sess.ctx }}
	go sess.server.Serve(listener)
	return nil
}

func (sess *session) ServeHTTP(writer http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodConnect {
		remote, err := sess.transport.DialContext(req.Context(), "tcp", req.Host)
		if err != nil {
			writer.WriteHeader(403)
			return
		}
		defer remote.Close()
		local, buffer, err := writer.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer local.Close()
		stop := context.AfterFunc(sess.ctx, func() { local.Close(); remote.Close() })
		defer stop()
		io.WriteString(local, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() { io.Copy(remote, buffer.Reader); remote.Close() }()
		sess.relay(local, remote)
		return
	}
	if !Valid(req.URL.String()) || req.URL.Scheme != "http" {
		writer.WriteHeader(403)
		return
	}
	req.RequestURI = ""
	req.Header.Del("Proxy-Authorization")
	req.Header.Del("Proxy-Connection")
	response, err := sess.transport.RoundTrip(req)
	if err != nil {
		writer.WriteHeader(502)
		return
	}
	defer response.Body.Close()
	for key, values := range response.Header {
		writer.Header()[key] = values
	}
	writer.WriteHeader(response.StatusCode)
	sess.relay(writer, response.Body)
}

const userAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36"

func referrer(link, source string) string {
	target, err := url.Parse(link)
	if err != nil || source == "" {
		return ""
	}
	origin, err := url.Parse(source)
	if err != nil || origin.Scheme == "https" && target.Scheme == "http" {
		return ""
	}
	if target.Host != origin.Host || target.Scheme != origin.Scheme {
		return origin.Scheme + "://" + origin.Host + "/"
	}
	origin.Fragment = ""
	return origin.String()
}

func (sess *session) get(ctx context.Context, link, referer string) (*http.Response, error) {
	if !Valid(link) {
		return nil, ErrAddress
	}
	req, err := http.NewRequestWithContext(ctx, "GET", link, nil)
	if err != nil {
		return nil, ErrAddress
	}
	req.Header.Set("User-Agent", userAgent)
	if referer != "" && referer != link {
		req.Header.Set("Referer", referrer(link, referer))
	}
	response, err := sess.client.Do(req)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != 200 {
		response.Body.Close()
		return nil, errors.New("媒体请求被拒绝")
	}
	return response, nil
}
