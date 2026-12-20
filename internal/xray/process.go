package xray

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"sync/atomic"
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

func Start(parent context.Context, node Node) (*Process, error) {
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
