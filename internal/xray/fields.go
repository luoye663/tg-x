package xray

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// 表单只返回可编辑的公开属性；凭据由原始节点保留，修改时单独提交。
type Fields struct {
	Protocol, Address, Method string
	Port                      int
	Params                    map[string]string
}

// 表单和链接共用同一解析与校验路径，数据库继续保存加密的分享链接。
func (fields Fields) Apply(base Node, credential string) (Node, string, error) {
	if credential == "" && fields.Protocol == base.Fields.Protocol {
		credential = base.credential
	}
	if credential == "" {
		return Node{}, "", errors.New("请填写新协议的 UUID 或密码")
	}
	address, valid := normalizeAddress(strings.TrimSpace(fields.Address))
	if !valid || fields.Port < 1 || fields.Port > 65535 {
		return Node{}, "", invalid
	}
	params := url.Values{}
	for key, value := range fields.Params {
		if value == "" {
			continue
		}
		switch key {
		case "type", "security", "flow", "scy", "host", "path", "mode", "authority", "serviceName", "sni", "fp", "alpn", "pbk", "sid", "spx":
			params.Set(key, value)
		default:
			return Node{}, "", unsupported
		}
	}
	port := strconv.Itoa(fields.Port)
	var link string
	switch fields.Protocol {
	case "vmess":
		data := map[string]string{"v": "2", "add": address, "port": port, "id": credential, "net": params.Get("type"), "tls": params.Get("security")}
		params.Del("type")
		params.Del("security")
		if data["net"] == "grpc" {
			data["path"] = params.Get("serviceName")
			params.Del("serviceName")
			if params.Has("path") {
				return Node{}, "", unsupported
			}
		}
		for key := range params {
			data[key] = params.Get(key)
		}
		raw, err := json.Marshal(data)
		if err != nil {
			return Node{}, "", err
		}
		link = "vmess://" + base64.StdEncoding.EncodeToString(raw)
	case "ss", "trojan", "vless":
		if fields.Protocol == "ss" {
			if fields.Method == "" || strings.Contains(fields.Method, ":") {
				return Node{}, "", errors.New("请填写 Shadowsocks 加密方式")
			}
			credential = base64.RawURLEncoding.EncodeToString([]byte(fields.Method + ":" + credential))
		}
		uri := url.URL{Scheme: fields.Protocol, User: url.User(credential), Host: net.JoinHostPort(address, port), RawQuery: params.Encode()}
		link = uri.String()
	default:
		return Node{}, "", unsupported
	}
	node, err := Parse(link)
	return node, link, err
}
