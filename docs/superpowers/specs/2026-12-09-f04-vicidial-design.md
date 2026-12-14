# F-04 Enlace ViciDial and F-05 Listas ViciDial: mass outbound calls through an existing ViciDial

Date: 2026-12-09 · Status: design agreed in conversation (approach B, one Vici for several PBXs, edit in place, no NAT in v1), builder check done, pending the user's approval · Builds on: [shell + F-01](2026-10-07-utilidades-xorcom-design.md), [F-03](2026-10-15-f03-callback-design.md), [DESIGN.md](../../../DESIGN.md), [PRODUCT.md](../../../PRODUCT.md)

## 1. Intent

IGSS sites need mass outbound calls (campaigns that dial a list and hand each answered customer to a person). Most of the Xorcom boxes have **no Call Center module**, so the PBX cannot dial campaigns by itself. A ViciDial server already exists on the network and does the dialing well: pacing, hopper, retries, call times, DNC.

The team's job is the wiring, and it is slow and easy to get wrong by hand. It touches both boxes: a trunk on each side, a destination for the agents, an extension on the Vici that hands the call over, a remote agent, firewall and fail2ban, and time sync. All of it was done by hand on the lab on 2026-12-09, and every gap found there is a toggle in this design.

So this design adds:

- **ViciDial servers in F-01 Conexiones.** One Vici serves several Xorcoms. Each PBX points to the Vici it uses.
- **F-04 Enlace ViciDial.** Wires the active PBX to its Vici in one previewed **Aplicar** and removes it with **Quitar**, the same discipline as F-03. Most behavior is a toggle.
- **F-05 Listas ViciDial.** Light list work for the active PBX's campaign: load leads from CSV, count by status, reset leads, see the hopper, start and stop dialing.

Users: the integrator team, the same people who use F-01 to F-03. Supervisors keep using the Vici web for live monitoring and reports.

**Relation to the "Marcador de campañas" design** (`docs/Marcador de campañas … .md`, 2026-10-21, untracked): ViciDial replaces the custom dialer engine that document describes (pacing, retries, call times, DNC, hopper). Its PBX-side findings still apply (AMI and fail2ban whitelist, NTP, Guatemalan number normalization). Its scheduled calls, AMD tuning and IVR flows are not part of this work.

## 2. Goals, non-goals, anti-goals

**Goals**
- Register a Vici once (F-01) and link any PBX to it.
- F-04: Estado of both boxes → Ajustes (toggles) → Vista previa → Aplicar / Quitar → portal Apply. Results are stamped per line from a read-back.
- F-05: CSV load with a preview, status counts, reset by status, hopper view, start/stop with a confirmation that says how many numbers will be dialed.

