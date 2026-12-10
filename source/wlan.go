package main

import (
	"encoding/binary"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// WifiNetwork is one nearby network shown in the picker.
type WifiNetwork struct {
	SSID        string `json:"ssid"`
	SignalDBm   int    `json:"signalDbm"`   // 0 when unknown
	SignalPct   int    `json:"signalPct"`   // 0-100
	Bands       string `json:"bands"`       // "2.4 GHz", "5 GHz", "2.4 + 5 GHz", "6 GHz"
	Channel     int    `json:"channel"`     // strongest AP's channel
	Security    string `json:"security"`    // printer form value: None | Pre-Shared Key | WEP (static) | Enterprise | WPA3
	Association string `json:"association"` // WPA2/AES, WPA/TKIP, Open/WEP
	SecLabel    string `json:"secLabel"`    // human readable
	Supported   bool   `json:"supported"`   // printer can join with the setup form
	Note        string `json:"note"`
	APs         int    `json:"aps"`
	ByPrinter   bool   `json:"byPrinter"`
	ByPC        bool   `json:"byPc"`
	PCSignalPct int    `json:"pcSignalPct"`
}

type ScanResult struct {
	Networks     []WifiNetwork `json:"networks"`
	PrinterOK    bool          `json:"printerOk"`
	PCOK         bool          `json:"pcOk"`
	PrinterError string        `json:"printerError"`
	PCError      string        `json:"pcError"`
	PrinterBand  string        `json:"printerBand"`
}

// mergeScans combines what the printer hears (authoritative for signal at the printer)
// with what this PC hears (adds 5 GHz / out-of-range networks).
func mergeScans(pr, pc []WifiNetwork) []WifiNetwork {
	idx := map[string]int{}
	var out []WifiNetwork
	for _, n := range pr {
		n.ByPrinter = true
		idx[n.SSID] = len(out)
		out = append(out, n)
	}
	for _, n := range pc {
		if i, ok := idx[n.SSID]; ok {
			out[i].ByPC = true
			out[i].PCSignalPct = n.SignalPct
			if out[i].Bands != n.Bands && n.Bands != "" {
				// union of bands seen by either radio
				set := map[string]bool{}
				for _, b := range strings.Split(out[i].Bands+" + "+n.Bands, " + ") {
					if b != "" {
						set[b] = true
					}
				}
				var bl []string
				for _, b := range []string{"2.4 GHz", "5 GHz", "6 GHz"} {
					if set[b] {
						bl = append(bl, b)
					}
				}
				out[i].Bands = strings.Join(bl, " + ")
			}
			continue
		}
		n.ByPC = true
		n.PCSignalPct = n.SignalPct
		out = append(out, n)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ByPrinter != out[j].ByPrinter {
			return out[i].ByPrinter
		}
		return out[i].SignalPct > out[j].SignalPct
	})
	return out
}

func freqChannel(mhz int) int {
	switch {
	case mhz == 2484:
		return 14
	case mhz >= 2412 && mhz < 2484:
		return (mhz - 2407) / 5
	case mhz >= 5955:
		return (mhz - 5950) / 5
	case mhz >= 5000:
		return (mhz - 5000) / 5
	}
	return 0
}

func bandOf(mhz int) string {
	switch {
	case mhz > 0 && mhz < 3000:
		return "2.4 GHz"
	case mhz >= 5925:
		return "6 GHz"
	case mhz >= 4900:
		return "5 GHz"
	}
	return ""
}

func dbmToPct(dbm int) int {
	p := (dbm + 90) * 100 / 60 // -90 dBm = 0 %, -30 dBm = 100 %
	if p < 0 {
		p = 0
	}
	if p > 100 {
		p = 100
	}
	return p
}

type apEntry struct {
	ssid              string
	dbm, pct, mhz     int
	sec, assoc, label string
	supported         bool
	note              string
}

