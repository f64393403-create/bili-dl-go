package downloader

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type dnsCacheEntry struct {
	ip      string
	expires time.Time
}

var (
	dnsMu    sync.Mutex
	dnsCache = make(map[string]dnsCacheEntry)
)

func resolveHostCached(ctx context.Context, host string) (string, error) {
	if net.ParseIP(host) != nil {
		return host, nil
	}
	key := strings.ToLower(host)
	now := time.Now()

	dnsMu.Lock()
	if ent, ok := dnsCache[key]; ok && now.Before(ent.expires) {
		dnsMu.Unlock()
		return ent.ip, nil
	}
	dnsMu.Unlock()

	var addrs []net.IPAddr
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		lctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		addrs, err = net.DefaultResolver.LookupIPAddr(lctx, host)
		cancel()
		if err == nil && len(addrs) > 0 {
			break
		}
		time.Sleep(time.Duration(attempt+1) * 60 * time.Millisecond)
	}
	if err != nil || len(addrs) == 0 {
		if err == nil {
			err = fmt.Errorf("无法解析域名 %s", host)
		}
		return "", err
	}

	// Prefer IPv4 when available to avoid broken dual-stack IPv6 routes, falling back to first IP.
	chosen := addrs[0].IP.String()
	for _, a := range addrs {
		if a.IP.To4() != nil {
			chosen = a.IP.String()
			break
		}
	}

	dnsMu.Lock()
	dnsCache[key] = dnsCacheEntry{ip: chosen, expires: now.Add(5 * time.Minute)}
	dnsMu.Unlock()
	return chosen, nil
}

// BuildHTTPTransport constructs an HTTP/2-capable *http.Transport honoring
// direct connections, HTTP/HTTPS proxies, and SOCKS5/SOCKS5H proxies using only
// the Go standard library, with cached/retried DNS resolution to prevent DNS storms.
func BuildHTTPTransport(proxyStr string, insecure bool) (*http.Transport, error) {
	baseDialer := &net.Dialer{
		Timeout:   8 * time.Second,
		KeepAlive: 30 * time.Second,
	}

	cachedDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err == nil {
			if ip, rerr := resolveHostCached(ctx, host); rerr == nil {
				addr = net.JoinHostPort(ip, port)
			}
		}
		return baseDialer.DialContext(ctx, network, addr)
	}

	tr := &http.Transport{
		DialContext:           cachedDial,
		TLSHandshakeTimeout:   8 * time.Second,
		ResponseHeaderTimeout: 12 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		IdleConnTimeout:       60 * time.Second,
		DisableCompression:    true,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          128,
		MaxIdleConnsPerHost:   64,
		ReadBufferSize:        256 * 1024,
		WriteBufferSize:       64 * 1024,
	}

	if insecure {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec
	}

	p := strings.TrimSpace(proxyStr)
	if p == "" {
		return tr, nil
	}

	u, err := url.Parse(p)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("无效代理地址 %q", proxyStr)
	}

	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https":
		tr.Proxy = http.ProxyURL(u)
	case "socks5", "socks5h":
		proxyAddr := u.Host
		if _, _, splitErr := net.SplitHostPort(proxyAddr); splitErr != nil {
			proxyAddr = net.JoinHostPort(proxyAddr, "1080")
		}
		var user, pass string
		if u.User != nil {
			user = u.User.Username()
			pass, _ = u.User.Password()
		}
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialSOCKS5(ctx, baseDialer, proxyAddr, user, pass, addr)
		}
	default:
		return nil, fmt.Errorf("不支持的代理协议 %q", u.Scheme)
	}

	return tr, nil
}

// dialSOCKS5 implements an RFC 1928 / RFC 1929 SOCKS5 client handshake with
// domain-name (ATYP=0x03) or IP addressing using zero external dependencies.
func dialSOCKS5(ctx context.Context, dialer *net.Dialer, proxyAddr, user, pass, targetAddr string) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(targetAddr)
	if err != nil {
		return nil, err
	}
	portNum, err := strconv.Atoi(portStr)
	if err != nil || portNum < 1 || portNum > 65535 {
		return nil, fmt.Errorf("无效目标端口 %q", portStr)
	}

	conn, err := dialer.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, err
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	}

	fail := func(e error) (net.Conn, error) {
		_ = conn.Close()
		return nil, e
	}

	// Greeting: offer NO AUTH (0x00), plus USERNAME/PASSWORD (0x02) when credentials exist.
	var greeting []byte
	if user != "" {
		greeting = []byte{0x05, 0x02, 0x00, 0x02}
	} else {
		greeting = []byte{0x05, 0x01, 0x00}
	}
	if _, err := conn.Write(greeting); err != nil {
		return fail(err)
	}

	var methodResp [2]byte
	if _, err := io.ReadFull(conn, methodResp[:]); err != nil {
		return fail(err)
	}
	if methodResp[0] != 0x05 {
		return fail(errors.New("SOCKS5 协议版本不匹配"))
	}

	switch methodResp[1] {
	case 0x00:
		// No authentication required.
	case 0x02:
		if len(user) > 255 || len(pass) > 255 {
			return fail(errors.New("SOCKS5 凭据过长"))
		}
		authReq := make([]byte, 0, 3+len(user)+len(pass))
		authReq = append(authReq, 0x01, byte(len(user)))
		authReq = append(authReq, user...)
		authReq = append(authReq, byte(len(pass)))
		authReq = append(authReq, pass...)
		if _, err := conn.Write(authReq); err != nil {
			return fail(err)
		}
		var authResp [2]byte
		if _, err := io.ReadFull(conn, authResp[:]); err != nil {
			return fail(err)
		}
		if authResp[1] != 0x00 {
			return fail(errors.New("SOCKS5 用户名或密码认证失败"))
		}
	default:
		return fail(fmt.Errorf("SOCKS5 代理拒绝认证方式 (0x%02x)", methodResp[1]))
	}

	// CONNECT request (CMD=0x01).
	req := []byte{0x05, 0x01, 0x00}
	if ip := net.ParseIP(host); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			req = append(req, 0x01)
			req = append(req, ip4...)
		} else {
			req = append(req, 0x04)
			req = append(req, ip.To16()...)
		}
	} else {
		if len(host) > 255 {
			return fail(errors.New("SOCKS5 目标域名过长"))
		}
		req = append(req, 0x03, byte(len(host)))
		req = append(req, host...)
	}
	var portBytes [2]byte
	binary.BigEndian.PutUint16(portBytes[:], uint16(portNum))
	req = append(req, portBytes[:]...)

	if _, err := conn.Write(req); err != nil {
		return fail(err)
	}

	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return fail(err)
	}
	if hdr[0] != 0x05 || hdr[1] != 0x00 {
		return fail(fmt.Errorf("SOCKS5 连接目标失败 (code=0x%02x)", hdr[1]))
	}

	var discardLen int
	switch hdr[3] {
	case 0x01:
		discardLen = 4 + 2
	case 0x04:
		discardLen = 16 + 2
	case 0x03:
		var dlen [1]byte
		if _, err := io.ReadFull(conn, dlen[:]); err != nil {
			return fail(err)
		}
		discardLen = int(dlen[0]) + 2
	default:
		return fail(fmt.Errorf("SOCKS5 未知地址类型 0x%02x", hdr[3]))
	}
	if _, err := io.CopyN(io.Discard, conn, int64(discardLen)); err != nil {
		return fail(err)
	}

	// Clear handshake deadline for streaming transfer.
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}
