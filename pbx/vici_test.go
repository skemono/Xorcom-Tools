package pbx

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type viciReq struct {
	method, path, rawQuery, body string
	form                         url.Values
	user, pass                   string
	basic                        bool
}

// viciServer answers every request with reply(i) and records it.
func viciServer(t *testing.T, status int, reply func(i int, r viciReq) string) (*httptest.Server, *[]viciReq) {
	t.Helper()
	var got []viciReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		q := viciReq{method: r.Method, path: r.URL.Path, rawQuery: r.URL.RawQuery, body: string(b)}
		q.form, _ = url.ParseQuery(q.body)
		q.user, q.pass, q.basic = r.BasicAuth()
		got = append(got, q)
		w.WriteHeader(status)
		fmt.Fprint(w, reply(len(got)-1, q))
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func viciOK(s string) func(int, viciReq) string { return func(int, viciReq) string { return s } }

func TestViciAPICallPostsBody(t *testing.T) {
	srv, got := viciServer(t, 200, viciOK("VERSION: 2.14-917a|BUILD: 240101-1200|DATE: 2026-12-09"))
	v, err := NewViciAPI(srv.URL+"/vicidial", "api", "s3cret").Version(context.Background())
	if err != nil || v != "2.14-917a" {
		t.Fatalf("Version = %q, %v", v, err)
	}
	r := (*got)[0]
	if r.method != "POST" || r.path != "/vicidial/non_agent_api.php" || r.rawQuery != "" {
		t.Fatalf("request = %+v", r)
	}
	for k, want := range map[string]string{"source": "xorcomtools", "user": "api", "pass": "s3cret", "function": "version"} {
		if r.form.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, r.form.Get(k), want)
		}
	}
}

func TestViciAPIErrorHidesPassword(t *testing.T) {
	srv, _ := viciServer(t, 200, viciOK("ERROR: add_lead USER DOES NOT HAVE PERMISSION TO ADD LEADS TO THE SYSTEM - api|s3cret\n"))
	err := NewViciAPI(srv.URL+"/vicidial", "api", "s3cret").AddLead(context.Background(), "42001", "55551234", "Ana")
	if err == nil || strings.Contains(err.Error(), "s3cret") || !strings.Contains(err.Error(), "DOES NOT HAVE PERMISSION") {
		t.Fatalf("err = %v", err)
	}
}

func TestViciAPIHTTPStatus(t *testing.T) {
	srv, _ := viciServer(t, 500, viciOK("boom"))
	_, err := NewViciAPI(srv.URL+"/vicidial", "api", "s3cret").Version(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("err = %v", err)
	}
}

func TestViciAPIAddLead(t *testing.T) {
	srv, got := viciServer(t, 200, func(i int, _ viciReq) string {
		if i == 0 {
			return "SUCCESS: add_lead LEAD HAS BEEN ADDED - 55551234|42001|101"
		}
		return "ERROR: add_lead DUPLICATE PHONE NUMBER IN LIST - 55551234|42001"
	})
	a := NewViciAPI(srv.URL+"/vicidial", "api", "s3cret")
	if err := a.AddLead(context.Background(), "42001", "55551234", "Ana"); err != nil {
		t.Fatal(err)
	}
	f := (*got)[0].form
	for k, want := range map[string]string{"function": "add_lead", "phone_number": "55551234", "phone_code": "502", "list_id": "42001", "first_name": "Ana", "duplicate_check": "DUPLIST"} {
		if f.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, f.Get(k), want)
		}
	}
	if err := a.AddLead(context.Background(), "42001", "55551234", "Ana"); !errors.Is(err, ErrDuplicateLead) {
		t.Fatalf("err = %v, want ErrDuplicateLead", err)
	}
}

func TestViciAPIRemoteAgentAndUsers(t *testing.T) {
	srv, got := viciServer(t, 200, viciOK("SUCCESS: ok"))
	a := NewViciAPI(srv.URL+"/vicidial", "api", "s3cret")
	ctx := context.Background()
	if err := a.SetRemoteAgent(ctx, "94201", true); err != nil {
		t.Fatal(err)
	}
	if err := a.AddUser(ctx, "94201", "x", "Remote agent XCOM42"); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteUser(ctx, "94201"); err != nil {
		t.Fatal(err)
	}
	want := []map[string]string{
		{"function": "update_remote_agent", "agent_user": "94201", "status": "ACTIVE"},
		{"function": "add_user", "agent_user": "94201", "agent_pass": "x", "agent_user_level": "4", "agent_full_name": "Remote agent XCOM42", "agent_user_group": "ADMIN"},
		{"function": "update_user", "agent_user": "94201", "delete_user": "Y"},
	}
	for i, w := range want {
		for k, v := range w {
			if (*got)[i].form.Get(k) != v {
				t.Errorf("call %d %s = %q, want %q", i, k, (*got)[i].form.Get(k), v)
			}
		}
	}
	if err := a.SetRemoteAgent(ctx, "94201", false); err != nil || (*got)[3].form.Get("status") != "INACTIVE" {
		t.Errorf("inactive: %v %q", err, (*got)[3].form.Get("status"))
	}
}

