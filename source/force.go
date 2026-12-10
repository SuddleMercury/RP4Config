package main

import (
	"fmt"
	"strings"
	"time"
)

// Force connect: keeps trying every route to the printer until it answers, the user
// stops it, or the time runs out. Used by the "Force connect" button and automatically
// when a printer does not connect or stops answering.
//
// Each round:
//  1. re-scan USB (the printer gets a new device path after sleep, restart or replug),
//  2. open the USB printer channel, then the USB virtual COM port,
//  3. clear anything stuck (half-sent job, running program) and ask in Fingerprint,
//  4. if silent, nudge Autosense back to Fingerprint,
//  5. if still silent, check for Zebra/Datamax mode (a printer LOCKED to an emulation
//     cannot be forced over USB - the app then reads Zebra status instead and stops).

type ForceStep struct {
	T     string `json:"t"`
	Round int    `json:"round"`
	Msg   string `json:"msg"`
	Level string `json:"level"` // info, warn, ok, err
}

var idLines = []string{
	`PRINT #9, "@@fw=";VERSION$(0)`,
	`PRINT #9, "@@fam=";VERSION$(1)`,
	`PRINT #9, "@@cpu=";VERSION$(2)`,
}

func (a *App) forceStop() {
	a.mu.Lock()
	a.forceCancel = true
	a.mu.Unlock()
}

func (a *App) forceConnect(seconds int) (*ConnectInfo, error) {
	a.mu.Lock()
	if a.forcing {
		a.mu.Unlock()
		return nil, fmt.Errorf("force connect is already running")
	}
	a.forcing, a.forceCancel = true, false
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.forcing = false
		a.mu.Unlock()
		if a.emit != nil {
			a.emit("forceDone", true)
		}
	}()
	if seconds <= 0 {
		seconds = 120
	}
	round := 0
	step := func(level, msg string) {
		dir := "info"
		if level == "err" || level == "warn" {
			dir = "err"
		}
		a.Log(dir, "Force connect: "+msg)
		if a.emit != nil {
			a.emit("force", ForceStep{T: time.Now().Format("15:04:05"), Round: round, Msg: msg, Level: level})
		}
	}
	cancelled := func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.forceCancel
	}

	a.disconnect()
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	step("info", fmt.Sprintf("Starting. Trying every way in for up to %d seconds.", seconds))
	var lastBlocked bool
	for time.Now().Before(deadline) {
		if cancelled() {
			step("warn", "Stopped.")
			return nil, fmt.Errorf("force connect stopped")
		}
		round++
		var devs []DeviceInfo
		for _, d := range Discover() {
			if d.Honeywel || d.Kind == "com" {
				devs = append(devs, d)
			}
		}
		// printer channel first, then the virtual COM port
		ordered := []DeviceInfo{}
		for _, k := range []string{"usbprint", "com"} {
			for _, d := range devs {
				if d.Kind == k {
					ordered = append(ordered, d)
				}
			}
		}
		if len(ordered) == 0 {
			step("warn", "The printer is not visible on USB. Check the cable, switch the printer on, or press its power button once to wake it. Waiting…")
			sleepOrCancel(3*time.Second, cancelled)
			continue
		}
		for _, d := range ordered {
			if cancelled() {
				break
			}
			via := map[string]string{"usbprint": "USB printer channel", "com": "USB virtual COM port"}[d.Kind]
			step("info", fmt.Sprintf("Round %d: opening the %s (%s)", round, via, d.Name))
			s, err := NewSession(d, a.Log)
			if err != nil {
				msg := err.Error()
				if strings.Contains(strings.ToLower(msg), "denied") || strings.Contains(strings.ToLower(msg), "in use") {
					msg += " - another program (a second copy of this app, PrintSet, a label program or a terminal) is holding the port. Close it."
				}
				step("warn", "Could not open it: "+msg)
				continue
			}
			if round > 1 {
				s.Unstick()
			}
			out, err := s.Exec(idLines, 4*time.Second)
			if err != nil && isWriteBlocked(err) {
				lastBlocked = true
				step("warn", "The printer is not taking data (write timeout). It is busy or stopped on an error - usually the red light: labels not found, cover open or paused. Fix the red light, or press Media once.")
				s.closeQuiet()
				continue
			}
			if err != nil {
				step("info", "No answer in Fingerprint - nudging Autosense back to Fingerprint")
				out, err = s.Resense(idLines, 4*time.Second)
			}
			if err != nil && d.Kind == "usbprint" {
				mode, id, o, ferr := a.whyNoAnswer(s, idLines)
				switch {
				case ferr == nil:
					out, err = o, nil
				case mode == "FPLATE":
					step("warn", "The printer IS in Fingerprint but answers very slowly - it is busy, usually with a media error (red light). Keeping this connection.")
					return a.adopt(s, d, "", "", "slow")
				case mode != "":
					z := s.ZebraStatus()
					step("err", fmt.Sprintf("The printer answers only in %s: its Command Language is LOCKED to %s. Nothing can switch that over USB (tested) - use the Media-button steps once, then pick Autosense. Showing Zebra-mode status meanwhile.", mode, mode))
					info, _ := a.adopt(s, d, mode, id, "")
					info.Zebra = &z
					return info, nil
				}
			}
			if err == nil {
				info, _ := a.adopt(s, d, "", "", "")
				kv := parseAt(out)
				info.Firmware, info.Family, info.Board = kv["fw"], kv["fam"], kv["cpu"]
				info.ActiveLang, info.FwVersion = splitFirmware(info.Firmware)
				info.Answered = true
				step("ok", fmt.Sprintf("Connected through the %s on round %d. Firmware %s.", via, round, info.Firmware))
				return info, nil
			}
			step("info", "No answer on the "+via+".")
			s.closeQuiet()
		}
		if round == 3 && !lastBlocked {
			step("warn", "Still nothing. If the printer's screen/lights are off it may be asleep: press the power button once (do not hold it).")
		}
		sleepOrCancel(2*time.Second, cancelled)
	}
	step("err", "Gave up. The printer never answered. Check: printer switched on and awake, USB cable firmly in (try another port), red light cleared. Then press Force connect again.")
	return nil, fmt.Errorf("the printer did not answer on any USB route")
}

