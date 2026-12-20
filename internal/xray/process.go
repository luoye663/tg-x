package xray

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"
	"time"
)

type Process struct {
	Proxy string
	Name  string
	refs  atomic.Int64
	done  chan struct{}
	stop  context.CancelFunc
}

func (proc *Process) Alive() bool {
	if proc == nil {
		return false
	}
	select {
	case <-proc.done:
		return false
	default:
		return true
	}
}

// 当前出口和每个在途任务各持有一个引用，切换时只释放出口自身的引用。
func (proc *Process) Acquire() func() {
	proc.refs.Add(1)
	return proc.Release
}

func (proc *Process) Release() {
	if proc != nil && proc.refs.Add(-1) == 0 {
		proc.stop()
		<-proc.done
	}
}

func routeError(err error) error {
	switch {
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.EADDRNOTAVAIL), errors.Is(err, syscall.EAFNOSUPPORT):
		return errors.New("无法路由到 IPv6 节点，请检查宿主机和容器的 IPv6 地址及路由，或改用 IPv4 节点")
	}
	return nil
}

// 仅对 IPv6 字面量查询本地路由。UDP connect 不发送数据，域名仍由 Xray 选择地址族。
func (node Node) checkRoute() error {
	ip, err := netip.ParseAddr(node.Fields.Address)
	if err != nil || !ip.Unmap().Is6() {
		return nil
	}
	conn, err := net.DialUDP("udp6", nil, &net.UDPAddr{IP: ip.AsSlice(), Port: node.Fields.Port})
	if err != nil {
		return routeError(err)
	}
	conn.Close()
	return nil
}

func Start(parent context.Context, node Node) (*Process, error) {
	if err := node.checkRoute(); err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, errors.New("无法分配 Xray 本地端口")
	}
	address := listener.Addr().(*net.TCPAddr)
	password := rand.Text()
	inbound := object{"listen": "127.0.0.1", "port": address.Port, "protocol": "socks", "settings": object{
		"auth": "password", "accounts": []object{{"user": "tgx", "pass": password}},
	}}
	// 使用标准输入传递配置，链接凭据不进入命令行、日志或临时文件。
	data, err := json.Marshal(object{"log": object{"loglevel": "none"}, "inbounds": []object{inbound}, "outbounds": []object{node.Outbound}})
	listener.Close()
	if err != nil {
		return nil, invalid
	}
	ctx, cancel := context.WithCancel(parent)
	cmd := exec.CommandContext(ctx, cmp.Or(os.Getenv("TGX_XRAY_PATH"), "xray"), "run", "-format", "json", "-config", "stdin:")
	cmd.Stdin = bytes.NewReader(data)
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, errors.New("无法启动 Xray，请检查 TGX_XRAY_PATH 和执行权限")
	}
	proc := &Process{Name: node.Name, Proxy: "socks5://tgx:" + password + "@" + address.String(), done: make(chan struct{}), stop: cancel}
	proc.refs.Store(1)
	go func() {
		cmd.Wait()
		close(proc.done)
	}()
	ready, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	dialer := net.Dialer{Timeout: 100 * time.Millisecond}
	for {
		select {
		case <-ready.Done():
			proc.Release()
			return nil, errors.New("Xray 启动超时")
		case <-proc.done:
			proc.Release()
			return nil, errors.New("Xray 启动失败，请检查节点参数和内核版本")
		case <-time.After(40 * time.Millisecond):
			conn, err := dialer.DialContext(ready, "tcp4", address.String())
			if err == nil {
				conn.Close()
				return proc, nil
			}
		}
	}
}
