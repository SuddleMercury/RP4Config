package main

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	guidUSBPrint = windows.GUID{Data1: 0x28d78fad, Data2: 0x5a12, Data3: 0x11d1, Data4: [8]byte{0xae, 0x5b, 0x00, 0x00, 0xf8, 0x03, 0xa8, 0xc2}}
	guidComPort  = windows.GUID{Data1: 0x86e0d1e0, Data2: 0x8089, Data3: 0x11d0, Data4: [8]byte{0x9c, 0xe4, 0x08, 0x00, 0x3e, 0x30, 0x1f, 0x73}}
)

const ioctlUsbprintGet1284ID = 0x220034

// DeviceInfo describes a candidate printer connection.
type DeviceInfo struct {
	Path     string `json:"path"`
	Kind     string `json:"kind"` // "usbprint" or "com"
	Name     string `json:"name"`
	Model    string `json:"model"`
	Mfg      string `json:"mfg"`
	Langs    string `json:"langs"`
	Serial   string `json:"serial"`
	Honeywel bool   `json:"honeywell"`
	ID1284   string `json:"id1284"`
}

func interfaceList(g windows.GUID) []string {
	list, err := windows.CM_Get_Device_Interface_List("", &g, windows.CM_GET_DEVICE_INTERFACE_LIST_PRESENT)
	if err != nil {
		return nil
	}
	var out []string
	for _, s := range list {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

// serialFromPath pulls the USB serial number out of the composite parent if we can find it.
func usbSerialFor(vidpid string) string {
	ds, err := windows.SetupDiGetClassDevsEx(nil, "USB", 0, windows.DIGCF_ALLCLASSES|windows.DIGCF_PRESENT, 0, "")
	if err != nil {
		return ""
	}
	defer windows.SetupDiDestroyDeviceInfoList(ds)
	for i := 0; ; i++ {
		d, err := windows.SetupDiEnumDeviceInfo(ds, i)
		if err != nil {
			break
		}
		id, _ := ds.DeviceInstanceID(d)
		u := strings.ToUpper(id)
		if strings.Contains(u, vidpid) && !strings.Contains(u, "&MI_") {
			parts := strings.Split(id, `\`)
			if len(parts) == 3 && !strings.Contains(parts[2], "&") {
				return parts[2]
			}
		}
	}
	return ""
}

func parse1284(id string) map[string]string {
	m := map[string]string{}
	for _, kv := range strings.Split(id, ";") {
		kv = strings.TrimSpace(kv)
		if i := strings.Index(kv, ":"); i > 0 {
			m[strings.ToUpper(strings.TrimSpace(kv[:i]))] = strings.TrimSpace(kv[i+1:])
		}
	}
	return m
}

// Discover lists USB printer-class interfaces (preferred) and Honeywell virtual COM ports.
func Discover() []DeviceInfo {
	var out []DeviceInfo
	for _, p := range interfaceList(guidUSBPrint) {
		di := DeviceInfo{Path: p, Kind: "usbprint", Name: "USB printer"}
		if c, err := openPort(p, false); err == nil {
			if id, err := c.get1284(); err == nil {
				di.ID1284 = id
				m := parse1284(id)
				di.Mfg = m["MFG"]
				if m["MANUFACTURER"] != "" {
					di.Mfg = m["MANUFACTURER"]
				}
				di.Model = m["MDL"]
				if m["MODEL"] != "" {
					di.Model = m["MODEL"]
				}
				di.Langs = m["CMD"]
				if m["COMMAND SET"] != "" {
					di.Langs = m["COMMAND SET"]
				}
				if m["DES"] != "" {
					di.Name = m["DES"]
				}
			}
			c.Close()
		}
		up := strings.ToUpper(p)
		if strings.Contains(up, "VID_0C2E") || strings.Contains(strings.ToLower(di.Mfg), "honeywell") || strings.Contains(strings.ToLower(di.Mfg), "intermec") {
			di.Honeywel = true
		}
		if i := strings.Index(up, "VID_"); i >= 0 && len(up) >= i+17 {
			di.Serial = usbSerialFor(up[i : i+17])
		}
		out = append(out, di)
	}
	for _, p := range interfaceList(guidComPort) {
		up := strings.ToUpper(p)
		if !strings.Contains(up, "VID_0C2E") {
			continue
		}
		out = append(out, DeviceInfo{Path: p, Kind: "com", Name: "Honeywell USB virtual COM port", Honeywel: true})
	}
	return out
}

// Port is an open, overlapped handle to the printer.
type Port struct {
	h    windows.Handle
	mu   sync.Mutex
	kind string
}

func openPort(path string, isCom bool) (*Port, error) {
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p16, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		return nil, err
	}
	pt := &Port{h: h, kind: "usbprint"}
	if isCom {
		pt.kind = "com"
		var dcb windows.DCB
		dcb.DCBlength = uint32(unsafe.Sizeof(dcb))
		windows.GetCommState(h, &dcb)
		dcb.BaudRate = 115200
		dcb.ByteSize = 8
		dcb.Parity = 0
		dcb.StopBits = 0
		dcb.Flags = 1 | (1 << 4)
		windows.SetCommState(h, &dcb)
		to := windows.CommTimeouts{ReadIntervalTimeout: 50, ReadTotalTimeoutConstant: 300, WriteTotalTimeoutConstant: 3000}
		windows.SetCommTimeouts(h, &to)
	}
	return pt, nil
}

func (p *Port) Close() {
	if p.h != 0 {
		windows.CloseHandle(p.h)
		p.h = 0
	}
}

var errTimeout = errors.New("timeout")

func (p *Port) io(write bool, buf []byte, timeout time.Duration) (int, error) {
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(ev)
	ov := &windows.Overlapped{HEvent: ev}
	var n uint32
	if write {
		err = windows.WriteFile(p.h, buf, &n, ov)
	} else {
		err = windows.ReadFile(p.h, buf, &n, ov)
	}
	if err != nil && err != windows.ERROR_IO_PENDING {
		return int(n), err
	}
	r, _ := windows.WaitForSingleObject(ev, uint32(timeout.Milliseconds()))
	if r == uint32(windows.WAIT_TIMEOUT) {
		windows.CancelIoEx(p.h, ov)
		windows.GetOverlappedResult(p.h, ov, &n, true)
		if n > 0 {
			return int(n), nil
		}
		return 0, errTimeout
	}
	err = windows.GetOverlappedResult(p.h, ov, &n, true)
	return int(n), err
}

func (p *Port) get1284() (string, error) {
	buf := make([]byte, 1024)
	ev, _ := windows.CreateEvent(nil, 1, 0, nil)
	defer windows.CloseHandle(ev)
	ov := &windows.Overlapped{HEvent: ev}
	var n uint32
	err := windows.DeviceIoControl(p.h, ioctlUsbprintGet1284ID, nil, 0, &buf[0], uint32(len(buf)), &n, ov)
	if err == windows.ERROR_IO_PENDING {
		err = windows.GetOverlappedResult(p.h, ov, &n, true)
	}
	if err != nil {
		return "", err
	}
	if n > 2 {
		return string(buf[2:n]), nil // first two bytes are big-endian length
	}
	return "", fmt.Errorf("empty 1284 id")
}

func (p *Port) Write(b []byte) error {
	for len(b) > 0 {
		n, err := p.io(true, b, 5*time.Second)
		if err != nil {
			return fmt.Errorf("write failed: %w", err)
		}
		b = b[n:]
	}
	return nil
}

// ReadUntil reads until `stop` returns true for the accumulated data, the line goes idle
// for `idle` after data started arriving, or `total` elapses.
func (p *Port) ReadUntil(total, idle time.Duration, stop func([]byte) bool) ([]byte, error) {
	var out []byte
	deadline := time.Now().Add(total)
	buf := make([]byte, 8192)
	var lastData time.Time
	for time.Now().Before(deadline) {
		slice := 250 * time.Millisecond
		n, err := p.io(false, buf, slice)
		if n > 0 {
			out = append(out, buf[:n]...)
			lastData = time.Now()
			if stop != nil && stop(out) {
				return out, nil
			}
			continue
		}
		if err != nil && err != errTimeout {
			if len(out) > 0 {
				return out, nil
			}
			// usbprint returns errors on read when nothing is pending on some stacks; back off
			time.Sleep(60 * time.Millisecond)
		}
		if idle > 0 && !lastData.IsZero() && time.Since(lastData) >= idle {
			return out, nil
		}
	}
	return out, nil
}

// Drain discards any pending input.
func (p *Port) Drain() []byte {
	b, _ := p.ReadUntil(350*time.Millisecond, 150*time.Millisecond, nil)
	return b
}