func TestViciAPIHopper(t *testing.T) {
	srv, got := viciServer(t, 200, viciOK("hopper_order\tpriority\tlead_id\tlist_id\tphone_number\tphone_code\tstate\tstatus\tcount\n0\t0\t8\t42001\t55551234\t502\tGT\tNEW\t0\n1\t50\t9\t42001\t55555678\t502\tGT\tNEW\t0\n"))
	rows, err := NewViciAPI(srv.URL+"/vicidial", "api", "s3cret").Hopper(context.Background(), "XCOM42")
	if err != nil {
		t.Fatal(err)
	}
	want := []HopperRow{{Order: 1, LeadID: 8, Phone: "55551234", Status: "NEW", Priority: 0}, {Order: 2, LeadID: 9, Phone: "55555678", Status: "NEW", Priority: 50}}
	if len(rows) != 2 || rows[0] != want[0] || rows[1] != want[1] {
		t.Fatalf("rows = %+v", rows)
	}
	f := (*got)[0].form
	if f.Get("function") != "hopper_list" || f.Get("campaign_id") != "XCOM42" || f.Get("header") != "YES" || f.Get("stage") != "tab" {
		t.Fatalf("form = %v", f)
	}
}

func TestViciAPIResetLeads(t *testing.T) {
	srv, got := viciServer(t, 200, viciOK("SUCCESS: batch_update_lead LEADS HAVE BEEN UPDATED"))
	ids := make([]int, 2500)
	for i := range ids {
		ids[i] = i + 1
	}
	if err := NewViciAPI(srv.URL+"/vicidial", "api", "s3cret").ResetLeads(context.Background(), ids); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 3 {
		t.Fatalf("calls = %d, want 3", len(*got))
	}
	for i, r := range *got {
		n := len(strings.Split(r.form.Get("lead_ids"), ","))
		if n > 1000 || r.form.Get("function") != "batch_update_lead" || r.form.Get("status") != "NEW" || r.form.Get("reset_lead") != "Y" {
			t.Errorf("call %d: n=%d form=%v", i, n, r.form)
		}
	}
	if err := NewViciAPI(srv.URL+"/vicidial", "api", "s3cret").ResetLeads(context.Background(), nil); err != nil || len(*got) != 3 {
		t.Errorf("empty ids must not call: %v %d", err, len(*got))
	}
}

func TestViciWebBasicAuth(t *testing.T) {
	srv, got := viciServer(t, 200, viciOK("<html>ok</html>"))
	w := NewViciWeb(srv.URL+"/vicidial", "admin", "s3cret")
	if _, err := w.Get(context.Background(), [][2]string{{"ADD", "3111111111111"}}); err != nil {
		t.Fatal(err)
	}
	r := (*got)[0]
	if !r.basic || r.user != "admin" || r.pass != "s3cret" || r.path != "/vicidial/admin.php" || r.rawQuery != "ADD=3111111111111" {
		t.Fatalf("request = %+v", r)
	}
	bad, _ := viciServer(t, 401, viciOK("nope"))
	_, err := NewViciWeb(bad.URL+"/vicidial", "admin", "s3cret").Get(context.Background(), nil)
	if !errors.Is(err, ErrViciAuth) || !strings.Contains(err.Error(), "el ViciDial rechazó el usuario o la contraseña web") {
		t.Fatalf("err = %v", err)
	}
}

func TestViciWebPostOrderAndRefusal(t *testing.T) {
	srv, got := viciServer(t, 200, viciOK("<html><b>CARRIER NOT ADDED - Please go back and look at the data you entered</b></html>"))
	_, err := NewViciWeb(srv.URL+"/vicidial", "admin", "s3cret").Post(context.Background(), [][2]string{{"ADD", "211111111111"}, {"carrier_id", "XCOM42"}})
	if (*got)[0].body != "ADD=211111111111&carrier_id=XCOM42" || (*got)[0].method != "POST" {
		t.Fatalf("body = %q", (*got)[0].body)
	}
	if err == nil || !strings.Contains(err.Error(), "CARRIER NOT ADDED") || strings.ContainsAny(err.Error(), "<>") {
		t.Fatalf("err = %v", err)
	}
}

func TestViciWebErrorsHidePassword(t *testing.T) {
	srv, _ := viciServer(t, 200, viciOK("<b>CARRIER NOT ADDED - s3cret</b>"))
	w := NewViciWeb(srv.URL+"/vicidial", "admin", "s3cret")
	_, err := w.Post(context.Background(), [][2]string{{"ADD", "211111111111"}})
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("refusal err = %v", err)
	}
	bad, _ := viciServer(t, 500, viciOK("s3cret"))
	_, err = NewViciWeb(bad.URL+"/vicidial", "admin", "s3cret").Get(context.Background(), nil)
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("status err = %v", err)
	}
	// a transport error echoes the URL; the password is never in it (basic auth header), but guard anyway
	_, err = NewViciWeb("http://127.0.0.1:1/s3cret", "admin", "s3cret").Get(context.Background(), nil)
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("transport err = %v", err)
	}
}

