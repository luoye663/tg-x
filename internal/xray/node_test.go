package xray

import (
	"encoding/base64"
	"encoding/json"
	"net"
	"reflect"
	"strings"
	"syscall"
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
			fields, err := json.Marshal(node.Fields)
			if err != nil || strings.Contains(string(fields), "secret") {
				t.Fatal("编辑属性暴露了凭据")
			}
			roundTrip, _, err := node.Fields.Apply(node, "")
			if err != nil || !reflect.DeepEqual(roundTrip.Outbound, node.Outbound) {
				t.Fatalf("编辑往返后出站配置变化：%v", err)
			}
		})
	}
}

func TestIPv6Fields(t *testing.T) {
	encoded := func(value string) string { return base64.StdEncoding.EncodeToString([]byte(value)) }
	for _, link := range []string{
		"vless://secret@[2001:db8::1]:443?security=tls&sni=example.org",
		"trojan://secret@[2001:db8::1]:443?type=ws&path=%2Fa",
		"ss://aes-128-gcm:secret@[2001:db8::1]:443",
		"vmess://" + encoded(`{"add":"[2001:db8::1]","port":443,"id":"secret","net":"grpc","path":"media","tls":"tls"}`),
	} {
		node, err := Parse(link)
		if err != nil || node.Fields.Address != "2001:db8::1" {
			t.Fatalf("IPv6 地址解析失败：%v", err)
		}
		for _, address := range []string{"2001:db8::2", "[2001:db8::2]"} {
			fields := node.Fields
			fields.Address, fields.Port = address, 8443
			edited, updated, err := fields.Apply(node, "")
			if err != nil || edited.credential != "secret" || !reflect.DeepEqual(edited.Fields.Params, fields.Params) {
				t.Fatalf("修改地址时丢失凭据或参数：%v", err)
			}
			if fields.Protocol != "vmess" && !strings.Contains(updated, "@[2001:db8::2]:8443") {
				t.Fatal("分享链接缺少 IPv6 方括号或端口")
			}
			outbound, err := json.Marshal(edited.Outbound)
			if err != nil || !strings.Contains(string(outbound), `"address":"2001:db8::2"`) || !strings.Contains(string(outbound), `"port":8443`) {
				t.Fatal("内核未收到规范化的 IPv6 地址和端口")
			}
		}
	}
}

func TestIPv6RouteError(t *testing.T) {
	for _, cause := range []error{syscall.ENETUNREACH, syscall.EHOSTUNREACH, syscall.EADDRNOTAVAIL, syscall.EAFNOSUPPORT} {
		err := routeError(&net.OpError{Op: "dial", Net: "udp6", Err: cause})
		if err == nil || !strings.Contains(err.Error(), "IPv6") {
			t.Fatalf("未识别 IPv6 路由错误：%v", cause)
		}
	}
	if routeError(syscall.EACCES) != nil {
		t.Fatal("不能将 UDP 权限限制误判为无 IPv6 路由")
	}
}

func TestEditCredentials(t *testing.T) {
	fields := Fields{Protocol: "trojan", Address: "example.org", Port: 443, Params: map[string]string{"type": "grpc", "serviceName": "media"}}
	node, _, err := fields.Apply(Node{}, "a:b@c%#?")
	if err != nil || node.credential != "a:b@c%#?" {
		t.Fatalf("特殊字符凭据未保留：%v", err)
	}
	fields.Protocol = "vless"
	if _, _, err := fields.Apply(node, ""); err == nil {
		t.Fatal("切换协议时不应复用旧凭据")
	}
	updated, _, err := fields.Apply(node, "new-id")
	if err != nil || updated.credential != "new-id" || updated.Protocol != "vless" {
		t.Fatalf("更换协议或凭据失败：%v", err)
	}
	for _, address := range []string{"[::1", "[::1]:443", "2001:db8:::1", "example.org:443", "[example.org]"} {
		fields.Address = address
		if _, _, err := fields.Apply(updated, ""); err == nil {
			t.Errorf("接受了无效地址：%s", address)
		}
	}
}

func TestRejectInvalidNode(t *testing.T) {
	for _, link := range []string{
		"https://secret@example.org:443", "trojan://secret@host:0", "vless://secret@host:65536",
		"vmess://!", "ss://bad@host:443", "ss://aes-128-gcm:secret@host:1234?plugin=unknown",
		"vless://secret@host:443?security=reality", "vless://secret@host:443?flow=xtls-rprx-vision&type=ws&security=tls",
		"vless://secret@host:443?type=ws&type=tcp", "trojan://secret@host:443?allowInsecure=1",
		"vless://secret@host:443?type=xhttp&extra=%7B%7D", "vless://secret@host:443?type=kcp",
		"trojan://secret@2001:db8::1:443", "vless://secret@[2001:db8:::1]:443",
	} {
		if _, err := Parse(link); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("未拒绝无效链接或错误包含凭据：%s", link)
		}
	}
}
