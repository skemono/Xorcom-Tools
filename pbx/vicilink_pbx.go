package pbx

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// ---- guard: what a trunk or ring group save may change ----

// objectSnapshot is the row of table (key = id) plus every row of every other table with that key column
// ("table:<name>#<n>", sorted, see keyedRows), compared around a save.
func objectSnapshot(ctx context.Context, p Profile, sec Secrets, table, key string, id int, what, tables string) (map[string]string, error) {
	snap, secs, err := keyedRows(ctx, p, sec, key, id, []string{table}, what, tables,
		[2]string{"obj", fmt.Sprintf("SELECT * FROM `%s` WHERE %s = %d;", table, key, id)})
	if err != nil {
		return nil, err
	}
	rows := parseBatch(secs["obj"])
	if len(rows) != 1 {
		return nil, fmt.Errorf("%s %d ya no existe", what, id)
	}
	maskSecrets(rows[0])
	for k, v := range rows[0] {
		snap[k] = v
	}
	return snap, nil
}

// snapChanges lists every difference between two snapshots except the allowed fields (a table entry
// "table:<name>" allows all its rows).
func snapChanges(before, after map[string]string, allowed []string) []string {
	keys := map[string]bool{}
	for k := range before {
		keys[k] = true
	}
	for k := range after {
		keys[k] = true
	}
	ok := func(k string) bool {
		for _, a := range allowed {
			if k == a || strings.HasPrefix(k, a+"#") {
				return true
			}
		}
		return false
	}
	var out []string
	for k := range keys {
		if !ok(k) && before[k] != after[k] {
			out = append(out, fmt.Sprintf("%s: «%s» → «%s»", k, before[k], after[k]))
		}
	}
	sort.Strings(out)
	return out
}

// guardObject runs save on the object (table, key = id) and fails if it changed anything but allowed.
// The portal has already saved by then, so the message says exactly what to undo by hand.
func (cp *PortalSession) guardObject(ctx context.Context, table, key string, id int, what, tables, label string, allowed []string, save func() error) error {
	before, err := objectSnapshot(ctx, cp.p, cp.sec, table, key, id, what, tables)
	if err != nil {
		return err
	}
	saveErr := save()
	after, err := objectSnapshot(ctx, cp.p, cp.sec, table, key, id, what, tables)
	var d []string
	if err == nil {
		d = snapChanges(before, after, allowed)
	}
	return guardVerdict(saveErr, err, d, label)
}

// guardVerdict is the outcome of a guarded save: the save's own error, then a failed read-back or the
// fields the save changed that F-04 did not ask for.
func guardVerdict(saveErr, readErr error, changed []string, label string) error {
	if readErr != nil {
		if saveErr != nil {
			return fmt.Errorf("%w; además, no se pudo verificar %s después de guardar: %v", saveErr, label, readErr)
		}
		return fmt.Errorf("no se pudo verificar %s después de guardar: %w", label, readErr)
	}
	if len(changed) > 0 {
		msg := fmt.Sprintf("la PBX cambió campos que F-04 no pidió: %s (revise %s en el portal)", strings.Join(changed, "; "), label)
		if saveErr != nil {
			return fmt.Errorf("%w; además, %s", saveErr, msg)
		}
		return errors.New(msg)
	}
	return saveErr
}

// ---- trunk and ring group ----

