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

// Step kinds, in install order; Quitar runs them in reverse.
const (
	LkCarrier    = "carrier"
	LkCampaign   = "campaign"
	LkCampStatus = "campstatus"
	LkRecycle    = "recycle"
	LkList       = "list"
	LkUsers      = "users"
	LkAgent      = "agent"
	LkViciNTP    = "vicintp"
	LkTrunk      = "trunk"
	LkRingGroup  = "ringgroup"
	LkIntrusion  = "intrusion"
	LkFirewall   = "firewall"
	LkPBXNTP     = "pbxntp"
	LkPeer       = "peer" // read-back lines, not planned steps
)

const (
	ActCreate     = "crear"
	ActChange     = "cambiar"
	ActRemove     = "quitar"
	ActDeactivate = "desactivar"
)

const (
	linkSkipDone      = "ya estaba así"
	linkInList        = "ya estaba en la lista"
	linkIntrusionKept = "la IP del ViciDial se deja en la lista blanca de Intrusion Detection"
	linkStopFirst     = "detenga la campaña en F-05"
)

// LinkStep is one line of the plan. Box is "vici" or "pbx".
type LinkStep struct{ Kind, Box, Action, Label, Before, After, Status, Error string }

type LinkPlan struct {
	Remove             bool
	Config             LinkConfig
	Steps              []LinkStep
	Dialplan, Account  string // carrier texts the carrier step writes ("" on Quitar)
	AddUsers, DelUsers []string
	Warnings           []string
}

var reLinkedCarrier = regexp.MustCompile(`^XCOM[0-9]{2}$`)

func boxOf(kind string) string {
	switch kind {
	case LkTrunk, LkRingGroup, LkIntrusion, LkFirewall, LkPBXNTP:
		return "pbx"
	}
	return "vici"
}

// linkName keeps letters, digits and spaces, at most 20 characters: the part of a profile name that goes into object names.
func linkName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == ' ' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			b.WriteRune(r)
		}
	}
	t := strings.TrimSpace(b.String())
	if len(t) > 20 {
		t = strings.TrimSpace(t[:20])
	}
	return t
}

func campID(site string) string        { return "XCOM" + site }
func listID(site string) string        { return site + "001" }
func userID(site string, n int) string { return fmt.Sprintf("9%s%02d", site, n) }

func objName(pbxName string) string    { return strings.TrimSpace("XORCOM " + linkName(pbxName)) }
func trunkDesc(viciName string) string { return strings.TrimSpace("ViciDIAL " + linkName(viciName)) }
func rgDesc(site string) string        { return "ViciDIAL " + site }

func ownedName(n string) bool { return strings.HasPrefix(n, "XORCOM") }

func (vs ViciState) carrierByName(name string) *ViciCarrier {
	for i, c := range vs.Carriers {
		if c.ID == name || c.Name == name {
			return &vs.Carriers[i]
		}
	}
	return nil
}

func (vs ViciState) campaign(id string) *ViciCampaign {
	for i, c := range vs.Campaigns {
		if c.ID == id {
			return &vs.Campaigns[i]
		}
	}
	return nil
}

func (vs ViciState) list(id string) *ViciList {
	for i, l := range vs.Lists {
		if l.ID == id {
			return &vs.Lists[i]
		}
	}
	return nil
}

func (vs ViciState) agentOf(site string) *ViciRemoteAgent {
	for i, a := range vs.Agents {
		if a.UserStart == userID(site, 1) || a.Campaign == campID(site) {
			return &vs.Agents[i]
		}
	}
	return nil
}

func (vs ViciState) isVici(host string) bool {
	if host == "" {
		return false
	}
	if host == vs.ServerIP || host == vs.RouteSrc {
		return true
	}
	for _, a := range vs.Addrs {
		if a == host {
			return true
		}
	}
	return false
}

// ownCarrier is the F-04 carrier of a site.
func ownCarrier(vs ViciState, site string) *ViciCarrier {
	if c := vs.carrierByName(campID(site)); c != nil && c.Description == ViciCarrierDesc {
		return c
	}
	return nil
}

