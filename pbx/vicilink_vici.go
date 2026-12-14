package pbx

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// ViciWriter runs the Vici-side steps of a LinkPlan: admin.php forms for carrier, campaign, status, recycle
// rule and remote agent; the API for lists and users; SSH for the NTP files.
type ViciWriter struct {
	web *ViciWeb
	api *ViciAPI
	v   ViciProfile
	sec ViciSecrets
	// Warnings collects non-fatal notes of the steps run (the caller shows them with the result).
	Warnings []string
}

func OpenViciWriter(v ViciProfile, sec ViciSecrets) *ViciWriter {
	return &ViciWriter{web: NewViciWeb(v.WebBase(), v.Web.User, sec.Web), api: NewViciAPI(v.WebBase(), v.Web.User, sec.Web), v: v, sec: sec}
}

type kv = [2]string

const (
	statusSINAG     = "SINAG"
	statusSINAGName = "Sin agente"
	viciGuardErr    = "el ViciDial cambió campos que F-04 no pidió: "
)

// guardIgnore are columns the ViciDial itself stamps on every modify, plus the ones its campaign form writes back
// changed even when nobody edits them (lab, 2.14: timer_action_seconds loses its minus sign, the AMD menus become
// ---NONE---, the legacy dial_status_a..e and the no-agents container go blank; 2.14-969a: amd_status_map's
// DISABLED becomes "").
var guardIgnore = map[string]bool{"campaign_changedate": true, "campaign_stats_refresh": true, "campaign_logindate": true, "campaign_calldate": true,
	"timer_action_seconds": true, "amd_callmenu": true, "amd_inbound_group": true, "inbound_no_agents_no_dial_container": true,
	"dial_status_a": true, "dial_status_b": true, "dial_status_c": true, "dial_status_d": true, "dial_status_e": true, "amd_status_map": true}