func TestViciWebRefusalIsBounded(t *testing.T) {
	page := "<html><body><div>Menu Home Lists</div><b>CARRIER NOT ADDED - Please go back and look at the data you entered</b><br>" +
		"<a href=x>Back to carriers</a> <footer>VICIDIAL footer text 2026 all rights reserved and more trailing words here</footer></body></html>"
	srv, _ := viciServer(t, 200, viciOK(page))
	_, err := NewViciWeb(srv.URL+"/vicidial", "admin", "s3cret").Post(context.Background(), [][2]string{{"ADD", "211111111111"}})
	if err == nil || !strings.Contains(err.Error(), "CARRIER NOT ADDED - Please go back and look at the data you entered") ||
		strings.Contains(err.Error(), "footer") || strings.Contains(err.Error(), "Menu") || len(err.Error()) > 200 {
		t.Fatalf("err = %v", err)
	}
}

func TestViciWebHelpTextIsNotRefusal(t *testing.T) {
	srv, _ := viciServer(t, 200, viciOK("<html><p>If the lead was not added to the hopper, check the list.</p></html>"))
	if _, err := NewViciWeb(srv.URL+"/vicidial", "admin", "s3cret").Get(context.Background(), nil); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestViciWebPermissionRefusal(t *testing.T) {
	srv, _ := viciServer(t, 200, viciOK("<html><font>You do not have permission to view this page</font><div>footer</div></html>"))
	_, err := NewViciWeb(srv.URL+"/vicidial", "admin", "s3cret").Get(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), "do not have permission") || strings.Contains(err.Error(), "footer") {
		t.Fatalf("err = %v", err)
	}
}

func viciProfileFor(t *testing.T, base string, ssh Profile) ViciProfile {
	t.Helper()
	return ViciProfile{ID: "v1", Name: "Vici", Host: ssh.Host, Web: ViciWebConfig{BaseURL: base, User: "admin"}, SSH: ssh.SSH}
}

func TestStoreVicisRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.json")
	s, _ := OpenStore(path)
	pbx, _ := s.Put(Profile{Name: "P", Host: "10.0.0.2"})
	v, err := s.PutVici(ViciProfile{Name: " Vici ", Host: "10.0.0.1", Web: ViciWebConfig{User: "admin"}, SSH: SSHConfig{Enabled: true, User: "root"}})
	if err != nil || v.ID == "" || v.Name != "Vici" || v.SSH.Port != 22 {
		t.Fatalf("put: %+v %v", v, err)
	}
	s2, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := s2.GetVici(v.ID)
	if !ok || got != v || len(s2.Vicis()) != 1 {
		t.Fatalf("round trip: %+v %v", got, ok)
	}
	if raw, _ := os.ReadFile(path); !strings.Contains(string(raw), `"vicidials"`) {
		t.Fatalf("file lacks vicidials: %s", raw)
	}
	if ps := s2.Profiles(); len(ps) != 1 || ps[0].ID != pbx.ID {
		t.Fatalf("profiles touched: %+v", ps)
	}
}

func TestStoreDeleteViciLinked(t *testing.T) {
	s, _ := OpenStore(filepath.Join(t.TempDir(), "profiles.json"))
	v, _ := s.PutVici(ViciProfile{Name: "Vici", Host: "10.0.0.1"})
	p, _ := s.Put(Profile{Name: "P", Host: "10.0.0.2", Vici: v.ID})
	if err := s.DeleteVici(v.ID); err == nil || !strings.Contains(err.Error(), "está enlazado a la PBX") {
		t.Fatalf("linked delete must fail, got %v", err)
	}
	p.Vici = ""
	s.Put(p)
	if err := s.DeleteVici(v.ID); err != nil || len(s.Vicis()) != 0 {
		t.Fatalf("unlinked delete: %v", err)
	}
}