// LinkedSite returns the site code of the F-04 carrier whose host is this PBX.
func LinkedSite(vs ViciState, pbxVoiceIP string) (string, bool) {
	for _, c := range vs.Carriers {
		if c.Description == ViciCarrierDesc && c.Host == pbxVoiceIP && reLinkedCarrier.MatchString(c.Name) {
			return strings.TrimPrefix(c.Name, "XCOM"), true
		}
	}
	return "", false
}

// carrierOverlap names the first active carrier (other than skip) with a pattern that overlaps a site's patterns.
func carrierOverlap(vs ViciState, site string, skip *ViciCarrier) string {
	mine := []string{"_9" + site + "X.", "_8888" + site + "X."}
	for i, c := range vs.Carriers {
		if !c.Active || &vs.Carriers[i] == skip {
			continue
		}
		for _, p := range CarrierPatterns(c.Dialplan) {
			for _, m := range mine {
				if PatternsOverlap(p, m) {
					return fmt.Sprintf("el carrier «%s» ya atiende el patrón %s", c.Name, p)
				}
			}
		}
	}
	return ""
}

func (vs ViciState) hasNTPFile(f string) bool { _, ok := vs.NTPFiles[f]; return ok }

func siteUsers(vs ViciState, site string) []string {
	var r []string
	for _, u := range vs.Users {
		if len(u) == 5 && strings.HasPrefix(u, "9"+site) {
			r = append(r, u)
		}
	}
	sort.Strings(r)
	return r
}

// NextSiteCode returns the lowest site code 10-99 with nothing of it on the Vici; "" means none free.
func NextSiteCode(vs ViciState) string {
	for n := 10; n <= 99; n++ {
		s := strconv.Itoa(n)
		if vs.carrierByName(campID(s)) != nil || vs.campaign(campID(s)) != nil || vs.list(listID(s)) != nil ||
			carrierOverlap(vs, s, nil) != "" {
			continue
		}
		taken := false
		for _, u := range vs.Users {
			taken = taken || u == userID(s, 1)
		}
		if !taken {
			return s
		}
	}
	return ""
}

func (ps LinkPBXState) ringGroup(site string) *XRingGroup {
	for i, g := range ps.RingGroups {
		if g.Description == rgDesc(site) {
			return &ps.RingGroups[i]
		}
	}
	return nil
}

func hasQueue(ps LinkPBXState, ext string) bool {
	for _, q := range ps.Queues {
		if q.Extension == ext {
			return true
		}
	}
	return false
}

// installedDest is the destination kind the PBX and the remote agent show for the site; "" when none is installed.
func installedDest(vs ViciState, ps LinkPBXState, site string) string {
	if ps.ringGroup(site) != nil {
		return "ringgroup"
	}
	if a := vs.agentOf(site); a != nil && hasQueue(ps, strings.TrimPrefix(a.ConfExten, "8888"+site)) {
		return "queue"
	}
	return ""
}

func (ps LinkPBXState) viciTrunk(vs ViciState) *XTrunk {
	for i, t := range ps.Trunks {
		if strings.HasPrefix(t.Description, "ViciDIAL") && vs.isVici(t.Host) {
			return &ps.Trunks[i]
		}
	}
	return nil
}

func (ps LinkPBXState) ownFirewall(host string) *XWhite {
	for i, w := range ps.Firewall {
		if w.Description == ViciCarrierDesc && w.Host == host {
			return &ps.Firewall[i]
		}
	}
	return nil
}

