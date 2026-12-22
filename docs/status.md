# Status: what we learned, tested, built, plan, open items

*At a glance is as of **2026-11-18**, read from the live box; the detail sections below still carry their 2026-11-03 dates and were revised after an external review ([review-response.md](review-response.md)).* Goal: Google Maps, and as much else as possible, on wireless CarPlay in the underground garage where there's no cellular. Two cars: the **F32** and the **F22 M240i** (SSIDs `BMW##### CarPlay`; the digits are VIN digits and stay in `secrets/`).

Claims are labelled: **measured** (on the car, phone or box), **source** (code or docs we read), **emulator** (hwsim, Linux stand-in hosts), **inferred**.

> **Resolve cars by SSID, never by letter.** `carplayd.conf`'s `[car A]` is the **F32** and `[car B]` is the **F22**; `secrets/carplay.env` uses the opposite convention. Every letter below is the config's.

## At a glance

| | |
|---|---|
| **Proven, F22** (`car B`) | **The whole path works, on the current two-radio build** (2026-11-14, measured): repeated associations on the `car-b` AR9271 at WPA2-PSK / ch 11, five `validated` events, and **44,327 packets / 6.2 MB forwarded** to the phone in one day. This closes *association on the new USB radios* and most of *F22 equivalence* |
| **Proven, F32** (`car A`) | An iPhone (iOS 27.0.1) on the CarPlay network used an added IPv6 gateway: *Check For Internet Access → Use For Internet*, then Google Maps search and routing, IPv4 settings unchanged (2026-11-02, P2, measured, on the old single-radio radvd setup). **Carried over to the two-radio build**: served and `validated` on its own AR9271 on 2026-11-16 and again on 2026-11-18, the second time **3.6 s after serving began** (`probe_pkts=7`). Both sessions were short — the 2026-11-18 one lasted 44 s and ended with the car being switched off |
| **Changed since** | **iOS mostly re-validates on its own after the first tap** (2026-11-14, measured). Across F22 sessions split by 15–29 min absences, `validated` returned **4–24 s** after serving resumed — too fast to be a human tap. **But not always**: two sessions the same morning stayed `phone_unvalidated` with **0 bytes** forwarded, and a real car restart still needs the tap (2026-11-11, car off 54 min). Treat the tap as required and the re-validation as a bonus |
| **Not yet proven** | **Both phones validated at the same time** (both cars have been served at once, but neither phone validated in that window) · **a long session on the F32** — its two validated sessions are 11 s and 44 s · cellular handoff timing on the real iPhone · EWS377 firmware reliability · two-box failover |
| **Running now** | **carplayd** on **garage-sbc** (an Orange Pi 4A, Allwinner T527, in the basement), **one radio per car**: two USB AR9271 dongles, `car-a` and `car-b`, so both cars *can* be served at once rather than time-shared ([usb-radios.md](usb-radios.md)). Driver and TUN had to be cross-built — the vendor kernel ships neither ([kernel-modules.md](kernel-modules.md)). Up since **11:57 on 2026-12-15** (the co-channel control arm, `cochannel_backoff = 1` — item 23); the log-volume fix went on at 11:11 the same morning, and before that it ran from 2026-11-25 20:34 with no unplanned restarts in between. Events to `/var/lib/carplayd/events.log`, rotated daily, **30 days kept** — it was 14, which in practice bought about 7 (open item 22) |
| **Answered since** | **What CarPlay actually costs**: 26.5% of the channel's airtime (median), 9.4 Mbit/s phone → head unit, measured from inside the car. ~20 Mbit/s of headroom remains after halving for the relay — **and it is not usable**, because the relay collapses at ~3.8 Mbit/s while airtime is still free. The bottleneck is the relay, not the air ([bandwidth.md](bandwidth.md)) |
| **Fixed since** | **NAT64 had never worked for any public address**: `net.ipv4.ip_forward` was **0**, so tayga translated correctly and the kernel dropped every translated packet. Presented as "Reddit doesn't work" with a healthy-looking box and a climbing counter. Enabled at runtime, persisted in `/etc/sysctl.d/`, and carplayd now sets it when `nat64` is configured with a read-back. Reddit over NAT64: **rc=200 in 0.24 s**; `nat64_public` 304 → 7101 packets in seconds (2026-11-16, measured) |
| **Fixed since** | **NAT64 only ever reached three hardcoded hosts.** The /96 is inside `fc00::/7`, which the isolation reject covers, so every IPv4-only *public* site was rejected while DNS64 cheerfully synthesised an address for it — including `gsp1.apple.com`, push and Mapbox, the hosts the README said NAT64 was for. Now: synthesised non-global IPv4 ranges rejected, the rest of the /96 accepted, allowlist still first. Deployed 2026-11-16, and **since used**: `nat64_public` **1,840 packets / 520 kB** since that restart, against a translator that had carried 3 outbound packets in its life before it (2026-11-18, measured) |
| **Fixed since** | **Our own traffic could take CarPlay down.** Saturating the box's path made the F22's head unit drop CarPlay entirely (hard reset to re-pair). An HTB egress cap on the car link (`rate = 2mbit`, 16-packet leaf) cut the worst round-trip to the phone from **2051 ms to 378 ms** and held 120 s of the same load with zero disconnects (2026-11-16, measured; needs a soak) |
| **Proven** | **Both cars, on this build.** Each served, and each **validated** by iOS so apps could use the link — F22 **11×** over three days, F32 **twice** (2026-11-16 17:32:08 `probe_pkts=6`, 2026-11-18 09:07:53 `probe_pkts=7`). Both also served **simultaneously** for 1m53s. Since the 2026-11-16 restart the firewall counts **15,292 packets / 3.50 MB** forwarded to the F22's phone and **4,222 / 1.26 MB** to the F32's |
| **Found since** | **The clean-leave rule is asleep on these radios.** `fail_rate` leaves on `tx_failed` climbing, which is what fixed the flat-signal departure — but `ath9k_htc` never implements that counter, so on the USB dongles it reads 0 forever. The log agrees: **8 leaves in the retained window, every one by a signal rule (`trend` or `threshold`), none by `failing`** (2026-11-18, measured). Departures are currently covered by the rules that were already known to miss a flat-signal death (open item 20) |
| **Fixed since** | **The log was 99.58% neighbours, and it had already destroyed an experiment.** Of 135,904 retained event lines, `CTRL-EVENT-BSS-ADDED` 55,857, `BSS-REMOVED` 55,850 and `WPS-AP-AVAILABLE` 23,631 — against 359 `BEACON-LOSS` and 50 each of `CONNECTED`/`DISCONNECTED`. They bypassed the hunt-chatter rate limit and were written even with `debug = off`, so rotation held about one week and the `cochannel_backoff` baseline set up on 2026-11-25 was gone before anyone read it. The churn is deliberate — `bss_expiration_age=10` makes one missed scan forget an AP, without which a departed car gets re-selected — so rate-limiting the log is the only lever. After the fix: **~1,164 lines/h → 0 in a measured 13-minute window**, both cars away (2026-12-15, measured) |
| **Found since** | **The co-channel backoff is still unjudged, and what survives argues against it.** The 2026-11-25 arm is unrecoverable. On the one comparable surviving week, normalised by exposure as the baseline never was: car A **152 beacon losses per connected-hour** (36 sessions, 2.28 h, averaging 3.8-minute sessions), car B **29**. Raising the backoff 8 → 30 was meant to *quieten* the idle radio and car A's absolute count went from 5 to 347. Confounded — different weeks, unnormalised baseline, parking unrecorded — so deliberately **not acted on**, but it is not the shape of a fix that worked, and it matches open item 7: the fault is the head unit's AP going quiet, not our scanning (open item 23) |
| **Fixed since** | **The box used to fail in silence for six days; now it names the cause in 28 seconds.** The F32's key went stale at 2026-12-15T15:51:54 and carplayd retried every ~7 s until 2026-12-21 — **1,665 failed handshakes, zero connects, the car at −46 dBm** — while the only outward sign was `select A` with no `connected A`. It was found by the owner noticing the car did not work, which is the one detection path this box exists to replace. carplayd now counts consecutive failed 4-ways and emits `psk_suspect` with the car, the count, the duration and the remedy (`psk_ok` on recovery), plus `carplayd_auth_failures_total{car}` and `carplayd_psk_suspect{car}`. Verified on the box **28 s after the restart** (2026-12-21, measured) |
| **Blocked, F32** (`car A`) | **Cannot associate at all since 2026-12-15 ~15:52 — the stored CarPlay password is the pre-rotation one.** Confirmed from the durable `events.log` on 2026-12-21: car A connected **12 times** up to 2026-12-15T14:53:36, the first `WRONG_KEY` is 15:51:54, and there have been **1,665 failures and no connects since**, with the car sighted 92 times today. The 14:53 success came *after* both of that morning's deploys, so the binary, the control arm and the udev rule are all exonerated. The AP theory was tested on 2026-12-17 with the car present and failing at −49 dBm, and it points back at the key, not the AP: the reason-15 deauth is **AP-originated** (no `locally_generated`), so the head unit itself runs the 4-way and times out on our message 2 — it is not refusing the client. SSID bytes match the beacon exactly, `psk` is a quoted passphrase rather than a precomputed PMK, and the PMKSA cache is empty, so every other PMK input is verified correct. **Car B completed its handshake on the same box minutes later** (`[PTK=CCMP GTK=TKIP]`), which clears carplayd, the driver and both radios. **Owner action, and nothing else unblocks it:** the new password from the iPhone into `secrets/carplay.env` as `CAR_A_PSK`, then redeploy. Until then the box burns ~8 log lines and one failed auth every 7 s against the head unit (open item 24) |
| **Next** | **Both phones validated at the same time.** In the simultaneous window neither validated, so only background traffic moved (386 kB and 216 kB). Also open: a session on the F32 longer than a minute, and a departure rule that works on these radios |

