package main

import (
	"fmt"
	"math"
	"strings"
)

// Thresholds used by the battery assessment, with their sources.
//
//   - Replacement threshold 80 % of design capacity: Battery University BU-802 ("a pack should be
//     replaced when the capacity drops to 80 percent"); Apple uses 80 % @ 500 cycles.
//     Honeywell publishes no capacity-% threshold for printer packs.
//   - Retire threshold 60 %: Samsung INR18650-25R cell spec end-of-life criterion (the RP4f pack,
//     Honeywell 50180329-001, is 2S2P "SDI25R8" cells).
//   - Honeywell battery health LED (RP2f/RP4f User Guide p.42): Green 1-400, Amber 400-500,
//     Red 500-999 charge cycles.
//   - Temperatures: RPf datasheet - operating -20..55 °C, charging 0..40 °C; Li-ion general limits
//     (Battery University BU-410, 25R spec): never charge below 0 °C or above 45 °C, discharge <= 60 °C.
//   - Voltages (2S pack = 2 x cell): charge limit 4.20 +/- 0.05 V/cell -> 8.4 V (8.5 V hard);
//     end of discharge 2.5 V/cell -> 5.0 V; below 1.5 V/cell (3.0 V) do not recharge (BU-808a).
//   - Physical damage (swelling, cracks, leaks, smell, hissing, heat, smoke): remove from service
//     (OSHA SHIB 06-20-2019, NFPA).
const (
	replaceAtSOH  = 80
	retireAtSOH   = 60
	ledAmberCycle = 400
	ledRedCycle   = 500
)

type BatCheck struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Limit  string `json:"limit"`
	Status string `json:"status"` // ok | warn | fail | info
}

type BatAssessment struct {
	Safety        string     `json:"safety"`      // Safe to use | Use with caution | Stop using
	SafetyLevel   string     `json:"safetyLevel"` // ok | warn | fail
	SafetyWhy     []string   `json:"safetyWhy"`
	Replace       string     `json:"replace"`      // Not needed yet | Due | Overdue - replace now
	ReplaceLevel  string     `json:"replaceLevel"` // ok | warn | fail
	ReplaceWhy    string     `json:"replaceWhy"`
	HoneywellLED  string     `json:"honeywellLed"` // Green | Amber | Red (cycle based)
	WearPerCycle  float64    `json:"wearPerCycle"` // % capacity lost per cycle (incl. ageing)
	CyclesTo80    int        `json:"cyclesTo80"`   // -1 unknown, 0 already
	CyclesTo60    int        `json:"cyclesTo60"`
	CyclesToAmber int        `json:"cyclesToAmber"`
	CyclesToRed   int        `json:"cyclesToRed"`
	RuntimeNote   string     `json:"runtimeNote"`
	Checks        []BatCheck `json:"checks"`
	Physical      string     `json:"physical"`
}