// createViciTrunk posts the served add form (every default and checkbox as the portal gives them) with
// only F-04's fields set: SIP peer vicidial<S> (outgoing_username) to the Vici voice IP, ulaw, rfc2833,
// no register_flag. The portal needs an Apply afterwards.
func (cp *PortalSession) createViciTrunk(ctx context.Context, c LinkConfig) error {
	f, err := cp.settingsForm(ctx, "trunks", "trunks_form")
	if err != nil {
		return err
	}
	if !hasField(f, "outgoing_username") {
		return errors.New("el formulario de troncales del portal no es el esperado: no se guardó nada")
	}
	for _, k := range []string{"outgoing_trunk", "outgoing_qualify", "incoming_trunk", "incoming_qualify"} {
		if !hasField(f, k) { // an unchecked toggle is left out of the form, and so out of the post
			return fmt.Errorf("la PBX sirvió la troncal con %s apagado: no se creó nada", k)
		}
	}
	for _, kv := range [][2]string{{"technology", "sip"}, {"description", trunkDesc(c.ViciName)}, {"class_of_service_id", strconv.Itoa(c.CosID)},
		{"outgoing_username", "vicidial" + c.Site}, {"outgoing_host", c.ViciVoiceIP}, {"outgoing_port", "5060"},
		{"outgoing_insecure", "port,invite"}, {"dtmfmode", "rfc2833"}} {
		f = setField(f, kv[0], kv[1])
	}
	f = dropFields(f, func(name string, _ int) bool { return name == "sip_codecs[]" || name == "register_flag" })
	f = append(f, [2]string{"sip_codecs[]", "ulaw"})
	_, err = cp.pt.call(ctx, setField(setField(setField(f, "class", "trunks"), "method", "put"), "mode", "add"))
	return err
}

// editForm loads the edit form formID of class/id and checks it is that object's (ok sees its fields).
func (cp *PortalSession) editForm(ctx context.Context, class, formID, idField string, id int, ok func([][2]string) bool) ([][2]string, error) {
	r, err := cp.pt.request(ctx, class, "getContent", "edit", strconv.Itoa(id))
	if err != nil {
		return nil, err
	}
	f, err := formFields(r.HTML, formID)
	if err != nil {
		return nil, err
	}
	if !hasFieldValue(f, idField, strconv.Itoa(id)) || !ok(f) {
		return nil, fmt.Errorf("el formulario del portal no corresponde al objeto %d: no se guardó nada", id)
	}
	return f, nil
}

func editMode(f [][2]string, class string) [][2]string {
	return setField(setField(setField(f, "class", class), "method", "put"), "mode", "edit")
}

// editViciTrunk re-posts trunk id's own form with the planner's description and class of service.
func (cp *PortalSession) editViciTrunk(ctx context.Context, c LinkConfig, id int) error {
	f, err := cp.editForm(ctx, "trunks", "trunks_form", "trunk_id", id, func(f [][2]string) bool {
		return hasFieldValue(f, "outgoing_username", "vicidial"+c.Site)
	})
	if err != nil {
		return err
	}
	f = setField(setField(f, "description", trunkDesc(c.ViciName)), "class_of_service_id", strconv.Itoa(c.CosID))
	_, err = cp.pt.call(ctx, editMode(f, "trunks"))
	return err
}

// ringbackFor: "" = ringback tone, "1" = music on hold; a music class already chosen is kept.
func ringbackFor(moh bool, current string) string {
	switch {
	case !moh:
		return ""
	case current != "":
		return current
	}
	return "1"
}

// createViciRingGroup posts the served add form with F-04's fields set; music_group_id stays the form's default.
func (cp *PortalSession) createViciRingGroup(ctx context.Context, c LinkConfig, memberIDs []string) error {
	f, err := cp.settingsForm(ctx, "ring_group", "ring_group_form")
	if err != nil {
		return err
	}
	if !hasField(f, "extension") {
		return errors.New("el formulario de grupos de timbrado del portal no es el esperado: no se guardó nada")
	}
	for _, kv := range [][2]string{{"extension", c.RingGroup}, {"description", rgDesc(c.Site)}, {"strategy", "ringall"},
		{"ringtime", strconv.Itoa(c.RingTime)}, {"ringback_sound_id", ringbackFor(c.MoH, "")}, {"mod_dest", catTerminate}, {"destination_index", "1"}} {
		f = setField(f, kv[0], kv[1])
	}
	f = dropFields(f, func(name string, _ int) bool { return name == "list[]" })
	for _, m := range memberIDs {
		f = append(f, [2]string{"list[]", m})
	}
	_, err = cp.pt.call(ctx, setField(setField(setField(f, "class", "ring_group"), "method", "put"), "mode", "add"))
	return err
}

