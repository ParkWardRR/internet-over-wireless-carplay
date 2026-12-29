package main

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type daemon struct {
	cfg          Config
	nl           netOps   // kernel interface; nil means the real rtnetlink
	cmd          *wpaConn // requests
	evc          *wpaConn // attached for events
	events       chan string
	held         map[string]bool
	serving      *Car
	ra           *raSender
	below        time.Time
	lastSig      int
	missedPings  int
	m            *metrics
	label        string // which radio this link is, for link-scoped events
	servingSince time.Time
	lastPhone    time.Time
	lastArbScan  time.Time
	firstSeen    map[string]time.Time
	lastSurvey   map[string]time.Time // last sighting/signal logged per car (survey)
	samples      []sample             // signal polls of the served car, last 25 s
	belowTrend   time.Time
	failSamples  []failSample         // tx_failed readings, last failWindow
	failPerSec   int                  // its rise per second across that window
	belowFail    time.Time            // since when failPerSec has been at or over the car's fail_rate
	relaxed      map[string]int       // rejoin threshold after a trend leave: near the parked level
	leftAt       map[string]time.Time // when each car was last left, for the rejoin hold-off
	huntTick     int
	phones       int
	out          *evWriter
	up           health        // upstream reachability (route withdrawn while down)
	healthC      chan upstream // results of background checks
	checking     bool
	lastCheck    time.Time
	blocked      []netip.Prefix // what the firewall currently keeps phones from
	prof         *profiles      // learned per-car thresholds (shared)
	serve        *serveState    // which radio serves which channel (shared)
	rateKbit     int            // shaper rate in force on this link (auto mode)
	lastShape    shapeStats     // previous shaper counters, for the demand signal
	savedProf    time.Time
	scans        scanWatch // empty-scan counter behind the radio stall watchdog
	// Whether iOS has validated this car network for internet use, which a
	// phone holding our prefix does NOT imply. See checkValidated.
	phoneSince  time.Time
	validated   bool
	warnedUnval bool
	probeBase   int64 // probe counter when this session began; -1 = not taken yet
	// counters reads the firewall's named counters. A field so the validation
	// logic can be tested without nftables; nil means shell out to nft.
	counters func() map[string]nftCounter
	// Debug-log rate limiting for the once-a-second hunt chatter: the set of
	// BSSIDs last logged, and per-event-prefix last-logged time and suppressed
	// count. Only ever read and written from this link's own goroutine.
	lastScanKey string
	lastScanLog time.Time
	scanSame    int
	wpaLast     map[string]time.Time
	wpaSame     map[string]int
	// Consecutive 4-way handshake failures per car since it last connected, so
	// a rotated CarPlay password is named rather than retried in silence. See
	// authfail.go.
	authFails map[string]*authState
	servingMu sync.Mutex // guards `serving` against the box-wide upstream poller
	owner     bool       // this link maintains the shared firewall, NAT and learned state
	fw        Config     // the whole configuration, for rules that must cover every car
}

// ev prints "EV <boottime> carplayd_<name> ..." (the harness's format) and
// appends it to the events file, each line prefixed with the wall clock.
//
// The boottime alone cannot be lined up against the in-car recorder, which
// stamps wall clock (docs/recon-box.md): correlating the two meant knowing the
// box's boot instant. Both now carry the same RFC 3339 field.
func (d *daemon) ev(name string, args ...string) {
	l := fmt.Sprintf("%s EV %.3f carplayd_%s %s",
		time.Now().Format("2006-01-02T15:04:05.000Z07:00"), boottime(), name, strings.Join(args, " "))
	d.out.write(strings.TrimSpace(l))
}

// linkEv is for events that belong to a radio rather than a car. With one
// radio per car, "wpa_restart" or a raw supplicant line is ambiguous unless it
// says which link it came from; car-scoped events already carry the car ID.
func (d *daemon) linkEv(name string, args ...string) {
	d.ev(name, append([]string{d.label}, args...)...)
}

// evWriter serialises event lines across links. Several daemons share one file
// and one stdout, and without a single lock their lines interleave mid-string
// and the log stops being parseable.
type evWriter struct {
	mu sync.Mutex
	f  *os.File
}

func (w *evWriter) write(line string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	fmt.Println(line)
	if w.f != nil {
		w.f.WriteString(line + "\n")
	}
}

// dbg logs only with `debug = on`: the high-volume per-tick detail.
func (d *daemon) dbg(name string, args ...string) {
	if !d.cfg.Debug {
		return
	}
	d.ev("dbg_"+name, args...)
}

// logWPA records every control event wpa_supplicant sends. Only four prefixes
// drive carplayd's state machine and the rest used to be dropped silently,
// which hid exactly the ones a failed departure turns on: ASSOC-REJECT and
// AUTH-REJECT with their status codes, BEACON-LOSS, and the roam/auth timeouts.
// The two that fire every hunt tick stay behind `debug`.
// huntChatter is the supplicant events that fire once per hunt tick whether or
// not anything has happened, and scanRepeat is how often one is allowed through
// while it keeps repeating. 30 s keeps a visible heartbeat in the debug log at
// 1% of the volume.
//
// The last three are a function of the neighbourhood, not of our cars, and were
// missing from this list until 2026-12-15. Measured on the box that day, across
// every retained event log: of 135,904 lines, BSS-ADDED was 55,857, BSS-REMOVED
// 55,850 and WPS-AP-AVAILABLE 23,631 -- 99.58% of the log -- against 359
// BEACON-LOSS and 50 each of CONNECTED and DISCONNECTED. A garage with ~20
// visible APs sitting at the edge of detection churns the supplicant's BSS
// table on every scan tick, and each add and drop was a line. Because they fall
// through to linkEv rather than dbg they were written with `debug = off` too,
// so the box's whole steady state was neighbours appearing and disappearing.
//
// Rate limiting is the only lever: the churn is manufactured on purpose. See
// wpaConfig, which sets bss_expiration_age=10 and bss_expiration_scan_count=1
// so one missed scan forgets an AP -- without which a car that has driven off
// stays in SCAN_RESULTS for minutes and gets re-selected. Every neighbour at
// the edge of detection therefore drops and returns continuously, by design,
// and the expiry cannot be relaxed to quieten the log without breaking the
// departure detection it exists for.
//
// They are safe to demote because they carry a BSSID and no SSID, and so say
// nothing about whether a car is present that onScanResults does not already
// say better: `seen`, `sighting` and `gone` are car-scoped, carry freq, signal
// and BSSID, and are logged unconditionally. What the flood actually cost was
// the rest of the log -- 15 rotated files held one week, which destroyed the
// before/after record the cochannel_backoff experiment was set up to produce.
var huntChatter = []string{
	"CTRL-EVENT-SCAN-RESULTS",
	"CTRL-EVENT-SCAN-STARTED",
	"CTRL-EVENT-NETWORK-NOT-FOUND",
	"CTRL-EVENT-BSS-ADDED",
	"CTRL-EVENT-BSS-REMOVED",
	"WPS-AP-AVAILABLE",
}

