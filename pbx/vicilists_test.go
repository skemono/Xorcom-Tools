package pbx

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestNormalizePhone(t *testing.T) {
	for _, s := range []string{"55551234", "5555-1234", "+502 5555 1234", "502-5555-1234", "(502) 5555.1234", "5.5551234E+07", " 55551234 "} {
		if got, ok := NormalizePhone(s); !ok || got != "55551234" {
			t.Errorf("%q -> %q %v, want 55551234", s, got, ok)
		}
	}
	for _, s := range []string{"", "5555123", "555512345", "18001234", "95551234", "502555512", "abc", "5.56E+07", "5.5E+07"} {
		if got, ok := NormalizePhone(s); ok {
			t.Errorf("%q must be rejected, got %q", s, got)
		}
	}
}

func TestCleanLeadName(t *testing.T) {
	if got := CleanLeadName("  Ana   María\t"); got != "Ana María" {
		t.Errorf("got %q", got)
	}
	if got := CleanLeadName("Ana\x00\x07Pérez​"); got != "AnaPérez" {
		t.Errorf("control chars must be dropped: %q", got)
	}
	if got := CleanLeadName(strings.Repeat("ñ", 40)); len([]rune(got)) != 30 {
		t.Errorf("40 runes must become 30, got %d", len([]rune(got)))
	}
}

func TestPlanLoadMessyCSV(t *testing.T) {
	// Windows-1252: "Teléfono" and "María" carry byte 0xE9 / 0xED.
	csv := "Nombre;Tel\xe9fono\r\n" + // 1
		"Mar\xeda;55551234\r\n" + // 2 valid
		"Luis;5555-1234\r\n" + // 3 repeat of line 2
		"Ana;+502 5551 0000\r\n" + // 4 valid
		"\r\n" + // 5 blank
		"Eva;(502) 5555.2222\r\n" + // 6 already in the list
		"Pepe;5555123\r\n" + // 7 invalid
		"Sol;5.5553333E+07\r\n" + // 8 valid
		"Sin telefono\r\n" // 9 no phone cell
	c, err := ParseLeadCSV([]byte(csv))
	if err != nil {
		t.Fatal(err)
	}
	if c.Encoding != "Windows-1252" || c.Separator != ";" || c.Header[1] != "Teléfono" || len(c.Rows) != 7 {
		t.Fatalf("parse: %+v", c)
	}
	if !reflect.DeepEqual(c.Lines, []int{2, 3, 4, 6, 7, 8, 9}) {
		t.Fatalf("lines must keep the file's numbers: %v", c.Lines)
	}
	p := PlanLoad(c, 1, 0, map[string]bool{"55552222": true})
	wantValid := []Lead{{2, "55551234", "María"}, {4, "55510000", "Ana"}, {8, "55553333", "Sol"}}
	if !reflect.DeepEqual(p.Valid, wantValid) {
		t.Errorf("valid: %+v", p.Valid)
	}
	if !reflect.DeepEqual(p.DupInFile, []int{3}) || !reflect.DeepEqual(p.InList, []int{6}) || !reflect.DeepEqual(p.Invalid, []int{7, 9}) {
		t.Errorf("dup %v inList %v invalid %v", p.DupInFile, p.InList, p.Invalid)
	}
	if p := PlanLoad(c, 1, -1, nil); p.Valid[0].Name != "" {
		t.Errorf("nameCol -1 means no name: %+v", p.Valid[0])
	}
}

func TestPlanLoadTooManyRows(t *testing.T) {
	var b strings.Builder
	b.WriteString("Tel\n")
	for i := 0; i < maxPinRows+1; i++ {
		fmt.Fprintf(&b, "%d\n", 55000000+i)
	}
	_, err := ParseLeadCSV([]byte(b.String()))
	if err == nil || !strings.Contains(err.Error(), fmt.Sprint(maxPinRows)) {
		t.Fatalf("want an error naming the limit, got %v", err)
	}
	if _, err := ParseLeadCSV([]byte("Tel\n55551234\n")); err != nil {
		t.Fatal(err)
	}
}

