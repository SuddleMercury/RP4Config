package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// App holds the connection state and implements every RPC the UI can call.
type App struct {
	mu          sync.Mutex
	sess        *Session
	lastDev     *DeviceInfo
	lastReopen  time.Time
	lastDetect  time.Time
	emuMode     string
	emuID       string
	loginUser   string
	loginPass   string
	logMu       sync.Mutex
	logBuf      []LogEntry
	logFile     *os.File
	emit        func(event string, payload interface{})
	forcing     bool
	forceCancel bool
}

type LogEntry struct {
	T    string `json:"t"`
	Dir  string `json:"dir"` // out, in, info, err
	Text string `json:"text"`
}

var reSecret = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(su\s+-p\s+)(\S+)`),
	regexp.MustCompile(`(?i)(Pre-Shared Key,)([^"\r\n]*)`),
	regexp.MustCompile(`(?i)(Security,Password,)([^"\r\n]*)`),
	regexp.MustCompile(`(?i)(Network Key \d,)([^"\r\n]*)`),
}

func redact(s string) string {
	for _, re := range reSecret {
		s = re.ReplaceAllStringFunc(s, func(m string) string {
			sub := re.FindStringSubmatch(m)
			if len(sub) < 3 || sub[2] == "" {
				return m
			}
			return sub[1] + "********"
		})
	}
	return s
}

func NewApp() *App {
	a := &App{}
	dir := appDataDir()
	os.MkdirAll(dir, 0o755)
	if f, err := os.OpenFile(filepath.Join(dir, "rp4config.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		a.logFile = f
	}
	return a
}

func appDataDir() string {
	if d := os.Getenv("LOCALAPPDATA"); d != "" {
		return filepath.Join(d, "RP4Config")
	}
	return "."
}

func (a *App) Log(dir, text string) {
	text = redact(text)
	e := LogEntry{T: time.Now().Format("15:04:05.000"), Dir: dir, Text: text}
	a.logMu.Lock()
	a.logBuf = append(a.logBuf, e)
	if len(a.logBuf) > 3000 {
		a.logBuf = a.logBuf[len(a.logBuf)-2500:]
	}
	if a.logFile != nil {
		fmt.Fprintf(a.logFile, "%s %s %s\r\n", time.Now().Format("2006-01-02 15:04:05.000"), strings.ToUpper(dir), strings.ReplaceAll(text, "\n", "\n    "))
	}
	a.logMu.Unlock()
	if a.emit != nil {
		a.emit("log", e)
	}
}

func (a *App) session() (*Session, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sess == nil {
		return nil, fmt.Errorf("not connected to a printer")
	}
	return a.sess, nil
}

// ---- RPC dispatch -------------------------------------------------------

func (a *App) Call(method string, raw json.RawMessage) (interface{}, error) {
	var args map[string]interface{}
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, fmt.Errorf("bad arguments: %v", err)
		}
	}
	str := func(k string) string {
		if v, ok := args[k]; ok && v != nil {
			return fmt.Sprint(v)
		}
		return ""
	}
	switch method {
	case "discover":
		return Discover(), nil
	case "connect":
		return a.connect(str("path"))
	case "forceConnect":
		n := 120
		fmt.Sscan(str("seconds"), &n)
		return a.forceConnect(n)
	case "forceStop":
		a.forceStop()
		return true, nil
	case "disconnect":
		a.disconnect()
		return true, nil
	case "status":
		return a.status()
	case "dump":
		return a.dump(str("section"))
	case "login":
		return a.login(str("user"), str("password"))
	case "get":
		s, err := a.session()
		if err != nil {
			return nil, err
		}
		return s.GetSetup(str("node"))
	case "set":
		return a.setNode(str("node"), str("value"))
	case "applyWifi":
		var cfg WifiConfig
		b, _ := json.Marshal(args)
		json.Unmarshal(b, &cfg)
		return a.applyWifi(cfg)
	case "raw":
		return a.raw(str("text"), str("mode"), str("wait"))
	case "reboot":
		return a.reboot()
	case "scanWifi":
		return a.scanWifi(str("source"))
	case "printConfig":
		return a.printConfig()
	case "applyIP":
		var cfg IPConfig
		b, _ := json.Marshal(args)
		json.Unmarshal(b, &cfg)
		return a.applyIP(cfg)
	case "setLanguage":
		return a.setLanguage(str("lang"), str("reboot") == "true")
	case "revealPSK":
		return a.revealPSK()
	case "diagnose":
		return a.diagnose()
	case "quickFix":
		return a.quickFix(str("id"))
	case "battery":
		s, err := a.session()
		if err != nil {
			return nil, err
		}
		return s.Battery(), nil
	case "pcNetworks":
		return PCNetworks(), nil
	case "suggestNet":
		return SuggestNet(str("ip")), nil
	case "validateIP":
		return ValidateIPv4(str("ip"), str("mask"), str("gateway")), nil
	case "checkIP":
		mac := ""
		if s, err := a.session(); err == nil {
			if l := s.LiveInterface(); l != nil {
				mac = l["mac"]
			}
		}
		return CheckIPFree(str("ip"), mac), nil
	case "shell":
		return a.shell(str("cmd"))
	case "logHistory":
		a.logMu.Lock()
		defer a.logMu.Unlock()
		out := make([]LogEntry, len(a.logBuf))
		copy(out, a.logBuf)
		return out, nil
	case "logPath":
		return filepath.Join(appDataDir(), "rp4config.log"), nil
	}
	return nil, fmt.Errorf("unknown method %q", method)
}

