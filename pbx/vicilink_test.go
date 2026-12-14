package pbx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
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
	if d := CarrierDialplan(c); !strings.Contains(d, "exten => _942X.,1,") || !strings.Contains(d, "Dial(PJSIP/${EXTEN:3}@xorcom42,25,tTo)") {
		t.Errorf("Prefix empty: %s", d)
	}
	c.Prefix = "0"
	if d := CarrierDialplan(c); !strings.Contains(d, "exten => _942X.,1,") || !strings.Contains(d, "Dial(PJSIP/0${EXTEN:3}@xorcom42,25,tTo)") {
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
		{"fwdirect", "host\n10.0.0.5\n"},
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
		len(st.Firewall) != 2 || st.Firewall[0].Host != "10.0.0.1" || st.Firewall[0].Description != "Utilidades XORCOM F-04" ||
		st.Firewall[1].Host != "10.0.0.5" || st.Firewall[1].Description != "" {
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
	return ViciState{ServerIP: "10.0.0.1", Addrs: []string{"10.0.0.1"}, LiveCalls: map[string]int{}, NTPFiles: map[string]string{}, Probes: map[string][]string{}, PJSIP5060: true}
}

func pbxEmpty() LinkPBXState {
	return LinkPBXState{HasCC: true, Taken: map[string]bool{}, RingGroupFree: true, Classes: []XClass{{ID: 10, Name: "cos-all-local"}}, Addrs: []string{"10.0.0.2"}}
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
		vs.Addrs = append(vs.Addrs, "10.0.0.5") // the Vici's second address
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
	other := pbxEmpty() // another PBX
	other.Addrs = []string{"10.0.0.3"}
	p := mustPlan(t, vs, other, c)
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
	if !reflect.DeepEqual(p.DelUsers, []string{"94201", "94202", "94203"}) || !reflect.DeepEqual(p.Warnings, []string{"la Xorcom se queda sin fuente de hora (no tiene internet)", "la IP del ViciDial se deja en la lista blanca de Intrusion Detection"}) {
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

// The Xorcom's trunk sends to 5060: a Vici with chan_sip there is refused before anything is written.
func TestPlanLinkNeedsPJSIP(t *testing.T) {
	vs := viciEmpty()
	vs.PJSIP5060 = false
	if _, err := PlanLink(vs, pbxEmpty(), cfg42()); err == nil || err.Error() != "el ViciDial no atiende PJSIP en el puerto 5060: esta versión necesita ViciBox 13 con PJSIP" {
		t.Errorf("got %v", err)
	}
}

func TestPeerSteps(t *testing.T) {
	vs, ps := installed42()
	vs.Peer, vs.PeerAddr, ps.Peer, ps.PeerAddr = "Avail", "10.0.0.2", "OK (3 ms)", "10.0.0.1"
	c := cfg42()
	for _, s := range PeerSteps(vs, ps, c) {
		if s.Status != CbApplied {
			t.Errorf("%+v", s)
		}
	}
	for _, st := range []string{"Unavail", "NonQual", "Unknown", ""} {
		vs.Peer = st
		if s := PeerSteps(vs, ps, c)[0]; s.Status != CbFailed || !strings.Contains(s.Error, "el peer xorcom42 responde «"+or(st, "sin respuesta")+"»") {
			t.Errorf("%q: %+v", st, s)
		}
	}
	vs.Peer, vs.PeerAddr = "Avail", "10.0.0.77"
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
	ps := pbxEmpty()
	ps.Addrs = []string{"10.0.0.3"}
	if _, err := PlanLink(vs, ps, c); err == nil || !strings.Contains(err.Error(), "el sitio 42 pertenece a la PBX 10.0.0.2") {
		t.Errorf("err=%v", err)
	}
}

func TestPlanLinkKeptListIsTaken(t *testing.T) { // review probe 10
	vs := viciEmpty()
	vs.Lists = []ViciList{{ID: "42001", Name: "XORCOM Patsy", Campaign: "XCOM42", Active: false, Leads: 7}}
	c := cfg42()
	c.PBXVoiceIP, c.PBXName = "10.0.0.3", "Otra"
	ps := pbxEmpty()
	ps.Addrs = []string{"10.0.0.3"}
	p := mustPlan(t, vs, ps, c)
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
	vs.NTPRules = map[string]string{"42": "10.0.0.2"}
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
	vs.NTPRules = map[string]string{"42": "10.0.0.2"}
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
	vs.NTPRules = map[string]string{"42": "10.0.0.2"}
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
	other := pbxEmpty()
	other.Addrs = []string{"10.0.0.3"}
	_, err := PlanLink(vs, other, c)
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

// ---- final review ----

// gone42 empties the Vici of everything Quitar removes (the list stays, inactive).
func gone42(vs *ViciState) {
	vs.Carriers, vs.Campaigns, vs.Agents, vs.CampStatuses, vs.Recycles, vs.Users = nil, nil, nil, nil, nil, nil
	vs.Lists[0].Active = false
}

func applied(steps []LinkStep) []LinkStep {
	out := append([]LinkStep(nil), steps...)
	for i := range out {
		out[i].Status = CbApplied
	}
	return out
}

// Only F-04's tagged public.xml lines count: a hand-made NTP rule for the PBX is never planned away nor a leftover.
func TestHandMadeNTPRuleIgnored(t *testing.T) {
	st, err := parseViciState(strings.Replace(cannedVici(""), " <!-- utilidades-xorcom f04-42 -->", "", 1), []string{"9425555", "7000"})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.NTPRules) != 0 {
		t.Fatalf("untagged rules are not F-04's: %v", st.NTPRules)
	}
	vs, ps := installed42()
	vs.NTPRules = st.NTPRules
	un, err := PlanUnlink(vs, ps, "42")
	if err != nil {
		t.Fatal(err)
	}
	if s := stepOf(un, LkViciNTP); s.Kind != "" {
		t.Errorf("no quitar step for a hand-made rule: %+v", s)
	}
	if s := stepOf(mustPlan(t, vs, ps, cfg42()), LkViciNTP); s.Kind != "" {
		t.Errorf("NTP off: a hand-made rule is not removed: %+v", s)
	}
	// F-04's file is removed; the hand-made rule for the same IP stays and fails nothing
	vs.NTPFiles["f04-42.conf"] = viciNTPText("42", "10.0.0.2")
	un, _ = PlanUnlink(vs, ps, "42")
	done := applied(un.Steps)
	gone42(&vs)
	ps.Trunks, ps.RingGroups = nil, nil
	delete(vs.NTPFiles, "f04-42.conf")
	for _, s := range VerifyLink(un, done, vs, ps) {
		if s.Status != CbApplied {
			t.Errorf("%s: %s %s", s.Kind, s.Status, s.Error)
		}
	}
}

// When the carrier does not parse, Quitar still captures its host, and a tagged rule left behind fails the read-back.
func TestVerifyLinkRemoveNTPWithoutConfig(t *testing.T) {
	vs, ps := installed42()
	vs.Carriers[0].Dialplan += "exten => 1,1,Hangup()\n" // edited by hand: InstalledConfig fails
	vs.NTPRules = map[string]string{"42": "10.0.0.2"}
	un, err := PlanUnlink(vs, ps, "42")
	if err != nil {
		t.Fatal(err)
	}
	if un.Config.PBXVoiceIP != "10.0.0.2" || stepOf(un, LkViciNTP).Action != ActRemove {
		t.Fatalf("the carrier host is captured and the rule planned away: %q %s", un.Config.PBXVoiceIP, planKinds(un))
	}
	gone42(&vs)
	if got := VerifyLink(un, []LinkStep{{Kind: LkViciNTP, Status: CbApplied}}, vs, ps); got[0].Status != CbFailed {
		t.Errorf("the tagged rule is still there: %+v", got[0])
	}
	delete(vs.NTPRules, "42")
	if got := VerifyLink(un, []LinkStep{{Kind: LkViciNTP, Status: CbApplied}}, vs, ps); got[0].Status != CbApplied {
		t.Errorf("gone: %+v", got[0])
	}
}

// The voice IPs are checked against what each box says it has: a typed address never links anything.
func TestPlanLinkRefusesForeignVoiceIPs(t *testing.T) {
	c := cfg42()
	c.PBXVoiceIP = "10.0.0.3"
	if _, err := PlanLink(viciEmpty(), pbxEmpty(), c); err == nil || err.Error() != "la IP de voz 10.0.0.3 no es de esta PBX" {
		t.Errorf("pbx: %v", err)
	}
	c = cfg42()
	c.ViciVoiceIP = "10.0.0.50"
	if _, err := PlanLink(viciEmpty(), pbxEmpty(), c); err == nil || err.Error() != "la IP de voz 10.0.0.50 no es del ViciDial" {
		t.Errorf("vici: %v", err)
	}
	ps := pbxEmpty()
	ps.Addrs = []string{"10.0.0.9", "10.0.0.2"} // a second address of the PBX is its own
	if _, err := PlanLink(viciEmpty(), ps, cfg42()); err != nil {
		t.Errorf("own address: %v", err)
	}
}

// An unowned agent of the site's user range is named with its own campaign.
func TestPlanLinkAgentCollisionNamesItsCampaign(t *testing.T) {
	vs := viciEmpty()
	vs.Agents = []ViciRemoteAgent{{ID: 7, UserStart: "94205", Campaign: "VENTAS", Lines: 1, Status: "INACTIVE"}}
	s := stepOf(mustPlan(t, vs, pbxEmpty(), cfg42()), LkAgent)
	if s.Status != CbBlocked || s.Error != "ya existe un remote agent (94205) en la campaña VENTAS y no es de F-04" {
		t.Errorf("agent: %+v", s)
	}
}

func TestPlanUnlinkWarnsXorcomClock(t *testing.T) {
	vs, ps := installed42()
	const warn = "la Xorcom se queda sin fuente de hora (no tiene internet)"
	if un, _ := PlanUnlink(vs, ps, "42"); slices.Contains(un.Warnings, warn) {
		t.Errorf("no NTP file, no warning: %v", un.Warnings)
	}
	ps.NTPFile = pbxNTPText("10.0.0.1")
	if un, _ := PlanUnlink(vs, ps, "42"); stepOf(un, LkPBXNTP).Action != ActRemove || !slices.Contains(un.Warnings, warn) {
		t.Errorf("warnings %v", un.Warnings)
	}
}

// ---- Vici-side writes (Task 7) ----

// viciLab is a Vici that answers per the admin contract: an httptest web/API and a fake SSH for SQL and scripts.
type viciLab struct {
	mu       sync.Mutex
	log      []string          // "POST 241111111111", "GET 31/25", "api:add_user"
	bodies   map[string]string // "POST 41" -> raw body of the last one
	api      []url.Values      // API calls
	cmds     []string          // ssh commands
	scripts  []string          // bash -s stdin
	reply    map[string]string
	newAdded bool
	refuse   map[string]string // "POST 241111111111" -> reply text
	campRow  func() string     // `SELECT * FROM vicidial_campaigns` reply
	fwUp     bool              // `firewall-cmd --state` says running
	noChain  bool              // the nft chain of firewalld's table does not exist (firewalld cleanly stopped)
	richErr  string            // stderr of a failing `firewall-cmd --add/--remove-rich-rule` ("" = it succeeds)
	w        *ViciWriter
}

func hidden(n, v string) string { return `<input type="hidden" name="` + n + `" value="` + v + `">` }
func text(n, v string) string   { return `<input type="text" name="` + n + `" value="` + v + `">` }

func page(forms ...string) string {
	return "<html><body>" + strings.Join(forms, "") + `<p>footer</p></body></html>`
}
func form(inner ...string) string {
	return `<form method="POST">` + strings.Join(inner, "") + `<input type="submit" name="SUBMIT" value="SUBMIT"></form>`
}

const campRowOK = "campaign_id\tdial_statuses\thopper_level\tdial_timeout\nXCOM42\t NEW -\t1\t25\n"

func newViciLab(t *testing.T) *viciLab {
	t.Helper()
	l := &viciLab{bodies: map[string]string{}, refuse: map[string]string{}, reply: map[string]string{}, fwUp: true, campRow: func() string { return campRowOK }}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		l.mu.Lock()
		defer l.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "non_agent_api.php") {
			q, _ := url.ParseQuery(string(b))
			l.api = append(l.api, q)
			l.log = append(l.log, "api:"+q.Get("function"))
			fmt.Fprintf(rw, "SUCCESS: %s OK\n", q.Get("function"))
			return
		}
		q := r.URL.Query()
		if r.Method == http.MethodPost {
			q, _ = url.ParseQuery(string(b))
		}
		key := r.Method + " " + q.Get("ADD")
		if s := q.Get("SUB"); s != "" {
			key += "/" + s
		}
		l.log = append(l.log, key)
		l.bodies[key] = string(b)
		l.newAdded = l.newAdded || strings.Contains(string(b), "dial_status=NEW")
		if m, ok := l.reply[key]; ok {
			io.WriteString(rw, m)
			return
		}
		if m, ok := l.refuse[key]; ok {
			io.WriteString(rw, "<br>"+m+"\n<table>")
			return
		}
		io.WriteString(rw, viciReply(key))
	}))
	t.Cleanup(srv.Close)
	addr, fp := fakeSSH(t, func(cmd string, in []byte) (string, string, int) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.cmds = append(l.cmds, cmd)
		switch {
		case cmd == "bash -s":
			l.scripts = append(l.scripts, string(in))
		case strings.HasPrefix(cmd, "mysql"):
			sql := string(in)
			switch {
			case strings.Contains(sql, "FROM servers"):
				return "server_ip\n10.0.0.1\n", "", 0
			case strings.Contains(sql, "user_start="):
				return "remote_agent_id\n7\n", "", 0
			case strings.Contains(sql, "FROM vicidial_remote_agents"):
				return "remote_agent_id\tnumber_of_lines\tconf_exten\tstatus\n7\t1\t8888428100\tINACTIVE\n", "", 0
			case strings.Contains(sql, "FROM vicidial_campaigns"):
				return l.campRow(), "", 0
			case strings.Contains(sql, "FROM vicidial_lead_recycle"):
				return "recycle_id\tstatus\tactive\n1\tSINAG\tN\n", "", 0
			case strings.Contains(sql, "FROM vicidial_server_carriers"):
				return "carrier_id\tactive\nXCOM42\tN\n", "", 0
			}
			return "", "unexpected sql: " + sql, 1
		case cmd == "nft list chain inet firewalld filter_IN_public_allow":
			if l.noChain {
				return "", "Error: No such file or directory", 1
			}
			return "chain filter_IN_public_allow {\n}\n", "", 0
		case cmd == "timeout 5 firewall-cmd --state":
			if !l.fwUp {
				return "", "", 124
			}
			return "running\n", "", 0
		case strings.Contains(cmd, "-rich-rule=") && l.richErr != "":
			return "", l.richErr, 11
		}
		return "", "", 0
	})
	v := viciProfileFor(t, srv.URL, sshProfile(t, addr, fp))
	l.w = OpenViciWriter(v, ViciSecrets{Web: "s3cret", SSH: "pw"})
	return l
}

