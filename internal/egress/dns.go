package egress

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/idna"
)

type answer struct {
	ips     []netip.Addr
	expires time.Time
}

type resolver struct {
	endpoint string
	client   *http.Client
	mu       sync.Mutex
	cache    map[string]answer
}

var ErrDNS = errors.New("代理 DoH 解析失败，请检查 DNS 服务和代理连接")

func parseAnswer(data []byte, question dnsmessage.Question, now time.Time) (answer, error) {
	var msg dnsmessage.Message
	if msg.Unpack(data) != nil || !msg.Response || msg.Truncated || msg.ID != 0 || msg.RCode != dnsmessage.RCodeSuccess || len(msg.Questions) != 1 || msg.Questions[0] != question {
		return answer{}, ErrDNS
	}
	// 只接受查询名及其 CNAME 链上的地址，缓存上限受整条链的最短 TTL 限制。
	name := question.Name.String()
	ttl := uint32(3600)
	for depth := 0; ; depth++ {
		if depth > 16 {
			return answer{}, ErrDNS
		}
		alias := ""
		for _, record := range msg.Answers {
			if cname, ok := record.Body.(*dnsmessage.CNAMEResource); ok && strings.EqualFold(record.Header.Name.String(), name) {
				alias = cname.CNAME.String()
				ttl = min(ttl, record.Header.TTL)
				break
			}
		}
		if alias == "" {
			break
		}
		name = alias
	}
	var ips []netip.Addr
	for _, record := range msg.Answers {
		if record.Header.Class != dnsmessage.ClassINET || record.Header.Type != question.Type || !strings.EqualFold(record.Header.Name.String(), name) {
			continue
		}
		switch value := record.Body.(type) {
		case *dnsmessage.AResource:
			ips = append(ips, netip.AddrFrom4(value.A))
		case *dnsmessage.AAAAResource:
			ips = append(ips, netip.AddrFrom16(value.AAAA).Unmap())
		}
		ttl = min(ttl, record.Header.TTL)
	}
	return answer{ips, now.Add(time.Duration(ttl) * time.Second)}, nil
}

func (resolver *resolver) query(ctx context.Context, question dnsmessage.Question) (answer, error) {
	msg := dnsmessage.Message{Header: dnsmessage.Header{RecursionDesired: true}, Questions: []dnsmessage.Question{question}}
	data, err := msg.Pack()
	if err != nil {
		return answer{}, ErrDNS
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, resolver.endpoint, bytes.NewReader(data))
	if err != nil {
		return answer{}, ErrDNS
	}
	req.Header.Set("Content-Type", "application/dns-message")
	req.Header.Set("Accept", "application/dns-message")
	res, err := resolver.client.Do(req)
	if err != nil {
		return answer{}, ErrDNS
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return answer{}, ErrDNS
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 65536))
	if err != nil || len(body) > 65535 {
		return answer{}, ErrDNS
	}
	return parseAnswer(body, question, time.Now())
}

func (resolver *resolver) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	host, err := idna.Lookup.ToASCII(strings.TrimSuffix(host, "."))
	if err != nil || host == "" {
		return nil, ErrDNS
	}
	resolver.mu.Lock()
	cached := resolver.cache[host]
	resolver.mu.Unlock()
	if time.Now().Before(cached.expires) {
		return cached.ips, nil
	}
	name, err := dnsmessage.NewName(host + ".")
	if err != nil {
		return nil, ErrDNS
	}
	var results [2]answer
	var failures [2]error
	var group sync.WaitGroup
	for index, kind := range []dnsmessage.Type{dnsmessage.TypeA, dnsmessage.TypeAAAA} {
		group.Go(func() {
			results[index], failures[index] = resolver.query(ctx, dnsmessage.Question{Name: name, Type: kind, Class: dnsmessage.ClassINET})
		})
	}
	group.Wait()
	combined := results[0]
	combined.ips = append(combined.ips, results[1].ips...)
	if failures[0] != nil || failures[1] != nil || len(combined.ips) == 0 {
		return nil, ErrDNS
	}
	if results[1].expires.Before(combined.expires) {
		combined.expires = results[1].expires
	}
	resolver.mu.Lock()
	if len(resolver.cache) >= 2048 {
		clear(resolver.cache)
	}
	resolver.cache[host] = combined
	resolver.mu.Unlock()
	return combined.ips, nil
}