const scanRepeat = 30 * time.Second

func (d *daemon) logWPA(e string) {
	e = strings.TrimSpace(e)
	if e == "" {
		return
	}
	// These fire on every hunt tick, once a second: NETWORK-NOT-FOUND alone was
	// 90% of a drive's log volume, and the three BSS/WPS events were 99.58% of
	// the box's. Even demoted to debug they are several lines a second for as
	// long as both cars are switched off, which is most of the box's life, so
	// they repeat on a timer and carry the count of what was suppressed. Any
	// event that is not hunt chatter is a thing that actually happened to our
	// link -- ASSOC-REJECT, BEACON-LOSS, the auth timeouts -- and is never
	// rate-limited.
	for _, p := range huntChatter {
		if strings.HasPrefix(e, p) {
			if d.wpaLast == nil { // a daemon built without buildLinks, i.e. a test
				d.wpaLast, d.wpaSame = map[string]time.Time{}, map[string]int{}
			}
			n := d.wpaSame[p] + 1
			if now := time.Now(); now.Sub(d.wpaLast[p]) >= scanRepeat {
				if n > 1 {
					d.dbg("wpa", d.label, e, fmt.Sprintf("x%d_since_last", n))
				} else {
					d.dbg("wpa", d.label, e)
				}
				d.wpaLast[p], d.wpaSame[p] = now, 0
			} else {
				d.wpaSame[p] = n
			}
			return
		}
	}
	// A failed 4-way is counted before it is logged, so the very line that
	// crosses the threshold is already accompanied by the diagnosis.
	if ssid, ok := wrongKeySSID(e); ok {
		d.noteAuthFail(ssid)
	}
	// Once the key has been blamed, the retry loop's own lines are pure volume
	// -- ~8 every 7 s, which is what cut journal retention to 37 minutes while
	// the F32 was failing. Roll them up on the same timer as hunt chatter. The
	// first authFailingAfter failures are always written in full, so the start
	// of the fault is never rate-limited away.
	if d.authSuspect() {
		for _, p := range authChatter {
			if strings.HasPrefix(e, p) {
				if d.wpaLast == nil {
					d.wpaLast, d.wpaSame = map[string]time.Time{}, map[string]int{}
				}
				n := d.wpaSame[p] + 1
				if now := time.Now(); now.Sub(d.wpaLast[p]) >= scanRepeat {
					if n > 1 {
						d.linkEv("wpa", e, fmt.Sprintf("x%d_since_last", n))
					} else {
						d.linkEv("wpa", e)
					}
					d.wpaLast[p], d.wpaSame[p] = now, 0
				} else {
					d.wpaSame[p] = n
				}
				return
			}
		}
	}
	d.linkEv("wpa", e)
}

func run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func writeSysctl(path, v string) error { return os.WriteFile(path, []byte(v), 0o644) }

// ensureSysctl writes a sysctl and reads it back, because a write that appears
// to succeed is not proof the value took: /proc can be read-only under a
// restrictive container or hardened unit, and the failure is otherwise silent.
// The read-back is what turns "we set it" into "it is set".
func ensureSysctl(path, want string) error {
	if err := writeSysctl(path, want); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("%s: wrote %s but could not read it back: %w", path, want, err)
	}
	if strings.TrimSpace(string(got)) != want {
		return fmt.Errorf("%s: wrote %s but it reads %s", path, want, strings.TrimSpace(string(got)))
	}
	return nil
}

// setupSTA creates this link's STA netdev on its phy and tunes it. Separate
// from setup so a stalled radio can have its interface rebuilt without
// touching NAT, the firewall or the other links.
func (d *daemon) setupSTA() error {
	c := d.cfg
	if _, err := net.InterfaceByName(c.STA); err != nil {
		if err := run("iw", "phy", c.Phy, "interface", "add", c.STA, "type", "managed"); err != nil {
			return err
		}
	}
	// Before the link comes up: no DAD (the link-local is usable at once, so
	// the first RA isn't held back), and never learn routes from car networks.
	for k, v := range map[string]string{"accept_dad": "0", "accept_ra": "0", "autoconf": "0"} {
		if err := writeSysctl(fmt.Sprintf("/proc/sys/net/ipv6/conf/%s/%s", c.STA, k), v); err != nil {
			return err
		}
	}
	if err := d.net().LinkUp(c.STA); err != nil {
		return err
	}
	run("iw", "dev", c.STA, "set", "power_save", "off") // best effort; not all drivers allow it
	return nil
}

// setup creates our STA, tunes it, sets up NAT66 if asked, and starts a
// private wpa_supplicant.
func (d *daemon) setup() error {
	if err := d.setupSTA(); err != nil {
		return err
	}
	c := d.cfg
	// NAT and the firewall are box-wide: one table covering every car link, so
	// only the owning link builds them.
	if d.owner {
		if err := d.setupNAT(); err != nil {
			return err
		}
		if err := d.applyFirewall(d.homeBlock()); err != nil {
			return err
		}
	}
	if d.healthC == nil {
		d.healthC = make(chan upstream, 1)
	}
	d.m.set(func(m *metrics) { m.upstream = d.up.ok })
	if err := os.MkdirAll(c.CtrlDir, 0o700); err != nil {
		return err
	}
	return d.startWPA()
}

