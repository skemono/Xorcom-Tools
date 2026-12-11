package pbx

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ViciCarrierDesc marks the carriers F-04 owns; only their account_entry is ever read whole.
const ViciCarrierDesc = "Utilidades XORCOM F-04"

// ViciAsk is what the planner wants probed besides the fixed reads. Every field is optional.
type ViciAsk struct {
	Site, PBXVoiceIP string
	Probes           []string
}

type ViciCarrier struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Host        string `json:"host"`
	Account     string `json:"account"`
	Dialplan    string `json:"dialplan"`
	Active      bool   `json:"active"`
} // Account only for F-04 carriers

type ViciCampaign struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	DialPrefix    string `json:"dialPrefix"`
	CallTime      string `json:"callTime"`
	Recording     string `json:"recording"`
	DialStatuses  string `json:"dialStatuses"`
	DialMethod    string `json:"dialMethod"`
	DialTimeout   int    `json:"dialTimeout"`
	Active        bool   `json:"active"`
	OmitPhoneCode bool   `json:"omitPhoneCode"`
}

type ViciList struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Campaign string `json:"campaign"`
	Active   bool   `json:"active"`
	Leads    int    `json:"leads"`
}

type ViciRemoteAgent struct {
	ID        int    `json:"id"`
	UserStart string `json:"userStart"`
	ConfExten string `json:"confExten"`
	Status    string `json:"status"`
	Campaign  string `json:"campaign"`
	Lines     int    `json:"lines"`
}

type ViciCampStatus struct {
	Campaign   string `json:"campaign"`
	Status     string `json:"status"`
	Name       string `json:"name"`
	Selectable bool   `json:"selectable"`
}

type ViciRecycle struct {
	ID       int    `json:"id"`
	Campaign string `json:"campaign"`
	Status   string `json:"status"`
	Delay    int    `json:"delay"`
	Max      int    `json:"max"`
	Active   bool   `json:"active"`
}

// ViciState is everything F-04 needs to know about the ViciDial server, read in one SSH session.
type ViciState struct {
	ServerIP     string              `json:"serverIP"`
	Addrs        []string            `json:"addrs"`
	RouteSrc     string              `json:"routeSrc"`
	Carriers     []ViciCarrier       `json:"carriers"`
	Campaigns    []ViciCampaign      `json:"campaigns"`
	Lists        []ViciList          `json:"lists"`
	Users        []string            `json:"users"`
	UserNames    map[string]string   `json:"userNames"` // user -> full name
	Agents       []ViciRemoteAgent   `json:"agents"`
	CampStatuses []ViciCampStatus    `json:"campStatuses"`
	Recycles     []ViciRecycle       `json:"recycles"`
	CallTimes    []string            `json:"callTimes"`
	Sounds       []string            `json:"sounds"`
	LiveCalls    map[string]int      `json:"liveCalls"`
	NTPFiles     map[string]string   `json:"ntpFiles"` // "f04-42.conf" -> content
	NTPRules     map[string]string   `json:"ntpRules"` // site -> PBX address of F-04's tagged public.xml rule
	FirewalldUp  bool                `json:"firewalldUp"`
	Probes       map[string][]string `json:"probes"`    // number -> matching patterns in default
	Peer         string              `json:"peer"`      // `pjsip show aor xorcom<Site>`: the contact's status ("Avail", "Unavail", "")
	PeerAddr     string              `json:"peerAddr"`  // the contact's host, without the port
	PJSIP5060    bool                `json:"pjsip5060"` // a UDP PJSIP transport on 5060, where the PBX's trunk sends
}

var reSiteCode = regexp.MustCompile(`^[0-9]{2}$`)

// validAsk checks everything that reaches the shell. site/probes/ring group are digits, IPs are IPv4.
func validAsk(site string, ips []string, nums ...string) error {
	if site != "" && !reSiteCode.MatchString(site) {
		return fmt.Errorf("sitio inválido «%s»", site)
	}
	for _, ip := range ips {
		if ip != "" && !isIPv4(ip) {
			return fmt.Errorf("IP inválida «%s»", ip)
		}
	}
	for _, n := range nums {
		if n != "" && (!reDigits.MatchString(n) || len(n) > 20) {
			return fmt.Errorf("número inválido «%s»", n)
		}
	}
	return nil
}

// shSection adds a "@@f03 <name>" mark and then the shell commands that print its content.
func shSection(b *strings.Builder, name, body string) {
	fmt.Fprintf(b, "echo '%s%s'\n%s\n", sectionMark, name, body)
}

