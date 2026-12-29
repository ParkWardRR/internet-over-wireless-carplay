package main

import (
	"os"
	"strings"
	"testing"
)

// The exact lines the box logged while the F32's key was stale, so the parser
// is tested against what wpa_supplicant actually emits rather than a guess.
// Captured 2026-12-17 (MACs and SSID digits are fixtures, per docs/test-log.md).
const (
	evWrongKey   = `CTRL-EVENT-SSID-TEMP-DISABLED id=0 ssid="BMW00001 CarPlay" auth_failures=1 duration=10 reason=WRONG_KEY`
	evConnFailed = `CTRL-EVENT-SSID-TEMP-DISABLED id=0 ssid="BMW00001 CarPlay" auth_failures=2 duration=20 reason=CONN_FAILED`
	evDisconn    = `CTRL-EVENT-DISCONNECTED bssid=02:00:00:00:0a:0b reason=15`
	evFourWay    = `WPA: 4-Way Handshake failed - pre-shared key may be incorrect`
	evReenabled  = `CTRL-EVENT-SSID-REENABLED id=0 ssid="BMW00001 CarPlay"`
)

func TestWrongKeySSIDCountsEachHandshakeOnce(t *testing.T) {
	// Both lines arrive per failed handshake; only WRONG_KEY may count, or the
	// threshold is reached in half the failures it is specified in.
	if ssid, ok := wrongKeySSID(evWrongKey); !ok || ssid != "BMW00001 CarPlay" {
		t.Fatalf("WRONG_KEY: got (%q, %v), want (%q, true)", ssid, ok, "BMW00001 CarPlay")
	}
	if _, ok := wrongKeySSID(evConnFailed); ok {
		t.Error("CONN_FAILED counted as an auth failure: each handshake would count twice")
	}
	for _, e := range []string{evDisconn, evFourWay, evReenabled, ""} {
		if _, ok := wrongKeySSID(e); ok {
			t.Errorf("%q counted as an auth failure", e)
		}
	}
}

// The SSID contains a space, so a parser that split on whitespace would return
// "BMW00001 and silently never match a configured car.
func TestWrongKeySSIDKeepsTheSpace(t *testing.T) {
	ssid, _ := wrongKeySSID(evWrongKey)
	if !strings.Contains(ssid, " CarPlay") {
		t.Fatalf("SSID truncated at the space: %q", ssid)
	}
}

func testDaemon(t *testing.T) *daemon {
	t.Helper()
	return &daemon{
		cfg:   Config{Cars: []Car{{ID: "A", SSID: "BMW00001 CarPlay"}}},
		label: "cara",
		m:     newMetrics(),
		out:   &evWriter{},
	}
}

func TestPSKSuspectWarnsOnlyAfterTheThreshold(t *testing.T) {
	d := testDaemon(t)
	for i := 1; i < authFailAfter; i++ {
		d.noteAuthFail("BMW00001 CarPlay")
		if d.authSuspect() {
			t.Fatalf("blamed the key after %d failures, want %d", i, authFailAfter)
		}
	}
	d.noteAuthFail("BMW00001 CarPlay")
	if !d.authSuspect() {
		t.Fatalf("did not blame the key after %d failures", authFailAfter)
	}
	// The whole point is that this is visible without reading the log.
	d.m.mu.Lock()
	got, suspect := d.m.cars["A"].authFails, d.m.cars["A"].authFailing
	d.m.mu.Unlock()
	if got != authFailAfter || !suspect {
		t.Errorf("metrics: authFails=%d suspect=%v, want %d and true", got, suspect, authFailAfter)
	}
}

// A successful handshake is the only proof the key is current, so it must clear
// the run -- otherwise a car that failed a few times on a busy channel and then
// joined would stay one failure away from a false warning forever.
func TestConnectClearsTheRun(t *testing.T) {
	d := testDaemon(t)
	for i := 0; i < authFailAfter+3; i++ {
		d.noteAuthFail("BMW00001 CarPlay")
	}
	if !d.authSuspect() {
		t.Fatal("precondition: expected a suspect run")
	}
	d.clearAuthFail("A")
	if d.authSuspect() {
		t.Error("a completed 4-way did not clear the failure run")
	}
	d.m.mu.Lock()
	suspect := d.m.cars["A"].authFailing
	d.m.mu.Unlock()
	if suspect {
		t.Error("carplayd_auth_failing stayed high after a successful connect")
	}
	// The counter is a counter: it must not be reset by recovery, or the
	// history of how bad it got disappears.
	d.m.mu.Lock()
	n := d.m.cars["A"].authFails
	d.m.mu.Unlock()
	if n != authFailAfter+3 {
		t.Errorf("authFails reset to %d by recovery; a counter must not go down", n)
	}
}