const natChain = "CARPLAYD"

// setupNAT masquerades every car prefix out of the uplink (Debian/SBC; on
// OpenWrt fw4's masq6 does this and nat66 stays "none").
func (d *daemon) setupNAT() error {
	// NAT64's IPv4 half, and independent of the NAT66 mode: tayga writes
	// translated IPv4 packets onto its tun and the *kernel* has to forward
	// them out the uplink. With this at 0 the translation is perfectly
	// correct and the packets are then dropped, so every IPv4-only host
	// fails while the box itself reaches them fine -- which is exactly how it
	// presented on 2026-11-16, as "Reddit doesn't work" with a healthy box.
	// This box forwards IPv6 because that is carplayd's whole job; nothing had
	// ever needed the other knob, so NAT64 had never worked for a single
	// public address.
	//
	// It does not widen the car's reach: each car link carries an explicit
	// `meta nfproto ipv4 drop` in the nftables table, so the phone still has
	// no IPv4 path of its own.
	if d.cfg.NAT64.IsValid() {
		if err := ensureSysctl("/proc/sys/net/ipv4/ip_forward", "1"); err != nil {
			return fmt.Errorf("nat64 is configured but IPv4 forwarding could not be enabled, so the translator would drop every packet: %w", err)
		}
		d.ev("forwarding", "ipv4=1", "reason=nat64")
	}
	if d.cfg.NAT66 == "none" {
		return nil
	}
	if err := ensureSysctl("/proc/sys/net/ipv6/conf/all/forwarding", "1"); err != nil {
		return err
	}
	if d.cfg.NAT66 == "nft" {
		return nil // in the carplayd nftables table (applyFirewall)
	}
	d.teardownNAT()
	if err := run("ip6tables", "-t", "nat", "-N", natChain); err != nil {
		return err
	}
	if err := run("ip6tables", "-t", "nat", "-A", "POSTROUTING", "-j", natChain); err != nil {
		return err
	}
	for _, car := range d.fw.Cars {
		if err := run("ip6tables", "-t", "nat", "-A", natChain, "-s", car.Prefix.String(), "-o", d.cfg.Uplink, "-j", "MASQUERADE"); err != nil {
			return err
		}
	}
	d.ev("nat66", d.cfg.Uplink)
	return nil
}

func (d *daemon) teardownNAT() {
	if d.cfg.NAT66 != "ip6tables" {
		return
	}
	run("ip6tables", "-t", "nat", "-D", "POSTROUTING", "-j", natChain)
	run("ip6tables", "-t", "nat", "-F", natChain)
	run("ip6tables", "-t", "nat", "-X", natChain)
}

func (d *daemon) killWPA() {
	pidf := filepath.Join(d.cfg.CtrlDir, "wpa.pid")
	if b, err := os.ReadFile(pidf); err == nil {
		if pid, _ := strconv.Atoi(strings.TrimSpace(string(b))); pid > 0 {
			if p, err := os.FindProcess(pid); err == nil {
				p.Kill()
			}
		}
		os.Remove(pidf)
		time.Sleep(200 * time.Millisecond)
	}
}

// wpaDebugPath is where this link's supplicant debug goes: beside the events
// file, which lives on the SD card. /var/log is a 47 MB zram disk here, and
// -d output would evict the journal in minutes (open item 24 was a milder
// version of exactly that).
func (d *daemon) wpaDebugPath() string {
	dir := filepath.Dir(d.cfg.EventsPath)
	if dir == "" || dir == "." {
		dir = "/var/lib/carplayd"
	}
	return filepath.Join(dir, "wpa-"+d.cfg.STA+".log")
}

// startWPA (re)starts our private wpa_supplicant and attaches to it.
func (d *daemon) startWPA() error {
	c := d.cfg
	if d.cmd != nil {
		d.cmd.close()
	}
	if d.evc != nil {
		d.evc.close()
	}
	conf := filepath.Join(c.CtrlDir, "wpa.conf")
	if err := os.WriteFile(conf, []byte(wpaConfig(c)), 0o600); err != nil {
		return err
	}
	d.killWPA()
	os.Remove(filepath.Join(c.CtrlDir, c.STA))
	args := []string{"-B", "-D", "nl80211", "-i", c.STA, "-c", conf, "-P", filepath.Join(c.CtrlDir, "wpa.pid")}
	// With wpa_debug on, add -d -f so the supplicant's own view of the 4-way
	// lands in a file. Deliberately NOT -K: that would print the PMK and PTK,
	// and this repo has leaked secrets twice. Without it the key material is
	// written as "[REMOVED]" while the message sequence -- which is the whole
	// point -- stays legible.
	if c.WPADebug {
		args = append(args, "-d", "-f", d.wpaDebugPath())
	}
	if err := run(c.WPABinary, args...); err != nil {
		return err
	}
	if c.WPADebug {
		d.linkEv("wpa_debug", "on", d.wpaDebugPath())
	}
	sock := filepath.Join(c.CtrlDir, c.STA)
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	var err error
	if d.cmd, err = dialWPA(c.CtrlDir, c.STA); err != nil {
		return err
	}
	if d.evc, err = dialWPA(c.CtrlDir, c.STA); err != nil {
		return err
	}
	d.events = make(chan string, 64)
	d.missedPings = 0
	return d.evc.events(d.events)
}

// alive pings wpa_supplicant; a datagram socket doesn't notice a dead peer,
// so two missed PONGs mean restart it.
func (d *daemon) alive() bool {
	r, err := d.cmd.cmd("PING")
	if err == nil && strings.TrimSpace(r) == "PONG" {
		d.missedPings = 0
		return true
	}
	d.missedPings++
	return d.missedPings < 2
}

func (d *daemon) restartWPA(why string) {
	d.linkEv("wpa_restart", why)
	d.m.inc("wpa_restarts")
	d.stopServing(false)
	for i := 0; ; i++ {
		if err := d.startWPA(); err == nil {
			return
		} else if i%10 == 0 {
			d.ev("error", "wpa_start", err.Error())
		}
		time.Sleep(time.Second)
	}
}