// Step runs one Box == "vici" step.
func (w *ViciWriter) Step(ctx context.Context, plan LinkPlan, s LinkStep) error {
	c := plan.Config
	if !reSite.MatchString(c.Site) {
		return errors.New("el código de sitio debe ser de dos dígitos, del 10 al 99")
	}
	site, camp := c.Site, campID(c.Site)
	rm, act := s.Action == ActRemove, s.Action
	switch s.Kind {
	case LkCarrier:
		switch {
		case rm:
			return w.deleteAt(ctx, [][2]string{{"ADD", "541111111111"}, {"carrier_id", camp}, {"carrier_name", camp}},
				[][2]string{{"ADD", "641111111111"}, {"carrier_id", camp}, {"CoNfIrM", "YES"}}, "CARRIER DELETION COMPLETED")
		case plan.Dialplan == "" || plan.Account == "":
			return errors.New("el plan no trae el texto del carrier")
		case act == ActCreate:
			ip, err := w.serverIP(ctx)
			if err != nil {
				return err
			}
			if err := w.post(ctx, []kv{{"ADD", "241111111111"}, {"carrier_id", camp}, {"carrier_name", camp}, {"carrier_description", ViciCarrierDesc},
				{"user_group", "---ALL---"}, {"registration_string", ""}, {"template_id", "--NONE--"}, {"account_entry", plan.Account},
				{"protocol", carrierProtocol}, {"globals_string", ""}, {"dialplan_entry", plan.Dialplan}, {"server_ip", ip}, {"submit", "SUBMIT"}}, "CARRIER ADDED"); err != nil {
				return err
			}
			// the add form has no `active`: the carrier is born inactive
			return w.modifyCarrier(ctx, camp, []kv{{"active", "Y"}})
		default:
			return w.modifyCarrier(ctx, camp, []kv{{"account_entry", plan.Account}, {"protocol", carrierProtocol}, {"dialplan_entry", plan.Dialplan}, {"active", "Y"}})
		}

	case LkCampaign:
		switch {
		case rm:
			return w.deleteAt(ctx, [][2]string{{"ADD", "51"}, {"campaign_id", camp}},
				[][2]string{{"ADD", "61"}, {"campaign_id", camp}, {"CoNfIrM", "YES"}}, "CAMPAIGN DELETION COMPLETED")
		case act == ActCreate:
			// start from the add form so every default is the Vici's own; the modify below sets F-04's values
			f, err := w.fetchForm(ctx, [][2]string{{"ADD", "11"}}, formIs(kv{"ADD", "21"}), "campaña nueva")
			if err != nil {
				return err
			}
			if err := setFields(f, []kv{{"campaign_id", camp}, {"campaign_name", objName(c.PBXName)}, {"campaign_description", ViciCarrierDesc},
				{"active", "Y"}, {"local_call_time", c.CallTime}}); err != nil {
				return err
			}
			if err := w.post(ctx, append(f, kv{"SUBMIT", "SUBMIT"}), "CAMPAIGN ADDED"); err != nil {
				return err
			}
		}
		return w.modifyCampaign(ctx, c, act == ActCreate)

	case LkCampStatus:
		del := [][2]string{{"ADD", "42"}, {"campaign_id", camp}, {"status", statusSINAG}, {"stage", "delete"}}
		if rm || act == ActChange {
			if err := w.getOK(ctx, del, "CUSTOM CAMPAIGN STATUS DELETED"); err != nil { // no confirmation page; a changed status is re-added
				return err
			}
			if rm {
				return nil
			}
		}
		return w.post(ctx, []kv{{"ADD", "22"}, {"campaign_id", camp}, {"status_id", statusSINAG}, {"status_name", statusSINAGName},
			{"selectable", "N"}, {"human_answered", "N"}, {"sale", "N"}, {"dnc", "N"}, {"customer_contact", "N"},
			{"not_interested", "N"}, {"unworkable", "N"}, {"scheduled_callbacks", "N"}, {"completed", "N"}, {"answering_machine", "N"},
			{"category", ""}, {"submit", "ADD"}}, "CAMPAIGN STATUS ADDED")

	case LkRecycle:
		switch {
		case rm:
			return w.getOK(ctx, [][2]string{{"ADD", "65"}, {"campaign_id", camp}, {"status", statusSINAG}}, "CAMPAIGN LEAD RECYCLE DELETED")
		case act == ActCreate:
			if err := w.post(ctx, []kv{{"ADD", "25"}, {"active", "N"}, {"campaign_id", camp}, {"status", statusSINAG + "-----" + statusSINAGName},
				{"attempt_delay", strconv.Itoa(c.RecycleDelay)}, {"attempt_maximum", strconv.Itoa(c.RecycleMax)}, {"submit", "ADD"}}, "CAMPAIGN LEAD RECYCLE ADDED"); err != nil {
				return err
			}
		}
		// the rule is added inactive; the plan wants it active
		return w.modify(ctx, "vicidial_lead_recycle", "campaign_id='"+camp+"' AND status='"+statusSINAG+"'",
			[][2]string{{"ADD", "31"}, {"SUB", "25"}, {"campaign_id", camp}}, formIs(kv{"ADD", "45"}, kv{"status", statusSINAG}),
			[]kv{{"attempt_delay", strconv.Itoa(c.RecycleDelay)}, {"attempt_maximum", strconv.Itoa(c.RecycleMax)}, {"active", "Y"}},
			kv{"submit", "MODIFY"}, "CAMPAIGN LEAD MODIFIED")

	case LkList:
		lid := listID(site)
		switch {
		case act == ActCreate:
			if err := w.api.AddList(ctx, lid, objName(c.PBXName), camp); err != nil {
				return err
			}
			return w.api.SetListActive(ctx, lid, true)
		case act == ActChange:
			return w.api.SetList(ctx, lid, true, camp) // also moves the list into F-04's campaign
		case act == ActDeactivate:
			return w.api.SetListActive(ctx, lid, false)
		}
		return errors.New("una lista nunca se borra: borrarla borra sus leads") // Quitar keeps the list, inactive

	case LkUsers:
		for _, u := range plan.AddUsers {
			if err := w.api.AddUser(ctx, u, userPassword(), userFullName(site)); err != nil {
				return err
			}
		}
		for _, u := range plan.DelUsers {
			if err := w.api.DeleteUser(ctx, u); err != nil {
				return err
			}
		}
		return nil

	case LkAgent:
		return w.agent(ctx, c, s)

	case LkViciNTP:
		if rm {
			warn, err := ViciNTPRemove(ctx, w.v, w.sec, site, c.PBXVoiceIP)
			w.warn(warn)
			return err
		}
		warn, err := ViciNTPInstall(ctx, w.v, w.sec, site, c.PBXVoiceIP)
		w.warn(warn)
		return err
	}
	return fmt.Errorf("paso desconocido del ViciDial: %s", s.Kind)
}

