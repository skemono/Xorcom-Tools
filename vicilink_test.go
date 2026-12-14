package main

import (
	"strings"
	"testing"

	"github.com/skemono/Xorcom-Tools/pbx"
)

func linkPlan(steps ...pbx.LinkStep) pbx.LinkPlan {
	return pbx.LinkPlan{Steps: steps, Dialplan: "d", Account: "a", AddUsers: []string{"91001"}}
}

func TestViciLinkApplyRefusesChanged(t *testing.T) {
	step := pbx.LinkStep{Kind: pbx.LkCarrier, Box: "vici", Action: pbx.ActCreate, Status: pbx.CbNew, After: "x"}
	base := linkPlan(step)
	if !sameLinkSteps(base, linkPlan(step)) {
		t.Fatal("identical plans must match")
	}
	mut := func(f func(p *pbx.LinkPlan)) pbx.LinkPlan {
		p := linkPlan(step)
		p.Steps = append([]pbx.LinkStep(nil), p.Steps...)
		f(&p)
		return p
	}
	for name, p := range map[string]pbx.LinkPlan{
		"status":   mut(func(p *pbx.LinkPlan) { p.Steps[0].Status = pbx.CbSkip }),
		"after":    mut(func(p *pbx.LinkPlan) { p.Steps[0].After = "y" }),
		"action":   mut(func(p *pbx.LinkPlan) { p.Steps[0].Action = pbx.ActChange }),
		"box":      mut(func(p *pbx.LinkPlan) { p.Steps[0].Box = "pbx" }),
		"kind":     mut(func(p *pbx.LinkPlan) { p.Steps[0].Kind = pbx.LkCampaign }),
		"dialplan": mut(func(p *pbx.LinkPlan) { p.Dialplan = "e" }),
		"account":  mut(func(p *pbx.LinkPlan) { p.Account = "b" }),
		"addusers": mut(func(p *pbx.LinkPlan) { p.AddUsers = []string{"91002"} }),
		"delusers": mut(func(p *pbx.LinkPlan) { p.DelUsers = []string{"91001"} }),
		"length":   mut(func(p *pbx.LinkPlan) { p.Steps = append(p.Steps, step) }),
	} {
		if sameLinkSteps(base, p) {
			t.Errorf("%s: changed plan must not match", name)
		}
	}
}

func TestCheckLinkRun(t *testing.T) {
	st := func(s string) pbx.LinkStep { return pbx.LinkStep{Status: s} }
	run := func(steps ...pbx.LinkStep) *linkRun {
		return &linkRun{profileID: "p1", viciID: "v1", plan: pbx.LinkPlan{Steps: steps}}
	}
	for _, c := range []struct {
		name string
		r    *linkRun
		p, v string
		want string
	}{
		{"nil", nil, "p1", "v1", "no hay vista previa"},
		{"other pbx", run(st(pbx.CbNew)), "p2", "v1", "no corresponde"},
		{"other vici", run(st(pbx.CbNew)), "p1", "v2", "no corresponde"},
		{"blocked", run(st(pbx.CbNew), st(pbx.CbBlocked)), "p1", "v1", "bloqueados"},
		{"nothing new", run(st(pbx.CbSkip)), "p1", "v1", "no hay cambios"},
		{"ok", run(st(pbx.CbSkip), st(pbx.CbNew)), "p1", "v1", ""},
	} {
		err := checkLinkRun(c.r, c.p, c.v)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: unexpected %v", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
	}
}

func TestProposeVoiceIP(t *testing.T) {
	for _, c := range []struct {
		profile, route string
		addrs          []string
		want           string
	}{
		{"10.0.0.9", "10.0.0.5", []string{"10.0.0.6"}, "10.0.0.9"},
		{"", "10.0.0.5", []string{"10.0.0.6", "10.0.0.7"}, "10.0.0.5"},
		{"", "", []string{"10.0.0.6"}, "10.0.0.6"},
		{"", "", []string{"10.0.0.6", "10.0.0.7"}, ""},
		{"", "", nil, ""},
	} {
		if got := proposeVoiceIP(c.profile, c.route, c.addrs); got != c.want {
			t.Errorf("%+v: got %q", c, got)
		}
	}
}