// netSections adds the address and route sections both boxes share. other is the other box's voice IP.
func netSections(b *strings.Builder, other string) {
	shSection(b, "addrs", "ip -4 -o addr show scope global 2>/dev/null || echo '"+sectionMark+"error addrs'")
	if other != "" {
		shSection(b, "route", "ip route get "+other+" 2>/dev/null; true")
	} else {
		shSection(b, "route", "true")
	}
}

// peerSection reads one peer: show is "sip show peer" (the PBX) or "pjsip show aor" (the Vici).
func peerSection(b *strings.Builder, show, name string) {
	if name == "" {
		shSection(b, "peer", "true")
		return
	}
	shSection(b, "peer", `asterisk -rx "`+show+` `+name+`" 2>/dev/null; true`)
}

const viciChronyDir = "/etc/chrony.d"

func viciStateScript(a ViciAsk) string {
	var b strings.Builder
	q := func(name, sql string) { sqlSectionDB(&b, "asterisk", name, sql) }
	q("server", "SELECT server_ip FROM servers;")
	// account_entry: only its host line for every carrier; the whole entry for the F-04 ones alone
	q("carriers", "SELECT carrier_id, carrier_name, IFNULL(carrier_description, '') AS carrier_description, active, "+
		"IFNULL(dialplan_entry, '') AS dialplan_entry, IFNULL(REGEXP_SUBSTR(account_entry, '(?m)^"+carrierHostKey+".*$'), '') AS host FROM vicidial_server_carriers;")
	q("account", "SELECT carrier_id, account_entry FROM vicidial_server_carriers WHERE carrier_description = '"+ViciCarrierDesc+"';")
	q("campaigns", "SELECT campaign_id, campaign_name, active, IFNULL(dial_prefix, '') AS dial_prefix, IFNULL(local_call_time, '') AS local_call_time, "+
		"IFNULL(campaign_recording, '') AS campaign_recording, IFNULL(dial_statuses, '') AS dial_statuses, IFNULL(dial_method, '') AS dial_method, "+
		"IFNULL(dial_timeout, 0) AS dial_timeout, IFNULL(omit_phone_code, 'N') AS omit_phone_code FROM vicidial_campaigns;")
	q("lists", "SELECT l.list_id, IFNULL(l.list_name, '') AS list_name, IFNULL(l.campaign_id, '') AS campaign_id, l.active, "+
		"(SELECT COUNT(*) FROM vicidial_list v WHERE v.list_id = l.list_id) AS leads FROM vicidial_lists l;")
	q("users", "SELECT user, IFNULL(full_name, '') AS full_name FROM vicidial_users WHERE user REGEXP '^9[0-9]{4}$';")
	q("agents", "SELECT remote_agent_id, user_start, IFNULL(conf_exten, '') AS conf_exten, IFNULL(status, '') AS status, "+
		"IFNULL(campaign_id, '') AS campaign_id, IFNULL(number_of_lines, 0) AS number_of_lines FROM vicidial_remote_agents;")
	q("campstatuses", "SELECT campaign_id, status, IFNULL(status_name, '') AS status_name, IFNULL(selectable, 'N') AS selectable "+
		"FROM vicidial_campaign_statuses WHERE status = 'SINAG';")
	q("recycles", "SELECT recycle_id, campaign_id, status, attempt_delay, attempt_maximum, active FROM vicidial_lead_recycle;")
	q("calltimes", "SELECT call_time_id FROM vicidial_call_times;")
	// the audio store directory name is random: never echoed, and mysql's own errors are dropped
	// an empty name or a missing directory is an error mark (without the name)
	shSection(&b, "sounds", `d=$(mysql -N asterisk -e "SELECT sounds_web_directory FROM system_settings" </dev/null 2>/dev/null); f=0
for r in /srv/www/htdocs /var/www/html; do if [ -n "$d" ] && [ -d "$r/$d" ]; then ls -1 "$r/$d" 2>/dev/null; f=1; break; fi; done
[ $f = 1 ] || echo '`+sectionMark+`error sounds'`)
	q("live", "SELECT campaign_id, COUNT(*) AS n FROM vicidial_auto_calls GROUP BY campaign_id;")
	netSections(&b, a.PBXVoiceIP)
	// "not running" is an answer (rc != 0), and so is a missing tool (127); any other failure is an error
	shSection(&b, "firewall", `o=$(timeout 5 firewall-cmd --state 2>&1); rc=$?
if [ $rc -eq 127 ]; then echo "not running"; elif [ $rc -eq 124 ]; then echo "no responde"; elif [ $rc -eq 0 ] || [ "$o" = "not running" ]; then echo "$o"; else echo '`+sectionMark+`error firewall'; fi`)
	shSection(&b, "ntpfiles", `for f in `+viciChronyDir+`/f04-*.conf; do [ -e "$f" ] && printf '%s\t%s\n' "${f##*/}" "$(base64 -w0 "$f")"; done; true`)
	// only F-04's own lines: a hand-made NTP rule is never F-04's to count or remove
	shSection(&b, "ntprules", `grep -F 'utilidades-xorcom f04-' /etc/firewalld/zones/public.xml 2>/dev/null; true`)
	for _, n := range a.Probes {
		shSection(&b, "probe "+n, `asterisk -rx "dialplan show `+n+`@default"`)
	}
	peerSection(&b, "pjsip show aor", siteName("xorcom", a.Site))
	shSection(&b, "transports", `asterisk -rx "pjsip show transports" 2>/dev/null; true`)
	return b.String()
}

