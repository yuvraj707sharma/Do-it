package config

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	dnsCacheFreshTTL   = 60 * time.Second
	dnsCacheStaleTTL   = 15 * time.Minute
	nsDiscoverCacheTTL = 10 * time.Second
)

type cachedDNSRecord struct {
	packet    []byte
	fetchedAt time.Time
}

// ResilientDNSResolver resolves DNS wire queries across dynamic OS/Android DHCP DNS servers
// (getprop net.dns*, /etc/resolv.conf, /proc/net/route), public UDP/TCP (:53), HTTP/2 DoH (:443),
// and Google JSON DoH (/resolve) so hostnames resolve cleanly across network switches and firewalls.
type ResilientDNSResolver struct {
	mu                sync.RWMutex
	cache             map[string]cachedDNSRecord
	udpServers        []string
	tcpServers        []string
	dohEndpoints      []string
	jsonDoHEndpoints  []string
	dohClient         *http.Client
	discoveredServers []string
	discoveredAt      time.Time
	discoverDisabled  bool
}

// NewResilientDNSResolver constructs a production multi-transport DNS resolver.
func NewResilientDNSResolver() *ResilientDNSResolver {
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	dohTransport := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   3 * time.Second,
		ResponseHeaderTimeout: 4 * time.Second,
	}

	return &ResilientDNSResolver{
		cache:            make(map[string]cachedDNSRecord),
		udpServers:       []string{"1.1.1.1:53", "8.8.8.8:53", "9.9.9.9:53"},
		tcpServers:       []string{"1.1.1.1:53", "8.8.8.8:53"},
		dohEndpoints:     []string{"https://8.8.8.8/dns-query", "https://1.1.1.1/dns-query", "https://9.9.9.9/dns-query"},
		jsonDoHEndpoints: []string{"https://8.8.8.8/resolve"},
		dohClient: &http.Client{
			Transport: dohTransport,
			Timeout:   4 * time.Second,
		},
	}
}

var defaultResilientDNS *ResilientDNSResolver

// InstallResilientDNS replaces net.DefaultResolver with a resilient dynamic resolver.
func InstallResilientDNS() *ResilientDNSResolver {
	r := NewResilientDNSResolver()
	defaultResilientDNS = r
	net.DefaultResolver = r.NetResolver()
	return r
}

// RefreshActiveDNS clears cached discovered resolvers/DNS entries (called on network switch).
func RefreshActiveDNS() {
	if defaultResilientDNS != nil {
		defaultResilientDNS.InvalidateDiscovery()
	}
}

// InvalidateDiscovery forces immediate re-discovery of Android/OS nameservers on the next lookup
// and recycles idle DoH connections across network switches.
func (r *ResilientDNSResolver) InvalidateDiscovery() {
	r.mu.Lock()
	r.discoveredAt = time.Time{}
	r.discoveredServers = nil
	client := r.dohClient
	r.mu.Unlock()
	if client != nil {
		if tr, ok := client.Transport.(*http.Transport); ok && tr != nil {
			tr.CloseIdleConnections()
		}
	}
}

// NetResolver returns a *net.Resolver backed by this multi-transport resolver.
func (r *ResilientDNSResolver) NetResolver() *net.Resolver {
	return &net.Resolver{
		PreferGo: true,
		Dial:     r.Dial,
	}
}

// Dial implements net.Resolver.Dial by returning a virtual net.Conn whose Write accepts
// a DNS query (UDP raw or TCP 2-byte length-prefixed) and whose Read returns a framed response.
func (r *ResilientDNSResolver) Dial(ctx context.Context, network, _ string) (net.Conn, error) {
	if strings.HasPrefix(strings.ToLower(network), "tcp") {
		return &resilientDNSConn{
			resolver: r,
			ctx:      ctx,
			isTCP:    true,
		}, nil
	}
	// Go's net.Resolver checks for net.PacketConn to decide whether to use raw DNS packets vs
	// 2-byte TCP length-prefixed framing; wrapping UDP conns as PacketConn avoids 2-byte framing.
	return &resilientDNSPacketConn{
		resilientDNSConn: &resilientDNSConn{
			resolver: r,
			ctx:      ctx,
		},
	}, nil
}