func TestNTPOffered(t *testing.T) {
	for _, c := range []struct {
		reach int
		file  string
		want  bool
	}{{0, "", true}, {2, "", false}, {2, "server x", true}, {0, "server x", true}} {
		if got := ntpOffered(pbx.LinkPBXState{NTPReachable: c.reach, NTPFile: c.file}); got != c.want {
			t.Errorf("%+v: got %v", c, got)
		}
	}
}

func TestMissingViciRights(t *testing.T) {
	good := func() map[string]string {
		return map[string]string{"active": "Y", "user_level": "9", "vdc_agent_api_access": "1", "modify_users": "1", "delete_users": "1",
			"modify_lists": "1", "modify_leads": "1", "modify_remoteagents": "1", "view_reports": "1",
			"modify_campaigns": "1", "delete_campaigns": "1", "delete_lists": "1", "delete_remote_agents": "1", "ast_admin_access": "1",
			"modify_carriers": "1", "modify_dial_prefix": "1", "api_allowed_functions": "ALL_FUNCTIONS"}
	}
	if m := missingViciRights(good()); len(m) != 0 {
		t.Fatalf("good row: %v", m)
	}
	fns := good()
	fns["api_allowed_functions"] = "add_list update_list add_user update_user add_lead batch_update_lead update_remote_agent hopper_list version"
	if m := missingViciRights(fns); len(m) != 0 {
		t.Fatalf("explicit functions: %v", m)
	}
	for name, mod := range map[string]func(map[string]string){
		"active":       func(r map[string]string) { r["active"] = "N" },
		"user_level":   func(r map[string]string) { r["user_level"] = "7" },
		"level text":   func(r map[string]string) { r["user_level"] = "x" },
		"api access":   func(r map[string]string) { r["vdc_agent_api_access"] = "0" },
		"modify_users": func(r map[string]string) { delete(r, "modify_users") },
		"leads 5":      func(r map[string]string) { r["modify_leads"] = "5" },
		"leads 0":      func(r map[string]string) { r["modify_leads"] = "0" },
		"functions":    func(r map[string]string) { r["api_allowed_functions"] = "add_list version" },
		// a fresh ViciBox 13 gives the web user these at 0; without modify_dial_prefix admin.php drops the prefix silently
		"prefix 0":         func(r map[string]string) { r["modify_dial_prefix"] = "0" },
		"campaigns":        func(r map[string]string) { r["modify_campaigns"] = "0" },
		"delete campaigns": func(r map[string]string) { r["delete_campaigns"] = "0" },
		"delete lists":     func(r map[string]string) { r["delete_lists"] = "0" },
		"delete agents":    func(r map[string]string) { r["delete_remote_agents"] = "0" },
		"ast admin":        func(r map[string]string) { r["ast_admin_access"] = "0" },
		"carriers":         func(r map[string]string) { r["modify_carriers"] = "0" },
	} {
		r := good()
		mod(r)
		if len(missingViciRights(r)) == 0 {
			t.Errorf("%s: must report a missing right", name)
		}
	}
	r := good()
	r["api_allowed_functions"] = "add_list version"
	if m := strings.Join(missingViciRights(r), " "); !strings.Contains(m, "update_list") || strings.Contains(m, "add_list") {
		t.Errorf("functions list: %q", m)
	}
}