**Non-goals (v1)**
- Live monitoring, reports, agent screens, AMD, scheduled callbacks, inbound groups. These stay in the Vici web.
- Installing or upgrading ViciDial. A multi-server Vici cluster: one Vici server is assumed.
- Campaign tuning beyond the toggles below (dial level, lead order, filters). That is done in the Vici web.
- Carrier problems outside both boxes. Example: Claro does not return audio on calls to Tigo numbers (lab, 2026-12-09).
- **NAT between a site and the Vici** (the user's decision). v1 assumes a routed path with no NAT, as in the lab: the peers carry no `nat=`/external-IP settings, and each box is whitelisted at the other's `voiceIP`. The read-back catches a NAT path anyway: the Xorcom's `sip show peer` and the Vici's `pjsip show aor` must show the other box at its `voiceIP`. If it does not, FALLÓ: "el Vici ve a la PBX desde <ip>: hay NAT de por medio, no soportado en esta versión".

**Anti-goals (a failure even if it works)**
- F-04 changes a Vici or Xorcom object it did not create. Hand-made objects, like the lab's `XORCOM` carrier, trunk 31, ring group 8100, `RGTEST` and remote agent 9001, are read but never written.
- Something dials without an explicit **Arrancar** in F-05. Aplicar creates the remote agent INACTIVE, never activates it, and refuses to run while it is ACTIVE.
- Two sites on one Vici collide: overlapping dial patterns, a shared remote agent, or one site's leads dialed through another site's trunk.
- A secret ends up in a file, in the Vici dialplan or in a log.

## 3. Facts from the lab (2026-12-09)

| Item | Finding |
|---|---|
| Vici | ViciBox 13.1, Asterisk 18. F-04 is PJSIP-only (the user's ruling): PJSIP listens on udp 5060 and chan_sip on 5061, so F-04 never touches chan_sip on the Vici. DB schema 1724 (Vici (lab)). Admin web `/vicidial/admin.php` uses HTTP Basic auth. `non_agent_api.php` is available; 1 user has API access. |
| Vici API functions (relevant) | `add_lead`, `update_lead`, `batch_update_lead`, `add_list`, `update_list`, `list_info`, `lead_status_search`, `hopper_list`, `update_campaign`, `campaigns_list`, `update_remote_agent`, `sounds_list`, `moh_list`, `add_dnc_phone`, `version`. **None creates a carrier, a campaign, a remote agent or a status.** |
| Vici carrier | `vicidial_server_carriers`. `account_entry` is a `PJSIP_WIZ` wizard (IP-based, `remote_hosts=<PBX IP>`, no secret, no registration). `dialplan_entry` holds **both** patterns: `_9XXXXXXXX` (customer leg, to the Xorcom) and `_8888X.` (agent leg: `Dial(${XORCOM}/${EXTEN:4},30,tTo)`). Vici renders them into `extensions-vicidial.conf`, so no hand-made dialplan file is needed. |
| Remote agent | `vicidial_remote_agents`: `user_start` 9001, 1 line, `conf_exten` 88888100, campaign RGTEST. User 9001 exists in `vicidial_users` (level 4). |
| Vici behavior | 1) The lead becomes **XFER** as soon as it is handed to the remote agent, answered or not, so a customer nobody answered is never dialed again. 2) The dialer takes leads from `vicidial_hopper` (status READY, ordered by `priority desc, hopper_id`), not from the list. Changing a lead's status does not remove it from the hopper. 3) `NEW` is a system status the lead form cannot select. |
| Vici firewall | firewalld with eth0 in zone `public` (apache, asterisk, rtp, ssh). It did not answer D-Bus (`firewall-cmd` timed out) after 13 h of uptime. NTP was opened by editing `zones/public.xml` plus a runtime `nft` rule. |
| Xorcom | IATALK PRUEBAS_SD, Asterisk 20.19 chan_sip, **no Call Center** (Xorcom (lab)). Trunk 31 to the Vici (peer `vicidial`, a class of service that reaches the outbound routes). Ring group 8100 → ext 2003, 25 s, music on hold. |
| Xorcom network | **No internet and no DNS.** The default gateway is Claro's CPE. chrony had no reachable source and the clock drifted 985 s. It now syncs from the Vici through `/etc/chrony/conf.d/` (`chrony.conf` is GUI-generated; its `confdir` survives). |
| Clock step gotcha | Stepping the Xorcom clock backward delays chan_sip's scheduler, which runs on wall-clock time. The Claro registration would have lapsed. A `sip reload` with 0 active calls fixed it. |
| Xorcom fail2ban | The whitelist lives in the portal at Admin → Security → Intrusion Detection → Whitelist (`ombu_intrusion_whitelist`). The portal writes `jail.d/10-ombutel.local` and reloads fail2ban. Firewall and fail2ban had just been enabled on this box. |
| Music on hold | With MoH on the ring group, the customer hears music, which means the Xorcom **answers** the Vici leg before any agent does. This is what makes no-answer detection on the Vici side depend on ringback (section 7). |

## 4. Approaches (decided)

