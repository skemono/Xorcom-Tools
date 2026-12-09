package pbx

import (
	"context"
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
		{"trunks", "id\tdescription\ttechnology\tcos\thost\n4\tViciDIAL 42\tsip\t10\t10.0.0.1\n5\tTigo\tsip\t1\tsip.example.test\n"},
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
	if want := (XTrunk{ID: 4, CosID: 10, Description: "ViciDIAL 42", Tech: "sip", Host: "10.0.0.1"}); len(st.Trunks) != 2 || st.Trunks[0] != want {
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
