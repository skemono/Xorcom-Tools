package main

import (
	"context"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/skemono/Xorcom-Tools/pbx"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// ViciLinkService is F-04: links the active PBX to a ViciDial server (install) or unlinks it (Quitar).
type ViciLinkService struct {
	profiles *ProfileService
	mu       sync.Mutex
	last     *linkRun // exactly what Apply runs: the last preview
	gen      uint64   // the newest preview started; an older one that lands late is dropped
	running  bool     // an Apply is in progress
}

type linkRun struct {
	profileID, viciID string
	plan              pbx.LinkPlan
}

type LinkView struct {
	Vicis      []pbx.ViciProfile `json:"vicis"`
	ViciID     string            `json:"viciID"`
	Linked     bool              `json:"linked"`
	Distinct   bool              `json:"distinct"` // linked, but the carrier was edited by hand
	Site       string            `json:"site"`
	Config     pbx.LinkConfig    `json:"config"`
	DestAuto   string            `json:"destAuto"`
	NTPOffered bool              `json:"ntpOffered"`
	PBX        pbx.LinkPBXState  `json:"pbx"`
	Vici       pbx.ViciState     `json:"vici"`
	NoSite     string            `json:"noSite"` // why no code is free
	// QueueAnswers: a queue destination answers on entry, so "Si nadie contesta" cannot be used with it.
	QueueAnswers bool `json:"queueAnswers"`
	// SavedVici is the Vici id saved in the PBX profile (Quitar is reachable through it even without a carrier).
	SavedVici string `json:"savedVici"`
}

type LinkPreview struct {
	Plan    pbx.LinkPlan `json:"plan"`
	Route   string       `json:"route"`
	New     int          `json:"new"`
	Skip    int          `json:"skip"`
	Blocked int          `json:"blocked"`
}

type LinkResult struct {
	Folio    int            `json:"folio"`
	Steps    []pbx.LinkStep `json:"steps"`
	Applied  int            `json:"applied"`
	Skipped  int            `json:"skipped"`
	Failed   int            `json:"failed"`
	NotRun   int            `json:"notRun"`
	Warnings []string       `json:"warnings"`
}

const (
	linkReadTimeout  = 60 * time.Second
	linkApplyTimeout = 5 * time.Minute
	peerWait         = 90 * time.Second
)

var errLinkRunning = errors.New("hay un Aplicar en curso: espere a que termine")

var errLinkChanged = errors.New("la PBX o el Vici cambiaron desde la vista previa: vuelva a generarla")

// ---- pure helpers ----

// proposeVoiceIP: the profile's value, else the route source toward the other box, else the single address.
func proposeVoiceIP(profile, routeSrc string, addrs []string) string {
	switch {
	case profile != "":
		return profile
	case routeSrc != "":
		return routeSrc
	case len(addrs) == 1:
		return addrs[0]
	}
	return ""
}

// ntpOffered: the NTP step is offered when the PBX cannot reach any time source, or F-04's file is already there.
func ntpOffered(ps pbx.LinkPBXState) bool { return ps.NTPReachable == 0 || ps.NTPFile != "" }

// ipOf is the first of the values that is an IPv4 address (a profile's voice IP, else its host).
func ipOf(vals ...string) string {
	for _, v := range vals {
		if ip := net.ParseIP(v); ip != nil && ip.To4() != nil && !strings.Contains(v, ":") {
			return v
		}
	}
	return ""
}

// checkLinkRun refuses an Apply that would not run exactly what the user previewed, or that has nothing to do.
func checkLinkRun(r *linkRun, profileID, viciID string) error {
	if r == nil {
		return errors.New("no hay vista previa: genérela primero")
	}
	if r.profileID != profileID || r.viciID != viciID {
		return errors.New("la vista previa no corresponde a la PBX o al ViciDial actual: genérela de nuevo")
	}
	n := 0
	for _, st := range r.plan.Steps {
		switch st.Status {
		case pbx.CbBlocked: // RunLink would run the steps before a blocked one
			return errors.New("hay pasos bloqueados: resuélvalos antes de aplicar")
		case pbx.CbNew:
			n++
		}
	}
	if n == 0 {
		return errors.New("no hay cambios para aplicar: todo ya está así")
	}
	return nil
}

// sameLinkSteps: the same steps in the same order with the same outcome, and the same texts the run writes.
func sameLinkSteps(a, b pbx.LinkPlan) bool {
	if len(a.Steps) != len(b.Steps) || a.Config.Site != b.Config.Site || a.Dialplan != b.Dialplan || a.Account != b.Account ||
		strings.Join(a.AddUsers, ",") != strings.Join(b.AddUsers, ",") || strings.Join(a.DelUsers, ",") != strings.Join(b.DelUsers, ",") {
		return false
	}
	for i := range a.Steps {
		x, y := a.Steps[i], b.Steps[i]
		if x.Kind != y.Kind || x.Box != y.Box || x.Action != y.Action || x.Status != y.Status || x.After != y.After {
			return false
		}
	}
	return true
}

var viciAPIFunctions = []string{"add_list", "update_list", "add_user", "update_user", "add_lead", "batch_update_lead", "update_remote_agent", "hopper_list", "version"}

// missingViciRights lists what the web user's row lacks for F-04 (the API's `version` call proves none of it).
func missingViciRights(row map[string]string) []string {
	var m []string
	if row["active"] != "Y" {
		m = append(m, "usuario activo")
	}
	if lv, err := strconv.Atoi(strings.TrimSpace(row["user_level"])); err != nil || lv < 8 {
		m = append(m, "nivel de usuario 8 o más")
	}
	for _, f := range []string{"vdc_agent_api_access", "modify_users", "delete_users", "modify_lists", "modify_remoteagents", "view_reports",
		"modify_campaigns", "delete_campaigns", "delete_lists", "delete_remote_agents", "ast_admin_access", "modify_carriers"} {
		if row[f] != "1" {
			m = append(m, f)
		}
	}
	// without it admin.php saves the campaign but silently keeps the old dial prefix
	if dp, err := strconv.Atoi(strings.TrimSpace(row["modify_dial_prefix"])); err != nil || dp < 1 {
		m = append(m, "modify_dial_prefix")
	}
	if ml, err := strconv.Atoi(strings.TrimSpace(row["modify_leads"])); err != nil || ml < 1 || ml > 4 {
		m = append(m, "modify_leads")
	}
	fns := strings.Fields(row["api_allowed_functions"])
	all := false
	have := map[string]bool{}
	for _, f := range fns {
		all = all || f == "ALL_FUNCTIONS"
		have[f] = true
	}
	if !all {
		for _, f := range viciAPIFunctions {
			if !have[f] {
				m = append(m, "función API "+f)
			}
		}
	}
	return m
}

// linkAsks is what the planner wants probed on each box for a config.
func linkAsks(c pbx.LinkConfig) (pbx.ViciAsk, pbx.LinkAsk) {
	va := pbx.ViciAsk{Site: c.Site, PBXVoiceIP: c.PBXVoiceIP}
	pa := pbx.LinkAsk{Site: c.Site, ViciVoiceIP: c.ViciVoiceIP}
	dest := c.Queue
	if c.Dest == "ringgroup" {
		dest, pa.RingGroup = c.RingGroup, c.RingGroup
	}
	if c.Site != "" {
		va.Probes = []string{"9" + c.Site + "23456789", "9" + c.Site + "55551234"}
		if dest != "" {
			va.Probes = append(va.Probes, "8888"+c.Site+dest)
		}
	}
	return va, pa
}

// ---- reads ----

// readBoth reads both boxes in parallel, each with its own timeout.
func readBoth(ctx context.Context, p pbx.Profile, sec pbx.Secrets, v pbx.ViciProfile, vsec pbx.ViciSecrets, va pbx.ViciAsk, pa pbx.LinkAsk) (pbx.ViciState, pbx.LinkPBXState, error) {
	var (
		vs         pbx.ViciState
		ps         pbx.LinkPBXState
		verr, perr error
		wg         sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		c, cancel := context.WithTimeout(ctx, linkReadTimeout)
		defer cancel()
		vs, verr = pbx.ReadViciState(c, v, vsec, va)
	}()
	go func() {
		defer wg.Done()
		c, cancel := context.WithTimeout(ctx, linkReadTimeout)
		defer cancel()
		ps, perr = pbx.ReadLinkPBXState(c, p, sec, pa)
	}()
	wg.Wait()
	if verr != nil {
		verr = errors.New(pbx.Describe(verr))
	}
	if perr != nil {
		perr = errors.New(pbx.Describe(perr))
	}
	return vs, ps, errors.Join(verr, perr)
}

// begin starts a preview: refused while an Apply runs, and the previous preview is no longer applicable.
func (s *ViciLinkService) begin() (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return 0, errLinkRunning
	}
	s.last = nil
	s.gen++
	return s.gen, nil
}