func (w *ViciWriter) warn(s string) {
	if s != "" {
		w.Warnings = append(w.Warnings, s)
	}
}

// userPassword is a throwaway: the agent users never log in, so nobody ever needs it.
func userPassword() string { return rand.Text()[:16] }

// post sends a form and demands the success sentence in the reply (refusals are caught by ViciWeb).
func (w *ViciWriter) post(ctx context.Context, f []kv, ok string) error {
	page, err := w.web.Post(ctx, f)
	if err != nil {
		return err
	}
	if !strings.Contains(page, ok) {
		return fmt.Errorf("el ViciDial no confirmó la operación («%s»)", ok)
	}
	return nil
}

// deleteAt loads the confirmation page, then the confirming URL.
func (w *ViciWriter) deleteAt(ctx context.Context, confirm, do [][2]string, ok string) error {
	if _, err := w.web.Get(ctx, confirm); err != nil {
		return err
	}
	page, err := w.web.Get(ctx, do)
	if err != nil {
		return err
	}
	if !strings.Contains(page, ok) {
		return fmt.Errorf("el ViciDial no confirmó el borrado («%s»)", ok)
	}
	return nil
}

// fetchForm loads a page and returns its form (matched by isForm) as the browser would post it.
func (w *ViciWriter) fetchForm(ctx context.Context, query [][2]string, isForm func([][2]string) bool, what string) ([][2]string, error) {
	page, err := w.web.Get(ctx, query)
	if err != nil {
		return nil, err
	}
	f, err := formFieldsWhere(page, func(_ string, f [][2]string) bool { return isForm(f) })
	if err != nil {
		return nil, fmt.Errorf("el ViciDial no devolvió el formulario de %s", what)
	}
	return f, nil
}

// setFields changes the value of fields the form already has; a missing one means the page is not what F-04 expects.
func setFields(f [][2]string, set []kv) error {
	for _, p := range set {
		hit := false
		for i := range f {
			if f[i][0] == p[0] {
				f[i][1], hit = p[1], true
				break
			}
		}
		if !hit {
			return fmt.Errorf("el formulario del ViciDial no trae el campo %s", p[0])
		}
	}
	return nil
}

// getOK runs a GET-driven action and demands its success sentence.
func (w *ViciWriter) getOK(ctx context.Context, query [][2]string, ok string) error {
	page, err := w.web.Get(ctx, query)
	if err != nil {
		return err
	}
	if !strings.Contains(page, ok) {
		return fmt.Errorf("el ViciDial no confirmó la operación («%s»)", ok)
	}
	return nil
}

// formIs matches the form that holds every given hidden/field pair; an empty value matches any value.
func formIs(want ...kv) func([][2]string) bool {
	return func(f [][2]string) bool {
		for _, w := range want {
			found := false
			for _, p := range f {
				found = found || (p[0] == w[0] && (w[1] == "" || p[1] == w[1]))
			}
			if !found {
				return false
			}
		}
		return true
	}
}

// modify is read-modify-write: it fetches the page, re-posts the form whole with only `set` changed, then
// re-reads the object over SQL and fails if any other column changed.
func (w *ViciWriter) modify(ctx context.Context, table, where string, query [][2]string, isForm func([][2]string) bool, set []kv, submit kv, ok string) error {
	page, err := w.web.Get(ctx, query)
	if err != nil {
		return err
	}
	f, err := formFieldsWhere(page, func(_ string, f [][2]string) bool { return isForm(f) })
	if err != nil {
		return fmt.Errorf("el ViciDial no devolvió el formulario de %s", table)
	}
	if err := setFields(f, set); err != nil {
		return err
	}
	intended := make([]string, len(set))
	for i, p := range set {
		intended[i] = p[0]
	}
	return w.guardRow(ctx, table, where, intended, func() error { return w.post(ctx, append(f, submit), ok) })
}

