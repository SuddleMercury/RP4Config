package main

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Session wraps a connection to a Honeywell Fingerprint (Printer Edge) printer.
// Fingerprint accepts BASIC-like immediate-mode statements; anything the printer
// prints to channel #9 (opened on "usb1:") comes back to us over the USB IN pipe.
type Session struct {
	mu      sync.Mutex
	port    *Port
	dev     DeviceInfo
	chanOK  bool
	logf    func(dir, text string)
	outDev  string // "usb1:" for the usb printer interface
	lastErr string
}

const (
	markBegin = "~~RP4B~~"
	markEnd   = "~~RP4E~~"
)

func NewSession(dev DeviceInfo, logf func(dir, text string)) (*Session, error) {
	p, err := openPort(dev.Path, dev.Kind == "com")
	if err != nil {
		return nil, err
	}
	// Both the USB printer-class interface and the USB virtual COM port are the printer's "usb1:" device.
	s := &Session{port: p, dev: dev, logf: logf, outDev: "usb1:"}
	return s, nil
}

func (s *Session) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.port != nil {
		if s.chanOK {
			// give the printer back its default auto-hunting I/O so network/Bluetooth printing keeps working
			s.port.Write([]byte("CLOSE #9\r\nSETSTDIO 100\r\n"))
			time.Sleep(100 * time.Millisecond)
		}
		s.port.Close()
		s.port = nil
	}
}

func (s *Session) log(dir, text string) {
	if s.logf != nil {
		s.logf(dir, text)
	}
}

// RawSend writes text exactly (escape sequences already decoded) and collects whatever comes back.
func (s *Session) RawSend(data []byte, wait time.Duration) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.port == nil {
		return "", fmt.Errorf("not connected")
	}
	if pre := s.port.Drain(); len(pre) > 0 {
		s.log("in", string(pre))
	}
	s.log("out", string(data))
	if err := s.port.Write(data); err != nil {
		return "", err
	}
	resp, _ := s.port.ReadUntil(wait, 900*time.Millisecond, nil)
	if len(resp) > 0 {
		s.log("in", string(resp))
	}
	return string(resp), nil
}

func (s *Session) ensureChannel() error {
	if s.chanOK {
		return nil
	}
	s.port.Drain()
	cmd := fmt.Sprintf("CLOSE #9\r\nOPEN \"%s\" FOR OUTPUT AS #9\r\n", s.outDev)
	if s.outDev == "usb1:" || s.outDev == "uart1:" {
		// route standard OUT (shell output from RUN, error text) to the USB port as well
		cmd += "SETSTDIO 6\r\n"
	}
	s.log("out", cmd)
	if err := s.port.Write([]byte(cmd)); err != nil {
		return err
	}
	time.Sleep(150 * time.Millisecond)
	if pre := s.port.Drain(); len(pre) > 0 {
		s.log("in", string(pre))
	}
	s.chanOK = true
	return nil
}

// Exec runs Fingerprint statements bracketed by marker prints and returns the text in between.
func (s *Session) Exec(lines []string, timeout time.Duration) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.execLocked(lines, timeout)
}

func (s *Session) execLocked(lines []string, timeout time.Duration) (string, error) {
	if s.port == nil {
		return "", fmt.Errorf("not connected")
	}
	if err := s.ensureChannel(); err != nil {
		return "", err
	}
	if pre := s.port.Drain(); len(pre) > 0 {
		s.log("in", string(pre))
	}
	var b strings.Builder
	b.WriteString("PRINT #9, \"" + markBegin + "\"\r\n")
	for _, l := range lines {
		b.WriteString(l)
		b.WriteString("\r\n")
	}
	b.WriteString("PRINT #9, \"" + markEnd + "\"\r\n")
	cmd := b.String()
	s.log("out", cmd)
	if err := s.port.Write([]byte(cmd)); err != nil {
		s.chanOK = false
		return "", err
	}
	resp, _ := s.port.ReadUntil(timeout, 0, func(d []byte) bool { return bytes.Contains(d, []byte(markEnd)) })
	s.log("in", string(resp))
	txt := string(resp)
	bi := strings.Index(txt, markBegin)
	ei := strings.Index(txt, markEnd)
	if ei < 0 {
		if len(resp) == 0 {
			s.chanOK = false
			return "", fmt.Errorf("printer did not answer (is it asleep or in another command language?)")
		}
		return "", fmt.Errorf("incomplete answer from printer: %q", txt)
	}
	if bi >= 0 && bi < ei {
		txt = txt[bi+len(markBegin) : ei]
	} else {
		txt = txt[:ei]
	}
	return strings.Trim(txt, "\r\n"), nil
}