// claim takes the stored preview for Apply and marks the service busy until release.
func (s *ViciLinkService) claim() (*linkRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return nil, errLinkRunning
	}
	s.running = true
	run := s.last
	s.last = nil // claimed once: any refusal from here on needs a new preview
	return run, nil
}

func (s *ViciLinkService) release() {
	s.mu.Lock()
	s.running = false
	s.mu.Unlock()
}

// linkedAddr finds this PBX linked on the Vici by content (spec §6), never by a local record: the site of the
// F-04 carrier whose host is one of the PBX's own addresses, the proposed one first.
func linkedAddr(vs pbx.ViciState, addrs []string, proposed string) (site, ip string, ok bool) {
	for _, a := range append([]string{proposed}, addrs...) {
		if !slices.Contains(addrs, a) {
			continue // a saved voice IP the PBX does not have links nothing
		}
		if site, ok := pbx.LinkedSite(vs, a); ok {
			return site, a, true
		}
	}
	return "", "", false
}

// installedView reads the link from both states: whether it is there, whether its carrier was edited by
// hand ("distinto": it does not parse), and the installed settings.
func installedView(vs pbx.ViciState, ps pbx.LinkPBXState, pbxIP string) (linked, distinct bool, site string, cfg pbx.LinkConfig) {
	site, _, linked = linkedAddr(vs, ps.Addrs, pbxIP)
	if !linked {
		return false, false, "", pbx.LinkConfig{}
	}
	cfg, ok := pbx.InstalledConfig(vs, ps, site)
	return true, !ok, site, cfg
}