// ---- operations ----------------------------------------------------------

type ConnectInfo struct {
	Device     DeviceInfo   `json:"device"`
	Firmware   string       `json:"firmware"`
	Family     string       `json:"family"`
	Board      string       `json:"board"`
	Answered   bool         `json:"answered"`
	ActiveLang string       `json:"activeLang"`
	FwVersion  string       `json:"fwVersion"`
	Note       string       `json:"note"`
	Mode       string       `json:"mode"`   // emulation detected when Fingerprint is silent (e.g. "ZSim")
	ModeID     string       `json:"modeId"` // identification string returned in that mode
	Zebra      *ZebraStatus `json:"zebra,omitempty"`
}

func (a *App) connect(path string) (*ConnectInfo, error) {
	a.disconnect()
	var dev *DeviceInfo
	for _, d := range Discover() {
		if path == "" && d.Kind == "usbprint" && d.Honeywel {
			dd := d
			dev = &dd
			break
		}
		if d.Path == path {
			dd := d
			dev = &dd
			break
		}
	}
	if dev == nil {
		return nil, fmt.Errorf("printer not found - check the USB cable and that the printer is switched on")
	}
	a.Log("info", "Connecting to "+dev.Name+" ("+dev.Model+") via "+dev.Kind)
	s, err := NewSession(*dev, a.Log)
	if err != nil {
		return nil, fmt.Errorf("could not open the printer port: %v", err)
	}
	a.mu.Lock()
	a.sess = s
	d := *dev
	a.lastDev = &d
	a.mu.Unlock()
	info := &ConnectInfo{Device: *dev}
	idLines := []string{
		`PRINT #9, "@@fw=";VERSION$(0)`,
		`PRINT #9, "@@fam=";VERSION$(1)`,
		`PRINT #9, "@@cpu=";VERSION$(2)`,
	}
	m, err := s.Exec(idLines, 5*time.Second)
	if err != nil && dev.Kind == "usbprint" {
		// The printer can route its replies to the USB virtual COM port instead of the printer
		// channel. Try that port before giving up.
		for _, d := range Discover() {
			if d.Kind != "com" {
				continue
			}
			a.Log("info", "No reply on the USB printer channel - trying the USB virtual COM port")
			cs, cerr := NewSession(d, a.Log)
			if cerr != nil {
				a.Log("err", "could not open virtual COM port: "+cerr.Error())
				continue
			}
			if out, e2 := cs.Exec([]string{`PRINT #9, "@@fw=";VERSION$(0)`, `PRINT #9, "@@fam=";VERSION$(1)`, `PRINT #9, "@@cpu=";VERSION$(2)`}, 5*time.Second); e2 == nil {
				s.closeQuiet()
				d.Model, d.Serial, d.Name = dev.Model, dev.Serial, dev.Name+" (virtual COM)"
				a.mu.Lock()
				a.sess = cs
				dd := d
				a.lastDev = &dd
				a.mu.Unlock()
				s, m, err = cs, out, nil
				info.Device = d
				a.Log("info", "The printer answers on the USB virtual COM port - using it")
				break
			}
			cs.closeQuiet()
		}
	}
	if err != nil {
		info.Note = err.Error()
		a.Log("err", "Printer did not answer Fingerprint queries: "+err.Error())
		mode, id, out, ferr := a.whyNoAnswer(s, idLines)
		switch {
		case ferr == nil:
			m, err = out, nil // it was an Autosense flip and the printer came back
		case mode == "FPLATE":
			a.Log("info", "The printer answered, but slowly - it is in Fingerprint/Direct Protocol. Live status will keep retrying.")
			info.Note = "The printer is answering slowly. If its red light is on, it is usually busy with a media problem - see Diagnostics."
			return info, nil
		case mode != "":
			info.Mode, info.ModeID = mode, id
			z := s.ZebraStatus()
			info.Zebra = &z
			return info, nil
		default:
			return info, nil
		}
	}
	a.mu.Lock()
	a.emuMode, a.emuID = "", ""
	a.mu.Unlock()
	kv := parseAt(m)
	info.Firmware, info.Family, info.Board = kv["fw"], kv["fam"], kv["cpu"]
	info.ActiveLang, info.FwVersion = splitFirmware(info.Firmware)
	info.Answered = true
	a.Log("info", fmt.Sprintf("Connected. Firmware %s, family %s", info.Firmware, info.Family))
	return info, nil
}

