package pbx

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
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
	linkFirewallKept  = "la IP del ViciDial se deja en la lista blanca del firewall"
	linkStopFirst     = "detenga la campaña en F-05"
	linkXorcomClock   = "la Xorcom se queda sin fuente de hora (no tiene internet)"
)

// LinkStep is one line of the plan. Box is "vici" or "pbx".
type LinkStep struct {
	Kind   string `json:"kind"`
	Box    string `json:"box"`
	Action string `json:"action"`
	Label  string `json:"label"`
	Before string `json:"before"`
	After  string `json:"after"`
	Status string `json:"status"`
	Error  string `json:"error"`
}

type LinkPlan struct {
	Remove   bool       `json:"remove"`
	Config   LinkConfig `json:"config"`
	Steps    []LinkStep `json:"steps"`
	Dialplan string     `json:"dialplan"` // carrier texts the carrier step writes ("" on Quitar)
	Account  string     `json:"account"`
	AddUsers []string   `json:"addUsers"`
	DelUsers []string   `json:"delUsers"`
	Warnings []string   `json:"warnings"`
}

var (
	reF04Peer = regexp.MustCompile(`^vicidial[0-9]{2}$`)
	reF04RG   = regexp.MustCompile(`^ViciDIAL [0-9]{2}$`)
)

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

func userFullName(site string) string { return "Remote agent " + campID(site) }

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

// siteAgent is F-04's remote agent: user_start 9<S>01 in campaign XCOM<S>.
func (vs ViciState) siteAgent(site string) *ViciRemoteAgent {
	for i, a := range vs.Agents {
		if a.UserStart == userID(site, 1) && a.Campaign == campID(site) {
			return &vs.Agents[i]
		}
	}
	return nil
}