// defaultLinkConfig is what a new link starts from: the first free ring group number, and the firewall and NTP as found.
func defaultLinkConfig(vs pbx.ViciState, ps pbx.LinkPBXState, ntp bool) pbx.LinkConfig {
	c := pbx.DefaultLinkConfig()
	if ps.HasCC {
		c.Dest = "queue"
		c.NoAnswer = !pbx.QueueAnswersOnEntry // a queue answers on entry: the lead could never be marked unanswered
	}
	for n := 8100; n <= 8199; n++ {
		if !ps.Taken[strconv.Itoa(n)] {
			c.RingGroup = strconv.Itoa(n)
			break
		}
	}
	c.Site = pbx.NextSiteCode(vs)
	c.Firewall, c.NTP = ps.FirewallOn, ntp
	return c
}

// linkedVici is the Vici the PBX profile is linked to, or "".
func (s *ViciLinkService) linkedVici(p pbx.Profile) string {
	s.profiles.mu.Lock()
	defer s.profiles.mu.Unlock()
	if cur, ok := s.profiles.store.Get(p.ID); ok {
		return cur.Vici
	}
	return ""
}

func (s *ViciLinkService) State(viciID string) (LinkView, error) {
	p, sec, err := s.profiles.active()
	if err != nil {
		return LinkView{}, err
	}
	p.Vici = s.linkedVici(p)
	view := LinkView{Vicis: s.profiles.vicis(), ViciID: viciID, SavedVici: p.Vici, QueueAnswers: pbx.QueueAnswersOnEntry}
	if view.ViciID == "" {
		view.ViciID = p.Vici
	}
	if view.ViciID == "" {
		return view, nil // nothing chosen yet: the form only lists the servers
	}
	v, vsec, err := s.profiles.vici(view.ViciID)
	if err != nil {
		return LinkView{}, err
	}
	ctx := context.Background()
	vs, ps, err := readBoth(ctx, p, sec, v, vsec,
		pbx.ViciAsk{PBXVoiceIP: ipOf(p.VoiceIP, p.Host)}, pbx.LinkAsk{ViciVoiceIP: ipOf(v.VoiceIP, v.Host)})
	if err != nil {
		return LinkView{}, err
	}
	view.PBX, view.Vici, view.NTPOffered = ps, vs, ntpOffered(ps)
	pbxIP := proposeVoiceIP(p.VoiceIP, ps.RouteSrc, ps.Addrs)
	if _, ip, ok := linkedAddr(vs, ps.Addrs, pbxIP); ok {
		pbxIP = ip
	}
	viciIP := proposeVoiceIP(v.VoiceIP, vs.RouteSrc, vs.Addrs)
	view.DestAuto = "ringgroup"
	if ps.HasCC {
		view.DestAuto = "queue"
	}
	view.Linked, view.Distinct, view.Site, view.Config = installedView(vs, ps, pbxIP)
	if view.Config.Site == "" { // not linked, or the installed carrier does not parse: the defaults
		view.Config = defaultLinkConfig(vs, ps, view.NTPOffered)
		if view.Linked {
			view.Config.Site = view.Site
		} else if view.Config.Site == "" {
			view.NoSite = "no hay un código de sitio libre (10 a 99) en el ViciDial"
		}
	}
	view.Config.ViciID = view.ViciID
	if view.Config.PBXVoiceIP == "" {
		view.Config.PBXVoiceIP = pbxIP
	}
	if view.Config.ViciVoiceIP == "" {
		view.Config.ViciVoiceIP = viciIP
	}
	// a link made from another machine: this profile adopts it, so Quitar and F-05 work here too
	if view.Linked && p.Vici == "" {
		if err := s.profiles.linkPBX(p.ID, v.ID, view.Config.PBXVoiceIP, view.Config.ViciVoiceIP); err != nil {
			return LinkView{}, err
		}
		view.SavedVici = v.ID
	}
	return view, nil
}

