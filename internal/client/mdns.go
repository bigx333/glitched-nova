package client

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	// NovaMDNSService is the DNS-SD service name advertised by novad on local networks.
	NovaMDNSService = "_glitched-nova._tcp.local."
	// mdnsMulticastAddr is the IPv4 mDNS multicast address and port (RFC 6762).
	mdnsMulticastAddr = "224.0.0.251:5353"

	dnsTypeA   uint16 = 1
	dnsTypePTR uint16 = 12
	dnsTypeTXT uint16 = 16
	dnsTypeSRV uint16 = 33
	dnsClassIN uint16 = 1
	// RFC 6762 §5.4: top bit of QCLASS requests a unicast reply so Android apps
	// can receive responses without holding WifiManager.MulticastLock.
	dnsClassQU uint16 = 0x8000 | dnsClassIN
	// RFC 6762 §10.2: cache-flush bit in response RR CLASS.
	dnsClassCacheFlush uint16 = 0x8000 | dnsClassIN
)

// MDNSAnnouncement describes a novad hub discovered via mDNS DNS-SD.
type MDNSAnnouncement struct {
	Instance     string
	Name         string
	HostID       string
	Port         int
	TailscaleDNS string
	TailscaleIP  string
	TailscaleURL string
	LANIP        string
	Version      string
	PairingMode  bool
	SourceIP     string
}

// MDNSQueryQuestion is a decoded DNS question from an incoming mDNS query.
type MDNSQueryQuestion struct {
	Name           string
	Type           uint16
	UnicastReply   bool
}

// EncodeMDNSQuery encodes an mDNS PTR query for serviceName with the RFC 6762
// QU (unicast response) bit set when unicast is true.
func EncodeMDNSQuery(serviceName string, unicast bool) ([]byte, error) {
	qclass := dnsClassIN
	if unicast {
		qclass = dnsClassQU
	}
	buf := make([]byte, 12, 64)
	// ID=0, Flags=0 (standard query), QDCOUNT=1
	binary.BigEndian.PutUint16(buf[4:6], 1)
	var err error
	buf, err = appendDNSName(buf, serviceName)
	if err != nil {
		return nil, err
	}
	buf = binary.BigEndian.AppendUint16(buf, dnsTypePTR)
	buf = binary.BigEndian.AppendUint16(buf, qclass)
	return buf, nil
}

// ParseMDNSQuery parses an incoming DNS query packet and returns its questions.
// Returns nil, false for responses or malformed packets.
func ParseMDNSQuery(pkt []byte) ([]MDNSQueryQuestion, bool) {
	if len(pkt) < 12 {
		return nil, false
	}
	flags := binary.BigEndian.Uint16(pkt[2:4])
	// QR bit (0x8000) must be 0 for a query.
	if flags&0x8000 != 0 {
		return nil, false
	}
	qdCount := int(binary.BigEndian.Uint16(pkt[4:6]))
	if qdCount == 0 || qdCount > 32 {
		return nil, false
	}
	off := 12
	out := make([]MDNSQueryQuestion, 0, qdCount)
	for i := 0; i < qdCount; i++ {
		name, next, err := decodeDNSName(pkt, off)
		if err != nil || next+4 > len(pkt) {
			return nil, false
		}
		qtype := binary.BigEndian.Uint16(pkt[next : next+2])
		qclass := binary.BigEndian.Uint16(pkt[next+2 : next+4])
		off = next + 4
		out = append(out, MDNSQueryQuestion{
			Name:         strings.ToLower(name),
			Type:         qtype,
			UnicastReply: qclass&0x8000 != 0,
		})
	}
	return out, true
}