// guardRow runs post, then re-reads the object over SQL and fails if any column changed but the intended ones.
func (w *ViciWriter) guardRow(ctx context.Context, table, where string, intended []string, post func() error) error {
	before, err := w.row(ctx, table, where)
	if err != nil {
		return err
	}
	if err := post(); err != nil {
		return err
	}
	after, err := w.row(ctx, table, where)
	if err != nil {
		return err
	}
	var changed []string
	for k, v := range after {
		if b := before[k]; !slices.Contains(intended, k) && !guardIgnore[k] && v != b && !(isNull(v) && isNull(b)) {
			changed = append(changed, k)
		}
	}
	if len(changed) > 0 {
		sort.Strings(changed)
		return errors.New(viciGuardErr + strings.Join(changed, ", "))
	}
	return nil
}

func isNull(s string) bool { return s == "" || s == "NULL" }

// row reads the one row of table that where picks; where is built from validated keys only.
func (w *ViciWriter) row(ctx context.Context, table, where string) (map[string]string, error) {
	rows, err := ViciMySQL(ctx, w.v, w.sec, "SELECT * FROM "+table+" WHERE "+where+";")
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, fmt.Errorf("no se encontró el objeto en %s del ViciDial", table)
	}
	return rows[0], nil
}

func (w *ViciWriter) serverIP(ctx context.Context) (string, error) {
	rows, err := ViciMySQL(ctx, w.v, w.sec, "SELECT server_ip FROM servers;")
	if err != nil {
		return "", err
	}
	if len(rows) != 1 || !isIPv4(rows[0]["server_ip"]) {
		return "", errors.New("no se pudo determinar la IP del servidor ViciDial")
	}
	return rows[0]["server_ip"], nil
}

func (w *ViciWriter) modifyCarrier(ctx context.Context, camp string, set []kv) error {
	return w.modify(ctx, "vicidial_server_carriers", "carrier_id='"+camp+"'",
		[][2]string{{"ADD", "341111111111"}, {"carrier_id", camp}}, formIs(kv{"ADD", "441111111111"}), set, kv{"submit", "SUBMIT"}, "CARRIER MODIFIED")
}

// modifyCampaign sets F-04's values on the campaign (a new one has the Vici defaults) and drops dial
// statuses beyond NEW, which the plan does not want.
func (w *ViciWriter) modifyCampaign(ctx context.Context, c LinkConfig, created bool) error {
	camp := campID(c.Site)
	where := "campaign_id='" + camp + "'"
	cur, err := w.row(ctx, "vicidial_campaigns", where)
	if err != nil {
		return err
	}
	has := map[string]bool{}
	for _, st := range strings.Fields(cur["dial_statuses"]) {
		has[st] = true
		if st == "NEW" || st == "-" {
			continue
		}
		if !reStatusID.MatchString(st) {
			return fmt.Errorf("estado de marcación ilegible «%s»", st)
		}
		// the contract records no reply text for ADD=68: read dial_statuses back
		if _, err := w.web.Get(ctx, [][2]string{{"ADD", "68"}, {"campaign_id", camp}, {"status", st}}); err != nil {
			return err
		}
		if err := w.expectDialStatus(ctx, where, st, false); err != nil {
			return err
		}
	}
	if !has["NEW"] { // the planner's target is " NEW -"
		f, err := w.fetchForm(ctx, [][2]string{{"ADD", "31"}, {"campaign_id", camp}}, formIs(kv{"ADD", "41"}, kv{"campaign_name", ""}), "campaña")
		if err != nil {
			return err
		}
		if setFields(f, []kv{{"dial_status", "NEW"}}) != nil {
			f = append(f, kv{"dial_status", "NEW"})
		}
		// the whole campaign form goes back: only dial_statuses may change
		if err := w.guardRow(ctx, "vicidial_campaigns", where, []string{"dial_statuses"}, func() error {
			_, err := w.web.Post(ctx, append(f, kv{"submit", "ADD"}))
			return err
		}); err != nil {
			return err
		}
		if err := w.expectDialStatus(ctx, where, "NEW", true); err != nil {
			return err
		}
	}
	rec := "NEVER"
	if c.Record {
		rec = "ALLCALLS"
	}
	set := []kv{{"dial_method", "RATIO"}, {"dial_prefix", "9" + c.Site}, {"omit_phone_code", "Y"},
		{"local_call_time", c.CallTime}, {"dial_timeout", strconv.Itoa(c.RingTime)}, {"campaign_recording", rec}}
	if created { // the dial level is tuned in the Vici web afterwards: only a new campaign gets 1
		set = append(set, kv{"auto_dial_level", "1"})
	}
	return w.modify(ctx, "vicidial_campaigns", where, [][2]string{{"ADD", "31"}, {"campaign_id", camp}},
		formIs(kv{"ADD", "41"}, kv{"campaign_name", ""}), set,
		kv{"SUBMIT", "SUBMIT"}, "CAMPAIGN MODIFIED")
}

