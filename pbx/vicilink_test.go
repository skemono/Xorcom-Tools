package pbx

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func readRef(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

func carrierCfg() LinkConfig {
	c := DefaultLinkConfig()
	c.Site, c.PBXVoiceIP, c.ViciVoiceIP = "42", "10.0.0.2", "10.0.0.1"
	c.Members, c.CosID = []string{"2003"}, 10
	return c
}

func TestCarrierDialplanReference(t *testing.T) {
	c := carrierCfg()
	if got, want := CarrierDialplan(c), readRef(t, "vici_carrier_default.txt"); got != want {
		t.Errorf("dialplan differs:\n%s\nwant:\n%s", got, want)
	}
	if got, want := CarrierAccount(c), readRef(t, "vici_account_default.txt"); got != want {
		t.Errorf("account differs:\n%s\nwant:\n%s", got, want)
	}
}

func TestCarrierDialplanVariants(t *testing.T) {
	c := carrierCfg()
	c.AgentName = false
	d := CarrierDialplan(c)
	if strings.Contains(d, "f04cid42") || !strings.Contains(d, ",25,tTo)\nexten => _888842X.,n,Hangup()") {
		t.Errorf("AgentName=false:\n%s", d)
	}
	c = carrierCfg()
	c.NoAnswer = false
	if d := CarrierDialplan(c); strings.Contains(d, "hangup_handler_push") || strings.Contains(d, "f04na42") {
		t.Errorf("NoAnswer=false:\n%s", d)
	}
	c = carrierCfg()
	c.Audio = "le_llamaremos"
	want := "exten => _888842X.,n,GotoIf($[\"${DIALSTATUS}\"=\"ANSWER\"]?done)\nexten => _888842X.,n,Playback(le_llamaremos)\nexten => _888842X.,n(done),Hangup()\n"
	if d := CarrierDialplan(c); !strings.Contains(d, want) {
		t.Errorf("Audio:\n%s", d)
	}
	c = carrierCfg()
	c.Prefix = ""
	if d := CarrierDialplan(c); !strings.Contains(d, "exten => _942X.,1,") || !strings.Contains(d, "Dial(SIP/xorcom42/${EXTEN:3},25,tTo)") {
		t.Errorf("Prefix empty: %s", d)
	}
	c.Prefix = "0"
	if d := CarrierDialplan(c); !strings.Contains(d, "exten => _942X.,1,") || !strings.Contains(d, "Dial(SIP/xorcom42/0${EXTEN:3},25,tTo)") {
		t.Errorf("Prefix 0: %s", d)
	}
}

func variants() []LinkConfig {
	a := carrierCfg()
	b := carrierCfg()
	b.AgentName, b.NoAnswer, b.Prefix, b.RingTime = false, false, "", 60
	c := carrierCfg()
	c.Audio, c.Prefix, c.Site, c.PBXVoiceIP = "le_llamaremos", "0123", "17", "10.0.0.9"
	return []LinkConfig{a, b, c}
}

func TestParseCarrierRoundTrip(t *testing.T) {
	for i, c := range variants() {
		for _, crlf := range []bool{false, true} {
			acc, dp := CarrierAccount(c), CarrierDialplan(c)
			if crlf {
				acc, dp = strings.ReplaceAll(acc, "\n", "\r\n"), strings.ReplaceAll(dp, "\n", "\r\n")
			}
			g, ok := ParseCarrier(acc, dp)
			if !ok || g.Site != c.Site || g.PBXVoiceIP != c.PBXVoiceIP || g.Prefix != c.Prefix || g.RingTime != c.RingTime ||
				g.AgentName != c.AgentName || g.NoAnswer != c.NoAnswer || g.Audio != c.Audio {
				t.Errorf("variant %d crlf=%v: ok=%v got %+v", i, crlf, ok, g)
			}
		}
	}
}

func TestParseCarrierRejectsHandEdit(t *testing.T) {
	c := carrierCfg()
	dp := strings.Replace(CarrierDialplan(c), ",25,tTo)", ",30,tTo)", 1) // only the customer leg
	if _, ok := ParseCarrier(CarrierAccount(c), dp); ok {
		t.Error("hand-edited dialplan accepted")
	}
}

func TestLinkConfigValidate(t *testing.T) {
	rows := []struct {
		name string
		mod  func(*LinkConfig)
		want string
	}{
		{"site 9", func(c *LinkConfig) { c.Site = "9" }, "código de sitio"},
		{"site 100", func(c *LinkConfig) { c.Site = "100" }, "código de sitio"},
		{"site 4a", func(c *LinkConfig) { c.Site = "4a" }, "código de sitio"},
		{"pbx ip empty", func(c *LinkConfig) { c.PBXVoiceIP = "" }, "IP de voz de la PBX"},
		{"same ips", func(c *LinkConfig) { c.ViciVoiceIP = c.PBXVoiceIP }, "distintas"},
		{"no members", func(c *LinkConfig) { c.Members = nil }, "miembros"},
		{"ring 5", func(c *LinkConfig) { c.RingTime = 5 }, "timbre"},
		{"ring 121", func(c *LinkConfig) { c.RingTime = 121 }, "timbre"},
		{"moh+noanswer", func(c *LinkConfig) { c.MoH = true }, "con «Si nadie contesta» activo, mientras timbra debe sonar tono de llamada"},
		{"audio space", func(c *LinkConfig) { c.Audio = "a b" }, "audio"},
		{"audio w/o noanswer", func(c *LinkConfig) { c.Audio, c.NoAnswer = "x", false }, "solo se usa con «Si nadie contesta»"},
		{"lines 0", func(c *LinkConfig) { c.Lines = 0 }, "líneas"},
		{"lines 51", func(c *LinkConfig) { c.Lines = 51 }, "líneas"},
		{"delay 60", func(c *LinkConfig) { c.RecycleDelay = 60 }, "reciclaje"},
		{"max 11", func(c *LinkConfig) { c.RecycleMax = 11 }, "reciclaje"},
		{"calltime", func(c *LinkConfig) { c.CallTime = "9am 9pm" }, "horario"},
		{"prefix", func(c *LinkConfig) { c.Prefix = "9a" }, "prefijo"},
		{"cos 0", func(c *LinkConfig) { c.CosID = 0 }, "clase de servicio"},
		{"queue answers", func(c *LinkConfig) { c.Dest, c.Queue = "queue", "600" }, "la cola contesta al entrar"},
	}
	for _, r := range rows {
		c := carrierCfg()
		r.mod(&c)
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), r.want) {
			t.Errorf("%s: err=%v, want %q", r.name, err, r.want)
		}
	}
	if err := carrierCfg().Validate(); err != nil {
		t.Errorf("default valid config: %v", err)
	}
}

