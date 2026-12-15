# What the head unit's coding exposes

Claims here are labelled **measured** / **source** / **inferred**, per the project's rule. **Nothing
in this document is measured by this project** — no car was connected to produce it. It is offered
because it bears on three things the project records as blocked, and because in the first case the
step that would settle it is a **read**, which the read-only rule already allows.

Raw evidence: [`data/cafd-00001ef6-wlan.json`](data/cafd-00001ef6-wlan.json) — 30 parameter records,
every WLAN/Wi-Fi/hotspot parameter plus all of datagroup `0x3003` bytes 20–23 so the block can be
read in context.

## Provenance, and exactly how far it goes

CAFD `00001EF6` @ `006.048.013`, a decoded NBT EVO coding dataset.

| Part | Label | Why |
|---|---|---|
| Coordinates — datagroup / byte / mask / shift | **source** | They address real coding bytes in a shipped dataset |
| Parameter **names** and value labels | **inferred** | A reconstructed community overlay ([vandelayautollc/nbt-evo-toolkit](https://github.com/vandelayautollc/nbt-evo-toolkit), MIT) — **not shipped BMW data** |
| The confidence column below | **inferred** | That overlay's own self-assessment, reproduced unchanged |

So a parameter being *called* `WLAN_CHANNEL` is a hint, not proof that it is the channel. That gap is
the whole reason §1 proposes a read instead of a conclusion.

Separately: the dataset version is not necessarily yours. These coordinates came off software line
`007.051.002` / CAFD `006.048.013`. The methods transfer across NBT EVO builds; the numbers are
re-verified per unit against the SVK.

## The WLAN block

Datagroup `0x3003`, bytes 20–23, reproduced with its neighbours because the neighbours are the
argument:

| Byte | Mask | Shift | Conf. | Parameter |
|---|---|---|---|---|
| 20 | `0x40` | 6 | low | Wi-Fi diagnostic mode (`WLAN_DIAGNOSE`) |
| 20 | `0x80` | 7 | med | WLAN status display enable (`WLAN_STATUS`) |
| **21** | `0x01` | 0 | **high** | WLAN signal strength model — `0` outdoor-antenna model, `1` in-car-antenna model |
| **21** | `0x02` | 1 | **high** | Wi-Fi Direct enable |
| **21** | `0x04` | 2 | **high** | **WLAN client mode enable** (default `0`) |
| **21** | `0x08` | 3 | **high** | WLAN access-point mode enable (default `0`) |
| **21** | `0xF0` | 4 | **high** | **WLAN channel selection** — `1`…`14`, default `1` |
| **22** | `0x0F` | 0 | **high** | **WLAN regulatory domain** — `0` STRICT, `1` ETSI, `2` FCC-11, `3` FCC-13, `4` MKK |
| 22 | `0x40` | 6 | high | Apple authentication chip enable |
| 23 | `0x08` | 3 | high | WLAN hotspot via telematics ECU enable |

One byte holds an antenna model, Wi-Fi Direct, client mode, AP mode, and a channel number in the high
nibble; the next byte's low nibble is a regulatory domain with a sane value set. That is the shape a
WLAN configuration byte would have, and the internal coherence is itself an argument that the
overlay named these correctly — a layout like that is much harder to arrive at by accident than a
single plausible-looking label. **Still inferred**, but not arbitrarily so.

## 1. "One channel" is filed as unlikely to move. It may be coded.

*Open Questions* puts one shared 20 MHz channel under **known limits that are unlikely to move**, and
`findings.md` **measures** channel 11, HT20, one spatial stream, **plus a second BSS on the same
channel**. Two BSSes on one channel is what a single radio running two virtual APs looks like. If
`WLAN_CHANNEL` configures that radio, the shared channel is a coding value rather than a property of
the platform.

**The read that settles it costs nothing and writes nothing:**

```sh
python -m capabilities.coding.tools.read_coding   --host <HU> -o car.ncd
python -m capabilities.coding.tools.decode_coding car.ncd --dg 3003
```

Compare the decoded `WLAN_CHANNEL` against the channel `iw` already reports:

| Coded value reads | Conclusion |
|---|---|
| **11**, matching the observed AP | The parameter governs this radio. The channel is movable, and `WLAN_DOMAIN` bounds how far |
| **1** (the default) while the AP sits on 11 | It governs something else, or the HU auto-selects. The limit stands — now for a known reason instead of a presumed one |
| **differs between the two cars** while both APs sit on channel 11 | Settles it negatively in a single step. Two cars makes this cheap |

Worth running even expecting the negative: it converts "unlikely to move" from a presumption into a
finding, which is the standard this project holds itself to everywhere else.

Two cautions if it comes back positive. **`WLAN_DOMAIN` is a regulatory setting** — do not widen it
past your own jurisdiction; on a US car FCC-11 is the lawful value and `STRICT` is a restriction, not
a bug to fix. And the radio is **shared with CarPlay's own transport**, so the failure mode is the
one that already required a hard reset once.

## 2. The reference capture `ap-signalling.md` calls unobtainable

Trials C and D are blocked on *"a capture from a real internet-capable wireless CarPlay head unit in
both its internet-on and internet-off states"*, and the doc notes the F32 cannot be that reference
because it transmits no Apple Device IE.

`WLAN_CLIENT` (byte 21 bit 2, default off) and `WLAN_HOTSPOT_TELEMATIC_ECU` (byte 23 bit 3) describe
a head unit able to take an internet path of its own. If either can be made live, **the same unit
becomes the reference** — internet-on and internet-off captures differing in one variable instead of
every variable, which is a better experiment than borrowing a stranger's car.

**Labelled inferred, and thin even by that standard.** Not established: that client mode functions on
this software line; that the telematics path exists without the ConnectedDrive hardware behind it; or
that a head unit with internet advertises it the way Apple's guidance describes. Unlike §1 this
cannot be tested by reading — it needs a write, which is outside this project's rules. Recorded as
the cheapest route to an otherwise unobtainable capture, not recommended.

If that route is ever taken, one **irreversible ordering trap** applies: all coding must precede any
FSC/SWT work, permanently, because a coding backup cannot un-cancel a cancelled enable code. The
relevant fault is `B7F87A`, and de-blocking it needs dealer ISTA.

## 3. Off-air instrumentation for drive tests

Everything the box learns about the link, it learns **over the air it is trying to measure** —
`findings.md` already shows the measurement competing with the thing measured. The OBD-II diagnostic
Ethernet is a second path to the head unit that consumes no airtime.

**Scope: an instrument for `drive-runbook.md`, not a production dependency.** It needs a cable in the
OBD port — fine for an instrumented drive, not for a garage box.

### `docs/obd-enet.md` does not need executing

That doc is an unexecuted plan whose pinout is marked "verify with a multimeter". The verification
exists:

| Claim | Label | Detail |
|---|---|---|
| Pinout OBD 3/11/12/13 → RJ45 1/2/3/6 | **source** | ISO 13400-4 Option 1 |
| **Pin 8 is mandatory, not a quirk** | **source** | BMW ST811: *"There is an activation bridge in the programming connector, between pins 8 and 16. This switches the power supply for the Ethernet controller in the central gateway module."* A plain crossover cannot work — the PHY is unpowered |
| Pin 8 carries 12 V with the cable in | **source** (third-party field reports, not ours) | Consistent with the above |
| Discovery UDP 6811, diagnostics TCP 6801, no DHCP, `169.254.x.x` | **source** | Matches the doc's own expectation |
| Programming needs **>13 V** maintained, external-supply mode | **source** | BMW ST050. Matters little for reads; the doc's "charger for sessions over ~15 min" understates it for anything that writes — a trickle maintainer cannot hold 13 V |
| Pin 8 activation keeps the bus awake | **source** | The doc's instinct is right. Unplug it |

**Step 6 — "head unit IP, reachable?" — has an answer, and it is no.** There is no second IP behind
the gateway. HSFZ *tunnels*: one TCP session to the gateway's single address, with ECUs addressed by
a one-byte target inside the HSFZ header — `0x63` head unit, `0x10` gateway, `0x40` BDC. The planned
`nmap` sweep for a head-unit address will find nothing because there is nothing to find. This
confirms the doc's stated expectation: the ZGW forwards diagnostics, it is not an IP router, and **no
internet route leads through it.**

## What would falsify each of these

| Claim | Falsified by |
|---|---|
| `WLAN_CHANNEL` governs the CarPlay radio | A coded value that does not track the observed channel, on either car |
| The overlay's WLAN names are right at all | Any one of them decoding to a value outside its stated set |
| No IP path from OBD to the Wi-Fi side | Any response from a second address on the diagnostic link |
| The ENET pinout | A multimeter, in two minutes — still worth doing before trusting a cheap cable, since reviews report RJ45 pin 6 missing |

---

*Contributed 2026-12-15 from firmware-derived coding data. No car was connected. Per the contribution
standard: nothing here is a measurement, and §1 is the only part checkable without a write.*