| | Approach | Trade-off |
|---|---|---|
| A | Everything on the Vici through SSH + MySQL, as done by hand in the lab | One channel and simple reads. But it bypasses Vici's own logic: the side tables a new campaign needs, duplicate and DNC checks and GMT on leads, the admin change log. It also breaks when Vici's schema moves. |
| **B (chosen)** | **Write through what Vici offers; read through SSH + MySQL** | Objects are created through `admin.php` (the browser's own requests) and lists go through `non_agent_api.php`. SSH + MySQL only read state, verify, and do what has no screen (Vici firewall and NTP). It mirrors F-03, which writes the Xorcom through its portal, never SQL. Cost: two credentials per Vici, and the admin forms must be recorded in the lab first. |
| C | F-04 wires only the Xorcom and handles lists; the Vici is set up by hand from a guide | Rejected: the request is to leave the integration fully wired. |

On the Xorcom side nothing new is decided: portal API for objects, SSH for files, as in F-03.

## 5. Profiles (F-01)

- **Vici server profile**, a separate list in `profiles.json` (`vicidials: [...]`). Never shown in the PBX picker.
  - Fields: name, host, **Web** (base URL, default `http://<host>/vicidial`, user) and **SSH** (port, user, key path, host-key pin).
  - Secrets in Credential Manager under `vici-<id>/web`, `vici-<id>/ssh`, `vici-<id>/sshkey`.
  - **Probar conexión:**
    - Web: API `version` with the user's credentials, then a GET of `admin.php` that must not answer 401.
    - SSH: `uname -n`, then `mysql asterisk -e "select 1"`.
- **PBX profile** gains `vici: <vici profile id>`. It is chosen in F-04's Ajustes and saved on Aplicar.
- Vici web is plain HTTP: the admin password crosses the LAN in cleartext, as with the Xorcom portal. Say so in the UI next to the field.
- **Voice address** *(builder's call)*: both profiles gain `voiceIP`, the address the two boxes use for each other. `Host` is how the technician reaches the box and may be a Tailscale name: the lab Xorcom is managed over a Tailscale address but talks to the Vici from its LAN address.
  - Ajustes pre-fills `voiceIP` by reading the box's addresses over SSH (`ip -4 -o addr`; when it has several, `ip route get <other box>` gives the source address). The user confirms it, and it is saved on Aplicar.
  - Peers, whitelists, NTP, and how F-04 recognizes its carrier all use `voiceIP`, never `Host`.

## 6. F-04 Enlace ViciDial

### Recognizing what belongs to this PBX

Everything F-04 creates carries the **site code** `S`, two digits from 10 to 99, unique per Vici. Ajustes proposes the next free code. Objects are recognized by content, never by a local record. F-04's carrier is the one whose description reads `Utilidades XORCOM F-04` and whose `remote_hosts=` is this PBX's `voiceIP`; all other names follow from its `S`.

| Object | Name |
|---|---|
| Vici carrier / PJSIP endpoint | `XCOM<S>` (carrier, protocol `PJSIP_WIZ`, `remote_hosts=<PBX IP>`) / `xorcom<S>` |
| Customer leg pattern | `_9<S>X.` → `Dial(PJSIP/<xorcom prefix>${EXTEN:3}@xorcom<S>,<ring>,tTo)` |
| Agent leg pattern | `_8888<S>X.` → `Dial(PJSIP/${EXTEN:6}@xorcom<S>,<ring>,tTo<options>)` |
| Campaign / list | campaign `XCOM<S>` (Vici allows 8 characters), list `<S>001`, campaign `dial_prefix` `9<S>` |
| Remote agent | `user_start` `9<S>01`, `conf_exten` `8888<S><destination>` |
| Xorcom trunk / peer | `ViciDIAL <vici name>` / `vicidial<S>` |

**Collision check (blocks Aplicar):**
- any Vici carrier pattern or extension that would also match `9<S>…` or `8888<S>…` (the lab's hand-made `_8888X.` matches every agent leg);
- a taken list id, campaign id, user range or Xorcom number;
- *(builder's call)* a foreign SIP peer that already links the same two addresses:
  - on the Xorcom, a trunk whose host is the Vici's `voiceIP` (the lab's trunk 31);
  - on the Vici, a carrier whose `remote_hosts` (or identify `match`) is the PBX's `voiceIP` (the lab's `XORCOM`).

  chan_sip matches incoming calls by source IP, so with two peers on the same host the calls could land on the hand-made one and its class of service, and the read-back would not notice. F-04 blocks rather than reusing it, because it never writes what it did not create.

The message names the foreign object and its owner. A site code whose list still exists on the Vici is never offered again, so leads left by an earlier Quitar can never come back attached to a new site.

### Ajustes (toggles and defaults)

| Setting | Default | Notes |
|---|---|---|
| Servidor ViciDial | the PBX's linked Vici, or pick one | Saved to the PBX profile |
| Código de sitio | next free 10–99 | |
| Destino | **auto**: existing queue if the PBX has Call Center (F-03's `supervision` check), new ring group if not | Can be forced. A queue is only referenced, never edited. |
| Ring group: number, members, ring time | first free 8100–8199, extensions picked from a list, 25 s, ring all | Created by F-04 |
| Mientras timbra | **ringback** | Music on hold only allowed when "Si nadie contesta" is off (section 7) |
| Si nadie contesta | **on**: audio, then the lead becomes `SINAG` (recyclable) | Recycle after 30 min, at most 3 times |
| Audio "le llamaremos" | none (just hang up) | Picked from Vici's audio store (`sounds_list`) |
| Nombre que ve el agente | **on**: `Cliente <número>` | Only on the agent leg; Vici's tracking name untouched |
| Grabación | off | On = Vici campaign recording `ALLCALLS` |
| Líneas del remote agent | number of destination members | 1–50 |
| Horario de la campaña | Vici call time `9am-9pm` | Picked from Vici's call times |
| Prefijo de salida en la Xorcom | `9` | Checked with F-03's route check (`dialplan show <prefix><test>@ARS-all` must land in a `trk-group-*`) |
| Clase de servicio del trunk | picked from the PBX's list | Must reach the outbound routes (lab: the same one ext 2003 uses) |
| Whitelist fail2ban | **on** | Vici IP in Intrusion Detection |
| Whitelist firewall | on when the Xorcom firewall is enabled | Same request shape as the F-01 firewall notes (`CPBX5_CONNECTION.md`) |
| Hora desde el Vici (NTP) | offered **only** when the Xorcom has no working NTP source (`chronyc sources` empty or unreachable); on when offered | Section 8 |
| Número de prueba | entered by the user | Only for the route check. *(Builder's call)* F-04 never places a call. The test call is made by hand: load the number in F-05 and press Arrancar. |

Changing the PBX, the Vici, or any setting discards the preview.

### Pieces and Aplicar order

The order leaves nothing able to dial until the end, and the remote agent is created INACTIVE.

1. **Vici, status `SINAG`** ("Sin agente", selectable N, recyclable). Only when "Si nadie contesta" is on.
2. **Vici carrier `XCOM<S>`**: the `PJSIP_WIZ` account entry (`remote_hosts=<Xorcom IP>`, context `trunkinbound`, `ulaw`, `direct_media=no`, `dtmf_mode=rfc4733`, `qualify_frequency=60`) plus the dialplan entry from section 7.
3. **Vici campaign `XCOM<S>`**:
   - RATIO, level 1 (one call per free line), `dial_prefix` `9<S>`, call time, dial timeout = ring time;
   - recording per toggle;
   - dial statuses `NEW` only, and a lead-recycle rule for `SINAG` when on: `SINAG` stays out of the dial statuses, so only the recycle rule dials it again, after its delay. Vici accepts the rule either way (lab).
4. **Vici list `<S>001`**, active, in the campaign.
5. **Vici remote agent users** `9<S>01…` (level 4, as in the lab) and **the remote agent**, INACTIVE.
6. **Vici NTP allow** (only with the NTP toggle): `/etc/chrony.d/f04-<S>.conf` with `allow <xorcom ip>`, a `chronyd` restart, and the firewall rule (section 8).
7. **Xorcom trunk** to the Vici: IP peer, no registration, chosen class of service.
8. **Xorcom destination**: the new ring group, with ringback or MoH, ring time, and hangup on no answer. A queue is only selected.
9. **Xorcom intrusion whitelist**: the Vici IP.
10. **Xorcom firewall whitelist**: the Vici IP (toggle).
11. **Xorcom NTP** (toggle): `/etc/chrony/conf.d/f04-vici.conf` with `server <vici ip> iburst prefer`, then restart chrony. If the clock steps backward by more than 10 s, run `sip reload`, but only with 0 active calls; otherwise stamp a warning and tell the user to run it.
12. **Portal Apply** (two-step, as in F-02/F-03). Then the read-back:
    - Xorcom `sip show peer vicidial<S>` must be OK;
    - Vici `pjsip show aor xorcom<S>` must show a contact with status Avail. Vici regenerates carrier config through its keepalive, so poll for up to 90 s.

### Changing settings on a linked PBX (edit in place; the user's decision)

- On a linked PBX, Estado reads the installed settings back from both boxes and Ajustes opens with them:
  - the carrier dialplan, through a parser that is the inverse of the generator in section 7;
  - the campaign, the list, the remote agent, the `SINAG` rule;
  - the ring group, the whitelists and the NTP files.
- A second Aplicar changes only what differs. The preview shows one `Actual │ Nuevo` line per changed piece and marks the rest OMITIDO.
- Edits go through the same channels as creation:
  - Vici `admin.php` modify forms;
  - the Xorcom portal's edit forms, read-modify-write. Every portal save is guarded with a before/after snapshot like F-03's queue guard: any field changed besides the intended ones is FALLÓ, in red.
- **The campaign must be stopped.** Aplicar is refused while the remote agent is ACTIVE or the campaign has live calls: "detenga la campaña en F-05".
- **Not editable in place:** the Vici server, the site code, and switching the destination between ring group and queue. Those mean Quitar and then Aplicar. Quitar keeps the list, so the leads survive.
- Before writing, Apply re-reads both boxes and re-plans, like F-03. If the result differs from the preview, it refuses: "la PBX o el Vici cambiaron desde la vista previa".

Each line is stamped APLICADO, OMITIDO (already there) or FALLÓ from the read-back. On failure the run stops, nothing rolls back, and a second Aplicar continues. Timeouts: reads 60 s, Aplicar 5 min.

### Quitar

The reverse order. First, check through the API that the remote agent is INACTIVE and that the campaign has no live calls; otherwise refuse with "detenga la campaña en F-05".

*(Builder's call)* Quitar **never deletes the list or its leads**. Deleting a list in `admin.php` also deletes its leads (confirmed in the lab). Quitar sets the list inactive and keeps it with every lead and status, so nothing is lost. It deletes everything else: carrier, remote agent and its users, campaign, `SINAG` recycle rule, Vici NTP file and rule, and every Xorcom piece.

## 7. The agent-leg dialplan (Vici carrier entry)

Generated by a pure function, with a reference-copy test. `«»` marks values from Ajustes.

```
exten => _9«S»X.,1,AGI(agi://127.0.0.1:4577/call_log)
 same => n,Dial(PJSIP/«prefix»${EXTEN:3}@xorcom«S»,«ring»,tTo)
 same => n,Hangup()
exten => _8888«S»X.,1,AGI(agi://127.0.0.1:4577/call_log)
 same => n,Dial(PJSIP/${EXTEN:6}@xorcom«S»,«ring»,tTo«b(${CONTEXT}^f04cid«S»^1) when the name toggle is on»)
 same => n,GotoIf($["${DIALSTATUS}"="ANSWER"]?done)          ; only when "Si nadie contesta" is on
 same => n,Playback(«audio»)                                   ; only when an audio is chosen
 same => n,«mark the lead SINAG»                               ; mechanism settled in lab step (section 10)
 same => n(done),Hangup()
exten => f04cid«S»,1,Set(CONNECTEDLINE(name,i)=Cliente ${CONNECTEDLINE(num)})   ; predial handler, agent leg only: PJSIP takes the From name from the connected line
 same => n,Return()
```

- **No-answer detection needs the Xorcom not to answer early.** With MoH, or with a queue that answers on entry, `DIALSTATUS` is ANSWER before any agent picks up. So:
  - with "Si nadie contesta" on, a new ring group is forced to ringback;
  - for an existing queue, the lab step checks whether CompletePBX answers on entry. If it does, the toggle is disabled for queues, with the reason shown.
- *(Builder's call)* **A customer who hangs up while the agent's phone rings is also `SINAG`.** This matches the "Marcador" design's ABANDONO, which got a priority retry. The marking therefore runs from a hangup handler pushed on the channel before `Dial` (`Set(CHANNEL(hangup_handler_push)=…)`), and it acts when `DIALSTATUS` is not ANSWER. The block after `Dial` above then only plays the audio. The lab step confirms that the channel running `_8888<S>X.` is the customer's.
- **Marking the lead.** The Vici's tracking caller-ID name ends in the 10-digit lead id (lab: `V2090948470000000008` → lead 8). Candidates, in order of preference:
  1. a local AGI on the Vici;
  2. `System()` running `mysql` on the local socket.

  Never the API from the dialplan, because that would put credentials in the carrier record. The lab step must also show that Vici does not overwrite the status after the hangup: XFER is written at transfer time, and the order still has to be confirmed.
- The customer leg strips the site prefix (`9<S>`) and adds the Xorcom's outbound prefix. The route check proves that prefix reaches a trunk group.

## 8. NTP and firewall on the Vici

- Only with the NTP toggle, and only toward the Xorcom IPs F-04 serves.
- chrony: one file per site, `/etc/chrony.d/f04-<S>.conf`. The include `/etc/chrony.d/*.conf` exists on ViciBox.
- Firewall: a rich rule in `zones/public.xml`, `source address=<xorcom ip>` + `service ntp` + `accept`, on one line tagged `<!-- utilidades-xorcom f04-<S> -->` (F-04 counts and removes only tagged lines). Back up the file first and validate the XML.
  - If `firewall-cmd --state` answers, add the same rule at runtime with `firewall-cmd --add-rich-rule` (and `--remove-rich-rule` on Quitar). No `--reload`: the Vici is shared, and a reload drops every other runtime-only rule.
  - If not (the lab case once), add the equivalent `nft` rule to `inet firewalld filter_IN_public_allow` and stamp a warning that firewalld is not responding.
- Read-back: from the Xorcom, `chronyd -Q 'server <vici ip> iburst'` must report an offset instead of a timeout.

## 9. F-05 Listas ViciDial

Acts on the active PBX's campaign and list, found through F-04's carrier. Without the enlace, it says "Esta PBX no está enlazada a un ViciDial (F-04)".

| Part | What it does | Channel |
|---|---|---|
| Resumen | Leads per status, hopper count, remote agent ACTIVE/INACTIVE, calls in progress | SQL over SSH (read) |
| Cargar leads | CSV: pick the phone column and an optional name column. Normalize to 8 digits (accept `+502`/`502`; reject the rest). **Preview:** valid, duplicates in the file, already in the list, invalid (with line numbers). **Aplicar:** `add_lead` per row (`duplicate_check=DUPLIST`), progress, per-row result. | API |
| Resetear | Pick statuses (e.g. XFER, SINAG, NA) or all. The preview shows the count per status. Aplicar sets `NEW` + not-called-since-reset (`batch_update_lead`, or `update_lead` per lead if the batch call cannot set both; settle in lab). | API |
| Hopper | The rows the dialer will take next, in the order it will take them | API `hopper_list` |
| Arrancar / Detener | `update_remote_agent` ACTIVE/INACTIVE. Arrancar confirms first: "Va a marcar N números ahora (hopper) por <PBX>". | API |

- Loading uses one API call per lead.
  `// ponytail:` ceiling: about 10 leads/s, so 10,000 leads take roughly 17 min. The upgrade path is Vici's own list loader (`admin_listloader_fourth_gen.php`) posted as a file.
- Every write in F-05 takes a folio and shows per-item results on the pink copy when something fails.

## 10. Lab step 1, before code (on the lab pair only: the lab ViciDial and Xorcom)

Record, with Chrome capturing the requests, the same way F-03 did:

1. `admin.php` forms: add, **modify** and delete for **carrier**, **campaign** (including recording, dial statuses, call time), **list** (and deactivate), **user**, **remote agent**, **campaign status**, **lead recycle**. For each: request shape, required fields, how a refusal looks, which side tables appear, and whether deleting a list deletes its leads.
2. Xorcom portal forms: add, **edit** and delete for **trunk** (with class of service), **ring group** (members, ringback/MoH, no-answer destination), **Intrusion Detection whitelist**, **firewall whitelist**.

Then settle:

- No-answer detection: ring group with ringback vs MoH, and an existing queue on a CC box (does CompletePBX answer on queue entry?).
- How to mark the lead `SINAG` from the Vici dialplan, and that Vici does not overwrite it.
- Whether the remote agent needs one Vici user per line.
- The predial caller-ID handler shows `Cliente <número>` on the agent's phone, and Vici still tracks the call.
- `batch_update_lead` fields for the reset.
- Then remove the hand-made lab objects only with the user's OK. Until then F-04 must treat them as foreign: the hand-made `_8888X.` will block site codes until it is removed.

Record the results in sections 3, 6, 7 and 9 before writing code.

## 11. Code

| Unit | Responsibility |
|---|---|
| `vici/` package | `web.go`: admin.php client (Basic auth, form posts, refusal detection). `api.go`: non_agent_api client (secrets in POST bodies, never in URLs or logs). `state.go`: SSH + MySQL reads of carriers, campaigns, lists, users, remote agents, statuses, hopper. |
| `pbx/vicilink.go` | pure: `PlanLink(viciState, pbxState, cfg)` → steps with Actual/Nuevo/status (create, edit or skip), the collision check, `CarrierDialplan(cfg)` and its inverse `ParseCarrierDialplan`, settings validation; plus the Xorcom-side steps through the portal and SSH |
| `vicilink.go` | bound `ViciLinkService`: `State()`, `PreviewInstall(cfg)`, `PreviewRemove(opts)`, `Apply()` running exactly the last preview (tied to PBX id + Vici id + settings), `ApplyPortal()` |
| `vicilists.go` | bound `ViciListService`: `Summary()`, `PreviewLoad(csv, cols)`, `ApplyLoad()`, `PreviewReset(statuses)`, `ApplyReset()`, `Hopper()`, `Start()`, `Stop()` |
| `profiles.go`, `pbx/profile.go` | Vici profiles, keyring kinds, the PBX → Vici link, `TestVici(id)` |
| frontend | `modules/ViciEnlace.svelte` (F-04) and `modules/ViciListas.svelte` (F-05), plus a "Servidores ViciDial" section in `Conexiones.svelte`. Registry lines in `modules.ts` and `main.go`. |

UI per DESIGN.md: canary preview, `Actual │ Nuevo`, stamps, pink failure copy, sticky action bar. No new identity.

## 12. Testing

- **Unit** (`go test ./...`):
  - dialplan reference copy for every toggle combination;
  - collision check (the lab's `_8888X.` blocks);
  - site code choice;
  - phone normalization and CSV preview counts;
  - reset planning;
  - `admin.php` and API clients against `httptest` fakes (refusal shapes from the lab step).
- **Scripted UI check:**
  - no linked Vici shows the notice;
  - a collision blocks Aplicar;
  - MoH is disabled while "Si nadie contesta" is on;
  - changing PBX, Vici or settings discards the preview;
  - Arrancar shows the hopper count.
- **Lab pair:**
  1. Aplicar shows every line APLICADO; a second Aplicar shows all OMITIDO.
  2. Load 2 Claro numbers, Arrancar: the customer answers, the agent's phone shows `Cliente <número>`, audio flows both ways.
  3. Nobody answers: the customer hears the audio, the lead becomes `SINAG` and is dialed again after the recycle delay.
  4. Reset XFER → NEW: the lead is back in the hopper.
  5. Quitar: both boxes match their pre-test snapshots, except the leads.
- **Production (V15/V16 and client boxes):** read-only Estado only, until the box's administrator approves an Aplicar.
- **User manual:** a short Spanish manual for the release, per the team's rule.

## 13. Left to the builder

- Exact Spanish copy, layout within DESIGN.md, and the CSV encoding detection (UTF-8 or Windows-1252).
- How Ajustes lists extensions and classes of service (SQL read over SSH, as F-03 does).
- Retry and backoff on API calls inside a run (none beyond one retry for a connection reset).
