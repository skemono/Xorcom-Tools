package pbx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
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
	srv, got := viciServer(t, 200, viciOK("hopper_id\tlead_id\tphone_number\tstatus\tpriority\n1\t8\t55551234\tNEW\t0\n2\t9\t55555678\tNEW\t50\n"))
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