func TestValidateVici(t *testing.T) {
	ok := ViciProfile{Name: "V", Host: "10.0.0.1", Web: ViciWebConfig{User: "admin"}, SSH: SSHConfig{Enabled: true, Port: 22, User: "root"}}
	if err := ValidateVici(ok); err != nil {
		t.Fatalf("valid rejected: %v", err)
	}
	for want, mutate := range map[string]func(v *ViciProfile){
		"nombre":                          func(v *ViciProfile) { v.Name = " " },
		"sin http://":                     func(v *ViciProfile) { v.Host = "http://x" },
		"http://":                         func(v *ViciProfile) { v.Web.BaseURL = "ftp://x" },
		"usuario web":                     func(v *ViciProfile) { v.Web.User = "" },
		"SSH del ViciDial es obligatorio": func(v *ViciProfile) { v.SSH.Enabled = false },
		"IP de voz":                       func(v *ViciProfile) { v.VoiceIP = "300.1.1.1" },
	} {
		v := ok
		mutate(&v)
		if err := ValidateVici(v); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}

func TestViciWebBase(t *testing.T) {
	if got := (ViciProfile{Host: "10.0.0.1"}).WebBase(); got != "http://10.0.0.1/vicidial" {
		t.Errorf("default: %q", got)
	}
	if got := (ViciProfile{Web: ViciWebConfig{BaseURL: "http://h/vici/"}}).WebBase(); got != "http://h/vici" {
		t.Errorf("typed: %q", got)
	}
}

func TestViciCheck(t *testing.T) {
	addr, fp := fakeSSH(t, func(cmd string, in []byte) (string, string, int) {
		switch {
		case cmd == "uname -n":
			return "vicibox\n", "", 0
		case strings.HasSuffix(cmd, " asterisk") && string(in) == "SELECT 1;":
			return "1\n1\n", "", 0
		}
		return "", "unexpected " + cmd, 1
	})
	ssh := sshProfile(t, addr, fp)
	for _, adminStatus := range []int{200, 401} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "non_agent_api.php") {
				fmt.Fprint(w, "VERSION: 2.14-917a|BUILD: 1")
				return
			}
			w.WriteHeader(adminStatus)
			fmt.Fprint(w, "<html>ok</html>")
		}))
		res := ViciCheck(context.Background(), viciProfileFor(t, srv.URL, ssh), ViciSecrets{Web: "x", SSH: "pw"})
		srv.Close()
		if len(res) != 2 || res[0].Channel != "web" || res[1].Channel != "ssh" || !res[1].OK {
			t.Fatalf("results: %+v", res)
		}
		if adminStatus == 200 && (!res[0].OK || res[0].Message != "API 2.14-917a · admin.php aceptado") {
			t.Errorf("web ok: %+v", res[0])
		}
		if adminStatus == 401 && (res[0].OK || !strings.Contains(res[0].Message, "rechazó")) {
			t.Errorf("web 401: %+v", res[0])
		}
	}
}

func TestStoreLink(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.json")
	s, _ := OpenStore(path)
	p, _ := s.Put(Profile{Name: "P", Host: "10.0.0.2"})
	v, _ := s.PutVici(ViciProfile{Name: "V", Host: "10.0.0.1"})
	for _, c := range [][4]string{{"nope", v.ID, "10.0.0.2", "10.0.0.1"}, {p.ID, "nope", "10.0.0.2", "10.0.0.1"}, {p.ID, v.ID, "", "10.0.0.1"}, {p.ID, v.ID, "10.0.0.2", "abc"}} {
		if err := s.Link(c[0], c[1], c[2], c[3]); err == nil {
			t.Errorf("Link%v must fail", c)
		}
	}
	if gp, _ := s.Get(p.ID); gp != p {
		t.Fatalf("failed Link changed the PBX in memory: %+v", gp)
	}
	if gv, _ := s.GetVici(v.ID); gv != v {
		t.Fatalf("failed Link changed the Vici in memory: %+v", gv)
	}
	if err := s.Link(p.ID, v.ID, "10.0.0.2", "10.0.0.1"); err != nil {
		t.Fatal(err)
	}
	s2, _ := OpenStore(path)
	gp, _ := s2.Get(p.ID)
	gv, _ := s2.GetVici(v.ID)
	if gp.Vici != v.ID || gp.VoiceIP != "10.0.0.2" || gv.VoiceIP != "10.0.0.1" {
		t.Fatalf("link not persisted: %+v %+v", gp, gv)
	}
}