// siteUsers lists the users 9<S>01..9<S>50 that exist: F-04's (by full name) and the rest.
func (vs ViciState) siteUsers(site string) (own, other []string) {
	for _, u := range vs.Users {
		n, err := strconv.Atoi(strings.TrimPrefix(u, "9"+site))
		if len(u) != 5 || !strings.HasPrefix(u, "9"+site) || err != nil || n < 1 || n > 50 {
			continue
		}
		if vs.UserNames[u] == userFullName(site) {
			own = append(own, u)
		} else {
			other = append(other, u)
		}
	}
	sort.Strings(own)
	sort.Strings(other)
	return own, other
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

func f04Carrier(vs ViciState, site string) *ViciCarrier {
	if c := vs.carrierByName(campID(site)); c != nil && c.Description == ViciCarrierDesc {
		return c
	}
	return nil
}

// ownCarrier is the F-04 carrier of a site when it serves this PBX: the proof that the site is this PBX's.
func ownCarrier(vs ViciState, site, pbxIP string) *ViciCarrier {
	if c := f04Carrier(vs, site); c != nil && c.Host == pbxIP {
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

// NextSiteCode returns the lowest site code 10-99 with nothing of it on the Vici; "" means none free.
func NextSiteCode(vs ViciState) string {
	for n := 10; n <= 99; n++ {
		s := strconv.Itoa(n)
		if vs.carrierByName(campID(s)) != nil || vs.campaign(campID(s)) != nil || vs.list(listID(s)) != nil ||
			carrierOverlap(vs, s, nil) != "" {
			continue
		}
		own, other := vs.siteUsers(s)
		if len(own)+len(other) == 0 {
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

func installedDest(vs ViciState, ps LinkPBXState, site string) string {
	if ps.ringGroup(site) != nil {
		return "ringgroup"
	}
	if a := vs.siteAgent(site); a != nil && hasQueue(ps, strings.TrimPrefix(a.ConfExten, "8888"+site)) {
		return "queue"
	}
	return ""
}

// siteTrunk is F-04's trunk: its SIP peer is vicidial<S> and it points at the Vici.
func (ps LinkPBXState) siteTrunk(site, viciIP string) *XTrunk {
	for i, t := range ps.Trunks {
		if t.Peer == "vicidial"+site && t.Host == viciIP {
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
	cr := f04Carrier(vs, site)
	if cr == nil {
		return LinkConfig{}, false
	}
	c, ok := ParseCarrier(cr.Account, cr.Dialplan)
	if !ok || c.Site != site {
		return LinkConfig{}, false
	}
	c.Fail2ban = false
	for _, t := range ps.Trunks {
		if t.Peer == "vicidial"+site && vs.isVici(t.Host) {
			c.ViciVoiceIP, c.CosID = t.Host, t.CosID
		}
	}
	if c.ViciVoiceIP == "" {
		c.ViciVoiceIP = ps.PeerAddr
	}
	ag := vs.siteAgent(site)
	if g := ps.ringGroup(site); g != nil {
		c.Dest, c.RingGroup, c.Members, c.MoH = "ringgroup", g.Extension, g.Members, g.RingbackID != 0
	} else if ag != nil {
		c.Dest, c.Queue = "queue", strings.TrimPrefix(ag.ConfExten, "8888"+site)
	}
	if ag != nil {
		c.Lines = ag.Lines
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
	for _, w := range ps.Firewall { // CompletePBX 5 keeps no description: listed is all that can be read back
		c.Firewall = c.Firewall || w.Host == c.ViciVoiceIP
	}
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

func pbxNTPText(viciIP string) string {
	return "# Utilidades XORCOM F-04: hora desde el ViciDial\nserver " + viciIP + " iburst prefer\n"
}

func viciNTPText(site, pbxIP string) string {
	return "# Utilidades XORCOM F-04, sitio " + site + "\nallow " + pbxIP + "\n"
}

func holdName(moh bool) string {
	if moh {
		return "música en espera"
	}
	return "tono de llamada"
}

// planSteps lists what the wanted config needs, without any refusal (the read-back reuses it). Objects of
// the site are F-04's only through its carrier, which serves this PBX; without it they are collisions.
func planSteps(vs ViciState, ps LinkPBXState, c LinkConfig) LinkPlan {
	S, camp, lid := c.Site, campID(c.Site), listID(c.Site)
	plan := LinkPlan{Config: c, Dialplan: CarrierDialplan(c), Account: CarrierAccount(c)}
	add := func(s LinkStep) { plan.Steps = append(plan.Steps, s) }
	name := objName(c.PBXName)
	own := ownCarrier(vs, S, c.PBXVoiceIP)
	owned := own != nil

	// carrier
	same := vs.carrierByName(camp)
	block := ""
	switch {
	case same != nil && own == nil:
		block = fmt.Sprintf("ya existe un carrier «%s» que no es de F-04 o es de otra PBX", same.Name)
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
	if cp != nil && !owned {
		block = fmt.Sprintf("ya existe la campaña %s («%s») y no es de F-04", camp, cp.Name)
	}
	if cp != nil && owned {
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

	// SINAG status and recycle rule (only of an owned campaign)
	var st *ViciCampStatus
	var rc *ViciRecycle
	if owned {
		for i, s := range vs.CampStatuses {
			if s.Campaign == camp && s.Status == "SINAG" {
				st = &vs.CampStatuses[i]
			}
		}
		for i, r := range vs.Recycles {
			if r.Campaign == camp && r.Status == "SINAG" {
				rc = &vs.Recycles[i]
			}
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

	// list: a kept list of a removed link counts as a taken site
	ls := vs.list(lid)
	d, block = diff{}, ""
	if ls != nil {
		switch {
		case !owned:
			block = fmt.Sprintf("ya existe la lista %s («%s», %d leads): quedó de un enlace anterior o no es de F-04; use otro código de sitio", lid, ls.Name, ls.Leads)
		case ls.Campaign != camp && ls.Campaign != "":
			block = fmt.Sprintf("la lista %s está en la campaña %s, no en la de F-04", lid, ls.Campaign)
		}
		d.set("activa", yn(ls.Active), "Y")
		d.set("campaña", ls.Campaign, camp)
	}
	add(piece(LkList, "Lista "+lid, ls != nil, name+", activa", d, block))

	// users: F-04's are 9<S>01..9<S>50 with its full name; a user of the range with another name is a collision
	ownU, otherU := vs.siteUsers(S)
	have, wantU, want := map[string]bool{}, []string{}, map[string]bool{}
	for _, u := range ownU {
		have[u] = true
	}
	for i := 1; i <= c.Lines; i++ {
		u := userID(S, i)
		wantU, want[u] = append(wantU, u), true
		if !have[u] {
			plan.AddUsers = append(plan.AddUsers, u)
		}
	}
	block = ""
	switch {
	case !owned && len(ownU)+len(otherU) > 0:
		block = fmt.Sprintf("ya existe el usuario %s y no es de F-04", append(ownU, otherU...)[0])
	case owned:
		for _, u := range otherU {
			if want[u] && block == "" {
				block = fmt.Sprintf("ya existe el usuario %s y no es de F-04", u)
			}
		}
		for _, u := range ownU {
			if !want[u] {
				plan.DelUsers = append(plan.DelUsers, u)
			}
		}
	}
	nHave := 0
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
	d, block = diff{}, ""
	var ag *ViciRemoteAgent
	if owned {
		ag = vs.siteAgent(S)
	} else {
		for _, a := range vs.Agents {
			if a.Campaign == camp || (len(a.UserStart) == 5 && strings.HasPrefix(a.UserStart, "9"+S)) {
				block = fmt.Sprintf("ya existe un remote agent (%s) en la campaña %s y no es de F-04", a.UserStart, a.Campaign)
			}
		}
	}
	if ag != nil {
		d.set("línea de entrada", ag.ConfExten, conf)
		d.set("líneas", ag.Lines, c.Lines)
	}
	add(piece(LkAgent, "Remote agent "+userID(S, 1), ag != nil, fmt.Sprintf("%d líneas hacia %s, inactivo", c.Lines, conf), d, block))

	// Vici NTP: F-04's rule is the public.xml line tagged with the site
	ntpName := "f04-" + S + ".conf"
	file, hasFile := vs.NTPFiles[ntpName]
	rule := vs.NTPRules[S] == c.PBXVoiceIP
	switch {
	case c.NTP:
		d = diff{}
		if hasFile && !(normalizeLines(file) == viciNTPText(S, c.PBXVoiceIP) && rule) {
			d.set("hora", "incompleta", "allow "+c.PBXVoiceIP)
		}
		add(piece(LkViciNTP, "Hora para la PBX en el Vici", hasFile, "allow "+c.PBXVoiceIP, d, ""))
	case hasFile || vs.NTPRules[S] != "":
		add(gone(LkViciNTP, ActRemove, "Hora para la PBX en el Vici", ntpName))
	}

	// trunk: F-04's is the one whose SIP peer is vicidial<S> and points at the Vici; the description may change
	tdesc := trunkDesc(c.ViciName)
	ot := ps.siteTrunk(S, c.ViciVoiceIP)
	block = ""
	for i, t := range ps.Trunks {
		if t.Host == c.ViciVoiceIP && &ps.Trunks[i] != ot && block == "" {
			block = fmt.Sprintf("la troncal %s (%d) ya apunta al ViciDIAL %s", t.Description, t.ID, c.ViciVoiceIP)
		}
	}
	d = diff{}
	if ot != nil {
		d.set("nombre", ot.Description, tdesc)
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
			d.set("mientras timbra", holdName(og.RingbackID != 0), holdName(c.MoH))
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
		if cur != "" && normalizeLines(ps.NTPFile) != pbxNTPText(c.ViciVoiceIP) {
			d.set("servidor de hora", cur, strings.TrimSpace(pbxNTPText(c.ViciVoiceIP)))
		}
		add(piece(LkPBXNTP, "Hora desde el Vici", cur != "", strings.TrimSpace(pbxNTPText(c.ViciVoiceIP)), d, ""))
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

// running refuses while the campaign may be dialing: any of its agents ACTIVE, or live calls.
func running(vs ViciState, site string) error {
	live := vs.LiveCalls[campID(site)] > 0
	for _, a := range vs.Agents {
		live = live || (a.Status == "ACTIVE" && (a.Campaign == campID(site) || a.UserStart == userID(site, 1)))
	}
	if live {
		return errors.New("la campaña " + campID(site) + " está marcando: " + linkStopFirst)
	}
	return nil
}

func errOtherPBX(site, host string) error {
	return fmt.Errorf("el sitio %s pertenece a la PBX %s: elija otro código de sitio; si la IP de voz de esa PBX cambió, limpie el sitio a mano en el Vici (carrier XCOM%s)", site, host, site)
}

// PlanLink plans Aplicar: what to create, change, skip or remove, and what is blocked.
func PlanLink(vs ViciState, ps LinkPBXState, c LinkConfig) (LinkPlan, error) {
	if err := c.Validate(); err != nil {
		return LinkPlan{}, err
	}
	if linkName(c.ViciName) == "" || linkName(c.PBXName) == "" {
		return LinkPlan{}, errors.New("falta el nombre del servidor ViciDial o de la PBX para nombrar lo que se crea")
	}
	// the voice IPs are what each box says it has, never only what was typed
	if !slices.Contains(ps.Addrs, c.PBXVoiceIP) {
		return LinkPlan{}, fmt.Errorf("la IP de voz %s no es de esta PBX", c.PBXVoiceIP)
	}
	if !vs.isVici(c.ViciVoiceIP) {
		return LinkPlan{}, fmt.Errorf("la IP de voz %s no es del ViciDial", c.ViciVoiceIP)
	}
	if !vs.PJSIP5060 {
		return LinkPlan{}, errors.New("el ViciDial no atiende PJSIP en el puerto 5060: esta versión necesita ViciBox 13 con PJSIP")
	}
	if cr := f04Carrier(vs, c.Site); cr != nil && cr.Host != c.PBXVoiceIP {
		return LinkPlan{}, errOtherPBX(c.Site, cr.Host)
	}
	if err := running(vs, c.Site); err != nil {
		return LinkPlan{}, err
	}
	const immutable = "para cambiar el servidor ViciDial, el código de sitio o el tipo de destino, use Quitar y luego Aplicar"
	if site, ok := LinkedSite(vs, c.PBXVoiceIP); ok && site != c.Site {
		return LinkPlan{}, errors.New(immutable)
	}
	if k := installedDest(vs, ps, c.Site); k != "" && k != c.Dest {
		return LinkPlan{}, errors.New(immutable)
	}
	// this PBX already holds an F-04 link for another Vici or site
	for _, t := range ps.Trunks {
		if reF04Peer.MatchString(t.Peer) && (t.Peer != "vicidial"+c.Site || t.Host != c.ViciVoiceIP) {
			return LinkPlan{}, errors.New(immutable)
		}
	}
	for _, g := range ps.RingGroups {
		if reF04RG.MatchString(g.Description) && g.Description != rgDesc(c.Site) {
			return LinkPlan{}, errors.New(immutable)
		}
	}
	return planSteps(vs, ps, c), nil
}

// PlanUnlink plans Quitar for a site: only what F-04 installed, in reverse order. The list is kept, inactive.
// The Vici objects are F-04's only through the site's F-04 carrier.
func PlanUnlink(vs ViciState, ps LinkPBXState, site string) (LinkPlan, error) {
	if !reSite.MatchString(site) {
		return LinkPlan{}, errors.New("el código de sitio debe ser de dos dígitos, del 10 al 99")
	}
	camp := campID(site)
	cr := f04Carrier(vs, site)
	if cr != nil {
		if len(ps.Addrs) == 0 {
			return LinkPlan{}, errors.New("no se pudo leer la IP de la PBX: no se puede comprobar que el sitio " + site + " sea de esta PBX")
		}
		mine := false
		for _, a := range ps.Addrs {
			mine = mine || a == cr.Host
		}
		if !mine {
			return LinkPlan{}, errOtherPBX(site, cr.Host)
		}
	}
	if err := running(vs, site); err != nil {
		return LinkPlan{}, err
	}
	plan := LinkPlan{Remove: true}
	if c, ok := InstalledConfig(vs, ps, site); ok {
		plan.Config = c
	}
	plan.Config.Site = site
	// the PBX address the Vici's NTP rule allows, for the rule's runtime twin and the read-back: the carrier's
	// host (the carrier may not parse), else the tagged rule's own
	plan.Config.PBXVoiceIP = vs.NTPRules[site]
	if cr != nil {
		plan.Config.PBXVoiceIP = cr.Host
	}
	add := func(s LinkStep) { plan.Steps = append(plan.Steps, s) }

	var trunk *XTrunk
	for i, t := range ps.Trunks {
		if t.Peer == "vicidial"+site && vs.isVici(t.Host) {
			trunk = &ps.Trunks[i]
		}
	}
	if cur := strings.TrimSpace(ps.NTPFile); cur != "" {
		add(gone(LkPBXNTP, ActRemove, "Hora desde el Vici", cur))
		plan.Warnings = append(plan.Warnings, linkXorcomClock)
	}
	fwGone := false
	for _, w := range ps.Firewall {
		if w.Description == ViciCarrierDesc && vs.isVici(w.Host) {
			add(gone(LkFirewall, ActRemove, "Firewall: lista blanca", w.Host))
			fwGone = true
			break
		}
	}
	for _, w := range ps.Firewall { // a row without F-04's description may be someone else's: it stays
		if !fwGone && (vs.isVici(w.Host) || (trunk != nil && w.Host == trunk.Host)) {
			plan.Warnings = append(plan.Warnings, linkFirewallKept)
			break
		}
	}
	if g := ps.ringGroup(site); g != nil {
		add(gone(LkRingGroup, ActRemove, "Grupo de timbrado "+g.Extension, g.Extension))
	}
	if trunk != nil {
		add(gone(LkTrunk, ActRemove, "Troncal "+trunk.Description, "hacia "+trunk.Host))
	}
	if f := "f04-" + site + ".conf"; vs.hasNTPFile(f) || vs.NTPRules[site] != "" {
		add(gone(LkViciNTP, ActRemove, "Hora para la PBX en el Vici", f))
	}
	if cr != nil {
		if ag := vs.siteAgent(site); ag != nil {
			add(gone(LkAgent, ActRemove, "Remote agent "+ag.UserStart, fmt.Sprintf("%d líneas hacia %s", ag.Lines, ag.ConfExten)))
		}
		plan.DelUsers, _ = vs.siteUsers(site)
		if len(plan.DelUsers) > 0 {
			add(gone(LkUsers, ActRemove, "Usuarios del remote agent", fmt.Sprintf("%d usuarios", len(plan.DelUsers))))
		}
		if ls := vs.list(listID(site)); ls != nil && (ls.Campaign == camp || ls.Campaign == "") {
			label := "Lista " + ls.ID + " (se conserva con sus leads)"
			if ls.Active {
				s := gone(LkList, ActDeactivate, label, "activa")
				s.After = "inactiva"
				add(s)
			} else {
				add(LinkStep{Kind: LkList, Box: "vici", Action: ActDeactivate, Label: label, Before: "inactiva", After: linkSkipDone, Status: CbSkip})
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
		if cp := vs.campaign(camp); cp != nil {
			add(gone(LkCampaign, ActRemove, "Campaña "+camp, cp.Name))
		}
		add(gone(LkCarrier, ActRemove, "Carrier "+camp, camp))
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
		var err error
		if now, err = PlanUnlink(vs, ps, plan.Config.Site); err != nil {
			for i := range out {
				if out[i].Status == CbApplied {
					out[i].Status, out[i].Error = CbFailed, "no se pudo verificar: "+err.Error()
				}
			}
			return out
		}
	} else {
		now = planSteps(vs, ps, plan.Config)
	}
	left := map[string]LinkStep{}
	for _, s := range now.Steps {
		left[s.Kind] = s
	}
	if plan.Remove { // once the carrier is gone the re-plan sees nothing of the Vici: look each object up by key
		camp, site := campID(plan.Config.Site), plan.Config.Site
		still := func(kind string, present bool) {
			if present {
				left[kind] = LinkStep{Kind: kind, Status: CbNew}
			}
		}
		for _, u := range plan.DelUsers {
			for _, v := range vs.Users {
				still(LkUsers, u == v)
			}
		}
		still(LkAgent, vs.siteAgent(site) != nil)
		still(LkCampaign, vs.campaign(camp) != nil)
		still(LkCarrier, f04Carrier(vs, site) != nil)
		if ls := vs.list(listID(site)); ls != nil {
			still(LkList, ls.Active)
		}
		for _, r := range vs.Recycles {
			still(LkRecycle, r.Campaign == camp && r.Status == "SINAG")
		}
		for _, st := range vs.CampStatuses {
			still(LkCampStatus, st.Campaign == camp && st.Status == "SINAG")
		}
		// any line still tagged with the site, whatever its address (the plan's may be empty)
		still(LkViciNTP, vs.hasNTPFile("f04-"+site+".conf") || vs.NTPRules[site] != "")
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

// PeerSteps stamps the two peer read-backs (PJSIP on the Vici, chan_sip on the PBX): each must be up and show
// the other box's own voice IP.
func PeerSteps(vs ViciState, ps LinkPBXState, c LinkConfig) []LinkStep {
	one := func(box, label, peer, status, addr, want, seer, seen string) LinkStep {
		s := LinkStep{Kind: LkPeer, Box: box, Action: ActCreate, Label: label, After: status, Status: CbApplied}
		switch {
		case !strings.HasPrefix(status, "OK") && status != "Avail":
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

// TracedSite finds the site code a PBX holds traces of when the Vici's carrier is gone: a trunk whose peer is
// vicidial<S> toward the Vici, else a ring group "ViciDIAL <S>".
func TracedSite(vs ViciState, ps LinkPBXState) (string, bool) {
	for _, t := range ps.Trunks {
		if reF04Peer.MatchString(t.Peer) && vs.isVici(t.Host) {
			return strings.TrimPrefix(t.Peer, "vicidial"), true
		}
	}
	for _, g := range ps.RingGroups {
		if reF04RG.MatchString(g.Description) {
			return strings.TrimPrefix(g.Description, "ViciDIAL "), true
		}
	}
	return "", false
}
