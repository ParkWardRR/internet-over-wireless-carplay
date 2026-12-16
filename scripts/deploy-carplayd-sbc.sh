#!/bin/sh
# Deploy carplayd to garage-sbc (Debian 12, brcmfmac, NetworkManager), from the
# Mac. Builds on build-host, copies the arm64 binary over, writes /etc/carplayd.conf
# from secrets/carplay.env, takes wlan0 away from NetworkManager, removes the
# interim carplay-box.sh setup and starts carplayd.service.
#
#   scripts/deploy-carplayd-sbc.sh            deploy / update
#   scripts/deploy-carplayd-sbc.sh rollback   back to carplay-box.sh (NetworkManager)
#
# The configured thresholds are only a cold-start fallback: with learn = on the
# box measures each car's own healthy band and derives join/leave/rejoin from
# it, which is the only workable answer behind a cinderblock wall where parked
# and dying signal overlap (docs/findings.md).
#
# Keep this heredoc as the single source of truth for the box's config. It was
# edited by hand once, which left the running box with settings this script did
# not know how to write -- so the next run of the script would have silently
# reverted them.
set -eu
HERE=$(cd "$(dirname "$0")/.." && pwd)
SBC=${SBC:-user@garage-sbc.local}
BUILD=${BUILD:-user@build-host.local}
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

if [ "${1:-}" = rollback ]; then
	ssh "$SBC" 'sudo systemctl disable --now carplayd 2>/dev/null; sudo /usr/sbin/nft delete table inet carplayd 2>/dev/null; sudo rm -f /etc/NetworkManager/conf.d/90-carplayd.conf; sudo nmcli general reload; sudo nmcli dev set wlan0 managed yes; cd ~/carplay-poc && sudo ./carplay-box.sh install'
	exit 0
fi

. "$HERE/secrets/carplay.env"
[ -n "${CAR_B_SSID:-}" ] && [ -n "${CAR_B_PSK:-}" ] && [ -n "${CAR_A_SSID:-}" ] && [ -n "${CAR_A_PSK:-}" ] \
	|| { echo "secrets/carplay.env needs CAR_A_* and CAR_B_*" >&2; exit 1; }

# The defaults above are scrubbed placeholders, because this repo is public.
# Left as-is they do not fail: rsync blocks trying to resolve a .local name that
# does not exist, the script prints "building on build-host..." and then nothing
# for minutes, and it looks exactly like a slow cross-compile. Fail now instead.
for v in SBC BUILD; do
	eval "h=\$$v"
	case "$h" in
	*@garage-sbc.local | *@build-host.local | user@*)
		echo "$v is still the placeholder '$h'." >&2
		echo "Set real hosts in secrets/carplay.env (gitignored, sourced below) or on the command line:" >&2
		echo "  SBC=<user@host> BUILD=<user@host> $0" >&2
		exit 1
		;;
	esac
done

echo "building on build-host..."
rsync -a --delete --exclude secrets/ --exclude .git/ --exclude emu/out/ --exclude 'ios/CarNetProbe/*.xcodeproj' \
	"$HERE/" "$BUILD:builds/carplay-deploy/"
# scripts/release.sh, not a bespoke build line: whatever lands on the box has to
# be reproducible from the tree, and it gofmt/vet/race-tests before it builds.
ssh "$BUILD" 'cd ~/builds/carplay-deploy && mkdir -p out && rm -f out/carplayd-linux-arm64 && scripts/release.sh carplayd > out/deploy-build.log 2>&1; s=$?; tail -3 out/deploy-build.log; [ $s -eq 0 ] && [ -s out/carplayd-linux-arm64 ]' || { echo "build failed on $BUILD (see ~/builds/carplay-deploy/out/deploy-build.log); nothing deployed" >&2; exit 1; }
scp -q "$BUILD:builds/carplay-deploy/out/carplayd-linux-arm64" "$TMP/carplayd"