func (s *ViciLinkService) PreviewInstall(c pbx.LinkConfig, testNumber string) (LinkPreview, error) {
	gen, err := s.begin()
	if err != nil {
		return LinkPreview{}, err
	}
	p, sec, err := s.profiles.active()
	if err != nil {
		return LinkPreview{}, err
	}
	if c.ViciID == "" {
		return LinkPreview{}, errors.New("elija el servidor ViciDial")
	}
	if cur := s.linkedVici(p); cur != "" && cur != c.ViciID {
		return LinkPreview{}, errors.New("la PBX ya está enlazada a otro ViciDial: use Quitar primero")
	}
	v, vsec, err := s.profiles.vici(c.ViciID)
	if err != nil {
		return LinkPreview{}, err
	}
	c.PBXName, c.ViciName = p.Name, v.Name
	if err := c.Validate(); err != nil {
		return LinkPreview{}, err
	}
	if err := pbx.CheckDialNumber(testNumber); err != nil { // the test number alone, before the prefix
		return LinkPreview{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), linkApplyTimeout)
	defer cancel()
	rctx, rcancel := context.WithTimeout(ctx, linkReadTimeout)
	defer rcancel()
	route, err := pbx.RouteCheck(rctx, p, sec, c.Prefix+testNumber)
	if err != nil {
		return LinkPreview{}, errors.New(pbx.Describe(err))
	}
	row, err := pbx.ReadViciUserRights(rctx, v, vsec)
	if err != nil {
		return LinkPreview{}, errors.New(pbx.Describe(err))
	}
	if m := missingViciRights(row); len(m) > 0 {
		return LinkPreview{}, errors.New("el usuario web del ViciDial no tiene permisos: " + strings.Join(m, ", "))
	}
	va, pa := linkAsks(c)
	vs, ps, err := readBoth(ctx, p, sec, v, vsec, va, pa)
	if err != nil {
		return LinkPreview{}, err
	}
	plan, err := pbx.PlanLink(vs, ps, c)
	if err != nil {
		return LinkPreview{}, err
	}
	return s.keep(gen, p.ID, v.ID, plan, route), nil
}