// viciReply serves the contract's pages and success sentences.
func viciReply(key string) string {
	switch key {
	case "GET 341111111111":
		return page(form(hidden("ADD", "441111111111"), hidden("carrier_id", "XCOM42"), text("carrier_name", "XCOM42"),
			`<textarea name="account_entry">[xorcom42]</textarea><textarea name="dialplan_entry">exten => old</textarea>`,
			`<select name="protocol"><option selected>SIP</option><option>PJSIP</option><option>PJSIP_WIZ</option><option>IAX2</option></select>`,
			`<select name="active"><option value="Y">Y</option><option value="N" selected>N</option></select>`))
	case "GET 11":
		return page(form(hidden("ADD", "21"), text("park_ext", ""), text("campaign_id", ""), text("campaign_name", ""), text("campaign_description", ""),
			text("user_group", "---ALL---"), text("active", "N"), text("allow_closers", "N"), text("hopper_level", "5"), text("local_call_time", "24hours")))
	case "GET 42":
		return "CUSTOM CAMPAIGN STATUS DELETED: XCOM42 - SINAG"
	case "GET 65":
		return "CAMPAIGN LEAD RECYCLE DELETED: XCOM42 - SINAG"
	case "GET 31":
		return page(
			form(hidden("ADD", "41"), hidden("campaign_id", "XCOM42"), text("campaign_name", "XORCOM Patsy"), text("dial_prefix", "942"),
				text("omit_phone_code", "Y"), text("local_call_time", "9am-9pm"), text("dial_timeout", "25"), text("campaign_recording", "NEVER"),
				text("dial_method", "RATIO"), text("auto_dial_level", "1"), text("hopper_level", "1")),
			form(hidden("ADD", "41"), hidden("stage", "list_activation"), hidden("campaign_id", "XCOM42")))
	case "GET 31/25":
		return page(form(hidden("ADD", "25"), hidden("campaign_id", "XCOM42")),
			form(hidden("ADD", "45"), hidden("status", "SINAG"), hidden("campaign_id", "XCOM42"), text("attempt_delay", "1800"), text("attempt_maximum", "3"), hidden("active", "N")))
	case "GET 31111":
		return page(form(hidden("ADD", "41111"), hidden("DB", "0"), hidden("remote_agent_id", "7"), text("user_start", "94201"),
			text("number_of_lines", "1"), text("conf_exten", "8888428100"), text("status", "INACTIVE")))
	case "POST 241111111111":
		return "CARRIER ADDED"
	case "POST 441111111111":
		return "CARRIER MODIFIED: XCOM42"
	case "POST 21":
		return "CAMPAIGN ADDED: XCOM42 x:"
	case "POST 41":
		return "CAMPAIGN MODIFIED: XCOM42 x:"
	case "POST 22":
		return "CAMPAIGN STATUS ADDED: XCOM42 - SINAG"
	case "POST 25":
		return "CAMPAIGN LEAD RECYCLE ADDED: 1"
	case "POST 45":
		return "CAMPAIGN LEAD MODIFIED: 1"
	case "POST 21111":
		return "REMOTE AGENTS ADDED: 94201"
	case "POST 41111":
		return "REMOTE AGENTS MODIFIED"
	case "GET 61":
		return "CAMPAIGN DELETION COMPLETED"
	case "GET 61111":
		return "REMOTE AGENT DELETION COMPLETED: 7"
	case "GET 641111111111":
		return "CARRIER DELETION COMPLETED: XCOM42"
	}
	return "ok"
}

func (l *viciLab) run(t *testing.T, plan LinkPlan) []LinkStep {
	t.Helper()
	return RunLink(context.Background(), plan, func(ctx context.Context, s LinkStep) error {
		if s.Box != "vici" {
			return nil
		}
		return l.w.Step(ctx, plan, s)
	}, func(int) {})
}

func TestViciWriterCreatesInOrder(t *testing.T) {
	l := newViciLab(t)
	c := cfg42()
	c.NTP = true
	plan := mustPlan(t, viciEmpty(), pbxEmpty(), c)
	for _, s := range l.run(t, plan) {
		if s.Status != CbApplied {
			t.Fatalf("%s: %s %s", s.Kind, s.Status, s.Error)
		}
	}
	want := []string{
		"POST 241111111111", "GET 341111111111", "POST 441111111111", // carrier, then active=Y
		"GET 11", "POST 21", "GET 31", "POST 41", // campaign from the fetched add form, then F-04's values
		"POST 22",
		"POST 25", "GET 31/25", "POST 45",
		"api:add_list", "api:update_list",
		"api:add_user", "api:add_user", "api:add_user", // Lines = 3
		"POST 21111",
	}
	if strings.Join(l.log, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(l.log, "\n"), strings.Join(want, "\n"))
	}
	add := l.bodies["POST 241111111111"]
	if strings.Contains(add, "active=") || !strings.Contains(add, "server_ip=10.0.0.1") || !strings.Contains(add, "dialplan_entry="+url.QueryEscape(plan.Dialplan)) || !strings.Contains(add, "%0A") ||
		!strings.Contains(add, "protocol=PJSIP_WIZ") {
		t.Errorf("carrier add body: %s", add)
	}
	if !strings.Contains(l.bodies["POST 441111111111"], "active=Y") || !strings.Contains(l.bodies["POST 45"], "active=Y") {
		t.Errorf("carrier and recycle must be activated: %s | %s", l.bodies["POST 441111111111"], l.bodies["POST 45"])
	}
	for _, f := range []string{"dial_method=RATIO", "dial_prefix=942", "omit_phone_code=Y", "dial_timeout=25", "local_call_time=9am-9pm", "campaign_recording=NEVER"} {
		if !strings.Contains(l.bodies["POST 41"], f) {
			t.Errorf("campaign modify lacks %s: %s", f, l.bodies["POST 41"])
		}
	}
	if b := l.bodies["POST 21"]; !strings.Contains(b, "hopper_level=5") || !strings.Contains(b, "allow_closers=N") || !strings.Contains(b, "campaign_id=XCOM42") ||
		!strings.Contains(b, "active=Y") || !strings.HasSuffix(b, "SUBMIT=SUBMIT") {
		t.Errorf("campaign add must re-post the fetched form with only F-04's fields set: %s", b)
	}
	if b := l.bodies["POST 21111"]; strings.Contains(b, "groups") || !strings.Contains(b, "status=INACTIVE") || !strings.Contains(b, "user_start=94201") || !strings.Contains(b, "number_of_lines=3") || !strings.Contains(b, "conf_exten=8888428100") {
		t.Errorf("remote agent add: %s", b)
	}
	if b := l.bodies["POST 22"]; !strings.Contains(b, "status_id=SINAG") || !strings.Contains(b, "selectable=N") {
		t.Errorf("status add: %s", b)
	}
	seen := map[string]bool{}
	for _, q := range l.api {
		if q.Get("function") != "add_user" {
			continue
		}
		p := q.Get("agent_pass")
		if !regexp.MustCompile(`^[A-Za-z0-9]{16}$`).MatchString(p) || seen[p] || q.Get("agent_full_name") != "Remote agent XCOM42" {
			t.Errorf("add_user: %v", q)
		}
		seen[p] = true
	}
	if len(l.scripts) != 1 || !strings.Contains(l.scripts[0], `allow %s\n' 42 10.0.0.2`) {
		t.Errorf("the NTP step must run its script once: %v", l.scripts)
	}
}