// InstalledConfig rebuilds the settings of the link installed for a site from both read states. false means
// the carrier is missing or its text does not parse ("distinto").
func InstalledConfig(vs ViciState, ps LinkPBXState, site string) (LinkConfig, bool) {
	cr := ownCarrier(vs, site)
	if cr == nil {
		return LinkConfig{}, false
	}
	c, ok := ParseCarrier(cr.Account, cr.Dialplan)
	if !ok || c.Site != site {
		return LinkConfig{}, false
	}
	if t := ps.viciTrunk(vs); t != nil {
		c.ViciVoiceIP, c.CosID = t.Host, t.CosID
	} else {
		c.ViciVoiceIP = ps.PeerAddr
	}
	if g := ps.ringGroup(site); g != nil {
		c.Dest, c.RingGroup, c.Members = "ringgroup", g.Extension, g.Members
	} else if a := vs.agentOf(site); a != nil {
		c.Dest, c.Queue = "queue", strings.TrimPrefix(a.ConfExten, "8888"+site)
	}
	if a := vs.agentOf(site); a != nil {
		c.Lines = a.Lines
	}
	if cp := vs.campaign(campID(site)); cp != nil {
		c.CallTime, c.Record = cp.CallTime, cp.Recording == "ALLCALLS"
	}
	for _, r := range vs.Recycles {
		if r.Campaign == campID(site) && r.Status == "SINAG" {
			c.RecycleDelay, c.RecycleMax = r.Delay, r.Max
		}
	}
	for _, w := range ps.Intrusion {
		c.Fail2ban = c.Fail2ban || w.Host == c.ViciVoiceIP
	}
	c.Firewall = ps.ownFirewall(c.ViciVoiceIP) != nil
	c.NTP = strings.TrimSpace(ps.NTPFile) != ""
	return c, true
}

// diff collects the fields that differ between what is installed and what is wanted.
type diff struct{ before, after []string }

func (d *diff) set(field string, have, want any) {
	if h, w := fmt.Sprint(have), fmt.Sprint(want); h != w {
		d.before, d.after = append(d.before, field+": "+h), append(d.after, field+": "+w)
	}
}

// piece turns "found" and "what differs" into crear, cambiar or omitir; a block wins over all three.
func piece(kind, label string, found bool, want string, d diff, block string) LinkStep {
	s := LinkStep{Kind: kind, Box: boxOf(kind), Label: label, Status: CbNew}
	switch {
	case !found:
		s.Action, s.Before, s.After = ActCreate, "no existe", want
	case len(d.before) > 0:
		s.Action, s.Before, s.After = ActChange, strings.Join(d.before, ", "), strings.Join(d.after, ", ")
	default:
		s.Action, s.Before, s.After, s.Status = ActChange, want, linkSkipDone, CbSkip
	}
	if block != "" {
		s.Status, s.Error = CbBlocked, block
	}
	return s
}

func gone(kind, action, label, before string) LinkStep {
	return LinkStep{Kind: kind, Box: boxOf(kind), Action: action, Label: label, Before: before, After: "no existe", Status: CbNew}
}

func yn(b bool) string {
	if b {
		return "Y"
	}
	return "N"
}

func sortedCopy(s []string) []string {
	r := append([]string(nil), s...)
	sort.Strings(r)
	return r
}

