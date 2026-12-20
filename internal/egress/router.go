package egress

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/net/proxy"
)

var ErrAddress = errors.New("仅支持公网 HTTP / HTTPS 地址")

var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("168.63.129.16/32"), netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
}

func Public(ip netip.Addr) bool {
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

func ValidHTTPS(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || len(raw) > 4096 || parsed.Scheme != "https" || parsed.User != nil || parsed.Fragment != "" {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	if ip, err := netip.ParseAddr(host); err == nil {
		return Public(ip)
	}
	return strings.Contains(host, ".") && !strings.HasSuffix(host, ".local") && !strings.HasSuffix(host, ".localhost")
}

type Router struct {
	direct   *net.Dialer
	upstream proxy.ContextDialer
	dns      *resolver
	rules    *atomic.Pointer[Rules]
}

func NewRouter(upstream, doh string, rules *atomic.Pointer[Rules]) (*Router, error) {
	direct := &net.Dialer{Timeout: 12 * time.Second}
	router := &Router{direct: direct, upstream: direct, rules: rules}
	if upstream == "" {
		if doh != "" || rules != nil {
			return nil, errors.New("缺少代理出口")
		}
		return router, nil
	}
	address, err := url.Parse(upstream)
	if err != nil || address.Scheme != "socks5" || address.Hostname() == "" || address.Port() == "" {
		return nil, errors.New("SOCKS5 地址无效")
	}
	dialer, err := proxy.FromURL(address, direct)
	if err != nil {
		return nil, errors.New("无法创建 SOCKS5 出口")
	}
	router.upstream = dialer.(proxy.ContextDialer)
	if doh != "" {
		if !ValidHTTPS(doh) {
			return nil, errors.New("请填写有效的 HTTPS DoH 地址")
		}
		// DoH 服务自身的域名交给原始代理，避免进入分流层递归查询。
		client := &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{DialContext: router.upstream.DialContext, IdleConnTimeout: 30 * time.Second}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		router.dns = &resolver{endpoint: doh, client: client, cache: make(map[string]answer)}
	}
	return router, nil
}

func (router *Router) Close() {
	if router.dns != nil {
		router.dns.client.CloseIdleConnections()
	}
}

func (router *Router) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, ErrAddress
	}
	var ips []netip.Addr
	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		ips = []netip.Addr{ip.Unmap()}
	} else if router.dns != nil {
		ips, err = router.dns.lookup(ctx, host)
	} else {
		ips, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	}
	if err != nil {
		return nil, err
	}
	// 先验证整组答案，再按实际拨号的 IP 分流。禁止把域名交给下一跳二次解析。
	for _, ip := range ips {
		if !Public(ip) {
			return nil, ErrAddress
		}
	}
	var rules *Rules
	if router.rules != nil {
		rules = router.rules.Load()
	}
	for _, ip := range ips {
		dialer := router.upstream
		if rules.Contains(ip.Unmap()) {
			dialer = router.direct
		}
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, errors.New("目标服务器连接失败")
}