func mergeAPs(aps []apEntry) []WifiNetwork {
	by := map[string]*WifiNetwork{}
	bands := map[string]map[string]bool{}
	var order []string
	for _, a := range aps {
		if strings.TrimSpace(a.ssid) == "" || strings.Trim(a.ssid, "\x00") == "" {
			continue // hidden network
		}
		n, ok := by[a.ssid]
		if !ok {
			n = &WifiNetwork{SSID: a.ssid, SignalDBm: -200, Security: a.sec, Association: a.assoc, SecLabel: a.label, Supported: a.supported, Note: a.note}
			by[a.ssid] = n
			bands[a.ssid] = map[string]bool{}
			order = append(order, a.ssid)
		}
		n.APs++
		if b := bandOf(a.mhz); b != "" {
			bands[a.ssid][b] = true
		}
		better := a.pct > n.SignalPct || (a.pct == n.SignalPct && a.dbm > n.SignalDBm)
		if better {
			n.SignalPct, n.SignalDBm, n.Channel = a.pct, a.dbm, freqChannel(a.mhz)
		}
		// prefer the most capable security the printer supports
		if !n.Supported && a.supported {
			n.Security, n.Association, n.SecLabel, n.Supported, n.Note = a.sec, a.assoc, a.label, true, a.note
		}
	}
	var out []WifiNetwork
	for _, k := range order {
		n := by[k]
		var bl []string
		for _, b := range []string{"2.4 GHz", "5 GHz", "6 GHz"} {
			if bands[k][b] {
				bl = append(bl, b)
			}
		}
		n.Bands = strings.Join(bl, " + ")
		if n.SignalDBm == -200 {
			n.SignalDBm = 0
		}
		if n.Supported && len(bl) == 1 && bl[0] == "6 GHz" {
			n.Supported = false
			n.Note = "6 GHz only - the printer's radio cannot use 6 GHz"
		}
		out = append(out, *n)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].SignalPct > out[j].SignalPct })
	return out
}

// ---------- printer-side scan (iw scan results cached by wpa_supplicant) ----------

func (s *Session) ScanFromPrinter() ([]WifiNetwork, error) {
	out, err := s.Exec([]string{
		`RUN "iw dev wlan0 scan dump </dev/null 2>&1 | grep -E '^BSS|freq:|signal:|SSID:|RSN:|WPA:|capability:|Authentication suites|Pairwise ciphers|failed' | sed 's/^/@@S /'"`,
	}, 15*time.Second)
	if err != nil {
		return nil, err
	}
	if strings.Contains(out, "command failed") || strings.Contains(out, "not permitted") {
		return nil, fmt.Errorf("printer refused scan: %s", strings.TrimSpace(out))
	}
	var aps []apEntry
	var cur *apEntry
	var rsn, wpa, privacy, sae, psk, eap, ccmp bool
	flush := func() {
		if cur == nil {
			return
		}
		switch {
		case sae && !psk:
			cur.sec, cur.label, cur.note = "WPA3", "WPA3 only", "WPA3-only networks are not supported by this printer"
		case eap && !psk:
			cur.sec, cur.label, cur.supported, cur.note = "Enterprise", "WPA2-Enterprise", false, "Enterprise (802.1X) - set it up under All settings"
		case rsn:
			cur.sec, cur.assoc, cur.label, cur.supported = "Pre-Shared Key", "WPA2/AES", "WPA2", true
			if sae {
				cur.label = "WPA2/WPA3"
			}
		case wpa:
			cur.sec, cur.assoc, cur.label, cur.supported = "Pre-Shared Key", "WPA/TKIP", "WPA", true
			if ccmp {
				cur.assoc = "WPA2/AES"
			}
		case privacy:
			cur.sec, cur.assoc, cur.label, cur.supported = "WEP (static)", "Open/WEP", "WEP", true
		default:
			cur.sec, cur.assoc, cur.label, cur.supported = "None", "Open/WEP", "Open", true
		}
		aps = append(aps, *cur)
		cur = nil
	}
	for _, ln := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n") {
		if !strings.HasPrefix(ln, "@@S ") {
			continue
		}
		l := strings.TrimSpace(ln[4:])
		switch {
		case strings.HasPrefix(l, "BSS "):
			flush()
			cur = &apEntry{}
			rsn, wpa, privacy, sae, psk, eap, ccmp = false, false, false, false, false, false, false
		case cur == nil:
		case strings.HasPrefix(l, "freq:"):
			f, _ := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(l, "freq:")), 64)
			cur.mhz = int(f)
		case strings.HasPrefix(l, "signal:"):
			f, _ := strconv.ParseFloat(strings.Fields(strings.TrimPrefix(l, "signal:"))[0], 64)
			cur.dbm = int(f)
			cur.pct = dbmToPct(cur.dbm)
		case strings.HasPrefix(l, "SSID:"):
			cur.ssid = strings.TrimSpace(strings.TrimPrefix(l, "SSID:"))
		case strings.HasPrefix(l, "RSN:"):
			rsn = true
		case strings.HasPrefix(l, "WPA:"):
			wpa = true
		case strings.HasPrefix(l, "capability:"):
			privacy = strings.Contains(l, "Privacy")
		case strings.Contains(l, "Authentication suites"):
			psk = psk || strings.Contains(l, "PSK")
			sae = sae || strings.Contains(l, "SAE")
			eap = eap || strings.Contains(l, "IEEE 802.1X")
		case strings.Contains(l, "Pairwise ciphers"):
			ccmp = ccmp || strings.Contains(l, "CCMP")
		}
	}
	flush()
	return mergeAPs(aps), nil
}

