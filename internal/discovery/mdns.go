// Package discovery finds PTP/IP cameras on the local network.
//
// Nikon bodies in "Connect to computer" mode advertise _ptp._tcp over
// multicast DNS. Browse sends a one-shot query from an ephemeral port
// (RFC 6762 §6.7 legacy unicast), so it needs neither port 5353 nor
// multicast group membership.
package discovery

import (
	"context"
	"errors"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/ipv4"
)

const Service = "_ptp._tcp.local."

var mdnsGroup = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}

// Camera is one advertised PTP/IP service.
type Camera struct {
	Instance string            // e.g. "Z_f_1234567"
	Host     string            // target host name from SRV
	Addrs    []net.IP          // IPv4 addresses
	Port     int               // usually 15740
	TXT      map[string]string // guid, vid, pid, apps, ...
	Iface    string            // interface the reply arrived on

	src net.IP // sender of the first reply, used when no A record was seen
}

// Addr returns host:port for the first known address.
func (c Camera) Addr() string {
	if len(c.Addrs) == 0 {
		return ""
	}
	return net.JoinHostPort(c.Addrs[0].String(), strconv.Itoa(c.Port))
}

// Pairing reports whether the camera is on its pairing screen.
func (c Camera) Pairing() bool { return c.TXT["apps"] == "PAIR" }

// Browse queries every usable IPv4 interface and collects answers until ctx
// is done.
func Browse(ctx context.Context) ([]Camera, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	query, err := buildQuery()
	if err != nil {
		return nil, err
	}

	type reply struct {
		msg   []byte
		iface string
		src   net.IP
	}
	replies := make(chan reply, 64)
	var conns []*net.UDPConn
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{})
		if err != nil {
			continue
		}
		if err := ipv4.NewPacketConn(conn).SetMulticastInterface(&ifi); err != nil {
			conn.Close()
			continue
		}
		conns = append(conns, conn)
		name := ifi.Name
		go func() {
			buf := make([]byte, 9000)
			for {
				n, from, err := conn.ReadFromUDP(buf)
				if err != nil {
					return
				}
				replies <- reply{append([]byte(nil), buf[:n]...), name, from.IP}
			}
		}()
	}
	if len(conns) == 0 {
		return nil, errors.New("discovery: no multicast-capable network interface")
	}
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()

	send := func() {
		for _, c := range conns {
			c.WriteToUDP(query, mdnsGroup)
		}
	}
	send()
	resend := time.NewTicker(time.Second)
	defer resend.Stop()

	found := map[string]*Camera{}
	hosts := map[string][]net.IP{}
	for {
		select {
		case <-ctx.Done():
			return collect(found, hosts), nil
		case <-resend.C:
			send()
		case r := <-replies:
			parse(r.msg, r.iface, r.src, found, hosts)
		}
	}
}

func buildQuery() ([]byte, error) {
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{})
	b.EnableCompression()
	if err := b.StartQuestions(); err != nil {
		return nil, err
	}
	if err := b.Question(dnsmessage.Question{
		Name:  dnsmessage.MustNewName(Service),
		Type:  dnsmessage.TypePTR,
		Class: dnsmessage.ClassINET,
	}); err != nil {
		return nil, err
	}
	return b.Finish()
}

func parse(msg []byte, iface string, src net.IP, found map[string]*Camera, hosts map[string][]net.IP) {
	var p dnsmessage.Parser
	if _, err := p.Start(msg); err != nil {
		return
	}
	if err := p.SkipAllQuestions(); err != nil {
		return
	}
	get := func(instance string) *Camera {
		c := found[instance]
		if c == nil {
			c = &Camera{Instance: instance, TXT: map[string]string{}, Iface: iface, src: src}
			found[instance] = c
		}
		return c
	}
	// Answers and additionals carry the same record kinds; read both.
	for {
		h, err := p.AnswerHeader()
		if err == dnsmessage.ErrSectionDone {
			if err := p.SkipAllAuthorities(); err != nil {
				return
			}
			break
		}
		if err != nil {
			return
		}
		record(&p, h, p.SkipAnswer, get, hosts)
	}
	for {
		h, err := p.AdditionalHeader()
		if err != nil {
			return
		}
		record(&p, h, p.SkipAdditional, get, hosts)
	}
}

func record(p *dnsmessage.Parser, h dnsmessage.ResourceHeader, skip func() error, get func(string) *Camera, hosts map[string][]net.IP) {
	name := h.Name.String()
	switch h.Type {
	case dnsmessage.TypePTR:
		r, err := p.PTRResource()
		if err == nil && strings.EqualFold(name, Service) {
			get(instanceName(r.PTR.String()))
		}
		return
	case dnsmessage.TypeSRV:
		r, err := p.SRVResource()
		if err == nil && isOurs(name) {
			c := get(instanceName(name))
			c.Host, c.Port = r.Target.String(), int(r.Port)
		}
		return
	case dnsmessage.TypeTXT:
		r, err := p.TXTResource()
		if err == nil && isOurs(name) {
			c := get(instanceName(name))
			for _, kv := range r.TXT {
				k, v, _ := strings.Cut(kv, "=")
				c.TXT[k] = v
			}
		}
		return
	case dnsmessage.TypeA:
		r, err := p.AResource()
		if err == nil {
			ip := net.IP(r.A[:])
			key := strings.ToLower(name)
			for _, have := range hosts[key] {
				if have.Equal(ip) {
					return
				}
			}
			hosts[key] = append(hosts[key], ip)
		}
		return
	}
	skip()
}

func isOurs(name string) bool {
	return strings.HasSuffix(strings.ToLower(name), "."+strings.ToLower(Service))
}

func instanceName(full string) string {
	n := strings.TrimSuffix(full, "."+Service)
	return strings.ReplaceAll(n, `\ `, " ")
}

func collect(found map[string]*Camera, hosts map[string][]net.IP) []Camera {
	out := make([]Camera, 0, len(found))
	for _, c := range found {
		c.Addrs = hosts[strings.ToLower(c.Host)]
		if len(c.Addrs) == 0 && c.src != nil {
			c.Addrs = []net.IP{c.src}
		}
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Instance < out[j].Instance })
	return out
}