func TestViciWriterModifyKeepsForm(t *testing.T) {
	l := newViciLab(t)
	vs, ps := installed42()
	c := cfg42()
	c.RingTime = 30
	plan := mustPlan(t, vs, ps, c)
	s := stepOf(plan, LkCampaign)
	if s.Action != ActChange {
		t.Fatalf("plan: %+v", s)
	}
	if err := l.w.Step(context.Background(), plan, s); err != nil {
		t.Fatal(err)
	}
	want := "ADD=41&campaign_id=XCOM42&campaign_name=XORCOM+Patsy&dial_prefix=942&omit_phone_code=Y&local_call_time=9am-9pm&dial_timeout=30&" +
		"campaign_recording=NEVER&dial_method=RATIO&auto_dial_level=1&hopper_level=1&SUBMIT=SUBMIT"
	if got := l.bodies["POST 41"]; got != want {
		t.Errorf("the whole form must be re-posted, only dial_timeout changed:\n%s\nwant:\n%s", got, want)
	}
}

// A modify of an existing campaign leaves auto_dial_level as the supervisor tuned it in the Vici web.
func TestViciWriterModifyKeepsDialLevel(t *testing.T) {
	l := newViciLab(t)
	l.reply["GET 31"] = strings.Replace(viciReply("GET 31"), `name="auto_dial_level" value="1"`, `name="auto_dial_level" value="5"`, 1)
	vs, ps := installed42()
	c := cfg42()
	c.RingTime = 30
	plan := mustPlan(t, vs, ps, c)
	if err := l.w.Step(context.Background(), plan, stepOf(plan, LkCampaign)); err != nil {
		t.Fatal(err)
	}
	if got := l.bodies["POST 41"]; !strings.Contains(got, "auto_dial_level=5") {
		t.Errorf("auto_dial_level must stay as served:\n%s", got)
	}
}

func TestViciWriterModifyGuard(t *testing.T) {
	l := newViciLab(t)
	l.campRow = func() string { // once the form is posted, hopper_level shows changed too
		if l.bodies["POST 41"] == "" {
			return campRowOK
		}
		return strings.Replace(campRowOK, "\t1\t25", "\t5\t30", 1)
	}
	vs, ps := installed42()
	c := cfg42()
	c.RingTime = 30
	plan := mustPlan(t, vs, ps, c)
	err := l.w.Step(context.Background(), plan, stepOf(plan, LkCampaign))
	if err == nil || !strings.Contains(err.Error(), "el ViciDial cambió campos que F-04 no pidió: hopper_level") || strings.Contains(err.Error(), "dial_timeout") {
		t.Fatalf("err = %v", err)
	}
}

// The Vici's own campaign form rewrites these columns on the first save after an add (lab, 2.14); not F-04's doing.
func TestViciWriterGuardIgnoresViciNormalizing(t *testing.T) {
	l := newViciLab(t)
	const head = "campaign_id\tdial_statuses\thopper_level\tdial_timeout\ttimer_action_seconds\tamd_callmenu\tamd_inbound_group\tdial_status_a\tinbound_no_agents_no_dial_container\tamd_status_map\n"
	l.campRow = func() string {
		if l.bodies["POST 41"] == "" {
			return head + "XCOM42\t NEW -\t1\t25\t-1\t\t\tNEW\t---DISABLED---\tDISABLED\n"
		}
		// 2.14-969a (ViciBox 13): the AMD status map's DISABLED option posts ""
		return head + "XCOM42\t NEW -\t1\t25\t1\t---NONE---\t---NONE---\t\t\t\n"
	}
	vs, ps := installed42()
	c := cfg42()
	c.RingTime = 30
	plan := mustPlan(t, vs, ps, c)
	if err := l.w.Step(context.Background(), plan, stepOf(plan, LkCampaign)); err != nil {
		t.Fatalf("err = %v", err)
	}
}

// Re-Aplicar over an installed carrier re-posts the fetched form with F-04's text and PJSIP_WIZ, whatever
// protocol the carrier had.
func TestViciWriterCarrierModifyIsPJSIP(t *testing.T) {
	l := newViciLab(t)
	vs, ps := installed42()
	c := cfg42()
	c.RingTime = 30
	plan := mustPlan(t, vs, ps, c)
	if err := l.w.Step(context.Background(), plan, stepOf(plan, LkCarrier)); err != nil {
		t.Fatalf("err = %v", err)
	}
	b := l.bodies["POST 441111111111"]
	for _, f := range []string{"protocol=PJSIP_WIZ", "account_entry=" + url.QueryEscape(plan.Account), "dialplan_entry=" + url.QueryEscape(plan.Dialplan), "active=Y"} {
		if !strings.Contains(b, f) {
			t.Errorf("carrier modify lacks %s: %s", f, b)
		}
	}
	if strings.Contains(b, "protocol=SIP&") {
		t.Errorf("the old protocol was posted too: %s", b)
	}
}

// CompletePBX 5 keeps the firewall whitelist in firewalld with no description (lab, 2026-12-11): the Vici IP
// listed there reads back as installed (no "no quedó así"), and Quitar leaves it with a warning.
func TestFirewallWhitelistHostOnly(t *testing.T) {
	vs, ps := installed42()
	ps.Firewall = []XWhite{{Host: "10.0.0.1", Enabled: true}}
	c, ok := InstalledConfig(vs, ps, "42")
	if !ok || !c.Firewall {
		t.Fatalf("listed in firewalld reads as installed: ok %v firewall %v", ok, c.Firewall)
	}
	c.ViciID, c.PBXName, c.ViciName = "v1", "Patsy", "Vici"
	if s := stepOf(mustPlan(t, vs, ps, c), LkFirewall); s.Status != CbSkip {
		t.Errorf("an install read-back over a firewalld-only entry: %+v", s)
	}
	un, err := PlanUnlink(vs, ps, "42")
	if err != nil {
		t.Fatal(err)
	}
	if s := stepOf(un, LkFirewall); s.Kind != "" || !slices.Contains(un.Warnings, linkFirewallKept) {
		t.Errorf("Quitar keeps a row it cannot claim: step %+v warnings %v", s, un.Warnings)
	}
	ps.Firewall = []XWhite{{Host: "10.0.0.1", Description: ViciCarrierDesc, Enabled: true}}
	if un, _ := PlanUnlink(vs, ps, "42"); stepOf(un, LkFirewall).Kind == "" || slices.Contains(un.Warnings, linkFirewallKept) {
		t.Errorf("an F-04 row (older portals) is still removed: %+v", un.Warnings)
	}
}