func (cp *PortalSession) editViciRingGroup(ctx context.Context, c LinkConfig, id int, memberIDs []string) error {
	f, err := cp.editForm(ctx, "ring_group", "ring_group_form", "ring_group_id", id, func([][2]string) bool { return true })
	if err != nil {
		return err
	}
	cur := ""
	for _, kv := range f {
		if kv[0] == "ringback_sound_id" {
			cur = kv[1]
		}
	}
	f = setField(setField(setField(f, "extension", c.RingGroup), "ringtime", strconv.Itoa(c.RingTime)), "ringback_sound_id", ringbackFor(c.MoH, cur))
	f = editMode(dropFields(f, func(name string, _ int) bool { return name == "list[]" }), "ring_group")
	for _, m := range memberIDs {
		f = append(f, [2]string{"list[]", m})
	}
	_, err = cp.pt.call(ctx, f)
	return err
}

// dropFields removes the fields drop says so for; n counts the earlier fields of the same name.
func dropFields(f [][2]string, drop func(name string, n int) bool) [][2]string {
	seen := map[string]int{}
	out := make([][2]string, 0, len(f))
	for _, kv := range f {
		n := seen[kv[0]]
		seen[kv[0]]++
		if !drop(kv[0], n) {
			out = append(out, kv)
		}
	}
	return out
}

