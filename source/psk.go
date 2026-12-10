package main

import (
	"fmt"
	"regexp"
	"strings"
)

type PSKResult struct {
	Found    bool   `json:"found"`
	SSID     string `json:"ssid"`
	Password string `json:"password"`
	IsHexKey bool   `json:"isHexKey"` // 64 hex digits: the derived key, usable as-is on other printers
	Source   string `json:"source"`
	Note     string `json:"note"`
}

var reHex64 = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// revealPSK looks for the Wi-Fi password the printer's wpa_supplicant uses. The setup tree always
// masks it, but the supplicant's configuration may be readable for the itadmin account.
func (a *App) revealPSK() (*PSKResult, error) {
	s, err := a.session()
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	u, p := a.loginUser, a.loginPass
	a.mu.Unlock()
	if u == "" {
		u, p = "itadmin", "pass"
	}
	a.login(u, p)
	ssid, _ := s.GetSetup(wlanRoot + ",General,Network Name (SSID)")
	res := &PSKResult{SSID: ssid}
	out, err := s.Shell("for f in $(ls /etc/wpa_supplicant*.conf /etc/wpa_supplicant/*.conf /var/run/wpa_supplicant*.conf /run/wpa_supplicant*.conf /tmp/*wpa*.conf 2>/dev/null; find / -xdev -name '*wpa*.conf' -type f 2>/dev/null) ; do echo @@F=$f; grep -E 'ssid=|psk=|sae_password=' $f 2>&1; done | head -80")
	if err != nil {
		return nil, err
	}
	a.Log("info", "Searched the printer for the stored Wi-Fi password")
	var file, curSSID string
	type cand struct{ ssid, psk, file string }
	var cands []cand
	for _, ln := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n") {
		ln = strings.TrimSpace(ln)
		switch {
		case strings.HasPrefix(ln, "@@F="):
			file, curSSID = strings.TrimPrefix(ln, "@@F="), ""
		case strings.HasPrefix(ln, "ssid="):
			curSSID = strings.Trim(strings.TrimPrefix(ln, "ssid="), `"`)
		case strings.HasPrefix(ln, "psk=") || strings.HasPrefix(ln, "sae_password="):
			cands = append(cands, cand{curSSID, ln[strings.Index(ln, "=")+1:], file})
		case strings.Contains(strings.ToLower(ln), "permission denied") && res.Note == "":
			res.Note = "The printer's Wi-Fi configuration file exists but is protected from the itadmin account."
		}
	}
	pick := -1
	for i, c := range cands {
		if c.ssid == ssid {
			pick = i
			break
		}
	}
	if pick < 0 && len(cands) > 0 {
		pick = 0
	}
	if pick < 0 {
		if res.Note == "" {
			res.Note = "The printer does not expose its stored Wi-Fi password (it only ever reports it as ****)."
		}
		return res, nil
	}
	c := cands[pick]
	v := c.psk
	quoted := strings.HasPrefix(v, `"`) && strings.HasSuffix(v, `"`) && len(v) >= 2
	v = strings.Trim(v, `"`)
	res.Found, res.Password, res.Source = true, v, c.file
	if c.ssid != "" {
		res.SSID = c.ssid
	}
	if !quoted && reHex64.MatchString(v) {
		res.IsHexKey = true
		res.Note = fmt.Sprintf("The printer stores the password as its 64-digit encryption key, not the original words. The key works exactly like the password: enter it as the Wi-Fi password on another printer and it will join %q.", res.SSID)
	}
	return res, nil
}
