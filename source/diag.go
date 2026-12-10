package main

import (
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"time"
)

// ---------------- battery ----------------

type BatteryInfo struct {
	Source       string         `json:"source"` // "pack" when the printer exposes gauge data, else "basic"
	Present      bool           `json:"present"`
	Status       string         `json:"status"`
	Health       string         `json:"health"`
	HealthPct    int            `json:"healthPct"` // full-charge capacity vs design, -1 unknown
	Capacity     int            `json:"capacity"`  // state of charge %, -1 unknown
	Cycles       int            `json:"cycles"`    // -1 unknown
	Voltage      float64        `json:"voltage"`   // volts
	TempC        float64        `json:"tempC"`     // -999 unknown
	FullmAh      int            `json:"fullMah"`
	DesignmAh    int            `json:"designMah"`
	Technology   string         `json:"technology"`
	Model        string         `json:"model"`
	Serial       string         `json:"serial"`
	Maker        string         `json:"maker"`
	Rating       string         `json:"rating"` // Good | Fair | Replace soon | Replace | Unknown
	Advice       string         `json:"advice"`
	CurrentmA    int            `json:"currentMa"` // + charging, - discharging
	AvgCurrentmA int            `json:"avgCurrentMa"`
	ChargeNowmAh int            `json:"chargeNowMah"`
	ToEmptyMin   int            `json:"toEmptyMin"` // -1 unknown
	ToFullMin    int            `json:"toFullMin"`  // -1 unknown
	ChargeVmax   float64        `json:"chargeVmax"` // pack charge voltage limit
	ChargeImax   int            `json:"chargeImaxMa"`
	MfgDate      string         `json:"mfgDate"`
	AgeMonths    int            `json:"ageMonths"` // -1 unknown
	ErrMargin    int            `json:"errMargin"` // gauge uncertainty %, -1 unknown
	CapLevel     string         `json:"capLevel"`
	CellV        float64        `json:"cellV"` // average per-cell voltage (2S pack)
	Assessment   *BatAssessment `json:"assessment"`
	FPState      string         `json:"fpState"`
	FPCharge     string         `json:"fpCharge"`
	RawSupplies  string         `json:"raw"`
}