// planSteps lists what the wanted config needs, without any refusal (the read-back reuses it).
func planSteps(vs ViciState, ps LinkPBXState, c LinkConfig) LinkPlan {
	S, camp, lid := c.Site, campID(c.Site), listID(c.Site)
	plan := LinkPlan{Config: c, Dialplan: CarrierDialplan(c), Account: CarrierAccount(c)}
	add := func(s LinkStep) { plan.Steps = append(plan.Steps, s) }
	name := objName(c.PBXName)

	// carrier
	own, same := ownCarrier(vs, S), vs.carrierByName(camp)
	block := ""
	switch {
	case same != nil && own == nil:
		block = fmt.Sprintf("ya existe un carrier «%s» que no es de F-04", same.Name)
	default:
		block = carrierOverlap(vs, S, own)
	}
	if block == "" {
		for i, o := range vs.Carriers {
			if &vs.Carriers[i] != own && o.Host == c.PBXVoiceIP {
				block = fmt.Sprintf("el carrier «%s» ya apunta a la PBX %s", o.Name, c.PBXVoiceIP)
			}
		}
	}
	if block == "" {
		nums := make([]string, 0, len(vs.Probes))
		for n := range vs.Probes {
			nums = append(nums, n)
		}
		sort.Strings(nums)
		mine := map[string]bool{}
		for _, p := range CarrierPatterns(plan.Dialplan) {
			mine[p] = true
		}
		for _, n := range nums {
			for _, p := range vs.Probes[n] {
				if !mine[p] && block == "" {
					block = fmt.Sprintf("el número %s ya lo atiende el patrón %s del Vici", n, p)
				}
			}
		}
	}
	cs := piece(LkCarrier, "Carrier "+camp, own != nil, plan.Dialplan, diff{}, block)
	if own != nil {
		switch {
		case normalizeLines(own.Dialplan) != plan.Dialplan:
			cs.Action, cs.Before, cs.After, cs.Status = ActChange, own.Dialplan, plan.Dialplan, CbNew
		case normalizeLines(own.Account) != plan.Account:
			cs.Action, cs.Before, cs.After, cs.Status = ActChange, own.Account, plan.Account, CbNew
		case !own.Active:
			cs.Action, cs.Before, cs.After, cs.Status = ActChange, "inactivo", "activo", CbNew
		}
		if block != "" {
			cs.Status = CbBlocked
		}
	}
	add(cs)

	// campaign
	cp := vs.campaign(camp)
	var d diff
	block = ""
	if cp != nil {
		if !ownedName(cp.Name) {
			block = fmt.Sprintf("ya existe la campaña %s («%s») y no es de F-04", camp, cp.Name)
		}
		rec := "NEVER"
		if c.Record {
			rec = "ALLCALLS"
		}
		d.set("método", cp.DialMethod, "RATIO")
		d.set("prefijo", cp.DialPrefix, "9"+S)
		d.set("omitir código de país", yn(cp.OmitPhoneCode), "Y")
		d.set("dial_timeout", cp.DialTimeout, c.RingTime)
		d.set("horario", cp.CallTime, c.CallTime)
		d.set("grabación", cp.Recording, rec)
		d.set("estados a marcar", "«"+cp.DialStatuses+"»", "« NEW -»")
	}
	add(piece(LkCampaign, "Campaña "+camp, cp != nil, fmt.Sprintf("RATIO, prefijo 9%s, dial_timeout %d, horario %s", S, c.RingTime, c.CallTime), d, block))
	campOwned := cp != nil && ownedName(cp.Name)

	// SINAG status and recycle rule
	var st *ViciCampStatus
	for i, s := range vs.CampStatuses {
		if s.Campaign == camp && s.Status == "SINAG" {
			st = &vs.CampStatuses[i]
		}
	}
	var rc *ViciRecycle
	for i, r := range vs.Recycles {
		if r.Campaign == camp && r.Status == "SINAG" {
			rc = &vs.Recycles[i]
		}
	}
	switch {
	case c.NoAnswer:
		d = diff{}
		if st != nil {
			d.set("seleccionable", yn(st.Selectable), "N")
		}
		add(piece(LkCampStatus, "Estado SINAG (sin agente)", st != nil, "SINAG, no seleccionable", d, ""))
		d = diff{}
		if rc != nil {
			d.set("espera", rc.Delay, c.RecycleDelay)
			d.set("intentos", rc.Max, c.RecycleMax)
			d.set("activo", yn(rc.Active), "Y")
		}
		add(piece(LkRecycle, "Reciclaje de SINAG", rc != nil, fmt.Sprintf("cada %d s, %d intentos", c.RecycleDelay, c.RecycleMax), d, ""))
	default:
		if st != nil {
			add(gone(LkCampStatus, ActRemove, "Estado SINAG (sin agente)", "SINAG"))
		}
		if rc != nil {
			add(gone(LkRecycle, ActRemove, "Reciclaje de SINAG", fmt.Sprintf("cada %d s, %d intentos", rc.Delay, rc.Max)))
		}
	}

	// list
	ls := vs.list(lid)
	d, block = diff{}, ""
	if ls != nil {
		if !ownedName(ls.Name) || (ls.Campaign != camp && ls.Campaign != "") {
			block = fmt.Sprintf("ya existe la lista %s («%s») y no es de F-04", lid, ls.Name)
		}
		d.set("activa", yn(ls.Active), "Y")
		d.set("campaña", ls.Campaign, camp)
	}
	add(piece(LkList, "Lista "+lid, ls != nil, name+", activa", d, block))

	// users
	ag := vs.agentOf(S)
	have, wantU := map[string]bool{}, []string{}
	for _, u := range siteUsers(vs, S) {
		have[u] = true
	}
	for i := 1; i <= c.Lines; i++ {
		wantU = append(wantU, userID(S, i))
	}
	want := map[string]bool{}
	for _, u := range wantU {
		want[u] = true
		if !have[u] {
			plan.AddUsers = append(plan.AddUsers, u)
		}
	}
	owned := campOwned || ag != nil
	if owned {
		for _, u := range siteUsers(vs, S) {
			if !want[u] {
				plan.DelUsers = append(plan.DelUsers, u)
			}
		}
	}
	block = ""
	if !owned {
		for _, u := range wantU {
			if have[u] && block == "" {
				block = fmt.Sprintf("ya existe el usuario %s y no es de F-04", u)
			}
		}
		if block != "" {
			plan.AddUsers = wantU
		}
	}
	var nHave int
	for _, u := range wantU {
		if have[u] {
			nHave++
		}
	}
	ul := piece(LkUsers, "Usuarios del remote agent "+userID(S, 1)+"–"+userID(S, c.Lines), nHave > 0, fmt.Sprintf("%d usuarios", c.Lines), diff{}, block)
	if nHave > 0 && (len(plan.AddUsers) > 0 || len(plan.DelUsers) > 0) {
		ul.Action, ul.Status = ActChange, CbNew
		ul.Before, ul.After = fmt.Sprintf("%d usuarios", nHave+len(plan.DelUsers)), fmt.Sprintf("%d usuarios", c.Lines)
		if block != "" {
			ul.Status = CbBlocked
		}
	}
	add(ul)

	// remote agent
	conf := "8888" + S + c.RingGroup
	if c.Dest == "queue" {
		conf = "8888" + S + c.Queue
	}
	d = diff{}
	if ag != nil {
		d.set("línea de entrada", ag.ConfExten, conf)
		d.set("líneas", ag.Lines, c.Lines)
		d.set("campaña", ag.Campaign, camp)
	}
	add(piece(LkAgent, "Remote agent "+userID(S, 1), ag != nil, fmt.Sprintf("%d líneas hacia %s, inactivo", c.Lines, conf), d, ""))

	// Vici NTP
	ntpName := "f04-" + S + ".conf"
	file, hasFile := vs.NTPFiles[ntpName]
	rule := false
	for _, r := range vs.NTPRules {
		rule = rule || r == c.PBXVoiceIP
	}
	switch {
	case c.NTP:
		d = diff{}
		if hasFile && !(strings.Contains(file, "allow "+c.PBXVoiceIP) && rule) {
			d.set("hora", "incompleta", "allow "+c.PBXVoiceIP)
		}
		add(piece(LkViciNTP, "Hora para la PBX en el Vici", hasFile, "allow "+c.PBXVoiceIP, d, ""))
	case hasFile:
		add(gone(LkViciNTP, ActRemove, "Hora para la PBX en el Vici", ntpName))
	}

	// trunk
	tdesc := trunkDesc(c.ViciName)
	var ot *XTrunk
	block = ""
	for i, t := range ps.Trunks {
		if t.Host != c.ViciVoiceIP {
			continue
		}
		if t.Description == tdesc {
			ot = &ps.Trunks[i]
		} else if block == "" {
			block = fmt.Sprintf("la troncal %s (%d) ya apunta al ViciDIAL %s", t.Description, t.ID, c.ViciVoiceIP)
		}
	}
	d = diff{}
	if ot != nil {
		d.set("clase de servicio", ot.CosID, c.CosID)
	}
	add(piece(LkTrunk, "Troncal "+tdesc, ot != nil, "hacia "+c.ViciVoiceIP, d, block))

	// ring group
	if c.Dest == "ringgroup" {
		og := ps.ringGroup(S)
		block = ""
		if og == nil || og.Extension != c.RingGroup {
			if holder := extHolder(ps, c.RingGroup, og); holder != "" {
				block = fmt.Sprintf("el número %s ya lo usa %s", c.RingGroup, holder)
			} else if ps.Taken[c.RingGroup] || !ps.RingGroupFree {
				block = fmt.Sprintf("el número %s no está libre en la PBX", c.RingGroup)
			}
		}
		d = diff{}
		if og != nil {
			d.set("número", og.Extension, c.RingGroup)
			d.set("tiempo de timbre", og.RingTime, c.RingTime)
			d.set("miembros", strings.Join(sortedCopy(og.Members), " "), strings.Join(sortedCopy(c.Members), " "))
		}
		add(piece(LkRingGroup, "Grupo de timbrado "+c.RingGroup, og != nil, fmt.Sprintf("%s, %d s, miembros %s", c.RingGroup, c.RingTime, strings.Join(sortedCopy(c.Members), " ")), d, block))
	}

	// whitelists
	if c.Fail2ban {
		in := false
		for _, w := range ps.Intrusion {
			in = in || w.Host == c.ViciVoiceIP
		}
		s := piece(LkIntrusion, "Intrusion Detection: lista blanca", false, c.ViciVoiceIP, diff{}, "")
		if in {
			s.Status, s.Before, s.After = CbSkip, c.ViciVoiceIP, linkInList
		}
		add(s)
	}
	fw := ps.ownFirewall(c.ViciVoiceIP)
	switch {
	case c.Firewall:
		s := piece(LkFirewall, "Firewall: lista blanca", false, c.ViciVoiceIP, diff{}, "")
		listed := fw != nil
		for _, w := range ps.Firewall {
			listed = listed || w.Host == c.ViciVoiceIP
		}
		if listed {
			s.Status, s.Before, s.After = CbSkip, c.ViciVoiceIP, linkInList
		}
		add(s)
	case fw != nil:
		add(gone(LkFirewall, ActRemove, "Firewall: lista blanca", c.ViciVoiceIP))
	}

	// PBX NTP
	cur := strings.TrimSpace(ps.NTPFile)
	switch {
	case c.NTP:
		d = diff{}
		if cur != "" && !strings.Contains(cur, "server "+c.ViciVoiceIP) {
			d.set("servidor de hora", cur, "server "+c.ViciVoiceIP+" iburst prefer")
		}
		add(piece(LkPBXNTP, "Hora desde el Vici", cur != "", "server "+c.ViciVoiceIP+" iburst prefer", d, ""))
	case cur != "":
		add(gone(LkPBXNTP, ActRemove, "Hora desde el Vici", cur))
	}
	return plan
}

