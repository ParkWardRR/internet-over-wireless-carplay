package main

import (
	"strings"
	"testing"
	"time"
)

// The 2026-11-11 F32 departure, as logged by the box once a second. The signal
// stays flat while the link dies, so neither signal rule can fire; tx_failed is
// the only thing that moves. Taken from docs/test-log.md.
var f32Departure = []struct {
	sig      int
	txFailed int
}{
	{-82, 2848}, {-82, 2848}, {-82, 2848}, {-81, 2848}, {-82, 2848}, {-83, 2848},
	{-78, 2848}, {-77, 2848}, {-77, 2848}, {-81, 2848}, {-80, 2848}, {-79, 2848},
	{-81, 2848}, {-81, 2848},
	{-82, 2852}, {-82, 2854}, {-82, 2907}, {-82, 2911}, {-82, 2917},
	{-82, 2923}, {-82, 2928}, {-82, 2930}, // link died right after this
}

// Replaying the real departure: the failing rule must fire, and it must fire
// before the link died, so a goodbye can still go out. Neither signal rule
// gets a chance -- that is the whole point of the new rule.
func TestFailingLeaveCatchesTheFlatSignalDeparture(t *testing.T) {
	car := Car{ID: "A", Join: -80, Leave: -85, Rejoin: -77, Drop: 6, FailRate: 5}
	cfg := defaultConfig()
	cfg.LeaveFor = 2 * time.Second
	d := &daemon{cfg: cfg, serving: &car, m: newMetrics()}

	start := time.Now()
	firedAt := -1
	for i, s := range f32Departure {
		now := start.Add(time.Duration(i) * time.Second)
		d.readFail(map[string]string{"tx_failed": itoa(s.txFailed)}, now)

		// The real decision, not a copy of it. An earlier version of this test
		// re-implemented the three rules inline, which meant it kept passing
		// while the rules in poll() drifted away from what it was checking.
		dec := d.decideLeave(s.sig, now)
		switch {
		case dec.why == "":
		case strings.HasPrefix(dec.why, "failing"):
			if firedAt < 0 {
				firedAt = i
			}
		default:
			t.Fatalf("sample %d (sig %d): a signal rule fired on the real trace (%q); "+
				"it did not on the car, so the test data or the rules changed", i, s.sig, dec.why)
		}
	}
	if firedAt < 0 {
		t.Fatal("failing rule never fired: the box would again cling on until the link died")
	}
	lead := len(f32Departure) - 1 - firedAt
	if lead < 2 {
		t.Errorf("fired at sample %d, only %ds before the link died: too late to say goodbye", firedAt, lead)
	}
	t.Logf("failing rule fired at sample %d, %ds before the link died", firedAt, lead)
}

// A healthy link must never trip the rule. On the same drive, tx_failed rose by
// 0-2 per second for minutes while the box was serving normally.
func TestFailingLeaveQuietOnHealthyLink(t *testing.T) {
	car := Car{ID: "A", Leave: -85, FailRate: 5}
	cfg := defaultConfig()
	cfg.LeaveFor = 2 * time.Second
	d := &daemon{cfg: cfg, serving: &car, m: newMetrics()}
	start := time.Now()
	fails := 2840
	for i := 0; i < 120; i++ {
		if i%3 == 0 { // a stray failure every few seconds
			fails++
		}
		now := start.Add(time.Duration(i) * time.Second)
		d.readFail(map[string]string{"tx_failed": itoa(fails)}, now)
		if dec := d.decideLeave(-70, now); dec.why != "" {
			t.Fatalf("fired on a healthy link at sample %d (rate %d/s): %s", i, d.failPerSec, dec.why)
		}
	}
}

// Counters restart when a station re-associates. A backwards jump is not a
// failing link, and must not be read as a huge failure rate.
func TestFailRateIgnoresCounterRestart(t *testing.T) {
	if _, ok := failRate(2930, 0, time.Second); ok {
		t.Error("a counter reset to 0 was treated as a valid rate")
	}
	if _, ok := failRate(-1, 50, time.Second); ok {
		t.Error("the first reading was treated as a valid rate")
	}
	if _, ok := failRate(10, 20, 0); ok {
		t.Error("zero elapsed time was treated as a valid rate")
	}
	if r, ok := failRate(2848, 2930, 8*time.Second); !ok || r != 10 {
		t.Errorf("want 10/s over 8s, got %d (ok=%t)", r, ok)
	}
}

// readFail must not clear a failing link's evidence when one `iw` call fails
// and the counter is simply absent.
func TestReadFailKeepsStateWhenCounterMissing(t *testing.T) {
	d := &daemon{}
	now := time.Now()
	d.readFail(map[string]string{"tx_failed": "100"}, now)
	d.readFail(map[string]string{"tx_failed": "180"}, now.Add(time.Second))
	if d.failPerSec != 80 {
		t.Fatalf("want 80/s, got %d", d.failPerSec)
	}
	d.readFail(nil, now.Add(2*time.Second)) // iw failed: no counters at all
	if d.failPerSec != 80 {
		t.Errorf("a missing counter cleared the rate: got %d, want it held at 80", d.failPerSec)
	}
}