// ---------- PC-side scan via the Windows Native Wi-Fi API ----------

var (
	wlanapi                         = windows.NewLazySystemDLL("wlanapi.dll")
	procWlanOpenHandle              = wlanapi.NewProc("WlanOpenHandle")
	procWlanCloseHandle             = wlanapi.NewProc("WlanCloseHandle")
	procWlanEnumInterfaces          = wlanapi.NewProc("WlanEnumInterfaces")
	procWlanScan                    = wlanapi.NewProc("WlanScan")
	procWlanGetAvailableNetworkList = wlanapi.NewProc("WlanGetAvailableNetworkList")
	procWlanGetNetworkBssList       = wlanapi.NewProc("WlanGetNetworkBssList")
	procWlanFreeMemory              = wlanapi.NewProc("WlanFreeMemory")
)

const (
	sizeInterfaceInfo    = 16 + 512 + 4 // GUID + description + state
	sizeAvailableNetwork = 628
	sizeBssEntry         = 360
)

func wlanErr(op string, r uintptr) error {
	if r == 5 {
		return fmt.Errorf("Windows blocked the Wi-Fi list. Turn on Settings > Privacy & security > Location > \"Let desktop apps access your location\", then scan again")
	}
	return fmt.Errorf("%s failed: %v", op, windows.Errno(r))
}