// Battery reads the Linux power-supply gauge (if present) plus Fingerprint's BATTERY$ values.
func (s *Session) Battery() *BatteryInfo {
	b := &BatteryInfo{HealthPct: -1, Capacity: -1, Cycles: -1, TempC: -999, Rating: "Unknown", Source: "basic"}
	out, _ := s.Exec([]string{
		`PRINT #9, "@@bv=";BATTERY$(0)`,
		`PRINT #9, "@@bs=";BATTERY$(1)`,
		`PRINT #9, "@@bc=";BATTERY$(2)`,
		`RUN "for d in /sys/class/power_supply/*; do echo @@PS=$d; cat $d/uevent 2>/dev/null; done"`,
	}, 8*time.Second)
	kv := parseAt(out)
	b.FPState, b.FPCharge = kv["bs"], kv["bc"]
	if v, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(kv["bv"]), "V"), 64); err == nil {
		b.Voltage = v
	}
	b.Present = !strings.Contains(strings.ToLower(b.FPState), "not installed")
	b.RawSupplies = out
	// pick the supply that looks like a battery
	var cur, best map[string]string
	flush := func() {
		if cur == nil {
			return
		}
		if strings.EqualFold(cur["TYPE"], "Battery") || cur["CHARGE_FULL_DESIGN"] != "" || cur["ENERGY_FULL_DESIGN"] != "" || cur["CYCLE_COUNT"] != "" {
			if best == nil || len(cur) > len(best) {
				best = cur
			}
		}
		cur = nil
	}
	for _, ln := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n") {
		ln = strings.TrimSpace(ln)
		if strings.HasPrefix(ln, "@@PS=") {
			flush()
			cur = map[string]string{}
			continue
		}
		if cur != nil && strings.HasPrefix(ln, "POWER_SUPPLY_") {
			if i := strings.Index(ln, "="); i > 0 {
				cur[strings.TrimPrefix(ln[:i], "POWER_SUPPLY_")] = ln[i+1:]
			}
		}
	}
	flush()
	num := func(k string) (float64, bool) {
		if best == nil {
			return 0, false
		}
		v, err := strconv.ParseFloat(best[k], 64)
		return v, err == nil
	}
	if best != nil {
		b.Source = "pack"
		b.Status, b.Health, b.Technology = best["STATUS"], best["HEALTH"], best["TECHNOLOGY"]
		b.Model, b.Serial, b.Maker = best["MODEL_NAME"], best["SERIAL_NUMBER"], best["MANUFACTURER"]
		if v, ok := num("PRESENT"); ok {
			b.Present = v != 0
		}
		if v, ok := num("CAPACITY"); ok {
			b.Capacity = int(v)
		}
		if v, ok := num("CYCLE_COUNT"); ok {
			b.Cycles = int(v)
		}
		if v, ok := num("VOLTAGE_NOW"); ok && v > 0 {
			b.Voltage = math.Round(v/1e4) / 100 // µV -> V
		}
		if v, ok := num("TEMP"); ok {
			b.TempC = v / 10
		}
		b.ToEmptyMin, b.ToFullMin, b.AgeMonths, b.ErrMargin = -1, -1, -1, -1
		if v, ok := num("CURRENT_NOW"); ok {
			b.CurrentmA = int(v / 1000)
		}
		if v, ok := num("CURRENT_AVG"); ok {
			b.AvgCurrentmA = int(v / 1000)
		}
		if v, ok := num("CHARGE_NOW"); ok {
			b.ChargeNowmAh = int(v / 1000)
		}
		// SBS gauges report 65535 minutes ("not applicable"); the kernel converts to seconds
		if v, ok := num("TIME_TO_EMPTY_AVG"); ok && v > 0 && v < 65535*60 {
			b.ToEmptyMin = int(v / 60)
		}
		if v, ok := num("TIME_TO_FULL_AVG"); ok && v > 0 && v < 65535*60 {
			b.ToFullMin = int(v / 60)
		}
		if v, ok := num("CONSTANT_CHARGE_VOLTAGE_MAX"); ok {
			b.ChargeVmax = math.Round(v/1e4) / 100
		}
		if v, ok := num("CONSTANT_CHARGE_CURRENT_MAX"); ok {
			b.ChargeImax = int(v / 1000)
		}
		if v, ok := num("CAPACITY_ERROR_MARGIN"); ok {
			b.ErrMargin = int(v)
		}
		b.CapLevel = best["CAPACITY_LEVEL"]
		y, oky := num("MANUFACTURE_YEAR")
		mo, okm := num("MANUFACTURE_MONTH")
		d, okd := num("MANUFACTURE_DAY")
		if oky && okm && y > 2000 && mo >= 1 && mo <= 12 {
			if !okd || d < 1 {
				d = 1
			}
			md := time.Date(int(y), time.Month(int(mo)), int(d), 0, 0, 0, 0, time.Local)
			b.MfgDate = md.Format("2006-01-02")
			b.AgeMonths = int(time.Since(md).Hours() / 24 / 30.44)
		}
		full, okF := num("CHARGE_FULL")
		design, okD := num("CHARGE_FULL_DESIGN")
		if !okF || !okD {
			full, okF = num("ENERGY_FULL")
			design, okD = num("ENERGY_FULL_DESIGN")
		}
		if okF && okD && design > 0 {
			b.HealthPct = int(math.Round(full / design * 100))
			if b.HealthPct > 100 {
				b.HealthPct = 100
			}
			b.FullmAh, b.DesignmAh = int(full/1000), int(design/1000)
		}
	}
	// rating
	h := strings.ToLower(b.Health)
	switch {
	case !b.Present:
		b.Rating, b.Advice = "Unknown", "No battery detected. Insert the battery pack."
	case strings.Contains(h, "dead") || strings.Contains(h, "fail") || strings.Contains(h, "unspecified failure"):
		b.Rating, b.Advice = "Replace", "The battery reports a failure. Replace the battery pack."
	case strings.Contains(h, "overheat") || b.TempC > 55:
		b.Rating, b.Advice = "Replace soon", "The battery is overheating. Remove it from the charger and let it cool; replace it if this repeats."
	case b.HealthPct >= 0 && b.HealthPct < 60:
		b.Rating, b.Advice = "Replace", fmt.Sprintf("The battery holds only %d%% of its original capacity. Replace the battery pack.", b.HealthPct)
	case b.HealthPct >= 0 && b.HealthPct < 80:
		b.Rating, b.Advice = "Replace soon", fmt.Sprintf("The battery holds %d%% of its original capacity; expect noticeably shorter run time.", b.HealthPct)
	case b.HealthPct >= 80:
		b.Rating, b.Advice = "Good", fmt.Sprintf("The battery holds %d%% of its original capacity.", b.HealthPct)
	case strings.Contains(strings.ToLower(b.FPState), "depleted"):
		b.Rating, b.Advice = "Fair", "The battery is depleted. Charge it fully; if it drains quickly afterwards, replace it."
	case b.Source == "basic":
		b.Rating, b.Advice = "Unknown", "This printer only reports battery voltage and charge state, not wear. If run time has dropped noticeably, the pack is likely worn."
	default:
		b.Rating = "Good"
	}
	if b.Cycles > 500 && b.Rating == "Good" {
		b.Rating, b.Advice = "Fair", fmt.Sprintf("The battery has been through %d charge cycles; plan a replacement.", b.Cycles)
	}
	if b.Source == "pack" {
		b.Assessment = assessBattery(b)
		switch b.Assessment.ReplaceLevel {
		case "fail":
			b.Rating = "Replace"
		case "warn":
			b.Rating = "Replace soon"
		case "ok":
			b.Rating = "Good"
		}
		b.Advice = b.Assessment.ReplaceWhy
	}
	return b
}