// extHolder names who already uses an extension number (ring group og, F-04's own, excepted).
func extHolder(ps LinkPBXState, ext string, og *XRingGroup) string {
	for i, g := range ps.RingGroups {
		if g.Extension == ext && &ps.RingGroups[i] != og {
			return fmt.Sprintf("el grupo de timbrado «%s»", g.Description)
		}
	}
	for _, q := range ps.Queues {
		if q.Extension == ext {
			return fmt.Sprintf("la cola «%s»", q.Description)
		}
	}
	for _, e := range ps.Extensions {
		if e.Number == ext {
			return fmt.Sprintf("la extensión de «%s»", e.Name)
		}
	}
	return ""
}

// running refuses while the campaign may be dialing.
func running(vs ViciState, site string) error {
	if a := vs.agentOf(site); (a != nil && a.Status == "ACTIVE") || vs.LiveCalls[campID(site)] > 0 {
		return errors.New("la campaña " + campID(site) + " está marcando: " + linkStopFirst)
	}
	return nil
}

// PlanLink plans Aplicar: what to create, change, skip or remove, and what is blocked.
func PlanLink(vs ViciState, ps LinkPBXState, c LinkConfig) (LinkPlan, error) {
	if err := c.Validate(); err != nil {
		return LinkPlan{}, err
	}
	if err := running(vs, c.Site); err != nil {
		return LinkPlan{}, err
	}
	const immutable = "para cambiar el servidor ViciDial, el código de sitio o el tipo de destino, use Quitar y luego Aplicar"
	if site, ok := LinkedSite(vs, c.PBXVoiceIP); ok {
		if site != c.Site {
			return LinkPlan{}, errors.New(immutable)
		}
	}
	if k := installedDest(vs, ps, c.Site); k != "" && k != c.Dest {
		return LinkPlan{}, errors.New(immutable)
	}
	// another Vici: this site's trunk points elsewhere and none points at the chosen one
	if ps.ringGroup(c.Site) != nil || ownCarrier(vs, c.Site) != nil {
		other, same := false, false
		for _, t := range ps.Trunks {
			if strings.HasPrefix(t.Description, "ViciDIAL") {
				same, other = same || t.Host == c.ViciVoiceIP, other || t.Host != c.ViciVoiceIP
			}
		}
		if other && !same {
			return LinkPlan{}, errors.New(immutable)
		}
	}
	return planSteps(vs, ps, c), nil
}

