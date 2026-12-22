#!/bin/sh
# Pre-commit guard: refuse to commit the cars' PSKs or SSID digits (the SSID
# digits are the end of the VIN). Values come from secrets/carplay.env, which
# is gitignored. Install: ln -sf ../../scripts/check-secrets.sh .git/hooks/pre-commit
set -eu
ENV=$(git rev-parse --show-toplevel)/secrets/carplay.env
# only added lines: removing a secret must be allowed
staged=$(git diff --cached -U0 | grep "^+" | grep -v "^+++" || true)
bad=0

# MACs, which this repo's own rules have always excluded ("put the PSK, VIN,
# SSID digits and MACs in secrets/, never here" -- docs/test-log.md) and which
# nothing enforced. wiki-sync.sh scrub-gates MAC-shaped strings, but only for
# wiki/, so docs/ and the Go sources were never covered. The cost, found
# 2026-12-15: a phone's MAC, a head unit's BSSID, the box's own radio MAC and
# TWO neighbours' APs had been committed across docs/test-log.md,
# recon/airtime/airtime_test.go and carplayd/logvolume_test.go -- the last of
# those added the same day, copied straight out of a production log into a test.
#
# Runs before the PSK check and outside its secrets/ guard, because this one
# needs no secrets file to work and must not be skipped on a fresh clone.
#
# Allowlisted prefixes are the documentation and test fixtures: 02:00: is the
# locally-administered range used throughout the emulator and unit tests,
# aa:bb:cc: and 6a:1f: are placeholders, ff:ff:ff:ff:ff:ff is broadcast, and
# bc:30:7e:00:00:xx is a deliberately zeroed head-unit fixture (a real OUI,
# which identifies a manufacturer and not a device, with a synthetic tail).
macs=$(printf "%s" "$staged" | grep -oiE "([0-9a-f]{2}:){5}[0-9a-f]{2}" | tr "A-Z" "a-z" | sort -u \
	| grep -vE "^(02:00:|aa:bb:cc:|6a:1f:|ff:ff:ff:ff:ff:ff|bc:30:7e:00:00:)" || true)
if [ -n "$macs" ]; then
	echo "check-secrets: staged changes add MAC addresses:" >&2
	printf "  %s\n" $macs >&2
	echo "MACs do not belong in this public repo -- not the cars', not the phones', and" >&2
	echo "least of all the neighbours'. Substitute a 02:00:00:00:xx:yy fixture; role" >&2
	echo "classification is by set membership, not OUI, so tests do not care." >&2
	bad=1
fi

# SSID digits, by pattern rather than by value. The value-based check below
# needs secrets/carplay.env and is therefore a no-op in exactly the clone that
# does the committing -- which is how car B's real SSID went into
# docs/test-log.md on 2026-12-17 and stayed public for four days. The
# same gap had already let a PSK be written into the same file minutes earlier
# the same session; that one was caught by eye, this one was not.
#
# The SSID digits are the end of the VIN, so they are not merely an identifier.
# Allowlisted are the documentation fixtures actually in use: BMW00000-BMW00003
# and BMW12345. Anything else is assumed real.
ssids=$(printf "%s" "$staged" | grep -oE "BMW[0-9]{5}" | sort -u \
	| grep -vE "^BMW(0000[0-3]|12345)$" || true)
if [ -n "$ssids" ]; then
	echo "check-secrets: staged changes add car SSID digits:" >&2
	printf "  %s\n" $ssids >&2
	echo "The SSID digits are the end of the VIN. Use a BMW00001/BMW00002 fixture;" >&2
	echo "docs/test-log.md says to keep them in secrets/, never in the repo." >&2
	bad=1
fi

[ -f "$ENV" ] || exit $bad
while IFS= read -r v; do
	[ -n "$v" ] || continue
	if printf "%s" "$staged" | grep -q -F -- "$v"; then
		echo "check-secrets: staged changes contain a car PSK or SSID digits (${v%"${v#???}"}***)" >&2
		bad=1
	fi
done <<EOF2
$(sed -n "s/^CAR_[AB]_PSK='\(.*\)'.*/\1/p; s/^CAR_[AB]_SSID='BMW\([0-9]*\) .*/\1/p" "$ENV")
EOF2
exit $bad