// reopen re-discovers the printer (it gets a new device path after a restart or replug)
// and swaps in a fresh session. Rate-limited so polling does not hammer the USB stack.
func (a *App) reopen() bool {
	a.mu.Lock()
	if a.lastDev == nil || time.Since(a.lastReopen) < 4*time.Second {
		a.mu.Unlock()
		return false
	}
	a.lastReopen = time.Now()
	want := *a.lastDev
	old := a.sess
	a.mu.Unlock()
	var pick *DeviceInfo
	for _, d := range Discover() {
		if d.Kind != want.Kind {
			continue
		}
		if (want.Serial != "" && d.Serial == want.Serial) || (want.Serial == "" && d.Honeywel) {
			dd := d
			pick = &dd
			break
		}
	}
	if pick == nil {
		return false
	}
	ns, err := NewSession(*pick, a.Log)
	if err != nil {
		return false
	}
	a.mu.Lock()
	if a.sess != old { // disconnected or replaced meanwhile
		a.mu.Unlock()
		ns.Close()
		return false
	}
	a.sess = ns
	a.mu.Unlock()
	if old != nil {
		go old.closeQuiet() // waits for any command still using the old handle
	}
	a.Log("info", "Re-opened the USB connection to the printer")
	return true
}

func (a *App) disconnect() {
	a.mu.Lock()
	s := a.sess
	a.sess = nil
	a.lastDev = nil
	a.mu.Unlock()
	if s != nil {
		s.Close()
		a.Log("info", "Disconnected")
	}
}

func parseAt(out string) map[string]string {
	kv := map[string]string{}
	for _, ln := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n") {
		if strings.HasPrefix(ln, "@@") {
			if i := strings.Index(ln, "="); i > 2 {
				kv[ln[2:i]] = strings.TrimSpace(ln[i+1:])
			}
		}
	}
	return kv
}

// Setting is one parsed line of a SETUP WRITE dump.
type Setting struct {
	Path     string `json:"path"`
	Value    string `json:"value"`
	Line     string `json:"line"`
	ReadOnly bool   `json:"readOnly"`
}

// splitFirmware turns "Direct Protocol 10.20.050307" into ("Direct Protocol", "10.20.050307").
func splitFirmware(fw string) (string, string) {
	fw = strings.TrimSpace(fw)
	i := strings.LastIndex(fw, " ")
	if i > 0 {
		v := fw[i+1:]
		if len(v) > 0 && v[0] >= '0' && v[0] <= '9' {
			return fw[:i], v
		}
	}
	return "", fw
}

func parseDump(txt string) []Setting {
	var out []Setting
	for _, ln := range strings.Split(strings.ReplaceAll(txt, "\r", ""), "\n") {
		ln = strings.TrimRight(ln, " ")
		if strings.TrimSpace(ln) == "" {
			continue
		}
		st := Setting{Line: ln}
		if strings.HasPrefix(ln, "# ") {
			st.ReadOnly = true
			ln = strings.TrimPrefix(ln, "# ")
		}
		i := strings.LastIndex(ln, ",")
		if i < 0 {
			st.Path = ln
		} else {
			st.Path, st.Value = ln[:i], ln[i+1:]
		}
		out = append(out, st)
	}
	return out
}

const wlanRoot = "Communications,Wireless 802.11"

type Status struct {
	Time        string            `json:"time"`
	Connected   bool              `json:"connected"`
	Answering   bool              `json:"answering"`
	Firmware    string            `json:"firmware"`
	Family      string            `json:"family"`
	BattVolts   string            `json:"battVolts"`
	BattState   string            `json:"battState"`
	Charging    string            `json:"charging"`
	Health      string            `json:"health"`
	Wlan        []Setting         `json:"wlan"`
	WlanMap     map[string]string `json:"wlanMap"`
	Iface       map[string]string `json:"iface"`
	Error       string            `json:"error"`
	DumpOK      bool              `json:"dumpOk"`
	DeviceName  string            `json:"deviceName"`
	ActiveLang  string            `json:"activeLang"`
	FwVersion   string            `json:"fwVersion"`
	SystemName  string            `json:"systemName"`
	Radio       string            `json:"radio"`
	LangSetting string            `json:"langSetting"`
	Mode        string            `json:"mode"`
	ModeID      string            `json:"modeId"`
	Zebra       *ZebraStatus      `json:"zebra,omitempty"`
	Serial      string            `json:"serial"`
}