func (s *ViciLinkService) PreviewRemove() (LinkPreview, error) {
	gen, err := s.begin()
	if err != nil {
		return LinkPreview{}, err
	}
	p, sec, err := s.profiles.active()
	if err != nil {
		return LinkPreview{}, err
	}
	viciID := s.linkedVici(p)
	if viciID == "" {
		return LinkPreview{}, errors.New("la PBX no está enlazada a ningún ViciDial")
	}
	v, vsec, err := s.profiles.vici(viciID)
	if err != nil {
		return LinkPreview{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), linkApplyTimeout)
	defer cancel()
	plan, empty, err := s.planRemove(ctx, p, sec, v, vsec)
	if err != nil {
		return LinkPreview{}, err
	}
	if empty { // nothing of F-04 is left: only the saved link remains
		if err := s.profiles.unlinkPBX(p.ID); err != nil {
			return LinkPreview{}, err
		}
		return LinkPreview{Plan: pbx.LinkPlan{Remove: true, Warnings: []string{"no quedaba nada instalado: se borró el enlace guardado"}}}, nil
	}
	return s.keep(gen, p.ID, v.ID, plan, ""), nil
}

// planRemove reads both boxes and plans Quitar for the site whose carrier (or, without it, whose PBX
// objects) serve this PBX. empty means neither box holds any trace of F-04.
func (s *ViciLinkService) planRemove(ctx context.Context, p pbx.Profile, sec pbx.Secrets, v pbx.ViciProfile, vsec pbx.ViciSecrets) (plan pbx.LinkPlan, empty bool, err error) {
	vs, ps, err := readBoth(ctx, p, sec, v, vsec, pbx.ViciAsk{PBXVoiceIP: ipOf(p.VoiceIP, p.Host)}, pbx.LinkAsk{ViciVoiceIP: ipOf(v.VoiceIP, v.Host)})
	if err != nil {
		return pbx.LinkPlan{}, false, err
	}
	site, empty, err := removeSite(vs, ps, p.VoiceIP)
	if err != nil || empty {
		return pbx.LinkPlan{}, empty, err
	}
	plan, err = pbx.PlanUnlink(vs, ps, site)
	return plan, false, err
}

// removeSite picks the site Quitar works on: the carrier that serves this PBX, else the PBX's own objects.
// empty means neither box holds any trace of this PBX. A carrier of F-04 counts as this PBX's when its host
// is one of the PBX's addresses or its saved voice IP; another PBX's site on the same Vici is no trace.
func removeSite(vs pbx.ViciState, ps pbx.LinkPBXState, savedVoiceIP string) (site string, empty bool, err error) {
	if s, ok := pbx.LinkedSite(vs, proposeVoiceIP(savedVoiceIP, ps.RouteSrc, ps.Addrs)); ok {
		return s, false, nil
	}
	if s, ok := pbx.TracedSite(vs, ps); ok {
		return s, false, nil
	}
	mine := map[string]bool{savedVoiceIP: savedVoiceIP != ""}
	for _, a := range ps.Addrs {
		mine[a] = true
	}
	for _, c := range vs.Carriers {
		if c.Description != pbx.ViciCarrierDesc || !mine[c.Host] {
			continue
		}
		if s := strings.TrimPrefix(c.Name, "XCOM"); s != c.Name && len(s) == 2 {
			return s, false, nil
		}
		return "", false, errors.New("quedan restos de F-04 en el ViciDial sin un sitio que los identifique: quítelos a mano")
	}
	left := strings.TrimSpace(ps.NTPFile) != ""
	for _, w := range ps.Firewall {
		left = left || w.Description == pbx.ViciCarrierDesc
	}
	if left {
		return "", false, errors.New("quedan restos de F-04 en la PBX sin un sitio que los identifique: quítelos a mano")
	}
	return "", true, nil
}

