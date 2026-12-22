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
	for i := 1; i < pskSuspectAfter; i++ {
		d.noteAuthFail("BMW00001 CarPlay")
		if d.authSuspect() {
			t.Fatalf("blamed the key after %d failures, want %d", i, pskSuspectAfter)
		}
	}
	d.noteAuthFail("BMW00001 CarPlay")
	if !d.authSuspect() {
		t.Fatalf("did not blame the key after %d failures", pskSuspectAfter)
	}
	// The whole point is that this is visible without reading the log.
	d.m.mu.Lock()
	got, suspect := d.m.cars["A"].authFails, d.m.cars["A"].pskSuspect
	d.m.mu.Unlock()
	if got != pskSuspectAfter || !suspect {
		t.Errorf("metrics: authFails=%d suspect=%v, want %d and true", got, suspect, pskSuspectAfter)
	}
}

// A successful handshake is the only proof the key is current, so it must clear
// the run -- otherwise a car that failed a few times on a busy channel and then
// joined would stay one failure away from a false warning forever.
func TestConnectClearsTheRun(t *testing.T) {
	d := testDaemon(t)
	for i := 0; i < pskSuspectAfter+3; i++ {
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
	suspect := d.m.cars["A"].pskSuspect
	d.m.mu.Unlock()
	if suspect {
		t.Error("carplayd_psk_suspect stayed high after a successful connect")
	}
	// The counter is a counter: it must not be reset by recovery, or the
	// history of how bad it got disappears.
	d.m.mu.Lock()
	n := d.m.cars["A"].authFails
	d.m.mu.Unlock()
	if n != pskSuspectAfter+3 {
		t.Errorf("authFails reset to %d by recovery; a counter must not go down", n)
	}
}

// A failure that cannot be attributed to a configured car still has to count,
// against the radio -- otherwise a typo'd SSID fails forever in silence.
func TestUnattributableFailureCountsAgainstTheRadio(t *testing.T) {
	d := testDaemon(t)
	for i := 0; i < pskSuspectAfter; i++ {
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
			for i := 0; i < pskSuspectAfter; i++ {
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