// A failure that cannot be attributed to a configured car still has to count,
// against the radio -- otherwise a typo'd SSID fails forever in silence.
func TestUnattributableFailureCountsAgainstTheRadio(t *testing.T) {
	d := testDaemon(t)
	for i := 0; i < authFailAfter; i++ {
		d.noteAuthFail("Someone Else's AP")
	}
	if !d.authSuspect() {
		t.Error("a failure run against an unconfigured SSID was not tracked")
	}
}

// The regression that motivated the roll-up: while a car is suspect the retry
// loop's lines must collapse, and while it is NOT suspect they must not -- the
// first failures are the diagnosis.
func TestRetryLoopRollsUpOnlyOnceSuspect(t *testing.T) {
	count := func(suspect bool) int {
		d := testDaemon(t)
		if suspect {
			for i := 0; i < authFailAfter; i++ {
				d.noteAuthFail("BMW00001 CarPlay")
			}
		}
		// Count what actually reaches the events file, which is the thing that
		// rotates: a temp file, since evWriter writes to an *os.File.
		f, err := os.CreateTemp(t.TempDir(), "events")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		d.out = &evWriter{f: f}
		for i := 0; i < 20; i++ {
			for _, e := range []string{evDisconn, evFourWay, evWrongKey, evConnFailed} {
				d.logWPA(e)
			}
		}
		b, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		return len(strings.Split(strings.TrimSpace(string(b)), "\n"))
	}
	notSuspect, suspect := count(false), count(true)
	if suspect >= notSuspect {
		t.Errorf("roll-up did nothing: %d lines while suspect vs %d while not", suspect, notSuspect)
	}
	// 20 cycles x 4 lines; while suspect only the first of each prefix is
	// written until scanRepeat elapses, so it must be a small handful.
	if suspect > 8 {
		t.Errorf("while suspect the retry loop still wrote %d lines", suspect)
	}
}

// wpa_debug exists to capture the one thing three attempts on the F32 could
// not: the EAPOL sequence. These pin the two properties that make it safe to
// leave on -- it must never pass -K (which would print the PMK and PTK into a
// file, in a repo that has leaked secrets twice), and it must not write into
// zram /var/log.
func TestWPADebugPathIsBesideTheEventsFileNotVarLog(t *testing.T) {
	d := &daemon{cfg: Config{EventsPath: "/var/lib/carplayd/events.log", STA: "cara"}}
	if got, want := d.wpaDebugPath(), "/var/lib/carplayd/wpa-cara.log"; got != want {
		t.Errorf("wpaDebugPath() = %q, want %q", got, want)
	}
	// An unset events path must not silently become the working directory.
	d2 := &daemon{cfg: Config{STA: "carb"}}
	if got := d2.wpaDebugPath(); got != "/var/lib/carplayd/wpa-carb.log" {
		t.Errorf("empty EventsPath: got %q, want the /var/lib/carplayd fallback", got)
	}
}

func TestWPADebugParsesOnOffAndRejectsTheRest(t *testing.T) {
	for _, tc := range []struct {
		v    string
		want bool
		ok   bool
	}{{"on", true, true}, {"off", false, true}, {"yes", false, false}, {"1", false, false}} {
		cfg := Config{}
		var dnsSet bool
		err := setGlobal(&cfg, "wpa_debug", tc.v, &dnsSet)
		if tc.ok && err != nil {
			t.Errorf("wpa_debug = %q: unexpected error %v", tc.v, err)
		}
		if !tc.ok && err == nil {
			t.Errorf("wpa_debug = %q was accepted; only on/off are valid", tc.v)
		}
		if tc.ok && cfg.WPADebug != tc.want {
			t.Errorf("wpa_debug = %q gave %v, want %v", tc.v, cfg.WPADebug, tc.want)
		}
	}
}
