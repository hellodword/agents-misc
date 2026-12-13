package network

import (
	"net/netip"
	"slices"
	"strings"
	"testing"
)

func validPolicy() Policy {
	return Policy{LAN: "10.77.0.0/24", WAN: "10.0.2.0/24", DHCP: true, Internet: true, Egress: "host", Protected: []string{"8.8.8.8/32"}, LeaseSeconds: 15, Nodes: []Lease{{Name: "win", MAC: "08:00:27:01:02:03", IPv4: "10.77.0.2"}}, Entries: []Entry{{Protocol: "tcp", Port: 20000, IPv4: "10.77.0.2", GuestPort: 80}}}
}
func TestAddressClassification(t *testing.T) {
	for _, a := range []string{"127.0.0.1", "169.254.169.254", "100.100.100.200", "10.1.2.3", "192.0.0.8", "192.0.0.11", "192.88.99.2", "198.18.0.1", "224.0.0.1", "255.255.255.255"} {
		if Public(netip.MustParseAddr(a)) {
			t.Fatal(a)
		}
	}
	for _, a := range []string{"1.1.1.1", "8.8.8.8", "192.0.0.9", "192.0.0.10", "192.31.196.1"} {
		if !Public(netip.MustParseAddr(a)) {
			t.Fatal(a)
		}
	}
}
func TestNATDNSAndOfflineReservations(t *testing.T) {
	p := validPolicy()
	p.WAN = "10.42.0.96/27"
	if ip, gateway := WANAddresses(p.WAN); ip != "10.42.0.111" || gateway != "10.42.0.98" {
		t.Fatal(ip, gateway)
	}
	for _, test := range []struct {
		mode      string
		online    bool
		upstreams []string
	}{
		{"host", true, []string{"10.42.0.99#53"}},
		{"host-real", true, []string{"10.42.0.98#5300"}},
		{"host-real", false, nil},
	} {
		p.Egress, p.Internet = test.mode, test.online
		conf, err := p.DNSMasq()
		if err != nil {
			t.Fatal(err)
		}
		options := map[string][]string{}
		for line := range strings.Lines(conf) {
			name, value, _ := strings.Cut(strings.TrimSpace(line), "=")
			options[name] = append(options[name], value)
		}
		if !slices.Equal(options["server"], test.upstreams) || options["no-resolv"] == nil || !slices.Contains(options["cache-size"], "0") {
			t.Fatalf("unexpected resolver for %+v: %s", test, conf)
		}
		if !slices.Contains(options["host-record"], "win.lab.test,10.77.0.2") || !slices.Contains(options["dhcp-option"], "option:dns-server,10.77.0.1") {
			t.Fatal("lost local registration or resolver", conf)
		}
	}
	p.DHCP = false
	dns, err := p.DNSMasq()
	if err != nil || strings.Contains(dns, "dhcp-range") {
		t.Fatal("DHCP not disabled", err)
	}
}

func TestPolicyBoundaries(t *testing.T) {
	for _, change := range []func(*Policy){
		func(p *Policy) { p.WAN = "10.0.2.0/28" },
		func(p *Policy) { p.Egress = "custom" },
		func(p *Policy) { p.LAN = "8.8.8.0/24" }, func(p *Policy) { p.LAN = p.WAN }, func(p *Policy) { p.Nodes[0].IPv4 = "10.77.0.255" }, func(p *Policy) { p.Nodes[0].Name = "a\nserver=127.0.0.1" }, func(p *Policy) { p.Nodes = append(p.Nodes, p.Nodes[0]) }, func(p *Policy) { p.Entries[0].IPv4 = "10.1.1.1" }, func(p *Policy) { p.Protected = []string{"0.0.0.0/0; accept"} }} {
		p := validPolicy()
		change(&p)
		if p.Validate() == nil {
			t.Fatal("accepted invalid router policy")
		}
	}
}