var reErr = regexp.MustCompile(`(?i)error\s*(\d+)`)

// GetSetup reads one setup node, e.g. "Network,WLAN,SSID".
func (s *Session) GetSetup(node string) (string, error) {
	out, err := s.Exec([]string{
		"S$=\"\"",
		fmt.Sprintf("SETUP GET \"%s\",S$", fpEscape(node)),
		"PRINT #9, S$",
	}, 4*time.Second)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// GetMany reads several nodes in one round trip. Returns map node->value.
func (s *Session) GetMany(nodes []string) (map[string]string, error) {
	var lines []string
	for i, n := range nodes {
		lines = append(lines, "S$=\"\"")
		lines = append(lines, fmt.Sprintf("SETUP GET \"%s\",S$", fpEscape(n)))
		lines = append(lines, fmt.Sprintf("PRINT #9, \"@@%d=\";S$", i))
	}
	out, err := s.Exec(lines, time.Duration(2+len(nodes)/4)*time.Second)
	if err != nil {
		return nil, err
	}
	res := map[string]string{}
	for _, ln := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n") {
		if !strings.HasPrefix(ln, "@@") {
			continue
		}
		eq := strings.Index(ln, "=")
		if eq < 0 {
			continue
		}
		var idx int
		if _, err := fmt.Sscanf(ln[2:eq], "%d", &idx); err != nil || idx >= len(nodes) {
			continue
		}
		res[nodes[idx]] = strings.TrimSpace(ln[eq+1:])
	}
	return res, nil
}

// SetSetup writes one setup node value.
func (s *Session) SetSetup(node, value string) error {
	_, err := s.Exec([]string{fmt.Sprintf("SETUP \"%s\",\"%s\"", fpEscape(node), fpEscape(value))}, 5*time.Second)
	return err
}

// SetupDump returns "SETUP WRITE" output: one "path,value" line per setting.
func (s *Session) SetupDump() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.port == nil {
		return "", fmt.Errorf("not connected")
	}
	if err := s.ensureChannel(); err != nil {
		return "", err
	}
	s.port.Drain()
	cmd := fmt.Sprintf("SETUP WRITE \"%s\"\r\nPRINT #9, \"%s\"\r\n", s.outDev, markEnd)
	s.log("out", cmd)
	if err := s.port.Write([]byte(cmd)); err != nil {
		return "", err
	}
	resp, _ := s.port.ReadUntil(20*time.Second, 0, func(d []byte) bool { return bytes.Contains(d, []byte(markEnd)) })
	s.log("in", string(resp))
	txt := string(resp)
	if i := strings.Index(txt, markEnd); i >= 0 {
		txt = txt[:i]
	} else if len(resp) == 0 {
		return "", fmt.Errorf("printer did not answer")
	}
	return strings.TrimRight(txt, "\r\n"), nil
}

// fpEscape makes a string safe inside a Fingerprint string literal (quotes become CHR$(34)).
func fpEscape(v string) string {
	return strings.ReplaceAll(v, "\"", "\"+CHR$(34)+\"")
}

// SetupLine sends `SETUP "path,value"` (single comma-joined string form used by Printer Edge firmware).
func (s *Session) SetupLine(full string) error {
	_, err := s.Exec([]string{fmt.Sprintf("SETUP \"%s\"", fpEscape(full))}, 6*time.Second)
	return err
}

// SetupDumpSection dumps one top-level setup section (e.g. "Communications").
func (s *Session) SetupDumpSection(section string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.port == nil {
		return "", fmt.Errorf("not connected")
	}
	if err := s.ensureChannel(); err != nil {
		return "", err
	}
	s.port.Drain()
	cmd := fmt.Sprintf("SETUP WRITE \"%s\",\"%s\"\r\nPRINT #9, \"%s\"\r\n", fpEscape(section), s.outDev, markEnd)
	s.log("out", cmd)
	if err := s.port.Write([]byte(cmd)); err != nil {
		return "", err
	}
	resp, _ := s.port.ReadUntil(20*time.Second, 0, func(d []byte) bool { return bytes.Contains(d, []byte(markEnd)) })
	s.log("in", string(resp))
	txt := string(resp)
	if i := strings.Index(txt, markEnd); i >= 0 {
		txt = txt[:i]
	} else if len(resp) == 0 {
		return "", fmt.Errorf("printer did not answer")
	}
	return strings.TrimRight(txt, "\r\n"), nil
}