// cannedLink is what the PBX state script prints for a lab-like CompletePBX.
func cannedLink(drop string) string {
	secs := []struct{ name, body string }{
		{"modules", "name\nsupervision\n"},
		{"trunks", "id\tdescription\ttechnology\tcos\thost\tpeer\n4\tViciDIAL 42\tsip\t10\t10.0.0.1\tvicidial42\n5\tTigo\tsip\t1\tsip.example.test\ttigo\n"},
		{"ringgroups", "id\textension\tdescription\tstrategy\tring_time\tmusic_group_id\tringback_id\tdestination_id\n" +
			"1\t8100\tViciDIAL 42\tringall\t25\t0\t7\t99\n"},
		{"rgmembers", "ring_group_id\textension\n1\t2003\n1\t2005\n"},
		{"queues", "id\textension\tdescription\tmembers\n2\t7510\tCola CC\t3\n"},
		{"extensions", "id\tnumber\tname\n10\t2003\tAna\n11\t2005\tLuis\n"},
		{"classes", "id\tname\tdescription\n10\tcos-all-local\tTodo local\n"},
		{"taken", "extension\n8100\n8150\n"},
		{"rgprobe", "There is no existence of '8101@cos-all-local'\n"},
		{"intrusion", "id\thost\tenabled\n1\t10.0.0.1\tyes\n2\t10.0.0.9\tno\n"},
		{"firewall", "id\thost\tdescription\n3\t10.0.0.1\tUtilidades XORCOM F-04\n"},
		{"addrs", "2: eth0    inet 10.0.0.2/24 brd 10.0.0.255 scope global eth0\n"},
		{"route", "10.0.0.1 dev eth0 src 10.0.0.2 uid 0\n"},
		{"firewalld", "active\n"},
		{"ntp", "MS Name/IP address         Stratum Poll Reach LastRx Last sample\n===\n^* 10.0.0.1                      2   6   377    12   +1us[+2us] +/- 5ms\n^? 10.0.0.7                      0   6     0     -     +0ns[+0ns] +/- 0ns\n"},
		{"ntpfile", "server 10.0.0.1 iburst\n"},
		{"calls", "3 active calls\n12 calls processed\n"},
		{"peer", "  Name       : vicidial42\n  Addr->IP     : 10.0.0.1:5060\n  Status       : OK (3 ms)\n"},
	}
	var b strings.Builder
	for _, s := range secs {
		if s.name != drop {
			b.WriteString(sectionMark + s.name + "\n" + s.body)
		}
	}
	return b.String()
}

func TestParseLinkPBXState(t *testing.T) {
	st, err := parseLinkPBXState(cannedLink(""), LinkAsk{RingGroup: "8101"})
	if err != nil {
		t.Fatal(err)
	}
	if !st.HasCC || !reflect.DeepEqual(st.Addrs, []string{"10.0.0.2"}) || st.RouteSrc != "10.0.0.2" {
		t.Errorf("basics: %+v", st)
	}
	if want := (XTrunk{ID: 4, CosID: 10, Description: "ViciDIAL 42", Tech: "sip", Host: "10.0.0.1", Peer: "vicidial42"}); len(st.Trunks) != 2 || st.Trunks[0] != want {
		t.Errorf("trunks: %+v", st.Trunks)
	}
	if len(st.RingGroups) != 1 {
		t.Fatalf("ring groups: %+v", st.RingGroups)
	}
	if g := st.RingGroups[0]; g.ID != 1 || g.Extension != "8100" || g.Strategy != "ringall" || g.RingTime != 25 || g.RingbackID != 7 || g.DestinationID != 99 ||
		!reflect.DeepEqual(g.Members, []string{"2003", "2005"}) {
		t.Errorf("ring group: %+v", g)
	}
	if want := (XQueue{ID: 2, Members: 3, Extension: "7510", Description: "Cola CC"}); len(st.Queues) != 1 || st.Queues[0] != want {
		t.Errorf("queues: %+v", st.Queues)
	}
	if len(st.Extensions) != 2 || st.Extensions[1] != (XExtension{ID: 11, Number: "2005", Name: "Luis"}) ||
		len(st.Classes) != 1 || st.Classes[0] != (XClass{ID: 10, Name: "cos-all-local", Description: "Todo local"}) {
		t.Errorf("extensions %+v classes %+v", st.Extensions, st.Classes)
	}
	if !st.Taken["8100"] || !st.Taken["8150"] || st.Taken["8101"] || !st.RingGroupFree {
		t.Errorf("taken %v free %v", st.Taken, st.RingGroupFree)
	}
	if len(st.Intrusion) != 2 || !st.Intrusion[0].Enabled || st.Intrusion[1].Enabled ||
		len(st.Firewall) != 1 || st.Firewall[0].Host != "10.0.0.1" || st.Firewall[0].Description != "Utilidades XORCOM F-04" {
		t.Errorf("whitelists: %+v %+v", st.Intrusion, st.Firewall)
	}
	if !st.FirewallOn || st.NTPReachable != 1 || st.NTPFile != "server 10.0.0.1 iburst\n" || st.ActiveCalls != 3 || st.Peer != "OK (3 ms)" || st.PeerAddr != "10.0.0.1" {
		t.Errorf("shell: on %v ntp %d file %q calls %d peer %q %q", st.FirewallOn, st.NTPReachable, st.NTPFile, st.ActiveCalls, st.Peer, st.PeerAddr)
	}
	// a ring group that exists in the dialplan is not free
	busy := strings.Replace(cannedLink(""), "There is no existence of '8101@cos-all-local'", "[ Context 'cos-all-local' ]\n  '8100' => 1. Dial()", 1)
	if st, err := parseLinkPBXState(busy, LinkAsk{RingGroup: "8100"}); err != nil || st.RingGroupFree {
		t.Errorf("busy ring group: %v free %v", err, st.RingGroupFree)
	}
	if st, _ := parseLinkPBXState(cannedLink(""), LinkAsk{}); st.RingGroupFree {
		t.Error("no ring group asked: nothing is free")
	}
}

func TestReadLinkPBXState(t *testing.T) {
	var cmds []string
	var script string
	addr, fp := fakeSSH(t, func(cmd string, in []byte) (string, string, int) {
		cmds, script = append(cmds, cmd), string(in)
		return cannedLink(""), "", 0
	})
	p := sshProfile(t, addr, fp)
	ask := LinkAsk{Site: "42", ViciVoiceIP: "10.0.0.1", RingGroup: "8101"}
	if _, err := ReadLinkPBXState(context.Background(), p, Secrets{SSH: "pw"}, ask); err != nil {
		t.Fatal(err)
	}
	if len(cmds) != 1 || cmds[0] != "bash -s" {
		t.Fatalf("one SSH session, got %q", cmds)
	}
	for _, s := range []string{"ip route get 10.0.0.1", "dialplan show 8101@cos-all-local", "sip show peer vicidial42", "systemctl is-active firewalld",
		"chronyc -n sources", "core show channels count", "/etc/chrony/conf.d/f04-vici.conf", "REGEXP '^81[0-9]{2}$'", "mysql --batch"} {
		if !strings.Contains(script, s) {
			t.Errorf("script lacks %q", s)
		}
	}
	if strings.Contains(script, "SELECT *") {
		t.Error("never SELECT * on trunk tables")
	}
	calls := len(cmds)
	for _, bad := range []LinkAsk{{Site: "4x"}, {ViciVoiceIP: "1.2.3"}, {RingGroup: "81;x"}} {
		if _, err := ReadLinkPBXState(context.Background(), p, Secrets{SSH: "pw"}, bad); err == nil {
			t.Errorf("%+v must be refused", bad)
		}
	}
	if len(cmds) != calls {
		t.Error("a bad ask reached the SSH server")
	}
}