// cannedVici is what the Vici state script prints for a lab-like server.
func cannedVici(drop string) string {
	acct := strings.ReplaceAll(CarrierAccount(carrierCfg()), "\n", `\n`)
	dial := strings.ReplaceAll(CarrierDialplan(carrierCfg()), "\n", `\n`)
	secs := []struct{ name, body string }{
		{"server", "server_ip\n10.0.0.1\n"},
		{"carriers", "carrier_id\tcarrier_name\tcarrier_description\tactive\tdialplan_entry\thost\n" +
			"f04x42\tXorcom 42\tUtilidades XORCOM F-04\tY\t" + dial + "\tremote_hosts=10.0.0.2\n" +
			"other\tOtro\t\tN\t\t\n"},
		{"account", "carrier_id\taccount_entry\nf04x42\t" + acct + "\n"},
		{"campaigns", "campaign_id\tcampaign_name\tactive\tdial_prefix\tlocal_call_time\tcampaign_recording\tdial_statuses\tdial_method\tdial_timeout\tomit_phone_code\n" +
			"F04C42\tCamp 42\tY\t942\t9am-9pm\tNEVER\t NEW -\tRATIO\t25\tY\n"},
		{"lists", "list_id\tlist_name\tcampaign_id\tactive\tleads\n42001\tLista\tF04C42\tN\t7\n"},
		{"users", "user\tfull_name\n94201\tRemote agent XCOM42\n94202\tRemote agent XCOM42\n"},
		{"agents", "remote_agent_id\tuser_start\tconf_exten\tstatus\tcampaign_id\tnumber_of_lines\n3\t94201\t8600051\tACTIVE\tF04C42\t2\n"},
		{"campstatuses", "campaign_id\tstatus\tstatus_name\tselectable\nF04C42\tSINAG\tSin atender\tN\n"},
		{"recycles", "recycle_id\tcampaign_id\tstatus\tattempt_delay\tattempt_maximum\tactive\n9\tF04C42\tNA\t1800\t3\tY\n"},
		{"calltimes", "call_time_id\n24hours\n9am-9pm\n"},
		{"sounds", "hola.wav\nHola.gsm\nhola.gsm\nREADME\nadios.wav\n"},
		{"live", "campaign_id\tn\nF04C42\t2\n"},
		{"addrs", "2: eth0    inet 10.0.0.1/24 brd 10.0.0.255 scope global eth0\n3: eth1    inet 192.168.9.5/24 scope global eth1\n"},
		{"route", "10.0.0.2 dev eth0 src 10.0.0.1 uid 0\n    cache\n"},
		{"firewall", "running\n"},
		{"ntpfiles", "f04-42.conf\t" + base64.StdEncoding.EncodeToString([]byte("server 10.0.0.2\n")) + "\n"},
		{"ntprules", `  <rule family="ipv4"><source address="10.0.0.2"/><service name="ntp"/><accept/></rule> <!-- utilidades-xorcom f04-42 -->` + "\n" +
			`  <rule family="ipv4"><source address="10.0.0.5"/><service name="ntp"/><accept/></rule>` + "\n"}, // a hand-made rule is not F-04's
		{"probe 9425555", "[ Context 'default' created by 'pbx_config' ]\n  '_942X.' =>           1. AGI(agi://127.0.0.1:4577/call_log)\n                       2. Hangup()\n"},
		{"probe 7000", "There is no existence of '7000@default'\n"},
		{"peer", "\n      Aor:  <Aor..............................................>  <MaxContact>\n    Contact:  <Aor/ContactUri............................> <Hash....> <Status> <RTT(ms)..>\n" +
			"==========================================================================================\n\n      Aor:  xorcom42                                             0\n" +
			"    Contact:  xorcom42/sip:10.0.0.2                            2b7e8b0b3f Avail         1.857\n\n ParameterName : ParameterValue\n"},
		{"transports", "Transport:  <TransportId........>  <Type>  <cos>  <tos>  <BindAddress....................>\n" +
			"Transport:  transport-udp             udp      0     96  0.0.0.0:5060\nTransport:  transport-wss             wss      0      0  0.0.0.0:5060\n"},
	}
	var b strings.Builder
	for _, s := range secs {
		if s.name != drop {
			b.WriteString(sectionMark + s.name + "\n" + s.body)
		}
	}
	return b.String()
}

func TestParseViciState(t *testing.T) {
	st, err := parseViciState(cannedVici(""), []string{"9425555", "7000"})
	if err != nil {
		t.Fatal(err)
	}
	if st.ServerIP != "10.0.0.1" || !reflect.DeepEqual(st.Addrs, []string{"10.0.0.1", "192.168.9.5"}) || st.RouteSrc != "10.0.0.1" {
		t.Errorf("addresses: %+v", st)
	}
	if len(st.Carriers) != 2 || st.Carriers[0].Host != "10.0.0.2" || !st.Carriers[0].Active || st.Carriers[0].ID != "f04x42" ||
		st.Carriers[0].Account != CarrierAccount(carrierCfg()) || st.Carriers[0].Dialplan != CarrierDialplan(carrierCfg()) ||
		st.Carriers[1].Account != "" || st.Carriers[1].Active || st.Carriers[1].Host != "" {
		t.Errorf("carriers: %+v", st.Carriers)
	}
	if want := (ViciCampaign{ID: "F04C42", Name: "Camp 42", DialPrefix: "942", CallTime: "9am-9pm", Recording: "NEVER", DialStatuses: " NEW -",
		DialMethod: "RATIO", DialTimeout: 25, Active: true, OmitPhoneCode: true}); len(st.Campaigns) != 1 || st.Campaigns[0] != want {
		t.Errorf("campaigns: %+v", st.Campaigns)
	}
	if want := (ViciList{ID: "42001", Name: "Lista", Campaign: "F04C42", Leads: 7}); len(st.Lists) != 1 || st.Lists[0] != want {
		t.Errorf("lists: %+v", st.Lists)
	}
	if !reflect.DeepEqual(st.Users, []string{"94201", "94202"}) {
		t.Errorf("users: %v", st.Users)
	}
	if st.UserNames["94202"] != "Remote agent XCOM42" {
		t.Errorf("user names: %v", st.UserNames)
	}
	if want := (ViciRemoteAgent{ID: 3, UserStart: "94201", ConfExten: "8600051", Status: "ACTIVE", Campaign: "F04C42", Lines: 2}); len(st.Agents) != 1 || st.Agents[0] != want {
		t.Errorf("agents: %+v", st.Agents)
	}
	if want := (ViciCampStatus{Campaign: "F04C42", Status: "SINAG", Name: "Sin atender"}); len(st.CampStatuses) != 1 || st.CampStatuses[0] != want {
		t.Errorf("campaign statuses: %+v", st.CampStatuses)
	}
	if want := (ViciRecycle{ID: 9, Campaign: "F04C42", Status: "NA", Delay: 1800, Max: 3, Active: true}); len(st.Recycles) != 1 || st.Recycles[0] != want {
		t.Errorf("recycles: %+v", st.Recycles)
	}
	if !reflect.DeepEqual(st.CallTimes, []string{"24hours", "9am-9pm"}) || !reflect.DeepEqual(st.Sounds, []string{"Hola", "adios", "hola"}) {
		t.Errorf("call times %v sounds %v", st.CallTimes, st.Sounds)
	}
	if st.LiveCalls["F04C42"] != 2 || !st.FirewalldUp || st.NTPFiles["f04-42.conf"] != "server 10.0.0.2\n" || !reflect.DeepEqual(st.NTPRules, map[string]string{"42": "10.0.0.2"}) {
		t.Errorf("live %v fw %v ntp %v %v", st.LiveCalls, st.FirewalldUp, st.NTPFiles, st.NTPRules)
	}
	if !reflect.DeepEqual(st.Probes["9425555"], []string{"_942X."}) || len(st.Probes["7000"]) != 0 || len(st.Probes) != 2 {
		t.Errorf("probes: %v", st.Probes)
	}
	if st.Peer != "Avail" || st.PeerAddr != "10.0.0.2" || !st.PJSIP5060 {
		t.Errorf("peer %q %q, PJSIP on 5060 %v", st.Peer, st.PeerAddr, st.PJSIP5060)
	}
	// chan_sip on 5060 (ViciBox 12, or 13 set to chan_sip): PJSIP is elsewhere or absent
	for _, tr := range []string{"Transport:  transport-udp             udp      0     96  0.0.0.0:5061\n", "No objects found.\n", ""} {
		in := strings.Replace(cannedVici(""), "Transport:  transport-udp             udp      0     96  0.0.0.0:5060\n", tr, 1)
		if st, err := parseViciState(in, []string{"9425555", "7000"}); err != nil || st.PJSIP5060 {
			t.Errorf("transports %q: PJSIP on 5060 %v, %v", tr, st.PJSIP5060, err)
		}
	}
}

