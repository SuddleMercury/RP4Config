package main

import (
	"fmt"
	"strings"
	"time"
)

type settingKV struct {
	node, val string
	secret    bool
}

const ip4Root = wlanRoot + ",Network,IPv4,"

// writeSettings writes a list of setup values and verifies each one by reading it back.
// IPv4 values are written in one atomic setup file first (the printer re-initialises its
// address settings when the assignment method changes, which can wipe values written one
// by one), then any value that still does not read back is re-written individually.
func (a *App) writeSettings(s *Session, list []settingKV) (*ApplyResult, error) {
	res := &ApplyResult{OK: true}
	var ipItems, other []settingKV
	for _, x := range list {
		if strings.HasPrefix(x.node, ip4Root) {
			ipItems = append(ipItems, x)
		} else {
			other = append(other, x)
		}
	}
	for _, x := range other {
		if err := s.SetupLine(x.node + "," + x.val); err != nil {
			return nil, err
		}
	}
	if len(ipItems) > 0 {
		if err := s.SetupAtomic(ipItems); err != nil {
			a.Log("err", "atomic IP write failed, falling back to single writes: "+err.Error())
			for _, x := range ipItems {
				if err := s.SetupLine(x.node + "," + x.val); err != nil {
					return nil, err
				}
				if strings.HasSuffix(x.node, "IP Assignment Method") {
					time.Sleep(2500 * time.Millisecond)
				}
			}
		}
		time.Sleep(2500 * time.Millisecond) // let the network service apply the new address settings
	}
	nodes := make([]string, 0, len(list))
	for _, x := range list {
		nodes = append(nodes, x.node)
	}
	var got map[string]string
	matches := func(x settingKV) bool {
		return x.secret || strings.EqualFold(strings.TrimSpace(got[x.node]), strings.TrimSpace(x.val))
	}
	for attempt := 0; attempt < 4; attempt++ {
		time.Sleep(700 * time.Millisecond)
		g, err := s.GetMany(nodes)
		if err != nil {
			return nil, fmt.Errorf("settings sent, but read-back failed: %v", err)
		}
		got = g
		var retry []settingKV
		for _, x := range list {
			if !matches(x) {
				retry = append(retry, x)
			}
		}
		if len(retry) == 0 || attempt == 3 {
			break
		}
		a.Log("info", fmt.Sprintf("%d value(s) did not stick, writing them again (attempt %d)", len(retry), attempt+2))
		time.Sleep(2000 * time.Millisecond)
		var ipRetry []settingKV
		for _, x := range retry {
			if strings.HasPrefix(x.node, ip4Root) {
				ipRetry = append(ipRetry, x)
				continue
			}
			if err := s.SetupLine(x.node + "," + x.val); err != nil {
				return nil, err
			}
		}
		if len(ipRetry) > 0 {
			// re-send the whole IPv4 block (minus the method if it already took) so values stay consistent
			for _, x := range ipRetry {
				if err := s.SetupLine(x.node + "," + x.val); err != nil {
					return nil, err
				}
			}
		}
	}
	for _, x := range list {
		step := ApplyStep{Setting: strings.TrimPrefix(x.node, wlanRoot+","), Wanted: x.val, Got: got[x.node], Secret: x.secret, OK: matches(x)}
		if x.secret {
			step.Wanted = "********"
			step.Got = "(hidden by printer)"
		}
		if !step.OK {
			res.OK = false
		}
		res.Steps = append(res.Steps, step)
	}
	return res, nil
}

// IPConfig is the standalone IP address form (works whether or not Wi-Fi is connected).
type IPConfig struct {
	User      string `json:"user"`
	AdminPass string `json:"adminPass"`
	Method    string `json:"method"` // DHCP | Manual
	IP        string `json:"ip"`
	Mask      string `json:"mask"`
	Gateway   string `json:"gateway"`
	Reboot    bool   `json:"reboot"`
}

func (a *App) applyIP(c IPConfig) (*ApplyResult, error) {
	s, err := a.session()
	if err != nil {
		return nil, err
	}
	if c.Method != "DHCP" && c.Method != "Manual" {
		return nil, fmt.Errorf("choose Automatic (DHCP) or Static")
	}
	if c.Method == "Manual" {
		if p := ValidateIPv4(c.IP, c.Mask, c.Gateway); len(p) > 0 {
			return nil, fmt.Errorf("%s", strings.Join(p, "; "))
		}
	}
	if _, err := a.login(c.User, c.AdminPass); err != nil {
		return nil, fmt.Errorf("login failed: %v", err)
	}
	list := []settingKV{{ip4Root + "IP Assignment Method", c.Method, false}}
	if c.Method == "Manual" {
		list = append(list,
			settingKV{ip4Root + "IP Address", strings.TrimSpace(c.IP), false},
			settingKV{ip4Root + "Subnet Mask", strings.TrimSpace(c.Mask), false})
		gw := strings.TrimSpace(c.Gateway)
		if gw == "" {
			gw = "0.0.0.0"
		}
		list = append(list, settingKV{ip4Root + "Default Router", gw, false})
	}
	res, err := a.writeSettings(s, list)
	if err != nil {
		return nil, err
	}
	a.Log("info", fmt.Sprintf("IP settings applied: %s %s (verified=%v)", c.Method, c.IP, res.OK))
	if c.Reboot && res.OK {
		if _, err := a.reboot(); err == nil {
			res.Rebooted = true
		}
	}
	return res, nil
}