// adopt makes s the app's live session.
func (a *App) adopt(s *Session, d DeviceInfo, mode, id, note string) (*ConnectInfo, error) {
	a.mu.Lock()
	old := a.sess
	a.sess = s
	dd := d
	a.lastDev = &dd
	a.emuMode, a.emuID = mode, id
	a.lastDetect = time.Now()
	a.mu.Unlock()
	if old != nil && old != s {
		go old.closeQuiet()
	}
	info := &ConnectInfo{Device: d, Mode: mode, ModeID: id}
	if note == "slow" {
		info.Note = "The printer is answering slowly. If its red light is on, it is usually busy with a media problem - see Diagnostics."
	}
	return info, nil
}

func isWriteBlocked(err error) bool {
	l := strings.ToLower(err.Error())
	return strings.Contains(l, "write") && (strings.Contains(l, "timeout") || strings.Contains(l, "time out"))
}

func sleepOrCancel(d time.Duration, cancelled func() bool) {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if cancelled() {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// Unstick clears whatever the printer may be stuck in before we talk to it:
// a half-received job (a line end finishes it) or a running Fingerprint program
// (Ctrl-C is Fingerprint's default break character from the host).
func (s *Session) Unstick() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.port == nil {
		return
	}
	s.port.Drain()
	s.log("out", "<Ctrl-C> <CR><LF>")
	s.port.Write([]byte("\x03\r\n\r\n"))
	time.Sleep(400 * time.Millisecond)
	if pre := s.port.Drain(); len(pre) > 0 {
		s.log("in", string(pre))
	}
	s.chanOK = false
}