// ---------------- diagnostics ----------------

type DiagFix struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Confirm string `json:"confirm,omitempty"`
}

type DiagCheck struct {
	ID     string    `json:"id"`
	Group  string    `json:"group"`
	Title  string    `json:"title"`
	Status string    `json:"status"` // ok | warn | fail | info
	Detail string    `json:"detail"`
	Fixes  []DiagFix `json:"fixes,omitempty"`
	Link   string    `json:"link,omitempty"` // UI view to open
}

type DiagReport struct {
	Time   string         `json:"time"`
	Checks []DiagCheck    `json:"checks"`
	Counts map[string]int `json:"counts"`
}

func (a *App) diagnose() (*DiagReport, error) {
	s, err := a.session()
	if err != nil {
		return nil, err
	}
	r := &DiagReport{Time: time.Now().Format("15:04:05"), Counts: map[string]int{}}
	add := func(c DiagCheck) { r.Checks = append(r.Checks, c); r.Counts[c.Status]++ }

	// 1. USB link
	t0 := time.Now()
	_, err = s.Exec([]string{`PRINT #9, "ping"`}, 4*time.Second)
	lat := time.Since(t0)
	if err != nil {
		add(DiagCheck{ID: "usb", Group: "Connection", Title: "Printer answers over USB", Status: "fail",
			Detail: "The printer did not answer. It may be asleep or switched off, or busy. Press its power button, wait 30 seconds, then run the diagnostics again.",
			Fixes:  []DiagFix{{ID: "reconnect", Label: "Reconnect USB"}}})
		return r, nil
	}
	add(DiagCheck{ID: "usb", Group: "Connection", Title: "Printer answers over USB", Status: "ok", Detail: fmt.Sprintf("Reply in %d ms.", lat.Milliseconds())})

	st, _ := a.status()
	sysDump, _ := s.SetupDumpSection("System Settings")
	sys := parseDump(sysDump)
	getSys := func(p string) string {
		for _, x := range sys {
			if strings.EqualFold(x.Path, p) {
				return x.Value
			}
		}
		return ""
	}

	// 2. printer health
	h := strings.TrimSpace(st.Health)
	switch {
	case h == "" || strings.EqualFold(h, "Ready") || strings.EqualFold(h, "Ok"):
		add(DiagCheck{ID: "health", Group: "Printer", Title: "Printer status", Status: "ok", Detail: "Ready - no errors reported."})
	default:
		add(DiagCheck{ID: "health", Group: "Printer", Title: "Printer status", Status: "fail", Detail: h + ". " + healthAdvice(h),
			Fixes: []DiagFix{{ID: "calibrate", Label: "Calibrate media", Confirm: "The printer will feed a few labels to measure them. Continue?"}}})
	}

	// 3. command language
	lang := strings.ToLower(st.ActiveLang + " " + st.LangSetting)
	switch {
	case strings.Contains(lang, "fingerprint") || strings.Contains(lang, "direct protocol"):
		add(DiagCheck{ID: "lang", Group: "Printer", Title: "Command language", Status: "ok",
			Detail: fmt.Sprintf("Active: %s (setting: %s). This app and most label software can talk to the printer.", st.ActiveLang, st.LangSetting)})
	default:
		add(DiagCheck{ID: "lang", Group: "Printer", Title: "Command language", Status: "warn",
			Detail: fmt.Sprintf("Active: %s (setting: %s). Configuration needs Fingerprint, Direct Protocol or Autosense.", st.ActiveLang, st.LangSetting),
			Fixes:  []DiagFix{{ID: "lang_autosense", Label: "Set to Autosense", Confirm: "Set the command language to Autosense? The printer must restart for it to take effect."}}})
	}

	// 4. battery
	bat := s.Battery()
	bs := "ok"
	switch bat.Rating {
	case "Replace":
		bs = "fail"
	case "Replace soon", "Fair":
		bs = "warn"
	case "Unknown":
		bs = "info"
	}
	bd := fmt.Sprintf("%s. %.2f V, %s, %s.", bat.Rating, bat.Voltage, strings.ToLower(bat.FPState), strings.ToLower(bat.FPCharge))
	if bat.Capacity >= 0 {
		bd += fmt.Sprintf(" Charge %d%%.", bat.Capacity)
	}
	if bat.Cycles >= 0 {
		bd += fmt.Sprintf(" %d cycles.", bat.Cycles)
	}
	if bat.Advice != "" {
		bd += " " + bat.Advice
	}
	if bs == "ok" && strings.Contains(strings.ToLower(bat.FPState), "low") {
		bs = "warn"
		bd += " Charge level is low - put the printer on its charger."
	}
	if as := bat.Assessment; as != nil {
		bs = map[string]string{"ok": "ok", "warn": "warn", "fail": "fail"}[as.ReplaceLevel]
		if as.SafetyLevel == "fail" || (as.SafetyLevel == "warn" && bs == "ok") {
			bs = as.SafetyLevel
		}
		bd = fmt.Sprintf("Safety: %s. Replacement: %s - %s", as.Safety, as.Replace, as.ReplaceWhy)
		if len(as.SafetyWhy) > 0 && as.SafetyLevel != "ok" {
			bd += " " + strings.Join(as.SafetyWhy, " ")
		}
	}
	add(DiagCheck{ID: "battery", Group: "Printer", Title: "Battery", Status: bs, Detail: bd})

	// 5. clock
	// Compare wall-clock time (what the printer shows and prints) with this PC's local time.
	if out, err := s.Shell("date +%Y%m%d%H%M%S"); err == nil {
		if pt, err := time.ParseInLocation("20060102150405", strings.TrimSpace(lastLine(out)), time.Local); err == nil {
			diff := time.Since(pt)
			if math.Abs(diff.Minutes()) > 5 {
				add(DiagCheck{ID: "clock", Group: "Printer", Title: "Printer clock", Status: "warn",
					Detail: fmt.Sprintf("The printer's clock is off by %s (it shows %s). A wrong clock can break secure Wi-Fi (certificates) and puts wrong dates in logs.", humanDur(diff), getSys("System Settings,General,Date")+" "+getSys("System Settings,General,Time")),
					Fixes:  []DiagFix{{ID: "clock", Label: "Set clock from this PC"}}})
			} else {
				add(DiagCheck{ID: "clock", Group: "Printer", Title: "Printer clock", Status: "ok", Detail: "Within 5 minutes of this PC."})
			}
		}
	}

	// 6. power timers
	sleep, shut := getSys("System Settings,General,Power,Sleep Timer"), getSys("System Settings,General,Power,Shutdown Timer")
	if sleep != "" || shut != "" {
		add(DiagCheck{ID: "power", Group: "Printer", Title: "Sleep and auto-off timers", Status: "info",
			Detail: fmt.Sprintf("Sleeps after %s min idle and switches off after %s min. A sleeping or switched-off printer drops off Wi-Fi - press the power button to wake it.", orDash(sleep), orDash(shut))})
	}

	// ---------- Wi-Fi ----------
	w := func(k string) string {
		if st.WlanMap == nil {
			return ""
		}
		return st.WlanMap[k]
	}
	if !st.DumpOK {
		add(DiagCheck{ID: "wlan", Group: "Wi-Fi", Title: "Wi-Fi module", Status: "fail", Detail: "The printer did not report any Wi-Fi settings - this unit may not have a Wi-Fi radio."})
		return r, nil
	}
	if st.Radio == "Disable" {
		add(DiagCheck{ID: "radio", Group: "Wi-Fi", Title: "Wi-Fi radio", Status: "fail", Detail: "The Wi-Fi radio is switched off.",
			Fixes: []DiagFix{{ID: "radio_on", Label: "Turn Wi-Fi on", Confirm: "Turn the Wi-Fi radio on? The printer restarts to apply it."}}})
	} else {
		add(DiagCheck{ID: "radio", Group: "Wi-Fi", Title: "Wi-Fi radio", Status: "ok", Detail: "On."})
	}
	ssid := w("General,Network Name (SSID)")
	secType, assoc, band := w("Security,Security Type"), w("Security,Association"), w("General,Band")
	if ssid == "" || strings.EqualFold(ssid, "HONEYWELL") {
		add(DiagCheck{ID: "ssid", Group: "Wi-Fi", Title: "Wi-Fi network configured", Status: "warn",
			Detail: fmt.Sprintf("The printer still has the factory network name %q. Choose your network on the Wi-Fi setup page.", ssid), Link: "wifi"})
	} else {
		add(DiagCheck{ID: "ssid", Group: "Wi-Fi", Title: "Wi-Fi network configured", Status: "ok", Detail: fmt.Sprintf("%q, %s %s, band %s.", ssid, secType, assoc, band)})
	}

	// visibility + security match
	var seen *WifiNetwork
	if nets, err := s.ScanFromPrinter(); err == nil {
		for i := range nets {
			if nets[i].SSID == ssid {
				seen = &nets[i]
				break
			}
		}
		if ssid != "" && !strings.EqualFold(ssid, "HONEYWELL") {
			if seen == nil {
				var pcSeen *WifiNetwork
				if pcn, err := ScanFromPC(); err == nil {
					for i := range pcn {
						if pcn[i].SSID == ssid {
							pcSeen = &pcn[i]
							break
						}
					}
				}
				c := DiagCheck{ID: "visible", Group: "Wi-Fi", Title: "Printer can hear the network", Status: "fail"}
				switch {
				case pcSeen != nil && strings.Contains(pcSeen.Bands, "5 GHz") && !strings.Contains(pcSeen.Bands, "2.4") && band == "2.4 GHz":
					c.Detail = fmt.Sprintf("%q only broadcasts on 5 GHz, but the printer is set to 2.4 GHz.", ssid)
					c.Fixes = []DiagFix{{ID: "band:5 GHz", Label: "Switch printer to 5 GHz"}}
				case pcSeen != nil:
					c.Detail = fmt.Sprintf("This PC hears %q but the printer does not. Move the printer closer to the access point, or check the band setting (%s).", ssid, band)
				default:
					c.Detail = fmt.Sprintf("Neither the printer nor this PC can hear %q. Check the name spelling (it is case-sensitive) and that the network is on.", ssid)
				}
				c.Link = "wifi"
				add(c)
			} else {
				st := "ok"
				d := fmt.Sprintf("Signal %d dBm (%d%%) on channel %d.", seen.SignalDBm, seen.SignalPct, seen.Channel)
				if seen.SignalPct < 30 {
					st, d = "warn", d+" The signal is weak - expect drop-outs. Move the printer closer to the access point."
				}
				add(DiagCheck{ID: "visible", Group: "Wi-Fi", Title: "Printer can hear the network", Status: st, Detail: d})
				// security compare
				mixedOK := strings.EqualFold(assoc, "WPA/WPA2 Mixed") && seen.Security == "Pre-Shared Key"
				if seen.Supported && (!strings.EqualFold(seen.Security, secType) || (!mixedOK && seen.Association != "" && seen.Security != "None" && !strings.EqualFold(seen.Association, assoc))) {
					add(DiagCheck{ID: "security", Group: "Wi-Fi", Title: "Security matches the network", Status: "fail",
						Detail: fmt.Sprintf("The network uses %s (%s) but the printer is set to %s %s.", seen.SecLabel, seen.Association, secType, assoc),
						Fixes:  []DiagFix{{ID: "security:" + seen.Security + "|" + seen.Association, Label: "Match the network's security"}}})
				} else if !seen.Supported {
					add(DiagCheck{ID: "security", Group: "Wi-Fi", Title: "Security matches the network", Status: "fail", Detail: seen.Note, Link: "all"})
				} else {
					add(DiagCheck{ID: "security", Group: "Wi-Fi", Title: "Security matches the network", Status: "ok", Detail: fmt.Sprintf("%s (%s).", seen.SecLabel, seen.Association)})
				}
			}
		}
	}

	// link + logs
	L := st.Iface
	if L == nil {
		L = map[string]string{}
	}
	logs, _ := s.Shell("(logread 2>/dev/null || dmesg 2>/dev/null) | grep -iE 'wpa|wlan0|udhcpc|dhcp|auth|assoc|handshake' | tail -40")
	ll := strings.ToLower(logs)
	connected := L["link"] == "Connected"
	if connected {
		add(DiagCheck{ID: "link", Group: "Wi-Fi", Title: "Joined the Wi-Fi network", Status: "ok",
			Detail: fmt.Sprintf("Connected to %q, signal %s, speed %s.", L["ssid"], L["signal"], orDash(L["txrate"]))})
	} else if ssid != "" && !strings.EqualFold(ssid, "HONEYWELL") {
		c := DiagCheck{ID: "link", Group: "Wi-Fi", Title: "Joined the Wi-Fi network", Status: "fail", Link: "wifi"}
		switch {
		case strings.Contains(ll, "wrong_key") || strings.Contains(ll, "4-way handshake failed") || strings.Contains(ll, "pre-shared key may be incorrect") || strings.Contains(ll, "reason=15"):
			c.Detail = "The access point rejected the Wi-Fi password. Re-enter the password on the Wi-Fi setup page."
		case strings.Contains(ll, "auth") && strings.Contains(ll, "timed out"), strings.Contains(ll, "association") && strings.Contains(ll, "timed out"):
			c.Detail = "The access point did not respond to the printer's join request. Check signal strength and that the access point allows new devices (MAC filtering)."
		case seen == nil:
			c.Detail = "Not connected - the printer cannot hear the network (see above)."
		default:
			c.Detail = "Not connected yet. If you just changed settings, restart the printer. Otherwise re-enter the Wi-Fi password."
		}
		c.Fixes = []DiagFix{{ID: "reboot", Label: "Restart printer (retry join)", Confirm: "Restart the printer now? It reconnects in about 30-40 seconds."}}
		add(c)
	}

	// IP
	method := w("Network,IPv4,IP Assignment Method")
	if method == "Manual" {
		probs := ValidateIPv4(w("Network,IPv4,IP Address"), w("Network,IPv4,Subnet Mask"), w("Network,IPv4,Default Router"))
		if len(probs) > 0 {
			add(DiagCheck{ID: "static", Group: "Network", Title: "Static IP settings", Status: "fail", Detail: strings.Join(probs, ". ") + ".", Link: "ip"})
		} else {
			add(DiagCheck{ID: "static", Group: "Network", Title: "Static IP settings", Status: "ok",
				Detail: fmt.Sprintf("%s / %s, gateway %s.", w("Network,IPv4,IP Address"), w("Network,IPv4,Subnet Mask"), orDash(w("Network,IPv4,Default Router")))})
		}
	}
	if connected {
		ipLive := L["ip"]
		switch {
		case ipLive == "":
			c := DiagCheck{ID: "ip", Group: "Network", Title: "Has an IP address", Status: "fail", Link: "ip"}
			if method == "DHCP" {
				c.Detail = "Joined Wi-Fi but got no address from DHCP. The network's DHCP server may be full or blocking the printer - set a static IP on the IP address page."
			} else {
				c.Detail = "Joined Wi-Fi but the static address is not active yet. Restart the printer."
				c.Fixes = []DiagFix{{ID: "reboot", Label: "Restart printer", Confirm: "Restart the printer now?"}}
			}
			add(c)
		default:
			add(DiagCheck{ID: "ip", Group: "Network", Title: "Has an IP address", Status: "ok", Detail: fmt.Sprintf("%s (%s).", ipLive, method)})
			gw := L["gw"]
			if gw != "" {
				out, _ := s.Shell("ping -c 2 -W 2 " + gw + " 2>&1 | tail -3")
				lo := strings.ToLower(out)
				switch {
				case strings.Contains(lo, " 0% packet loss") || strings.Contains(lo, " 0% loss") || strings.Contains(lo, "bytes from"):
					add(DiagCheck{ID: "gateway", Group: "Network", Title: "Router (gateway) reachable", Status: "ok", Detail: gw + " answered."})
				case strings.Contains(lo, "permission") || strings.Contains(lo, "not found") || strings.Contains(lo, "operation not permitted"):
					add(DiagCheck{ID: "gateway", Group: "Network", Title: "Router (gateway) reachable", Status: "info", Detail: "The printer does not allow ping tests."})
				default:
					add(DiagCheck{ID: "gateway", Group: "Network", Title: "Router (gateway) reachable", Status: "warn",
						Detail: fmt.Sprintf("The router %s did not answer. Some routers ignore ping; if printing over Wi-Fi fails, check the gateway setting.", gw), Link: "ip"})
				}
			}
			// can this PC reach the printer?
			if ip := strings.Split(ipLive, "/")[0]; net.ParseIP(ip) != nil {
				if ms := PingFromPC(ip, 1000); ms >= 0 {
					add(DiagCheck{ID: "pcreach", Group: "Network", Title: "This PC can reach the printer over the network", Status: "ok", Detail: fmt.Sprintf("%s answered in %d ms. Print from apps to %s (raw port 9100).", ip, ms, ip)})
				} else {
					add(DiagCheck{ID: "pcreach", Group: "Network", Title: "This PC can reach the printer over the network", Status: "info",
						Detail: fmt.Sprintf("%s did not answer this PC. That is normal if this PC is on a different network (or guest Wi-Fi isolates devices).", ip)})
				}
			}
		}
	}

	// media
	legacy, _ := s.SetupDump()
	var mediaRows []string
	mediaType := ""
	for _, x := range parseDump(legacy) {
		if strings.HasPrefix(x.Path, "MEDIA,") {
			mediaRows = append(mediaRows, strings.TrimPrefix(x.Path, "MEDIA,")+" = "+x.Value)
		}
		if x.Path == "MEDIA,MEDIA TYPE" {
			mediaType = x.Value
		}
	}
	if mediaType != "" {
		outOfMedia := strings.Contains(strings.ToLower(st.Health), "media") || strings.Contains(strings.ToLower(st.Health), "paper")
		isGap := strings.Contains(strings.ToUpper(mediaType), "GAP")
		status, detail := "info", fmt.Sprintf("Media type: %s.", mediaType)
		fixes := []DiagFix{{ID: "calibrate", Label: "Calibrate media", Confirm: "The printer will feed a few labels to measure them. Continue?"}}
		if !isGap {
			fixes = append([]DiagFix{{ID: "media_gap", Label: "Set to labels with gaps", Confirm: "Set the media type to 'labels with gaps' and then calibrate (the printer feeds a few labels). Continue?"}}, fixes...)
			detail += " If your roll is die-cut labels with a gap between them, the printer looks for the wrong mark and reports 'out of media' (blinking red light). Use 'Set to labels with gaps'."
			if outOfMedia {
				status = "warn"
			}
		} else {
			detail += " That matches labels with gaps. If the red light still blinks, run 'Calibrate media'."
		}
		if len(mediaRows) > 0 {
			detail += " Settings: " + strings.Join(mediaRows, "; ") + "."
		}
		add(DiagCheck{ID: "media", Group: "Printer", Title: "Media setup", Status: status, Detail: detail, Fixes: fixes})
	}
	return r, nil
}