// Shell runs a command in the printer's Linux shell (via Fingerprint RUN) and returns its output.
// Output reaches us because standard OUT is pinned to usb1: (SETSTDIO 6). Only single quotes may be used.
func (s *Session) Shell(cmd string) (string, error) {
	if strings.Contains(cmd, "\"") {
		return "", fmt.Errorf("use single quotes inside shell commands")
	}
	// timeout + no stdin: a program that waits for input must never lock up the printer's interpreter
	// The printer has no `timeout` utility, so a watchdog kills the command after 10 s.
	cmd = "(" + cmd + ") </dev/null 2>&1 & P=$!; (sleep 10; kill -9 $P 2>/dev/null) & W=$!; wait $P; kill $W 2>/dev/null"
	return s.Exec([]string{fmt.Sprintf("RUN \"%s\"", cmd)}, 15*time.Second)
}

var liveCmds = []string{
	"echo @@MAC=$(cat /sys/class/net/wlan0/address); echo @@OPER=$(cat /sys/class/net/wlan0/operstate)",
	"echo @@IP=$(ip -4 -o addr show wlan0 | awk '{print $4}')",
	"echo @@GW=$(ip route | awk '/default/ {print $3}'); echo @@DNS=$(awk '/^nameserver/ {print $2}' /etc/resolv.conf)",
	"iw dev wlan0 link 2>&1 | sed 's/^/@@L /'",
}

// LiveInterface returns the live state of the wlan0 interface (link, signal, IP), or nil if unavailable.
func (s *Session) LiveInterface() map[string]string {
	var lines []string
	for _, c := range liveCmds {
		lines = append(lines, fmt.Sprintf("RUN \"%s\"", c))
	}
	out, err := s.Exec(lines, 12*time.Second)
	if err != nil || !strings.Contains(out, "@@") {
		return nil
	}
	m := map[string]string{}
	for _, ln := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n") {
		ln = strings.TrimSpace(ln)
		switch {
		case strings.HasPrefix(ln, "@@L "):
			l := strings.TrimSpace(ln[4:])
			switch {
			case strings.HasPrefix(l, "Not connected"):
				m["link"] = "Not connected"
			case strings.HasPrefix(l, "Connected to"):
				m["link"] = "Connected"
				f := strings.Fields(l)
				if len(f) >= 3 {
					m["bssid"] = f[2]
				}
			case strings.Contains(l, ":"):
				k := strings.TrimSpace(l[:strings.Index(l, ":")])
				v := strings.TrimSpace(l[strings.Index(l, ":")+1:])
				switch k {
				case "SSID":
					m["ssid"] = v
				case "freq":
					m["freq"] = v
				case "signal":
					m["signal"] = v
				case "tx bitrate":
					m["txrate"] = v
				case "rx bitrate":
					m["rxrate"] = v
				}
			}
		case strings.HasPrefix(ln, "@@"):
			if i := strings.Index(ln, "="); i > 2 {
				m[strings.ToLower(ln[2:i])] = strings.TrimSpace(ln[i+1:])
			}
		}
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

// SetupAtomic writes several settings through one temporary setup file so the printer
// applies them together.
func (s *Session) SetupAtomic(items []settingKV) error {
	lines := []string{`OPEN "tmp:RP4CFG.SYS" FOR OUTPUT AS #8`}
	for _, x := range items {
		lines = append(lines, fmt.Sprintf(`PRINT #8, "%s"`, fpEscape(x.node+","+x.val)))
	}
	lines = append(lines, "CLOSE #8", `SETUP "tmp:RP4CFG.SYS"`, `PRINT #9, "@@err=";ERR`, `KILL "tmp:RP4CFG.SYS"`)
	out, err := s.Exec(lines, 10*time.Second)
	if err != nil {
		return err
	}
	_ = out
	return nil
}

// closeQuiet closes the handle without talking to the printer, waiting for any command in progress.
func (s *Session) closeQuiet() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.port != nil {
		s.port.Close()
		s.port = nil
	}
}

// Resense wins back a printer whose Command Language is "Autosense" after something
// (label software, a Zebra/Datamax job) flipped it into an emulation. Autosense picks the
// language from each new job, so a short pause followed by plain Fingerprint lines switches
// it back - no buttons, no labels. Verified on RP4f firmware 10.20.050307.
func (s *Session) Resense(lines []string, timeout time.Duration) (string, error) {
	var lastErr error
	for i, gap := range []time.Duration{1200 * time.Millisecond} {
		time.Sleep(gap)
		s.mu.Lock()
		if s.port != nil {
			s.port.Drain()
			// a bare line end closes any half-received emulation job
			s.port.Write([]byte("\r\n"))
			s.chanOK = false // re-open #9 as part of the new Fingerprint job
		}
		s.mu.Unlock()
		time.Sleep(300 * time.Millisecond)
		out, err := s.Exec(lines, timeout)
		if err == nil {
			if s.log != nil {
				s.log("info", fmt.Sprintf("Printer switched back to Fingerprint/Direct Protocol (Autosense) on attempt %d", i+1))
			}
			return out, nil
		}
		lastErr = err
	}
	return "", lastErr
}