// PlanUnlink plans Quitar for a site: only what F-04 installed, in reverse order. The list is kept, inactive.
func PlanUnlink(vs ViciState, ps LinkPBXState, site string) (LinkPlan, error) {
	if !reSite.MatchString(site) {
		return LinkPlan{}, errors.New("el código de sitio debe ser de dos dígitos, del 10 al 99")
	}
	if err := running(vs, site); err != nil {
		return LinkPlan{}, err
	}
	camp := campID(site)
	plan := LinkPlan{Remove: true}
	if c, ok := InstalledConfig(vs, ps, site); ok {
		plan.Config = c
	}
	plan.Config.Site = site
	add := func(s LinkStep) { plan.Steps = append(plan.Steps, s) }

	trunk := ps.viciTrunk(vs)
	if cur := strings.TrimSpace(ps.NTPFile); cur != "" {
		add(gone(LkPBXNTP, ActRemove, "Hora desde el Vici", cur))
	}
	for _, w := range ps.Firewall {
		if w.Description == ViciCarrierDesc && vs.isVici(w.Host) {
			add(gone(LkFirewall, ActRemove, "Firewall: lista blanca", w.Host))
			break
		}
	}
	if g := ps.ringGroup(site); g != nil {
		add(gone(LkRingGroup, ActRemove, "Grupo de timbrado "+g.Extension, g.Extension))
	}
	if trunk != nil {
		add(gone(LkTrunk, ActRemove, "Troncal "+trunk.Description, "hacia "+trunk.Host))
	}
	if f := "f04-" + site + ".conf"; vs.hasNTPFile(f) {
		add(gone(LkViciNTP, ActRemove, "Hora para la PBX en el Vici", f))
	}
	ag := vs.agentOf(site)
	if ag != nil {
		add(gone(LkAgent, ActRemove, "Remote agent "+ag.UserStart, fmt.Sprintf("%d líneas hacia %s", ag.Lines, ag.ConfExten)))
	}
	cp := vs.campaign(camp)
	if ag != nil || (cp != nil && ownedName(cp.Name)) {
		for _, u := range siteUsers(vs, site) {
			n, _ := strconv.Atoi(u[3:])
			if ag == nil || n <= ag.Lines {
				plan.DelUsers = append(plan.DelUsers, u)
			}
		}
		if len(plan.DelUsers) > 0 {
			add(gone(LkUsers, ActRemove, "Usuarios del remote agent", fmt.Sprintf("%d usuarios", len(plan.DelUsers))))
		}
	}
	if ls := vs.list(listID(site)); ls != nil && ownedName(ls.Name) {
		if ls.Active {
			s := gone(LkList, ActDeactivate, "Lista "+ls.ID+" (se conserva con sus leads)", "activa")
			s.After = "inactiva"
			add(s)
		} else {
			add(LinkStep{Kind: LkList, Box: "vici", Action: ActDeactivate, Label: "Lista " + ls.ID + " (se conserva con sus leads)",
				Before: "inactiva", After: linkSkipDone, Status: CbSkip})
		}
	}
	for _, r := range vs.Recycles {
		if r.Campaign == camp && r.Status == "SINAG" {
			add(gone(LkRecycle, ActRemove, "Reciclaje de SINAG", fmt.Sprintf("cada %d s, %d intentos", r.Delay, r.Max)))
			break
		}
	}
	for _, s := range vs.CampStatuses {
		if s.Campaign == camp && s.Status == "SINAG" {
			add(gone(LkCampStatus, ActRemove, "Estado SINAG (sin agente)", "SINAG"))
			break
		}
	}
	if cp != nil && ownedName(cp.Name) {
		add(gone(LkCampaign, ActRemove, "Campaña "+camp, cp.Name))
	}
	if cr := ownCarrier(vs, site); cr != nil {
		add(gone(LkCarrier, ActRemove, "Carrier "+camp, "XCOM"+site))
	}
	for _, w := range ps.Intrusion {
		if vs.isVici(w.Host) || (trunk != nil && w.Host == trunk.Host) {
			plan.Warnings = append(plan.Warnings, linkIntrusionKept)
			break
		}
	}
	return plan, nil
}

