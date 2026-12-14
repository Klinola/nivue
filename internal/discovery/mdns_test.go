package discovery

import (
	"net"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

// A reply shaped like the one a Z f sends in "Connect to computer" mode.
func zfReply(t *testing.T) []byte {
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{Response: true, Authoritative: true})
	inst := dnsmessage.MustNewName("Z_f_1234567." + Service)
	host := dnsmessage.MustNewName("Z-f.local.")
	rh := func(n dnsmessage.Name, typ dnsmessage.Type) dnsmessage.ResourceHeader {
		return dnsmessage.ResourceHeader{Name: n, Type: typ, Class: dnsmessage.ClassINET, TTL: 120}
	}
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(b.StartAnswers())
	must(b.PTRResource(rh(dnsmessage.MustNewName(Service), dnsmessage.TypePTR), dnsmessage.PTRResource{PTR: inst}))
	must(b.StartAdditionals())
	must(b.SRVResource(rh(inst, dnsmessage.TypeSRV), dnsmessage.SRVResource{Target: host, Port: 15740}))
	must(b.TXTResource(rh(inst, dnsmessage.TypeTXT), dnsmessage.TXTResource{TXT: []string{"vid=A", "pid=453", "apps=PAIR"}}))
	must(b.AResource(rh(host, dnsmessage.TypeA), dnsmessage.AResource{A: [4]byte{192, 168, 1, 20}}))
	msg, err := b.Finish()
	must(err)
	return msg
}

func TestParseReply(t *testing.T) {
	found := map[string]*Camera{}
	hosts := map[string][]net.IP{}
	parse(zfReply(t), "wlan0", net.IPv4(192, 168, 1, 20), found, hosts)
	cams := collect(found, hosts)
	if len(cams) != 1 {
		t.Fatalf("got %d cameras", len(cams))
	}
	c := cams[0]
	if c.Instance != "Z_f_1234567" || c.Addr() != "192.168.1.20:15740" || !c.Pairing() || c.TXT["pid"] != "453" {
		t.Fatalf("got %+v", c)
	}
}