// shutdown says goodbye, leaves the car, stops wpa_supplicant and removes NAT.
func (d *daemon) shutdown() {
	d.stopServing(true)
	if d.owner && d.cfg.Learn && d.prof != nil {
		d.prof.save()
	}
	if d.cmd != nil {
		d.cmd.ok("DISCONNECT")
		d.cmd.close()
	}
	if d.evc != nil {
		d.evc.close()
	}
	d.killWPA()
	d.teardownNAT()
}
func (d *daemon) carByID(id string) *Car {
	for i := range d.cfg.Cars {
		if d.cfg.Cars[i].ID == id {
			return &d.cfg.Cars[i]
		}
	}
	return nil
}

func (d *daemon) netID(id string) int {
	for i, c := range d.cfg.Cars {
		if c.ID == id {
			return i // networks are added in config order
		}
	}
	return -1
}

func (d *daemon) freqs() string { return huntFreqs(d.cfg.Cars) }

// tickFreqs is what to scan on hunt tick n: the known channels every tick, and
// all of 2.4 GHz every 5th tick if some car's channel is unknown (a full sweep
// takes seconds on real radios; it shouldn't slow down the cars we know).
func tickFreqs(cars []Car, n int) string {
	var known []Car
	unknown := false
	for _, c := range cars {
		if c.Freq() == 0 {
			unknown = true
		} else {
			known = append(known, c)
		}
	}
	if unknown && (n%5 == 0 || len(known) == 0) {
		return huntFreqs(cars)
	}
	return huntFreqs(known)
}

// huntFreqs lists the frequencies to scan: each car's channel, or all of
// 2.4 GHz (1-13) if any car's channel is unknown.
func huntFreqs(cars []Car) string {
	seen := map[int]bool{}
	var f []string
	for _, c := range cars {
		if c.Freq() == 0 {
			var all []string
			for ch := 1; ch <= 13; ch++ {
				all = append(all, strconv.Itoa(2407+5*ch))
			}
			return strings.Join(all, ",")
		}
		if !seen[c.Freq()] {
			seen[c.Freq()] = true
			f = append(f, strconv.Itoa(c.Freq()))
		}
	}
	return strings.Join(f, ",")
}

func (d *daemon) hunt() {
	if d.serving != nil {
		return
	}
	d.huntTick++
	// Scanning the channel a sibling radio is serving on costs that link
	// airtime it cannot measure (see cochannel.go). Back off rather than stop,
	// so a second car is still found.
	backoff := backoffTicks(d.cfg)
	if sta, ch, skip := deferHunt(d.serve, d.cfg.STA, d.cfg.Cars, d.huntTick, backoff); skip {
		if d.huntTick%backoff == 1 {
			d.ev("hunt_backoff", "cochannel_with="+sta, "channel="+strconv.Itoa(ch),
				"every="+strconv.Itoa(backoff)+"_ticks")
		}
		return
	}
	d.cmd.cmd("SCAN freq=" + tickFreqs(d.cfg.Cars, d.huntTick)) // FAIL-BUSY just means a scan is already running
}

// Every BSS in the scan, not just the configured cars: a car that is on
// but unseen, or on a channel we do not hunt, looks identical to a car
// that is off unless the whole scan is on record.
//
// Which BSSIDs were seen, not their signal: hunting scans once a second, and
// logging the RSSI of the neighbours' APs would rewrite the same two lines
// forever at about 3 lines a second. An empty garage is the case this box
// spends most of its life in, and it is the one case where the detail is
// worthless. A change in the set still logs immediately, and the periodic
// repeat keeps the log honest about the gap.
//
// Split out of onScanResults so the rate limiting is testable without a
// wpa_supplicant socket.
func (d *daemon) logScan(seen []scanEntry, now time.Time) {
	if !d.cfg.Debug {
		return
	}
	args := []string{"n=" + strconv.Itoa(len(seen))}
	var key strings.Builder
	for _, e := range seen {
		args = append(args, fmt.Sprintf("%s/%d/%d/%q", e.BSSID, e.Freq, e.Signal, e.SSID))
		key.WriteString(e.BSSID)
		key.WriteByte(' ')
	}
	if k := key.String(); k != d.lastScanKey || now.Sub(d.lastScanLog) >= scanRepeat {
		if k == d.lastScanKey && d.scanSame > 0 {
			args = append(args, "unchanged_for="+strconv.Itoa(d.scanSame)+"_scans")
		}
		d.dbg("scan", args...)
		d.lastScanKey, d.lastScanLog, d.scanSame = k, now, 0
	} else {
		d.scanSame++
	}
}

func (d *daemon) onScanResults() {
	r, err := d.cmd.cmd("SCAN_RESULTS")
	if err != nil {
		return
	}
	seen := parseScanResults(r)
	now := time.Now()
	// A scan that saw nothing at all, repeatedly, means this radio has gone
	// deaf: the car channel always carries neighbourhood APs even with every
	// car switched off.
	if d.scans.observe(len(seen)) {
		d.recoverRadio()
		return
	}
	d.logScan(seen, now)
	for _, c := range d.cfg.Cars {
		if e, found := best(c, seen); found {
			if _, ok := d.firstSeen[c.ID]; !ok {
				d.firstSeen[c.ID] = now
				d.ev("seen", c.ID, strconv.Itoa(e.Freq), strconv.Itoa(e.Signal), e.BSSID)
				d.lastSurvey[c.ID] = now
			} else if surveyDue(d.lastSurvey[c.ID], now, d.cfg.Survey) {
				d.ev("sighting", c.ID, strconv.Itoa(e.Freq), strconv.Itoa(e.Signal), e.BSSID)
				d.lastSurvey[c.ID] = now
			}
		} else if d.serving == nil || c.ID != d.serving.ID {
			if t, ok := d.firstSeen[c.ID]; ok {
				d.ev("gone", c.ID, fmt.Sprintf("%.0fs", now.Sub(t).Seconds()))
			}
			delete(d.firstSeen, c.ID)
		}
	}
	if d.serving != nil {
		d.arbitrate(seen, now)
		return
	}
	releaseHolds(d.cfg.Cars, d.held, seen)
	for id := range d.relaxed {
		if !d.held[id] {
			delete(d.relaxed, id)
		}
	}
	cand := holdOff(d.learnedCars(), d.leftAt, now, d.cfg.RejoinAfter)
	car, e, ok := pick(relaxRejoin(cand, d.relaxed), d.held, seen)
	if !ok {
		return
	}
	if err := d.cmd.ok(fmt.Sprintf("SELECT_NETWORK %d", d.netID(car.ID))); err == nil {
		d.ev("select", car.ID, strconv.Itoa(e.Signal), e.BSSID)
	}
}