// memberIDs maps extension numbers to the extension_id values the ring group form posts.
func memberIDs(st LinkPBXState, nums []string) ([]string, error) {
	var ids []string
	for _, n := range nums {
		found := false
		for _, e := range st.Extensions {
			if e.Number == n {
				ids, found = append(ids, strconv.Itoa(e.ID)), true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("la extensión %s no existe en la PBX", n)
		}
	}
	return ids, nil
}

// ---- whitelists (applied at once by the portal, no Apply) ----

var errIncompleteForm = errors.New("la PBX no devolvió el formulario completo: no se guardó nada")

var reIntrusionRow = regexp.MustCompile(`^intrusion\[([0-9]+)\]\[(host|whitelist_enabled)\]$`)

// The tables a whitelist save rewrites, each with its own id column: left out of the comparison, since
// the portal renumbers rows on a save.
var (
	intrusionTables = map[string]string{"ombu_intrusion_whitelist": "intrusion_whitelist_id"}
	firewallTables  = map[string]string{"ombu_firewall_rules": "firewall_rule_id", "ombu_firewall_services": "firewall_service_id",
		"ombu_firewall_whitelist": "firewall_whitelist_id", fwDirectTable: ""}
)

// CompletePBX 5 keeps the firewall whitelist in firewalld's direct rules, host only, and leaves
// ombu_firewall_whitelist empty (lab, 2026-12-11). fwDirectTable reads those hosts like a one-column table.
const (
	fwDirectTable  = "firewalld_direct"
	fwDirectFile   = "/etc/firewalld/direct.xml"
	fwDirectScript = `echo host; sed -n "s/.*chain=\"ombu_white_list\"[^>]*>-s '\{0,1\}\([^' ]*\)'\{0,1\} -j ACCEPT<.*/\1/p" ` + fwDirectFile + ` 2>/dev/null; true`
)

// tableRows reads every row of the tables in one SSH script: what a settings form must carry, and the
// before and after of its save.
func tableRows(ctx context.Context, p Profile, sec Secrets, tables map[string]string) (map[string][]map[string]string, error) {
	names := slices.Sorted(maps.Keys(tables))
	var b strings.Builder
	for _, t := range names {
		if t == fwDirectTable {
			shSection(&b, t, fwDirectScript)
			continue
		}
		sqlSection(&b, t, "SELECT * FROM `"+t+"`;")
	}
	out, err := SSHExec(ctx, p, sec.SSH, sec.SSHKey, "bash -s", strings.NewReader(b.String()))
	if err != nil {
		return nil, fmt.Errorf("no se pudieron leer las listas de la PBX: %w", err)
	}
	secs, err := splitSections(out)
	if err != nil {
		return nil, err
	}
	if err := needSections(secs, "de la PBX", names...); err != nil {
		return nil, err
	}
	rows := map[string][]map[string]string{}
	for _, t := range names {
		rows[t] = parseBatch(secs[t])
	}
	return rows, nil
}

// tableChanges lists the rows that differ between two reads (each table's id column left out); the rows
// mine says are F-04's own are not compared.
func tableChanges(tables map[string]string, before, after map[string][]map[string]string, mine func(table string, r map[string]string) bool) []string {
	var out []string
	for _, t := range slices.Sorted(maps.Keys(tables)) {
		canon := func(r map[string]string) string {
			cols := make([]string, 0, len(r))
			for k, v := range r {
				if k != tables[t] {
					cols = append(cols, k+"="+strconv.Quote(v))
				}
			}
			sort.Strings(cols)
			return strings.Join(cols, " ")
		}
		n := map[string]int{}
		for _, r := range before[t] {
			if !mine(t, r) {
				n[canon(r)]++
			}
		}
		for _, r := range after[t] {
			if !mine(t, r) {
				n[canon(r)]--
			}
		}
		for _, k := range slices.Sorted(maps.Keys(n)) {
			switch {
			case n[k] > 0:
				out = append(out, fmt.Sprintf("%s: se quitó «%s»", t, k))
			case n[k] < 0:
				out = append(out, fmt.Sprintf("%s: apareció «%s»", t, k))
			}
		}
	}
	return out
}

// guardTables posts a settings form (save) and fails if any row of its tables changed besides F-04's own.
func (cp *PortalSession) guardTables(ctx context.Context, tables map[string]string, before map[string][]map[string]string, label string,
	mine func(string, map[string]string) bool, save func() error) error {
	saveErr := save()
	after, err := tableRows(ctx, cp.p, cp.sec, tables)
	var d []string
	if err == nil {
		d = tableChanges(tables, before, after, mine)
	}
	return guardVerdict(saveErr, err, d, label)
}

func sqlText(s string) string {
	if s == "NULL" {
		return ""
	}
	return s
}

// settingsForm loads the served form (a settings page or an add form) of a class the way the portal menu does (pbx_request defaults:
// getContent, mode add, data 0).
func (cp *PortalSession) settingsForm(ctx context.Context, class, formID string) ([][2]string, error) {
	r, err := cp.pt.request(ctx, class, "getContent", "add", "0")
	if err != nil {
		return nil, err
	}
	return formFields(r.HTML, formID)
}

// saveSettings re-posts a settings form; the portal applies it at once, and a refusal fails the call.
func (cp *PortalSession) saveSettings(ctx context.Context, f [][2]string, class string) error {
	_, err := cp.pt.call(ctx, setField(setField(setField(f, "class", class), "method", "put"), "mode", "add"))
	return err
}

// setIntrusion adds ip to (add) or removes it from the Intrusion Detection whitelist: the whole form is
// re-posted with or without its row. Rows are matched by host: the portal renumbers them on every save.
func (cp *PortalSession) setIntrusion(ctx context.Context, ip string, add bool) error {
	f, err := cp.settingsForm(ctx, "intrusion_detection", "intrusion_detection_form")
	if err != nil {
		return err
	}
	f = dropFields(f, func(name string, _ int) bool { return strings.HasPrefix(name, "intrusion[{{row-count-placeholder}}]") })
	next, rows := 0, []string(nil) // rows: the index of the row holding ip
	hosts, on := map[string]string{}, map[string]bool{}
	for _, kv := range f {
		if m := reIntrusionRow.FindStringSubmatch(kv[0]); m != nil {
			n, _ := strconv.Atoi(m[1])
			next = max(next, n+1)
			if m[2] == "whitelist_enabled" {
				on[m[1]] = isYes(kv[1])
				continue
			}
			hosts[m[1]] = kv[1]
			if kv[1] == ip {
				rows = append(rows, m[1])
			}
		}
	}
	if add && len(rows) > 0 || !add && len(rows) == 0 {
		return nil
	}
	db, err := tableRows(ctx, cp.p, cp.sec, intrusionTables)
	if err != nil {
		return err
	}
	// the post replaces every row and setting: a form that lacks one would delete or reset it
	for _, k := range []string{"maxretry", "findtime", "bantime", "destemail"} {
		if !hasField(f, k) {
			return errIncompleteForm
		}
	}
	for _, r := range db["ombu_intrusion_whitelist"] {
		held := false
		for n, h := range hosts {
			held = held || (h == r["host"] && on[n] == isYes(r["whitelist_enabled"]))
		}
		if !held {
			return errIncompleteForm
		}
	}
	if add {
		i := strconv.Itoa(next)
		f = append(f, [2]string{"intrusion[" + i + "][host]", ip}, [2]string{"intrusion[" + i + "][whitelist_enabled]", "1"})
	} else {
		f = dropFields(f, func(name string, _ int) bool {
			m := reIntrusionRow.FindStringSubmatch(name)
			return m != nil && sliceHas(rows, m[1])
		})
	}
	return cp.guardTables(ctx, intrusionTables, db, "la lista blanca de Intrusion Detection",
		func(_ string, r map[string]string) bool { return r["host"] == ip },
		func() error { return cp.saveSettings(ctx, f, "intrusion_detection") })
}

func sliceHas(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// setFirewall adds ip to the firewall whitelist (described as F-04's) or removes F-04's own row for it.
// on is firewalld running on the PBX: then the served form must carry the firewall's enabled switch.
func (cp *PortalSession) setFirewall(ctx context.Context, ip string, add, on bool) error {
	f, err := cp.settingsForm(ctx, "firewall", "firewall_form")
	if err != nil {
		return err
	}
	var hosts, descs, rules, services []string
	for _, kv := range f {
		switch kv[0] {
		case "whitelist_host[]":
			hosts = append(hosts, kv[1])
		case "whitelist_description[]":
			descs = append(descs, kv[1])
		case "firewall_rule_id[]":
			rules = append(rules, kv[1])
		case "firewall_service_id[]":
			services = append(services, kv[1])
		}
	}
	row := func(host, desc string) int { // the form's whitelist row with that host and description, or -1
		for i, h := range hosts {
			if h == host && i < len(descs) && descs[i] == desc {
				return i
			}
		}
		return -1
	}
	k := row(ip, ViciCarrierDesc)
	if add && sliceHas(hosts, ip) || !add && k < 0 {
		return nil
	}
	db, err := tableRows(ctx, cp.p, cp.sec, firewallTables)
	if err != nil {
		return err
	}
	// the post replaces the switch, every rule, service and row: a form that lacks one would turn it off or delete it
	if on && !hasField(f, "enabled") {
		return errIncompleteForm
	}
	for _, r := range db["ombu_firewall_rules"] {
		if !sliceHas(rules, r["firewall_rule_id"]) {
			return errIncompleteForm
		}
	}
	for _, r := range db["ombu_firewall_services"] {
		if !sliceHas(services, r["firewall_service_id"]) {
			return errIncompleteForm
		}
	}
	for _, r := range db["ombu_firewall_whitelist"] {
		if row(sqlText(r["host"]), sqlText(r["description"])) < 0 {
			return errIncompleteForm
		}
	}
	for _, r := range db[fwDirectTable] {
		if !sliceHas(hosts, r["host"]) {
			return errIncompleteForm
		}
	}
	if add {
		f = append(f, [2]string{"firewall_whitelist_id[]", ""}, [2]string{"whitelist_host[]", ip}, [2]string{"whitelist_description[]", ViciCarrierDesc})
	} else {
		f = dropFields(f, func(name string, n int) bool {
			return n == k && (name == "firewall_whitelist_id[]" || name == "whitelist_host[]" || name == "whitelist_description[]")
		})
	}
	return cp.guardTables(ctx, firewallTables, db, "el firewall", func(t string, r map[string]string) bool {
		return r["host"] == ip && (t == fwDirectTable || t == "ombu_firewall_whitelist" && r["description"] == ViciCarrierDesc)
	}, func() error { return cp.saveSettings(ctx, f, "firewall") })
}

// ---- NTP on the CompletePBX ----

// PBXNTPInstall points the PBX's chrony at the Vici, restarts it and waits for sync. It measures how far
// the clock stepped (wall clock minus uptime); a step below -10 s makes Asterisk's SIP timers misfire, so
// with no active calls it runs "sip reload", otherwise it returns a warning. When chrony never confirms the sync
// the step may be unmeasured, which is a warning too. viciIP must be an IPv4.
func PBXNTPInstall(ctx context.Context, p Profile, sec Secrets, viciIP string) (string, error) {
	if !isIPv4(viciIP) {
		return "", errors.New("IP inválida para la hora de la PBX")
	}
	script := `f=` + xorcomChronyFile + `
mkdir -p "$(dirname "$f")" && cat > "$f" <<'F04EOF' || exit 1
` + pbxNTPText(viciIP) + `F04EOF
w1=$(date +%s); u1=$(cut -d' ' -f1 /proc/uptime)
systemctl restart chrony || exit 1
chronyc waitsync 10 1 >/dev/null 2>&1 || echo NOSYNC
w2=$(date +%s); u2=$(cut -d' ' -f1 /proc/uptime)
step=$(awk -v a="$w1" -v b="$w2" -v c="$u1" -v d="$u2" 'BEGIN { printf "%d", (b - a) - (d - c) }')
echo "STEP $step"
if [ "$step" -lt -10 ]; then
  calls=$(asterisk -rx 'core show channels count' 2>/dev/null | sed -n 's/^\([0-9][0-9]*\) active call.*/\1/p')
  if [ "$calls" = 0 ]; then asterisk -rx 'sip reload' >/dev/null || exit 1; echo RELOAD; else echo BUSY; fi
fi
`
	out, err := SSHExec(ctx, p, sec.SSH, sec.SSHKey, "bash -s", strings.NewReader(script))
	if err != nil {
		return "", fmt.Errorf("no se pudo configurar la hora en la PBX: %w", err)
	}
	var step int
	if m := regexp.MustCompile(`(?m)^STEP (-?[0-9]+)$`).FindStringSubmatch(out); m != nil {
		step, _ = strconv.Atoi(m[1])
	} else {
		return "", errors.New("la PBX no informó el salto del reloj")
	}
	var warn []string
	if step < -10 && strings.Contains(out, "BUSY") {
		warn = append(warn, fmt.Sprintf("el reloj retrocedió %d s y hay llamadas activas: ejecute «sip reload» cuando estén en 0", -step))
	}
	if strings.Contains(out, "NOSYNC") {
		warn = append(warn, "chrony no confirmó la hora del ViciDial: el salto del reloj puede no estar medido; si el reloj retrocedió, ejecute «sip reload» a mano")
	}
	return strings.Join(warn, "; "), nil
}

// PBXNTPRemove deletes F-04's chrony file and restarts chrony.
func PBXNTPRemove(ctx context.Context, p Profile, sec Secrets) error {
	if _, err := SSHExec(ctx, p, sec.SSH, sec.SSHKey, "bash -s", strings.NewReader("rm -f "+xorcomChronyFile+"\nsystemctl restart chrony || exit 1\n")); err != nil {
		return fmt.Errorf("no se pudo quitar la hora de la PBX: %w", err)
	}
	return nil
}

// ---- the step runner ----

// LinkStepRunner performs one plan step: Vici kinds through vw, NTP over SSH, the rest through the portal
// session ps (trunk and ring group re-read the PBX first for ids; their saves wait for the portal's Apply).
func LinkStepRunner(p Profile, sec Secrets, ps *PortalSession, vw *ViciWriter, plan LinkPlan) func(context.Context, LinkStep) error {
	return func(ctx context.Context, s LinkStep) error {
		c := plan.Config
		switch s.Kind {
		case LkCarrier, LkCampaign, LkCampStatus, LkRecycle, LkList, LkUsers, LkAgent, LkViciNTP:
			if vw == nil {
				return errors.New("falta el acceso al ViciDial")
			}
			return vw.Step(ctx, plan, s)
		case LkPBXNTP:
			if s.Action == ActRemove {
				return PBXNTPRemove(ctx, p, sec)
			}
			if vw == nil { // the warning has nowhere to go
				return errors.New("falta el acceso al ViciDial")
			}
			warn, err := PBXNTPInstall(ctx, p, sec, c.ViciVoiceIP)
			vw.warn(warn)
			return err
		case LkTrunk, LkRingGroup, LkIntrusion, LkFirewall:
			if ps == nil {
				return errors.New("falta la sesión del portal")
			}
			return portalStep(ctx, p, sec, ps, c, s)
		}
		return fmt.Errorf("paso desconocido «%s»", s.Kind)
	}
}

// stepHost is the Vici address a PBX step is about. A removal takes it from the step (the host the
// planner found on the PBX), because the installed config may not know it; everything else uses the config.
func stepHost(c LinkConfig, s LinkStep) string {
	if s.Action == ActRemove {
		if h := strings.TrimPrefix(s.Before, "hacia "); isIPv4(h) {
			return h
		}
	}
	return c.ViciVoiceIP
}

func portalStep(ctx context.Context, p Profile, sec Secrets, ps *PortalSession, c LinkConfig, s LinkStep) error {
	if !reSite.MatchString(c.Site) {
		return errors.New("el código de sitio debe ser de dos dígitos, del 10 al 99")
	}
	add, host := s.Action != ActRemove, stepHost(c, s)
	if s.Kind != LkRingGroup && !isIPv4(host) { // a ring group is found by its description
		return errors.New("IP del ViciDial inválida")
	}
	ask := LinkAsk{Site: c.Site}
	if isIPv4(host) {
		ask.ViciVoiceIP = host
	}
	st, err := ReadLinkPBXState(ctx, p, sec, ask)
	if err != nil {
		return err
	}
	switch s.Kind {
	case LkIntrusion:
		return ps.setIntrusion(ctx, host, add)
	case LkFirewall:
		return ps.setFirewall(ctx, host, add, st.FirewallOn)
	case LkTrunk:
		t := st.siteTrunk(c.Site, host)
		switch {
		case !add:
			if t == nil {
				return nil
			}
			return ps.del(ctx, "trunks", t.ID)
		case s.Action == ActCreate:
			return ps.createViciTrunk(ctx, c)
		case t == nil:
			return errors.New("la troncal del ViciDial ya no existe")
		}
		return ps.guardObject(ctx, "ombu_trunks", "trunk_id", t.ID, "la troncal", "troncales", "la troncal "+t.Description,
			[]string{"description", "class_of_service_id"}, func() error { return ps.editViciTrunk(ctx, c, t.ID) })
	}
	g := st.ringGroup(c.Site)
	if !add {
		if g == nil {
			return nil
		}
		return ps.del(ctx, "ring_group", g.ID)
	}
	ids, err := memberIDs(st, c.Members)
	if err != nil {
		return err
	}
	if s.Action == ActCreate {
		return ps.createViciRingGroup(ctx, c, ids)
	}
	if g == nil {
		return errors.New("el grupo de timbrado del ViciDial ya no existe")
	}
	return ps.guardObject(ctx, "ombu_ring_groups", "ring_group_id", g.ID, "el grupo de timbrado", "grupos de timbrado", "el grupo de timbrado "+g.Extension,
		[]string{"extension", "ringtime", "ringback_sound_id", "table:ombu_ring_group_members"},
		func() error { return ps.editViciRingGroup(ctx, c, g.ID, ids) })
}
