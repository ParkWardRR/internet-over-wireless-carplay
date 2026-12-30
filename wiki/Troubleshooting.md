# Troubleshooting

Symptom first. Each entry says how to tell, and what it actually is.

## Maps does nothing, but the box looks perfect

**By far the most common.** The box reports a healthy link, packets are flowing, and your apps behave as if there is no connection.

**Cause:** iOS gives a CarPlay network the lowest service rank. Background daemons use it; applications do not. On one instrumented drive 1.36 MB moved through the box and no user-facing app touched a byte.

**Fix:** on the phone, Settings → Wi-Fi → the car's network → **Check For Internet Access** → turn on **Use For Internet**.

**Confirm it:**

```sh
sudo nft list counters table inet carplayd
```

`probe_<car>` is the traffic iOS sends to validate the network. Zero means the tap has not landed. The daemon also logs `phone_unvalidated` with the fix in the message, and `validated` once real traffic appears.

**It comes back after a car restart.** After the first tap iOS mostly re-validates by itself across short absences (4–24 seconds, measured), but a real restart needs the tap again. Treat the tap as required and the automatic re-check as a bonus.

## "Use For Internet" is missing, or the toggle does nothing

**Check whether the box is actually serving that car before touching anything on the phone.** The toggle is the *last* link in a chain, and nothing you do in iOS Settings can substitute for the earlier ones:

1. the box completes the WPA2 4-way handshake with the car
2. carplayd serves it — link up, IPv6 ULA prefix advertised by RA, NAT and firewall wired
3. the phone takes a SLAAC address in that prefix
4. iOS's **Check For Internet Access** reaches `captive.apple.com` over the car network
5. only then does **Use For Internet** appear

If step 1 or 2 has not happened there is no route on that network for iOS to validate, so the toggle has nothing to switch on and will not appear. The *Check For Internet Access* button is always shown regardless — iOS does not hide it — so its presence tells you nothing. Tapping it simply fails.

**Tell them apart in one command:**

```sh
curl -s localhost:9111/metrics | grep -E 'carplayd_serving|phone_probe_bytes|carplayd_upstream'
```

- `carplayd_serving{car="X"} 0` → the box is not on that car. The phone is not the problem; fix the join first. A car that is in range but never connects is usually the handshake being rejected — see *The client never associates*.
- `serving 1`, `phone_probe_bytes 0` → the box is there and the tap has not landed. This is the case the first entry on this page is about.
- `carplayd_upstream 0` → the box has the car but no internet behind it, so the check cannot pass however many times you tap.

Hit live on 2026-12-29 in the F32, which had not authenticated since 2026-12-15: `serving{car="A"}` and both byte counters were flat zero, and the toggle could not appear. Reported as a toggle fault; it was the handshake, two layers down.

## CarPlay audio stutters when I use the internet hard

**Cause:** everything is relayed by the head unit, so your download crosses the air twice and competes with CarPlay's own stream — and the head unit's relay collapses well before the Wi-Fi does.

**Fix:** cap the box's traffic toward the car. The default is 2 Mbit/s. If it still stutters, lower it rather than raise it.

**Do not** raise the cap because the channel looks idle. It does look idle; it is not the constraint. See [[Bandwidth and Airtime]].

## CarPlay disconnected completely and will not re-pair

**Cause:** sustained saturation. Measured: the head unit dropped CarPlay and needed a **hard reset** to pair again.

**Fix:** reset the head unit, then make sure the cap is on before loading the link again. Never run a saturation test on a live car with the cap off.

## Websites that work on cellular fail on the car link

**Cause:** our path is IPv6-only, and some sites have no IPv6 at all. Reddit's main site is one. Those need DNS64 + NAT64 — a translator — and if anything blocks the translated addresses, DNS answers perfectly and nothing connects.

**Two real failure modes, both hit here:**

1. **The firewall rejected the translated addresses.** The synthesised prefix sits inside the private IPv6 range that the isolation rules reject, so every IPv4-only *public* site was refused while only a few named hosts were allowed. Symptom: DNS resolves, connections hang.
2. **IPv4 forwarding was switched off.** The translator did its job perfectly and the kernel dropped every translated packet. Symptom: identical to the above, and the box itself can reach the site fine.

**Check:**

```sh
sysctl net.ipv4.ip_forward          # must be 1 for NAT64 to work at all
sudo nft list counters table inet carplayd | grep -A1 nat64
```

A nonzero NAT64 counter means a phone really reached public IPv4 through the translator.

## The box keeps joining and leaving the same car

**Cause, if the signal is strong:** a learned threshold that became too eager. If a car parks much closer than usual, a threshold derived relative to that strong signal can fire on perfectly ordinary variation.

This is fixed — a learned threshold may now be *more patient* than configured, never more eager — but if you see it, check the events log for `leave` lines at a healthy signal.

**Workaround:** set `learn = off` to fall back to the configured numbers, and restart.

## The capture recorded nothing

**Cause:** the USB adapter stops receiving in monitor mode while the interface stays up. The process keeps running happily with nothing to read.

The tools now detect this: a run of silence on a channel that always has neighbours is treated as a stall, logged once, and the interface is rebuilt. If you are using something else, add that check — "no frames" and "quiet channel" are not the same thing.

## carplayd will not start: "iw phy car-b interface add carb: No such file or directory"