## What we learned

### The car (NBT EVO; the beacon/DHCP detail below is from the F32, the 2026-11-14 path result is the F22)

| Observation | Consequence |
|---|---|
| CarPlay Wi-Fi observed on **2.4 GHz, channel 11**, HT20, one stream | Box needs a 2.4 GHz STA that handles this AP's security, client-to-client IPv6 through the head unit, and reliable reconnects |
| Beacon offers WPA + WPA2, **TKIP group**, TKIP/CCMP pairwise (iOS: "Weak Security") | **Negotiated (both cars, 2026-11-03): WPA2-PSK, CCMP pairwise, TKIP group, Wi-Fi 4.** The box needs WPA2 with a TKIP group cipher allowed; WPA1 isn't used |
| DHCP **172.16.224.0/24, no router, no DNS**; head unit = AP at `.1` | No IPv4 internet path. **The link stays dual-stack**: car-local IPv4 plus our IPv6-only internet path |
| **802.11u Interworking Internet bit = 0**; no Apple Device IE | A box can't change the beacon; iOS 27 tests the network anyway |
| Head unit sent **no IPv6 RAs**; no head-unit SLAAC address seen in the P2 capture | Our RA was the only router. carplayd counts devices per prefix, so a change would show up |
| **A second client was allowed**, no client isolation | The box can join next to the phone. Phone ↔ box traffic is **relayed by the head unit**, so the box's car RSSI isn't the phone's path quality |
| Password: 10 random characters, **visible on iOS 27 without a jailbreak** (Settings → Wi-Fi → Edit → Known Networks → the car → Password) | Stored in `secrets/carplay.env` |
| F22: **channel 11**, same ciphers (carplayd, 2026-11-03), and on **2026-11-14 the full path** — phone validated, 6.2 MB forwarded. Its beacon and DHCP still haven't been decoded separately from the F32's | Both cars share channel 11. One ULA /64 per car; no IPv4 on car links |
| Real departure/return with carplayd (F32, 2026-11-03): parked −68…−82 dBm from garage-sbc, edge of range −86…−91; link lost at −89 | Leave −92 is too loose (no goodbye was sent); ≈ −85 would have been |