func siteName(prefix, site string) string {
	if site == "" {
		return ""
	}
	return prefix + site
}

// ReadViciState reads the ViciDial server in one SSH session. Nothing is changed.
func ReadViciState(ctx context.Context, v ViciProfile, sec ViciSecrets, ask ViciAsk) (ViciState, error) {
	if err := validAsk(ask.Site, []string{ask.PBXVoiceIP}, ask.Probes...); err != nil {
		return ViciState{}, err
	}
	out, err := SSHExec(ctx, v.SSHTarget(), sec.SSH, sec.SSHKey, "bash -s", strings.NewReader(viciStateScript(ask)))
	if err != nil {
		return ViciState{}, fmt.Errorf("no se pudo leer el estado del ViciDial: %w", err)
	}
	return parseViciState(out, ask.Probes)
}

var (
	reInet   = regexp.MustCompile(`\binet ([0-9.]+)/`)
	reSrc    = regexp.MustCompile(`\bsrc ([0-9.]+)`)
	rePeerSt = regexp.MustCompile(`(?m)^\s*Status\s*:\s*(.*?)\s*$`)
	rePeerIP = regexp.MustCompile(`(?m)^\s*Addr->IP\s*:\s*([0-9.]+):`)
	// "    Contact:  xorcom42/sip:10.0.0.2   2b7e8b0b3f Avail   1.857": host, then status after the hash
	rePJContact = regexp.MustCompile(`(?m)^\s*Contact:\s+\S+/sip:([0-9.]+)\S*\s+\S+\s+(\S+)`)
	rePJ5060    = regexp.MustCompile(`(?m)^\s*Transport:\s+\S+\s+udp\s+\S+\s+\S+\s+\S+:5060\s*$`)
	reNTPRule   = regexp.MustCompile(`<source address="([0-9.]+)"/>.*<service name="ntp"/>.*<!-- utilidades-xorcom f04-([0-9]{2}) -->`)
	reDialPat   = regexp.MustCompile(`(?m)^\s*'([^']+)'\s*=>`)
)

func atoiS(s string) int { n, _ := strconv.Atoi(strings.TrimSpace(s)); return n }

func isYes(s string) bool { return s == "Y" || s == "yes" || s == "1" }

func allMatches(re *regexp.Regexp, s string) []string {
	var r []string
	for _, m := range re.FindAllStringSubmatch(s, -1) {
		r = append(r, m[1])
	}
	return r
}