// EncodeMDNSResponse encodes an authoritative mDNS response advertising a
// novad instance (PTR + SRV + TXT + optional A record).
func EncodeMDNSResponse(ann MDNSAnnouncement, ttl uint32) ([]byte, error) {
	instance := sanitizeDNSLabel(ann.Instance)
	if instance == "" {
		instance = sanitizeDNSLabel(ann.Name)
	}
	if instance == "" {
		instance = sanitizeDNSLabel(ann.HostID)
	}
	if instance == "" {
		instance = "glitched-nova"
	}
	fullInstance := instance + "." + NovaMDNSService
	hostTarget := instance + ".local."

	var ip4 net.IP
	if parsed := net.ParseIP(strings.TrimSpace(ann.LANIP)); parsed != nil {
		ip4 = parsed.To4()
	}

	anCount := uint16(3) // PTR, SRV, TXT
	if ip4 != nil {
		anCount = 4 // + A
	}

	buf := make([]byte, 12, 512)
	// Flags: QR=1, AA=1 (0x8400)
	binary.BigEndian.PutUint16(buf[2:4], 0x8400)
	binary.BigEndian.PutUint16(buf[6:8], anCount)

	var err error
	// 1. PTR: _glitched-nova._tcp.local. -> <instance>._glitched-nova._tcp.local.
	ptrRData, err := appendDNSName(nil, fullInstance)
	if err != nil {
		return nil, err
	}
	buf, err = appendDNSRecord(buf, NovaMDNSService, dnsTypePTR, dnsClassIN, ttl, ptrRData)
	if err != nil {
		return nil, err
	}

	// 2. SRV: <instance>._glitched-nova._tcp.local. -> priority=0, weight=0, port, target
	port := ann.Port
	if port < 0 || port > 65535 {
		port = 0
	}
	srvRData := make([]byte, 6, 64)
	binary.BigEndian.PutUint16(srvRData[4:6], uint16(port))
	srvRData, err = appendDNSName(srvRData, hostTarget)
	if err != nil {
		return nil, err
	}
	buf, err = appendDNSRecord(buf, fullInstance, dnsTypeSRV, dnsClassCacheFlush, ttl, srvRData)
	if err != nil {
		return nil, err
	}

	// 3. TXT: key=value metadata including Tailscale DNS/IP/URL and live pairing flag.
	txtPairs := make([]string, 0, 10)
	addKV := func(k, v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		kv := k + "=" + v
		if len(kv) <= 255 {
			txtPairs = append(txtPairs, kv)
		}
	}
	addKV("name", ann.Name)
	addKV("hostId", ann.HostID)
	if port > 0 {
		addKV("port", strconv.Itoa(port))
	}
	addKV("tsDns", ann.TailscaleDNS)
	addKV("tsIp", ann.TailscaleIP)
	addKV("tsUrl", ann.TailscaleURL)
	addKV("lanIp", ann.LANIP)
	addKV("version", ann.Version)
	if ann.PairingMode {
		addKV("pairing", "1")
	} else {
		addKV("pairing", "0")
	}
	txtRData := encodeTXTRData(txtPairs)
	buf, err = appendDNSRecord(buf, fullInstance, dnsTypeTXT, dnsClassCacheFlush, ttl, txtRData)
	if err != nil {
		return nil, err
	}

	// 4. Optional A record: <instance>.local. -> lanIP
	if ip4 != nil {
		buf, err = appendDNSRecord(buf, hostTarget, dnsTypeA, dnsClassCacheFlush, ttl, ip4)
		if err != nil {
			return nil, err
		}
	}
	return buf, nil
}