// VerifyLink stamps each applied step from the read-back: a step whose effect is not there fails.
func VerifyLink(plan LinkPlan, steps []LinkStep, vs ViciState, ps LinkPBXState) []LinkStep {
	out := append([]LinkStep(nil), steps...)
	var now LinkPlan
	if plan.Remove {
		now, _ = PlanUnlink(vs, ps, plan.Config.Site)
	} else {
		now = planSteps(vs, ps, plan.Config)
	}
	left := map[string]LinkStep{}
	for _, s := range now.Steps {
		left[s.Kind] = s
	}
	for i, s := range out {
		if s.Status != CbApplied {
			continue
		}
		if r, ok := left[s.Kind]; ok && r.Status != CbSkip {
			out[i].Status = CbFailed
			out[i].Error = "no quedó así"
			if plan.Remove {
				out[i].Error = "sigue ahí después de quitar"
			}
		}
	}
	return out
}

// PeerSteps stamps the two `sip show peer` read-backs: each must be OK and show the other box's own voice IP.
func PeerSteps(vs ViciState, ps LinkPBXState, c LinkConfig) []LinkStep {
	one := func(box, label, peer, status, addr, want, seer, seen string) LinkStep {
		s := LinkStep{Kind: LkPeer, Box: box, Action: ActCreate, Label: label, After: status, Status: CbApplied}
		switch {
		case !strings.HasPrefix(status, "OK"):
			s.Status, s.Error = CbFailed, fmt.Sprintf("el peer %s responde «%s»", peer, or(status, "sin respuesta"))
		case addr != want:
			s.Status, s.Error = CbFailed, fmt.Sprintf("%s ve %s desde %s: hay NAT de por medio, no soportado en esta versión", seer, seen, or(addr, "una dirección desconocida"))
		}
		return s
	}
	return []LinkStep{
		one("vici", "Peer xorcom"+c.Site+" en el Vici", "xorcom"+c.Site, vs.Peer, vs.PeerAddr, c.PBXVoiceIP, "el Vici", "a la PBX"),
		one("pbx", "Peer vicidial"+c.Site+" en la PBX", "vicidial"+c.Site, ps.Peer, ps.PeerAddr, c.ViciVoiceIP, "la PBX", "al Vici"),
	}
}

// RunLink runs the plan's steps in order. Steps planned as omitir are not run; the first failure stops the
// run and every later step stamps no_ejecutado, and a blocked step never runs. progress gets the number finished.
func RunLink(ctx context.Context, plan LinkPlan, do func(context.Context, LinkStep) error, progress func(done int)) []LinkStep {
	out := append([]LinkStep(nil), plan.Steps...)
	failed := false
	for i := range out {
		switch {
		case out[i].Status == CbSkip:
			out[i].Status, out[i].Error = CbSkipped, out[i].After
		case out[i].Status == CbBlocked:
			out[i].Status, failed = CbNotRun, true
		case failed:
			out[i].Status, out[i].Error = CbNotRun, "no se ejecutó: falló un paso anterior"
		default:
			if err := do(ctx, out[i]); err != nil {
				out[i].Status, out[i].Error, failed = CbFailed, Describe(err), true
			} else {
				out[i].Status = CbApplied
			}
		}
		progress(i + 1)
	}
	return out
}