func ScanFromPC() ([]WifiNetwork, error) {
	if err := wlanapi.Load(); err != nil {
		return nil, fmt.Errorf("this PC has no Wi-Fi service (wlanapi.dll missing)")
	}
	var negotiated uint32
	var h windows.Handle
	if r, _, _ := procWlanOpenHandle.Call(2, 0, uintptr(unsafe.Pointer(&negotiated)), uintptr(unsafe.Pointer(&h))); r != 0 {
		return nil, wlanErr("WlanOpenHandle", r)
	}
	defer procWlanCloseHandle.Call(uintptr(h), 0)
	var pIf uintptr
	if r, _, _ := procWlanEnumInterfaces.Call(uintptr(h), 0, uintptr(unsafe.Pointer(&pIf))); r != 0 {
		return nil, wlanErr("WlanEnumInterfaces", r)
	}
	defer procWlanFreeMemory.Call(pIf)
	nIf := *(*uint32)(unsafe.Pointer(pIf))
	if nIf == 0 {
		return nil, fmt.Errorf("this PC has no Wi-Fi adapter to scan with")
	}
	var guids []windows.GUID
	for i := uint32(0); i < nIf; i++ {
		base := pIf + 8 + uintptr(i)*sizeInterfaceInfo
		guids = append(guids, *(*windows.GUID)(unsafe.Pointer(base)))
	}
	for i := range guids {
		procWlanScan.Call(uintptr(h), uintptr(unsafe.Pointer(&guids[i])), 0, 0, 0)
	}
	time.Sleep(4 * time.Second) // scans complete within ~4 s

	var aps []apEntry
	for i := range guids {
		g := &guids[i]
		// security per SSID
		secBy := map[string]apEntry{}
		var pList uintptr
		r, _, _ := procWlanGetAvailableNetworkList.Call(uintptr(h), uintptr(unsafe.Pointer(g)), 0, 0, uintptr(unsafe.Pointer(&pList)))
		if r != 0 {
			return nil, wlanErr("WlanGetAvailableNetworkList", r)
		}
		n := *(*uint32)(unsafe.Pointer(pList))
		for j := uint32(0); j < n; j++ {
			b := unsafe.Slice((*byte)(unsafe.Pointer(pList+8+uintptr(j)*sizeAvailableNetwork)), sizeAvailableNetwork)
			ssidLen := binary.LittleEndian.Uint32(b[512:])
			if ssidLen > 32 {
				ssidLen = 32
			}
			ssid := string(b[516 : 516+ssidLen])
			auth := binary.LittleEndian.Uint32(b[512+36+4+4+4+4+4+32+4+4+4:])
			cipher := binary.LittleEndian.Uint32(b[512+36+4+4+4+4+4+32+4+4+4+4:])
			e := secFromWin(auth, cipher)
			e.ssid = ssid
			if old, ok := secBy[ssid]; !ok || (!old.supported && e.supported) {
				secBy[ssid] = e
			}
		}
		procWlanFreeMemory.Call(pList)

		var pBss uintptr
		r, _, _ = procWlanGetNetworkBssList.Call(uintptr(h), uintptr(unsafe.Pointer(g)), 0, 3, 0, 0, uintptr(unsafe.Pointer(&pBss)))
		if r != 0 {
			// fall back to per-SSID data without frequencies
			for _, e := range secBy {
				aps = append(aps, e)
			}
			continue
		}
		nb := *(*uint32)(unsafe.Pointer(pBss + 4))
		for j := uint32(0); j < nb; j++ {
			b := unsafe.Slice((*byte)(unsafe.Pointer(pBss+8+uintptr(j)*sizeBssEntry)), sizeBssEntry)
			ssidLen := binary.LittleEndian.Uint32(b[0:])
			if ssidLen > 32 {
				ssidLen = 32
			}
			ssid := string(b[4 : 4+ssidLen])
			e, ok := secBy[ssid]
			if !ok {
				e = apEntry{ssid: ssid, sec: "Pre-Shared Key", assoc: "WPA2/AES", label: "Secured", supported: true}
			}
			e.dbm = int(int32(binary.LittleEndian.Uint32(b[56:])))
			e.pct = int(binary.LittleEndian.Uint32(b[60:]))
			e.mhz = int(binary.LittleEndian.Uint32(b[92:]) / 1000)
			aps = append(aps, e)
		}
		procWlanFreeMemory.Call(pBss)
	}
	return mergeAPs(aps), nil
}

func secFromWin(auth, cipher uint32) apEntry {
	e := apEntry{}
	switch auth {
	case 1: // open
		if cipher == 1 || cipher == 5 || cipher == 0x101 {
			e.sec, e.assoc, e.label, e.supported = "WEP (static)", "Open/WEP", "WEP", true
		} else {
			e.sec, e.assoc, e.label, e.supported = "None", "Open/WEP", "Open", true
		}
	case 2:
		e.sec, e.assoc, e.label, e.supported = "WEP (static)", "Shared/WEP", "WEP (shared)", true
	case 4: // WPA-PSK
		e.sec, e.assoc, e.label, e.supported = "Pre-Shared Key", "WPA/TKIP", "WPA", true
		if cipher == 4 {
			e.assoc = "WPA2/AES"
		}
	case 7: // RSNA-PSK = WPA2-Personal
		e.sec, e.assoc, e.label, e.supported = "Pre-Shared Key", "WPA2/AES", "WPA2", true
	case 3, 6, 11, 8: // enterprise variants
		e.sec, e.label, e.note = "Enterprise", "WPA2-Enterprise", "Enterprise (802.1X) - set it up under All settings"
	case 9: // WPA3-SAE
		e.sec, e.label, e.note = "WPA3", "WPA3", "WPA3-only networks are not supported by this printer"
	case 10:
		e.sec, e.label, e.note = "OWE", "Enhanced Open", "Enhanced Open (OWE) is not supported by this printer"
	default:
		e.sec, e.assoc, e.label, e.supported = "Pre-Shared Key", "WPA2/AES", "Secured", true
	}
	return e
}