func (a *App) status() (*Status, error) {
	st := &Status{Time: time.Now().Format("15:04:05")}
	s, err := a.session()
	if err != nil {
		return st, nil
	}
	st.Connected = true
	st.DeviceName = s.dev.Name
	st.Serial = s.dev.Serial
	statusLines := []string{
		`PRINT #9, "@@fw=";VERSION$(0)`,
		`PRINT #9, "@@fam=";VERSION$(1)`,
		`PRINT #9, "@@bv=";BATTERY$(0)`,
		`PRINT #9, "@@bs=";BATTERY$(1)`,
		`PRINT #9, "@@bc=";BATTERY$(2)`,
		`PRINT #9, "@@hl=";SYSHEALTH$`,
		`S$=""`,
		`SETUP GET "System Settings,General,System Name",S$`,
		`PRINT #9, "@@sn=";S$`,
		`S$=""`,
		`SETUP GET "System Settings,Manage I/O,Wireless 802.11",S$`,
		`PRINT #9, "@@radio=";S$`,
		`S$=""`,
		`SETUP GET "System Settings,General,Command Language",S$`,
		`PRINT #9, "@@lang=";S$`,
	}
	out, err := s.Exec(statusLines, 10*time.Second)
	if err != nil {
		// Silent printer. Check at most every 20 s: slow Fingerprint, an Autosense flip
		// (won back automatically), or a printer locked to an emulation.
		a.mu.Lock()
		due := time.Since(a.lastDetect) > 20*time.Second
		if due {
			a.lastDetect = time.Now()
		}
		locked := a.emuMode
		a.mu.Unlock()
		if due {
			mode, id, o, ferr := a.whyNoAnswer(s, statusLines)
			switch {
			case ferr == nil:
				out, err = o, nil
				a.mu.Lock()
				a.emuMode, a.emuID = "", ""
				a.mu.Unlock()
			case mode == "FPLATE":
				a.mu.Lock()
				a.emuMode, a.emuID = "", ""
				a.mu.Unlock()
				if i := strings.LastIndex(id, markEnd); i > 0 && strings.Contains(id[:i], "@@lang=") {
					out, err = id[:i], nil
				}
			case mode != "":
				a.mu.Lock()
				a.emuMode, a.emuID = mode, id
				a.mu.Unlock()
				locked = mode
			}
		}
		if err != nil && locked != "" {
			a.mu.Lock()
			st.Mode, st.ModeID = a.emuMode, a.emuID
			a.mu.Unlock()
			if st.Mode == "ZSim" {
				z := s.ZebraStatus()
				st.Zebra = &z
			}
			st.Error = "printer is locked to " + st.Mode + " mode"
			return st, nil
		}
	}
	if err != nil && a.reopen() {
		if s, err = a.session(); err == nil {
			a.mu.Lock()
			u, p := a.loginUser, a.loginPass
			a.mu.Unlock()
			if u != "" {
				s.Exec([]string{fmt.Sprintf(`RUN "su -p %s %s"`, fpEscape(p), fpEscape(u))}, 4*time.Second)
			}
			out, err = s.Exec(statusLines, 6*time.Second)
		}
	}
	if err != nil {
		st.Error = err.Error()
		return st, nil
	}
	st.Answering = true
	a.mu.Lock()
	a.emuMode, a.emuID = "", ""
	a.mu.Unlock()
	kv := parseAt(out)
	st.Firmware, st.Family = kv["fw"], kv["fam"]
	st.BattVolts, st.BattState, st.Charging, st.Health = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(kv["bv"]), "V")), kv["bs"], kv["bc"], kv["hl"]
	st.ActiveLang, st.FwVersion = splitFirmware(st.Firmware)
	st.SystemName, st.Radio, st.LangSetting = kv["sn"], kv["radio"], kv["lang"]

	dump, err := s.SetupDumpSection("Communications")
	if err == nil {
		st.DumpOK = true
		st.WlanMap = map[string]string{}
		for _, x := range parseDump(dump) {
			if strings.HasPrefix(x.Path, wlanRoot) {
				st.Wlan = append(st.Wlan, x)
				st.WlanMap[strings.TrimPrefix(x.Path, wlanRoot+",")] = x.Value
			}
		}
	}
	st.Iface = s.LiveInterface()
	return st, nil
}

func (a *App) dump(section string) ([]Setting, error) {
	s, err := a.session()
	if err != nil {
		return nil, err
	}
	if section != "" {
		txt, err := s.SetupDumpSection(section)
		if err != nil {
			return nil, err
		}
		return parseDump(txt), nil
	}
	var all []Setting
	for _, sec := range []string{"Communications", "Printing", "System Settings", "Alerts", "Services", "RFID"} {
		txt, err := s.SetupDumpSection(sec)
		if err != nil {
			continue
		}
		all = append(all, parseDump(txt)...)
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("the printer returned no settings")
	}
	return all, nil
}