func TestParseStateIncomplete(t *testing.T) {
	for _, drop := range []string{"modules", "trunks", "ringgroups", "taken", "peer", "calls"} {
		if _, err := parseLinkPBXState(cannedLink(drop), LinkAsk{}); err == nil {
			t.Errorf("PBX: missing %q must be an error", drop)
		}
	}
	if _, err := parseLinkPBXState("", LinkAsk{}); err == nil {
		t.Error("an empty answer must be an error")
	}
	if _, err := parseViciState("", nil); err == nil {
		t.Error("an empty answer must be an error")
	}
}

func TestCarrierPatterns(t *testing.T) {
	want := []string{"_942X.", "_888842X.", "f04cid42", "f04na42"}
	if got := CarrierPatterns(CarrierDialplan(carrierCfg())); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v want %v", got, want)
	}
}

func TestPatternsOverlap(t *testing.T) {
	for _, c := range [][2]string{{"_942X.", "_9XXXXXXXX"}, {"_9XXXXXXXX", "_942X."}, {"_888842X.", "_8888X."}, {"_942X.", "9425555"},
		{"_942!", "942"}, {"_9[2-4]X.", "_93X."}, {"_ZXX", "_1XX"}, {"abc", "abc"}} {
		if !PatternsOverlap(c[0], c[1]) {
			t.Errorf("%q and %q overlap", c[0], c[1])
		}
	}
	for _, c := range [][2]string{{"_942X.", "_8888X."}, {"_943X.", "_942X."}, {"_942X.", "942"}, {"_9[2-4]X.", "_95X."}, {"_NXX", "_1XX"}, {"f04cid42", "_942X."}} {
		if PatternsOverlap(c[0], c[1]) {
			t.Errorf("%q and %q do not overlap", c[0], c[1])
		}
	}
}

func TestLinkStateFailsLoudly(t *testing.T) {
	for _, name := range []string{"calls", "firewalld"} {
		bad := strings.Replace(cannedLink(""), sectionMark+name+"\n", sectionMark+"error "+name+"\n", 1)
		if _, err := parseLinkPBXState(bad, LinkAsk{}); err == nil {
			t.Errorf("%s: an error mark must fail the read", name)
		}
	}
	addr, fp := fakeSSH(t, func(string, []byte) (string, string, int) {
		return strings.Replace(cannedLink(""), sectionMark+"calls\n", sectionMark+"error calls\n", 1), "", 0
	})
	if _, err := ReadLinkPBXState(context.Background(), sshProfile(t, addr, fp), Secrets{SSH: "pw"}, LinkAsk{}); err == nil {
		t.Error("a failed calls command must fail ReadLinkPBXState")
	}
	s := linkStateScript(LinkAsk{})
	for _, w := range []string{"error calls'", "grep -q 'active call'", "error firewalld'"} {
		if !strings.Contains(s, w) {
			t.Errorf("script lacks %q", w)
		}
	}
}

// ---- planner (Task 6) ----

func viciEmpty() ViciState {
	return ViciState{ServerIP: "10.0.0.1", Addrs: []string{"10.0.0.1"}, LiveCalls: map[string]int{}, NTPFiles: map[string]string{}, Probes: map[string][]string{}}
}

func pbxEmpty() LinkPBXState {
	return LinkPBXState{HasCC: true, Taken: map[string]bool{}, RingGroupFree: true, Classes: []XClass{{ID: 10, Name: "cos-all-local"}}}
}

func cfg42() LinkConfig {
	c := carrierCfg()
	c.ViciID, c.Lines, c.PBXName, c.ViciName = "v1", 3, "Patsy", "Vici"
	return c
}

// installed42 is both boxes as Aplicar would have left them for cfg42 (no NTP, no firewall).
func installed42() (ViciState, LinkPBXState) {
	c := cfg42()
	vs, ps := viciEmpty(), pbxEmpty()
	vs.Carriers = []ViciCarrier{{ID: "XCOM42", Name: "XCOM42", Description: ViciCarrierDesc, Host: "10.0.0.2", Account: CarrierAccount(c), Dialplan: CarrierDialplan(c), Active: true}}
	vs.Campaigns = []ViciCampaign{{ID: "XCOM42", Name: "XORCOM Patsy", DialPrefix: "942", CallTime: "9am-9pm", Recording: "NEVER", DialStatuses: " NEW -",
		DialMethod: "RATIO", DialTimeout: 25, Active: true, OmitPhoneCode: true}}
	vs.Lists = []ViciList{{ID: "42001", Name: "XORCOM Patsy", Campaign: "XCOM42", Active: true, Leads: 7}}
	vs.Users = []string{"94201", "94202", "94203"}
	vs.UserNames = map[string]string{"94201": "Remote agent XCOM42", "94202": "Remote agent XCOM42", "94203": "Remote agent XCOM42"}
	vs.Agents = []ViciRemoteAgent{{ID: 1, UserStart: "94201", ConfExten: "8888428100", Status: "INACTIVE", Campaign: "XCOM42", Lines: 3}}
	vs.CampStatuses = []ViciCampStatus{{Campaign: "XCOM42", Status: "SINAG", Name: "Sin agente"}}
	vs.Recycles = []ViciRecycle{{ID: 1, Campaign: "XCOM42", Status: "SINAG", Delay: 1800, Max: 3, Active: true}}
	ps.Trunks = []XTrunk{{ID: 5, CosID: 10, Description: "ViciDIAL Vici", Tech: "sip", Host: "10.0.0.1", Peer: "vicidial42"}}
	ps.RingGroups = []XRingGroup{{ID: 1, Extension: "8100", Description: "ViciDIAL 42", RingTime: 25, Members: []string{"2003"}}}
	ps.Intrusion = []XWhite{{ID: 1, Host: "10.0.0.1", Enabled: true}}
	ps.Taken["8100"] = true
	ps.RingGroupFree = false
	ps.Addrs = []string{"10.0.0.2"}
	return vs, ps
}

func planKinds(p LinkPlan) string {
	var k []string
	for _, s := range p.Steps {
		k = append(k, s.Kind)
	}
	return strings.Join(k, " ")
}

func stepOf(p LinkPlan, kind string) LinkStep {
	for _, s := range p.Steps {
		if s.Kind == kind {
			return s
		}
	}
	return LinkStep{}
}

