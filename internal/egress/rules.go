package egress

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

const maxBytes = 16 << 20

type Rules struct {
	IPv4, IPv6 int
	index      map[netip.Prefix]struct{}
	lengths    []int
}

func (rules *Rules) Contains(ip netip.Addr) bool {
	if rules == nil || !Public(ip) {
		return false
	}
	for _, bits := range rules.lengths {
		if bits <= ip.BitLen() {
			if _, ok := rules.index[netip.PrefixFrom(ip, bits).Masked()]; ok {
				return true
			}
		}
	}
	return false
}

func ParseRules(sources ...[]byte) (*Rules, []byte, error) {
	rules := &Rules{index: make(map[netip.Prefix]struct{})}
	var normalized bytes.Buffer
	var seen [129]bool
	for index, data := range sources {
		scanner := bufio.NewScanner(bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))))
		valid := false
		for line := 1; scanner.Scan(); line++ {
			text, _, _ := strings.Cut(scanner.Text(), "#")
			text = strings.TrimSpace(text)
			if text == "" {
				continue
			}
			prefix, err := netip.ParsePrefix(text)
			if err != nil {
				if ip, err := netip.ParseAddr(text); err == nil && ip.Zone() == "" {
					prefix = netip.PrefixFrom(ip.Unmap(), ip.Unmap().BitLen())
				}
			}
			prefix = prefix.Masked()
			if !prefix.IsValid() || prefix.Bits() == 0 || prefix.Addr().Is4In6() {
				return nil, nil, fmt.Errorf("规则源 %d 第 %d 行不是有效 IP 或网段", index+1, line)
			}
			valid = true
			if _, ok := rules.index[prefix]; ok {
				continue
			}
			if len(rules.index) >= 250000 {
				return nil, nil, errors.New("规则总数超过 25 万条")
			}
			rules.index[prefix] = struct{}{}
			if !seen[prefix.Bits()] {
				seen[prefix.Bits()] = true
				rules.lengths = append(rules.lengths, prefix.Bits())
			}
			if prefix.Addr().Is4() {
				rules.IPv4++
			} else {
				rules.IPv6++
			}
			fmt.Fprintln(&normalized, prefix)
		}
		if scanner.Err() != nil || !valid {
			return nil, nil, fmt.Errorf("规则源 %d 为空或行过长", index+1)
		}
	}
	if len(rules.index) == 0 {
		return nil, nil, errors.New("请填写大陆 IP 列表 URL")
	}
	return rules, normalized.Bytes(), nil
}

func Fetch(ctx context.Context, urls []string, upstream, doh string) (*Rules, []byte, error) {
	router, err := NewRouter(upstream, doh, nil)
	if err != nil {
		return nil, nil, err
	}
	defer router.Close()
	client := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{DialContext: router.DialContext}, CheckRedirect: func(req *http.Request, previous []*http.Request) error {
		if len(previous) > 5 || !ValidHTTPS(req.URL.String()) {
			return ErrAddress
		}
		return nil
	}}
	defer client.CloseIdleConnections()
	var sources [][]byte
	remaining := int64(maxBytes)
	for index, raw := range urls {
		if !ValidHTTPS(raw) {
			return nil, nil, ErrAddress
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
		if err != nil {
			return nil, nil, ErrAddress
		}
		res, err := client.Do(req)
		if err != nil {
			return nil, nil, fmt.Errorf("无法下载规则源 %d，请检查地址与下载出口", index+1)
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, remaining+1))
		res.Body.Close()
		if res.StatusCode != http.StatusOK || err != nil {
			return nil, nil, fmt.Errorf("规则源 %d 读取失败（HTTP %d）", index+1, res.StatusCode)
		}
		remaining -= int64(len(data))
		if remaining < 0 {
			return nil, nil, errors.New("规则下载总量超过 16 MiB")
		}
		sources = append(sources, data)
	}
	return ParseRules(sources...)
}
