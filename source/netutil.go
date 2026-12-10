package main

import (
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// PCNet is one IPv4 network this PC is attached to.
type PCNet struct {
	Name    string `json:"name"`
	Desc    string `json:"desc"`
	IP      string `json:"ip"`
	Prefix  int    `json:"prefix"`
	Mask    string `json:"mask"`
	Network string `json:"network"`
	Gateway string `json:"gateway"`
	DNS     string `json:"dns"`
	Up      bool   `json:"up"`
}

func maskString(prefix int) string {
	m := net.CIDRMask(prefix, 32)
	return net.IP(m).String()
}

// PCNetworks lists the PC's IPv4 networks (used to suggest subnet mask and gateway).
func PCNetworks() []PCNet {
	var out []PCNet
	size := uint32(20000)
	for i := 0; i < 3; i++ {
		buf := make([]byte, size)
		aa := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_INET, windows.GAA_FLAG_INCLUDE_PREFIX|windows.GAA_FLAG_INCLUDE_GATEWAYS, 0, aa, &size)
		if err == windows.ERROR_BUFFER_OVERFLOW {
			continue
		}
		if err != nil {
			return out
		}
		for a := aa; a != nil; a = a.Next {
			if a.IfType == 24 { // loopback
				continue
			}
			var gw string
			for g := a.FirstGatewayAddress; g != nil; g = g.Next {
				if ip := g.Address.IP(); ip != nil && ip.To4() != nil {
					gw = ip.String()
					break
				}
			}
			var dns []string
			for d := a.FirstDnsServerAddress; d != nil; d = d.Next {
				if ip := d.Address.IP(); ip != nil && ip.To4() != nil {
					dns = append(dns, ip.String())
				}
			}
			for u := a.FirstUnicastAddress; u != nil; u = u.Next {
				ip := u.Address.IP().To4()
				if ip == nil || ip[0] == 169 && ip[1] == 254 {
					continue
				}
				p := int(u.OnLinkPrefixLength)
				n := &net.IPNet{IP: ip.Mask(net.CIDRMask(p, 32)), Mask: net.CIDRMask(p, 32)}
				out = append(out, PCNet{
					Name: windows.UTF16PtrToString(a.FriendlyName), Desc: windows.UTF16PtrToString(a.Description),
					IP: ip.String(), Prefix: p, Mask: maskString(p), Network: n.String(), Gateway: gw,
					DNS: strings.Join(dns, " "), Up: a.OperStatus == windows.IfOperStatusUp,
				})
			}
		}
		return out
	}
	return out
}

var (
	iphlpapi            = windows.NewLazySystemDLL("iphlpapi.dll")
	procIcmpCreateFile  = iphlpapi.NewProc("IcmpCreateFile")
	procIcmpSendEcho    = iphlpapi.NewProc("IcmpSendEcho")
	procIcmpCloseHandle = iphlpapi.NewProc("IcmpCloseHandle")
	procSendARP         = iphlpapi.NewProc("SendARP")
)

// PingFromPC sends one ICMP echo; returns round-trip ms or -1.
func PingFromPC(ipStr string, timeoutMs uint32) int {
	ip := net.ParseIP(ipStr).To4()
	if ip == nil {
		return -1
	}
	h, _, _ := procIcmpCreateFile.Call()
	if h == 0 || h == ^uintptr(0) {
		return -1
	}
	defer procIcmpCloseHandle.Call(h)
	addr := binary.LittleEndian.Uint32(ip)
	data := []byte("rp4cfg")
	reply := make([]byte, 64+len(data)+8)
	n, _, _ := procIcmpSendEcho.Call(h, uintptr(addr), uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), 0,
		uintptr(unsafe.Pointer(&reply[0])), uintptr(len(reply)), uintptr(timeoutMs))
	if n == 0 {
		return -1
	}
	status := binary.LittleEndian.Uint32(reply[4:])
	if status != 0 {
		return -1
	}
	return int(binary.LittleEndian.Uint32(reply[8:]))
}

// ArpFromPC asks the local network who owns ipStr (works even if the device blocks ping).
func ArpFromPC(ipStr string) string {
	ip := net.ParseIP(ipStr).To4()
	if ip == nil {
		return ""
	}
	dst := binary.LittleEndian.Uint32(ip)
	mac := make([]byte, 8)
	l := uint32(len(mac))
	r, _, _ := procSendARP.Call(uintptr(dst), 0, uintptr(unsafe.Pointer(&mac[0])), uintptr(unsafe.Pointer(&l)))
	if r != 0 || l < 6 {
		return ""
	}
	return strings.ToUpper(net.HardwareAddr(mac[:6]).String())
}

type IPCheck struct {
	IP        string `json:"ip"`
	OnPCNet   bool   `json:"onPcNet"`
	PCNet     string `json:"pcNet"`
	InUse     bool   `json:"inUse"`
	InUseBy   string `json:"inUseBy"`
	PingMs    int    `json:"pingMs"`
	IsPrinter bool   `json:"isPrinter"`
	Message   string `json:"message"`
}