// expectDialStatus re-reads dial_statuses and errors unless st is (want) or is not (!want) in it.
func (w *ViciWriter) expectDialStatus(ctx context.Context, where, st string, want bool) error {
	r, err := w.row(ctx, "vicidial_campaigns", where)
	if err != nil {
		return err
	}
	in := false
	for _, x := range strings.Fields(r["dial_statuses"]) {
		in = in || x == st
	}
	if in != want {
		return fmt.Errorf("el ViciDial no dejó el estado de marcación %s como se pidió", st)
	}
	return nil
}

var reStatusID = regexp.MustCompile(`^[A-Za-z0-9_]{1,6}$`)

func (w *ViciWriter) agent(ctx context.Context, c LinkConfig, s LinkStep) error {
	site, camp, user := c.Site, campID(c.Site), userID(c.Site, 1)
	conf := "8888" + site + c.RingGroup
	if c.Dest == "queue" {
		conf = "8888" + site + c.Queue
	}
	if !reDigits.MatchString(conf) {
		return errors.New("el destino del remote agent no es válido")
	}
	if s.Action == ActCreate {
		ip, err := w.serverIP(ctx)
		if err != nil {
			return err
		}
		// created INACTIVE: F-05 turns it on
		return w.post(ctx, []kv{{"ADD", "21111"}, {"user_start", user}, {"number_of_lines", strconv.Itoa(c.Lines)}, {"server_ip", ip},
			{"conf_exten", conf}, {"status", "INACTIVE"}, {"campaign_id", camp}, {"SUBMIT", "SUBMIT"}}, "REMOTE AGENTS ADDED")
	}
	rows, err := ViciMySQL(ctx, w.v, w.sec, "SELECT remote_agent_id FROM vicidial_remote_agents WHERE user_start='"+user+"' AND campaign_id='"+camp+"';")
	if err != nil {
		return err
	}
	if len(rows) != 1 || !reDigits.MatchString(rows[0]["remote_agent_id"]) {
		if s.Action == ActRemove && len(rows) == 0 {
			return nil
		}
		return fmt.Errorf("no se encontró el remote agent %s del ViciDial", user)
	}
	id := rows[0]["remote_agent_id"]
	if s.Action == ActRemove {
		return w.deleteAt(ctx, [][2]string{{"ADD", "51111"}, {"remote_agent_id", id}},
			[][2]string{{"ADD", "61111"}, {"remote_agent_id", id}, {"CoNfIrM", "YES"}}, "REMOTE AGENT DELETION COMPLETED")
	}
	// lines and conf_exten change only through this form: the API cannot change conf_exten
	return w.modify(ctx, "vicidial_remote_agents", "remote_agent_id="+id, [][2]string{{"ADD", "31111"}, {"remote_agent_id", id}},
		formIs(kv{"ADD", "41111"}, kv{"remote_agent_id", id}),
		[]kv{{"number_of_lines", strconv.Itoa(c.Lines)}, {"conf_exten", conf}}, kv{"SUBMIT", "SUBMIT"}, "REMOTE AGENTS MODIFIED")
}

// ---- NTP (Vici side) ----

const viciPublicXML = "/etc/firewalld/zones/public.xml"

