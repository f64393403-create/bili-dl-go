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
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type dnsCacheEntry struct {
	ips     []string
	expires time.Time
}

var (
	dnsMu    sync.Mutex
	dnsCache = make(map[string]dnsCacheEntry)
)

// FlushDNSCache removes a single host from the in-memory DNS cache so retries
// re-resolve fresh addresses.
func FlushDNSCache(host string) {
	if host == "" {
		return
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	dnsMu.Lock()
	delete(dnsCache, strings.ToLower(host))
	dnsMu.Unlock()
}

// ResetDNSCache clears all cached DNS entries.
func ResetDNSCache() {
	dnsMu.Lock()
	dnsCache = make(map[string]dnsCacheEntry)
	dnsMu.Unlock()
}

func promoteCachedIP(host, workingIP string) {
	key := strings.ToLower(host)
	dnsMu.Lock()
	defer dnsMu.Unlock()
	ent, ok := dnsCache[key]
	if !ok || len(ent.ips) <= 1 || ent.ips[0] == workingIP {
		return
	}
	reordered := make([]string, 0, len(ent.ips))
	reordered = append(reordered, workingIP)
	for _, ip := range ent.ips {
		if ip != workingIP {
			reordered = append(reordered, ip)
		}
	}
	ent.ips = reordered
	dnsCache[key] = ent
}

// resolveHostCached resolves host into an ordered list of candidate IPs (IPv4
// first, then IPv6) without blocking on routers that drop IPv6 AAAA queries.
func resolveHostCached(ctx context.Context, host string) ([]string, error) {
	if net.ParseIP(host) != nil {
		return []string{host}, nil
	}
	key := strings.ToLower(host)
	now := time.Now()

	dnsMu.Lock()
	if ent, ok := dnsCache[key]; ok && len(ent.ips) > 0 && now.Before(ent.expires) {
		cp := append([]string(nil), ent.ips...)
		dnsMu.Unlock()
		return cp, nil
	}
	dnsMu.Unlock()

	var ips []string
	var lastErr error

	for attempt := 0; attempt < 2; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		lctx, cancel := context.WithTimeout(ctx, 2200*time.Millisecond)
		type lookupRes struct {
			addrs []netip.Addr
			err   error
		}
		v4Ch := make(chan lookupRes, 1)
		v6Ch := make(chan lookupRes, 1)

		go func() {
			a, e := net.DefaultResolver.LookupNetIP(lctx, "ip4", host)
			v4Ch <- lookupRes{addrs: a, err: e}
		}()
		go func() {
			a, e := net.DefaultResolver.LookupNetIP(lctx, "ip6", host)
			v6Ch <- lookupRes{addrs: a, err: e}
		}()

		var v4, v6 lookupRes
		select {
		case v4 = <-v4Ch:
			if len(v4.addrs) > 0 {
				// IPv4 succeeded: collect IPv6 only if it arrives within 60ms so broken
				// AAAA DNS forwarders never stall request startup.
				select {
				case v6 = <-v6Ch:
				case <-time.After(60 * time.Millisecond):
				}
			} else {
				v6 = <-v6Ch
			}
		case v6 = <-v6Ch:
			v4 = <-v4Ch
		}
		cancel()

		seen := make(map[string]struct{})
		for _, a := range v4.addrs {
			s := a.Unmap().String()
			if _, ok := seen[s]; !ok {
				seen[s] = struct{}{}
				ips = append(ips, s)
			}
		}
		for _, a := range v6.addrs {
			s := a.String()
			if _, ok := seen[s]; !ok {
				seen[s] = struct{}{}
				ips = append(ips, s)
			}
		}
		if len(ips) > 0 {
			break
		}
		if v4.err != nil {
			lastErr = v4.err
		} else if v6.err != nil {
			lastErr = v6.err
		}
		time.Sleep(50 * time.Millisecond)
	}

	if len(ips) == 0 {
		if lastErr == nil {
			lastErr = fmt.Errorf("无法解析域名 %s", host)
		}
		return nil, lastErr
	}

	dnsMu.Lock()
	dnsCache[key] = dnsCacheEntry{ips: append([]string(nil), ips...), expires: now.Add(5 * time.Minute)}
	dnsMu.Unlock()
	return ips, nil
}