# The F32 is car B in secrets (BMW#####), the F22 car A (BMW#####); carplayd
# calls the F32 "A" (priority) and the F22 "B".
#
# CAR_RATE caps each car link's egress (carplayd `rate`). Measured on the F22,
# 2026-11-16: uncapped, saturating the box made the head unit drop CarPlay and
# need a hard reset; at 2mbit the same load held with no disconnect. Both cars
# get it -- same head unit family, and only the F22 was actually measured.
# Set CAR_RATE=off in secrets/carplay.env to disable.
CAR_RATE="${CAR_RATE:-2mbit}"
umask 077
cat > "$TMP/carplayd.conf" <<CONF
# Unused when every car names its own radio below, and kept off a bare phyN
# on purpose: USB probe order decides that numbering, so the onboard radio
# was phy0 before the dongles and phy1 after. docs/usb-radios.md
phy = ${CAR_A_PHY:-phy0}
sta = ${CAR_A_STA:-wlan0}
uplink = eth0
nat66 = nft
firewall = nft
events = /var/lib/carplayd/events.log
survey = ${SURVEY:-2s}
# Leave while the link is still usable; a missed goodbye strands the phone
# at most 12 s (3 x the 4 s max RA interval).
leave_for = 2s
router_lifetime = 12s
metrics = :9111

# Both cars sit on channel 11, so the idle radio sweeps the exact channel the
# other one is serving a live CarPlay session on, from an antenna inches away.
# Raised from the built-in 8 to 30 on 2026-11-25 as an experiment, after the
# F32 lost its link five times in a week -- every one preceded by beacon loss
# at -56..-62 dBm with zero tx failures, i.e. the head unit's AP going quiet
# while our link to it was perfect. The box cannot fix that, but its own
# co-channel scanning is the one way it might be contributing, and that has
# never been measured.
#
# Cost: a second car takes ~30 s to discover instead of ~8 s. Acceptable while
# the two cars have still never been in the garage at the same time.
#
# To judge it, count beacon losses per car per day before and after. Read the
# events file, NOT the journal: /var/log is a 47 MB zram disk and journald is
# capped at 20 MB, which held about 13 hours of this box. The obvious command
# is a trap -- `--since '7 days ago'` silently returns only what survived
# rotation, so it answers with a small plausible number and no warning. That is
# how the first attempt to read this experiment, on 2026-12-15, got "cara 0,
# carb 3" out of 13 hours and nearly filed it as a result.
#   zcat -f /var/lib/carplayd/events.log* | grep -c 'cara CTRL-EVENT-BEACON-LOSS'
# and check the span you actually have before trusting any count:
#   zcat -f /var/lib/carplayd/events.log* | sed -n '1p;$p' | cut -c1-19
#
# Baseline for the week to 2026-11-25: cara 5 (5 fatal), carb 153 (2 fatal).
# Set COCHANNEL=1 to disable the backoff entirely (the control arm). If cara's
# count does not move, put this back to 8 -- the head unit owns it alone.
#
# Status 2026-12-15: the 2026-11-25 arm cannot be recovered -- rotation
# discarded everything before 2026-12-08 while the BSS-churn flood was still
# 99.58% of the log. What survived of it is one week at backoff 30: cara 347
# beacon losses over 2.28 connected hours (152/connected-hour, 36 sessions),
# carb 12 over 0.41 h (29/connected-hour).
#
# THE CONTROL ARM IS RUNNING, started 2026-12-15T11:57:21-0800. The default below
# is 1 -- the backoff fully off, every hunt tick scanning, ~7% co-channel duty
# cycle -- and NOT 30, deliberately: a redeploy that silently restored the
# treatment arm mid-experiment is exactly how the last attempt was lost. 1 vs 30
# is a 30x contrast in scan duty cycle, the widest this box can produce; 8 vs 30
# was never going to be readable.
#
# Judge it with the events file, not the journal, and check the span first:
#   zcat -f /var/lib/carplayd/events.log* | grep -c 'cara CTRL-EVENT-BEACON-LOSS'
#   zcat -f /var/lib/carplayd/events.log* | sed -n '1p;$p' | cut -c1-19
# Normalise by connected time, not per day: the arms will not have equal
# exposure, and the 2026-11-25 baseline's failure to do this is half of why it
# could not be read.
#
# When the arm ends, set this back to 30 or 8 and say so here with the date.
cochannel_backoff = ${COCHANNEL:-1}

# DEBUG=on during a drive assessment: every wpa event, scan, station dump,
# neighbour table and leave decision. Off by default -- it writes roughly a
# line a second per car, which is a lot of SD card for a box left running.
debug = ${DEBUG:-off}