func (r *ResilientDNSResolver) activeUDPServers() []string {
	r.mu.RLock()
	disabled := r.discoverDisabled
	cached := r.discoveredServers
	fetchedAt := r.discoveredAt
	base := r.udpServers
	r.mu.RUnlock()

	if disabled {
		return base
	}
	if time.Since(fetchedAt) < nsDiscoverCacheTTL && len(cached) > 0 {
		return cached
	}

	var dynamic []string
	dynamic = append(dynamic, readAndroidPropNameservers()...)
	dynamic = append(dynamic, readSystemNameservers("/etc/resolv.conf")...)
	dynamic = append(dynamic, readSystemNameservers("/data/data/com.termux/files/usr/etc/resolv.conf")...)
	dynamic = append(dynamic, readProcNetRouteGateways("/proc/net/route")...)
	dynamic = append(dynamic, base...)
	merged := dedupeServers(dynamic)

	r.mu.Lock()
	r.discoveredServers = merged
	r.discoveredAt = time.Now()
	r.mu.Unlock()
	return merged
}

// QueryWire executes a raw DNS wire-format query across dynamic local UDP, TCP, RFC 8484 HTTP/2 DoH, and JSON DoH.
func (r *ResilientDNSResolver) QueryWire(ctx context.Context, req []byte) ([]byte, error) {
	if len(req) < 12 {
		return nil, errors.New("dns query too short")
	}

	key := dnsQuestionKey(req)
	now := time.Now()
	if key != "" {
		r.mu.RLock()
		cached, ok := r.cache[key]
		r.mu.RUnlock()
		if ok && now.Sub(cached.fetchedAt) <= dnsCacheFreshTTL && len(cached.packet) >= 12 {
			return patchDNSTxID(cached.packet, req[0], req[1]), nil
		}
	}

	udpList := r.activeUDPServers()

	// Fast path: try primary local/Android DNS server cleanly (allows up to 1.8s on cellular hotspots).
	if len(udpList) > 0 {
		if resp, err := queryUDPOnce(ctx, udpList[0], req, 1800*time.Millisecond); err == nil && isValidDNSResponse(resp, req) {
			r.storeCache(key, resp, now)
			return resp, nil
		}
	}

	// Parallel race across all UDP, TCP :53, HTTP/2 DoH, and JSON DoH resolvers.
	raceCtx, raceCancel := context.WithTimeout(ctx, 4500*time.Millisecond)
	defer raceCancel()

	type dnsAttempt struct {
		resp []byte
		err  string
	}
	var tasks []func() dnsAttempt
	for _, srv := range udpList {
		srv := srv
		tasks = append(tasks, func() dnsAttempt {
			resp, err := queryUDPOnce(raceCtx, srv, req, 2200*time.Millisecond)
			if err != nil {
				return dnsAttempt{err: fmt.Sprintf("udp(%s):%v", srv, err)}
			}
			if !isValidDNSResponse(resp, req) {
				return dnsAttempt{err: fmt.Sprintf("udp(%s):invalid_resp", srv)}
			}
			return dnsAttempt{resp: resp}
		})
	}
	for _, srv := range r.tcpServers {
		srv := srv
		tasks = append(tasks, func() dnsAttempt {
			resp, err := queryTCPOnce(raceCtx, srv, req, 2200*time.Millisecond)
			if err != nil {
				return dnsAttempt{err: fmt.Sprintf("tcp(%s):%v", srv, err)}
			}
			if !isValidDNSResponse(resp, req) {
				return dnsAttempt{err: fmt.Sprintf("tcp(%s):invalid_resp", srv)}
			}
			return dnsAttempt{resp: resp}
		})
	}
	for _, endpoint := range r.dohEndpoints {
		endpoint := endpoint
		tasks = append(tasks, func() dnsAttempt {
			resp, err := r.queryDoHOnce(raceCtx, endpoint, req)
			if err != nil {
				return dnsAttempt{err: fmt.Sprintf("doh(%s):%v", endpoint, err)}
			}
			if !isValidDNSResponse(resp, req) {
				return dnsAttempt{err: fmt.Sprintf("doh(%s):invalid_resp", endpoint)}
			}
			return dnsAttempt{resp: resp}
		})
	}
	for _, endpoint := range r.jsonDoHEndpoints {
		endpoint := endpoint
		tasks = append(tasks, func() dnsAttempt {
			resp, err := r.queryJSONDoHOnce(raceCtx, endpoint, req)
			if err != nil {
				return dnsAttempt{err: fmt.Sprintf("jdoh(%s):%v", endpoint, err)}
			}
			if !isValidDNSResponse(resp, req) {
				return dnsAttempt{err: fmt.Sprintf("jdoh(%s):invalid_resp", endpoint)}
			}
			return dnsAttempt{resp: resp}
		})
	}

	if len(tasks) > 0 {
		ch := make(chan dnsAttempt, len(tasks))
		for _, fn := range tasks {
			fn := fn
			go func() {
				ch <- fn()
			}()
		}

		var errs []string
		for i := 0; i < len(tasks); i++ {
			select {
			case res := <-ch:
				if len(res.resp) >= 12 {
					raceCancel()
					r.storeCache(key, res.resp, now)
					return res.resp, nil
				}
				if res.err != "" {
					errs = append(errs, res.err)
				}
			case <-raceCtx.Done():
				errs = append(errs, "race_timeout")
				i = len(tasks)
			}
		}

		if key != "" {
			r.mu.RLock()
			cached, ok := r.cache[key]
			r.mu.RUnlock()
			if ok && now.Sub(cached.fetchedAt) <= dnsCacheStaleTTL && len(cached.packet) >= 12 {
				return patchDNSTxID(cached.packet, req[0], req[1]), nil
			}
		}
		return nil, fmt.Errorf("all DNS transports failed: %s", strings.Join(errs, "; "))
	}

	return nil, errors.New("no DNS servers configured")
}