// arbitrate runs while serving: switch to another car only per shouldSwitch.
func (d *daemon) arbitrate(seen []scanEntry, now time.Time) {
	var others []Car
	for _, c := range d.learnedCars() {
		if c.ID != d.serving.ID {
			others = append(others, c)
		}
	}
	car, e, ok := pick(others, d.held, seen)
	if !ok {
		return
	}
	if !preempt(d.serving.Priority, car.Priority, d.servingSince, d.lastPhone, now, preemptGrace) &&
		!shouldSwitch(now, d.servingSince, d.lastPhone, d.cfg.IdleSwitch, d.firstSeen[car.ID]) {
		return
	}
	from := d.serving.ID
	d.ev("switch", from, car.ID, strconv.Itoa(e.Signal))
	d.m.inc("switches")
	d.stopServing(true)
	d.cmd.ok("DISCONNECT")
	if err := d.cmd.ok(fmt.Sprintf("SELECT_NETWORK %d", d.netID(car.ID))); err == nil {
		d.ev("select", car.ID, strconv.Itoa(e.Signal), e.BSSID)
	}
}

func (d *daemon) onConnected() {
	st, err := d.cmd.cmd("STATUS")
	if err != nil {
		return
	}
	kv := parseKV(st)
	car := d.carByID(kv["id_str"])
	if car == nil {
		d.ev("connected_unknown", kv["ssid"])
		return
	}
	// What was actually negotiated (the scan only shows what the car offers).
	d.ev("connected", car.ID, kv["bssid"], "freq="+kv["freq"], "key_mgmt="+kv["key_mgmt"],
		"pairwise="+kv["pairwise_cipher"], "group="+kv["group_cipher"], "wifi_generation="+kv["wifi_generation"])
	d.m.inc("joins")
	d.clearAuthFail(car.ID) // a completed 4-way is proof the key is current
	d.scans.recovered()
	if t, ok := d.firstSeen[car.ID]; ok {
		d.m.setCar(car.ID, func(c *carMetric) { c.detect = time.Since(t).Seconds() })
	}
	d.startServing(car)
}

// raDNSFor is the RDNSS list to advertise on one car's link.
//
// With NAT64 on, the box itself is the only resolver we advertise. A
// synthesised AAAA for an IPv4-only host exists only in our own DNS64, so a
// phone that picked a public RDNSS instead would get the real A record, dial an
// address its car link cannot route, and fail -- intermittently, depending on
// which of the advertised servers it happened to choose. Offering both would be
// worse than offering neither, so the list is replaced and not appended to.
// cfg.DNS stays what the box's resolver forwards to and what health checks dial.
func raDNSFor(cfg Config, car *Car) []netip.Addr {
	if !cfg.NAT64.IsValid() {
		return cfg.DNS
	}
	return []netip.Addr{car.Prefix.Addr().Next()} // <prefix>::1, the address startServing adds
}

func (d *daemon) startServing(car *Car) {
	addr := netip.PrefixFrom(car.Prefix.Addr().Next(), 64) // <prefix>::1
	if err := d.net().AddrReplace(d.cfg.STA, addr, true); err != nil {
		d.ev("error", "addr", err.Error())
	}
	// Before any RA goes out: the cap exists to stop our own traffic taking
	// the head unit's CarPlay session down with it (see shape.go).
	rate := d.effectiveRate(car)
	if err := applyShaping(d.cfg.STA, rate, run); err != nil {
		d.ev("error", "shape", err.Error())
	} else if rate != "" {
		d.rateKbit, _ = parseRateKbit(rate)
		d.lastShape = shapeStats{}
		mode := "fixed"
		if car.Rate == "auto" {
			mode = fmt.Sprintf("auto target=%v min=%s max=%s", car.RateRTT, car.RateMin, car.RateMax)
		}
		d.ev("shaped", car.ID, "rate="+rate, "leaf="+strconv.Itoa(shapeLeafPackets)+"p", "mode="+mode)
	}
	d.freshHealth()
	id := car.ID
	ra, err := newRASender(d.cfg.STA, raParams{
		RouterLife: d.cfg.RouterLife, Prefix: car.Prefix,
		ValidLife: 24 * time.Hour, PreferredLife: 30 * time.Minute,
		DNS: raDNSFor(d.cfg, car), DNSLife: dnsLife(d.cfg),
	}, d.cfg.RAInterval, func(name string, args ...string) { d.ev(name, append([]string{id}, args...)...) })
	if err != nil {
		d.ev("error", "ra", err.Error())
		return
	}
	d.servingMu.Lock()
	d.serving = car
	d.servingMu.Unlock()
	d.serve.serving(d.cfg.STA, car.Channel)
	d.ra, d.below, d.belowTrend, d.samples = ra, time.Time{}, time.Time{}, nil
	d.resetFail() // the new station's counters start from their own zero
	d.servingSince, d.lastPhone, d.phones = time.Now(), time.Time{}, 0
	// Validation is per association: iOS re-evaluates each time the car's AP
	// comes back, and the 2026-11-11 trip is the evidence that it does not
	// carry over. The nftables counters are cumulative for the table's
	// lifetime, so this session's baseline has to be taken fresh -- otherwise
	// one probe hours ago would make every later session look validated.
	d.resetValidation()
	d.m.setCar(car.ID, func(c *carMetric) { c.serving, c.phones = true, 0 })
	ra.start(!d.up.ok)
	d.ev("serving", car.ID, car.Prefix.String(), map[bool]string{true: "route", false: "withdrawn"}[d.up.ok])
}