# Thresholds are learned per car from how each link actually behaves. Absolute
# dBm cannot be fixed here: the box sits behind a cinderblock wall 6-11 ft from
# the cars, so parked and dying signal overlap, and every number moves when a
# car parks somewhere new or a radio is swapped. The values below are the
# fallback used until a car has 120 healthy samples.
learn = ${LEARN:-on}
state = /var/lib/carplayd/learned.json
${NAT64:+
# DNS64/NAT64, so a phone on a car link can reach IPv4-only hosts on the home
# LAN. The prefix is out of our own space, never 64:ff9b::/96, which RFC 6052
# 3.1 forbids for the RFC 1918 targets these all are. nat64_allow is an
# allowlist, one /128 per host in the ruleset, so widening the hole into the
# home LAN is a config change and never an accident. Needs a translator
# (tayga) and a DNS64 resolver (unbound) on the box: docs/ipv4-options.md.
nat64 = $NAT64}
${NAT64_ALLOW:+nat64_allow = $NAT64_ALLOW}

[car A]
ssid = $CAR_B_SSID
psk = $CAR_B_PSK
channel = 11
priority = 1
join = -80
leave = -85
rejoin = -77
# 2026-11-18: 6 dB was inside the ordinary parked swing at this spot, so the
# trend rule kept abandoning a car that was sitting right there. Measured that
# evening: the F32 parked between -50 and -63 (13 dB of normal wander) and the
# box left 21 s after connecting, "leave A -60 trend base=-51", then could not
# rejoin because a trend leave demands base-3 = -54 to come back. A real
# departure from this garage is a cliff, not a fade -- -60 to -81 in three
# seconds -- so 18 dB still catches it with seconds to spare.
drop = 18
rate = $CAR_RATE
${CAR_A_PHY:+phy = $CAR_A_PHY}
${CAR_A_STA:+sta = $CAR_A_STA}

[car B]
ssid = $CAR_A_SSID
psk = $CAR_A_PSK
channel = 11
prefix = fd5c:ba1e:f32:b::/64
join = -80
leave = -85
rejoin = -77
# 2026-11-18: 6 dB was inside the ordinary parked swing at this spot, so the
# trend rule kept abandoning a car that was sitting right there. Measured that
# evening: the F32 parked between -50 and -63 (13 dB of normal wander) and the
# box left 21 s after connecting, "leave A -60 trend base=-51", then could not
# rejoin because a trend leave demands base-3 = -54 to come back. A real
# departure from this garage is a cliff, not a fade -- -60 to -81 in three
# seconds -- so 18 dB still catches it with seconds to spare.
drop = 18
rate = $CAR_RATE
${CAR_B_PHY:+phy = $CAR_B_PHY}
${CAR_B_STA:+sta = $CAR_B_STA}
CONF

# NetworkManager must not claim any radio carplayd drives. That means the STA
# netdevs it creates *and*, with USB radios, the default wlx<mac> vif the
# driver makes at probe time (NM_EXTRA_UNMANAGED in secrets/carplay.env).
# This file used to be written inline as just wlan0, which silently un-managed
# the dongles on the next deploy and broke them: docs/usb-radios.md.
NM_UNMANAGED="interface-name:wlan0"
for i in "${CAR_A_STA:-}" "${CAR_B_STA:-}"; do
	[ -n "$i" ] && NM_UNMANAGED="$NM_UNMANAGED;interface-name:$i"
done
for i in ${NM_EXTRA_UNMANAGED:-}; do
	NM_UNMANAGED="$NM_UNMANAGED;interface-name:$i"
done
printf "[keyfile]\nunmanaged-devices=%s\n" "$NM_UNMANAGED" > "$TMP/90-carplayd.conf"