// calibrateMedia runs a test feed (the printer measures the labels) and reports honestly
// whether it found them.
func (a *App) calibrateMedia(s *Session) (string, error) {
	out, err := s.Exec([]string{
		"TESTFEED",
		`PRINT #9, "@@hl=";SYSHEALTH$`,
	}, 30*time.Second)
	if err != nil {
		return "", err
	}
	kv := parseAt(out)
	h := strings.TrimSpace(kv["hl"])
	low := strings.ToLower(out)
	failed := strings.Contains(low, "error") || strings.Contains(low, "failed") ||
		strings.Contains(strings.ToLower(h), "media") || strings.Contains(strings.ToLower(h), "paper")
	if failed {
		msg := "The printer fed but could NOT find the label edges"
		if h != "" {
			msg += " (status: " + h + ")"
		}
		msg += ". Check: 1) labels go UNDER the guides and the shiny backing faces down, 2) the gap sensor (small window in the paper path) is clean and not covered by a sticker, 3) the media type matches your roll (Diagnostics > Media setup), 4) the cover is clicked shut. Then calibrate again."
		return "", fmt.Errorf("%s", msg)
	}
	if h == "" {
		h = "Ready"
	}
	return "Media calibration done - the printer found the labels (status: " + h + ").", nil
}

// setMediaGap switches the media type to die-cut labels with gaps, then calibrates.
func (a *App) setMediaGap(s *Session) (string, error) {
	if _, err := s.Exec([]string{`SETUP "MEDIA,MEDIA TYPE,LABEL (w GAPS)"`}, 6*time.Second); err != nil {
		return "", err
	}
	time.Sleep(800 * time.Millisecond)
	got := ""
	if legacy, err := s.SetupDump(); err == nil {
		for _, x := range parseDump(legacy) {
			if x.Path == "MEDIA,MEDIA TYPE" {
				got = x.Value
			}
		}
	}
	if !strings.Contains(strings.ToUpper(got), "GAP") {
		return "", fmt.Errorf("the printer did not accept the new media type (it still reports %q)", got)
	}
	msg, err := a.calibrateMedia(s)
	if err != nil {
		return "", fmt.Errorf("media type set to %s, but %v", got, err)
	}
	return "Media type set to " + got + ". " + msg, nil
}