func assessBattery(b *BatteryInfo) *BatAssessment {
	a := &BatAssessment{SafetyLevel: "ok", Safety: "Safe to use", ReplaceLevel: "ok", Replace: "Not needed yet",
		CyclesTo80: -1, CyclesTo60: -1, CyclesToAmber: -1, CyclesToRed: -1,
		Physical: "The gauge cannot see physical damage. Stop using the pack at once and keep it away from heat and flammables if it is swollen, cracked, leaking, unusually hot, smells, hisses or smokes."}
	worst := func(cur, next string) string {
		rank := map[string]int{"ok": 0, "info": 0, "warn": 1, "fail": 2}
		if rank[next] > rank[cur] {
			return next
		}
		return cur
	}
	add := func(c BatCheck) {
		a.Checks = append(a.Checks, c)
	}
	unsafe := func(why string) { a.SafetyLevel = "fail"; a.SafetyWhy = append(a.SafetyWhy, why) }
	caution := func(why string) {
		a.SafetyLevel = worst(a.SafetyLevel, "warn")
		a.SafetyWhy = append(a.SafetyWhy, why)
	}
	charging := strings.EqualFold(b.Status, "Charging") || b.CurrentmA > 50

	// ---- fault flags from the gauge
	h := strings.ToLower(strings.TrimSpace(b.Health))
	switch {
	case h == "good":
		add(BatCheck{"Gauge fault flags", "none", "no fault", "ok"})
	case h == "" || h == "unknown":
		add(BatCheck{"Gauge fault flags", "not reported by this pack", "no fault", "info"})
	case strings.Contains(h, "overheat") || h == "hot" || h == "dead" || strings.Contains(h, "over voltage") || strings.Contains(h, "over current") ||
		strings.Contains(h, "unspecified failure") || strings.Contains(h, "cell imbalance") || strings.Contains(h, "blown fuse") || strings.Contains(h, "safety timer"):
		add(BatCheck{"Gauge fault flags", b.Health, "no fault", "fail"})
		unsafe("The battery's own protection reports: " + b.Health + ".")
	default: // calibration required, warm, cool, cold, under voltage ...
		add(BatCheck{"Gauge fault flags", b.Health, "no fault", "warn"})
		caution("The battery reports: " + b.Health + ".")
	}

	// ---- temperature
	if b.TempC > -100 {
		t := b.TempC
		st, limit := "ok", "use -20 to 55 °C, charge 0 to 40 °C"
		switch {
		case t > 60 || (charging && (t > 45 || t < 0)):
			st = "fail"
			unsafe(fmt.Sprintf("Temperature %.1f °C is outside safe limits%s.", t, map[bool]string{true: " for charging", false: ""}[charging]))
		case t > 55 || t < -20 || (charging && (t > 40 || t < 0)):
			st = "warn"
			caution(fmt.Sprintf("Temperature %.1f °C is outside the printer's rated range%s.", t, map[bool]string{true: " for charging", false: ""}[charging]))
		}
		add(BatCheck{"Temperature", fmt.Sprintf("%.1f °C", t), limit, st})
	}

	// ---- voltage (2S pack)
	if b.Voltage > 0 {
		v := b.Voltage
		st := "ok"
		switch {
		case v > 8.5:
			st = "fail"
			unsafe(fmt.Sprintf("Pack voltage %.2f V is above the 8.5 V over-charge limit.", v))
		case v < 3.0:
			st = "fail"
			unsafe(fmt.Sprintf("Pack voltage %.2f V (%.2f V per cell) is deeply discharged - do not recharge this pack.", v, v/2))
		case v > 8.4 && charging:
			st = "warn"
			caution(fmt.Sprintf("Pack voltage %.2f V is at the top of the charge range.", v))
		case v < 5.0:
			st = "warn"
			caution(fmt.Sprintf("Pack voltage %.2f V is below 2.5 V per cell (over-discharged). Charge it promptly; replace it if it will not hold charge.", v))
		}
		add(BatCheck{"Voltage", fmt.Sprintf("%.2f V (%.2f V per cell)", v, v/2), "5.0 to 8.4 V", st})
	}
	if b.ChargeVmax > 0 {
		st := "ok"
		if b.ChargeVmax > 8.45 {
			st = "warn"
			caution(fmt.Sprintf("The charger target %.2f V is above 4.2 V per cell.", b.ChargeVmax))
		}
		add(BatCheck{"Charge limit (set by pack)", fmt.Sprintf("%.2f V, %d mA", b.ChargeVmax, b.ChargeImax), "<= 8.4 V", st})
	}

	// ---- capacity / state of health
	if b.HealthPct >= 0 {
		soh := b.HealthPct
		st := "ok"
		switch {
		case soh < retireAtSOH:
			st = "fail"
			caution(fmt.Sprintf("Capacity is down to %d%%. Worn packs run warmer and sag under load; retire it.", soh))
		case soh < replaceAtSOH:
			st = "warn"
		}
		val := fmt.Sprintf("%d%% (%d of %d mAh)", soh, b.FullmAh, b.DesignmAh)
		if b.ErrMargin > 0 {
			val += fmt.Sprintf(" ±%d%%", b.ErrMargin)
		}
		add(BatCheck{"Capacity vs new", val, fmt.Sprintf("replace below %d%%, retire below %d%%", replaceAtSOH, retireAtSOH), st})
		if b.ErrMargin > 10 {
			add(BatCheck{"Gauge accuracy", fmt.Sprintf("±%d%%", b.ErrMargin), "±10% or better", "warn"})
		}
	}

	// ---- cycles (Honeywell health LED)
	if b.Cycles > 0 {
		st := "ok"
		switch {
		case b.Cycles >= ledRedCycle:
			a.HoneywellLED, st = "Red", "fail"
		case b.Cycles >= ledAmberCycle:
			a.HoneywellLED, st = "Amber", "warn"
		default:
			a.HoneywellLED = "Green"
		}
		a.CyclesToAmber = int(math.Max(0, float64(ledAmberCycle-b.Cycles)))
		a.CyclesToRed = int(math.Max(0, float64(ledRedCycle-b.Cycles)))
		add(BatCheck{"Charge cycles", fmt.Sprintf("%d (Honeywell health LED: %s)", b.Cycles, a.HoneywellLED), "Green < 400, Amber 400-500, Red > 500", st})
	}

	// ---- wear projection
	if b.HealthPct >= 0 && b.Cycles > 0 {
		lost := float64(100 - b.HealthPct)
		if lost > 0 {
			a.WearPerCycle = math.Round(lost/float64(b.Cycles)*100) / 100
			left := func(target int) int {
				if b.HealthPct <= target {
					return 0
				}
				return int(float64(b.HealthPct-target) / (lost / float64(b.Cycles)))
			}
			a.CyclesTo80, a.CyclesTo60 = left(replaceAtSOH), left(retireAtSOH)
		}
	}

	// ---- age
	if b.AgeMonths >= 0 {
		st := "ok"
		if b.AgeMonths >= 48 {
			st = "warn"
		}
		add(BatCheck{"Age", fmt.Sprintf("%d yr %d mo (made %s)", b.AgeMonths/12, b.AgeMonths%12, b.MfgDate), "Li-ion ages even when unused; plan ~3-4 yr life", st})
	}

	// ---- run time at the current draw
	if b.ToEmptyMin > 0 && b.CurrentmA < 0 {
		a.RuntimeNote = fmt.Sprintf("About %s left at the present draw (%d mA).", humanMin(b.ToEmptyMin), -b.CurrentmA)
	} else if b.ToFullMin > 0 && charging {
		a.RuntimeNote = fmt.Sprintf("About %s until full.", humanMin(b.ToFullMin))
	}

	// ---- replacement verdict (capacity or Honeywell cycle indicator, whichever first)
	switch {
	case b.HealthPct >= 0 && b.HealthPct < retireAtSOH:
		a.Replace, a.ReplaceLevel = "Overdue - replace now", "fail"
		a.ReplaceWhy = fmt.Sprintf("Capacity %d%% is below the %d%% retirement level.", b.HealthPct, retireAtSOH)
	case b.Cycles >= ledRedCycle:
		a.Replace, a.ReplaceLevel = "Overdue - replace now", "fail"
		a.ReplaceWhy = fmt.Sprintf("%d cycles - past Honeywell's red (end-of-life) band of %d cycles.", b.Cycles, ledRedCycle)
	case b.HealthPct >= 0 && b.HealthPct < replaceAtSOH:
		a.Replace, a.ReplaceLevel = "Due - plan a replacement", "warn"
		a.ReplaceWhy = fmt.Sprintf("Capacity %d%% has passed the %d%% replacement threshold: expect about %d%% of the original run time.", b.HealthPct, replaceAtSOH, b.HealthPct)
	case b.Cycles >= ledAmberCycle:
		a.Replace, a.ReplaceLevel = "Due - plan a replacement", "warn"
		a.ReplaceWhy = fmt.Sprintf("%d cycles - in Honeywell's amber band (400-500 cycles).", b.Cycles)
	case b.HealthPct >= 0:
		a.ReplaceWhy = fmt.Sprintf("Capacity %d%% is above the %d%% replacement threshold.", b.HealthPct, replaceAtSOH)
	default:
		a.Replace, a.ReplaceLevel = "Unknown", "info"
		a.ReplaceWhy = "This battery does not report its capacity."
	}

	switch a.SafetyLevel {
	case "fail":
		a.Safety = "Stop using - remove from service"
	case "warn":
		a.Safety = "Use with caution"
	default:
		a.Safety = "Safe to use"
		a.SafetyWhy = append(a.SafetyWhy, "No fault flags; temperature and voltage are within limits. Lower capacity shortens run time but does not by itself make a Li-ion pack unsafe.")
	}
	return a
}

func humanMin(m int) string {
	if m >= 60 {
		return fmt.Sprintf("%d h %d min", m/60, m%60)
	}
	return fmt.Sprintf("%d min", m)
}