func (a *App) login(user, pass string) (string, error) {
	s, err := a.session()
	if err != nil {
		return "", err
	}
	if user == "" {
		user = "itadmin"
	}
	if pass == "" {
		pass = "pass"
	}
	out, err := s.Exec([]string{fmt.Sprintf(`RUN "su -p %s %s"`, fpEscape(pass), fpEscape(user))}, 6*time.Second)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	a.loginUser, a.loginPass = user, pass
	a.mu.Unlock()
	a.Log("info", "Logged in as "+user)
	return out, nil
}

func (a *App) setNode(node, value string) (string, error) {
	s, err := a.session()
	if err != nil {
		return "", err
	}
	full := node
	if value != "" {
		full = node + "," + value
	}
	a.Log("info", "SETUP "+full)
	if err := s.SetupLine(full); err != nil {
		return "", err
	}
	// read back
	v, _ := s.GetSetup(node)
	return v, nil
}

type WifiConfig struct {
	User        string `json:"user"`
	AdminPass   string `json:"adminPass"`
	SSID        string `json:"ssid"`
	Hidden      bool   `json:"hidden"`
	Band        string `json:"band"`
	NetworkType string `json:"networkType"`
	PowerMode   string `json:"powerMode"`
	Security    string `json:"security"` // None | Pre-Shared Key | WEP (static)
	Association string `json:"association"`
	PSK         string `json:"psk"`
	KeepPSK     bool   `json:"keepPsk"`
	WepKey      string `json:"wepKey"`
	IPMethod    string `json:"ipMethod"` // DHCP | Manual ...
	IP          string `json:"ip"`
	Mask        string `json:"mask"`
	Gateway     string `json:"gateway"`
	Reboot      bool   `json:"reboot"`
	Radio       string `json:"radio"` // "", "Enable", "Disable"
}

type ApplyResult struct {
	Steps    []ApplyStep `json:"steps"`
	OK       bool        `json:"ok"`
	Rebooted bool        `json:"rebooted"`
}

type ApplyStep struct {
	Setting string `json:"setting"`
	Wanted  string `json:"wanted"`
	Got     string `json:"got"`
	OK      bool   `json:"ok"`
	Secret  bool   `json:"secret"`
}

var reIPv4 = regexp.MustCompile(`^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$`)

func validIP(s string) bool {
	m := reIPv4.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return false
	}
	for _, p := range m[1:] {
		if n, _ := strconv.Atoi(p); n > 255 {
			return false
		}
	}
	return true
}

func (a *App) applyWifi(c WifiConfig) (*ApplyResult, error) {
	s, err := a.session()
	if err != nil {
		return nil, err
	}
	if l := len(c.SSID); l < 1 || l > 32 {
		return nil, fmt.Errorf("the network name (SSID) must be 1-32 characters")
	}
	if c.Security == "Pre-Shared Key" && !c.KeepPSK {
		if l := len(c.PSK); l < 8 || l > 64 {
			return nil, fmt.Errorf("the Wi-Fi password must be 8-63 characters (or exactly 64 hex digits)")
		}
	}
	if c.IPMethod == "Manual" {
		for name, v := range map[string]string{"IP address": c.IP, "Subnet mask": c.Mask} {
			if !validIP(v) {
				return nil, fmt.Errorf("%s %q is not a valid IPv4 address", name, v)
			}
		}
		if c.Gateway != "" && !validIP(c.Gateway) {
			return nil, fmt.Errorf("gateway %q is not a valid IPv4 address", c.Gateway)
		}
	}
	if _, err := a.login(c.User, c.AdminPass); err != nil {
		return nil, fmt.Errorf("login failed: %v", err)
	}
	type kv = settingKV
	g := wlanRoot + ",General,"
	sec := wlanRoot + ",Security,"
	ip4 := wlanRoot + ",Network,IPv4,"
	var list []kv
	if c.Band != "" {
		list = append(list, kv{g + "Band", c.Band, false})
	}
	if c.NetworkType == "" {
		c.NetworkType = "Infrastructure"
	}
	list = append(list, kv{g + "Network Type", c.NetworkType, false})
	list = append(list, kv{g + "Network Name (SSID)", c.SSID, false})
	if c.PowerMode != "" {
		list = append(list, kv{g + "Power Mode", c.PowerMode, false})
	}
	if c.Hidden {
		list = append(list, kv{g + "Hidden SSID", "Enable", false})
	}
	list = append(list, kv{sec + "Security Type", c.Security, false})
	switch c.Security {
	case "None":
		// open network: reset the cipher to the factory value so no WPA settings linger
		list = append(list, kv{sec + "Association", "Open/WEP", false})
	case "Pre-Shared Key":
		if c.Association != "" {
			list = append(list, kv{sec + "Association", c.Association, false})
		}
		if !c.KeepPSK {
			list = append(list, kv{sec + "Pre-Shared Key", c.PSK, true})
		}
	case "WEP (static)":
		if c.Association != "" {
			list = append(list, kv{sec + "Association", c.Association, false})
		}
		if c.WepKey != "" {
			list = append(list, kv{sec + "Network Key 1", c.WepKey, true}, kv{sec + "Network Key Index", "1", false})
		}
	}
	if c.IPMethod != "" {
		list = append(list, kv{ip4 + "IP Assignment Method", c.IPMethod, false})
	}
	if c.IPMethod == "Manual" {
		list = append(list, kv{ip4 + "IP Address", c.IP, false}, kv{ip4 + "Subnet Mask", c.Mask, false})
		if c.Gateway != "" {
			list = append(list, kv{ip4 + "Default Router", c.Gateway, false})
		}
	}
	if c.Radio != "" {
		list = append([]kv{{"System Settings,Manage I/O,Wireless 802.11", c.Radio, false}}, list...)
	}
	res, err := a.writeSettings(s, list)
	if err != nil {
		return nil, err
	}
	a.Log("info", fmt.Sprintf("Wi-Fi settings applied (verified=%v)", res.OK))
	if c.Reboot && res.OK {
		if _, err := a.reboot(); err == nil {
			res.Rebooted = true
		}
	}
	return res, nil
}