func healthAdvice(h string) string {
	l := strings.ToLower(h)
	switch {
	case strings.Contains(l, "head") || strings.Contains(l, "cover") || strings.Contains(l, "open") || strings.Contains(l, "lid"):
		return "Close the media cover firmly until it clicks."
	case strings.Contains(l, "media") || strings.Contains(l, "paper") || strings.Contains(l, "label"):
		return "Load a roll of labels, close the cover, then run a media calibration."
	case strings.Contains(l, "battery"):
		return "Charge or replace the battery."
	case strings.Contains(l, "hot") || strings.Contains(l, "temperature"):
		return "Let the printer cool down for a few minutes."
	case strings.Contains(l, "pause"):
		return "Press the Media button to resume."
	}
	return "Check the printer's lights and media cover."
}

func lastLine(s string) string {
	ls := strings.Split(strings.TrimSpace(strings.ReplaceAll(s, "\r", "")), "\n")
	return strings.TrimSpace(ls[len(ls)-1])
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func humanDur(d time.Duration) string {
	if d < 0 {
		d = -d
	}
	switch {
	case d > 48*time.Hour:
		return fmt.Sprintf("%d days", int(d.Hours()/24))
	case d > 2*time.Hour:
		return fmt.Sprintf("%d hours", int(d.Hours()))
	}
	return fmt.Sprintf("%d minutes", int(d.Minutes()))
}

// ---------------- quick fixes ----------------

func (a *App) quickFix(id string) (string, error) {
	if id == "reconnect" {
		if a.reopen() {
			return "USB connection re-opened.", nil
		}
		return "", fmt.Errorf("could not re-open the printer - check it is switched on")
	}
	s, err := a.session()
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	u, p := a.loginUser, a.loginPass
	a.mu.Unlock()
	if u == "" {
		u, p = "itadmin", "pass"
	}
	if _, err := a.login(u, p); err != nil {
		return "", fmt.Errorf("login failed: %v", err)
	}
	a.Log("info", "Quick fix: "+id)
	switch {
	case id == "reboot":
		a.reboot()
		return "The printer is restarting. The app reconnects by itself in about 30-40 seconds.", nil
	case id == "radio_on":
		if err := s.SetupLine("System Settings,Manage I/O,Wireless 802.11,Enable"); err != nil {
			return "", err
		}
		a.reboot()
		return "Wi-Fi radio turned on. The printer is restarting to apply it.", nil
	case strings.HasPrefix(id, "band:"):
		b := strings.TrimPrefix(id, "band:")
		if err := s.SetupLine(wlanRoot + ",General,Band," + b); err != nil {
			return "", err
		}
		got, _ := s.GetSetup(wlanRoot + ",General,Band")
		return "Band set to " + got + ". Restart the printer to join the network.", nil
	case strings.HasPrefix(id, "security:"):
		parts := strings.SplitN(strings.TrimPrefix(id, "security:"), "|", 2)
		if err := s.SetupLine(wlanRoot + ",Security,Security Type," + parts[0]); err != nil {
			return "", err
		}
		if len(parts) == 2 && parts[1] != "" {
			if err := s.SetupLine(wlanRoot + ",Security,Association," + parts[1]); err != nil {
				return "", err
			}
		}
		msg := "Security set to " + parts[0]
		if parts[0] == "Pre-Shared Key" {
			msg += ". Now enter the Wi-Fi password on the Wi-Fi setup page and apply."
		}
		return msg, nil
	case id == "lang_autosense":
		if err := s.SetupLine("System Settings,General,Command Language,Autosense"); err != nil {
			return "", err
		}
		return "Command language set to Autosense. Restart the printer for it to take effect.", nil
	case id == "calibrate":
		return a.calibrateMedia(s)
	case id == "media_gap":
		return a.setMediaGap(s)
	case id == "clock":
		return a.syncClock(s)
	case id == "wifi_factory":
		list := []settingKV{
			{wlanRoot + ",General,Network Name (SSID)", "HONEYWELL", false},
			{wlanRoot + ",Security,Security Type", "None", false},
			{wlanRoot + ",Security,Association", "Open/WEP", false},
			{ip4Root + "IP Assignment Method", "DHCP", false},
		}
		res, err := a.writeSettings(s, list)
		if err != nil {
			return "", err
		}
		if !res.OK {
			return "", fmt.Errorf("some values did not reset - see the activity log")
		}
		return "Wi-Fi settings reset to factory defaults (network HONEYWELL, no security, DHCP).", nil
	}
	return "", fmt.Errorf("unknown fix %q", id)
}

// syncClock sets the printer's date and time from this PC using the printer's own date format.
func (a *App) syncClock(s *Session) (string, error) {
	now := time.Now()
	fmtSet, _ := s.GetSetup("System Settings,Display,Date Format")
	layout := "02/01/2006"
	switch strings.ToLower(strings.TrimSpace(fmtSet)) {
	case "mm/dd/yyyy":
		layout = "01/02/2006"
	case "yyyy/mm/dd":
		layout = "2006/01/02"
	case "yyyy-mm-dd":
		layout = "2006-01-02"
	case "dd.mm.yyyy":
		layout = "02.01.2006"
	}
	if err := s.SetupLine("System Settings,General,Date," + now.Format(layout)); err != nil {
		return "", err
	}
	if err := s.SetupLine("System Settings,General,Time," + now.Format("15:04")); err != nil {
		return "", err
	}
	d, _ := s.GetSetup("System Settings,General,Date")
	t, _ := s.GetSetup("System Settings,General,Time")
	if d != now.Format(layout) {
		// fall back to Fingerprint's clock variables (yymmdd / hhmmss)
		s.Exec([]string{fmt.Sprintf(`DATE$="%s"`, now.Format("060102")), fmt.Sprintf(`TIME$="%s"`, now.Format("150405"))}, 4*time.Second)
		d, _ = s.GetSetup("System Settings,General,Date")
		t, _ = s.GetSetup("System Settings,General,Time")
	}
	return fmt.Sprintf("Printer clock now reads %s %s.", d, t), nil
}
