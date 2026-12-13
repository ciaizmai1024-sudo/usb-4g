package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
)

var tailnetV4 = netip.MustParsePrefix("100.64.0.0/10")
var lanBlocks = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("fc00::/7"), netip.MustParsePrefix("fe80::/10"), netip.MustParsePrefix("::1/128"),
}

func (s SIPConfig) validateNetwork(bind net.IP) error {
	blocks := lanBlocks
	if s.TailscaleOnly {
		blocks = []netip.Prefix{tailnetV4}
		addr, ok := netip.AddrFromSlice(bind)
		if !ok || !tailnetV4.Contains(addr.Unmap()) {
			return errors.New("sip.tailscale_only requires a Tailscale IPv4 bind address")
		}
	} else if !privateIP(bind) {
		return errors.New("sip.bind_host must be loopback or a private LAN address; this gateway is never public")
	}
	if len(s.LANCIDRs) == 0 {
		return errors.New("sip.lan_cidrs must list the trusted client networks")
	}
	for _, raw := range s.LANCIDRs {
		prefix, err := netip.ParsePrefix(raw)
		allowed := false
		if err == nil {
			for _, block := range blocks {
				if prefix.Bits() >= block.Bits() && block.Contains(prefix.Masked().Addr()) {
					allowed = true
					break
				}
			}
		}
		if !allowed {
			return fmt.Errorf("sip.lan_cidrs entry %q exceeds the allowed address space", raw)
		}
	}
	return nil
}

// VerifySIPInterface fails closed at startup: a CGNAT address on the WAN is
// not proof of Tailscale membership. LAN and loopback retain legacy behavior.
func (s SIPConfig) VerifySIPInterface() error {
	if !s.TailscaleOnly {
		return nil
	}
	iface, err := net.InterfaceByName("tailscale0")
	if err != nil || iface.Flags&net.FlagUp == 0 {
		return errors.New("SIP requires an up tailscale0 interface")
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return err
	}
	for _, a := range addrs {
		ip, _, e := net.ParseCIDR(a.String())
		if e == nil && ip.Equal(net.ParseIP(s.BindHost)) {
			return nil
		}
	}
	return errors.New("SIP bind address must be assigned to tailscale0")
}