// ResolveEnvProxy returns the first configured proxy URL from standard proxy
// environment variables (HTTPS_PROXY, HTTP_PROXY, ALL_PROXY and lowercase variants).
func ResolveEnvProxy() string {
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

// BuildHTTPTransport constructs an HTTP/2-capable *http.Transport honoring
// direct connections, HTTP/HTTPS proxies, and SOCKS5/SOCKS5H proxies using only
// the Go standard library, with multi-IP failover and non-blocking DNS caching.
func BuildHTTPTransport(proxyStr string, insecure bool) (*http.Transport, error) {
	baseDialer := &net.Dialer{
		Timeout:       6 * time.Second,
		KeepAlive:     30 * time.Second,
		FallbackDelay: 250 * time.Millisecond,
	}

	multiIPDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil || net.ParseIP(host) != nil {
			return baseDialer.DialContext(ctx, network, addr)
		}

		ips, rerr := resolveHostCached(ctx, host)
		if rerr != nil || len(ips) == 0 {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return baseDialer.DialContext(ctx, network, addr)
		}

		limit := len(ips)
		if limit > 4 {
			limit = 4
		}
		var lastErr error
		for i := 0; i < limit; i++ {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			perIPTimeout := 3500 * time.Millisecond
			if limit == 1 {
				perIPTimeout = 6 * time.Second
			}
			ipCtx, cancel := context.WithTimeout(ctx, perIPTimeout)
			conn, derr := baseDialer.DialContext(ipCtx, network, net.JoinHostPort(ips[i], port))
			cancel()
			if derr == nil {
				if i > 0 {
					promoteCachedIP(host, ips[i])
				}
				return conn, nil
			}
			lastErr = derr
		}

		FlushDNSCache(host)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if conn, derr := baseDialer.DialContext(ctx, network, addr); derr == nil {
			return conn, nil
		}
		return nil, lastErr
	}

	tr := &http.Transport{
		DialContext:           multiIPDial,
		TLSHandshakeTimeout:   8 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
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

	// Special sentinel "@env" uses Go's http.ProxyFromEnvironment (respecting NO_PROXY)
	// for HTTP/HTTPS proxies, or falls back to SOCKS5 when ALL_PROXY/HTTPS_PROXY is socks5://.
	if p == "@env" {
		envP := ResolveEnvProxy()
		if envP == "" {
			return tr, nil
		}
		if u, parseErr := url.Parse(envP); parseErr == nil {
			sc := strings.ToLower(u.Scheme)
			if sc == "http" || sc == "https" {
				tr.Proxy = http.ProxyFromEnvironment
				return tr, nil
			}
		}
		p = envP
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

// NewHTTP11FallbackClient returns an *http.Client sharing base's DialContext and
// Proxy configuration but forcing HTTP/1.1 over TLS (disabling HTTP/2 ALPN).
// This defeats middleboxes, TUN drivers, or MTU blackholes that stall HTTP/2 frames.
func NewHTTP11FallbackClient(base *http.Transport) *http.Client {
	var tlsCfg *tls.Config
	if base != nil && base.TLSClientConfig != nil {
		tlsCfg = base.TLSClientConfig.Clone()
	} else {
		tlsCfg = &tls.Config{}
	}
	tlsCfg.NextProtos = []string{"http/1.1"}

	tr := &http.Transport{
		TLSHandshakeTimeout:   8 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		DisableCompression:    true,
		ForceAttemptHTTP2:     false,
		TLSClientConfig:       tlsCfg,
		TLSNextProto:          make(map[string]func(string, *tls.Conn) http.RoundTripper),
	}
	if base != nil {
		tr.DialContext = base.DialContext
		tr.Proxy = base.Proxy
	}
	return &http.Client{Transport: tr}
}

// NewCDNStreamClient builds a dedicated multi-socket pooled HTTP/1.1 Keep-Alive
// client for high-concurrency CDN Range transfers.
//
// Unlike HTTP/2 multiplexing (which funnels all 32 streams and thousands of
// multi-GB Range chunks onto a single TCP socket subject to head-of-line
// blocking, stream-queue starvation, and per-socket CDN flow policing), pooled
// HTTP/1.1 gives each worker its own persistent Keep-Alive TCP connection.
func NewCDNStreamClient(base *http.Transport) (*http.Client, *http.Transport) {
	var tlsCfg *tls.Config
	if base != nil && base.TLSClientConfig != nil {
		tlsCfg = base.TLSClientConfig.Clone()
	} else {
		tlsCfg = &tls.Config{}
	}
	tlsCfg.NextProtos = []string{"http/1.1"}

	tr := &http.Transport{
		TLSHandshakeTimeout:   8 * time.Second,
		ResponseHeaderTimeout: 12 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		DisableCompression:    true,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   64,
		ReadBufferSize:        256 * 1024,
		WriteBufferSize:       32 * 1024,
		TLSClientConfig:       tlsCfg,
		TLSNextProto:          make(map[string]func(string, *tls.Conn) http.RoundTripper),
	}
	if base != nil {
		tr.DialContext = base.DialContext
		tr.Proxy = base.Proxy
	}
	return &http.Client{Transport: tr}, tr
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