func (d *daemon) stopServing(goodbye bool) {
	if d.serving == nil {
		return
	}
	car := d.serving
	if goodbye && d.ra != nil {
		d.ra.goodbye(d.neighbours())
		d.ev("goodbye", car.ID)
		d.m.inc("goodbyes")
	}
	if d.ra != nil {
		d.ra.close()
	}
	clearShaping(d.cfg.STA, car.Rate, run)
	d.rateKbit, d.lastShape = 0, shapeStats{}
	_ = d.net().AddrDel(d.cfg.STA, netip.PrefixFrom(car.Prefix.Addr().Next(), 64))
	d.servingMu.Lock()
	d.serving = nil
	d.servingMu.Unlock()
	d.serve.stopped(d.cfg.STA)
	d.ra = nil
	d.m.setCar(car.ID, func(c *carMetric) { c.serving, c.phones, c.signal = false, 0, 0 })
}

// learned returns a car with its learned thresholds substituted. Absolute dBm
// values cannot be configured for this problem (see learn.go), so the config is
// the starting point and the fallback, and what the link actually does decides.
func (d *daemon) learned(c Car) Car {
	if !d.cfg.Learn || d.prof == nil {
		return c
	}
	out, _ := d.prof.Derive(c)
	return out
}

// learnedCars is cfg.Cars with learning applied, for the join/rejoin decisions.
func (d *daemon) learnedCars() []Car {
	if !d.cfg.Learn || d.prof == nil {
		return d.cfg.Cars
	}
	out := make([]Car, len(d.cfg.Cars))
	for i, c := range d.cfg.Cars {
		out[i] = d.learned(c)
	}
	return out
}

// readFail updates the tx_failed rate from a station dump. A missing counter
// leaves the rate untouched rather than reading as zero, so one failed `iw`
// call cannot clear a failing link's evidence.
func (d *daemon) readFail(link map[string]string, now time.Time) {
	v, ok := link["tx_failed"]
	if !ok {
		return
	}
	cur, err := strconv.Atoi(v)
	if err != nil {
		return
	}
	// A station that re-associated restarts its counters; start over rather
	// than read the step down as a negative rate.
	if n := len(d.failSamples); n > 0 && cur < d.failSamples[n-1].n {
		d.failSamples = nil
	}
	d.failSamples = append(trimFail(d.failSamples, now), failSample{now, cur})
	if r, ok := failRateOf(d.failSamples); ok {
		d.failPerSec = r
	}
}

// resetFail forgets the tx_failed history, so a new link's counters are never
// compared against the previous one's.
func (d *daemon) resetFail() {
	d.failSamples, d.failPerSec, d.belowFail = nil, 0, time.Time{}
}

// nftCounters reads the firewall's named counters, or nil if they cannot be
// read. Overridable for tests via d.counters.
func (d *daemon) nftCounters() map[string]nftCounter {
	if d.counters != nil {
		return d.counters()
	}
	out, err := exec.Command("nft", "-j", "list", "counters", "table", "inet", "carplayd").Output()
	if err != nil {
		return nil
	}
	return parseNftCounters(out)
}

// resetValidation starts a fresh validation session. Called when serving
// begins, because iOS re-evaluates per association and the nftables counters
// are cumulative for the table's lifetime: without a fresh baseline one probe
// hours ago would make every later session look validated.
func (d *daemon) resetValidation() {
	d.phoneSince, d.validated, d.warnedUnval, d.probeBase = time.Time{}, false, false, -1
}

// validateGrace is how long a phone may hold our prefix without iOS having
// validated the network before the box says so. iOS probes within a second or
// two of joining; 20 s is long enough that a slow start is not reported.
const validateGrace = 20 * time.Second

// checkValidated answers the question no log could answer before: is the phone
// actually going to send app traffic through us?
//
// It is not the same question as "is the phone on our prefix", and the
// difference is the whole 2026-11-11 trip. The phone held the prefix, resolved
// names through us and pushed 1.36 MB of APNS and Play Services traffic, while
// the owner had no Wi-Fi icon on CarPlay and Maps would not load. iOS had never
// validated the network, so apps stayed on cellular -- which underground is
// nothing. Every event in the log looked like success.
//
// The signal is iOS's own validation fetch of http://captive.apple.com: plain
// HTTP from the car prefix, which the firewall counts. No probe, no apps.
func (d *daemon) checkValidated(phones int, now time.Time) {
	if d.cfg.Firewall != "nft" || d.serving == nil {
		return
	}
	if phones == 0 {
		d.phoneSince = time.Time{} // nobody to validate; start over when one appears
		return
	}
	if d.phoneSince.IsZero() {
		d.phoneSince = now
	}
	cs := d.nftCounters()
	if cs == nil {
		return
	}
	id := counterID(d.serving.ID)
	probe, fwd := cs["probe_"+id], cs["fwd_"+id]
	if d.probeBase < 0 {
		d.probeBase = probe.Packets
	}
	probed := probe.Packets - d.probeBase
	d.m.setCar(d.serving.ID, func(c *carMetric) { c.probeBytes, c.fwdBytes = probe.Bytes, fwd.Bytes })
	d.dbg("validated", d.serving.ID,
		fmt.Sprintf("probe_pkts=%d probe_bytes=%d fwd_bytes=%d phone_for=%s",
			probed, probe.Bytes, fwd.Bytes, since(d.phoneSince, now)))

	validated := probed > 0
	if validated != d.validated {
		d.validated = validated
		d.warnedUnval = validated // a probe clears the warning for the next phone
		if validated {
			// Worth its own event: it is the moment the box becomes useful, and
			// the owner tapping "Use For Internet" is what causes it.
			d.ev("validated", d.serving.ID, "probe_pkts="+strconv.FormatInt(probed, 10))
		}
	}
	if !validated && !d.warnedUnval && now.Sub(d.phoneSince) >= validateGrace {
		d.warnedUnval = true
		d.ev("phone_unvalidated", d.serving.ID,
			"phone_for="+since(d.phoneSince, now),
			"fwd_bytes="+strconv.FormatInt(fwd.Bytes, 10),
			"hint=iOS has not validated this network; tap Check For Internet Access / Use For Internet on the phone")
		d.m.inc("unvalidated")
	}
}