// CheckIPFree tests from this PC whether some device already answers on ip.
func CheckIPFree(ipStr, printerMAC string) IPCheck {
	c := IPCheck{IP: ipStr, PingMs: -1}
	ip := net.ParseIP(ipStr).To4()
	if ip == nil {
		c.Message = "Not a valid IPv4 address."
		return c
	}
	for _, n := range PCNetworks() {
		_, nw, err := net.ParseCIDR(n.Network)
		if err == nil && nw.Contains(ip) {
			c.OnPCNet, c.PCNet = true, n.Network+" ("+n.Name+")"
			break
		}
	}
	if !c.OnPCNet {
		c.Message = "This PC is not on that network, so it cannot check whether the address is free. Ask your network administrator, or check from a PC on that network."
		return c
	}
	c.PingMs = PingFromPC(ipStr, 800)
	if mac := ArpFromPC(ipStr); mac != "" {
		c.InUse, c.InUseBy = true, mac
		pm := strings.ToUpper(strings.ReplaceAll(printerMAC, "-", ":"))
		if pm != "" && strings.EqualFold(mac, pm) {
			c.IsPrinter = true
		}
	} else if c.PingMs >= 0 {
		c.InUse = true
	}
	switch {
	case c.IsPrinter:
		c.Message = "This address already belongs to this printer."
	case c.InUse && c.InUseBy != "":
		c.Message = fmt.Sprintf("Another device (MAC %s) is already using this address. Pick a different one.", c.InUseBy)
	case c.InUse:
		c.Message = "Another device answered on this address. Pick a different one."
	default:
		c.Message = "No device answered on this address - it looks free. (Make sure it is outside your router's DHCP range.)"
	}
	return c
}

// SuggestNet returns the mask and gateway for ip, preferring a PC network that contains it.
func SuggestNet(ipStr string) map[string]string {
	res := map[string]string{}
	ip := net.ParseIP(ipStr).To4()
	if ip == nil {
		return res
	}
	for _, n := range PCNetworks() {
		_, nw, err := net.ParseCIDR(n.Network)
		if err == nil && nw.Contains(ip) {
			res["mask"], res["gateway"], res["source"], res["network"], res["dns"] = n.Mask, n.Gateway, "pc", n.Network, n.DNS
			res["adapter"] = n.Name
			return res
		}
	}
	// Not on any network this PC knows: use the common /24 layout with the router at .1
	res["mask"] = "255.255.255.0"
	res["gateway"] = fmt.Sprintf("%d.%d.%d.1", ip[0], ip[1], ip[2])
	res["source"] = "default"
	res["network"] = fmt.Sprintf("%d.%d.%d.0/24", ip[0], ip[1], ip[2])
	return res
}

// ValidateIPv4 checks an IP/mask/gateway combination and returns human readable problems.
func ValidateIPv4(ipStr, maskStr, gwStr string) []string {
	var probs []string
	ip := net.ParseIP(strings.TrimSpace(ipStr)).To4()
	mk := net.ParseIP(strings.TrimSpace(maskStr)).To4()
	if ip == nil {
		return []string{fmt.Sprintf("IP address %q is not a valid IPv4 address", ipStr)}
	}
	if mk == nil {
		return []string{fmt.Sprintf("Subnet mask %q is not valid", maskStr)}
	}
	m := net.IPMask(mk)
	ones, bits := m.Size()
	if bits == 0 || ones == 0 || ones > 30 {
		return []string{fmt.Sprintf("Subnet mask %s is not a usable mask (e.g. 255.255.255.0)", maskStr)}
	}
	if ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() || ip[0] == 169 && ip[1] == 254 || ip[0] >= 240 {
		probs = append(probs, fmt.Sprintf("%s cannot be used as a device address", ip))
	}
	netw := ip.Mask(m)
	bcast := make(net.IP, 4)
	for i := range bcast {
		bcast[i] = netw[i] | ^mk[i]
	}
	if ip.Equal(netw) {
		probs = append(probs, fmt.Sprintf("%s is the network address of %s/%d - pick another address", ip, netw, ones))
	}
	if ip.Equal(bcast) {
		probs = append(probs, fmt.Sprintf("%s is the broadcast address of %s/%d - pick another address", ip, netw, ones))
	}
	if strings.TrimSpace(gwStr) != "" {
		gw := net.ParseIP(strings.TrimSpace(gwStr)).To4()
		switch {
		case gw == nil:
			probs = append(probs, fmt.Sprintf("Gateway %q is not a valid IPv4 address", gwStr))
		case !gw.Mask(m).Equal(netw):
			probs = append(probs, fmt.Sprintf("Gateway %s is not on the printer's network %s/%d", gw, netw, ones))
		case gw.Equal(ip):
			probs = append(probs, "Gateway cannot be the printer's own address")
		}
	}
	return probs
}