# Name the radios by MAC. Hardware.md has said "name them by MAC address with a
# udev rule, not by probe order" since 2026-11-14, and no such rule was ever
# written -- the names were set by hand once and survived only because the
# dongles stayed plugged in. On 2026-12-15 at 16:47 the car-b dongle
# re-enumerated and came back as phy5, and carplayd then crash-looped on
#   setup carb: iw phy car-b interface add carb: No such file or directory (-2)
# with both dongles sitting there healthy. Generated here from secrets, never
# committed: MACs do not go in this repo.
: > "$TMP/70-carplayd-radios.rules"
printf '# carplayd: name the CarPlay client radios by MAC, not probe order.\n# A re-plug otherwise returns as phyN and carplayd cannot create its STA.\n' >> "$TMP/70-carplayd-radios.rules"
for pair in "${CAR_A_MAC:-}:${CAR_A_PHY:-}" "${CAR_B_MAC:-}:${CAR_B_PHY:-}"; do
	mac=${pair%:*}
	phy=${pair##*:}
	[ -n "$mac" ] && [ -n "$phy" ] || continue
	printf 'SUBSYSTEM=="ieee80211", ACTION=="add", ATTR{macaddress}=="%s", PROGRAM="/usr/sbin/iw phy %%k set name %s"\n' "$mac" "$phy" >> "$TMP/70-carplayd-radios.rules"
done
if [ "$(wc -l < "$TMP/70-carplayd-radios.rules")" -lt 3 ]; then
	echo "warning: no CAR_A_MAC/CAR_B_MAC in secrets/carplay.env -- radio names will not survive a re-plug" >&2
fi

scp -q "$TMP/carplayd" "$TMP/carplayd.conf" "$TMP/90-carplayd.conf" "$TMP/70-carplayd-radios.rules" "$HERE/carplayd/dist/carplayd.service" "$SBC:/tmp/"
ssh "$SBC" 'set -e
# carplayd isolates the car link and NATs with its own nftables table.
[ -x /usr/sbin/nft ] || sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -q nftables >/dev/null
sudo install -m 755 /tmp/carplayd /usr/local/sbin/carplayd
sudo install -m 600 /tmp/carplayd.conf /etc/carplayd.conf
sudo install -m 644 /tmp/carplayd.service /etc/systemd/system/carplayd.service
sudo install -m 644 /tmp/90-carplayd.conf /etc/NetworkManager/conf.d/90-carplayd.conf
# Radio names by MAC, so a re-plug does not return as phyN and strand carplayd.
sudo install -m 644 /tmp/70-carplayd-radios.rules /etc/udev/rules.d/70-carplayd-radios.rules
sudo udevadm control --reload-rules
# Lab survey writes ~1 line per car per 10 s: rotate daily, keep 30 days.
# On the SD card, not /var/log: Armbian keeps /var/log in RAM (zram), which
# a power cut loses.
#
# 14 was not 14 days. Measured on the box 2026-12-15 by reading the first and
# last timestamp of all 15 retained files: they spanned 2026-12-08 to the
# present, because something rotates a second time at an irregular hour most
# days on top of the midnight timer, so the count buys half the days it names.
# Two weeks of the cochannel_backoff experiment had already been thrown away by
# the time anyone went to read it. 30 is the same window the comment always
# claimed, at a volume the BSS-churn fix (daemon.go, huntChatter) cut ~200x.
sudo mkdir -p /var/lib/carplayd; [ -f /var/log/carplayd.events ] && sudo sh -c "cat /var/log/carplayd.events >> /var/lib/carplayd/events.log && rm /var/log/carplayd.events" || true
printf "/var/lib/carplayd/events.log {\n\tdaily\n\trotate 30\n\tcompress\n\tdelaycompress\n\tmissingok\n\tnotifempty\n\tcopytruncate\n}\n" | sudo tee /etc/logrotate.d/carplayd >/dev/null
rm -f /tmp/carplayd /tmp/carplayd.conf /tmp/90-carplayd.conf /tmp/70-carplayd-radios.rules /tmp/carplayd.service
/usr/local/sbin/carplayd -c /etc/carplayd.conf -check >/dev/null 2>&1 || sudo /usr/local/sbin/carplayd -c /etc/carplayd.conf -check | tail -3
[ -x ~/carplay-poc/carplay-box.sh ] && (cd ~/carplay-poc && sudo ./carplay-box.sh uninstall) || true
sudo nmcli general reload; sudo nmcli dev set wlan0 managed no 2>/dev/null || true
sudo systemctl daemon-reload
sudo systemctl enable carplayd >/dev/null 2>&1
sudo systemctl restart carplayd
sleep 3
systemctl is-active carplayd
sudo tail -4 /var/lib/carplayd/events.log | sed -E "s/BMW[0-9]{5}/BMW#####/g"
sudo /usr/sbin/nft list table inet carplayd | grep -cE "reject|drop|masquerade" | sed "s/^/nft rules: /"
curl -s localhost:9111 | grep -E "^carplayd_(serving|signal|phones|upstream)"'
echo "deployed. rollback: $0 rollback"