func (a *App) reboot() (bool, error) {
	s, err := a.session()
	if err != nil {
		return false, err
	}
	a.Log("info", "Restarting printer")
	s.mu.Lock()
	s.port.Write([]byte("REBOOT\r\n"))
	s.mu.Unlock()
	a.disconnect()
	return true, nil
}

// whyNoAnswer is called when Fingerprint queries get no reply. It finds out whether the
// printer is in an emulation and, when the printer is set to Autosense, wins it back.
// On success it returns the Fingerprint answer (err == nil).
func (a *App) whyNoAnswer(s *Session, lines []string) (mode, id, out string, err error) {
	mode, id = s.DetectOtherLanguage()
	switch mode {
	case "":
		return "", "", "", fmt.Errorf("no answer")
	case "FPLATE":
		return mode, id, "", fmt.Errorf("slow")
	}
	// The ZSim/DSim probe itself flips an Autosense printer, so it ALWAYS looks like an
	// emulation here. Ask in Fingerprint once more: an Autosense printer answers, a printer
	// locked to the emulation does not.
	if o, e := s.Resense(lines, 5*time.Second); e == nil {
		a.Log("info", "The printer had been switched to "+mode+" by Autosense - it is back in Fingerprint/Direct Protocol now.")
		return "", "", o, nil
	}
	a.Log("err", "The printer is LOCKED to "+mode+" ("+id+"): its Command Language setting is "+mode+", not Autosense. Fingerprint commands are ignored.")
	return mode, id, "", fmt.Errorf("locked to %s", mode)
}

func (a *App) raw(text, mode, wait string) (string, error) {
	s, err := a.session()
	if err != nil {
		return "", err
	}
	w := 3 * time.Second
	if n, err := strconv.Atoi(wait); err == nil && n > 0 {
		w = time.Duration(n) * time.Millisecond
	}
	data := []byte(text)
	if mode != "plain" {
		data = unescape(text)
	}
	if mode == "fp" || mode == "" {
		if !strings.HasSuffix(string(data), "\n") {
			data = append(data, '\r', '\n')
		}
	}
	return s.RawSend(data, w)
}

func (a *App) shell(cmd string) (string, error) {
	s, err := a.session()
	if err != nil {
		return "", err
	}
	return s.Shell(cmd)
}

func unescape(s string) []byte {
	var b []byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case 'r':
				b = append(b, '\r')
				i++
				continue
			case 'n':
				b = append(b, '\n')
				i++
				continue
			case 't':
				b = append(b, '\t')
				i++
				continue
			case '\\':
				b = append(b, '\\')
				i++
				continue
			case 'x':
				if i+3 < len(s) {
					if v, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
						b = append(b, byte(v))
						i += 3
						continue
					}
				}
			}
		}
		b = append(b, c)
	}
	return b
}

func (a *App) scanWifi(source string) (*ScanResult, error) {
	res := &ScanResult{}
	var pr, pc []WifiNetwork
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		n, err := ScanFromPC()
		if err != nil {
			res.PCError = err.Error()
			return
		}
		pc, res.PCOK = n, true
	}()
	if s, err := a.session(); err == nil {
		n, err := s.ScanFromPrinter()
		if err != nil {
			res.PrinterError = err.Error()
		} else {
			pr, res.PrinterOK = n, true
		}
		if b, err := s.GetSetup(wlanRoot + ",General,Band"); err == nil {
			res.PrinterBand = b
		}
	} else {
		res.PrinterError = "not connected"
	}
	wg.Wait()
	if !res.PrinterOK && !res.PCOK {
		return nil, fmt.Errorf("could not scan for networks: printer: %s; PC: %s", res.PrinterError, res.PCError)
	}
	res.Networks = mergeScans(pr, pc)
	a.Log("info", fmt.Sprintf("Wi-Fi scan: printer heard %d networks, PC heard %d", len(pr), len(pc)))
	return res, nil
}