// ParseMDNSResponse extracts a Nova mDNS announcement from a DNS response packet.
// Returns (ann, true) only when the packet contains valid Glitched Nova records.
func ParseMDNSResponse(pkt []byte, sourceIP string) (MDNSAnnouncement, bool) {
	if len(pkt) < 12 {
		return MDNSAnnouncement{}, false
	}
	flags := binary.BigEndian.Uint16(pkt[2:4])
	if flags&0x8000 == 0 {
		return MDNSAnnouncement{}, false
	}
	qdCount := int(binary.BigEndian.Uint16(pkt[4:6]))
	anCount := int(binary.BigEndian.Uint16(pkt[6:8]))
	nsCount := int(binary.BigEndian.Uint16(pkt[8:10]))
	arCount := int(binary.BigEndian.Uint16(pkt[10:12]))
	totalRR := anCount + nsCount + arCount
	if totalRR == 0 || totalRR > 64 {
		return MDNSAnnouncement{}, false
	}

	off := 12
	for i := 0; i < qdCount; i++ {
		_, next, err := decodeDNSName(pkt, off)
		if err != nil || next+4 > len(pkt) {
			return MDNSAnnouncement{}, false
		}
		off = next + 4
	}

	var (
		ann        MDNSAnnouncement
		matchedSvc bool
		srvTarget  string
		aRecords   = map[string]string{}
	)
	ann.SourceIP = strings.TrimSpace(sourceIP)

	for i := 0; i < totalRR; i++ {
		name, next, err := decodeDNSName(pkt, off)
		if err != nil || next+10 > len(pkt) {
			break
		}
		rrType := binary.BigEndian.Uint16(pkt[next : next+2])
		rdLen := int(binary.BigEndian.Uint16(pkt[next+8 : next+10]))
		rdataStart := next + 10
		rdataEnd := rdataStart + rdLen
		if rdataEnd > len(pkt) {
			break
		}
		off = rdataEnd

		lowerName := strings.ToLower(name)
		switch rrType {
		case dnsTypePTR:
			if lowerName == NovaMDNSService {
				if target, _, err := decodeDNSName(pkt, rdataStart); err == nil {
					matchedSvc = true
					ann.Instance = strings.TrimSuffix(target, "."+NovaMDNSService)
				}
			}
		case dnsTypeSRV:
			if strings.HasSuffix(lowerName, "."+NovaMDNSService) && rdLen >= 6 {
				matchedSvc = true
				ann.Port = int(binary.BigEndian.Uint16(pkt[rdataStart+4 : rdataStart+6]))
				if target, _, err := decodeDNSName(pkt, rdataStart+6); err == nil {
					srvTarget = strings.ToLower(target)
				}
				if ann.Instance == "" {
					ann.Instance = strings.TrimSuffix(name, "."+NovaMDNSService)
				}
			}
		case dnsTypeTXT:
			if strings.HasSuffix(lowerName, "."+NovaMDNSService) {
				matchedSvc = true
				for k, v := range decodeTXTRData(pkt[rdataStart:rdataEnd]) {
					switch k {
					case "name":
						ann.Name = v
					case "hostId":
						ann.HostID = v
					case "port":
						if p, err := strconv.Atoi(v); err == nil && p > 0 && p <= 65535 {
							ann.Port = p
						}
					case "tsDns":
						ann.TailscaleDNS = strings.TrimSuffix(strings.TrimSpace(v), ".")
					case "tsIp":
						ann.TailscaleIP = strings.TrimSpace(v)
					case "tsUrl":
						ann.TailscaleURL = strings.TrimSpace(v)
					case "lanIp":
						ann.LANIP = strings.TrimSpace(v)
					case "version":
						ann.Version = strings.TrimSpace(v)
					case "pairing":
						ann.PairingMode = v == "1" || strings.EqualFold(v, "true")
					}
				}
			}
		case dnsTypeA:
			if rdLen == 4 {
				aRecords[lowerName] = net.IP(pkt[rdataStart:rdataEnd]).String()
			}
		}
	}

	if !matchedSvc {
		return MDNSAnnouncement{}, false
	}
	if ann.LANIP == "" && srvTarget != "" {
		ann.LANIP = aRecords[srvTarget]
	}
	if ann.LANIP == "" {
		ann.LANIP = ann.SourceIP
	}
	if ann.Name == "" {
		ann.Name = ann.Instance
	}
	if ann.Port <= 0 && ann.TailscaleURL == "" {
		return MDNSAnnouncement{}, false
	}
	return ann, true
}

// QueryMDNS sends an RFC 6762 QU=1 mDNS PTR query for novad on the local
// network and collects unicast responses until timeout or ctx cancellation.
// On iOS, raw UDP multicast requires Apple's restricted multicast entitlement
// (TN3179), so QueryMDNS returns nil and iOS relies on Tailscale discovery.
// Errors sending/listening on restricted networks degrade gracefully to nil.
func QueryMDNS(ctx context.Context, timeout time.Duration) []MDNSAnnouncement {
	if runtime.GOOS == "ios" {
		return nil
	}
	if timeout <= 0 {
		timeout = 1200 * time.Millisecond
	}
	qCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	query, err := EncodeMDNSQuery(NovaMDNSService, true)
	if err != nil {
		return nil
	}

	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return nil
	}
	defer conn.Close()

	dst, err := net.ResolveUDPAddr("udp4", mdnsMulticastAddr)
	if err != nil {
		return nil
	}
	if _, err := conn.WriteToUDP(query, dst); err != nil {
		return nil
	}
	// Send a second query after 250ms to handle occasional Wi-Fi multicast loss.
	go func() {
		t := time.NewTimer(250 * time.Millisecond)
		defer t.Stop()
		select {
		case <-qCtx.Done():
			return
		case <-t.C:
			_, _ = conn.WriteToUDP(query, dst)
		}
	}()

	deadline, ok := qCtx.Deadline()
	if !ok {
		deadline = time.Now().Add(timeout)
	}
	_ = conn.SetReadDeadline(deadline)

	go func() {
		<-qCtx.Done()
		_ = conn.SetReadDeadline(time.Now())
	}()

	seen := make(map[string]bool)
	var results []MDNSAnnouncement
	buf := make([]byte, 4096)
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			break
		}
		srcIP := ""
		if src != nil && src.IP != nil {
			srcIP = src.IP.String()
		}
		ann, ok := ParseMDNSResponse(buf[:n], srcIP)
		if !ok {
			continue
		}
		key := ann.HostID
		if key == "" {
			key = fmt.Sprintf("%s:%d", firstNonEmpty(ann.TailscaleURL, ann.TailscaleDNS, ann.TailscaleIP, ann.LANIP), ann.Port)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		results = append(results, ann)
	}
	return results
}

