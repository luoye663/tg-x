package egress

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// 网页任务已持有出口引用，可直接复用对应的解析器和公网检查，避免多转发一次。
var gateways sync.Map

func WebRouter(upstream string) (*Router, error) {
	if value, ok := gateways.Load(upstream); ok {
		return value.(*Router), nil
	}
	return NewRouter(upstream, "", nil)
}

type Gateway struct {
	Proxy    string
	password string
	listener net.Listener
	router   *Router
	refs     atomic.Int64
	ctx      context.Context
	cancel   context.CancelFunc
}

func Listen(router *Router) (*Gateway, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, errors.New("无法启动本地分流代理")
	}
	ctx, cancel := context.WithCancel(context.Background())
	gate := &Gateway{listener: listener, router: router, password: rand.Text(), ctx: ctx, cancel: cancel}
	gate.Proxy = "socks5://tgx:" + gate.password + "@" + listener.Addr().String()
	gate.refs.Store(1)
	gateways.Store(gate.Proxy, router)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go gate.serve(conn)
		}
	}()
	return gate, nil
}

func (gate *Gateway) Acquire() {
	if gate != nil {
		gate.refs.Add(1)
	}
}

func (gate *Gateway) Release() {
	if gate != nil && gate.refs.Add(-1) == 0 {
		gateways.Delete(gate.Proxy)
		gate.cancel()
		gate.listener.Close()
		gate.router.Close()
	}
}

func readField(reader io.Reader) ([]byte, error) {
	var length [1]byte
	if _, err := io.ReadFull(reader, length[:]); err != nil || length[0] == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	value := make([]byte, length[0])
	_, err := io.ReadFull(reader, value)
	return value, err
}

// 仅允许带本实例随机凭据的 SOCKS5 CONNECT，拒绝无认证、BIND 和 UDP 请求。
func (gate *Gateway) handshake(conn io.ReadWriter) (string, error) {
	var header [4]byte
	if _, err := io.ReadFull(conn, header[:1]); err != nil || header[0] != 5 {
		return "", ErrAddress
	}
	methods, err := readField(conn)
	if err != nil || !bytes.Contains(methods, []byte{2}) {
		conn.Write([]byte{5, 255})
		return "", ErrAddress
	}
	conn.Write([]byte{5, 2})
	if _, err := io.ReadFull(conn, header[:1]); err != nil || header[0] != 1 {
		return "", ErrAddress
	}
	user, err := readField(conn)
	if err != nil {
		return "", err
	}
	password, err := readField(conn)
	if err != nil || string(user) != "tgx" || subtle.ConstantTimeCompare(password, []byte(gate.password)) != 1 {
		conn.Write([]byte{1, 1})
		return "", ErrAddress
	}
	conn.Write([]byte{1, 0})
	if _, err := io.ReadFull(conn, header[:]); err != nil || header[0] != 5 || header[1] != 1 || header[2] != 0 {
		return "", ErrAddress
	}
	var host string
	switch header[3] {
	case 1, 4:
		length := net.IPv4len
		if header[3] == 4 {
			length = net.IPv6len
		}
		ip := make(net.IP, length)
		if _, err := io.ReadFull(conn, ip); err != nil {
			return "", err
		}
		host = ip.String()
	case 3:
		domain, err := readField(conn)
		if err != nil {
			return "", err
		}
		host = string(domain)
	default:
		return "", ErrAddress
	}
	if _, err := io.ReadFull(conn, header[:2]); err != nil {
		return "", err
	}
	return net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(header[:2])))), nil
}

func (gate *Gateway) serve(conn net.Conn) {
	defer conn.Close()
	stop := context.AfterFunc(gate.ctx, func() { conn.Close() })
	defer stop()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	address, err := gate.handshake(conn)
	if err != nil {
		return
	}
	conn.SetDeadline(time.Time{})
	ctx, cancel := context.WithTimeout(gate.ctx, 30*time.Second)
	remote, err := gate.router.DialContext(ctx, "tcp", address)
	cancel()
	if err != nil {
		conn.Write([]byte{5, 4, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer remote.Close()
	if _, err := conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	go func() { io.Copy(remote, conn); remote.Close() }()
	io.Copy(conn, remote)
}