func mustPlan(t *testing.T, vs ViciState, ps LinkPBXState, c LinkConfig) LinkPlan {
	t.Helper()
	p, err := PlanLink(vs, ps, c)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNextSiteCode(t *testing.T) {
	vs := viciEmpty()
	if got := NextSiteCode(vs); got != "10" {
		t.Errorf("empty: %q", got)
	}
	vs.Carriers = []ViciCarrier{{ID: "XCOM10", Name: "XCOM10"}}
	vs.Lists = []ViciList{{ID: "11001", Active: false}}
	vs.Users = []string{"91201"}
	if got := NextSiteCode(vs); got != "13" {
		t.Errorf("got %q", got)
	}
	vs = viciEmpty()
	vs.Carriers = []ViciCarrier{{ID: "x", Name: "x", Active: true, Dialplan: "exten => _8888X.,1,Hangup()\n"}}
	if got := NextSiteCode(vs); got != "" {
		t.Errorf("a foreign _8888X. carrier blocks every site, got %q", got)
	}
}

func TestLinkedSite(t *testing.T) {
	vs, _ := installed42()
	if s, ok := LinkedSite(vs, "10.0.0.2"); !ok || s != "42" {
		t.Errorf("got %q %v", s, ok)
	}
	vs.Carriers = append(vs.Carriers, ViciCarrier{ID: "XCOM55", Name: "XCOM55", Description: "otro", Host: "10.0.0.7"})
	if _, ok := LinkedSite(vs, "10.0.0.7"); ok {
		t.Error("a foreign carrier is not F-04's")
	}
}

func TestPlanLinkFresh(t *testing.T) {
	c := cfg42()
	p := mustPlan(t, viciEmpty(), pbxEmpty(), c)
	if want := "carrier campaign campstatus recycle list users agent trunk ringgroup intrusion"; planKinds(p) != want {
		t.Errorf("kinds %q", planKinds(p))
	}
	for _, s := range p.Steps {
		if s.Action != ActCreate || s.Status != CbNew {
			t.Errorf("%s: %s %s %s", s.Kind, s.Action, s.Status, s.Error)
		}
	}
	if !reflect.DeepEqual(p.AddUsers, []string{"94201", "94202", "94203"}) || p.DelUsers != nil || p.Dialplan != CarrierDialplan(c) || p.Account != CarrierAccount(c) || p.Remove {
		t.Errorf("plan %+v", p)
	}
}

func TestPlanLinkResumesPartial(t *testing.T) {
	vs, _ := installed42()
	vs.Lists, vs.Users, vs.Agents, vs.CampStatuses, vs.Recycles = nil, nil, nil, nil, nil
	p := mustPlan(t, vs, pbxEmpty(), cfg42())
	for _, s := range p.Steps {
		want := CbNew
		if s.Kind == LkCarrier || s.Kind == LkCampaign {
			want = CbSkip
		}
		if s.Status != want {
			t.Errorf("%s: %s", s.Kind, s.Status)
		}
	}
}

func TestPlanLinkAllInstalled(t *testing.T) {
	vs, ps := installed42()
	p := mustPlan(t, vs, ps, cfg42())
	if len(p.Steps) != 10 {
		t.Errorf("kinds %q", planKinds(p))
	}
	for _, s := range p.Steps {
		if s.Status != CbSkip {
			t.Errorf("%s: %s %s (%s -> %s)", s.Kind, s.Status, s.Error, s.Before, s.After)
		}
	}
	if len(p.AddUsers)+len(p.DelUsers) != 0 {
		t.Errorf("users %v %v", p.AddUsers, p.DelUsers)
	}
}

func TestPlanLinkEditRingTime(t *testing.T) {
	vs, ps := installed42()
	c := cfg42()
	c.RingTime = 30
	p := mustPlan(t, vs, ps, c)
	for _, s := range p.Steps {
		changed := s.Kind == LkCarrier || s.Kind == LkCampaign || s.Kind == LkRingGroup
		if changed != (s.Action == ActChange && s.Status == CbNew) || (!changed && s.Status != CbSkip) {
			t.Errorf("%s: %s %s", s.Kind, s.Action, s.Status)
		}
		if s.Kind != LkCarrier && changed && (!strings.Contains(s.Before, "25") || !strings.Contains(s.After, "30")) {
			t.Errorf("%s: %q -> %q", s.Kind, s.Before, s.After)
		}
	}
}

func TestPlanLinkToggleOff(t *testing.T) {
	vs, ps := installed42()
	c := cfg42()
	c.NoAnswer, c.Fail2ban = false, false
	p := mustPlan(t, vs, ps, c)
	for _, k := range []string{LkCampStatus, LkRecycle} {
		if s := stepOf(p, k); s.Action != ActRemove || s.Status != CbNew {
			t.Errorf("%s: %+v", k, s)
		}
	}
	if s := stepOf(p, LkCarrier); s.Action != ActChange || s.Status != CbNew { // the dialplan loses the no-answer handler
		t.Errorf("carrier: %+v", s)
	}
	if k := planKinds(p); strings.Contains(k, LkIntrusion) {
		t.Errorf("intrusion is never removed: %q", k)
	}
	// the firewall entry and the NTP files are removed when their toggles go off
	ps.Firewall = []XWhite{{ID: 3, Host: "10.0.0.1", Description: ViciCarrierDesc}}
	ps.NTPFile = pbxNTPText("10.0.0.1")
	vs.NTPFiles["f04-42.conf"] = viciNTPText("42", "10.0.0.2")
	p = mustPlan(t, vs, ps, c)
	for _, k := range []string{LkFirewall, LkPBXNTP, LkViciNTP} {
		if s := stepOf(p, k); s.Action != ActRemove {
			t.Errorf("%s: %+v", k, s)
		}
	}
}

func TestPlanLinkLinesChange(t *testing.T) {
	vs, ps := installed42()
	c := cfg42()
	c.Lines = 2
	p := mustPlan(t, vs, ps, c)
	if s := stepOf(p, LkUsers); s.Action != ActChange || s.Status != CbNew {
		t.Errorf("users: %+v", s)
	}
	if s := stepOf(p, LkAgent); s.Action != ActChange || s.Status != CbNew {
		t.Errorf("agent: %+v", s)
	}
	if !reflect.DeepEqual(p.DelUsers, []string{"94203"}) || len(p.AddUsers) != 0 {
		t.Errorf("users %v %v", p.AddUsers, p.DelUsers)
	}
}

func TestPlanLinkRewritesEditedCarrier(t *testing.T) {
	vs, ps := installed42()
	hand := strings.Replace(vs.Carriers[0].Dialplan, ",25,tTo)", ",30,tTo)", 1)
	vs.Carriers[0].Dialplan = hand
	p := mustPlan(t, vs, ps, cfg42())
	s := stepOf(p, LkCarrier)
	if s.Action != ActChange || s.Status != CbNew || s.Before != hand || s.After != p.Dialplan {
		t.Errorf("carrier: %+v", s)
	}
}

func TestPlanLinkCollisions(t *testing.T) {
	blocked := func(name string, vs ViciState, ps LinkPBXState, c LinkConfig, kind, want string) {
		t.Helper()
		p, err := PlanLink(vs, ps, c)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if s := stepOf(p, kind); s.Status != CbBlocked || !strings.Contains(s.Error, want) {
			t.Errorf("%s: %s %q, want blocked naming %q", name, s.Status, s.Error, want)
		}
	}
	c := cfg42()
	vs, ps := viciEmpty(), pbxEmpty()
	vs.Carriers = []ViciCarrier{{ID: "otro", Name: "Claro", Active: true, Dialplan: "exten => _94XXXXX.,1,Hangup()\n", Host: "10.0.0.8"}}
	blocked("overlap", vs, ps, c, LkCarrier, "Claro")
	vs.Carriers = []ViciCarrier{{ID: "otro", Name: "Tigo", Active: true, Host: "10.0.0.2"}}
	blocked("same host", vs, ps, c, LkCarrier, "Tigo")
	vs.Carriers = []ViciCarrier{{ID: "XCOM42", Name: "XCOM42", Description: "manual", Active: true}}
	blocked("same name", vs, ps, c, LkCarrier, "XCOM42")
	vs = viciEmpty()
	vs.Probes = map[string][]string{"9420000000": {"_X."}}
	blocked("probe", vs, ps, c, LkCarrier, "_X.")
	vs.Probes = map[string][]string{"9420000000": {"_942X."}}
	if p := mustPlan(t, vs, ps, c); stepOf(p, LkCarrier).Status != CbNew {
		t.Error("its own pattern is not a collision")
	}
	vs = viciEmpty()
	vs.Campaigns = []ViciCampaign{{ID: "XCOM42", Name: "Ventas"}}
	blocked("campaign", vs, ps, c, LkCampaign, "Ventas")
	vs = viciEmpty()
	vs.Lists = []ViciList{{ID: "42001", Name: "Mi lista", Campaign: "OTRA"}}
	blocked("list", vs, ps, c, LkList, "42001")
	vs = viciEmpty()
	vs.Users = []string{"94201"}
	blocked("user", vs, ps, c, LkUsers, "94201")
	ps2 := pbxEmpty()
	ps2.Trunks = []XTrunk{{ID: 31, Description: "ViciDIAL", Host: "10.0.0.1"}}
	blocked("trunk", viciEmpty(), ps2, c, LkTrunk, "ViciDIAL (31)")
	ps2 = pbxEmpty()
	ps2.Taken["8100"] = true
	ps2.RingGroups = []XRingGroup{{ID: 9, Extension: "8100", Description: "Ventas"}}
	blocked("ring group", viciEmpty(), ps2, c, LkRingGroup, "8100")
	ps2 = pbxEmpty()
	ps2.RingGroupFree = false
	blocked("not free", viciEmpty(), ps2, c, LkRingGroup, "8100")
}

func TestPlanLinkRefusesLiveCampaign(t *testing.T) {
	vs, ps := installed42()
	vs.Agents[0].Status = "ACTIVE"
	if _, err := PlanLink(vs, ps, cfg42()); err == nil || !strings.Contains(err.Error(), "detenga la campaña en F-05") {
		t.Errorf("active agent: %v", err)
	}
	vs, ps = installed42()
	vs.LiveCalls["XCOM42"] = 2
	if _, err := PlanLink(vs, ps, cfg42()); err == nil || !strings.Contains(err.Error(), "detenga la campaña en F-05") {
		t.Errorf("live calls: %v", err)
	}
	if _, err := PlanLink(viciEmpty(), pbxEmpty(), LinkConfig{}); err == nil {
		t.Error("an invalid config has no plan")
	}
}

func TestPlanLinkRefusesImmutableChange(t *testing.T) {
	for name, mod := range map[string]func(*LinkConfig){
		"site": func(c *LinkConfig) { c.Site = "43" },
		"vici": func(c *LinkConfig) { c.ViciVoiceIP = "10.0.0.5" },
		"dest": func(c *LinkConfig) { c.Dest, c.Queue, c.NoAnswer = "queue", "7510", false },
	} {
		vs, ps := installed42()
		c := cfg42()
		mod(&c)
		if _, err := PlanLink(vs, ps, c); err == nil || !strings.Contains(err.Error(), "use Quitar y luego Aplicar") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestPlanTwoSitesIndependent(t *testing.T) {
	vs, _ := installed42()
	site := NextSiteCode(vs)
	if site != "10" {
		t.Fatalf("site %q", site)
	}
	c := cfg42()
	c.Site, c.PBXVoiceIP = site, "10.0.0.3"
	p := mustPlan(t, vs, pbxEmpty(), c)
	for _, s := range p.Steps {
		if s.Status != CbNew || strings.Contains(s.Label+s.Before+s.After+s.Error, "42") {
			t.Errorf("%s: %s %q %q %q", s.Kind, s.Status, s.Label, s.Error, s.After)
		}
	}
}

func TestPlanUnlink(t *testing.T) {
	vs, ps := installed42()
	vs.NTPFiles["f04-42.conf"] = viciNTPText("42", "10.0.0.2")
	ps.NTPFile = pbxNTPText("10.0.0.1")
	ps.Firewall = []XWhite{{ID: 3, Host: "10.0.0.1", Description: ViciCarrierDesc}}
	p, err := PlanUnlink(vs, ps, "42")
	if err != nil {
		t.Fatal(err)
	}
	if want := "pbxntp firewall ringgroup trunk vicintp agent users list recycle campstatus campaign carrier"; planKinds(p) != want || !p.Remove {
		t.Errorf("kinds %q", planKinds(p))
	}
	for _, s := range p.Steps {
		want := ActRemove
		if s.Kind == LkList {
			want = ActDeactivate
		}
		if s.Action != want || s.Status != CbNew {
			t.Errorf("%s: %s %s", s.Kind, s.Action, s.Status)
		}
	}
	if !reflect.DeepEqual(p.DelUsers, []string{"94201", "94202", "94203"}) || !reflect.DeepEqual(p.Warnings, []string{"la IP del ViciDial se deja en la lista blanca de Intrusion Detection"}) {
		t.Errorf("users %v warnings %v", p.DelUsers, p.Warnings)
	}
	if p.Config.Site != "42" || p.Config.PBXVoiceIP != "10.0.0.2" || p.Config.ViciVoiceIP != "10.0.0.1" {
		t.Errorf("config %+v", p.Config)
	}
}

func TestPlanUnlinkLeavesOtherSite(t *testing.T) {
	vs, ps := installed42()
	// site 17 of another PBX on the same Vici, plus hand-made objects
	c17 := cfg42()
	c17.Site, c17.PBXVoiceIP = "17", "10.0.0.9"
	vs.Carriers = append(vs.Carriers, ViciCarrier{ID: "XCOM17", Name: "XCOM17", Description: ViciCarrierDesc, Host: "10.0.0.9", Account: CarrierAccount(c17), Dialplan: CarrierDialplan(c17), Active: true},
		ViciCarrier{ID: "manual", Name: "Manual", Active: true})
	vs.Campaigns = append(vs.Campaigns, ViciCampaign{ID: "XCOM17", Name: "XORCOM Otra"}, ViciCampaign{ID: "VENTAS", Name: "Ventas"})
	vs.Lists = append(vs.Lists, ViciList{ID: "17001", Name: "XORCOM Otra", Campaign: "XCOM17", Active: true}, ViciList{ID: "999", Name: "Mia", Active: true})
	vs.Users = append(vs.Users, "91701", "91702", "91700", "1234")
	vs.UserNames["91701"], vs.UserNames["91702"] = "Remote agent XCOM17", "Remote agent XCOM17"
	vs.Agents = append(vs.Agents, ViciRemoteAgent{ID: 2, UserStart: "91701", ConfExten: "8888178100", Status: "ACTIVE", Campaign: "XCOM17", Lines: 2})
	vs.CampStatuses = append(vs.CampStatuses, ViciCampStatus{Campaign: "XCOM17", Status: "SINAG"})
	vs.Recycles = append(vs.Recycles, ViciRecycle{ID: 2, Campaign: "XCOM17", Status: "SINAG"})
	ps.Trunks = append(ps.Trunks, XTrunk{ID: 6, Description: "Tigo", Host: "sip.example.test"})
	ps.RingGroups = append(ps.RingGroups, XRingGroup{ID: 2, Extension: "8101", Description: "ViciDIAL 17"})
	p, err := PlanUnlink(vs, ps, "42")
	if err != nil {
		t.Fatal(err)
	}
	if want := "ringgroup trunk agent users list recycle campstatus campaign carrier"; planKinds(p) != want {
		t.Errorf("kinds %q", planKinds(p))
	}
	for _, s := range p.Steps {
		if strings.Contains(s.Label+s.Before+s.After, "17") || strings.Contains(s.Label+s.Before, "Tigo") {
			t.Errorf("touches another site: %+v", s)
		}
	}
	if !reflect.DeepEqual(p.DelUsers, []string{"94201", "94202", "94203"}) {
		t.Errorf("DelUsers %v", p.DelUsers)
	}
}

func TestPlanUnlinkRefusesActive(t *testing.T) {
	vs, ps := installed42()
	vs.Agents[0].Status = "ACTIVE"
	if _, err := PlanUnlink(vs, ps, "42"); err == nil || !strings.Contains(err.Error(), "detenga la campaña en F-05") {
		t.Errorf("%v", err)
	}
	vs, ps = installed42()
	vs.LiveCalls["XCOM42"] = 1
	if _, err := PlanUnlink(vs, ps, "42"); err == nil {
		t.Error("live calls must refuse")
	}
	// an inactive list is kept as it is; nothing deletes it
	vs, ps = installed42()
	vs.Lists[0].Active = false
	p, _ := PlanUnlink(vs, ps, "42")
	if s := stepOf(p, LkList); s.Status != CbSkip || s.Action == ActRemove {
		t.Errorf("list: %+v", s)
	}
}

func TestInstalledConfig(t *testing.T) {
	vs, ps := installed42()
	c, ok := InstalledConfig(vs, ps, "42")
	if !ok || c.Site != "42" || c.ViciVoiceIP != "10.0.0.1" || c.PBXVoiceIP != "10.0.0.2" || c.Dest != "ringgroup" || c.RingGroup != "8100" ||
		c.Lines != 3 || c.CosID != 10 || c.RecycleDelay != 1800 || !c.Fail2ban || c.RingTime != 25 {
		t.Errorf("ok=%v %+v", ok, c)
	}
	vs.Carriers[0].Dialplan += "exten => 1,1,Hangup()\n"
	if _, ok := InstalledConfig(vs, ps, "42"); ok {
		t.Error("a hand-edited carrier does not parse")
	}
}

func TestVerifyLink(t *testing.T) {
	vs, ps := installed42()
	plan := mustPlan(t, viciEmpty(), pbxEmpty(), cfg42())
	applied := append([]LinkStep(nil), plan.Steps...)
	for i := range applied {
		applied[i].Status = CbApplied
	}
	for _, s := range VerifyLink(plan, applied, vs, ps) {
		if s.Status != CbApplied {
			t.Errorf("%s: %s %s", s.Kind, s.Status, s.Error)
		}
	}
	vs.Carriers[0].Dialplan = strings.Replace(vs.Carriers[0].Dialplan, ",25,tTo)", ",30,tTo)", 1)
	got := VerifyLink(plan, applied, vs, ps)
	if got[0].Kind != LkCarrier || got[0].Status != CbFailed || got[0].Error != "no quedó así" || got[1].Status != CbApplied {
		t.Errorf("%+v", got[:2])
	}
	if applied[0].Status != CbApplied {
		t.Error("the input steps must not change")
	}
	// Quitar: what is still there fails; the kept list does not
	vs, ps = installed42()
	un, _ := PlanUnlink(vs, ps, "42")
	vs.Lists[0].Active = false
	done := append([]LinkStep(nil), un.Steps...)
	for i := range done {
		done[i].Status = CbApplied
	}
	for _, s := range VerifyLink(un, done, vs, ps) {
		if s.Kind == LkList && s.Status != CbApplied {
			t.Errorf("the kept inactive list is the goal: %+v", s)
		} else if s.Kind != LkList && s.Status != CbFailed {
			t.Errorf("%s is still installed: %+v", s.Kind, s)
		}
	}
}

func TestPeerSteps(t *testing.T) {
	vs, ps := installed42()
	vs.Peer, vs.PeerAddr, ps.Peer, ps.PeerAddr = "OK (2 ms)", "10.0.0.2", "OK (3 ms)", "10.0.0.1"
	c := cfg42()
	for _, s := range PeerSteps(vs, ps, c) {
		if s.Status != CbApplied {
			t.Errorf("%+v", s)
		}
	}
	vs.Peer = "UNREACHABLE"
	if s := PeerSteps(vs, ps, c)[0]; s.Status != CbFailed || !strings.Contains(s.Error, "UNREACHABLE") {
		t.Errorf("%+v", s)
	}
	vs.Peer, vs.PeerAddr = "OK (2 ms)", "10.0.0.77"
	if s := PeerSteps(vs, ps, c)[0]; s.Status != CbFailed || s.Error != "el Vici ve a la PBX desde 10.0.0.77: hay NAT de por medio, no soportado en esta versión" {
		t.Errorf("%+v", s)
	}
	vs.PeerAddr, ps.PeerAddr = "10.0.0.2", "10.0.0.66"
	if s := PeerSteps(vs, ps, c)[1]; s.Status != CbFailed || s.Error != "la PBX ve al Vici desde 10.0.0.66: hay NAT de por medio, no soportado en esta versión" {
		t.Errorf("%+v", s)
	}
}

func TestRunLinkStopsAtFirstFailure(t *testing.T) {
	plan := LinkPlan{Steps: []LinkStep{
		{Kind: LkCarrier, Status: CbSkip, After: linkSkipDone},
		{Kind: LkCampaign, Status: CbNew},
		{Kind: LkList, Status: CbNew},
		{Kind: LkUsers, Status: CbNew},
		{Kind: LkAgent, Status: CbNew},
	}}
	var ran []string
	var prog []int
	got := RunLink(context.Background(), plan, func(_ context.Context, s LinkStep) error {
		ran = append(ran, s.Kind)
		if s.Kind == LkList {
			return errors.New("boom")
		}
		return nil
	}, func(n int) { prog = append(prog, n) })
	want := []string{CbSkipped, CbApplied, CbFailed, CbNotRun, CbNotRun}
	for i, w := range want {
		if got[i].Status != w {
			t.Errorf("step %d: %s, want %s", i, got[i].Status, w)
		}
	}
	if got[0].Error != "ya estaba así" || got[2].Error == "" || !reflect.DeepEqual(ran, []string{LkCampaign, LkList}) || len(prog) != 5 {
		t.Errorf("errors %q %q ran %v progress %v", got[0].Error, got[2].Error, ran, prog)
	}
	if plan.Steps[1].Status != CbNew {
		t.Error("the plan must not change")
	}
}

func TestRunLinkNeverRunsBlocked(t *testing.T) {
	plan := LinkPlan{Steps: []LinkStep{
		{Kind: LkCarrier, Status: CbNew},
		{Kind: LkCampaign, Status: CbBlocked, Error: "ya existe"},
		{Kind: LkList, Status: CbNew},
	}}
	var ran []string
	got := RunLink(context.Background(), plan, func(_ context.Context, s LinkStep) error { ran = append(ran, s.Kind); return nil }, func(int) {})
	if !reflect.DeepEqual(ran, []string{LkCarrier}) || got[1].Status != CbNotRun || got[1].Error != "ya existe" || got[2].Status != CbNotRun {
		t.Errorf("ran %v got %+v", ran, got)
	}
}

// ---- fix round 1: objects are recognized by content ----

func TestPlanLinkRefusesOtherPBXSite(t *testing.T) { // review probe 1
	vs, _ := installed42()
	c := cfg42()
	c.PBXVoiceIP = "10.0.0.3"
	if _, err := PlanLink(vs, pbxEmpty(), c); err == nil || !strings.Contains(err.Error(), "el sitio 42 pertenece a la PBX 10.0.0.2") {
		t.Errorf("err=%v", err)
	}
}

func TestPlanLinkKeptListIsTaken(t *testing.T) { // review probe 10
	vs := viciEmpty()
	vs.Lists = []ViciList{{ID: "42001", Name: "XORCOM Patsy", Campaign: "XCOM42", Active: false, Leads: 7}}
	c := cfg42()
	c.PBXVoiceIP, c.PBXName = "10.0.0.3", "Otra"
	p := mustPlan(t, vs, pbxEmpty(), c)
	if s := stepOf(p, LkList); s.Status != CbBlocked || !strings.Contains(s.Error, "42001") {
		t.Errorf("list: %+v", s)
	}
}

func TestPlanLinkForeignSiteObjects(t *testing.T) { // review probe 8: a campaign named XORCOM-... is not proof
	vs := viciEmpty()
	vs.Campaigns = []ViciCampaign{{ID: "XCOM42", Name: "XORCOM-pruebas"}}
	vs.Agents = []ViciRemoteAgent{{ID: 7, UserStart: "94201", Campaign: "XCOM42", Lines: 1, Status: "INACTIVE"}}
	vs.Users = []string{"94205"}
	vs.UserNames = map[string]string{"94205": "Remote agent XCOM42"}
	p := mustPlan(t, vs, pbxEmpty(), cfg42())
	for _, k := range []string{LkCampaign, LkAgent, LkUsers} {
		if s := stepOf(p, k); s.Status != CbBlocked {
			t.Errorf("%s: %+v", k, s)
		}
	}
	u, _ := PlanUnlink(vs, pbxEmpty(), "42")
	if len(u.Steps) != 0 || len(u.DelUsers) != 0 {
		t.Errorf("without its carrier nothing is F-04's: %s", planKinds(u))
	}
}

func TestPlanUnlinkKeepsHandMadeTrunk(t *testing.T) { // review probe 2
	vs, ps := installed42()
	ps.Trunks = []XTrunk{{ID: 31, CosID: 3, Description: "ViciDIAL", Host: "10.0.0.1", Peer: "vicidial"}, {ID: 40, CosID: 10, Description: "ViciDIAL Vici", Host: "10.0.0.1", Peer: "vicidial42"}}
	p, err := PlanUnlink(vs, ps, "42")
	if err != nil {
		t.Fatal(err)
	}
	if s := stepOf(p, LkTrunk); s.Label != "Troncal ViciDIAL Vici" {
		t.Errorf("trunk: %+v", s)
	}
	ps.Trunks = ps.Trunks[:1]
	if p, _ = PlanUnlink(vs, ps, "42"); stepOf(p, LkTrunk).Kind != "" {
		t.Error("a hand-made trunk is never removed")
	}
	ps.Trunks = []XTrunk{{ID: 31, CosID: 3, Description: "ViciDIAL", Host: "10.0.0.1", Peer: "vicidial"}, {ID: 40, CosID: 10, Description: "ViciDIAL Vici", Host: "10.0.0.1", Peer: "vicidial42"}}
	if c, ok := InstalledConfig(vs, ps, "42"); !ok || c.CosID != 10 {
		t.Errorf("cos %d ok %v", c.CosID, ok)
	}
}

func TestPlanLinkRenamedTrunk(t *testing.T) { // review probe 7: the peer name is the key, not the description
	vs, ps := installed42()
	c := cfg42()
	c.ViciName = "Vici Central"
	p := mustPlan(t, vs, ps, c)
	if s := stepOf(p, LkTrunk); s.Action != ActChange || s.Status != CbNew || !strings.Contains(s.After, "ViciDIAL Vici Central") {
		t.Errorf("trunk: %+v", s)
	}
}

func TestPlanLinkRefusesEmptyNames(t *testing.T) { // review probe 6
	ps := pbxEmpty()
	ps.Trunks = []XTrunk{{ID: 31, CosID: 3, Description: "ViciDIAL", Host: "10.0.0.1"}}
	for _, mod := range []func(*LinkConfig){func(c *LinkConfig) { c.ViciName = "" }, func(c *LinkConfig) { c.PBXName = "?!" }} {
		c := cfg42()
		mod(&c)
		if _, err := PlanLink(viciEmpty(), ps, c); err == nil {
			t.Error("an empty name must be refused")
		}
	}
}

func TestPlanLinkMoH(t *testing.T) { // review probe 4
	vs, ps := installed42()
	c := cfg42()
	c.NoAnswer, c.MoH = false, true
	p := mustPlan(t, vs, ps, c)
	if s := stepOf(p, LkRingGroup); s.Action != ActChange || s.Status != CbNew {
		t.Errorf("ring group: %+v", s)
	}
	ps.RingGroups[0].RingbackID = 1
	ic, _ := InstalledConfig(vs, ps, "42")
	if !ic.MoH {
		t.Error("MoH is read back from the ring group")
	}
	if p = mustPlan(t, vs, ps, c); stepOf(p, LkRingGroup).Status != CbSkip {
		t.Errorf("ring group: %+v", stepOf(p, LkRingGroup))
	}
}

func TestPlanLinkRefusesOtherVici(t *testing.T) { // review probe 5
	_, ps := installed42()
	vb := viciEmpty()
	vb.ServerIP, vb.Addrs = "10.0.0.50", []string{"10.0.0.50"}
	c := cfg42()
	c.Site, c.ViciVoiceIP, c.RingGroup, c.ViciName = NextSiteCode(vb), "10.0.0.50", "8101", "B"
	ps.RingGroupFree = true
	if _, err := PlanLink(vb, ps, c); err == nil || !strings.Contains(err.Error(), "Quitar") {
		t.Errorf("err=%v", err)
	}
}

func TestPlanLinkUsersByFullName(t *testing.T) { // review probe 3
	vs, ps := installed42()
	vs.Users = append(vs.Users, "94200", "94277", "94250")
	vs.UserNames["94200"], vs.UserNames["94277"], vs.UserNames["94250"] = "Ana", "Mia", "Remote agent XCOM42"
	p := mustPlan(t, vs, ps, cfg42())
	if !reflect.DeepEqual(p.DelUsers, []string{"94250"}) {
		t.Errorf("DelUsers %v", p.DelUsers)
	}
	u, _ := PlanUnlink(vs, ps, "42")
	if !reflect.DeepEqual(u.DelUsers, []string{"94201", "94202", "94203", "94250"}) {
		t.Errorf("unlink DelUsers %v", u.DelUsers)
	}
	// a user of the range with another name is a collision, even on an owned site
	vs.UserNames["94203"] = "Pedro"
	if s := stepOf(mustPlan(t, vs, ps, cfg42()), LkUsers); s.Status != CbBlocked || !strings.Contains(s.Error, "94203") {
		t.Errorf("users: %+v", s)
	}
}

func TestPlanLinkSecondAgentRunning(t *testing.T) {
	vs, ps := installed42()
	vs.Agents = append(vs.Agents, ViciRemoteAgent{ID: 9, UserStart: "94201", Campaign: "XCOM42", Status: "ACTIVE", Lines: 1})
	if _, err := PlanLink(vs, ps, cfg42()); err == nil {
		t.Error("any active agent of the campaign refuses")
	}
}

func TestVerifyLinkRemove(t *testing.T) { // review probe 9 and the dropped error
	vs, ps := installed42()
	un, _ := PlanUnlink(vs, ps, "42")
	done := append([]LinkStep(nil), un.Steps...)
	for i := range done {
		done[i].Status = CbApplied
	}
	vs.Carriers, vs.Campaigns, vs.Agents, vs.CampStatuses, vs.Recycles = nil, nil, nil, nil, nil
	vs.Lists[0].Active = false
	ps.Trunks, ps.RingGroups = nil, nil
	for _, s := range VerifyLink(un, done, vs, ps) {
		if s.Kind == LkUsers && s.Status != CbFailed {
			t.Errorf("users are still there: %+v", s)
		}
	}
	vs.Users = nil
	for _, s := range VerifyLink(un, done, vs, ps) {
		if s.Status != CbApplied {
			t.Errorf("%+v", s)
		}
	}
	vs.Agents = []ViciRemoteAgent{{UserStart: "94201", Campaign: "XCOM42", Status: "ACTIVE"}}
	for _, s := range VerifyLink(un, done, vs, ps) {
		if s.Status != CbFailed || !strings.Contains(s.Error, "no se pudo verificar") {
			t.Errorf("a refusing re-plan must not pass: %+v", s)
		}
	}
}

func TestPlanLinkNTPExactAndLeftovers(t *testing.T) {
	vs, ps := installed42()
	c := cfg42()
	c.NTP = true
	ps.NTPFile = pbxNTPText("10.0.0.10")
	vs.NTPFiles["f04-42.conf"] = viciNTPText("42", "10.0.0.2")
	vs.NTPRules = []string{"10.0.0.2"}
	p := mustPlan(t, vs, ps, c)
	if s := stepOf(p, LkPBXNTP); s.Action != ActChange || s.Status != CbNew {
		t.Errorf("10.0.0.10 is not 10.0.0.1: %+v", s)
	}
	if s := stepOf(p, LkViciNTP); s.Status != CbSkip {
		t.Errorf("vici ntp: %+v", s)
	}
	// Quitar removes a leftover firewall rule even when its file is gone
	delete(vs.NTPFiles, "f04-42.conf")
	u, _ := PlanUnlink(vs, ps, "42")
	if stepOf(u, LkViciNTP).Action != ActRemove {
		t.Errorf("leftover rule: %s", planKinds(u))
	}
}

func TestInstalledConfigFail2banFromState(t *testing.T) {
	vs, ps := installed42()
	ps.Intrusion = nil
	if c, ok := InstalledConfig(vs, ps, "42"); !ok || c.Fail2ban {
		t.Errorf("ok=%v fail2ban=%v", ok, c.Fail2ban)
	}
}

func TestPlanUnlinkRefusesOtherPBX(t *testing.T) {
	vs, ps := installed42()
	ps.Addrs = []string{"10.0.0.3"}
	if _, err := PlanUnlink(vs, ps, "42"); err == nil || !strings.Contains(err.Error(), "10.0.0.2") {
		t.Errorf("err=%v", err)
	}
}

// ---- fix round 2 ----

func TestVerifyLinkRemoveSeesLeftovers(t *testing.T) {
	vs, ps := installed42()
	vs.NTPRules = []string{"10.0.0.2"}
	un, _ := PlanUnlink(vs, ps, "42")
	done := append([]LinkStep(nil), un.Steps...)
	for i := range done {
		done[i].Status = CbApplied
	}
	// the carrier and the users are gone; everything else of the Vici is still there, and the list is active
	vs.Carriers, vs.Users = nil, nil
	got := map[string]string{}
	for _, s := range VerifyLink(un, done, vs, ps) {
		got[s.Kind] = s.Status
	}
	for _, k := range []string{LkAgent, LkList, LkRecycle, LkCampStatus, LkCampaign} {
		if got[k] != CbFailed {
			t.Errorf("%s still there but %s", k, got[k])
		}
	}
	if got[LkCarrier] != CbApplied || got[LkUsers] != CbApplied {
		t.Errorf("carrier %s users %s", got[LkCarrier], got[LkUsers])
	}
	vs, ps = installed42() // the carrier itself
	un, _ = PlanUnlink(vs, ps, "42")
	vs.NTPFiles["f04-42.conf"] = ""
	vs.NTPRules = []string{"10.0.0.2"}
	vs.Carriers = nil
	vs.Campaigns, vs.Agents, vs.CampStatuses, vs.Recycles, vs.Users = nil, nil, nil, nil, nil
	vs.Lists[0].Active = false
	delete(vs.NTPFiles, "f04-42.conf")
	for _, s := range VerifyLink(un, []LinkStep{{Kind: LkViciNTP, Status: CbApplied}}, vs, ps) {
		if s.Status != CbFailed {
			t.Errorf("the NTP rule is still there: %+v", s)
		}
	}
}

func TestPlanUnlinkRefusesUnreadablePBX(t *testing.T) {
	vs, ps := installed42()
	ps.Addrs = nil
	if _, err := PlanUnlink(vs, ps, "42"); err == nil || !strings.Contains(err.Error(), "no se pudo leer la IP de la PBX") {
		t.Errorf("err=%v", err)
	}
}

func TestOtherPBXRefusalComesFirst(t *testing.T) {
	vs, ps := installed42()
	vs.Agents[0].Status = "ACTIVE"
	c := cfg42()
	c.PBXVoiceIP = "10.0.0.3"
	_, err := PlanLink(vs, pbxEmpty(), c)
	if err == nil || strings.Contains(err.Error(), "detenga") || strings.Contains(err.Error(), "use Quitar") || !strings.Contains(err.Error(), "10.0.0.2") {
		t.Errorf("link: %v", err)
	}
	ps.Addrs = []string{"10.0.0.3"}
	if _, err = PlanUnlink(vs, ps, "42"); err == nil || strings.Contains(err.Error(), "detenga") || strings.Contains(err.Error(), "use Quitar") {
		t.Errorf("unlink: %v", err)
	}
}

func TestInstalledConfigMoHAnyClass(t *testing.T) {
	vs, ps := installed42()
	ps.RingGroups[0].RingbackID = 2
	if c, _ := InstalledConfig(vs, ps, "42"); !c.MoH {
		t.Error("any music class is MoH")
	}
}