func TestLeadIDsByStatusRejectsBadStatus(t *testing.T) {
	calls := 0
	addr, fp := fakeSSH(t, func(string, []byte) (string, string, int) { calls++; return "lead_id\n1\n", "", 0 })
	p := sshProfile(t, addr, fp)
	v := ViciProfile{Host: p.Host, SSH: p.SSH}
	for _, st := range [][]string{{"XFER;--"}, {"NEW", "a b"}, {"TOOLONGST"}, {""}} {
		if _, err := LeadIDsByStatus(context.Background(), v, ViciSecrets{SSH: "pw"}, "42001", st); err == nil {
			t.Errorf("%q must be rejected", st)
		}
	}
	if _, err := LeadIDsByStatus(context.Background(), v, ViciSecrets{SSH: "pw"}, "42001'", nil); err == nil {
		t.Error("a list id that is not digits must be rejected")
	}
	if calls != 0 {
		t.Fatalf("nothing may reach SSH, got %d calls", calls)
	}
	var sql string
	addr, fp = fakeSSH(t, func(_ string, in []byte) (string, string, int) { sql = string(in); return "lead_id\n7\n9\n", "", 0 })
	p = sshProfile(t, addr, fp)
	v = ViciProfile{Host: p.Host, SSH: p.SSH}
	ids, err := LeadIDsByStatus(context.Background(), v, ViciSecrets{SSH: "pw"}, "42001", []string{"NA", "B"})
	if err != nil || !reflect.DeepEqual(ids, []int{7, 9}) || !strings.Contains(sql, "status IN ('NA','B')") || !strings.Contains(sql, "list_id = '42001'") {
		t.Fatalf("ids %v err %v sql %q", ids, err, sql)
	}
}

func TestReadListSummary(t *testing.T) {
	var script string
	addr, fp := fakeSSH(t, func(_ string, in []byte) (string, string, int) {
		script = string(in)
		return sectionMark + "statuses\nstatus\tn\nNEW\t5\nNA\t2\nSALE\t1\n" +
			sectionMark + "hopper\nn\n4\n" + sectionMark + "live\nn\n3\n" + sectionMark + "agent\nstatus\nACTIVE\n", "", 0
	})
	p := sshProfile(t, addr, fp)
	v := ViciProfile{Host: p.Host, SSH: p.SSH}
	s, err := ReadListSummary(context.Background(), v, ViciSecrets{SSH: "pw"}, "42")
	if err != nil {
		t.Fatal(err)
	}
	want := ListSummary{Site: "42", Campaign: "XCOM42", ListID: "42001", Total: 8, Hopper: 4, LiveCalls: 3, AgentActive: true,
		Statuses: []StatusCount{{"NEW", 5}, {"NA", 2}, {"SALE", 1}}}
	if !reflect.DeepEqual(s, want) {
		t.Fatalf("got %+v", s)
	}
	for _, f := range []string{"'XCOM42'", "'42001'", "'94201'"} {
		if !strings.Contains(script, f) {
			t.Errorf("script lacks %s", f)
		}
	}
	if _, err := ReadListSummary(context.Background(), v, ViciSecrets{SSH: "pw"}, "4;2"); err == nil {
		t.Error("a bad site must be rejected")
	}
}

func TestLeadIDsByStatusEmptyMeansAll(t *testing.T) {
	var sql string
	addr, fp := fakeSSH(t, func(_ string, in []byte) (string, string, int) { sql = string(in); return "lead_id\n7\n", "", 0 })
	p := sshProfile(t, addr, fp)
	v := ViciProfile{Host: p.Host, SSH: p.SSH}
	for _, st := range [][]string{nil, {}} {
		if ids, err := LeadIDsByStatus(context.Background(), v, ViciSecrets{SSH: "pw"}, "42001", st); err != nil || len(ids) != 1 || strings.Contains(sql, "status") {
			t.Errorf("%#v: ids %v err %v sql %q", st, ids, err, sql)
		}
	}
}

func TestListTargetSite(t *testing.T) {
	var sql string
	addr, fp := fakeSSH(t, func(_ string, in []byte) (string, string, int) {
		sql = string(in)
		return "carrier_id\tcarrier_name\tcarrier_description\thost\nf04x42\tXCOM42\tUtilidades XORCOM F-04\tremote_hosts=10.0.0.2\r\n", "", 0
	})
	p := sshProfile(t, addr, fp)
	v := ViciProfile{Host: p.Host, SSH: p.SSH}
	site, ok, err := LinkedSiteOf(context.Background(), v, ViciSecrets{SSH: "pw"}, "10.0.0.2")
	if err != nil || !ok || site != "42" {
		t.Fatalf("site %q ok %v err %v", site, ok, err)
	}
	if !strings.Contains(sql, "carrier_description = 'Utilidades XORCOM F-04'") || strings.Contains(sql, "vicidial_campaigns") {
		t.Errorf("one slim query on the F-04 carriers: %q", sql)
	}
	if _, ok, _ := LinkedSiteOf(context.Background(), v, ViciSecrets{SSH: "pw"}, "10.0.0.9"); ok {
		t.Error("another PBX's address is not linked")
	}
}

func TestViciStateFirewallTimeout(t *testing.T) {
	if !strings.Contains(viciStateScript(ViciAsk{}), `elif [ $rc -eq 124 ]; then echo "no responde"`) {
		t.Error("a firewall-cmd timeout (124) must answer no responde, not an error")
	}
	st, err := parseViciState(strings.Replace(cannedVici(""), "running\n", "no responde\n", 1), []string{"9425555", "7000"})
	if err != nil || st.FirewalldUp {
		t.Errorf("no responde reads as not up, without error: %v %v", err, st.FirewalldUp)
	}
}