**Cause:** the dongle re-enumerated and came back as `phyN`, so the name
carplayd is configured to use no longer exists. Both radios are healthy and
plugged in; only the *name* is gone. The daemon then crash-loops, restarting
every ~2 s, having already logged `upstream ok` and `firewall` — so the events
log looks like a working box right up to the failure.

```sh
ls -l /sys/class/ieee80211/       # expect car-a and car-b, not phy5
lsusb | grep -i atheros           # the dongles are almost certainly still there
```

**Recover:**

```sh
sudo systemctl stop carplayd
# drop the default vif the driver made at probe time, or the rename is refused
for i in $(ls /sys/class/ieee80211/phy5/device/net/); do sudo iw dev "$i" del; done
sudo iw phy phy5 set name car-b
sudo systemctl start carplayd
```

**Prevent:** `/etc/udev/rules.d/70-carplayd-radios.rules` names each radio by
MAC, and the deploy writes it from `CAR_A_MAC`/`CAR_B_MAC` in
`secrets/carplay.env`. Check it is actually there —

```sh
sudo udevadm test --action=add /sys/class/ieee80211/car-b 2>&1 | grep "set name"
```

Measured 2026-12-15: *Hardware* had advised naming radios by MAC with a udev
rule since 2026-11-14 and **no such rule existed**. The names had been set by
hand once and survived only because nothing had been unplugged since. At 16:47
the car-b dongle re-enumerated as `phy5` and the box was down until it was
renamed.

## The client never associates, and the log blames the driver

**Cause:** a masked `wpa_supplicant.service`. It is easy to mask in a
service-hardening pass, where it looks like an unused daemon, and the failure
then describes the radio instead of the real problem. NetworkManager logs:

```
... driver supports Access Point (AP) mode
... Couldn't initialize supplicant interface: Failed to D-Bus activate wpa_supplicant service
```

the second line five times, then gives up. The radio is healthy throughout —
firmware loads, no rfkill, and the driver advertises AP mode in the line right
above, which is what makes this read as a driver fault.

```sh
systemctl is-enabled wpa_supplicant.service
```

**Do not use `command -v wpa_supplicant` to check this.** A non-login SSH
session has no `/usr/sbin` in `PATH`, so an installed binary looks missing and
sends you after a packaging problem that does not exist. Use `dpkg -s` or the
`systemctl` check above.

Measured on a Raspberry Pi class box, not in a car.

## Reading the daemon's log

```sh
sudo tail -f /var/lib/carplayd/events.log
```

| Event | Meaning |
|---|---|
| `seen` / `select` / `connected` | found a car, chose it, associated |
| `serving` | route advertised; the link is up |
| `shaped` | the traffic cap was applied |
| `validated` / `phone_unvalidated` | whether your apps can use it |
| `leave` / `goodbye` | leaving deliberately, with the route withdrawn |
| `link_lost … reason=3 … locally_generated=0` | **the head unit ended it** — usually the car being switched off |
| `hunt_backoff` | an idle radio is backing off so it stops disturbing a live link |
| `device_missing` / `device_gone` | the capture adapter vanished |

A `reason=3` loss at a strong signal is not a fault. That is what a head unit sends when it shuts down.

### Read the events file, not the journal

`/var/lib/carplayd/events.log` is on the SD card and rotates daily. The journal
is not a substitute: Armbian keeps `/var/log` on a small zram disk, and with
`SystemMaxUse=20M` the box held about **13 hours**.

That matters because the obvious command fails silently. `journalctl -u
carplayd --since '7 days ago'` does not warn that six of those days are gone —
it returns a small, plausible count. On 2026-12-15 that produced "cara 0,
carb 3" from 13 hours of data and was nearly filed as a week's result.

```sh
# the whole retained history, oldest first
sudo sh -c 'zcat -f /var/lib/carplayd/events.log.*.gz /var/lib/carplayd/events.log.1 /var/lib/carplayd/events.log'

# always check the span you actually have before trusting a count
sudo sh -c 'zcat -f /var/lib/carplayd/events.log*' | sed -n '1p;$p' | cut -c1-19
```

Before 2026-12-15 the retained window was far shorter than the `rotate 14` in
the logrotate config implied — about **7 days**, because something rotates a
second time at an irregular hour most days on top of the midnight timer, so the
count buys roughly half the days it names. It is now `rotate 30`. Measure the
span rather than trusting either number.

### Why the log used to be unreadable

Until 2026-12-15 the file was **99.58% neighbourhood scan churn**: measured
across every retained log, `CTRL-EVENT-BSS-ADDED` 55,857, `BSS-REMOVED` 55,850
and `WPS-AP-AVAILABLE` 23,631 out of 135,904 lines, against 359 `BEACON-LOSS`
and 50 each of `CONNECTED` and `DISCONNECTED`. They were written even with
`debug = off`.

The churn is deliberate and will not go away: carplayd sets
`bss_expiration_age=10` and `bss_expiration_scan_count=1` so that one missed
scan forgets an AP, without which a car that has driven off stays in
`SCAN_RESULTS` for minutes and gets re-selected. Every neighbour at the edge of
detection therefore drops and returns continuously. Those three events are now
rate-limited to one line per 30 s behind `debug`, carrying a
`xN_since_last` count. Nothing about a car was lost: `seen`, `sighting` and
`gone` are car-scoped, carry freq/signal/BSSID, and are logged unconditionally.