func TestLinkAsks(t *testing.T) {
	c := pbx.DefaultLinkConfig()
	c.Site, c.PBXVoiceIP, c.ViciVoiceIP, c.RingGroup = "42", "10.0.0.2", "10.0.0.1", "8100"
	va, pa := linkAsks(c)
	if got := strings.Join(va.Probes, " "); got != "94223456789 94255551234 8888428100" {
		t.Errorf("ring group probes: %q", got)
	}
	if pa.RingGroup != "8100" || pa.Site != "42" || pa.ViciVoiceIP != "10.0.0.1" || va.PBXVoiceIP != "10.0.0.2" {
		t.Errorf("asks: %+v %+v", va, pa)
	}
	c.Dest, c.Queue = "queue", "5000"
	va, pa = linkAsks(c)
	if va.Probes[2] != "88884250"+"00" || pa.RingGroup != "" {
		t.Errorf("queue asks: %+v %+v", va, pa)
	}
}

func installedFixture(account string) (pbx.ViciState, pbx.LinkPBXState) {
	c := pbx.DefaultLinkConfig()
	c.Site, c.PBXVoiceIP, c.ViciVoiceIP, c.Members, c.CosID = "42", "10.0.0.2", "10.0.0.1", []string{"2003"}, 10
	if account == "" {
		account = pbx.CarrierAccount(c)
	}
	vs := pbx.ViciState{Carriers: []pbx.ViciCarrier{{ID: "x", Name: "XCOM42", Description: pbx.ViciCarrierDesc, Host: "10.0.0.2", Account: account, Dialplan: pbx.CarrierDialplan(c), Active: true}}}
	return vs, pbx.LinkPBXState{Addrs: []string{"10.0.0.2"}}
}

func TestViciLinkDistinct(t *testing.T) {
	vs, ps := installedFixture("")
	if linked, distinct, site, cfg := installedView(vs, ps, "10.0.0.2"); !linked || distinct || site != "42" || cfg.Site != "42" {
		t.Errorf("parsed carrier: %v %v %q", linked, distinct, site)
	}
	vs, ps = installedFixture("[hand-edited]\n")
	if linked, distinct, _, _ := installedView(vs, ps, "10.0.0.2"); !linked || !distinct {
		t.Errorf("edited carrier must be linked and distinto: %v %v", linked, distinct)
	}
	if linked, distinct, _, _ := installedView(pbx.ViciState{}, pbx.LinkPBXState{}, "10.0.0.2"); linked || distinct {
		t.Error("no carrier: not linked, not distinto")
	}
	// a saved voice IP that is not one of the PBX's addresses links nothing
	vs, ps = installedFixture("")
	ps.Addrs = []string{"10.0.0.3"}
	if linked, _, _, _ := installedView(vs, ps, "10.0.0.2"); linked {
		t.Error("10.0.0.2 is not this PBX's address")
	}
}

// The link is recognized by content: the F-04 carrier whose host is one of the PBX's own addresses.
func TestLinkedAddr(t *testing.T) {
	vs, _ := installedFixture("") // carrier XCOM42 toward 10.0.0.2
	for _, c := range []struct {
		addrs    []string
		proposed string
		site, ip string
		ok       bool
	}{
		{[]string{"10.0.0.2"}, "10.0.0.2", "42", "10.0.0.2", true},
		{[]string{"10.0.0.9", "10.0.0.2"}, "10.0.0.9", "42", "10.0.0.2", true}, // linked through a second address
		{[]string{"10.0.0.3"}, "10.0.0.2", "", "", false},                      // a stale saved IP is not the PBX's
		{nil, "10.0.0.2", "", "", false},
	} {
		site, ip, ok := linkedAddr(vs, c.addrs, c.proposed)
		if site != c.site || ip != c.ip || ok != c.ok {
			t.Errorf("%v %q: got %q %q %v", c.addrs, c.proposed, site, ip, ok)
		}
	}
}

