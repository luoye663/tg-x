package egress

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func TestRuleIndex(t *testing.T) {
	index, data, err := ParseRules([]byte("\xef\xbb\xbf# text\r\n1.2.3.4/24 # note\n1.2.3.0/24\n223.5.5.5"), []byte("2400:3200::/32\n2400:3200::1\n"))
	if err != nil || index.IPv4 != 2 || index.IPv6 != 2 {
		t.Fatal(index, err)
	}
	restored, _, err := ParseRules(data)
	if err != nil {
		t.Fatal(err)
	}
	for address, match := range map[string]bool{"1.2.3.255": true, "1.2.4.0": false, "223.5.5.5": true, "223.5.5.6": false, "2400:3200:ffff::2": true, "2400:3201::": false} {
		if restored.Contains(netip.MustParseAddr(address)) != match {
			t.Fatal(address)
		}
	}
	for _, invalid := range []string{"# comment", "1.2.3.4\n<html>", "::/0", "0.0.0.0/0", "10.0.0.0/33"} {
		if partial, _, err := ParseRules(data, []byte(invalid)); err == nil || partial != nil {
			t.Fatalf("不应接受部分规则：%s", invalid)
		}
	}
}

type dnsTransport struct {
	calls atomic.Int32
	fail  atomic.Bool
}

func (transport *dnsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	transport.calls.Add(1)
	if transport.fail.Load() {
		return nil, errors.New("unavailable")
	}
	var msg dnsmessage.Message
	raw, err := io.ReadAll(req.Body)
	if err != nil || req.Method != http.MethodPost || req.Header.Get("Content-Type") != "application/dns-message" || msg.Unpack(raw) != nil {
		return nil, errors.New("无效查询")
	}
	question := msg.Questions[0]
	msg.Response = true
	record := dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: question.Name, Type: question.Type, Class: dnsmessage.ClassINET, TTL: 86400}}
	if question.Type == dnsmessage.TypeA {
		record.Body = &dnsmessage.AResource{A: [4]byte{1, 2, 3, 4}}
	} else {
		record.Body = &dnsmessage.AAAAResource{AAAA: netip.MustParseAddr("2400:3200::1").As16()}
	}
	msg.Answers = []dnsmessage.Resource{record}
	data, err := msg.Pack()
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data))}, err
}

func TestProxyDNSCache(t *testing.T) {
	transport := &dnsTransport{}
	resolver := &resolver{endpoint: "https://dns.example/dns-query?token=secret", client: &http.Client{Transport: transport}, cache: map[string]answer{}}
	for range 2 {
		ips, err := resolver.lookup(t.Context(), "media.example")
		if err != nil || len(ips) != 2 || !ips[0].Is4() || !ips[1].Is6() {
			t.Fatal(ips, err)
		}
	}
	if transport.calls.Load() != 2 || time.Until(resolver.cache["media.example"].expires) > time.Hour {
		t.Fatal("未命中缓存或 TTL 超出上限")
	}
	resolver.cache["media.example"] = answer{expires: time.Now().Add(-time.Second)}
	transport.fail.Store(true)
	if _, err := resolver.lookup(t.Context(), "media.example"); err != ErrDNS || strings.Contains(err.Error(), "secret") {
		t.Fatal(err)
	}
}

func TestDNSAlias(t *testing.T) {
	name := dnsmessage.MustNewName("media.example.")
	alias := dnsmessage.MustNewName("cdn.example.")
	question := dnsmessage.Question{Name: name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}
	msg := dnsmessage.Message{Header: dnsmessage.Header{Response: true}, Questions: []dnsmessage.Question{question}, Answers: []dnsmessage.Resource{
		{Header: dnsmessage.ResourceHeader{Name: name, Class: dnsmessage.ClassINET, TTL: 15}, Body: &dnsmessage.CNAMEResource{CNAME: alias}},
		{Header: dnsmessage.ResourceHeader{Name: alias, Class: dnsmessage.ClassINET, TTL: 300}, Body: &dnsmessage.AResource{A: [4]byte{1, 1, 1, 1}}},
		{Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName("unrelated.example."), Class: dnsmessage.ClassINET, TTL: 1}, Body: &dnsmessage.AResource{A: [4]byte{2, 2, 2, 2}}},
	}}
	raw, err := msg.Pack()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	result, err := parseAnswer(raw, question, now)
	if err != nil || len(result.ips) != 1 || result.ips[0].String() != "1.1.1.1" || result.expires.Sub(now) != 15*time.Second {
		t.Fatal(result, err)
	}
}

type blockedDialer struct{ attempts int }

func (dialer *blockedDialer) DialContext(context.Context, string, string) (net.Conn, error) {
	dialer.attempts++
	return nil, errors.New("offline")
}

func TestNoDirectFallback(t *testing.T) {
	upstream := &blockedDialer{}
	var index atomic.Pointer[Rules]
	rules, _, _ := ParseRules([]byte("1.2.3.0/24"))
	index.Store(rules)
	router := Router{upstream: upstream, rules: &index}
	if _, err := router.DialContext(t.Context(), "tcp", "1.1.1.1:443"); err == nil || upstream.attempts != 1 {
		t.Fatal("未命中规则时必须经过代理")
	}
	router.dns = &resolver{cache: map[string]answer{"mixed.example": {ips: []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("::ffff:127.0.0.1")}, expires: time.Now().Add(time.Minute)}}}
	if _, err := router.DialContext(t.Context(), "tcp", "mixed.example:443"); err != ErrAddress || upstream.attempts != 1 {
		t.Fatal("混入私网地址时应拒绝整组结果")
	}
}

func TestGatewayHandshake(t *testing.T) {
	gate := Gateway{password: "secret"}
	for _, password := range []string{"secret", "denied"} {
		stream := bytes.NewBufferString("\x05\x01\x02\x01\x03tgx\x06" + password + "\x05\x01\x00\x03\x0dmedia.example\x01\xbb")
		address, err := gate.handshake(stream)
		if password == "secret" && (err != nil || address != "media.example:443") || password != "secret" && err == nil {
			t.Fatal(address, err)
		}
	}
}