func TestReadViciStateOneSession(t *testing.T) {
	var cmds []string
	var script string
	addr, fp := fakeSSH(t, func(cmd string, in []byte) (string, string, int) {
		cmds, script = append(cmds, cmd), string(in)
		return cannedVici(""), "", 0
	})
	v := ViciProfile{Host: sshProfile(t, addr, fp).Host, SSH: sshProfile(t, addr, fp).SSH}
	st, err := ReadViciState(context.Background(), v, ViciSecrets{SSH: "pw"}, ViciAsk{Site: "42", PBXVoiceIP: "10.0.0.2", Probes: []string{"9425555", "7000"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(cmds) != 1 || cmds[0] != "bash -s" || st.ServerIP != "10.0.0.1" {
		t.Fatalf("one SSH session running the script from stdin, got %q", cmds)
	}
	for _, s := range []string{"ip route get 10.0.0.2", `dialplan show 9425555@default`, `dialplan show 7000@default`, `pjsip show aor xorcom42`, `pjsip show transports`,
		"timeout 5 firewall-cmd --state", "REGEXP_SUBSTR(account_entry, '(?m)^[[:blank:]]*(remote_hosts|match)[[:blank:]]*=.*$')", "<<'SQL'", "sounds_web_directory",
		"grep -F 'utilidades-xorcom f04-' /etc/firewalld/zones/public.xml"} {
		if !strings.Contains(script, s) {
			t.Errorf("script lacks %q", s)
		}
	}
	if strings.Contains(script, "SELECT *") || strings.Contains(script, "select *") {
		t.Error("never SELECT * on carrier tables")
	}
	// the only whole account_entry read is the F-04 carrier's
	rest := strings.ReplaceAll(script, "REGEXP_SUBSTR(account_entry", "")
	if strings.Count(rest, "account_entry") != 1 {
		t.Fatalf("exactly one whole account_entry read, got %d", strings.Count(rest, "account_entry"))
	}
	for _, line := range strings.Split(rest, "\n") {
		if strings.Contains(line, "account_entry") && !strings.Contains(line, "WHERE carrier_description = 'Utilidades XORCOM F-04'") {
			t.Errorf("account_entry read without the F-04 WHERE: %s", line)
		}
	}
}

func TestReadViciStateRejectsBadAsk(t *testing.T) {
	calls := 0
	addr, fp := fakeSSH(t, func(string, []byte) (string, string, int) { calls++; return cannedVici(""), "", 0 })
	v := ViciProfile{Host: sshProfile(t, addr, fp).Host, SSH: sshProfile(t, addr, fp).SSH}
	for _, ask := range []ViciAsk{{Site: "4x"}, {Site: "4"}, {PBXVoiceIP: "1.2.3"}, {Probes: []string{"12;rm"}}} {
		if _, err := ReadViciState(context.Background(), v, ViciSecrets{SSH: "pw"}, ask); err == nil {
			t.Errorf("%+v must be refused", ask)
		}
	}
	if calls != 0 {
		t.Errorf("a bad ask reached the SSH server %d times", calls)
	}
}

func TestParseViciStateErrors(t *testing.T) {
	for _, drop := range []string{"carriers", "server", "peer", "transports", "sounds", "probe 7000"} {
		if _, err := parseViciState(cannedVici(drop), []string{"9425555", "7000"}); err == nil {
			t.Errorf("missing %q must be an error", drop)
		}
	}
	two := strings.Replace(cannedVici(""), "10.0.0.1\n"+sectionMark+"carriers", "10.0.0.1\n10.0.0.9\n"+sectionMark+"carriers", 1)
	if _, err := parseViciState(two, []string{"9425555", "7000"}); err == nil || !strings.Contains(err.Error(), "varios servidores") {
		t.Errorf("two servers: %v", err)
	}
	bad := strings.Replace(cannedVici(""), sectionMark+"users\n", sectionMark+"error users\n", 1)
	if _, err := parseViciState(bad, nil); err == nil {
		t.Error("an error mark must fail")
	}
}

func TestViciStateFailsLoudly(t *testing.T) {
	for _, name := range []string{"sounds", "firewall", "addrs"} {
		bad := strings.Replace(cannedVici(""), sectionMark+name+"\n", sectionMark+"error "+name+"\n", 1)
		if _, err := parseViciState(bad, []string{"9425555", "7000"}); err == nil {
			t.Errorf("%s: an error mark must fail the read", name)
		}
	}
	addr, fp := fakeSSH(t, func(string, []byte) (string, string, int) {
		return strings.Replace(cannedVici(""), sectionMark+"sounds\n", sectionMark+"error sounds\n", 1), "", 0
	})
	v := ViciProfile{Host: sshProfile(t, addr, fp).Host, SSH: sshProfile(t, addr, fp).SSH}
	_, err := ReadViciState(context.Background(), v, ViciSecrets{SSH: "pw"}, ViciAsk{Probes: []string{"9425555", "7000"}})
	if err == nil {
		t.Error("a missing sounds directory must fail ReadViciState")
	}
	s := viciStateScript(ViciAsk{})
	for _, w := range []string{"error sounds'", "error firewall'", "error addrs'", `[ "$o" = "not running" ]`} {
		if !strings.Contains(s, w) {
			t.Errorf("script lacks %q", w)
		}
	}
	// CRLF in a foreign account_entry and sound names with spaces
	crlf := strings.Replace(cannedVici(""), "\tremote_hosts=10.0.0.2\n", "\tremote_hosts=10.0.0.2\r\n", 1)
	crlf = strings.Replace(crlf, "hola.wav\n", "mi saludo.wav\n", 1)
	st, err := parseViciState(crlf, []string{"9425555", "7000"})
	if err != nil || st.Carriers[0].Host != "10.0.0.2" || !reflect.DeepEqual(st.Sounds, []string{"Hola", "adios", "hola", "mi saludo"}) {
		t.Errorf("crlf/space: %v %+v %v", err, st.Carriers[0], st.Sounds)
	}
}

// A box without firewall-cmd (exit 127) answers "not running", not an error. The branch itself was run by
// hand with an empty PATH (bash -c): it prints "not running".
func TestViciFirewallToolMissing(t *testing.T) {
	s := viciStateScript(ViciAsk{})
	if !strings.Contains(s, `if [ $rc -eq 127 ]; then echo "not running"; elif`) {
		t.Error("exit 127 must read as not running")
	}
}

func TestViciAPIHopperEmpty(t *testing.T) {
	srv, _ := viciServer(t, 200, viciOK("ERROR: hopper_list THERE ARE NO LEADS IN THE HOPPER FOR THIS CAMPAIGN: api|XCOM42"))
	rows, err := NewViciAPI(srv.URL+"/vicidial", "api", "s3cret").Hopper(context.Background(), "XCOM42")
	if err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("rows = %#v, err = %v", rows, err)
	}
}

func TestViciAPIAddUserHidesAgentPassword(t *testing.T) {
	srv, _ := viciServer(t, 200, viciOK("ERROR: add_user USER ALREADY EXISTS: |api|94201|Zq9xpass"))
	err := NewViciAPI(srv.URL+"/vicidial", "api", "s3cret").AddUser(context.Background(), "94201", "Zq9xpass", "Remote agent XCOM42")
	if err == nil || strings.Contains(err.Error(), "Zq9xpass") || !strings.Contains(err.Error(), "ALREADY EXISTS") {
		t.Fatalf("err = %v", err)
	}
}

func TestViciAPIRemoteAgentAlreadyInStatus(t *testing.T) {
	srv, _ := viciServer(t, 200, viciOK("NOTICE: update_remote_agent REMOTE AGENT IS ALREADY ACTIVE: |api|94201\nERROR: update_remote_agent NO UPDATES DEFINED: |api|"))
	if err := NewViciAPI(srv.URL+"/vicidial", "api", "s3cret").SetRemoteAgent(context.Background(), "94201", true); err != nil {
		t.Fatalf("err = %v", err)
	}
	srv2, _ := viciServer(t, 200, viciOK("ERROR: update_remote_agent REMOTE AGENT DOES NOT EXIST: |api|"))
	if err := NewViciAPI(srv2.URL+"/vicidial", "api", "s3cret").SetRemoteAgent(context.Background(), "94201", true); err == nil {
		t.Fatal("a real error must stay an error")
	}
}

func TestViciAPIListParams(t *testing.T) {
	srv, got := viciServer(t, 200, viciOK("SUCCESS: ok"))
	a := NewViciAPI(srv.URL+"/vicidial", "api", "s3cret")
	ctx := context.Background()
	_ = a.AddList(ctx, "42001", "Lista XCOM42", "XCOM42")
	_ = a.SetListActive(ctx, "42001", true)
	_ = a.SetListActive(ctx, "42001", false)
	want := []map[string]string{
		{"function": "add_list", "list_id": "42001", "list_name": "Lista XCOM42", "campaign_id": "XCOM42", "active": "N"},
		{"function": "update_list", "list_id": "42001", "active": "Y"},
		{"function": "update_list", "list_id": "42001", "active": "N"},
	}
	for i, w := range want {
		for k, v := range w {
			if (*got)[i].form.Get(k) != v {
				t.Errorf("call %d %s = %q, want %q", i, k, (*got)[i].form.Get(k), v)
			}
		}
	}
}

func TestStoreUnlink(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.json")
	s, _ := OpenStore(path)
	p, _ := s.Put(Profile{Name: "P", Host: "10.0.0.2"})
	v, _ := s.PutVici(ViciProfile{Name: "V", Host: "10.0.0.1"})
	if err := s.Unlink("nope"); err == nil {
		t.Error("Unlink of a missing PBX must fail")
	}
	if err := s.Link(p.ID, v.ID, "10.0.0.2", "10.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Unlink(p.ID); err != nil {
		t.Fatal(err)
	}
	s2, _ := OpenStore(path)
	gp, _ := s2.Get(p.ID)
	if gp.Vici != "" || gp.VoiceIP != "10.0.0.2" {
		t.Fatalf("Unlink must clear the link and keep the voice IP: %+v", gp)
	}
	if err := s2.DeleteVici(v.ID); err != nil {
		t.Errorf("an unlinked Vici can be deleted: %v", err)
	}
}

func TestTracedSite(t *testing.T) {
	vs := ViciState{ServerIP: "10.0.0.1"}
	if _, ok := TracedSite(vs, LinkPBXState{}); ok {
		t.Error("nothing traced")
	}
	ps := LinkPBXState{Trunks: []XTrunk{{Peer: "vicidial42", Host: "10.0.0.9"}}}
	if _, ok := TracedSite(vs, ps); ok {
		t.Error("a trunk toward another host is not F-04's")
	}
	ps.Trunks[0].Host = "10.0.0.1"
	if s, ok := TracedSite(vs, ps); !ok || s != "42" {
		t.Errorf("trunk trace: %q %v", s, ok)
	}
	ps = LinkPBXState{RingGroups: []XRingGroup{{Description: "ViciDIAL 57"}}}
	if s, ok := TracedSite(vs, ps); !ok || s != "57" {
		t.Errorf("ring group trace: %q %v", s, ok)
	}
}

func TestViciRights(t *testing.T) {
	for _, u := range []string{"", "a", "x'; DROP", "with space", strings.Repeat("a", 21)} {
		_, err := ReadViciUserRights(context.Background(), ViciProfile{Web: ViciWebConfig{User: u}}, ViciSecrets{})
		if err == nil || !strings.Contains(err.Error(), "no es válido") {
			t.Errorf("user %q must be refused before any SSH: %v", u, err)
		}
	}
	if q := viciRightsSQL("admin"); strings.Contains(q, "pass") || !strings.Contains(q, "user = 'admin'") {
		t.Errorf("rights SQL: %s", q)
	}
	for _, c := range []string{"modify_campaigns", "delete_campaigns", "delete_lists", "delete_remote_agents", "ast_admin_access", "modify_carriers", "modify_dial_prefix"} {
		if !strings.Contains(viciRightsSQL("admin"), c) {
			t.Errorf("rights SQL lacks %s", c)
		}
	}
}

// The far end of a carrier is its PJSIP identify: remote_hosts (PJSIP_WIZ) or match (plain PJSIP), written the way
// ViciDial's own examples write them. A hand-made one aimed at the PBX must read as aimed at it.
func TestCarrierHost(t *testing.T) {
	for in, want := range map[string]string{
		"remote_hosts=10.0.0.2":                   "10.0.0.2",
		"remote_hosts=10.0.0.2\r":                 "10.0.0.2",
		"remote_hosts = 10.0.0.2:5060":            "10.0.0.2",
		"  remote_hosts = 10.0.0.2:5060,10.0.0.3": "10.0.0.2",
		"match = 10.0.0.2":                        "10.0.0.2",
		"match=10.0.0.2/32":                       "10.0.0.2",
		"":                                        "",
	} {
		if got := carrierHost(in); got != want {
			t.Errorf("carrierHost(%q) = %q, want %q", in, got, want)
		}
	}
}