func TestDefaultLinkConfig(t *testing.T) {
	ps := pbx.LinkPBXState{HasCC: true, FirewallOn: true, Taken: map[string]bool{"8100": true, "8101": true}}
	c := defaultLinkConfig(pbx.ViciState{}, ps, true)
	if c.RingGroup != "8102" || c.Dest != "queue" || !c.Firewall || !c.NTP || c.Site != "10" {
		t.Errorf("defaults: %+v", c)
	}
	if c.NoAnswer {
		t.Error("a queue answers on entry: NoAnswer must start off")
	}
	if err := func() error {
		c.ViciID, c.PBXVoiceIP, c.ViciVoiceIP, c.Queue, c.CosID = "v", "10.0.0.1", "10.0.0.2", "100", 1
		return c.Validate()
	}(); err != nil {
		t.Errorf("the default queue form must validate: %v", err)
	}
	c = defaultLinkConfig(pbx.ViciState{}, pbx.LinkPBXState{}, false)
	if c.RingGroup != "8100" || c.Dest != "ringgroup" || c.Firewall || c.NTP || !c.NoAnswer {
		t.Errorf("plain defaults: %+v", c)
	}
}

func TestSameLinkStepsSite(t *testing.T) {
	a, b := linkPlan(), linkPlan()
	a.Config.Site, b.Config.Site = "42", "43"
	if sameLinkSteps(a, b) {
		t.Error("another site must not match")
	}
}

func TestLinkRunningGate(t *testing.T) {
	s := &ViciLinkService{}
	s.last = &linkRun{}
	if _, err := s.begin(); err != nil || s.last != nil {
		t.Fatalf("begin must clear the preview: %v", err)
	}
	if _, err := s.claim(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.begin(); err == nil || !strings.Contains(err.Error(), "en curso") {
		t.Errorf("preview while running: %v", err)
	}
	if _, err := s.claim(); err == nil {
		t.Error("second Apply must be refused")
	}
	s.release()
	if _, err := s.begin(); err != nil {
		t.Errorf("after release: %v", err)
	}
}

// A slow older preview that lands after a newer one must not replace it.
func TestLateLinkPreviewIsDropped(t *testing.T) {
	s := &ViciLinkService{}
	old, _ := s.begin()
	cur, _ := s.begin()
	s.keep(cur, "p", "v", pbx.LinkPlan{Dialplan: "new"}, "")
	s.keep(old, "p2", "v2", pbx.LinkPlan{Dialplan: "old"}, "")
	if s.last == nil || s.last.profileID != "p" || s.last.plan.Dialplan != "new" {
		t.Errorf("the newer preview was replaced: %+v", s.last)
	}
}

func TestPreviewRemoveKeepsLinkWhileCarrierRemains(t *testing.T) {
	vs, _ := installedFixture("") // carrier XCOM42 with host 10.0.0.2
	vs.Carriers[0].Host = "10.0.0.3"
	ps := pbx.LinkPBXState{Addrs: []string{"10.0.0.2", "10.0.0.3"}, RouteSrc: "10.0.0.2"}
	// the proposed IP (10.0.0.2) misses the carrier's host, but it is this PBX's second address
	site, empty, err := removeSite(vs, ps, "")
	if err != nil || empty || site != "42" {
		t.Errorf("own carrier on a second address: %q %v %v", site, empty, err)
	}
	// a carrier whose host is the profile's saved voice IP, and an unparsable carrier name: refuse, never clear
	ps2 := pbx.LinkPBXState{RouteSrc: "10.0.0.2"}
	if site, empty, err = removeSite(vs, ps2, "10.0.0.3"); err != nil || empty || site != "42" {
		t.Errorf("saved voice IP: %q %v %v", site, empty, err)
	}
	vs.Carriers[0].Name = "odd"
	if _, empty, err = removeSite(vs, ps, ""); err == nil || empty {
		t.Errorf("carrier without a readable site must refuse: %v %v", empty, err)
	}
	// another PBX's carrier on the same Vici does not block: the link is cleared
	vs, _ = installedFixture("")
	vs.Carriers[0].Host = "10.0.0.9"
	if _, empty, err = removeSite(vs, ps, ""); err != nil || !empty {
		t.Errorf("another PBX's carrier: %v %v", empty, err)
	}
}
