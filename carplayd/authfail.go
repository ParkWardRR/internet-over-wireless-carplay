package main

import (
	"fmt"
	"strings"
	"time"
)

// Consecutive authentication failures, and saying so out loud.
//
// A car whose CarPlay password has been rotated -- which is what re-pairing it
// does, and re-pairing was the outstanding action from the 2026-11-14 secrets
// exposure -- associates perfectly and then fails the 4-way handshake forever.
// wpa_supplicant is not subtle about it (SSID-TEMP-DISABLED reason=WRONG_KEY)
// and carplayd said nothing at all.
//
// Measured, and the reason this file exists: the F32's key went stale at
// 2026-12-15T15:51:54 and the box retried every ~7 s until 2026-12-21,
// 1,665 failures across six days, while the only outward sign was `select A`
// with no `connected A`. The owner found it by noticing the car did not work,
// which is the one detection path this box exists to replace. Worse, the retry
// loop emits ~8 lines every 7 s, which collapsed journal retention from ~13
// hours to 37 minutes -- so the evidence was destroyed faster than it accrued,
// at exactly the moment it mattered (open item 24).
//
// Two things follow, and this file does both: count the failures and name the
// cause once the count can only mean a stale key; and stop writing the same
// eight lines every seven seconds once that has been said.
const (
	// pskSuspectAfter is how many consecutive failures stop being the air and
	// start being the key. A 4-way can fail transiently -- a collision on a
	// busy channel, the head unit still booting, a half-torn-down association
	// -- but not five times running with the car sitting at -46 dBm. At a ~7 s
	// retry this names the fault inside a minute, while still letting a car
	// that is merely switching on fail a few times in peace.
	pskSuspectAfter = 5
	// pskSuspectRepeat is how often to say it again while it persists. Once
	// would be enough for someone watching; this box is not watched, and the
	// warning has to survive in whatever slice of log is still there days
	// later.
	pskSuspectRepeat = 30 * time.Minute
)

// authState is one car's run of consecutive failures since it last connected.
type authState struct {
	n        int       // consecutive failures, reset by a successful connect
	first    time.Time // when this run started, so the warning can say how long
	warnedAt time.Time // when psk_suspect was last emitted (zero = never)
}

// suspect reports whether this run is long enough to blame the key.
func (a *authState) suspect() bool { return a != nil && a.n >= pskSuspectAfter }

// authEvents are the supplicant lines a stuck 4-way repeats forever. They are
// all individually worth logging -- the first few are the diagnosis -- so they
// are NOT hunt chatter and are never rate-limited on their own. They are only
// rolled up once the car is already known to be suspect and the cause has been
// stated, i.e. once each additional copy adds nothing but volume.
//
// Deliberately not included: `sighting` and `select`, which are car-scoped and
// say where the car is, and CTRL-EVENT-SSID-REENABLED, which is the supplicant
// coming back to try again and is the heartbeat of the retry loop.
var authChatter = []string{
	"CTRL-EVENT-DISCONNECTED",
	"CTRL-EVENT-SSID-TEMP-DISABLED",
	"CTRL-EVENT-REGDOM-CHANGE",
	"WPA: 4-Way Handshake failed",
}

// wrongKeySSID returns the SSID from a WRONG_KEY disable line, and whether the
// line was one. wpa_supplicant emits two SSID-TEMP-DISABLED lines per failed
// handshake -- reason=WRONG_KEY then reason=CONN_FAILED -- so keying on
// WRONG_KEY counts each failed handshake exactly once.
func wrongKeySSID(e string) (string, bool) {
	if !strings.HasPrefix(e, "CTRL-EVENT-SSID-TEMP-DISABLED") || !strings.Contains(e, "reason=WRONG_KEY") {
		return "", false
	}
	// ssid="BMW00001 CarPlay" -- quoted, and the SSID may contain spaces, so
	// take what is between the quotes rather than splitting on whitespace.
	i := strings.Index(e, `ssid="`)
	if i < 0 {
		return "", true // a failure we can count against the link, but not a car
	}
	rest := e[i+len(`ssid="`):]
	j := strings.Index(rest, `"`)
	if j < 0 {
		return "", true
	}
	return rest[:j], true
}

// carBySSID finds the configured car advertising an SSID.
func (d *daemon) carBySSID(ssid string) *Car {
	for i := range d.cfg.Cars {
		if d.cfg.Cars[i].SSID == ssid {
			return &d.cfg.Cars[i]
		}
	}
	return nil
}

// noteAuthFail records one failed handshake and warns once the run is long
// enough to mean the key. Returns the car ID it was attributed to, if any.
func (d *daemon) noteAuthFail(ssid string) string {
	if d.authFails == nil {
		d.authFails = map[string]*authState{}
	}
	key := ssid
	id := ""
	if car := d.carBySSID(ssid); car != nil {
		key, id = car.ID, car.ID
	} else if key == "" {
		key = d.label // a failure we cannot attribute: count it against the radio
	}
	a := d.authFails[key]
	if a == nil {
		a = &authState{}
		d.authFails[key] = a
	}
	now := time.Now()
	if a.n == 0 {
		a.first = now
	}
	a.n++
	if id != "" {
		d.m.setCar(id, func(c *carMetric) { c.authFails++ })
	}
	// Warn on the crossing, then at most every pskSuspectRepeat. The message
	// names the remedy, because the log is the only place this gets said.
	if a.n >= pskSuspectAfter && (a.warnedAt.IsZero() || now.Sub(a.warnedAt) >= pskSuspectRepeat) {
		a.warnedAt = now
		who := id
		if who == "" {
			who = key
		}
		if id != "" {
			d.m.setCar(id, func(c *carMetric) { c.pskSuspect = true })
		}
		d.ev("psk_suspect", who,
			fmt.Sprintf("fails=%d", a.n),
			fmt.Sprintf("for=%s", now.Sub(a.first).Round(time.Second)),
			"the 4-way handshake keeps failing with a car in range:",
			"the stored PSK no longer matches the head unit (re-pairing CarPlay rotates it).",
			"Put the current password in secrets/carplay.env and redeploy")
		d.m.inc("psk_suspect")
	}
	return id
}

// clearAuthFail ends a car's failure run. A successful 4-way is the only thing
// that can: the key was right, whatever came before.
func (d *daemon) clearAuthFail(carID string) {
	a := d.authFails[carID]
	if a == nil || a.n == 0 {
		return
	}
	// Say so explicitly when a suspect car comes back, so the log carries the
	// recovery as well as the fault -- otherwise a fixed PSK looks like the
	// warning simply stopped, which is also what a car driving away looks like.
	if a.suspect() {
		d.ev("psk_ok", carID, fmt.Sprintf("after=%d", a.n),
			"the handshake succeeded; the key is current again")
	}
	delete(d.authFails, carID)
	if a.suspect() {
		d.m.setCar(carID, func(c *carMetric) { c.pskSuspect = false })
	}
}

// authSuspect reports whether any car on this link is in a stale-key run, which
// is what switches the repeat roll-up on.
func (d *daemon) authSuspect() bool {
	for _, a := range d.authFails {
		if a.suspect() {
			return true
		}
	}
	return false
}
