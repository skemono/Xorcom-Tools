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
			"api_allowed_functions": "ALL_FUNCTIONS"}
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