// viciXMLEdit backs up public.xml, runs edit, validates the result and restores the backup when it is not
// valid XML. site is two digits and the script gets no other input.
func viciXMLEdit(site, edit string) string {
	return `x=` + viciPublicXML + `
bak="$x.bak-f04-` + site + `-$(date +%Y%m%d%H%M)"
cp -p "$x" "$bak" || exit 1
` + edit + `
if ! { xmllint --noout "$x" 2>/dev/null || python3 -c "import xml.dom.minidom,sys; xml.dom.minidom.parse(sys.argv[1])" "$x" 2>/dev/null; }; then
  cat "$bak" > "$x"
  echo "public.xml quedó inválido: se restauró la copia $bak" >&2
  exit 1
fi
`
}

func viciRuleTag(site string) string { return "<!-- utilidades-xorcom f04-" + site + " -->" }

func viciNTPCheck(site, ip string) error {
	if !reSite.MatchString(site) || !isIPv4(ip) {
		return errors.New("sitio o IP inválidos para la hora del ViciDial")
	}
	return nil
}

func (w *ViciWriter) ssh(ctx context.Context, cmd string) (string, error) {
	return SSHRun(ctx, w.v.SSHTarget(), w.sec.SSH, w.sec.SSHKey, cmd)
}

// viciRuleEdit puts the site's tagged NTP rule for pbxIP in public.xml ($x): a line of the site toward another
// address is replaced, and the exact line already there means nothing to do.
func viciRuleEdit(site, pbxIP string) string {
	tag := viciRuleTag(site)
	line := `  <rule family="ipv4"><source address="` + pbxIP + `"/><service name="ntp"/><accept/></rule> ` + tag
	return `if ! grep -qxF -- '` + line + `' "$x"; then
  awk -v l='` + line + `' -v t='` + tag + `' 'index($0, t) { next } /<\/zone>/ && !d { print l; d=1 } { print }' "$x" > "$x.new" && cat "$x.new" > "$x"; rm -f "$x.new"
fi`
}

const nftChain = "inet firewalld filter_IN_public_allow"

// nftDropSite is a script line deleting the site's temporary nft rules, found by their comment.
func nftDropSite(site string) string {
	return `for h in $(nft -a list chain ` + nftChain + ` 2>/dev/null | sed -n 's/.*comment "f04-` + site + `" # handle \([0-9][0-9]*\)$/\1/p'); do nft delete rule ` + nftChain + ` handle $h; done`
}

// richRule adds (op --add-rich-rule) or removes (--remove-rich-rule) F-04's NTP rule in firewalld's runtime,
// the twin of the public.xml line, without reloading the shared firewall. Already there, or already gone, is fine.
func (w *ViciWriter) richRule(ctx context.Context, op, pbxIP string) error {
	_, err := w.ssh(ctx, `timeout 30 firewall-cmd --zone=public `+op+`='rule family="ipv4" source address="`+pbxIP+`" service name="ntp" accept'`)
	if err != nil && !strings.Contains(err.Error(), "ALREADY_ENABLED") && !strings.Contains(err.Error(), "NOT_ENABLED") {
		return fmt.Errorf("no se pudo cambiar la regla de hora en el firewall del ViciDial: %w", err)
	}
	return nil
}