// The relaxed rejoin may only ever be stricter than the configured one. An
// easier threshold let the box rejoin a car it had just left while still
// driving away, then cling on at 1 Mb/s (2026-11-11, F22).
func TestRelaxedRejoinNeverEasierThanConfigured(t *testing.T) {
	cars := []Car{{ID: "A", Join: -80, Leave: -85, Rejoin: -77}}
	// base -76 => max(base-3, …) = -79, which is easier than Rejoin -77.
	got := relaxRejoin(cars, map[string]int{"A": -79})
	if got[0].Rejoin != -77 {
		t.Errorf("relaxed rejoin went easier than configured: got %d, want -77", got[0].Rejoin)
	}
	// A stricter relaxed threshold must still be honoured.
	got = relaxRejoin(cars, map[string]int{"A": -73})
	if got[0].Rejoin != -73 {
		t.Errorf("a stricter relaxed rejoin was dropped: got %d, want -73", got[0].Rejoin)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// A car that was just left must not be rejoined on signal alone. Measured on
// the F22 departure: twelve seconds after a leave the signal had recovered to
// -76 dBm while the car was still driving away, and a level-based rule let it
// straight back in.
func TestRejoinHoldOff(t *testing.T) {
	cars := []Car{{ID: "A", Join: -80, Rejoin: -77, Leave: -85}, {ID: "B", Join: -80, Rejoin: -77, Leave: -85}}
	now := time.Now()
	left := map[string]time.Time{"A": now.Add(-5 * time.Second)}

	got := holdOff(cars, left, now, 20*time.Second)
	if len(got) != 1 || got[0].ID != "B" {
		t.Errorf("A left 5s ago and was not held off: %+v", ids(got))
	}
	// Once the hold-off has passed it is a candidate again.
	if got := holdOff(cars, left, now.Add(30*time.Second), 20*time.Second); len(got) != 2 {
		t.Errorf("A still held off after the window: %+v", ids(got))
	}
	// Disabled, and the no-history case, must not filter anything.
	if got := holdOff(cars, left, now, 0); len(got) != 2 {
		t.Errorf("hold-off of 0 filtered cars: %+v", ids(got))
	}
	if got := holdOff(cars, nil, now, 20*time.Second); len(got) != 2 {
		t.Errorf("empty history filtered cars: %+v", ids(got))
	}
}

func ids(cs []Car) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.ID)
	}
	return out
}

// failRate truncated toward zero, which biased the rule late at exactly the
// thresholds learn.go produces: over a ~5 s window the quantum is ~5 failures,
// so a sustained rate just under a low learned floor never fired at all.
func TestFailRateRoundsRatherThanTruncating(t *testing.T) {
	// 14 failures over 5 s is 2.8/s. Truncation reported 2.
	if got, ok := failRate(0, 14, 5*time.Second); !ok || got != 3 {
		t.Errorf("failRate(0,14,5s) = %d, want 3 (2.8 rounded)", got)
	}
	// Rounding must not invent a rate either: 11/5s = 2.2 is still 2.
	if got, ok := failRate(0, 11, 5*time.Second); !ok || got != 2 {
		t.Errorf("failRate(0,11,5s) = %d, want 2 (2.2 rounded)", got)
	}
}

// The decision compares exactly, so the threshold does not get quantised by
// however long the window happens to be. This is the case that used to be
// impossible to trip: 2.8/s against a learned floor of 3 reported 2 and never
// fired, and every such sample also reset the sustain timer.
func TestFailRateAtLeastIsNotQuantisedByTheWindow(t *testing.T) {
	// 2.8/s is below a threshold of 3 -- exactly, and it must say so.
	if over, ok := failRateAtLeast(0, 14, 5*time.Second, 3); !ok || over {
		t.Errorf("14 over 5s = 2.8/s counted as >= 3/s")
	}
	// 15 over 5 s is exactly 3.0/s and must count: >= is the comparison the
	// caller documents.
	if over, ok := failRateAtLeast(0, 15, 5*time.Second, 3); !ok || !over {
		t.Errorf("15 over 5s = 3.0/s did not count as >= 3/s")
	}
	// The same true rate must give the same answer at any window length, which
	// is the property rounding alone does not provide. 3/s over a 3.2 s window
	// is 9.6 failures, so 10 is over and 9 is under -- at a window length that
	// no per-second integer can represent.
	if over, ok := failRateAtLeast(0, 10, 3200*time.Millisecond, 3); !ok || !over {
		t.Errorf("10 over 3.2s = 3.125/s did not count as >= 3/s")
	}
	if over, ok := failRateAtLeast(0, 9, 3200*time.Millisecond, 3); !ok || over {
		t.Errorf("9 over 3.2s = 2.81/s counted as >= 3/s")
	}
}

// The guards have to behave like failRate's: a restarted counter is not a
// failing link, and there is nothing to compare without elapsed time.
func TestFailRateAtLeastGuards(t *testing.T) {
	for _, tc := range []struct {
		name      string
		prev, cur int
		elapsed   time.Duration
		threshold int
	}{
		{"counter went backwards", 100, 5, 5 * time.Second, 3},
		{"no elapsed time", 0, 50, 0, 3},
		{"negative previous", -1, 50, 5 * time.Second, 3},
		{"no threshold", 0, 50, 5 * time.Second, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if over, ok := failRateAtLeast(tc.prev, tc.cur, tc.elapsed, tc.threshold); ok || over {
				t.Errorf("got over=%v ok=%v, want false/false", over, ok)
			}
		})
	}
}

// A high rate over a short window must not overflow the cross-multiplication.
func TestFailRateAtLeastDoesNotOverflow(t *testing.T) {
	if over, ok := failRateAtLeast(0, 1<<30, time.Second, 1); !ok || !over {
		t.Error("a very large failure count did not compare as over the threshold")
	}
}
