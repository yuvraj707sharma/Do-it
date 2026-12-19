package config

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func buildTestDNSQuery(tx0, tx1 byte, domain string) []byte {
	pkt := []byte{tx0, tx1, 0x01, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}
	for _, label := range splitLabels(domain) {
		pkt = append(pkt, byte(len(label)))
		pkt = append(pkt, []byte(label)...)
	}
	pkt = append(pkt, 0x00, 0x00, 0x01, 0x00, 0x01) // QTYPE=A, QCLASS=IN
	return pkt
}

func splitLabels(d string) []string {
	var out []string
	start := 0
	for i := 0; i < len(d); i++ {
		if d[i] == '.' {
			if i > start {
				out = append(out, d[start:i])
			}
			start = i + 1
		}
	}
	if start < len(d) {
		out = append(out, d[start:])
	}
	return out
}

func buildTestDNSResponse(req []byte, ip4 [4]byte) []byte {
	resp := make([]byte, len(req)+16)
	copy(resp, req)
	resp[2] = 0x81 // QR=1, RD=1
	resp[3] = 0x80 // RA=1, NOERROR
	resp[7] = 0x01 // ANCOUNT=1
	ans := resp[len(req):]
	ans[0] = 0xc0
	ans[1] = 0x0c // pointer to QNAME
	binary.BigEndian.PutUint16(ans[2:4], 1)
	binary.BigEndian.PutUint16(ans[4:6], 1)
	binary.BigEndian.PutUint32(ans[6:10], 60)
	binary.BigEndian.PutUint16(ans[10:12], 4)
	copy(ans[12:16], ip4[:])
	return resp
}

func TestResilientDNSResolver_TCPAndDoHFallbackWithCache(t *testing.T) {
	ctx := context.Background()

	// 1. Verify TCP DNS fallback when UDP port refuses/fails
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	defer ln.Close()

	go func() {
		conn, aErr := ln.Accept()
		if aErr != nil {
			return
		}
		defer conn.Close()
		var hdr [2]byte
		_, _ = io.ReadFull(conn, hdr[:])
		qLen := int(binary.BigEndian.Uint16(hdr[:]))
		req := make([]byte, qLen)
		_, _ = io.ReadFull(conn, req)
		resp := buildTestDNSResponse(req, [4]byte{104, 16, 1, 2})
		out := make([]byte, 2+len(resp))
		binary.BigEndian.PutUint16(out[:2], uint16(len(resp)))
		copy(out[2:], resp)
		_, _ = conn.Write(out)
	}()

	r := &ResilientDNSResolver{
		cache:            make(map[string]cachedDNSRecord),
		udpServers:       []string{"127.0.0.1:1"}, // closed port -> fast connection refused
		tcpServers:       []string{ln.Addr().String()},
		discoverDisabled: true,
	}

	req := buildTestDNSQuery(0xab, 0xcd, "api.example.com")
	resp, qErr := r.QueryWire(ctx, req)
	if qErr != nil || !isValidDNSResponse(resp, req) {
		t.Fatalf("expected TCP DNS fallback to succeed, err=%v resp=%x", qErr, resp)
	}

	// Second query with new TxID must be served cleanly from cache even if TCP closes
	_ = ln.Close()
	req2 := buildTestDNSQuery(0x11, 0x22, "api.example.com")
	resp2, cErr := r.QueryWire(ctx, req2)
	if cErr != nil || !isValidDNSResponse(resp2, req2) {
		t.Fatalf("expected cached DNS response with patched TxID, err=%v", cErr)
	}

	// 2. Verify DoH (:443) fallback when both UDP and TCP port 53 are blocked
	dohHits := 0
	dohSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, hr *http.Request) {
		dohHits++
		body, _ := io.ReadAll(hr.Body)
		w.Header().Set("Content-Type", "application/dns-message")
		_, _ = w.Write(buildTestDNSResponse(body, [4]byte{34, 120, 10, 20}))
	}))
	defer dohSrv.Close()

	rDoH := &ResilientDNSResolver{
		cache:            make(map[string]cachedDNSRecord),
		udpServers:       []string{"127.0.0.1:1"},
		tcpServers:       []string{"127.0.0.1:1"},
		dohEndpoints:     []string{dohSrv.URL},
		dohClient:        dohSrv.Client(),
		discoverDisabled: true,
	}
	reqDoH := buildTestDNSQuery(0x55, 0x66, "tidb.example.net")
	netRes := rDoH.NetResolver()
	conn, dErr := netRes.Dial(ctx, "udp", "ignored:53")
	if dErr != nil {
		t.Fatalf("NetResolver.Dial failed: %v", dErr)
	}
	defer conn.Close()
	if _, wErr := conn.Write(reqDoH); wErr != nil {
		t.Fatalf("conn.Write via DoH fallback failed: %v", wErr)
	}
	buf := make([]byte, 512)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, rErr := conn.Read(buf)
	if rErr != nil || !isValidDNSResponse(buf[:n], reqDoH) || dohHits != 1 {
		t.Fatalf("expected DoH response via NetResolver.Dial, n=%d err=%v hits=%d", n, rErr, dohHits)
	}

	// 3. Verify JSON DoH fallback (/resolve) synthesizes valid A-record DNS wire packet
	jSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, hr *http.Request) {
		w.Header().Set("Content-Type", "application/dns-json")
		_, _ = w.Write([]byte(`{"Status":0,"Answer":[{"name":"wa.example.com","type":1,"TTL":120,"data":"157.240.22.60"}]}`))
	}))
	defer jSrv.Close()

	rj := &ResilientDNSResolver{
		cache:            make(map[string]cachedDNSRecord),
		udpServers:       []string{"127.0.0.1:1"},
		tcpServers:       []string{"127.0.0.1:1"},
		jsonDoHEndpoints: []string{jSrv.URL},
		dohClient:        jSrv.Client(),
		discoverDisabled: true,
	}
	reqJ := buildTestDNSQuery(0x77, 0x88, "wa.example.com")
	respJ, jErr := rj.QueryWire(ctx, reqJ)
	if jErr != nil || !isValidDNSResponse(respJ, reqJ) || int(respJ[7]) != 1 {
		t.Fatalf("expected JSON DoH synthesized A-record response, err=%v resp=%x", jErr, respJ)
	}

	// 4. Real Go stdlib net.Resolver.LookupHost wired to JSON DoH end-to-end
	jSrvReal := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, hr *http.Request) {
		w.Header().Set("Content-Type", "application/dns-json")
		qtype := hr.URL.Query().Get("type")
		if qtype == "1" {
			_, _ = w.Write([]byte(`{"Status":0,"Answer":[{"name":"db.example.com","type":1,"TTL":60,"data":"75.2.106.174"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"Status":0,"Answer":[]}`))
	}))
	defer jSrvReal.Close()

	rjReal := &ResilientDNSResolver{
		cache:            make(map[string]cachedDNSRecord),
		udpServers:       []string{"127.0.0.1:1"},
		tcpServers:       []string{"127.0.0.1:1"},
		jsonDoHEndpoints: []string{jSrvReal.URL},
		dohClient:        jSrvReal.Client(),
		discoverDisabled: true,
	}
	ips, lErr := rjReal.NetResolver().LookupHost(ctx, "db.example.com")
	if lErr != nil || len(ips) == 0 || ips[0] != "75.2.106.174" {
		t.Fatalf("expected LookupHost via JSON DoH to return 75.2.106.174, got ips=%v err=%v", ips, lErr)
	}
}