// ViciNTPInstall lets the PBX ask the Vici for the time: a chrony allow line, the tagged rule in public.xml,
// and the same rule in the running firewall (firewalld's runtime, else a temporary nft rule).
func ViciNTPInstall(ctx context.Context, v ViciProfile, sec ViciSecrets, site, pbxIP string) (string, error) {
	if err := viciNTPCheck(site, pbxIP); err != nil {
		return "", err
	}
	w := &ViciWriter{v: v, sec: sec}
	script := `f=` + viciChronyDir + `/f04-` + site + `.conf
printf '# Utilidades XORCOM F-04, sitio %s\nallow %s\n' ` + site + ` ` + pbxIP + ` > "$f" || exit 1
systemctl restart chronyd || exit 1
` + viciXMLEdit(site, viciRuleEdit(site, pbxIP))
	if _, err := SSHExec(ctx, v.SSHTarget(), sec.SSH, sec.SSHKey, "bash -s", strings.NewReader(script)); err != nil {
		return "", fmt.Errorf("no se pudo configurar la hora en el ViciDial: %w", err)
	}
	up, err := w.firewalldUp(ctx)
	if err != nil {
		return "", err
	}
	if up {
		return "", w.richRule(ctx, "--add-rich-rule", pbxIP)
	}
	// firewalld cleanly stopped removes its nft table: with no chain there is nothing to open
	if _, err := w.ssh(ctx, "nft list chain "+nftChain); err != nil {
		var exit *ssh.ExitError
		if errors.As(err, &exit) {
			return "el ViciDial no tiene firewall activo: no hace falta abrir el puerto de hora", nil
		}
		return "", fmt.Errorf("no se pudo consultar el firewall del ViciDial: %w", err)
	}
	// firewalld hangs but its chain is there: one rule per site and address, a re-run adds nothing, a rule of the site toward another address is replaced
	nft := `if ! nft list chain ` + nftChain + ` 2>/dev/null | grep -F 'comment "f04-` + site + `"' | grep -qF 'ip saddr ` + pbxIP + ` '; then
  ` + nftDropSite(site) + `
  nft add rule ` + nftChain + ` ip saddr ` + pbxIP + ` udp dport 123 accept comment '"f04-` + site + `"' || exit 1
fi
`
	if _, err := SSHExec(ctx, v.SSHTarget(), sec.SSH, sec.SSHKey, "bash -s", strings.NewReader(nft)); err != nil {
		return "", fmt.Errorf("no se pudo abrir el puerto de hora en el ViciDial: %w", err)
	}
	return "firewalld no responde: se agregó una regla nft temporal; se pierde al reiniciar", nil
}

// ViciNTPRemove undoes ViciNTPInstall. pbxIP may be empty (it is not needed to find F-04's lines; without it
// the runtime rule cannot be named).
func ViciNTPRemove(ctx context.Context, v ViciProfile, sec ViciSecrets, site, pbxIP string) (string, error) {
	if !reSite.MatchString(site) || (pbxIP != "" && !isIPv4(pbxIP)) {
		return "", errors.New("sitio o IP inválidos para la hora del ViciDial")
	}
	w := &ViciWriter{v: v, sec: sec}
	script := `rm -f ` + viciChronyDir + `/f04-` + site + `.conf
systemctl restart chronyd || exit 1
` + viciXMLEdit(site, `sed -i '/utilidades-xorcom f04-`+site+` -->/d' "$x"`)
	if _, err := SSHExec(ctx, v.SSHTarget(), sec.SSH, sec.SSHKey, "bash -s", strings.NewReader(script)); err != nil {
		return "", fmt.Errorf("no se pudo quitar la hora del ViciDial: %w", err)
	}
	up, err := w.firewalldUp(ctx)
	if err != nil {
		return "", err
	}
	if up {
		if pbxIP == "" {
			return "no se conoce la IP de la PBX: la regla de hora puede seguir activa en firewalld hasta que se reinicie", nil
		}
		return "", w.richRule(ctx, "--remove-rich-rule", pbxIP)
	}
	// firewalld is down: delete the temporary nft rule; a runtime rule firewalld added stays until it restarts
	if _, err := SSHExec(ctx, v.SSHTarget(), sec.SSH, sec.SSHKey, "bash -s", strings.NewReader(nftDropSite(site)+"\n")); err != nil {
		return "", fmt.Errorf("no se pudo quitar la regla temporal del ViciDial: %w", err)
	}
	return "firewalld no responde: se quitó la regla nft temporal; la regla de hora puede seguir activa hasta que firewalld se reinicie", nil
}

// firewalldUp is `firewall-cmd --state` answering "running" within 5 s. Any other answer (not running, timed
// out, no firewall-cmd) is "down"; an SSH failure is an error, never "down".
func (w *ViciWriter) firewalldUp(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := w.ssh(ctx, "timeout 5 firewall-cmd --state")
	var exit *ssh.ExitError
	if err != nil && !errors.As(err, &exit) {
		return false, fmt.Errorf("no se pudo consultar el firewall del ViciDial: %w", err)
	}
	return err == nil && strings.TrimSpace(out) == "running", nil
}