func firstMatch(re *regexp.Regexp, s string) string {
	if m := re.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

// needSections errors unless every named section came back: a partial answer is never an empty state.
func needSections(sec map[string]string, box string, names ...string) error {
	for _, n := range names {
		if _, ok := sec[n]; !ok {
			return fmt.Errorf("respuesta inesperada %s al leer el estado (falta «%s»)", box, n)
		}
	}
	return nil
}

func parseViciState(out string, probes []string) (ViciState, error) {
	sec, err := splitSections(out)
	if err != nil {
		return ViciState{}, err
	}
	need := []string{"server", "carriers", "account", "campaigns", "lists", "users", "agents", "campstatuses", "recycles", "calltimes",
		"sounds", "live", "addrs", "route", "firewall", "ntpfiles", "ntprules", "peer", "transports"}
	for _, n := range probes {
		need = append(need, "probe "+n)
	}
	if err := needSections(sec, "del ViciDial", need...); err != nil {
		return ViciState{}, err
	}
	st := ViciState{UserNames: map[string]string{}, LiveCalls: map[string]int{}, NTPFiles: map[string]string{}, NTPRules: map[string]string{}, Probes: map[string][]string{}}
	servers := parseBatch(sec["server"])
	if len(servers) > 1 {
		return ViciState{}, errors.New("el ViciDial tiene varios servidores: no soportado")
	}
	if len(servers) == 1 {
		st.ServerIP = servers[0]["server_ip"]
	}
	st.Addrs = allMatches(reInet, sec["addrs"])
	st.RouteSrc = firstMatch(reSrc, sec["route"])
	accounts := map[string]string{}
	for _, r := range parseBatch(sec["account"]) {
		accounts[r["carrier_id"]] = r["account_entry"]
	}
	for _, r := range parseBatch(sec["carriers"]) {
		st.Carriers = append(st.Carriers, ViciCarrier{ID: r["carrier_id"], Name: r["carrier_name"], Description: r["carrier_description"],
			Host: strings.TrimRight(strings.TrimPrefix(r["host"], carrierHostKey), "\r"), Account: accounts[r["carrier_id"]], Dialplan: r["dialplan_entry"], Active: isYes(r["active"])})
	}
	for _, r := range parseBatch(sec["campaigns"]) {
		st.Campaigns = append(st.Campaigns, ViciCampaign{ID: r["campaign_id"], Name: r["campaign_name"], DialPrefix: r["dial_prefix"],
			CallTime: r["local_call_time"], Recording: r["campaign_recording"], DialStatuses: r["dial_statuses"], DialMethod: r["dial_method"],
			DialTimeout: atoiS(r["dial_timeout"]), Active: isYes(r["active"]), OmitPhoneCode: isYes(r["omit_phone_code"])})
	}
	for _, r := range parseBatch(sec["lists"]) {
		st.Lists = append(st.Lists, ViciList{ID: r["list_id"], Name: r["list_name"], Campaign: r["campaign_id"], Active: isYes(r["active"]), Leads: atoiS(r["leads"])})
	}
	for _, r := range parseBatch(sec["users"]) {
		st.Users = append(st.Users, r["user"])
		st.UserNames[r["user"]] = r["full_name"]
	}
	for _, r := range parseBatch(sec["agents"]) {
		st.Agents = append(st.Agents, ViciRemoteAgent{ID: atoiS(r["remote_agent_id"]), UserStart: r["user_start"], ConfExten: r["conf_exten"],
			Status: r["status"], Campaign: r["campaign_id"], Lines: atoiS(r["number_of_lines"])})
	}
	for _, r := range parseBatch(sec["campstatuses"]) {
		st.CampStatuses = append(st.CampStatuses, ViciCampStatus{Campaign: r["campaign_id"], Status: r["status"], Name: r["status_name"], Selectable: isYes(r["selectable"])})
	}
	for _, r := range parseBatch(sec["recycles"]) {
		st.Recycles = append(st.Recycles, ViciRecycle{ID: atoiS(r["recycle_id"]), Campaign: r["campaign_id"], Status: r["status"],
			Delay: atoiS(r["attempt_delay"]), Max: atoiS(r["attempt_maximum"]), Active: isYes(r["active"])})
	}
	for _, r := range parseBatch(sec["calltimes"]) {
		st.CallTimes = append(st.CallTimes, r["call_time_id"])
	}
	seen := map[string]bool{}
	for _, f := range strings.Split(sec["sounds"], "\n") {
		f = strings.TrimRight(f, "\r")
		for _, ext := range []string{".wav", ".gsm"} {
			if n, ok := strings.CutSuffix(f, ext); ok && n != "" && !seen[n] {
				seen[n] = true
				st.Sounds = append(st.Sounds, n)
			}
		}
	}
	sort.Strings(st.Sounds)
	for _, r := range parseBatch(sec["live"]) {
		st.LiveCalls[r["campaign_id"]] = atoiS(r["n"])
	}
	st.FirewalldUp = strings.TrimSpace(sec["firewall"]) == "running"
	for _, line := range strings.Split(sec["ntpfiles"], "\n") {
		if f := strings.Split(strings.TrimRight(line, "\r"), "\t"); len(f) == 2 {
			raw, err := base64.StdEncoding.DecodeString(f[1])
			if err != nil {
				return ViciState{}, fmt.Errorf("no se pudo leer %s: %v", f[0], err)
			}
			st.NTPFiles[f[0]] = string(raw)
		}
	}
	for _, line := range strings.Split(sec["ntprules"], "\n") {
		if m := reNTPRule.FindStringSubmatch(line); m != nil {
			st.NTPRules[m[2]] = m[1]
		}
	}
	for _, n := range probes {
		st.Probes[n] = allMatches(reDialPat, sec["probe "+n])
	}
	if m := rePJContact.FindStringSubmatch(sec["peer"]); m != nil {
		st.PeerAddr, st.Peer = m[1], m[2]
	}
	st.PJSIP5060 = rePJ5060.MatchString(sec["transports"])
	return st, nil
}