func (r *ResilientDNSResolver) storeCache(key string, resp []byte, now time.Time) {
	if key == "" || len(resp) < 12 {
		return
	}
	rcode := resp[3] & 0x0F
	if rcode != 0 {
		return
	}
	cp := make([]byte, len(resp))
	copy(cp, resp)
	r.mu.Lock()
	r.cache[key] = cachedDNSRecord{packet: cp, fetchedAt: now}
	if len(r.cache) > 512 {
		for k, v := range r.cache {
			if now.Sub(v.fetchedAt) > dnsCacheStaleTTL {
				delete(r.cache, k)
			}
		}
	}
	r.mu.Unlock()
}

func queryUDPOnce(ctx context.Context, server string, req []byte, timeout time.Duration) ([]byte, error) {
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "udp", server)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if _, err := conn.Write(req); err != nil {
		return nil, err
	}
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}

func queryTCPOnce(ctx context.Context, server string, req []byte, timeout time.Duration) ([]byte, error) {
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", server)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))

	framed := make([]byte, 2+len(req))
	binary.BigEndian.PutUint16(framed[:2], uint16(len(req)))
	copy(framed[2:], req)
	if _, err := conn.Write(framed); err != nil {
		return nil, err
	}

	var lenBuf [2]byte
	if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
		return nil, err
	}
	msgLen := int(binary.BigEndian.Uint16(lenBuf[:]))
	if msgLen < 12 || msgLen > 65535 {
		return nil, fmt.Errorf("invalid tcp dns response length: %d", msgLen)
	}
	resp := make([]byte, msgLen)
	if _, err := io.ReadFull(conn, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

func (r *ResilientDNSResolver) queryDoHOnce(ctx context.Context, endpoint string, req []byte) ([]byte, error) {
	if r.dohClient == nil {
		return nil, errors.New("doh client nil")
	}
	reqCtx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(req))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/dns-message")
	httpReq.Header.Set("Accept", "application/dns-message")

	resp, err := r.dohClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 65535))
	if err != nil {
		return nil, err
	}
	return body, nil
}