// fwDirectScript reads every source of the ombu_white_list chain, whatever the attribute order or the source's form.
func TestFwDirectScript(t *testing.T) {
	sh, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash to run the script")
	}
	f := filepath.Join(t.TempDir(), "direct.xml")
	if err := os.WriteFile(f, []byte(`<?xml version="1.0" encoding="utf-8"?>
<direct>
  <rule priority="0" table="filter" ipv="ipv4" chain="INPUT_direct">-j ombu_white_list</rule>
  <rule priority="0" table="filter" ipv="ipv4" chain="ombu_white_list">-s '10.0.0.166' -j ACCEPT</rule>
  <rule ipv="ipv4" table="filter" chain="ombu_white_list" priority="0">-s '10.0.0.0/24' -j ACCEPT</rule>
  <rule priority="0" table="filter" ipv="ipv4" chain="ombu_white_list">-s 1.2.3.4 -j ACCEPT</rule>
  <rule priority="0" table="filter" ipv="ipv4" chain="ombu_white_list">-s 'pbx.example' -j ACCEPT</rule>
  <rule priority="1" table="filter" ipv="ipv4" chain="ombu_fail2ban">-s '9.9.9.9' -j DROP</rule>
</direct>
`), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(sh, "-c", strings.ReplaceAll(fwDirectScript, fwDirectFile, filepath.ToSlash(f))).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.ReplaceAll(string(out), "\r", ""), "host\n10.0.0.166\n10.0.0.0/24\n1.2.3.4\npbx.example\n"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

// The firewalld whitelist is guarded like a table: a host it loses on the save is named.
func TestPortalFirewalldGuard(t *testing.T) {
	ctx := context.Background()
	form := strings.Replace(fwForm, `value="otro">`, `value="otro"><input type="hidden" name="firewall_whitelist_id[]" value=""><input name="whitelist_host[]" value="10.0.0.8"><input name="whitelist_description[]" value="">`, 1)
	srv, calls := recPortalReplies(t, replyJSON(t, form, ""), replyJSON(t, "", "ok"))
	cp := sshPortal(t, srv, tablesPBX(t, func() string {
		if len(*calls) > 1 {
			return fwRules + fwServices + fwWhite + fwDirect + "10.0.0.7\n"
		}
		return fwRules + fwServices + fwWhite + fwDirect + "10.0.0.8\n"
	}))
	err := cp.setFirewall(ctx, "10.0.0.7", true, true)
	if err == nil || !strings.Contains(err.Error(), fwDirectTable+": se quitó") || !strings.Contains(err.Error(), "10.0.0.8") || strings.Contains(err.Error(), "10.0.0.7") {
		t.Fatalf("firewalld: %v", err)
	}
}

// admin.php strips ' \ and CR from dialplan_entry, and ; and CR from account_entry: F-04's text must not need them.
func TestCarrierTextSurvivesViciSanitizer(t *testing.T) {
	for i, c := range variants() {
		if d := CarrierDialplan(c); strings.ContainsAny(d, "'\\\r") {
			t.Errorf("variant %d dialplan has a character the Vici strips:\n%s", i, d)
		}
		if a := CarrierAccount(c); strings.ContainsAny(a, ";\r") {
			t.Errorf("variant %d account has a character the Vici strips:\n%s", i, a)
		}
	}
}

func TestViciWriterRefusal(t *testing.T) {
	l := newViciLab(t)
	l.refuse["POST 241111111111"] = "CARRIER NOT ADDED - there is already a carrier in the system with this ID"
	plan := mustPlan(t, viciEmpty(), pbxEmpty(), cfg42())
	out := l.run(t, plan)
	if out[0].Status != CbFailed || !strings.Contains(out[0].Error, "CARRIER NOT ADDED - there is already a carrier in the system with this ID") {
		t.Fatalf("first step: %+v", out[0])
	}
	for _, s := range out[1:] {
		if s.Status != CbNotRun {
			t.Errorf("%s ran after the refusal: %s", s.Kind, s.Status)
		}
	}
	if len(l.log) != 1 || len(l.api) != 0 {
		t.Errorf("nothing may run after the refusal: %v", l.log)
	}
}

func TestViciWriterRemoveSteps(t *testing.T) {
	l := newViciLab(t)
	vs, ps := installed42()
	plan, err := PlanUnlink(vs, ps, "42")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range l.run(t, plan) {
		if s.Status != CbApplied {
			t.Fatalf("%s: %s %s", s.Kind, s.Status, s.Error)
		}
	}
	got := strings.Join(l.log, " ")
	for _, w := range []string{"GET 51111", "GET 61111", "api:update_user", "api:update_list", "GET 65", "GET 42", "GET 51", "GET 61", "GET 541111111111", "GET 641111111111"} {
		if !strings.Contains(got+" ", w+" ") && !strings.Contains(got, w+" ") {
			t.Errorf("missing %s in %s", w, got)
		}
	}
	if strings.Contains(got+" ", "GET 611 ") || strings.Contains(got+" ", "GET 511 ") {
		t.Errorf("a list must never be deleted: %s", got)
	}
	if n := strings.Count(got, "api:update_user"); n != 3 {
		t.Errorf("delete users: %d", n)
	}
	for _, q := range l.api {
		if q.Get("function") == "update_list" && q.Get("active") != "N" {
			t.Errorf("quitar must deactivate the list: %v", q)
		}
	}
}

const (
	richAdd    = `timeout 30 firewall-cmd --zone=public --add-rich-rule='rule family="ipv4" source address="10.0.0.2" service name="ntp" accept'`
	richRemove = `timeout 30 firewall-cmd --zone=public --remove-rich-rule='rule family="ipv4" source address="10.0.0.2" service name="ntp" accept'`
)

func TestViciNTPInstallScript(t *testing.T) {
	l := newViciLab(t)
	warn, err := ViciNTPInstall(context.Background(), l.w.v, l.w.sec, "42", "10.0.0.2")
	if err != nil || warn != "" {
		t.Fatalf("%q %v", warn, err)
	}
	sc := l.scripts[0]
	for _, w := range []string{
		"f=/etc/chrony.d/f04-42.conf", "# Utilidades XORCOM F-04, sitio %s\\nallow %s\\n' 42 10.0.0.2", "systemctl restart chronyd",
		`bak="$x.bak-f04-42-$(date +%Y%m%d%H%M)"`, `cp -p "$x" "$bak"`,
		`grep -qxF -- '  <rule family="ipv4"><source address="10.0.0.2"/><service name="ntp"/><accept/></rule> <!-- utilidades-xorcom f04-42 -->'`,
		`-v t='<!-- utilidades-xorcom f04-42 -->' 'index($0, t) { next }`, "xmllint --noout", "python3 -c", "xml.dom.minidom", `cat "$bak" > "$x"`, "exit 1",
	} {
		if !strings.Contains(sc, w) {
			t.Errorf("script lacks %q:\n%s", w, sc)
		}
	}
	if strings.Contains(sc, `grep -qF -- '<!-- utilidades-xorcom f04-42 -->'`) {
		t.Errorf("a tagged line of the site is replaced, never a reason to skip:\n%s", sc)
	}
	if strings.Index(sc, "xmllint") > strings.Index(sc, `cat "$bak" > "$x"`) || !strings.Contains(sc, `<\/zone>`) {
		t.Errorf("validation must come before the restore branch:\n%s", sc)
	}
	// no reload of the shared firewall: the runtime gets the same rule; only fixed words and the IP reach a command line
	if got := strings.Join(l.cmds, "|"); got != "bash -s|timeout 5 firewall-cmd --state|"+richAdd {
		t.Errorf("commands: %s", got)
	}
	// a rule already in the runtime is no failure
	l.cmds, l.richErr = nil, "Error: ALREADY_ENABLED: rule family=ipv4"
	if warn, err := ViciNTPInstall(context.Background(), l.w.v, l.w.sec, "42", "10.0.0.2"); err != nil || warn != "" {
		t.Fatalf("already enabled: %q %v", warn, err)
	}
	l.richErr = "Error: INVALID_RULE"
	if _, err := ViciNTPInstall(context.Background(), l.w.v, l.w.sec, "42", "10.0.0.2"); err == nil || !strings.Contains(err.Error(), "INVALID_RULE") {
		t.Fatalf("any other refusal fails: %v", err)
	}
}

// The public.xml edit replaces a stale line of the site, leaves every other line alone and does nothing on a re-run.
func TestViciRuleEditReplacesStaleLine(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh to run the edit")
	}
	dir := t.TempDir()
	head := "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<zone>\n  <service name=\"ssh\"/>\n"
	hand := `  <rule family="ipv4"><source address="10.0.0.2"/><service name="ntp"/><accept/></rule>` + "\n"
	other := `  <rule family="ipv4"><source address="10.0.0.7"/><service name="ntp"/><accept/></rule> <!-- utilidades-xorcom f04-43 -->` + "\n"
	stale := `  <rule family="ipv4"><source address="10.0.0.9"/><service name="ntp"/><accept/></rule> <!-- utilidades-xorcom f04-42 -->` + "\n"
	fresh := `  <rule family="ipv4"><source address="10.0.0.2"/><service name="ntp"/><accept/></rule> <!-- utilidades-xorcom f04-42 -->` + "\n"
	f := filepath.Join(dir, "public.xml")
	if err := os.WriteFile(f, []byte(head+stale+hand+other+"</zone>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func() string {
		cmd := exec.Command(sh, "-s")
		cmd.Dir, cmd.Stdin = dir, strings.NewReader("x=public.xml\n"+viciRuleEdit("42", "10.0.0.2")+"\n")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		b, _ := os.ReadFile(f)
		return string(b)
	}
	want := head + hand + other + fresh + "</zone>\n"
	if got := run(); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := run(); got != want {
		t.Fatalf("a re-run must change nothing:\n%s", got)
	}
}

// A cleanly stopped firewalld has no nft table: nothing to open, and the step succeeds with a warning.
func TestViciNTPInstallNoFirewall(t *testing.T) {
	l := newViciLab(t)
	l.fwUp, l.noChain = false, true
	warn, err := ViciNTPInstall(context.Background(), l.w.v, l.w.sec, "42", "10.0.0.2")
	if err != nil || warn != "el ViciDial no tiene firewall activo: no hace falta abrir el puerto de hora" {
		t.Fatalf("%q %v", warn, err)
	}
	if len(l.scripts) != 1 {
		t.Errorf("no nft rule may be tried: %d scripts", len(l.scripts))
	}
}

func TestViciNTPInstallFirewalldDown(t *testing.T) {
	l := newViciLab(t)
	l.fwUp = false
	warn, err := ViciNTPInstall(context.Background(), l.w.v, l.w.sec, "42", "10.0.0.2")
	if err != nil || warn != "firewalld no responde: se agregó una regla nft temporal; se pierde al reiniciar" {
		t.Fatalf("%q %v", warn, err)
	}
	if got := strings.Join(l.cmds, "|"); got != "bash -s|timeout 5 firewall-cmd --state|nft list chain inet firewalld filter_IN_public_allow|bash -s" {
		t.Errorf("commands: %s", got)
	}
	// a re-run never adds a second rule for the site and IP; a rule of the site toward another IP is replaced
	nft := l.scripts[1]
	check := `if ! nft list chain inet firewalld filter_IN_public_allow 2>/dev/null | grep -F 'comment "f04-42"' | grep -qF 'ip saddr 10.0.0.2 '; then`
	add := `nft add rule inet firewalld filter_IN_public_allow ip saddr 10.0.0.2 udp dport 123 accept comment '"f04-42"' || exit 1`
	drop := `comment "f04-42" # handle \([0-9][0-9]*\)$/\1/p'); do nft delete rule inet firewalld filter_IN_public_allow handle $h; done`
	if i, j, k := strings.Index(nft, check), strings.Index(nft, drop), strings.Index(nft, add); i < 0 || j < i || k < j {
		t.Errorf("nft script:\n%s", nft)
	}
	for _, c := range l.cmds {
		if strings.Contains(c, "--reload") {
			t.Errorf("no reload: %s", c)
		}
	}
	if _, err := ViciNTPInstall(context.Background(), l.w.v, l.w.sec, "42", "10.0.0.2; rm"); err == nil {
		t.Error("a bad IP must never reach the shell")
	}
}

func TestViciNTPRemove(t *testing.T) {
	l := newViciLab(t)
	if warn, err := ViciNTPRemove(context.Background(), l.w.v, l.w.sec, "42", "10.0.0.2"); err != nil || warn != "" {
		t.Fatalf("%q %v", warn, err)
	}
	sc := l.scripts[0]
	for _, w := range []string{"rm -f /etc/chrony.d/f04-42.conf", "systemctl restart chronyd", "sed -i '/utilidades-xorcom f04-42 -->/d' \"$x\"", "xmllint --noout", `cat "$bak" > "$x"`} {
		if !strings.Contains(sc, w) {
			t.Errorf("script lacks %q:\n%s", w, sc)
		}
	}
	if got := strings.Join(l.cmds, "|"); got != "bash -s|timeout 5 firewall-cmd --state|"+richRemove {
		t.Errorf("commands: %s", got)
	}
	l.cmds, l.richErr = nil, "Error: NOT_ENABLED: rule family=ipv4"
	if warn, err := ViciNTPRemove(context.Background(), l.w.v, l.w.sec, "42", "10.0.0.2"); err != nil || warn != "" {
		t.Fatalf("a rule already gone from the runtime is no failure: %q %v", warn, err)
	}
	l.fwUp, l.cmds, l.scripts, l.richErr = false, nil, nil, ""
	warn, err := ViciNTPRemove(context.Background(), l.w.v, l.w.sec, "42", "10.0.0.2")
	if err != nil || !strings.Contains(warn, "firewalld no responde") || !strings.Contains(warn, "hasta que firewalld se reinicie") {
		t.Fatalf("firewalld down: %q %v", warn, err)
	}
	if len(l.scripts) != 2 || !strings.Contains(l.scripts[1], `comment "f04-42" # handle`) || !strings.Contains(l.scripts[1], "nft delete rule inet firewalld filter_IN_public_allow handle") {
		t.Errorf("the temporary nft rule must be deleted by its handle: %v", l.scripts)
	}
	for _, c := range l.cmds {
		if strings.Contains(c, "firewall-cmd --") && c != "timeout 5 firewall-cmd --state" {
			t.Errorf("firewalld is down: %s", c)
		}
	}
}

// An SSH failure while asking firewalld is an error, never "firewalld is down".
func TestFirewalldStateSSHFailure(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	w := &ViciWriter{v: viciProfileFor(t, "", sshProfile(t, addr, "SHA256:x")), sec: ViciSecrets{SSH: "pw"}}
	if up, err := w.firewalldUp(context.Background()); err == nil || up {
		t.Fatalf("up %v err %v", up, err)
	}
	if _, err := ViciNTPRemove(context.Background(), w.v, w.sec, "42", "10.0.0.2"); err == nil {
		t.Fatal("no SSH: no removal and no nft fallback")
	}
	l := newViciLab(t) // a firewall-cmd that answers "not running" is down
	l.fwUp = false
	if up, err := l.w.firewalldUp(context.Background()); err != nil || up {
		t.Fatalf("not running: up %v err %v", up, err)
	}
}

func TestViciWriterDialStatuses(t *testing.T) {
	vs, ps := installed42()
	c := cfg42()
	c.RingTime = 30
	plan := mustPlan(t, vs, ps, c)
	step := stepOf(plan, LkCampaign)
	row := func(st string) string {
		return "campaign_id\tdial_statuses\thopper_level\tdial_timeout\nXCOM42\t" + st + "\t1\t25\n"
	}

	// an extra status is removed, then the re-post that changes dial_statuses itself is caught by the guard
	l := newViciLab(t)
	l.campRow = func() string {
		switch {
		case l.bodies["POST 41"] != "":
			return row(" NEW OTRO -")
		case strings.Contains(strings.Join(l.log, " "), "GET 68"):
			return row(" NEW -")
		}
		return row(" NEW SINAG -")
	}
	err := l.w.Step(context.Background(), plan, step)
	if err == nil || !strings.Contains(err.Error(), viciGuardErr+"dial_statuses") {
		t.Fatalf("err = %v", err)
	}

	// ADD=68 that leaves the status there fails
	l = newViciLab(t)
	l.campRow = func() string { return row(" NEW SINAG -") }
	if err := l.w.Step(context.Background(), plan, step); err == nil || !strings.Contains(err.Error(), "SINAG") || l.bodies["POST 41"] != "" {
		t.Fatalf("err = %v, posts %v", err, l.bodies)
	}

	// NEW missing is added back on the campaign form with dial_status=NEW + submit=ADD
	l = newViciLab(t)
	l.campRow = func() string {
		if l.newAdded {
			return row(" NEW -")
		}
		return row(" -")
	}
	if err := l.w.Step(context.Background(), plan, step); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(l.log, " "); got != "GET 31 POST 41 GET 31 POST 41" || !l.newAdded {
		t.Errorf("log %s newAdded %v", got, l.newAdded)
	}

	// the NEW re-post runs under the same column guard: only dial_statuses may change
	l = newViciLab(t)
	l.campRow = func() string {
		if l.newAdded {
			return "campaign_id\tdial_statuses\thopper_level\tdial_timeout\nXCOM42\t NEW -\t5\t25\n"
		}
		return row(" -")
	}
	err = l.w.Step(context.Background(), plan, step)
	if err == nil || err.Error() != viciGuardErr+"hopper_level" {
		t.Fatalf("err = %v", err)
	}
	if got := strings.Join(l.log, " "); got != "GET 31 POST 41" {
		t.Errorf("nothing may run after the guard: %s", got)
	}
}

func TestViciWriterDeleteNeedsConfirmation(t *testing.T) {
	vs, ps := installed42()
	plan, err := PlanUnlink(vs, ps, "42")
	if err != nil {
		t.Fatal(err)
	}
	for key, kind := range map[string]string{"GET 42": LkCampStatus, "GET 65": LkRecycle} {
		l := newViciLab(t)
		l.reply[key] = "<p>nothing</p>"
		if err := l.w.Step(context.Background(), plan, stepOf(plan, kind)); err == nil || !strings.Contains(err.Error(), "no confirmó") {
			t.Errorf("%s: err = %v", kind, err)
		}
	}
}

func TestViciWriterListChangeMovesCampaign(t *testing.T) {
	l := newViciLab(t)
	vs, ps := installed42()
	vs.Lists[0].Campaign, vs.Lists[0].Active = "", false
	plan := mustPlan(t, vs, ps, cfg42())
	s := stepOf(plan, LkList)
	if s.Action != ActChange {
		t.Fatalf("plan: %+v", s)
	}
	if err := l.w.Step(context.Background(), plan, s); err != nil {
		t.Fatal(err)
	}
	if q := l.api[0]; q.Get("function") != "update_list" || q.Get("campaign_id") != "XCOM42" || q.Get("active") != "Y" {
		t.Errorf("update_list: %v", q)
	}
}

// ---- Task 8: Xorcom-side writes and the step runner ----

func replyJSON(t *testing.T, html, text string) string {
	b, err := json.Marshal(map[string]any{"state": "success", "html": html, "notification": map[string]string{"text": text}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const trunkAddForm = `<form id="trunks_form"><input type="radio" name="technology" value="sip" checked><input type="radio" name="technology" value="iax">` +
	`<input name="description" value=""><input name="profile_id" value="1"><select name="class_of_service_id"><option value="3" selected>x</option></select>` +
	`<input type="hidden" name="cos_id_current" value="3"><input name="ringtimer" value="120"><input name="music_group_id" value="1">` +
	`<select name="sip_codecs[]" multiple><option value="alaw" selected>a</option><option value="ulaw" selected>u</option></select>` +
	`<input name="overwrite_cid" value="no"><input name="did_header" value="default"><input name="dial_profile_id" value="2">` +
	`<input name="dtmfmode" value="auto"><input name="outgoing_username" value=""><input name="outgoing_host" value=""><input name="outgoing_port" value="">` +
	`<input name="outgoing_insecure" value=""><input type="checkbox" name="outgoing_trunk" checked><input type="checkbox" name="outgoing_qualify" value="yes" checked>` +
	`<input type="checkbox" name="incoming_trunk" value="1" checked><input type="checkbox" name="incoming_qualify" value="yes" checked>` +
	`<input type="checkbox" name="register_flag" value="yes" checked>` +
	`<input name="class" value="trunks"><input name="method" value="put"><input name="mode" value="add"></form>`

func TestPortalCreateViciTrunk(t *testing.T) {
	srv, calls := recPortalReplies(t, replyJSON(t, trunkAddForm, ""), replyJSON(t, "", "ok"))
	cp := openFake(t, srv)
	c := carrierCfg()
	c.ViciName = "42"
	if err := cp.createViciTrunk(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	wantFields(t, (*calls)[0], [][2]string{{"class", "trunks"}, {"method", "getContent"}, {"mode", "add"}, {"data", "0"}, {"baseurl", srv.URL}})
	// everything as served, F-04's fields set, one codec, no register_flag
	wantFields(t, lastCall(t, calls), [][2]string{{"technology", "sip"}, {"description", "ViciDIAL 42"}, {"profile_id", "1"},
		{"class_of_service_id", "10"}, {"cos_id_current", "3"}, {"ringtimer", "120"}, {"music_group_id", "1"},
		{"overwrite_cid", "no"}, {"did_header", "default"}, {"dial_profile_id", "2"}, {"dtmfmode", "rfc2833"},
		{"outgoing_username", "vicidial42"}, {"outgoing_host", "10.0.0.1"}, {"outgoing_port", "5060"}, {"outgoing_insecure", "port,invite"},
		{"outgoing_trunk", "on"}, {"outgoing_qualify", "yes"}, {"incoming_trunk", "1"}, {"incoming_qualify", "yes"},
		{"class", "trunks"}, {"method", "put"}, {"mode", "add"}, {"sip_codecs[]", "ulaw"}, {"baseurl", srv.URL}})
	srv, calls = recPortalReplies(t, replyJSON(t, "<form id=\"trunks_form\"><input name=\"x\"></form>", ""))
	if err := openFake(t, srv).createViciTrunk(context.Background(), c); err == nil || len(*calls) != 1 {
		t.Fatalf("an unexpected form is never saved: %v", err)
	}
	// every toggle the trunk needs must come checked: F-04 posts the served form as is
	for _, k := range []string{"outgoing_trunk", "outgoing_qualify", "incoming_trunk", "incoming_qualify"} {
		off := regexp.MustCompile(`(name="`+regexp.QuoteMeta(k)+`"[^>]*) checked>`).ReplaceAllString(trunkAddForm, "$1>")
		srv, calls = recPortalReplies(t, replyJSON(t, off, ""))
		err := openFake(t, srv).createViciTrunk(context.Background(), c)
		if err == nil || err.Error() != "la PBX sirvió la troncal con "+k+" apagado: no se creó nada" || len(*calls) != 1 {
			t.Errorf("%s off: %v, %d requests", k, err, len(*calls))
		}
	}
}

const rgAddForm = `<form id="ring_group_form"><input name="extension" value=""><input name="description" value="">` +
	`<select name="list[]" multiple><option value="47">x</option></select><select name="strategy"><option value="ringall" selected>r</option></select>` +
	`<input name="ringtime" value="30"><input name="music_group_id" value="2"><input name="ringback_sound_id" value="">` +
	`<input name="prefix" value=""><input name="mod_dest" value=""><input name="destination_index" value="">` +
	`<input name="class" value="ring_group"><input name="method" value="put"><input name="mode" value="add"></form>`

func TestPortalCreateViciRingGroup(t *testing.T) {
	srv, calls := recPortalReplies(t, replyJSON(t, rgAddForm, ""))
	cp := openFake(t, srv)
	c := carrierCfg()
	for _, moh := range []bool{false, true} {
		c.MoH, c.NoAnswer = moh, false
		if err := cp.createViciRingGroup(context.Background(), c, []string{"10", "11"}); err != nil {
			t.Fatal(err)
		}
		back := ""
		if moh {
			back = "1"
		}
		wantFields(t, (*calls)[len(*calls)-2], [][2]string{{"class", "ring_group"}, {"method", "getContent"}, {"mode", "add"}, {"data", "0"}, {"baseurl", srv.URL}})
		wantFields(t, lastCall(t, calls), [][2]string{{"extension", "8100"}, {"description", "ViciDIAL 42"}, {"strategy", "ringall"},
			{"ringtime", "25"}, {"music_group_id", "2"}, {"ringback_sound_id", back}, {"prefix", ""}, {"mod_dest", "24"}, {"destination_index", "1"},
			{"class", "ring_group"}, {"method", "put"}, {"mode", "add"}, {"list[]", "10"}, {"list[]", "11"}, {"baseurl", srv.URL}})
	}
}

func TestPortalEditViciObjects(t *testing.T) {
	rg := `<form id="ring_group_form"><input name="ring_group_id" value="1"><input name="extension" value="8100">` +
		`<select name="list[]" multiple><option value="10" selected>a</option></select><input name="ringtime" value="30">` +
		`<select name="ringback_sound_id"><option value="">x</option><option value="7" selected>y</option></select>` +
		`<input name="class" value="ring_group"><input name="method" value="put"><input name="mode" value="edit"></form>`
	srv, calls := recPortalReplies(t, replyJSON(t, rg, ""), replyJSON(t, "", "ok"))
	cp := openFake(t, srv)
	c := carrierCfg()
	c.MoH, c.NoAnswer = true, false
	if err := cp.editViciRingGroup(context.Background(), c, 1, []string{"10", "11"}); err != nil {
		t.Fatal(err)
	}
	wantFields(t, lastCall(t, calls), [][2]string{{"ring_group_id", "1"}, {"extension", "8100"}, {"ringtime", "25"}, {"ringback_sound_id", "7"},
		{"class", "ring_group"}, {"method", "put"}, {"mode", "edit"}, {"list[]", "10"}, {"list[]", "11"}, {"baseurl", srv.URL}})

	tr := `<form id="trunks_form"><input type="hidden" name="trunk_id" value="4"><input name="description" value="viejo">` +
		`<input name="class_of_service_id" value="1"><input name="outgoing_username" value="vicidial42"></form>`
	srv, calls = recPortalReplies(t, replyJSON(t, tr, ""), replyJSON(t, "", "ok"))
	cp = openFake(t, srv)
	c.ViciName = "42"
	if err := cp.editViciTrunk(context.Background(), c, 4); err != nil {
		t.Fatal(err)
	}
	wantFields(t, lastCall(t, calls), [][2]string{{"trunk_id", "4"}, {"description", "ViciDIAL 42"}, {"class_of_service_id", "10"},
		{"outgoing_username", "vicidial42"}, {"class", "trunks"}, {"method", "put"}, {"mode", "edit"}, {"baseurl", srv.URL}})
	// another trunk's form is never saved
	srv, calls = recPortalReplies(t, replyJSON(t, strings.Replace(tr, "vicidial42", "tigo", 1), ""))
	if err := openFake(t, srv).editViciTrunk(context.Background(), c, 4); err == nil || len(*calls) != 1 {
		t.Fatalf("a form of another peer: %v, %d requests", err, len(*calls))
	}
}

// objPBX answers the object snapshot: the table lookup, then the script with *rg and *members as the rows.
func objPBX(t *testing.T, rg, members *string, script *string) Profile {
	addr, fp := fakeSSH(t, func(cmd string, in []byte) (string, string, int) {
		if cmd == mysqlCmd {
			return "t\tpk\nombu_ring_group_members\tring_group_id,extension_id\n", "", 0
		}
		*script = string(in)
		return "@@f03 obj\n" + *rg + "@@f03 table ombu_ring_group_members\n" + *members, "", 0
	})
	return sshProfile(t, addr, fp)
}

func TestPortalEditRingGroupGuard(t *testing.T) {
	rg := "ring_group_id\textension\tringtime\tstrategy\n1\t8100\t30\tringall\n"
	members := "ring_group_id\textension_id\n1\t10\n"
	var script string
	cp := &PortalSession{p: objPBX(t, &rg, &members, &script), sec: Secrets{SSH: "pw"}}
	ctx := context.Background()
	allowed := []string{"ringtime", "extension", "ringback_sound_id", "table:ombu_ring_group_members"}
	err := cp.guardObject(ctx, "ombu_ring_groups", "ring_group_id", 1, "el grupo", "grupos", "el grupo 8100", allowed, func() error {
		rg = "ring_group_id\textension\tringtime\tstrategy\n1\t8100\t25\tringall\n"
		members = "ring_group_id\textension_id\n1\t10\n1\t11\n"
		return nil
	})
	if err != nil {
		t.Fatalf("ringtime and members are the intended fields: %v", err)
	}
	if !strings.Contains(script, "SELECT * FROM `ombu_ring_group_members` WHERE ring_group_id = 1;") || !strings.Contains(script, "FROM `ombu_ring_groups` WHERE ring_group_id = 1") {
		t.Fatalf("the object row and its tables come in one script: %s", script)
	}
	err = cp.guardObject(ctx, "ombu_ring_groups", "ring_group_id", 1, "el grupo", "grupos", "el grupo 8100", allowed, func() error {
		rg = "ring_group_id\textension\tringtime\tstrategy\n1\t8100\t25\tone_by_one\n"
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "la PBX cambió campos que F-04 no pidió: strategy") {
		t.Fatalf("a changed strategy must be named: %v", err)
	}
}

// tablesPBX answers the settings-table reads (SELECT * per table, sections included) with rows().
func tablesPBX(t *testing.T, rows func() string) Profile {
	addr, fp := fakeSSH(t, func(cmd string, in []byte) (string, string, int) { return rows(), "", 0 })
	return sshProfile(t, addr, fp)
}

// sshPortal is a portal session whose SSH reads go to p.
func sshPortal(t *testing.T, srv *httptest.Server, p Profile) *PortalSession {
	cp := openFake(t, srv)
	cp.p, cp.sec = p, Secrets{SSH: "pw"}
	return cp
}

const (
	intrForm = `<form id="intrusion_detection_form"><input name="enabled" value="1"><input name="maxretry" value="5"><input name="findtime" value="600">` +
		`<input name="bantime" value="3600"><input name="destemail" value="">` +
		`<input name="intrusion[0][host]" value="10.0.0.9"><input name="intrusion[0][whitelist_enabled]" value="1">` +
		`<input name="intrusion[{{row-count-placeholder}}][host]" value=""><input name="intrusion[{{row-count-placeholder}}][whitelist_enabled]" value="1">` +
		`<input name="class" value="intrusion_detection"><input name="method" value="put"><input name="mode" value="add"></form>`
	intrHead = sectionMark + "ombu_intrusion_whitelist\nintrusion_whitelist_id\thost\twhitelist_enabled\n"
	fwForm   = `<form id="firewall_form"><input type="checkbox" name="enabled" value="1" checked>` +
		`<input type="hidden" name="firewall_rule_id[]" value="1"><input name="rule_service[]" value="5"><input name="rule_destination[0]" value="">` +
		`<input type="hidden" name="firewall_service_id[]" value="5"><input name="service_name[]" value="MySQL">` +
		`<input type="hidden" name="firewall_whitelist_id[]" value="3"><input name="whitelist_host[]" value="10.0.0.5"><input name="whitelist_description[]" value="otro">` +
		`<input type="hidden" name="firewall_whitelist_id[]" value="4"><input name="whitelist_host[]" value="10.0.0.1"><input name="whitelist_description[]" value="Utilidades XORCOM F-04">` +
		`<input name="class" value="firewall"><input name="method" value="put"><input name="mode" value="add"></form>`
	fwRules    = sectionMark + "ombu_firewall_rules\nfirewall_rule_id\trule_service\trule_source\trule_action\n1\t5\t\taccept\n"
	fwServices = sectionMark + "ombu_firewall_services\nfirewall_service_id\tservice_name\tservice_protocol\tservice_port\n5\tMySQL\ttcp\t3306\n"
	fwWhite    = sectionMark + "ombu_firewall_whitelist\nfirewall_whitelist_id\thost\tdescription\n3\t10.0.0.5\totro\n4\t10.0.0.1\tUtilidades XORCOM F-04\n"
	fwDirect   = sectionMark + fwDirectTable + "\nhost\n"
)

func TestPortalWhitelists(t *testing.T) {
	ctx := context.Background()
	saved := replyJSON(t, "", "Configuration has been updated and activated.")
	// rows before the post, and after it (the portal renumbers the intrusion ids on every save)
	srv, calls := recPortalReplies(t, replyJSON(t, intrForm, ""), saved)
	db := func() string {
		if len(*calls) > 1 {
			return intrHead + "7\t10.0.0.9\t1\n8\t10.0.0.1\t1\n"
		}
		return intrHead + "1\t10.0.0.9\t1\n"
	}
	cp := sshPortal(t, srv, tablesPBX(t, func() string { return db() }))
	if err := cp.setIntrusion(ctx, "10.0.0.1", true); err != nil {
		t.Fatal(err)
	}
	wantFields(t, (*calls)[0], [][2]string{{"class", "intrusion_detection"}, {"method", "getContent"}, {"mode", "add"}, {"data", "0"}, {"baseurl", srv.URL}})
	wantFields(t, lastCall(t, calls), [][2]string{{"enabled", "1"}, {"maxretry", "5"}, {"findtime", "600"}, {"bantime", "3600"}, {"destemail", ""},
		{"intrusion[0][host]", "10.0.0.9"}, {"intrusion[0][whitelist_enabled]", "1"},
		{"class", "intrusion_detection"}, {"method", "put"}, {"mode", "add"}, {"intrusion[1][host]", "10.0.0.1"}, {"intrusion[1][whitelist_enabled]", "1"}, {"baseurl", srv.URL}})
	// already listed: nothing is saved; delete drops that host's rows only
	srv, calls = recPortalReplies(t, replyJSON(t, intrForm, ""), replyJSON(t, intrForm, ""), saved)
	db = func() string {
		if len(*calls) > 2 {
			return intrHead
		}
		return intrHead + "1\t10.0.0.9\t1\n"
	}
	cp = sshPortal(t, srv, tablesPBX(t, func() string { return db() }))
	if err := cp.setIntrusion(ctx, "10.0.0.9", true); err != nil || len(*calls) != 1 {
		t.Fatalf("an existing host is not added again: %v, %d requests", err, len(*calls))
	}
	if err := cp.setIntrusion(ctx, "10.0.0.9", false); err != nil {
		t.Fatal(err)
	}
	wantFields(t, lastCall(t, calls), [][2]string{{"enabled", "1"}, {"maxretry", "5"}, {"findtime", "600"}, {"bantime", "3600"}, {"destemail", ""},
		{"class", "intrusion_detection"}, {"method", "put"}, {"mode", "add"}, {"baseurl", srv.URL}})

	fwDB := func(rules, services, white string) func() string {
		return func() string { return fwRules + rules + fwServices + services + fwWhite + white + fwDirect }
	}
	srv, calls = recPortalReplies(t, replyJSON(t, fwForm, ""), replyJSON(t, "", "Configuration has been applied"))
	cp = sshPortal(t, srv, tablesPBX(t, func() string {
		if len(*calls) > 1 {
			return fwDB("", "", "9\t10.0.0.7\tUtilidades XORCOM F-04\n")()
		}
		return fwDB("", "", "")()
	}))
	if err := cp.setFirewall(ctx, "10.0.0.7", true, true); err != nil {
		t.Fatal(err)
	}
	wantFields(t, (*calls)[0], [][2]string{{"class", "firewall"}, {"method", "getContent"}, {"mode", "add"}, {"data", "0"}, {"baseurl", srv.URL}})
	wantFields(t, lastCall(t, calls), [][2]string{{"enabled", "1"},
		{"firewall_rule_id[]", "1"}, {"rule_service[]", "5"}, {"rule_destination[0]", ""}, {"firewall_service_id[]", "5"}, {"service_name[]", "MySQL"},
		{"firewall_whitelist_id[]", "3"}, {"whitelist_host[]", "10.0.0.5"}, {"whitelist_description[]", "otro"},
		{"firewall_whitelist_id[]", "4"}, {"whitelist_host[]", "10.0.0.1"}, {"whitelist_description[]", "Utilidades XORCOM F-04"},
		{"class", "firewall"}, {"method", "put"}, {"mode", "add"},
		{"firewall_whitelist_id[]", ""}, {"whitelist_host[]", "10.0.0.7"}, {"whitelist_description[]", "Utilidades XORCOM F-04"}, {"baseurl", srv.URL}})
	srv, calls = recPortalReplies(t, replyJSON(t, fwForm, ""), replyJSON(t, "", "Configuration has been applied"))
	cp = sshPortal(t, srv, tablesPBX(t, func() string {
		if len(*calls) > 1 {
			return strings.Replace(fwDB("", "", "")(), "4\t10.0.0.1\tUtilidades XORCOM F-04\n", "", 1)
		}
		return fwDB("", "", "")()
	}))
	if err := cp.setFirewall(ctx, "10.0.0.1", false, true); err != nil {
		t.Fatal(err)
	}
	wantFields(t, lastCall(t, calls), [][2]string{{"enabled", "1"},
		{"firewall_rule_id[]", "1"}, {"rule_service[]", "5"}, {"rule_destination[0]", ""}, {"firewall_service_id[]", "5"}, {"service_name[]", "MySQL"},
		{"firewall_whitelist_id[]", "3"}, {"whitelist_host[]", "10.0.0.5"}, {"whitelist_description[]", "otro"},
		{"class", "firewall"}, {"method", "put"}, {"mode", "add"}, {"baseurl", srv.URL}})
}

// The served form must hold every row (and setting) the PBX has: the post replaces them all, so nothing is
// posted when one is missing.
func TestPortalWhitelistsRefuseIncompleteForm(t *testing.T) {
	ctx := context.Background()
	const want = "la PBX no devolvió el formulario completo: no se guardó nada"
	for name, c := range map[string]struct{ form, rows string }{
		"intrusion row":      {intrForm, intrHead + "1\t10.0.0.9\t1\n2\t10.0.0.3\t1\n"},
		"intrusion disabled": {intrForm, intrHead + "1\t10.0.0.9\t0\n"},
		"intrusion setting":  {strings.Replace(intrForm, `<input name="bantime" value="3600">`, "", 1), intrHead + "1\t10.0.0.9\t1\n"},
	} {
		srv, calls := recPortalReplies(t, replyJSON(t, c.form, ""), replyJSON(t, "", "x"))
		err := sshPortal(t, srv, tablesPBX(t, func() string { return c.rows })).setIntrusion(ctx, "10.0.0.7", true)
		if err == nil || err.Error() != want || len(*calls) != 1 {
			t.Errorf("%s: %v, %d requests", name, err, len(*calls))
		}
	}
	for name, c := range map[string]struct {
		form, rows string
		on         bool
	}{
		"rule":      {fwForm, fwRules + "2\t5\t10.0.0.8\tdrop\n" + fwServices + fwWhite + fwDirect, false},
		"service":   {fwForm, fwRules + fwServices + "6\tSSH\ttcp\t22\n" + fwWhite + fwDirect, false},
		"whitelist": {fwForm, fwRules + fwServices + fwWhite + "5\t10.0.0.2\tx\n" + fwDirect, false},
		// CompletePBX 5 keeps the whitelist in firewalld only: a host there the form lacks would be deleted
		"firewalld": {fwForm, fwRules + fwServices + fwWhite + fwDirect + "10.0.0.2\n", false},
		"enabled":   {strings.Replace(fwForm, " checked>", ">", 1), fwRules + fwServices + fwWhite + fwDirect, true},
	} {
		srv, calls := recPortalReplies(t, replyJSON(t, c.form, ""), replyJSON(t, "", "x"))
		err := sshPortal(t, srv, tablesPBX(t, func() string { return c.rows })).setFirewall(ctx, "10.0.0.7", true, c.on)
		if err == nil || err.Error() != want || len(*calls) != 1 {
			t.Errorf("%s: %v, %d requests", name, err, len(*calls))
		}
	}
}

// Both saves are wrapped in a before/after read: anything besides F-04's own row is named.
func TestPortalWhitelistsGuard(t *testing.T) {
	ctx := context.Background()
	srv, calls := recPortalReplies(t, replyJSON(t, intrForm, ""), replyJSON(t, "", "ok"))
	cp := sshPortal(t, srv, tablesPBX(t, func() string {
		if len(*calls) > 1 {
			return intrHead + "7\t10.0.0.9\t0\n8\t10.0.0.1\t1\n"
		}
		return intrHead + "1\t10.0.0.9\t1\n"
	}))
	err := cp.setIntrusion(ctx, "10.0.0.1", true)
	if err == nil || !strings.Contains(err.Error(), "la PBX cambió campos que F-04 no pidió: ombu_intrusion_whitelist") ||
		!strings.Contains(err.Error(), `whitelist_enabled="0"`) || strings.Contains(err.Error(), "10.0.0.1") {
		t.Fatalf("intrusion: %v", err)
	}
	srv, calls = recPortalReplies(t, replyJSON(t, fwForm, ""), replyJSON(t, "", "ok"))
	cp = sshPortal(t, srv, tablesPBX(t, func() string {
		if len(*calls) > 1 {
			return strings.Replace(fwRules, "\taccept\n", "\tdrop\n", 1) + fwServices + fwWhite + "9\t10.0.0.7\tUtilidades XORCOM F-04\n" + fwDirect
		}
		return fwRules + fwServices + fwWhite + fwDirect
	}))
	err = cp.setFirewall(ctx, "10.0.0.7", true, true)
	if err == nil || !strings.Contains(err.Error(), "la PBX cambió campos que F-04 no pidió: ombu_firewall_rules") || !strings.Contains(err.Error(), "drop") {
		t.Fatalf("firewall: %v", err)
	}
}

func ntpPBX(t *testing.T, reply string, script *string) Profile {
	addr, fp := fakeSSH(t, func(cmd string, in []byte) (string, string, int) {
		*script = string(in)
		return reply, "", 0
	})
	return sshProfile(t, addr, fp)
}

func TestPBXNTPInstallScript(t *testing.T) {
	var script string
	p := ntpPBX(t, "STEP 0\n", &script)
	warn, err := PBXNTPInstall(context.Background(), p, Secrets{SSH: "pw"}, "10.0.0.1")
	if err != nil || warn != "" {
		t.Fatalf("warn %q err %v", warn, err)
	}
	for _, s := range []string{"/etc/chrony/conf.d/f04-vici.conf", pbxNTPText("10.0.0.1"), "date +%s", "/proc/uptime",
		"systemctl restart chrony", "chronyc waitsync 10 1 >/dev/null 2>&1 || echo NOSYNC", "core show channels count"} {
		if !strings.Contains(script, s) {
			t.Errorf("script lacks %q", s)
		}
	}
	// the reload sits behind the zero-calls test and the below -10 s test, nowhere else
	reload := strings.Index(script, "sip reload")
	if reload < 0 || reload < strings.Index(script, `"$calls" = 0`) || strings.Index(script, `"$calls" = 0`) < strings.Index(script, `-lt -10`) || strings.Count(script, "sip reload") != 1 {
		t.Errorf("sip reload must be guarded by step < -10 and 0 calls:\n%s", script)
	}
	if _, err := PBXNTPInstall(context.Background(), p, Secrets{SSH: "pw"}, "10.0.0.1; reboot"); err == nil {
		t.Error("an invalid IP must not reach a script")
	}
	if err := PBXNTPRemove(context.Background(), p, Secrets{SSH: "pw"}); err != nil || !strings.Contains(script, "rm -f /etc/chrony/conf.d/f04-vici.conf") {
		t.Errorf("remove: %v\n%s", err, script)
	}
}

func TestPBXNTPInstallWarnsWithCalls(t *testing.T) {
	const nosync = "chrony no confirmó la hora del ViciDial: el salto del reloj puede no estar medido; si el reloj retrocedió, ejecute «sip reload» a mano"
	var script string
	for reply, want := range map[string]string{
		"STEP -42\nBUSY\n":   "el reloj retrocedió 42 s y hay llamadas activas: ejecute «sip reload» cuando estén en 0",
		"STEP -42\nRELOAD\n": "",
		"STEP 3\n":           "",
		// chrony never confirmed the sync: the step may be unmeasured
		"NOSYNC\nSTEP 0\n":         nosync,
		"NOSYNC\nSTEP -42\nBUSY\n": "el reloj retrocedió 42 s y hay llamadas activas: ejecute «sip reload» cuando estén en 0; " + nosync,
	} {
		warn, err := PBXNTPInstall(context.Background(), ntpPBX(t, reply, &script), Secrets{SSH: "pw"}, "10.0.0.1")
		if err != nil || warn != want {
			t.Errorf("%q: warn %q err %v", reply, warn, err)
		}
	}
	if _, err := PBXNTPInstall(context.Background(), ntpPBX(t, "nada\n", &script), Secrets{SSH: "pw"}, "10.0.0.1"); err == nil {
		t.Error("an answer without the step must fail")
	}
}

func TestLinkStepRunnerRoutes(t *testing.T) {
	var script, ntp string
	ntp = "STEP -42\nBUSY\n"
	addr, fp := fakeSSH(t, func(cmd string, in []byte) (string, string, int) {
		switch {
		case strings.Contains(string(in), "chronyc waitsync"):
			script = string(in)
			return ntp, "", 0
		case strings.Contains(string(in), "FROM `ombu_firewall_whitelist`"):
			return fwRules + fwServices + sectionMark + "ombu_firewall_whitelist\nfirewall_whitelist_id\thost\tdescription\n3\t10.0.0.1\tUtilidades XORCOM F-04\n" + fwDirect, "", 0
		case strings.Contains(string(in), "FROM `ombu_intrusion_whitelist`"):
			return intrHead + "1\t10.0.0.1\tyes\n2\t10.0.0.9\tno\n", "", 0
		}
		return cannedLink(""), "", 0
	})
	p := sshProfile(t, addr, fp)
	srv, calls := recPortal(t, "success")
	cp := openFake(t, srv)
	vw := OpenViciWriter(ViciProfile{}, ViciSecrets{})
	c := carrierCfg()
	c.ViciName = "42"
	run := LinkStepRunner(p, Secrets{SSH: "pw"}, cp, vw, LinkPlan{Config: c})
	ctx := context.Background()

	if err := run(ctx, LinkStep{Kind: LkPBXNTP, Box: "pbx", Action: ActCreate}); err != nil || !strings.Contains(script, "chronyc waitsync") {
		t.Fatalf("a pbx NTP step runs the script: %v", err)
	}
	if len(vw.Warnings) != 1 || !strings.Contains(vw.Warnings[0], "retrocedió 42 s") {
		t.Fatalf("the NTP warning reaches the writer: %v", vw.Warnings)
	}
	if err := run(ctx, LinkStep{Kind: LkCarrier, Box: "vici", Action: ActCreate}); err == nil || !strings.Contains(err.Error(), "texto del carrier") {
		t.Fatalf("a vici step goes to the ViciWriter: %v", err)
	}
	if err := run(ctx, LinkStep{Kind: "otro"}); err == nil || !strings.Contains(err.Error(), "paso desconocido") {
		t.Fatalf("an unknown kind: %v", err)
	}
	nilVW := LinkStepRunner(p, Secrets{SSH: "pw"}, cp, nil, LinkPlan{Config: c})
	for _, k := range []string{LkCarrier, LkPBXNTP} {
		if err := nilVW(ctx, LinkStep{Kind: k, Action: ActCreate}); err == nil {
			t.Errorf("%s without a ViciWriter must fail, not crash", k)
		}
	}
	if err := LinkStepRunner(p, Secrets{SSH: "pw"}, nil, vw, LinkPlan{Config: c})(ctx, LinkStep{Kind: LkTrunk}); err == nil {
		t.Error("a portal step without a session must fail")
	}
	if len(*calls) != 0 {
		t.Fatalf("none of those touch the portal: %v", *calls)
	}

	// Quitar knows only the site: the host comes from the step, the ring group from its description
	only := LinkStepRunner(p, Secrets{SSH: "pw"}, cp, vw, LinkPlan{Config: LinkConfig{Site: "42"}})
	if err := only(ctx, LinkStep{Kind: LkTrunk, Box: "pbx", Action: ActRemove, Before: "hacia 10.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	wantFields(t, lastCall(t, calls), [][2]string{{"class", "trunks"}, {"method", "delete"}, {"mode", "delete"}, {"data", "4"}, {"baseurl", srv.URL}})
	if err := only(ctx, LinkStep{Kind: LkRingGroup, Box: "pbx", Action: ActRemove, Before: "8100"}); err != nil {
		t.Fatal(err)
	}
	wantFields(t, lastCall(t, calls), [][2]string{{"class", "ring_group"}, {"method", "delete"}, {"mode", "delete"}, {"data", "1"}, {"baseurl", srv.URL}})
	if err := only(ctx, LinkStep{Kind: LkTrunk, Box: "pbx", Action: ActRemove, Before: "hacia 10.0.0.77"}); err != nil || len(*calls) != 2 {
		t.Fatalf("a trunk of another host is not F-04's: %v, %d requests", err, len(*calls))
	}
	// whitelists: the form comes from the portal, the existing rows from the PBX state
	fw := `<form id="firewall_form"><input name="enabled" value="1"><input name="firewall_rule_id[]" value="1"><input name="firewall_service_id[]" value="5">` +
		`<input name="firewall_whitelist_id[]" value="3"><input name="whitelist_host[]" value="10.0.0.1"><input name="whitelist_description[]" value="Utilidades XORCOM F-04">` +
		`<input name="class" value="firewall"><input name="method" value="put"><input name="mode" value="add"></form>`
	srv2, calls2 := recPortalReplies(t, replyJSON(t, fw, ""))
	only2 := LinkStepRunner(p, Secrets{SSH: "pw"}, sshPortal(t, srv2, p), vw, LinkPlan{Config: LinkConfig{Site: "42"}})
	if err := only2(ctx, LinkStep{Kind: LkFirewall, Box: "pbx", Action: ActRemove, Before: "10.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	wantFields(t, lastCall(t, calls2), [][2]string{{"enabled", "1"}, {"firewall_rule_id[]", "1"}, {"firewall_service_id[]", "5"},
		{"class", "firewall"}, {"method", "put"}, {"mode", "add"}, {"baseurl", srv2.URL}})
	// the PBX has intrusion rows (10.0.0.1, 10.0.0.9) that the served form lacks: nothing is posted
	intr := `<form id="intrusion_detection_form"><input name="enabled" value="1"><input name="intrusion[0][host]" value="10.0.0.5"></form>`
	srv3, calls3 := recPortalReplies(t, replyJSON(t, intr, ""))
	only3 := LinkStepRunner(p, Secrets{SSH: "pw"}, sshPortal(t, srv3, p), vw, LinkPlan{Config: c})
	if err := only3(ctx, LinkStep{Kind: LkIntrusion, Box: "pbx", Action: ActCreate}); err == nil || len(*calls3) != 1 {
		t.Fatalf("an incomplete list is refused: %v, %d requests", err, len(*calls3))
	}
	c.Members = []string{"9999"}
	run = LinkStepRunner(p, Secrets{SSH: "pw"}, cp, vw, LinkPlan{Config: c})
	if err := run(ctx, LinkStep{Kind: LkRingGroup, Box: "pbx", Action: ActCreate}); err == nil || !strings.Contains(err.Error(), "9999") {
		t.Fatalf("a member that is no extension must stop the step: %v", err)
	}
}

func TestObjectGuardHidesSecrets(t *testing.T) {
	secret := "OLDSECRET"
	addr, fp := fakeSSH(t, func(cmd string, in []byte) (string, string, int) {
		if cmd == mysqlCmd {
			return "t\tpk\nombu_sip_trunks\ttrunk_id\n", "", 0
		}
		return "@@f03 obj\ntrunk_id\tdescription\n4\tx\n@@f03 table ombu_sip_trunks\ntrunk_id\toutgoing_secret\n4\t" + secret + "\n", "", 0
	})
	cp := &PortalSession{p: sshProfile(t, addr, fp), sec: Secrets{SSH: "pw"}}
	err := cp.guardObject(context.Background(), "ombu_trunks", "trunk_id", 4, "la troncal", "troncales", "la troncal x", []string{"description"}, func() error {
		secret = "NEWSECRET"
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "outgoing_secret") || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("the changed column is named, its value never: %v", err)
	}
}

func TestQueueSnapshotUnchanged(t *testing.T) {
	members := "queue_member_id\tqueue_id\tinterface\tpenalty\n1\t5\tSIP/2000\t0\n2\t5\tSIP/2001\t3\n"
	fail := false
	var script string
	snap, err := queueSnapshot(context.Background(), snapPBX(t, &members, &fail, &script), Secrets{SSH: "pw"}, 5)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"queue_id": "5", "extension": "7510", "strategy": "rrmemory", "param:joinempty": "no",
		"table:ombu_queue_departments#0": `department_id="3" queue_id="5"`,
		"table:ombu_queue_members#0":     `interface="SIP/2000" penalty="0" queue_id="5"`,
		"table:ombu_queue_members#1":     `interface="SIP/2001" penalty="3" queue_id="5"`}
	if !reflect.DeepEqual(snap, want) {
		t.Fatalf("the F-03 snapshot changed:\n got %v\nwant %v", snap, want)
	}
}