type cfgLine struct {
	head bool
	k, v string
}

// printConfig prints a configuration page built from live printer data. The printer's own
// built-in label program is not used because it cannot be run safely over the command channel.
func (a *App) printConfig() (string, error) {
	st, err := a.status()
	if err != nil {
		return "", err
	}
	if !st.Answering {
		return "", fmt.Errorf("the printer is not answering: %s", st.Error)
	}
	s, err := a.session()
	if err != nil {
		return "", err
	}
	comm, _ := s.SetupDumpSection("Communications")
	legacy, _ := s.SetupDump()
	sys, _ := s.SetupDumpSection("System Settings")

	get := func(list []Setting, path string) string {
		for _, x := range list {
			if strings.EqualFold(x.Path, path) {
				return x.Value
			}
		}
		return ""
	}
	cl, ll, sl := parseDump(comm), parseDump(legacy), parseDump(sys)
	w := func(k string) string { return get(cl, wlanRoot+","+k) }
	L := st.Iface
	if L == nil {
		L = map[string]string{}
	}
	var lines []cfgLine
	add := func(k, v string) {
		if strings.TrimSpace(v) != "" {
			lines = append(lines, cfgLine{k: k, v: v})
		}
	}
	head := func(t string) { lines = append(lines, cfgLine{head: true, k: t}) }

	head("SYSTEM INFORMATION")
	add("Model", s.dev.Model)
	add("Serial number", st.Serial)
	add("System name", st.SystemName)
	add("Firmware", st.FwVersion)
	add("Command language", strings.TrimSpace(st.ActiveLang+"  (setting: "+st.LangSetting+")"))
	add("Health", st.Health)
	add("Battery", strings.TrimSpace(st.BattVolts+" V  "+st.BattState+"  "+st.Charging))
	add("Date / time", get(sl, "System Settings,General,Date")+" "+get(sl, "System Settings,General,Time"))

	head("MEDIA & PRINTING")
	mediaNames := []struct{ path, name, unit string }{
		{"MEDIA,MEDIA TYPE", "Media type", ""},
		{"MEDIA,PAPER TYPE", "Print method", ""},
		{"MEDIA,MEDIA SIZE,WIDTH", "Print width", " dots"},
		{"MEDIA,MEDIA SIZE,LENGTH", "Print length", " dots"},
		{"MEDIA,MEDIA SIZE,XSTART", "Left margin (X start)", " dots"},
		{"PRINT DEFS,PRINT SPEED", "Print speed", " mm/s"},
		{"MEDIA,TESTFEED MODE", "Test-feed mode", ""},
		{"MEDIA,LEN (SLOW MODE)", "Length (slow mode)", " dots"},
		{"FEEDADJ,STARTADJ", "Start adjust", " dots"},
		{"FEEDADJ,STOPADJ", "Stop adjust", " dots"},
		{"FEEDADJ,LABELTOP", "Label top adjust", " dots"},
		{"FEEDADJ,LABELREST", "Label rest adjust", " dots"},
		{"PRINT DEFS,CLIP DEFAULT", "Clip default", ""},
		{"PRINT DEFS,CMD LANGUAGE", "Command language", ""},
	}
	for _, m := range mediaNames {
		if v := get(ll, m.path); v != "" {
			add(m.name, v+m.unit)
		}
	}

	head("WIRELESS 802.11")
	add("Wi-Fi radio", map[string]string{"Enable": "On", "Disable": "Off"}[st.Radio])
	add("Link status", L["link"])
	add("Joined network", L["ssid"])
	add("Signal", L["signal"])
	add("Live IP address", L["ip"])
	add("Gateway", L["gw"])
	add("DNS", L["dns"])
	add("MAC address", strings.ToUpper(L["mac"]))
	add("Network name (SSID)", w("General,Network Name (SSID)"))
	add("Band", w("General,Band"))
	add("Network type", w("General,Network Type"))
	add("Power mode", w("General,Power Mode"))
	add("Security type", w("Security,Security Type"))
	add("Association", w("Security,Association"))
	add("IP assignment", w("Network,IPv4,IP Assignment Method"))
	if w("Network,IPv4,IP Assignment Method") == "Manual" {
		add("Static IP", w("Network,IPv4,IP Address"))
		add("Subnet mask", w("Network,IPv4,Subnet Mask"))
		add("Default router", w("Network,IPv4,Default Router"))
	}

	bt := false
	for _, x := range cl {
		if strings.HasPrefix(x.Path, "Communications,Bluetooth") {
			if !bt {
				head("BLUETOOTH")
				bt = true
			}
			add(strings.TrimPrefix(x.Path, "Communications,Bluetooth,"), x.Value)
		}
	}
	ser := false
	for _, x := range cl {
		if strings.HasPrefix(x.Path, "Communications,Serial") {
			if !ser {
				head("SERIAL PORT")
				ser = true
			}
			add(strings.TrimPrefix(strings.TrimPrefix(x.Path, "Communications,Serial,"), "COM1,"), x.Value)
		}
	}

	// ---- layout (dots at 203 dpi). Y runs along the feed direction from the printhead,
	// so the top of the label is the largest Y.
	width, length := 832, 1200
	if v, err := strconv.Atoi(get(ll, "MEDIA,MEDIA SIZE,WIDTH")); err == nil && v >= 300 {
		width = v - 32
	}
	if v, err := strconv.Atoi(get(ll, "MEDIA,MEDIA SIZE,LENGTH")); err == nil && v >= 400 && v <= 4000 {
		length = v
	}
	const lh, hh, top, bottom, left = 32, 44, 40, 30, 20
	const bodyFont = `FONT "Swiss 721 Bold BT",8`
	keyX := left
	valX := left + width*42/100
	maxChars := (width - valX) / 13
	var cmds []string
	pages := 0
	y := 0
	newPage := func(first bool) {
		if !first {
			cmds = append(cmds, "PRINTFEED")
		}
		pages++
		y = length - top
		cmds = append(cmds, "DIR 1", "ALIGN 7",
			fmt.Sprintf(`FONT "Swiss 721 Bold BT",12`),
			fmt.Sprintf("PRPOS %d,%d", keyX, y),
			fmt.Sprintf(`PRTXT "PRINTER CONFIGURATION%s"`, map[bool]string{true: "", false: fmt.Sprintf(" (page %d)", pages)}[pages == 1]))
		y -= 46
		cmds = append(cmds, bodyFont, fmt.Sprintf("PRPOS %d,%d", keyX, y),
			fmt.Sprintf(`PRTXT "%s"`, fpEscape("Printed "+time.Now().Format("2006-01-02 15:04")+" by RP4 Configurator")))
		y -= 34
	}
	newPage(true)
	for _, ln := range lines {
		need := lh
		if ln.head {
			need = hh + lh
		}
		if y-need < bottom {
			newPage(false)
		}
		if ln.head {
			y -= 8
			cmds = append(cmds, `FONT "Swiss 721 Bold BT",10`, fmt.Sprintf("PRPOS %d,%d", keyX, y), fmt.Sprintf(`PRTXT "%s"`, fpEscape(ln.k)))
			y -= 6
			cmds = append(cmds, fmt.Sprintf("PRPOS %d,%d", keyX, y-hh+16), fmt.Sprintf("PRLINE %d,2", width-left))
			y -= hh - 8
			cmds = append(cmds, bodyFont)
			continue
		}
		v := ln.v
		if len(v) > maxChars && maxChars > 8 {
			v = v[:maxChars-1] + "~"
		}
		k := ln.k
		if len(k) > 34 {
			k = k[:33] + "~"
		}
		cmds = append(cmds,
			fmt.Sprintf("PRPOS %d,%d", keyX, y), fmt.Sprintf(`PRTXT "%s"`, fpEscape(k)),
			fmt.Sprintf("PRPOS %d,%d", valX, y), fmt.Sprintf(`PRTXT "%s"`, fpEscape(v)))
		y -= lh
	}
	cmds = append(cmds, "PRINTFEED", `PRINT #9, "@@err=";ERR`)
	a.Log("info", fmt.Sprintf("Printing configuration page (%d label(s))", pages))
	out, err := s.Exec(cmds, 45*time.Second)
	if err != nil {
		return "", fmt.Errorf("print failed: %v", err)
	}
	if e := parseAt(out)["err"]; e != "" && e != "0" {
		a.Log("err", "Printer reported error "+e+" after printing")
	}
	if pages == 1 {
		return "Configuration page sent to the printer (1 label)", nil
	}
	return fmt.Sprintf("Configuration page sent to the printer (%d labels)", pages), nil
}

// setLanguage changes the printer's command language (takes effect after a restart).
func (a *App) setLanguage(lang string, reboot bool) (string, error) {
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
	const node = "System Settings,General,Command Language"
	old, _ := s.GetSetup(node)
	if err := s.SetupLine(node + "," + lang); err != nil {
		return "", err
	}
	got, _ := s.GetSetup(node)
	if !strings.EqualFold(strings.TrimSpace(got), lang) {
		if old != "" {
			s.SetupLine(node + "," + old)
		}
		return "", fmt.Errorf("the printer did not accept %q as a command language (it still reports %q)", lang, got)
	}
	a.Log("info", fmt.Sprintf("Command language changed from %s to %s", old, got))
	if reboot {
		a.reboot()
		return fmt.Sprintf("Command language set to %s. The printer is restarting to switch modes.", got), nil
	}
	return fmt.Sprintf("Command language set to %s. Restart the printer to switch modes.", got), nil
}