// queryJSONDoHOnce queries Google JSON DoH (/resolve) over HTTPS (:443) and synthesizes a wire DNS response.
func (r *ResilientDNSResolver) queryJSONDoHOnce(ctx context.Context, endpoint string, req []byte) ([]byte, error) {
	if r.dohClient == nil {
		return nil, errors.New("doh client nil")
	}
	qname, qtype, qend := parseDNSQuestion(req)
	if qname == "" || (qtype != 1 && qtype != 28) {
		return nil, fmt.Errorf("unsupported dns query (qtype=%d qname=%q)", qtype, qname)
	}

	reqCtx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
	defer cancel()

	u := fmt.Sprintf("%s?name=%s&type=%d", strings.TrimRight(endpoint, "/"), url.QueryEscape(qname), qtype)
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Accept", "application/dns-json")

	resp, err := r.dohClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}

	var jr struct {
		Status int `json:"Status"`
		Answer []struct {
			Type uint16 `json:"type"`
			TTL  uint32 `json:"TTL"`
			Data string `json:"data"`
		} `json:"Answer"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 65535)).Decode(&jr); err != nil {
		return nil, err
	}
	if jr.Status != 0 {
		return nil, fmt.Errorf("dns status %d", jr.Status)
	}

	// Build clean DNS wire response copying only the header + question section (strip EDNS OPT).
	out := make([]byte, qend)
	copy(out, req[:qend])
	out[2] = 0x81 // QR=1, RD=1
	out[3] = 0x80 // RA=1, RCODE=0
	binary.BigEndian.PutUint16(out[4:6], 1)
	binary.BigEndian.PutUint16(out[8:10], 0)
	binary.BigEndian.PutUint16(out[10:12], 0)

	var ansCount uint16
	for _, a := range jr.Answer {
		if a.Type != qtype {
			continue
		}
		ip := net.ParseIP(strings.TrimSpace(a.Data))
		if ip == nil {
			continue
		}
		var rdata []byte
		if qtype == 1 {
			rdata = ip.To4()
		} else {
			rdata = ip.To16()
		}
		if len(rdata) == 0 {
			continue
		}
		ttl := a.TTL
		if ttl == 0 {
			ttl = 60
		}
		var rr [12]byte
		rr[0] = 0xc0
		rr[1] = 0x0c
		binary.BigEndian.PutUint16(rr[2:4], qtype)
		binary.BigEndian.PutUint16(rr[4:6], 1)
		binary.BigEndian.PutUint32(rr[6:10], ttl)
		binary.BigEndian.PutUint16(rr[10:12], uint16(len(rdata)))
		out = append(out, rr[:]...)
		out = append(out, rdata...)
		ansCount++
	}
	binary.BigEndian.PutUint16(out[6:8], ansCount)
	return out, nil
}

func isValidDNSResponse(resp, req []byte) bool {
	return len(resp) >= 12 && resp[0] == req[0] && resp[1] == req[1] && (resp[2]&0x80) != 0
}

func patchDNSTxID(pkt []byte, id0, id1 byte) []byte {
	cp := make([]byte, len(pkt))
	copy(cp, pkt)
	cp[0] = id0
	cp[1] = id1
	return cp
}

func parseDNSQuestion(pkt []byte) (qname string, qtype uint16, questionEnd int) {
	if len(pkt) < 17 {
		return "", 0, 0
	}
	i := 12
	var labels []string
	for i < len(pkt) {
		l := int(pkt[i])
		i++
		if l == 0 {
			break
		}
		if l&0xC0 != 0 || i+l > len(pkt) {
			return "", 0, 0
		}
		labels = append(labels, strings.ToLower(string(pkt[i:i+l])))
		i += l
	}
	if i+4 > len(pkt) || len(labels) == 0 {
		return "", 0, 0
	}
	return strings.Join(labels, "."), binary.BigEndian.Uint16(pkt[i : i+2]), i + 4
}

func dnsQuestionKey(pkt []byte) string {
	qname, qtype, qend := parseDNSQuestion(pkt)
	if qname == "" {
		return ""
	}
	qclass := binary.BigEndian.Uint16(pkt[qend-2 : qend])
	return fmt.Sprintf("%s|%d|%d", qname, qtype, qclass)
}

func readAndroidPropNameservers() []string {
	var ips []string
	for _, prop := range []string{"net.dns2", "net.dns1", "net.dns3", "net.dns4"} {
		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		out, err := exec.CommandContext(ctx, "getprop", prop).Output()
		cancel()
		if err != nil {
			continue
		}
		raw := strings.TrimSpace(string(out))
		if ip := net.ParseIP(raw); ip != nil && !ip.IsLoopback() {
			ips = append(ips, net.JoinHostPort(ip.String(), "53"))
		}
	}
	var v4, v6 []string
	for _, s := range ips {
		h, _, _ := net.SplitHostPort(s)
		if ip := net.ParseIP(h); ip != nil && ip.To4() != nil {
			v4 = append(v4, s)
		} else {
			v6 = append(v6, s)
		}
	}
	return append(v4, v6...)
}

func readProcNetRouteGateways(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n")[1:] {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		if fields[1] != "00000000" || fields[2] == "00000000" {
			continue
		}
		b, hErr := hex.DecodeString(fields[2])
		if hErr != nil || len(b) != 4 {
			continue
		}
		ip := net.IPv4(b[3], b[2], b[1], b[0])
		if !ip.IsLoopback() && !ip.IsUnspecified() {
			out = append(out, net.JoinHostPort(ip.String(), "53"))
		}
	}
	return out
}

func readSystemNameservers(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "nameserver" {
			ip := net.ParseIP(fields[1])
			if ip == nil || ip.IsLoopback() {
				continue
			}
			out = append(out, net.JoinHostPort(ip.String(), "53"))
		}
	}
	return out
}

func dedupeServers(in []string) []string {
	seen := make(map[string]bool, len(in))
	var out []string
	for _, s := range in {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

type resilientDNSConn struct {
	resolver *ResilientDNSResolver
	ctx      context.Context
	isTCP    bool
	mu       sync.Mutex
	respBuf  bytes.Buffer
	writeBuf []byte
	closed   bool
}

func (c *resilientDNSConn) Read(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, io.ErrClosedPipe
	}
	if c.respBuf.Len() == 0 {
		return 0, io.EOF
	}
	return c.respBuf.Read(b)
}

func (c *resilientDNSConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, io.ErrClosedPipe
	}

	rawReq := b
	if c.isTCP {
		c.writeBuf = append(c.writeBuf, b...)
		if len(c.writeBuf) < 2 {
			return len(b), nil
		}
		msgLen := int(binary.BigEndian.Uint16(c.writeBuf[:2]))
		if len(c.writeBuf) < 2+msgLen {
			return len(b), nil
		}
		rawReq = c.writeBuf[2 : 2+msgLen]
		c.writeBuf = c.writeBuf[2+msgLen:]
	}

	qCtx := c.ctx
	if qCtx == nil {
		qCtx = context.Background()
	}
	resp, err := c.resolver.QueryWire(qCtx, rawReq)
	if err != nil {
		return 0, err
	}

	c.respBuf.Reset()
	if c.isTCP {
		var hdr [2]byte
		binary.BigEndian.PutUint16(hdr[:], uint16(len(resp)))
		c.respBuf.Write(hdr[:])
	}
	c.respBuf.Write(resp)
	return len(b), nil
}

func (c *resilientDNSConn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	return nil
}

type dummyAddr string

func (a dummyAddr) Network() string { return string(a) }
func (a dummyAddr) String() string  { return string(a) }

type resilientDNSPacketConn struct {
	*resilientDNSConn
}

func (c *resilientDNSPacketConn) ReadFrom(b []byte) (int, net.Addr, error) {
	n, err := c.Read(b)
	return n, c.RemoteAddr(), err
}

func (c *resilientDNSPacketConn) WriteTo(b []byte, _ net.Addr) (int, error) {
	return c.Write(b)
}

func (c *resilientDNSConn) LocalAddr() net.Addr                { return dummyAddr("udp") }
func (c *resilientDNSConn) RemoteAddr() net.Addr               { return dummyAddr("doh") }
func (c *resilientDNSConn) SetDeadline(t time.Time) error      { return nil }
func (c *resilientDNSConn) SetReadDeadline(t time.Time) error  { return nil }
func (c *resilientDNSConn) SetWriteDeadline(t time.Time) error { return nil }