func appendDNSRecord(dst []byte, name string, rrType, rrClass uint16, ttl uint32, rdata []byte) ([]byte, error) {
	if len(rdata) > 65535 {
		return nil, errors.New("mdns: rdata too large")
	}
	var err error
	dst, err = appendDNSName(dst, name)
	if err != nil {
		return nil, err
	}
	dst = binary.BigEndian.AppendUint16(dst, rrType)
	dst = binary.BigEndian.AppendUint16(dst, rrClass)
	dst = binary.BigEndian.AppendUint32(dst, ttl)
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(rdata)))
	dst = append(dst, rdata...)
	return dst, nil
}

func appendDNSName(dst []byte, name string) ([]byte, error) {
	trimmed := strings.TrimSuffix(strings.TrimSpace(name), ".")
	if trimmed == "" {
		return append(dst, 0), nil
	}
	for _, label := range strings.Split(trimmed, ".") {
		if len(label) == 0 || len(label) > 63 {
			return nil, fmt.Errorf("mdns: invalid DNS label %q", label)
		}
		dst = append(dst, byte(len(label)))
		dst = append(dst, label...)
	}
	return append(dst, 0), nil
}

func decodeDNSName(pkt []byte, off int) (string, int, error) {
	if off < 0 || off >= len(pkt) {
		return "", 0, errors.New("mdns: offset out of range")
	}
	var (
		labels  []string
		endOff  = -1
		cur     = off
		visited = 0
	)
	for {
		if cur >= len(pkt) {
			return "", 0, errors.New("mdns: truncated name")
		}
		l := int(pkt[cur])
		if l == 0 {
			if endOff < 0 {
				endOff = cur + 1
			}
			break
		}
		if l&0xC0 == 0xC0 {
			if cur+1 >= len(pkt) {
				return "", 0, errors.New("mdns: truncated pointer")
			}
			ptr := int(binary.BigEndian.Uint16(pkt[cur:cur+2]) & 0x3FFF)
			if ptr >= len(pkt) {
				return "", 0, errors.New("mdns: pointer out of range")
			}
			if endOff < 0 {
				endOff = cur + 2
			}
			cur = ptr
			visited++
			if visited > 32 {
				return "", 0, errors.New("mdns: pointer loop")
			}
			continue
		}
		if l&0xC0 != 0 {
			return "", 0, errors.New("mdns: unsupported label type")
		}
		cur++
		if cur+l > len(pkt) {
			return "", 0, errors.New("mdns: truncated label")
		}
		labels = append(labels, string(pkt[cur:cur+l]))
		cur += l
		if len(labels) > 64 {
			return "", 0, errors.New("mdns: name too deep")
		}
	}
	if len(labels) == 0 {
		return ".", endOff, nil
	}
	return strings.Join(labels, ".") + ".", endOff, nil
}

func encodeTXTRData(pairs []string) []byte {
	if len(pairs) == 0 {
		return []byte{0}
	}
	var out []byte
	for _, s := range pairs {
		if len(s) > 255 {
			s = s[:255]
		}
		out = append(out, byte(len(s)))
		out = append(out, s...)
	}
	return out
}

func decodeTXTRData(raw []byte) map[string]string {
	out := make(map[string]string)
	off := 0
	for off < len(raw) {
		l := int(raw[off])
		off++
		if l == 0 || off+l > len(raw) {
			break
		}
		entry := string(raw[off : off+l])
		off += l
		if k, v, ok := strings.Cut(entry, "="); ok && k != "" {
			out[k] = v
		}
	}
	return out
}

func sanitizeDNSLabel(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		case r == ' ' || r == '.':
			b.WriteByte('-')
		}
		if b.Len() >= 60 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