// keep stores the preview Apply will run and counts its lines.
func (s *ViciLinkService) keep(gen uint64, profileID, viciID string, plan pbx.LinkPlan, route string) LinkPreview {
	s.mu.Lock()
	if gen == s.gen {
		s.last = &linkRun{profileID: profileID, viciID: viciID, plan: plan}
	}
	s.mu.Unlock()
	pv := LinkPreview{Plan: plan, Route: route}
	for _, st := range plan.Steps {
		switch st.Status {
		case pbx.CbNew:
			pv.New++
		case pbx.CbSkip:
			pv.Skip++
		case pbx.CbBlocked:
			pv.Blocked++
		}
	}
	return pv
}

func (s *ViciLinkService) Apply() (LinkResult, error) {
	p, sec, err := s.profiles.active()
	if err != nil {
		return LinkResult{}, err
	}
	run, err := s.claim() // claimed once: any refusal from here on needs a new preview
	if err != nil {
		return LinkResult{}, err
	}
	defer s.release()
	if run == nil {
		return LinkResult{}, checkLinkRun(nil, p.ID, "")
	}
	if err := checkLinkRun(run, p.ID, run.viciID); err != nil {
		return LinkResult{}, err
	}
	if cur := s.linkedVici(p); cur != "" && cur != run.viciID {
		return LinkResult{}, errors.New("la PBX ya está enlazada a otro ViciDial: use Quitar primero")
	}
	v, vsec, err := s.profiles.vici(run.viciID)
	if err != nil {
		return LinkResult{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), linkApplyTimeout)
	defer cancel()
	// Re-plan against a fresh read: write exactly what was previewed, or nothing.
	plan, err := s.replan(ctx, p, sec, v, vsec, run.plan)
	if err != nil {
		return LinkResult{}, err
	}
	if !sameLinkSteps(run.plan, plan) {
		return LinkResult{}, errLinkChanged
	}
	c := plan.Config
	cp, err := pbx.OpenPortalSession(ctx, p, sec)
	if err != nil {
		return LinkResult{}, errors.New(pbx.Describe(err))
	}
	defer cp.Close()
	vw := pbx.OpenViciWriter(v, vsec)
	folio, err := s.profiles.NextFolio()
	if err != nil {
		return LinkResult{}, err
	}
	if !plan.Remove { // saved just before the run, so a half run can be continued; a refusal above ties nothing
		if err := s.profiles.linkPBX(p.ID, v.ID, c.PBXVoiceIP, c.ViciVoiceIP); err != nil {
			return LinkResult{}, err
		}
	}
	progress := func(done int) { application.Get().Event.Emit("vicienlace:avance", done) }
	steps := pbx.RunLink(ctx, plan, pbx.LinkStepRunner(p, sec, cp, vw, plan), progress)
	vctx, vcancel := context.WithTimeout(context.Background(), linkReadTimeout) // a long run must not starve the read-back
	defer vcancel()
	va, pa := linkAsks(c)
	va.Probes = nil
	if after, aps, err := readBoth(vctx, p, sec, v, vsec, va, pa); err == nil {
		steps = pbx.VerifyLink(plan, steps, after, aps)
	} else {
		for i := range steps {
			if steps[i].Status == pbx.CbApplied {
				steps[i].Status, steps[i].Error = pbx.CbFailed, "no se pudo verificar: "+err.Error()
			}
		}
	}
	res := LinkResult{Folio: folio, Steps: steps, Warnings: append(append([]string{}, plan.Warnings...), vw.Warnings...)}
	for _, st := range steps {
		switch st.Status {
		case pbx.CbApplied:
			res.Applied++
		case pbx.CbSkipped:
			res.Skipped++
		case pbx.CbFailed:
			res.Failed++
		case pbx.CbNotRun:
			res.NotRun++
		}
	}
	if plan.Remove && res.Failed == 0 && res.NotRun == 0 { // verified gone: the PBX is free for another Vici
		if err := s.profiles.unlinkPBX(p.ID); err != nil {
			res.Warnings = append(res.Warnings, "no se pudo borrar el enlace guardado: "+err.Error())
		}
	}
	return res, nil
}