### The iPhone (iOS 27.0.1; measured unless noted)

- **Check For Internet Access** is a button that makes iOS probe the network. If the probe passes, a **Use For Internet** switch appears. With it on, the phone uses the car Wi-Fi for internet and, per Apple's on-screen text, falls back to cellular when that fails. It also exists on non-factory CarPlay receivers (DiPlay #393). "Introduced in iOS 27 beta 3" comes from one betaprofiles forum post and isn't independently confirmed.
- **iOS re-probes on its own after the first tap** (measured 2026-11-14, F22). Across serving sessions separated by 15–29 minutes of the car being absent, probe traffic reappeared **4–24 s** after the box resumed serving — no tap. The mechanism is not traced; all we observe is the probe. It is **not** reliable: two sessions the same morning produced no probe and forwarded 0 bytes, and a 54-minute car restart (2026-11-11) needed the tap.
- iOS accepted an **IPv6 route with a ULA prefix**: SLAAC, RDNSS, internet check. 134 of 135 frames were IPv6; HTTPS, QUIC and the phone's Tailscale all went through the box.
- **Why a CarPlay network normally carries no internet** (hypothesis, source: Apple's open-source configd/xnu): a `PrimaryRank = Never` service gets only a scoped default route, and *Use For Internet* lifts that. Not traced on the device.
- In the P2 capture the phone sent Router Solicitations at link-up. carplayd doesn't rely on later ones: periodic RAs every 3–4 s, plus an answer to a new device's MLD report.

### Prior art (source)

- **ksweber (Bimmerfest, Feb 2022) did it on an NBT EVO** with manual IPv4: an LTE router on the CarPlay Wi-Fi at `.254`, iPhone set to manual `.5`. Configure IP still exists on iOS 27 via Known Networks.
- We found **no public implementation of the IPv6 / iOS 27 route** in ~30 searches in 4 languages plus GitHub code search ([findings.md](findings.md)). Not finding one doesn't prove nobody has done it.
- How cars normally do it (Audi TSBs): "Wi-Fi pairing" cars run CarPlay over their own hotspot, internet included; "Bluetooth pairing" cars like the NBT EVO use a private CarPlay-only network.

### Standards we now follow (source)

| Rule | carplayd |
|---|---|
| RFC 4861: periodic RAs at a random [Min, Max]RtrAdvInterval, Min ≥ 3 s, Max ≥ 4 s; multicast RAs ≥ 3 s apart; RS answers delayed 0–0.5 s | One scheduler for every RA: 3–4 s random, 3 s spacing on all multicasts, RS answered by **unicast** (RFC 7772) after 0–0.5 s |
| RFC 8106: router lifetime 0 does **not** remove DNS servers; RDNSS lifetime 0 does | Withdrawal = router 0 + RDNSS 0 + preferred 0; RDNSS lifetime ≤ router lifetime (12 s vs 20 s) |
| RFC 4862 5.5.3e: hosts ignore valid-lifetime cuts below 2 h | Valid lifetime left alone; preferred 0 deprecates the address instead |
| Linux: with forwarding on, kernel RAs need `accept_ra=2` | Checked on garage-sbc: NetworkManager handles the uplink's RAs in userspace; the default route stays |

### Hardware and software (source unless noted)

| Fact | Source |
|---|---|
| **EWS377AP (IPQ8072A, ath11k): one STA per radio**, no firmware PNO scan; the 5 GHz radio is useless for these cars, so one car at a time per box. The community firmware's quick start names EWS377AP **v3**, ECW230v3 and EWS377-FIT; check the hardware revision before flashing | Linux ath11k source; ParkWardRR wiki |
| **NSS offload doesn't speed up finding/joining a car**, and NSS ECM doesn't offload NAT66 | qosmio/openwrt-ipq, ECM source |
| OpenWrt's wpa_supplicant rescans every 1 s while disconnected (patch 310 in the snapshot we built, r38011); its wpad builds lack autoscan/bgscan; `scan_list` limits scans | OpenWrt source at that revision |
| NetworkManager backs off to **one scan per 120 s** when idle | NM 1.42 source |
| garage-sbc's brcmfmac: single-channel scan **131–156 ms** vs full 3.9 s; no monitor mode | measured |
| odhcpd took 3.8–6.9 s to give a new emulated host the route, and with a ULA-only prefix advertises router lifetime 0 unless `ra_default 1` | emulator + source |
| Apple: `NEHotspotNetwork.fetchCurrent` gives SSID, BSSID, security type (entitlement + location permission). **No supported API for current Wi-Fi RSSI** | Apple docs, DTS forum reply |

### How we work (lessons)

- **Research agents fabricated quotes three times.** Everything in the docs was re-checked against a fetched source or the device.
- **The emulator found five carplayd bugs** before they reached a car. An outside review then found a sixth class of problem (standards compliance) that no scenario asserted. Scenarios now check the wire format too (ra-audit).
- **Secrets leaked once:** test PSKs and SSID digits sat in tracked files until the review. A pre-commit hook now blocks them — and earned its keep again on 2026-11-13, catching a real car SSID used as a test fixture in `recon/ieaudit`. The history was rewritten the same day, which removes them from future clones but cannot un-publish what was public for ten days. **A rewrite is not done when `git grep` across your own refs comes back clean:** only `main` had been force-pushed, so GitHub kept serving the unscrubbed history under two release tags for another day. Check the remote's refs, not the local ones.

## What we tested

| Where | What | Result |
|---|---|---|
| F32 + garage-sbc (P1) | Beacon decode, scan | 2.4 GHz ch 11, TKIP group, Interworking Internet = 0 |
| F32 + garage-sbc (P2) | ULA /64 RA + RDNSS + NAT66 (radvd), iPhone iOS 27 | ✅ Use For Internet, Maps works; 81 NAT66 flows, 11.5 MB; goodbye RA (router lifetime 0) seen on air. carplayd wasn't used |
| CarNet Probe on the iPhone | Path state, Wi-Fi-bound vs default probes, AAAA | Works at home; bound probe 38 ms |
| garage-sbc | carplayd deployed, hunting both cars; uplink route with forwarding on | Running; up since 2026-12-15 11:57 (co-channel control arm), no unplanned restarts |
| **F22 + garage-sbc, own radio (2026-11-14)** | Real parked sessions over a day: association, validation, forwarded traffic | ✅ **the current headline.** Repeated joins on `car-b` (WPA2-PSK, ch 11), 5 × `validated`, **44,327 packets / 6.2 MB** forwarded. Also: `validated` recurred 4–24 s after serving resumed across 15–29 min absences, with no tap |
| **F32 + garage-sbc, own radio (2026-11-16, 2026-11-18)** | Same | ◐ **served and validated twice, both times briefly.** 2026-11-16: `validated` 11 s before the car was switched off. 2026-11-18: served 09:07:50, `validated` 09:07:53 (`probe_pkts=7`), car off 09:08:34 — 44 s. Enough to prove the path on its own radio, not enough to prove it carries a drive |
| NAT64/DNS64 on the box (2026-11-13→18) | Five homelab names, then the public IPv4 internet, from a car link | ✅ **in use.** After the 2026-11-16 forwarding and isolation fixes the `nat64` tun has carried **51,215 packets in / 29.5 MB**, 0 errors and 0 drops, and `nat64_public` counts **1,840 packets** of public IPv4 reached through the /96. It was 3 outbound packets before. Not yet broken down per phone or per app |
| Emulator (OpenWrt r38011, kernel 6.18), rounds 1–2 | 33 stock + 82 carplayd runs | Each run's assertions and timeouts passed ([results](emulator-results.md)) |
| Emulator, round 3 (after the review) | RFC timing on the wire, upstream loss, isolation, full carplayd suite again | 17 scenarios × 3 runs: every run that booted passed its assertions (one soak VM failed to boot). One target missed: car B join 1.78 s in 1 of 3 two-cars runs (target 1.5 s) |

**Emulator: carplayd vs the stock netifd/odhcpd box.** The hosts are Linux stand-ins, not iPhones. "Route" means the emulated host installed or removed the box's default route. Time zero is the harness command (hostapd started, signal changed, link cut). ([Full results](emulator-results.md).)

| Emulated event | stock | carplayd |
|---|---|---|
| hostapd started → box associated (median) | 1.47 s | **0.71 s** (0.39 s in round 2; association is untouched by the RA changes, so this is run-to-run noise with 3 VMs in parallel) |
| Host associated → default route | 3.8–6.9 s | **0.47 s** (0.45–0.76; was 0.32 s with the non-compliant 1 s RAs) |
| Box joins after the host → route | 4.25 s | **0.01 s** |
| Signal fades → host removes the route | never | **3.7–4.1 s** (unicast withdrawal) |
| Car cut off abruptly → route expires | 60 s | **20 s** (router lifetime) |
| Back in range → box associated | 1.33 s | **0.21 s** |
| Upstream dies, car link fine → route withdrawn / restored | never / – | **6.3–7.1 s / 1.9 s**, box stays on the car |
| Host on the car link reaches the box, home LAN, other car | yes (fw4 zone input ACCEPT) | **no** (0 of 6 targets) |

Not covered by the emulator: real RF, the head unit's AP, iOS policy (*Use For Internet*, its internet check, DNS and app behaviour), and the real iPhone's move back to cellular.

**Bugs the emulator found in carplayd (fixed):** ghost car (cached scan results), lost first Router Solicitation, priority ignored, silent metrics failure, slow sweeps. **Found by the review (fixed):** non-compliant RA timing, incomplete withdrawal, no upstream gating, no car-link isolation, phones counted by address.

## What we built

| Piece | What |
|---|---|
| `carplayd/` (Go) | The controller:<br>• per-car hunting (the car's channel only, every 1 s), join thresholds + hysteresis, per-car ULA `fd5c:ba1e:f32:a::/64` / `:b::`;<br>• RFC 4861 RA scheduler (3–4 s random, 3 s multicast spacing, unicast RS answers after 0–0.5 s, MLD-triggered answers);<br>• full withdrawal (router + RDNSS + preferred lifetime 0), goodbye on fade-out, upstream health gating;<br>• nftables isolation of the car link, NAT66 (nft, ip6tables or fw4);<br>• two-car arbitration + priority preemption, phones counted by MAC, negotiated cipher logged;<br>• wpa_supplicant watchdog, Prometheus metrics.<br>Unit tests; systemd + procd packaging |
| `emu/` | Emulator on build-host: OpenWrt image with hwsim radios, `emu.sh` (cars, hosts, fades, drive-outs, upstream failure, isolation probes, RA capture), Go agent, Go harness with 18 scenarios |
| `scripts/` | `deploy-carplayd-sbc.sh` (+ `rollback`), `check-secrets.sh` (pre-commit), `poc-linux.sh` / `poc-mac-nat.sh` (P2), `openwrt-carplay.sh` (stock OpenWrt config), `car-ie.sh` (beacon decoder) |
| `recon/` | `carrecon` (in-car passive recorder), `airtime` (per-frame airtime accounting), `ieaudit` (Interworking / Apple Device element decoder) |
| `ios/CarNetProbe` | iPhone diagnostics app |

## Roadmap

Everything to the left of the gate below is measured and closed. The gate is one drive, and it is the only thing standing between "works on a car" and "works on this fleet".

```mermaid
flowchart LR
  A["✅ P2 on the F32<br/>(radvd, single radio)"] --> B["✅ carplayd +<br/>emulator, RFC audit"]
  B --> C["✅ Departures:<br/>leave on tx_failed,<br/>3/3 with goodbye<br/>(onboard radio only)"]
  C --> D["✅ F22 end to end<br/>on its own radio<br/>(6.2 MB, 2026-11-14)"]
  D --> G{{"GATE: both phones<br/>validated at once,<br/>one drive"}}
  G --> E["A drive-length<br/>session on the F32<br/>+ a departure rule<br/>these radios can run"]
  E --> F["Cellular handoff<br/>timing, VPN,<br/>multi-day soak"]
  F --> H["EWS377 soak"]
  H --> I["Two boxes:<br/>fixed ownership,<br/>failure injection"]
```

**The gate is cheap, and it keeps getting narrower.** Two cars served simultaneously closed on 2026-11-16: 1m53s with both routes up and a phone on each, on independent radios. NAT64 closed on 2026-11-18, with 29.5 MB through the translator. What the gate still has to close is **both phones validated at the same time** — neither was in that window, so only background traffic moved — and a session on the F32 that lasts longer than a minute. Nothing downstream is worth doing first.

| # | Test or change | Accepted when | State |
|---|---|---|---|
| 1 | RA scheduler, RDNSS lifetimes, withdrawal | Capture shows the intended behaviour on the normal, withdrawal and goodbye paths (ra-audit) | ✅ |
| 2 | Leave before the link dies | A real departure produces a goodbye RA before the link drops, and no stranded route | ◐ 3/3 on the F22 by the `fail_rate` rule — **on the onboard radio**. The USB radios cannot run that rule (open item 20); 8 leaves since are all signal-rule leaves |
| 3 | **F22 end to end on its own radio** | Association, `validated`, and real app bytes forwarded | ✅ 2026-11-14, 6.2 MB |
| **4** | **GATE: both cars in the garage, one drive** | Both associate on their own radios **at the same time** ✅; each phone gets its own prefix ✅ and **forwards app traffic while both are up** ⬜; `nat64` tun RX stops being 0 ✅ | ◐ **one condition left**, blocks 5–10 |
| 5 | F32 with cellular disabled, carplayd | A fresh, uncached search and route succeed through carplayd; negotiated cipher logged | ⬜ after 4 |
| 6 | Break the upstream with the car Wi-Fi intact | The box withdraws; no black hole; iPhone back on cellular | ⬜ (emulator-passed, not real) |
| 7 | Real departure with cellular on | Time from leaving to the first successful **new** request over cellular, not just the goodbye | ⬜ |
| 8 | *Use For Internet* persistence, properly characterised | How long an absence iOS will re-validate across, and whether it survives a cold start next morning — per car, per phone. **Partly answered 2026-11-14**: yes for 15–29 min, no after a 54 min restart | ◐ in progress |
| 9 | Tailscale/VPN off and on | Base path and overlay judged separately | ⬜ |
| 10 | NAT64/DNS64 + PREF64 under real use | Native IPv6, A-only names, IPv4 literals, representative apps and local CarPlay all work from a phone | ◐ **exercised** (29.5 MB through the tun, 1,840 `nat64_public` packets); not yet broken down per app |
| 11 | EWS377AP soak | Repeated starts, departure/return, firewall reload, overnight | ⬜ |
| 12 | Two boxes, fixed ownership | Predictable ownership and bounded recovery through partitions and reboots | ⬜ |

**Two boxes.** Production starts with **fixed ownership**: one box per car, the EWS377 in the garage and garage-sbc as standby. The standby advertises a car only after the owner has been silent for a bounded time, and stops when the owner returns, with hold-down so the boxes don't flap. If both advertise during a partition, the phone sees two routers with different prefixes. IPv6 allows that: it's degraded, not broken. New requests recover within the takeover time; open connections through the failed box don't survive (NAT state isn't shared).

## Open items

| # | Item | Needs | Who |
|---|---|---|---|
| 1 | 🟡 **THE GATE — one condition left.** Both cars served at once ✅ (2026-11-16, 1m53s); NAT64 exercised ✅ (2026-11-18). Still open: **both phones validated simultaneously**, which needs both cars parked and both phones tapped in the same window | both cars parked, both phones tapped | you park, tap and drive; I read the logs |
| 2 | ◐ **A drive-length session on the F32** (roadmap 5). It now serves and validates on its own radio — twice, 11 s and 44 s — so the path is proven and the duration is not. Maps on a fresh search with cellular off is still untested on this build | the F32 parked for more than a minute | you start the car; I read the log |
| 3 | ✅ **A phone over NAT64 — closed 2026-11-18.** The tun has carried **51,215 packets in / 29.5 MB**, 0 errors, 0 drops, and `nat64_public` counts 1,840 packets of public IPv4 since the 2026-11-16 restart. What is still unmeasured is *which* apps traverse it, and whether any of them break on a synthesised address | — | done |
| 4 | ◐ **Characterise *Use For Internet* persistence** (roadmap 8). Known: re-validates by itself across 15–29 min absences (2026-11-14), does **not** survive a 54 min car restart (2026-11-11). Unknown: where the boundary is, whether it holds overnight, and whether it differs per car or per phone | real use over several days | you observe; I correlate against `validated` |
| 5 | ⬜ **Forwarded-path probe**: health check *through* the NAT path, not only from the box. A broken NAT path behind a healthy box check is still undetectable | — | me |
| 6 | ⬜ **Signal and path survey** from garage-sbc's spot: car RSSI *and* the phone's RTT/loss through the head unit, which is the number that actually matters and the one we never measure | each car parked | you + me |
| 7 | 🔴 **The box drops healthy links, and it is now the main fault.** `link_lost reason=4 why=inactivity locally_generated=1` at −49 to −65 dBm — our side sending the deauth on a link 40 dB above where it dies. **Seven of nine sessions since 2026-11-18 20:01 ended this way**, and several of those never validated, so a parked phone held a route nothing would use. Filed 2026-11-14 as cosmetic F22 churn; it is neither cosmetic nor F22-only. Deliberately not fixed yet: `drop` changed on 2026-11-18, and moving a second variable first would make both uninterpretable | a capture of one inactivity drop, with `dbg_decide` on | me | 2026-11-14 shows repeated `link_lost reason=4 why=inactivity locally_generated=1` at strong signal (−57 to −66 dBm), each followed by an immediate clean rejoin. Harmless so far — it re-validated every time — but a locally generated inactivity disconnect at −57 dBm is the box giving up, not the car | the events log; a capture | me |
| 8 | ⬜ **EWS377AP v3**: flash, ath11k STA, `iw phy` limits, carplayd + nft on device, rollback, placement | the AP | you flash; I port + test |
| 9 | ⬜ **Two boxes, fixed ownership** (emulator first, then real) | EWS up | me |
| 10 | ⬜ **Phone moving between cars**, and a second driver's phone | real use | you |
| 11 | ⬜ **CarNet Probe**: signing + Access Wi-Fi Information entitlement for SSID/BSSID/security. RSSI is not available through any supported API | developer.apple.com | you |
| 12 | ⬜ Ops: crash tests that need hardware (power loss, radio removal, firmware stall) | — | me |
| 13 | ✅ **Secrets in git history — closed 2026-11-14.** The 2026-11-13 rewrite cleaned every *local* ref but force-pushed only `main`, so GitHub kept serving the unscrubbed history under `refs/tags/v0.1.0` and `v0.2.0`; a pre-scrub blob read back through the public API with both real SSID digit groups and no placeholders. The repository was **deleted and recreated under the same name**, which also drops the objects a tag force-push would have left reachable by raw SHA; the pre-rewrite commits now 404 and a fresh clone carries only placeholders. **Residual, accepted and NOT closed by any of this:** the repo was public 2026-11-04 → 2026-11-14, so **both cars' PSKs are disclosed**. Re-pairing each car regenerates them; until then the leaked ones open both car networks to anyone in RF range | **re-pair both cars** | you |
| 14 | ⏸ Fallbacks parked: USB-C Ethernet on the phone, offline maps, booster | — | parked |
| 16 | ⬜ **Soak and tune the rate cap**: 2 Mbit/s was picked because the head unit broke near 3.8. Also **deploy** it — the live cap is a hand-applied qdisc that dies on a reboot or a radio rebuild, and deploying restarts carplayd, which drops the car link briefly | time in the car | you drive; I read the log |
| 17 | ⬜ **Proper AQM**: this vendor kernel has only `HTB`; `fq_codel`/`cake` need the out-of-tree build from [kernel-modules.md](kernel-modules.md). HTB caps the rate but leaves a dumb FIFO leaf, which is why the cap has to be set well below the link rate | — | me |
| 18 | 🟡 **Co-channel hunting backed off 8× → 30×** (8× deployed 2026-11-16, raised to 30 on 2026-11-25, **still unjudged**): the idle radio scans channel 11, the channel the other radio serves on, from an antenna inches away; a scan is 131–156 ms and ran every second, so ~7% duty cycle on a live CarPlay channel. Backoff not halt, or a second car is never found. **The 2026-11-25 arm was destroyed by log rotation before it could be read** (item 22), and the surviving week argues the backoff is not what matters — car A 152 beacon losses per connected-hour against car B's 29, with car A's absolute count up 5 → 347. Left at 30 and the clock restarted 2026-12-15, now that a week of log survives. Test: compare RTT jitter to the phone with the idle radio's supplicant stopped | a car present | you drive; I read the log |
| 19 | ⬜ ~~Stop hunting co-channel while serving~~: the idle radio scans channel 11, the channel the other radio is serving on, from an antenna inches away. Rates stayed high so it is not the stutter cause, but it is free to stop | — | me |
| 21 | 🔴 **A false trend leave is self-sealing.** After leaving on the trend rule the box will only rejoin at `max(base-3, join)`, where `base` is the same baseline that produced the leave — so a leave caused by an inflated baseline sets a rejoin floor the spot cannot reach. Measured 2026-11-18: left at −60 against base −51, then ignored a car sitting at −53 to −63 for 2.5 minutes. Widening `drop` to 18 makes the false leave unlikely; it does not make the recovery work. Wants a time-based hold-off, or a floor that decays | a car parked through a deliberate false leave | me |
| 20 | 🔴 **The clean-leave rule cannot fire on the production radios.** `fail_rate` watches `tx_failed`, and `ath9k_htc` does not implement it — it reads 0 forever, so the rule that fixed the flat-signal departure is inert on both USB dongles. Measured 2026-11-18: 8 leaves in the retained logs, all `trend` or `threshold`, none `failing`. Departures therefore rest on exactly the rules that were shown to miss a death at flat signal. Candidates: the MCS rate collapsing to the 1.0 Mb/s floor (visible on both drives that failed), `tx_packets` flatlining while the link is still up, or an ack-less-frames heuristic — none measured yet | a departure capture on a USB radio | me |
| 15 | ⬜ **AP signalling**: could a beacon remove the *Use For Internet* tap? Staged and gated, nothing measured ([ap-signalling.md](ap-signalling.md)). **Cheaper than it was**: the 2026-11-14 finding that iOS re-validates on its own across short absences removes much of the motivation, since the tap is now a once-per-session cost rather than once per return. Gate 0 is still one sysdiagnose | an iPhone sysdiagnose while parked | you capture; I read it |
| 22 | ✅ **The box could not hold a week of its own log — closed 2026-12-15.** Three compounding causes, all measured: the event log was 99.58% neighbourhood BSS churn, which bypassed the rate limit and ignored `debug`; `rotate 14` bought about **7 days**, because something rotates a second time at an irregular hour most days on top of the midnight timer; and the journal is not a fallback — `/var/log` is a 47 MB zram disk with `SystemMaxUse=20M`, holding ~13 hours, and `journalctl --since '7 days ago'` returns a small plausible count without warning that the rest is gone. Fixed: the three events joined `huntChatter`, `rotate 14 → 30`, and the measurement recipe in the deploy script now reads the events file. **Cost before it was found: the `cochannel_backoff` baseline arm** | — | done |
| 23 | ◐ **Co-channel control arm — RUNNING since 2026-12-15T11:57:21-0800.** `cochannel_backoff = 1`: the backoff fully off, every hunt tick scanning, ~7% co-channel duty cycle. Deliberately the maximum-interference condition. `1` vs `30` is a 30× contrast in scan duty cycle, the widest this box can produce; 8 vs 30 was never going to be readable. Started with both cars away so the boundary is not inside a session, and the **repo default moved to `${COCHANNEL:-1}`** so a redeploy cannot silently restore the treatment arm — which is how the 2026-11-25 attempt was lost. Needs a week of normal parking; judge per **connected-hour** against item 18's 152 (cara) / 29 (carb), from `events.log` and never the journal. Expected result, stated in advance so it cannot be rationalised after: **no meaningful difference**, i.e. the head unit owns the fault | a week of normal parking | running; I read the log |
| 24 | ✅ **A continuously failing car destroyed the log history — closed 2026-12-21.** Fixed in the same change as the stale-PSK warning: once the key has been blamed, the retry loop's four repeating lines roll up on the 30 s timer with `xN_since_last`, while the first five failures, `sighting`, `select` and `SSID-REENABLED` stay in full. `BEACON-LOSS` deliberately excluded so the control arm's metric is untouched. Suppression observed at the crossing (one TEMP-DISABLED where there had been two); steady-state rate unmeasured because the F32's AP went quiet, so the mechanism is pinned by a regression test that writes 80 lines when reverted. Originally measured 2026-12-17: the journal retained **37 minutes** (23:26:45 → 00:03:49) against the ~13 hours measured on 2026-12-15 — the difference being car A's failed-handshake loop, ~**8 lines every 7 s** (`DISCONNECTED`, `disconnected_idle`, `4-Way Handshake failed`, two `SSID-TEMP-DISABLED`, `REGDOM-CHANGE`, `sighting`, `select`, `SSID-REENABLED`). None belong in `huntChatter` — they are car-scoped and are what you diagnose a car *with* — so item 22's fix does not and should not cover them. Item 22's "~13 hours" should be read as **13 hours when nothing is failing**. Likely shape: roll up a *repeating identical* failure keyed on car + reason with an `xN_since_last` count, as `huntChatter` already does, rather than suppressing the events. **Not to be changed mid-control-arm** without counting it as a second variable | — | me |

## Risks

- **iOS changes:** *Use For Internet* is new in iOS 27, and the self-re-validation behaviour found on 2026-11-14 is undocumented by Apple — so it is exactly the kind of thing a point release can take away without notice. Manual IPv4 (ksweber's method) stays the fallback. Do not build anything that assumes the tap is unnecessary.
- **App compatibility:** Maps working proves Maps. 6.2 MB of forwarded traffic on the F22 proves apps use the path, but not *which* apps survive it. IPv4-only services now demonstrably work — 29.5 MB has crossed the NAT64 translator — but nothing says which apps those were, and an app carrying its own resolver can still bypass DNS64 and reach for a literal.
- **RF and path:** the F22 parks strong (−51 to −74 dBm from garage-sbc) and the F32's two sessions ran at −58 to −71, so both spots are workable — but the box's car RSSI still doesn't measure the phone's path through the head unit, which is the number that matters.
- **Unexplained link churn:** repeated `link_lost reason=4 why=inactivity locally_generated=1` on the F22 at −57 to −66 dBm. Every one rejoined and re-validated, so it is currently cosmetic, but a locally generated inactivity disconnect on a strong link means the box is deciding to drop a healthy car (open item 7).
- **ath11k STA quirks on IPQ807x** (reconnect stalls reported upstream): carplayd's watchdog helps; real soak needed.
- **Car re-pairing changes the password — this one came true, in exactly the predicted shape.** It was written here as a thing to watch for ("carplayd hunts but never joins; watch for repeated selects with no connect"), and on 2026-12-15 the F32 produced **480 `select A` against 1 `connected A`**. Worth noting that the written symptom was enough to recognise it, but *not* enough to stop it being argued about: the password was believed current, and it took the 2026-12-17 AP-side evidence (an AP-originated reason-15 deauth, matching SSID bytes, and car B handshaking on the same box) to settle that the key was stale rather than the head unit at fault. Re-pairing is also the action open item 13 asks for, so a rotation is expected, not a surprise — the box should probably say "PSK looks stale" out loud after N consecutive `WRONG_KEY` events instead of leaving it to be diagnosed.
- **Upstream black hole:** mitigated (health gating, emulator-tested). A broken NAT path behind a healthy box check isn't detected yet (open item 5).
