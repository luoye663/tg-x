package xray

import (
	"cmp"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

type object = map[string]any

type Node struct {
	Name, Protocol, Network, Security string
	Outbound                          object `json:"-"`
	Fields                            Fields `json:"-"`
	credential                        string
}

var invalid = errors.New("节点链接无效，请检查地址、端口和凭据")
var unsupported = errors.New("不支持该节点的参数或传输组合")

func decode(text string) ([]byte, error) {
	text = strings.NewReplacer("-", "+", "_", "/").Replace(strings.TrimRight(text, "="))
	return base64.RawStdEncoding.DecodeString(text)
}

func Parse(link string) (Node, error) {
	var node Node
	scheme, body, ok := strings.Cut(strings.TrimSpace(link), "://")
	if !ok || len(link) > 16384 {
		return node, invalid
	}
	var address, portText, credential string
	params := url.Values{}
	switch scheme {
	case "vmess":
		data, err := decode(body)
		var fields map[string]any
		if err != nil || json.Unmarshal(data, &fields) != nil || fields == nil {
			return node, invalid
		}
		for key, value := range fields {
			switch typed := value.(type) {
			case string:
				params.Set(key, typed)
			case float64:
				params.Set(key, strconv.FormatFloat(typed, 'f', -1, 64))
			default:
				return node, unsupported
			}
		}
		address, portText, credential, node.Name = params.Get("add"), params.Get("port"), params.Get("id"), params.Get("ps")
		if cmp.Or(params.Get("type"), "none") != "none" || cmp.Or(params.Get("aid"), "0") != "0" {
			return node, unsupported
		}
		params.Set("type", params.Get("net"))
		params.Set("security", params.Get("tls"))
		if params.Get("type") == "grpc" {
			params.Set("serviceName", params.Get("path"))
			params.Del("path")
		}
		for _, key := range []string{"v", "add", "port", "id", "ps", "net", "tls", "aid"} {
			params.Del(key)
		}
	case "vless", "trojan", "ss":
		if scheme == "ss" {
			// 旧版 SS 编码整个地址，SIP002 仅编码凭据。
			payload, suffix, _ := strings.Cut(body, "#")
			if !strings.Contains(payload, "@") {
				raw, err := decode(payload)
				at := strings.LastIndexByte(string(raw), '@')
				if err != nil || at < 1 {
					return node, invalid
				}
				body = base64.RawURLEncoding.EncodeToString(raw[:at]) + string(raw[at:]) + "#" + suffix
			}
		}
		parsed, err := url.Parse(scheme + "://" + body)
		if err != nil || parsed.User == nil || strings.TrimPrefix(parsed.Path, "/") != "" || strings.Count(parsed.Host, ":") > 1 && !strings.HasPrefix(parsed.Host, "[") {
			return node, invalid
		}
		address, portText, credential, node.Name = parsed.Hostname(), parsed.Port(), parsed.User.Username(), parsed.Fragment
		if password, has := parsed.User.Password(); has {
			if scheme != "ss" {
				return node, invalid
			}
			credential += ":" + password
		}
		params, err = url.ParseQuery(parsed.RawQuery)
		if err != nil {
			return node, invalid
		}
	default:
		return node, errors.New("支持 VLESS、VMess、Trojan 和 Shadowsocks 分享链接")
	}
	port, err := strconv.Atoi(portText)
	address, valid := normalizeAddress(address)
	if err != nil || port < 1 || port > 65535 || !valid || credential == "" {
		return node, invalid
	}
	node.Fields = Fields{Address: address, Port: port, Protocol: scheme, Params: map[string]string{}}
	for key, values := range params {
		if len(values) != 1 {
			return node, unsupported
		}
		if values[0] != "" && key != "headerType" && key != "encryption" && key != "allowInsecure" {
			node.Fields.Params[key] = values[0]
		}
	}
	node.credential = credential
	node.Name = cmp.Or(strings.TrimSpace(node.Name), address)
	server := object{"address": address, "port": port}
	settings := object{"servers": []object{server}}
	switch scheme {
	case "ss":
		scheme = "shadowsocks"
		if !strings.Contains(credential, ":") {
			raw, err := decode(credential)
			if err != nil {
				return node, invalid
			}
			credential = string(raw)
		}
		method, password, _ := strings.Cut(credential, ":")
		if method == "" || password == "" || len(params) != 0 {
			return node, unsupported
		}
		server["method"], server["password"] = method, password
		node.Fields.Method, node.credential = method, password
	case "trojan":
		server["password"] = credential
		if !params.Has("security") {
			params.Set("security", "tls")
		}
	default:
		user := object{"id": credential}
		if scheme == "vless" {
			if cmp.Or(params.Get("encryption"), "none") != "none" {
				return node, unsupported
			}
			user["encryption"], user["flow"] = "none", params.Get("flow")
			params.Del("encryption")
		} else {
			user["security"] = cmp.Or(params.Get("scy"), "auto")
			params.Del("scy")
		}
		server["users"] = []object{user}
		settings = object{"vnext": []object{server}}
	}
	node.Protocol = scheme
	stream, err := node.stream(params)
	if err != nil {
		return Node{}, err
	}
	node.Outbound = object{"protocol": scheme, "settings": settings, "streamSettings": stream}
	if scheme != "shadowsocks" {
		node.Fields.Params["type"], node.Fields.Params["security"] = node.Network, node.Security
	}
	return node, nil
}

// URI 用方括号区分 IPv6 和端口；VMess JSON 和表单中的地址与端口分开，统一传给内核裸地址。
func normalizeAddress(address string) (string, bool) {
	if strings.ContainsAny(address, ":[]") {
		if strings.HasPrefix(address, "[") && strings.HasSuffix(address, "]") {
			address = address[1 : len(address)-1]
		}
		ip, err := netip.ParseAddr(address)
		return ip.String(), err == nil && ip.Is6() && ip.Zone() == ""
	}
	return address, address != "" && !strings.ContainsAny(address, " /\\\t\r\n@?#%\x00")
}

func (node *Node) stream(params url.Values) (object, error) {
	// 按传输方式消费允许的字段，拒绝无法转换的参数，避免静默改变出站行为。
	take := func(key string) string {
		value := params.Get(key)
		if len(params[key]) == 1 {
			params.Del(key)
		}
		return value
	}
	node.Network, node.Security = cmp.Or(take("type"), "tcp"), cmp.Or(take("security"), "none")
	if node.Network == "raw" {
		node.Network = "tcp"
	}
	if flow := take("flow"); flow != "" && (node.Protocol != "vless" || flow != "xtls-rprx-vision" || node.Network != "tcp" || node.Security == "none") {
		return nil, unsupported
	}
	stream := object{"network": node.Network, "security": node.Security}
	switch node.Network {
	case "tcp":
		if cmp.Or(take("headerType"), "none") != "none" {
			return nil, unsupported
		}
	case "ws", "xhttp":
		options := object{"host": take("host"), "path": take("path")}
		if node.Network == "xhttp" {
			mode := take("mode")
			switch mode {
			case "", "auto", "packet-up", "stream-up", "stream-one":
				options["mode"] = mode
			default:
				return nil, unsupported
			}
		}
		stream[node.Network+"Settings"] = options
	case "grpc":
		mode := take("mode")
		if mode != "" && mode != "gun" && mode != "multi" {
			return nil, unsupported
		}
		stream["grpcSettings"] = object{"serviceName": take("serviceName"), "authority": take("authority"), "multiMode": mode == "multi"}
	default:
		return nil, unsupported
	}
	switch node.Security {
	case "none":
	case "tls":
		options := object{"serverName": take("sni"), "fingerprint": take("fp")}
		if alpn := take("alpn"); alpn != "" {
			options["alpn"] = strings.Split(alpn, ",")
		}
		if flag := take("allowInsecure"); flag != "" && flag != "0" && flag != "false" {
			return nil, unsupported
		}
		stream["tlsSettings"] = options
	case "reality":
		key, sni, short := take("pbk"), take("sni"), take("sid")
		decoded, err := base64.RawURLEncoding.DecodeString(key)
		_, hexErr := hex.DecodeString(short)
		if node.Network == "ws" || sni == "" || err != nil || len(decoded) != 32 || hexErr != nil || len(short) > 16 {
			return nil, unsupported
		}
		stream["realitySettings"] = object{"serverName": sni, "fingerprint": cmp.Or(take("fp"), "chrome"), "publicKey": key, "shortId": short, "spiderX": take("spx")}
	default:
		return nil, unsupported
	}
	for _, values := range params {
		if len(values) != 1 || values[0] != "" {
			return nil, unsupported
		}
	}
	return stream, nil
}