// replan plans again, against a fresh read, what the preview planned.
func (s *ViciLinkService) replan(ctx context.Context, p pbx.Profile, sec pbx.Secrets, v pbx.ViciProfile, vsec pbx.ViciSecrets, prev pbx.LinkPlan) (pbx.LinkPlan, error) {
	if prev.Remove {
		plan, empty, err := s.planRemove(ctx, p, sec, v, vsec)
		if err == nil && empty {
			err = errLinkChanged
		}
		return plan, err
	}
	c := prev.Config
	c.PBXName, c.ViciName = p.Name, v.Name
	va, pa := linkAsks(c)
	vs, ps, err := readBoth(ctx, p, sec, v, vsec, va, pa)
	if err != nil {
		return pbx.LinkPlan{}, err
	}
	return pbx.PlanLink(vs, ps, c)
}

// CheckPeers runs after the portal Apply: it polls both boxes until each sees the other's peer OK, up to 90 s.
func (s *ViciLinkService) CheckPeers() ([]pbx.LinkStep, error) {
	p, sec, err := s.profiles.active()
	if err != nil {
		return nil, err
	}
	p.Vici = s.linkedVici(p)
	if p.Vici == "" {
		return nil, errors.New("la PBX no está enlazada a ningún ViciDial")
	}
	v, vsec, err := s.profiles.vici(p.Vici)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), peerWait)
	defer cancel()
	pbxIP, viciIP := ipOf(p.VoiceIP, p.Host), ipOf(v.VoiceIP, v.Host)
	var site string
	var steps []pbx.LinkStep // the last diagnosis: kept when the deadline cuts a read
	for {
		vs, ps, err := readBoth(ctx, p, sec, v, vsec, pbx.ViciAsk{Site: site, PBXVoiceIP: pbxIP}, pbx.LinkAsk{Site: site, ViciVoiceIP: viciIP})
		if err != nil {
			if ctx.Err() != nil && steps != nil {
				return steps, nil
			}
			return nil, err
		}
		if site == "" {
			var ok bool
			if site, ok = pbx.LinkedSite(vs, pbxIP); !ok {
				return nil, errors.New("no hay un enlace instalado entre esta PBX y ese ViciDial")
			}
			continue // read again, now asking for the site's peers
		}
		steps = pbx.PeerSteps(vs, ps, pbx.LinkConfig{Site: site, PBXVoiceIP: pbxIP, ViciVoiceIP: viciIP})
		if steps[0].Status == pbx.CbApplied && steps[1].Status == pbx.CbApplied {
			return steps, nil
		}
		select {
		case <-ctx.Done():
			return steps, nil
		case <-time.After(5 * time.Second):
		}
	}
}

func (s *ViciLinkService) ApplyPortal() (string, error) { return s.profiles.ApplyPortal() }

func (s *ViciLinkService) PendingPortalChanges() (bool, error) {
	return s.profiles.PendingPortalChanges()
}