// leaveDecision is what one poll concluded. A zero value means stay.
type leaveDecision struct {
	why string // the reason logged on the leave event; "" = do not leave
	// rejoinFloor, when non-zero, is the signal the car has to come back to
	// before it may be rejoined -- set only by the trend rule, which fires while
	// the absolute thresholds still look fine.
	rejoinFloor int
}

// decideLeave runs the three leave rules and emits the per-poll trace, and is
// the ONLY place the effective car is chosen. It derives that car itself rather
// than taking it as an argument: an earlier version left the choice to the
// caller, the caller passed the configured car instead of the learned one, and
// the box spent an evening collecting samples that changed no decision.
//
// Returns a zero decision to stay put.
func (d *daemon) decideLeave(sig int, now time.Time) (dec leaveDecision) {
	var base int
	// The effective car: learned thresholds where they have converged, the
	// configured ones until then. Every rule below reads `sc`, never
	// d.serving, or learning would collect samples and change nothing -- which
	// is exactly what happened when an earlier edit to this block was lost.
	sc := d.learned(*d.serving)
	d.samples = append(trimSamples(d.samples, now), sample{now, sig})
	var leave, trend bool
	d.below, leave = leaveCheck(d.below, now, sig, sc.Leave, d.cfg.LeaveFor)
	base, haveBase := baselineOf(d.samples, now)
	if sc.Drop > 0 && haveBase {
		d.belowTrend, trend = leaveCheck(d.belowTrend, now, sig, base-sc.Drop, d.cfg.LeaveFor)
	}
	// Leave while the link is still alive enough to say goodbye. Neither signal
	// rule catches a departure where the RSSI stays flat and the link simply
	// dies -- measured on a real drive: 35 s at a steady -82 with the trend
	// baseline tracking it, then death, no goodbye, and a phone left holding a
	// dead route. tx_failed rising is the only advance warning, and it gave
	// about 8 s of it.
	// Compared against the window exactly rather than against the rounded
	// failPerSec: a per-second integer quantises the threshold by the window
	// length, which used to mean a sustained rate just under a learned floor
	// never fired at all, and every quantised-away sample reset this timer too.
	var failing bool
	if sc.FailRate > 0 {
		over, ok := failRateAtLeastOf(d.failSamples, sc.FailRate)
		d.belowFail, failing = sustain(d.belowFail, now, ok && over, d.cfg.LeaveFor)
	}
	// The whole leave decision, every poll: which threshold is in play, how
	// long the signal has sat under it, and what the trend baseline makes of
	// it. A departure that the box got wrong is otherwise only visible as the
	// single leave line that did or did not happen.
	lpN, lpMean, lpSD, lpReady := d.prof.Snapshot(d.serving.ID)
	trace := []string{d.serving.ID, strconv.Itoa(sig),
		"leave=" + strconv.Itoa(sc.Leave), "below_for=" + since(d.below, now),
		"drop=" + strconv.Itoa(sc.Drop), "samples=" + strconv.Itoa(len(d.samples)),
		fmt.Sprintf("learned=%t n=%d band=%.1f/%.1f join=%d rejoin=%d",
			lpReady, lpN, lpMean, lpSD, sc.Join, sc.Rejoin)}
	if haveBase {
		trace = append(trace, "base="+strconv.Itoa(base),
			"trend_leave="+strconv.Itoa(base-sc.Drop), "trend_below_for="+since(d.belowTrend, now))
	} else {
		trace = append(trace, "base=none")
	}
	trace = append(trace, "leave_for="+d.cfg.LeaveFor.String(),
		fmt.Sprintf("fail=%d/s fail_rate=%d fail_for=%s", d.failPerSec, sc.FailRate, since(d.belowFail, now)),
		fmt.Sprintf("fire_threshold=%t fire_trend=%t fire_failing=%t", leave, trend, failing))
	d.dbg("decide", trace...)

	switch {
	case leave:
		return leaveDecision{why: "threshold"}
	case trend:
		// Rejoin only near the parked level: the absolute rejoin threshold may be
		// weaker than where we just left, which would mean join, leave, join
		// while driving off. A dip while parked still recovers there.
		return leaveDecision{why: "trend base=" + strconv.Itoa(base), rejoinFloor: max(base-3, sc.Join)}
	case failing:
		return leaveDecision{why: "failing tx_failed=" + strconv.Itoa(d.failPerSec) + "/s"}
	}
	return leaveDecision{}
}

