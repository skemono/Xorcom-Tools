package pbx

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ---- guard: what a trunk or ring group save may change ----

// objectSnapshot is the row of table (key = id) plus every row of every other table with that key column
// ("table:<name>#<n>", sorted, see keyedRows), compared around a save.
func objectSnapshot(ctx context.Context, p Profile, sec Secrets, table, key string, id int) (map[string]string, error) {
	snap, secs, err := keyedRows(ctx, p, sec, key, id, []string{table},
		[2]string{"obj", fmt.Sprintf("SELECT * FROM `%s` WHERE %s = %d;", table, key, id)})
	if err != nil {
		return nil, err
	}
	rows := parseBatch(secs["obj"])
	if len(rows) != 1 {
		return nil, fmt.Errorf("el objeto %d de %s no existe", id, table)
	}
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
func (cp *PortalSession) guardObject(ctx context.Context, table, key string, id int, label string, allowed []string, save func() error) error {
	before, err := objectSnapshot(ctx, cp.p, cp.sec, table, key, id)
	if err != nil {
		return err
	}
	saveErr := save()
	after, err := objectSnapshot(ctx, cp.p, cp.sec, table, key, id)
	if err != nil {
		if saveErr != nil {
			return fmt.Errorf("%w; además, no se pudo verificar %s después de guardar: %v", saveErr, label, err)
		}
		return fmt.Errorf("no se pudo verificar %s después de guardar: %w", label, err)
	}
	if d := snapChanges(before, after, allowed); len(d) > 0 {
		msg := fmt.Sprintf("la PBX cambió campos que F-04 no pidió: %s (revise %s en el portal)", strings.Join(d, "; "), label)
		if saveErr != nil {
			return fmt.Errorf("%w; además, %s", saveErr, msg)
		}
		return errors.New(msg)
	}
	return saveErr
}

// ---- trunk and ring group ----

// createViciTrunk is the trunks_form add: SIP peer vicidial<S> (outgoing_username) to the Vici voice IP.
// register_flag is left out (an unchecked toggle is absent); the portal needs an Apply afterwards.
func (cp *PortalSession) createViciTrunk(ctx context.Context, c LinkConfig) error {
	_, err := cp.pt.call(ctx, [][2]string{{"technology", "sip"}, {"description", trunkDesc(c.ViciName)}, {"profile_id", "1"},
		{"class_of_service_id", strconv.Itoa(c.CosID)}, {"ringtimer", "120"}, {"music_group_id", "1"}, {"sip_codecs[]", "ulaw"},
		{"dtmfmode", "rfc2833"}, {"outgoing_username", "vicidial" + c.Site}, {"outgoing_host", c.ViciVoiceIP}, {"outgoing_port", "5060"},
		{"outgoing_insecure", "port,invite"}, {"outgoing_trunk", "1"}, {"outgoing_qualify", "1"}, {"incoming_trunk", "1"}, {"incoming_qualify", "1"},
		{"class", "trunks"}, {"method", "put"}, {"mode", "add"}})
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

func (cp *PortalSession) createViciRingGroup(ctx context.Context, c LinkConfig, memberIDs []string) error {
	f := [][2]string{{"extension", c.RingGroup}, {"description", rgDesc(c.Site)}}
	for _, m := range memberIDs {
		f = append(f, [2]string{"list[]", m})
	}
	_, err := cp.pt.call(ctx, append(f, [][2]string{{"strategy", "ringall"}, {"ringtime", strconv.Itoa(c.RingTime)}, {"music_group_id", "1"},
		{"ringback_sound_id", ringbackFor(c.MoH, "")}, {"mod_dest", catTerminate}, {"destination_index", "1"},
		{"class", "ring_group"}, {"method", "put"}, {"mode", "add"}}...))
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

var reIntrusionRow = regexp.MustCompile(`^intrusion\[([0-9]+)\]\[(host|whitelist_enabled)\]$`)

// settingsForm loads the one settings form of a class the way the portal menu does (pbx_request defaults:
// getContent, mode add, data 0).
func (cp *PortalSession) settingsForm(ctx context.Context, class, formID string) ([][2]string, error) {
	r, err := cp.pt.request(ctx, class, "getContent", "add", "0")
	if err != nil {
		return nil, err
	}
	return formFields(r.HTML, formID)
}

// saveSettings re-posts a settings form and demands the portal's own confirmation in the reply.
func (cp *PortalSession) saveSettings(ctx context.Context, f [][2]string, class, ok string) error {
	r, err := cp.pt.call(ctx, setField(setField(setField(f, "class", class), "method", "put"), "mode", "add"))
	if err != nil {
		return err
	}
	if !strings.Contains(strings.ToLower(r.Notification.Text), ok) {
		return fmt.Errorf("el portal no confirmó el cambio (respondió «%s»)", r.Notification.Text)
	}
	return nil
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
	for _, kv := range f {
		if m := reIntrusionRow.FindStringSubmatch(kv[0]); m != nil {
			n, _ := strconv.Atoi(m[1])
			next = max(next, n+1)
			if m[2] == "host" && kv[1] == ip {
				rows = append(rows, m[1])
			}
		}
	}
	switch {
	case add && len(rows) > 0, !add && len(rows) == 0:
		return nil
	case add:
		i := strconv.Itoa(next)
		f = append(f, [2]string{"intrusion[" + i + "][host]", ip}, [2]string{"intrusion[" + i + "][whitelist_enabled]", "1"})
	default:
		f = dropFields(f, func(name string, _ int) bool {
			m := reIntrusionRow.FindStringSubmatch(name)
			return m != nil && sliceHas(rows, m[1])
		})
	}
	return cp.saveSettings(ctx, f, "intrusion_detection", "has been updated")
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
func (cp *PortalSession) setFirewall(ctx context.Context, ip string, add bool) error {
	f, err := cp.settingsForm(ctx, "firewall", "firewall_form")
	if err != nil {
		return err
	}
	var hosts, descs []string
	for _, kv := range f {
		switch kv[0] {
		case "whitelist_host[]":
			hosts = append(hosts, kv[1])
		case "whitelist_description[]":
			descs = append(descs, kv[1])
		}
	}
	if add {
		if sliceHas(hosts, ip) {
			return nil
		}
		f = append(f, [2]string{"firewall_whitelist_id[]", ""}, [2]string{"whitelist_host[]", ip}, [2]string{"whitelist_description[]", ViciCarrierDesc})
	} else {
		k := -1
		for i, h := range hosts {
			if h == ip && i < len(descs) && descs[i] == ViciCarrierDesc {
				k = i
			}
		}
		if k < 0 {
			return nil
		}
		f = dropFields(f, func(name string, n int) bool {
			return n == k && (name == "firewall_whitelist_id[]" || name == "whitelist_host[]" || name == "whitelist_description[]")
		})
	}
	return cp.saveSettings(ctx, f, "firewall", "has been applied")
}

// ---- NTP on the CompletePBX ----

// PBXNTPInstall points the PBX's chrony at the Vici, restarts it and waits for sync. It measures how far
// the clock stepped (wall clock minus uptime); a step below -10 s makes Asterisk's SIP timers misfire, so
// with no active calls it runs "sip reload", otherwise it returns a warning. viciIP must be an IPv4.
func PBXNTPInstall(ctx context.Context, p Profile, sec Secrets, viciIP string) (string, error) {
	if !isIPv4(viciIP) {
		return "", errors.New("IP inválida para la hora de la PBX")
	}
	script := `f=` + xorcomChronyFile + `
mkdir -p "$(dirname "$f")" && cat > "$f" <<'F04EOF' || exit 1
` + pbxNTPText(viciIP) + `F04EOF
w1=$(date +%s); u1=$(cut -d' ' -f1 /proc/uptime)
systemctl restart chrony || exit 1
chronyc waitsync 10 1 >/dev/null 2>&1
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
	if step < -10 && strings.Contains(out, "BUSY") {
		return fmt.Sprintf("el reloj retrocedió %d s y hay llamadas activas: ejecute «sip reload» cuando estén en 0", -step), nil
	}
	return "", nil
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
			return vw.Step(ctx, plan, s)
		case LkPBXNTP:
			if s.Action == ActRemove {
				return PBXNTPRemove(ctx, p, sec)
			}
			warn, err := PBXNTPInstall(ctx, p, sec, c.ViciVoiceIP)
			if vw != nil {
				vw.warn(warn)
			}
			return err
		case LkTrunk, LkRingGroup, LkIntrusion, LkFirewall:
			if ps == nil {
				return errors.New("falta la sesión del portal")
			}
			if !reSite.MatchString(c.Site) || !isIPv4(c.ViciVoiceIP) {
				return errors.New("sitio o IP del ViciDial inválidos")
			}
			return portalStep(ctx, p, sec, ps, c, s)
		}
		return fmt.Errorf("paso desconocido «%s»", s.Kind)
	}
}

func portalStep(ctx context.Context, p Profile, sec Secrets, ps *PortalSession, c LinkConfig, s LinkStep) error {
	add := s.Action != ActRemove
	switch s.Kind {
	case LkIntrusion:
		return ps.setIntrusion(ctx, c.ViciVoiceIP, add)
	case LkFirewall:
		return ps.setFirewall(ctx, c.ViciVoiceIP, add)
	}
	st, err := ReadLinkPBXState(ctx, p, sec, LinkAsk{Site: c.Site, ViciVoiceIP: c.ViciVoiceIP})
	if err != nil {
		return err
	}
	if s.Kind == LkTrunk {
		t := st.siteTrunk(c.Site, c.ViciVoiceIP)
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
		return ps.guardObject(ctx, "ombu_trunks", "trunk_id", t.ID, "la troncal "+t.Description, []string{"description", "class_of_service_id"},
			func() error { return ps.editViciTrunk(ctx, c, t.ID) })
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
	return ps.guardObject(ctx, "ombu_ring_groups", "ring_group_id", g.ID, "el grupo de timbrado "+g.Extension,
		[]string{"extension", "ringtime", "ringback_sound_id", "table:ombu_ring_group_members"},
		func() error { return ps.editViciRingGroup(ctx, c, g.ID, ids) })
}
