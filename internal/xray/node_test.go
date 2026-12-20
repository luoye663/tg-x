package xray

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestShareLinks(t *testing.T) {
	encoded := func(value string) string { return base64.RawURLEncoding.EncodeToString([]byte(value)) }
	key := encoded(strings.Repeat("a", 32))
	for _, test := range []struct {
		name, link, protocol, network, security, setting string
	}{
		{"日本", "vless://secret@example.org:443?type=raw&security=reality&pbk=" + key + "&sid=ff&sni=example.org&flow=xtls-rprx-vision#%E6%97%A5%E6%9C%AC", "vless", "tcp", "reality", `"flow":"xtls-rprx-vision"`},
		{"example.org", "vless://secret@example.org:443?type=xhttp&mode=auto&path=%2Fabc&security=tls", "vless", "xhttp", "tls", `"path":"/abc"`},
		{"VM", "vmess://" + encoded(`{"ps":"VM","add":"example.org","port":443,"id":"secret","aid":0,"net":"ws","host":"cdn.example.org","tls":"tls"}`), "vmess", "ws", "tls", `"host":"cdn.example.org"`},
		{"::1", "trojan://secret%40test@[::1]:443?type=grpc&serviceName=media", "trojan", "grpc", "tls", `"password":"secret@test"`},
		{"SS", "ss://" + encoded("aes-256-gcm:secret:more") + "@example.org:1234#SS", "shadowsocks", "tcp", "none", `"password":"secret:more"`},
		{"legacy", "ss://" + encoded("aes-128-gcm:secret@example.org:1234") + "#legacy", "shadowsocks", "tcp", "none", `"method":"aes-128-gcm"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			node, err := Parse(test.link)
			if err != nil {
				t.Fatal(err)
			}
			if node.Name != test.name || node.Protocol != test.protocol || node.Network != test.network || node.Security != test.security {
				t.Fatal("节点元数据错误")
			}
			data, err := json.Marshal(node.Outbound)
			if err != nil || !strings.Contains(string(data), test.setting) {
				t.Fatal("出站参数错误")
			}
			preview, err := json.Marshal(node)
			if err != nil || strings.Contains(string(preview), "secret") || strings.Contains(string(preview), "Outbound") {
				t.Fatal("预览暴露了出站配置")
			}
		})
	}
}

func TestRejectInvalidNode(t *testing.T) {
	for _, link := range []string{
		"https://secret@example.org:443", "trojan://secret@host:0", "vless://secret@host:65536",
		"vmess://!", "ss://bad@host:443", "ss://aes-128-gcm:secret@host:1234?plugin=unknown",
		"vless://secret@host:443?security=reality", "vless://secret@host:443?flow=xtls-rprx-vision&type=ws&security=tls",
		"vless://secret@host:443?type=ws&type=tcp", "trojan://secret@host:443?allowInsecure=1",
		"vless://secret@host:443?type=xhttp&extra=%7B%7D", "vless://secret@host:443?type=kcp",
	} {
		if _, err := Parse(link); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("未拒绝无效链接或错误包含凭据：%s", link)
		}
	}
}