func (d *daemon) poll() {
	if d.serving == nil {
		return
	}
	now := time.Now()
	r, err := d.cmd.cmd("SIGNAL_POLL")
	if err != nil {
		return
	}
	sig, err := strconv.Atoi(parseKV(r)["RSSI"])
	if err != nil {
		return
	}
	d.lastSig = sig
	if ns, err := d.net().Neighbours(d.cfg.STA); err == nil {
		n := phonesIn(ns, d.serving.Prefix)
		d.phones = n
		if n > 0 {
			d.lastPhone = now
		}
		d.m.setCar(d.serving.ID, func(c *carMetric) { c.signal, c.phones = sig, n })
		// The station dump feeds both the survey line and the failing-link
		// rule, so it is read every poll whenever either wants it.
		surveying := surveyDue(d.lastSurvey[d.serving.ID], now, d.cfg.Survey)
		var link map[string]string
		if surveying || d.serving.FailRate > 0 {
			if st, err := exec.Command("iw", "dev", d.cfg.STA, "station", "dump").Output(); err == nil {
				link = iwStation(string(st))
				if surveying {
					d.dbg("station", strings.Fields(strings.ReplaceAll(string(st), "\n", " "))...)
				}
			}
		}
		if surveying {
			args := []string{d.serving.ID, strconv.Itoa(sig), "phones=" + strconv.Itoa(n)}
			for _, k := range linkFields {
				if v, ok := link[k]; ok {
					args = append(args, k+"="+v)
				}
			}
			d.ev("signal", args...)
			d.lastSurvey[d.serving.ID] = now
		}
		d.readFail(link, now)
		// Learn what this car's link looks like while it is working. Only
		// healthy polls teach the profile, or it would learn the very failure
		// the thresholds exist to detect; the measured bimodality (0-1/s
		// healthy against 7-21/s failing) makes that split unambiguous.
		if d.cfg.Learn && d.prof != nil {
			d.prof.Observe(d.serving.ID, sig, d.failPerSec, d.failPerSec <= 1)
		}
		d.checkValidated(n, now)
		d.dbg("neigh", d.serving.ID, formatNeigh(ns))
	}
	// Leave while the link is still usable: below the absolute threshold, or
	// (drop > 0) well below where the signal sat 5-20 s ago, i.e. driving off.
	// A box hanging on at the edge of range makes the head unit relay the
	// phone's traffic to it at the slowest rates, starving CarPlay itself.
	if dec := d.decideLeave(sig, now); dec.why != "" {
		car := d.serving
		d.ev("leave", car.ID, strconv.Itoa(sig), dec.why)
		d.m.inc("leaves")
		d.leftAt[car.ID] = now // no rejoin for cfg.RejoinAfter, whatever the signal does
		d.stopServing(true)
		d.held[car.ID] = true
		if dec.rejoinFloor != 0 {
			d.relaxed[car.ID] = dec.rejoinFloor
		}
		// One disconnect request, not two. Measured on the F22 departure: the
		// leave path produced 8 distinct disassoc frames, each retried 7 times
		// by the driver because the head unit never ACKed one of them -- 51
		// transmissions, all at 1 Mb/s, roughly 40 ms of solid channel time in
		// one burst, at the exact moment CarPlay is live. DISABLE_NETWORK both
		// disconnects and stops wpa_supplicant reconnecting, so the explicit
		// DISCONNECT only added frames. The driver's own 7 retries remain.
		//
		// The phone does not depend on this: its goodbye RA went out in
		// stopServing above, before any of it.
		d.cmd.ok("DISABLE_NETWORK all")
		return
	}
	// Look for other cars: every 2 s during the preemption grace period (if a
	// higher-priority car exists), every 5 s once the served car has had no
	// phone for idle_switch.
	if len(d.cfg.Cars) > 1 {
		quiet := d.servingSince
		if d.lastPhone.After(quiet) {
			quiet = d.lastPhone
		}
		graceScan := d.lastPhone.IsZero() && now.Sub(d.servingSince) < preemptGrace && d.higherPriorityExists() && now.Sub(d.lastArbScan) >= 2*time.Second
		idleScan := now.Sub(quiet) >= d.cfg.IdleSwitch && now.Sub(d.lastArbScan) >= 5*time.Second
		if graceScan || idleScan {
			d.lastArbScan = now
			d.cmd.cmd("SCAN freq=" + d.freqs())
		}
	}
}

func (d *daemon) loop(stop <-chan os.Signal) {
	hunt := time.NewTicker(d.cfg.Hunt)
	pollT := time.NewTicker(d.cfg.Poll)
	healthT := time.NewTicker(d.cfg.HealthEvery)
	rateT := time.NewTicker(autoRateEvery)
	defer rateT.Stop()
	d.linkEv("start", d.freqs())
	d.hunt()
	for {
		select {
		case <-stop:
			d.linkEv("stop")
			d.shutdown()
			return
		case e, ok := <-d.events:
			if !ok {
				d.restartWPA("event socket closed")
				continue
			}
			d.logWPA(e)
			switch {
			case strings.HasPrefix(e, "CTRL-EVENT-SCAN-RESULTS"):
				d.onScanResults()
			case strings.HasPrefix(e, "CTRL-EVENT-CONNECTED"):
				d.onConnected()
			case strings.HasPrefix(e, "CTRL-EVENT-DISCONNECTED"):
				// reason= and locally_generated= say whether the head unit
				// kicked us or we walked away, which the event alone never did.
				kv := parseEventArgs(e)
				why := []string{"reason=" + kv["reason"], "why=" + reasonName(kv["reason"]),
					"locally_generated=" + orZero(kv["locally_generated"]), "bssid=" + kv["bssid"]}
				if d.serving != nil {
					d.ev("link_lost", append([]string{d.serving.ID, strconv.Itoa(d.lastSig)}, why...)...)
					// A loss at a healthy signal is the signature of having
					// overdriven the head unit, not of driving away.
					lc := d.learned(*d.serving)
					d.penaliseRate(&lc, d.lastSig, lc.Leave)
					d.m.inc("link_lost")
					d.stopServing(false)
				} else {
					d.ev("disconnected_idle", why...)
				}
				d.cmd.ok("DISABLE_NETWORK all") // carplayd decides what to join next
			case strings.HasPrefix(e, "CTRL-EVENT-TERMINATING"):
				d.restartWPA("wpa_supplicant terminating")
			}
		case <-hunt.C:
			if !d.alive() {
				d.restartWPA("no PONG")
				continue
			}
			d.hunt()
		case <-pollT.C:
			d.poll()
		case <-rateT.C:
			d.tuneRate()
		case <-healthT.C:
			if !d.owner {
				continue
			}
			d.refreshFirewall()
			// Persist what has been learned, so a restart or a power cut does
			// not throw away a calibration that took minutes of serving.
			if d.owner && d.cfg.Learn && d.prof != nil && time.Since(d.savedProf) > time.Minute {
				if err := d.prof.save(); err != nil {
					d.ev("error", "save_profiles", err.Error())
				}
				d.savedProf = time.Now()
			}
		case r := <-d.healthC:
			d.checking = false
			d.onHealth(r)
		}
	}
}

const preemptGrace = 15 * time.Second

func (d *daemon) higherPriorityExists() bool {
	for _, c := range d.cfg.Cars {
		if c.Priority > d.serving.Priority {
			return true
		}
	}
	return false
}

// servingNow reports whether this link currently serves a car. Used by the
// box-wide upstream poller to skip probing when no link has a route to
// withdraw.
func (d *daemon) servingNow() bool {
	d.servingMu.Lock()
	defer d.servingMu.Unlock()
	return d.serving != nil
}