// ZebraStatus reads the ZPL host status (~HS) from a printer that is locked in ZSim.
// It does not print anything.
type ZebraStatus struct {
	OK         bool   `json:"ok"`
	PaperOut   bool   `json:"paperOut"`
	Paused     bool   `json:"paused"`
	HeadOpen   bool   `json:"headOpen"`
	BufferFull bool   `json:"bufferFull"`
	UnderTemp  bool   `json:"underTemp"`
	OverTemp   bool   `json:"overTemp"`
	LabelLen   string `json:"labelLen"`
	InBuffer   string `json:"inBuffer"`
	Waiting    bool   `json:"waiting"`
	Raw        string `json:"raw"`
}

func (s *Session) ZebraStatus() ZebraStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	var z ZebraStatus
	if s.port == nil {
		return z
	}
	s.port.Drain()
	s.log("out", "~HS")
	if err := s.port.Write([]byte("~HS\r\n")); err != nil {
		return z
	}
	resp, _ := s.port.ReadUntil(3*time.Second, 600*time.Millisecond, func(d []byte) bool { return bytes.Count(d, []byte{3}) >= 3 })
	if len(resp) > 0 {
		s.log("in", string(resp))
	}
	z.Raw = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == 2 || r == 3 {
			return ' '
		}
		return r
	}, string(resp)))
	var lines []string
	for _, part := range strings.Split(string(resp), "\x03") {
		part = strings.Trim(part, "\x02\r\n ")
		if part != "" {
			lines = append(lines, part)
		}
	}
	if len(lines) < 2 {
		return z
	}
	f1 := strings.Split(lines[0], ",")
	f2 := strings.Split(lines[1], ",")
	flag := func(f []string, i int) bool { return i < len(f) && strings.TrimSpace(f[i]) == "1" }
	val := func(f []string, i int) string {
		if i < len(f) {
			return strings.TrimSpace(f[i])
		}
		return ""
	}
	// line 1: aaa,b(paper out),c(pause),dddd(label length),eee(formats in buffer),f(buffer full),
	//         g(diag),h(partial),iii,j(corrupt RAM),k(under temp),l(over temp)
	// line 2: mmm,n,o(head up),p(ribbon out),q(thermal transfer),r(print mode),s,t(label waiting),...
	z.OK = len(f1) >= 6
	z.PaperOut, z.Paused, z.LabelLen, z.InBuffer, z.BufferFull = flag(f1, 1), flag(f1, 2), val(f1, 3), val(f1, 4), flag(f1, 5)
	z.UnderTemp, z.OverTemp = flag(f1, 10), flag(f1, 11)
	z.HeadOpen, z.Waiting = flag(f2, 2), flag(f2, 7)
	return z
}

// DetectOtherLanguage checks whether a silent printer is running an emulation (ZSim/DSim).
func (s *Session) DetectOtherLanguage() (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.port == nil {
		return "", ""
	}
	try := func(cmd string) string {
		s.port.Drain()
		s.log("out", cmd)
		if err := s.port.Write([]byte(cmd)); err != nil {
			return ""
		}
		resp, _ := s.port.ReadUntil(2500*time.Millisecond, 500*time.Millisecond, nil)
		if len(resp) > 0 {
			s.log("in", string(resp))
		}
		return strings.Trim(string(resp), "\x02\x03\r\n ")
	}
	// A Fingerprint printer that is merely slow sends its late answer (our markers and
	// "@@name=value" lines) or a Fingerprint error message. That is NOT an emulation.
	isFP := func(r string) bool {
		l := strings.ToLower(r)
		return strings.Contains(r, markBegin) || strings.Contains(r, markEnd) || strings.Contains(r, "@@") ||
			strings.Contains(l, "error") || strings.Contains(l, "ok\r") || strings.Contains(l, "unknown statement") ||
			strings.Contains(l, "direct protocol") || strings.Contains(l, "fingerprint")
	}
	// The probes end with CR LF so that, if the printer IS in Fingerprint, the probe is a
	// complete (harmless, rejected) line and does not get glued onto our next command.
	if r := try("~HI\r\n"); r != "" {
		if isFP(r) {
			return "FPLATE", r
		}
		return "ZSim", r // Zebra ZPL emulation answers ~HI with model,firmware,dpmm,memory
	}
	if r := try("\x01A\r\n"); r != "" {
		if isFP(r) {
			return "FPLATE", r
		}
		return "DSim", r // Datamax DPL emulation answers the SOH-A status request
	}
	return "", ""
}
