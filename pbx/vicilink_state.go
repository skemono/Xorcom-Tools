package pbx

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// LinkAsk is what the planner wants probed on the CompletePBX. Every field is optional.
type LinkAsk struct{ Site, ViciVoiceIP, RingGroup string }

type XTrunk struct {
	ID          int    `json:"id"`
	CosID       int    `json:"cosID"`
	Description string `json:"description"`
	Tech        string `json:"tech"`
	Host        string `json:"host"`
	Peer        string `json:"peer"`
} // Host = outgoing_host, else incoming_host; Peer = outgoing_username, the SIP peer name

type XRingGroup struct {
	ID            int      `json:"id"`
	MusicGroupID  int      `json:"musicGroupID"`
	RingbackID    int      `json:"ringbackID"`
	DestinationID int      `json:"destinationID"`
	RingTime      int      `json:"ringTime"`
	Extension     string   `json:"extension"`
	Description   string   `json:"description"`
	Strategy      string   `json:"strategy"`
	Members       []string `json:"members"`
}

type XQueue struct {
	ID          int    `json:"id"`
	Members     int    `json:"members"`
	Extension   string `json:"extension"`
	Description string `json:"description"`
}

type XExtension struct {
	ID     int    `json:"id"`
	Number string `json:"number"`
	Name   string `json:"name"`
}

type XClass struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type XWhite struct {
	ID          int    `json:"id"`
	Host        string `json:"host"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
}

// LinkPBXState is everything F-04 needs to know about the CompletePBX, read in one SSH session.
type LinkPBXState struct {
	HasCC         bool            `json:"hasCC"`
	Addrs         []string        `json:"addrs"`
	RouteSrc      string          `json:"routeSrc"`
	Trunks        []XTrunk        `json:"trunks"`
	RingGroups    []XRingGroup    `json:"ringGroups"`
	Queues        []XQueue        `json:"queues"`
	Extensions    []XExtension    `json:"extensions"`
	Classes       []XClass        `json:"classes"`
	Taken         map[string]bool `json:"taken"`         // SQL-taken numbers 8100-8199
	RingGroupFree bool            `json:"ringGroupFree"` // the asked RingGroup is free in cos-all-local
	Intrusion     []XWhite        `json:"intrusion"`
	Firewall      []XWhite        `json:"firewall"`
	FirewallOn    bool            `json:"firewallOn"`
	NTPReachable  int             `json:"ntpReachable"`
	NTPFile       string          `json:"ntpFile"`
	ActiveCalls   int             `json:"activeCalls"`
	Peer          string          `json:"peer"`     // `sip show peer vicidial<Site>`: Status
	PeerAddr      string          `json:"peerAddr"` // the Addr->IP host, without the port
}

const xorcomChronyFile = "/etc/chrony/conf.d/f04-vici.conf"

var reActiveCalls = regexp.MustCompile(`(?m)^(\d+) active calls?`)

func linkStateScript(a LinkAsk) string {
	var b strings.Builder
	q := func(name, sql string) { sqlSection(&b, name, sql) }
	q("modules", "SELECT name FROM ombu_modules WHERE name = 'supervision';")
	// non-secret columns only: the trunk tables hold passwords
	q("trunks", "SELECT t.trunk_id AS id, IFNULL(t.description, '') AS description, IFNULL(t.technology, '') AS technology, "+
		"IFNULL(t.class_of_service_id, 0) AS cos, IF(IFNULL(s.outgoing_host, '') <> '', s.outgoing_host, IFNULL(s.incoming_host, '')) AS host, IFNULL(s.outgoing_username, '') AS peer "+
		"FROM ombu_trunks t LEFT JOIN ombu_sip_trunks s USING (trunk_id) ORDER BY t.trunk_id;")
	q("ringgroups", "SELECT ring_group_id AS id, extension, IFNULL(description, '') AS description, IFNULL(strategy, '') AS strategy, "+
		"IFNULL(ringtime, 0) AS ring_time, IFNULL(music_group_id, 0) AS music_group_id, IFNULL(ringback_sound_id, 0) AS ringback_id, "+
		"IFNULL(destination_id, 0) AS destination_id FROM ombu_ring_groups ORDER BY extension;")
	q("rgmembers", "SELECT m.ring_group_id AS ring_group_id, e.extension AS extension FROM ombu_ring_group_members m "+
		"JOIN ombu_extensions e ON e.extension_id = m.extension_id ORDER BY m.ring_group_id, e.extension;")
	q("queues", "SELECT q.queue_id AS id, q.extension AS extension, IFNULL(q.description, '') AS description, "+
		"(SELECT COUNT(*) FROM ombu_queue_members m WHERE m.queue_id = q.queue_id) AS members FROM ombu_queues q ORDER BY q.extension;")
	q("extensions", "SELECT extension_id AS id, extension AS number, IFNULL(name, '') AS name FROM ombu_extensions ORDER BY extension;")
	q("classes", "SELECT class_of_service_id AS id, cos AS name, IFNULL(description, '') AS description FROM ombu_classes_of_service ORDER BY class_of_service_id;")
	q("taken", "SELECT extension FROM (SELECT extension FROM ombu_extensions UNION SELECT extension FROM ombu_ring_groups UNION SELECT extension FROM ombu_queues) x "+
		"WHERE extension REGEXP '^81[0-9]{2}$';")
	if a.RingGroup != "" {
		shSection(&b, "rgprobe", `asterisk -rx "dialplan show `+a.RingGroup+`@cos-all-local"`)
	} else {
		shSection(&b, "rgprobe", "true")
	}
	q("intrusion", "SELECT intrusion_whitelist_id AS id, host, whitelist_enabled AS enabled FROM ombu_intrusion_whitelist;")
	q("firewall", "SELECT firewall_whitelist_id AS id, host, IFNULL(description, '') AS description FROM ombu_firewall_whitelist;")
	shSection(&b, "fwdirect", fwDirectScript)
	netSections(&b, a.ViciVoiceIP)
	// inactive is an answer (rc 3), and so is a missing systemctl (127); any other failure is an error
	shSection(&b, "firewalld", `o=$(systemctl is-active firewalld 2>/dev/null); rc=$?
if [ $rc -eq 127 ]; then echo inactive; elif [ $rc -eq 0 ] || [ $rc -eq 3 ]; then echo "$o"; else echo '`+sectionMark+`error firewalld'; fi`)
	shSection(&b, "ntp", "chronyc -n sources 2>/dev/null; true")
	shSection(&b, "ntpfile", "cat "+xorcomChronyFile+" 2>/dev/null; true")
	// no parsable count = no answer: 0 calls must never mean "unknown"
	shSection(&b, "calls", `if o=$(asterisk -rx "core show channels count" 2>/dev/null) && echo "$o" | grep -q 'active call'; then echo "$o"; else echo '`+sectionMark+`error calls'; fi`)
	peerSection(&b, "sip show peer", siteName("vicidial", a.Site))
	return b.String()
}

// ReadLinkPBXState reads the CompletePBX side of the link in one SSH session. Nothing is changed.
func ReadLinkPBXState(ctx context.Context, p Profile, sec Secrets, ask LinkAsk) (LinkPBXState, error) {
	if err := validAsk(ask.Site, []string{ask.ViciVoiceIP}, ask.RingGroup); err != nil {
		return LinkPBXState{}, err
	}
	out, err := SSHExec(ctx, p, sec.SSH, sec.SSHKey, "bash -s", strings.NewReader(linkStateScript(ask)))
	if err != nil {
		return LinkPBXState{}, fmt.Errorf("no se pudo leer el estado de la PBX: %w", err)
	}
	return parseLinkPBXState(out, ask)
}

func parseLinkPBXState(out string, ask LinkAsk) (LinkPBXState, error) {
	sec, err := splitSections(out)
	if err != nil {
		return LinkPBXState{}, err
	}
	if err := needSections(sec, "de la PBX (¿es una CompletePBX 5?)", "modules", "trunks", "ringgroups", "rgmembers", "queues", "extensions",
		"classes", "taken", "rgprobe", "intrusion", "firewall", "fwdirect", "addrs", "route", "firewalld", "ntp", "ntpfile", "calls", "peer"); err != nil {
		return LinkPBXState{}, err
	}
	st := LinkPBXState{Taken: map[string]bool{}}
	for _, r := range parseBatch(sec["modules"]) {
		st.HasCC = st.HasCC || r["name"] == "supervision"
	}
	st.Addrs, st.RouteSrc = allMatches(reInet, sec["addrs"]), firstMatch(reSrc, sec["route"])
	for _, r := range parseBatch(sec["trunks"]) {
		st.Trunks = append(st.Trunks, XTrunk{ID: atoiS(r["id"]), CosID: atoiS(r["cos"]), Description: r["description"], Tech: r["technology"], Host: r["host"], Peer: r["peer"]})
	}
	members := map[string][]string{}
	for _, r := range parseBatch(sec["rgmembers"]) {
		members[r["ring_group_id"]] = append(members[r["ring_group_id"]], r["extension"])
	}
	for _, r := range parseBatch(sec["ringgroups"]) {
		st.RingGroups = append(st.RingGroups, XRingGroup{ID: atoiS(r["id"]), Extension: r["extension"], Description: r["description"], Strategy: r["strategy"],
			RingTime: atoiS(r["ring_time"]), MusicGroupID: atoiS(r["music_group_id"]), RingbackID: atoiS(r["ringback_id"]),
			DestinationID: atoiS(r["destination_id"]), Members: members[r["id"]]})
	}
	for _, r := range parseBatch(sec["queues"]) {
		st.Queues = append(st.Queues, XQueue{ID: atoiS(r["id"]), Extension: r["extension"], Description: r["description"], Members: atoiS(r["members"])})
	}
	for _, r := range parseBatch(sec["extensions"]) {
		st.Extensions = append(st.Extensions, XExtension{ID: atoiS(r["id"]), Number: r["number"], Name: r["name"]})
	}
	for _, r := range parseBatch(sec["classes"]) {
		st.Classes = append(st.Classes, XClass{ID: atoiS(r["id"]), Name: r["name"], Description: r["description"]})
	}
	for _, r := range parseBatch(sec["taken"]) {
		st.Taken[r["extension"]] = true
	}
	st.RingGroupFree = ask.RingGroup != "" && strings.Contains(sec["rgprobe"], "There is no existence")
	for _, r := range parseBatch(sec["intrusion"]) {
		st.Intrusion = append(st.Intrusion, XWhite{ID: atoiS(r["id"]), Host: r["host"], Enabled: isYes(r["enabled"])})
	}
	for _, r := range parseBatch(sec["firewall"]) {
		st.Firewall = append(st.Firewall, XWhite{ID: atoiS(r["id"]), Host: r["host"], Description: r["description"], Enabled: true})
	}
	for _, r := range parseBatch(sec["fwdirect"]) { // host only: whose row it is cannot be told
		st.Firewall = append(st.Firewall, XWhite{Host: r["host"], Enabled: true})
	}
	st.FirewallOn = strings.TrimSpace(sec["firewalld"]) == "active"
	for _, line := range strings.Split(sec["ntp"], "\n") {
		if f := strings.Fields(line); len(f) >= 5 && (f[0][0] == '^' || f[0][0] == '#') && f[4] != "0" {
			st.NTPReachable++
		}
	}
	st.NTPFile = sec["ntpfile"]
	st.ActiveCalls = atoiS(firstMatch(reActiveCalls, sec["calls"]))
	st.Peer, st.PeerAddr = firstMatch(rePeerSt, sec["peer"]), firstMatch(rePeerIP, sec["peer"])
	return st, nil
}

var reExten = regexp.MustCompile(`(?m)^exten => ([^,\s]+),`)

// CarrierPatterns lists the distinct extension names (patterns or literals) a carrier dialplan defines, in order.
func CarrierPatterns(dialplan string) []string {
	var r []string
	seen := map[string]bool{}
	for _, n := range allMatches(reExten, dialplan) {
		if !seen[n] {
			seen[n] = true
			r = append(r, n)
		}
	}
	return r
}

// pat is a parsed Asterisk pattern: one character set per position, then an optional any-character tail.
type pat struct {
	sets      [][256]bool
	min       int
	unbounded bool
}

func parsePattern(p string) pat {
	var r pat
	lit := !strings.HasPrefix(p, "_")
	if !lit {
		p = p[1:]
	}
	add := func(f func(c byte) bool) {
		var s [256]bool
		for c := 0; c < 256; c++ {
			s[c] = f(byte(c))
		}
		r.sets = append(r.sets, s)
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch {
		case lit:
			add(func(x byte) bool { return x == c })
		case c == 'X':
			add(func(x byte) bool { return x >= '0' && x <= '9' })
		case c == 'Z':
			add(func(x byte) bool { return x >= '1' && x <= '9' })
		case c == 'N':
			add(func(x byte) bool { return x >= '2' && x <= '9' })
		case c == '.' || c == '!':
			r.unbounded = true
			r.min = len(r.sets)
			if c == '.' {
				r.min++
			}
			return r
		case c == '[':
			end := strings.IndexByte(p[i:], ']')
			if end < 0 {
				end = len(p) - i
			}
			set := p[i+1 : i+end]
			add(func(x byte) bool {
				for j := 0; j < len(set); j++ {
					if j+2 < len(set) && set[j+1] == '-' {
						if x >= set[j] && x <= set[j+2] {
							return true
						}
						j += 2
					} else if x == set[j] {
						return true
					}
				}
				return false
			})
			i += end
		default:
			add(func(x byte) bool { return x == c })
		}
	}
	r.min = len(r.sets)
	return r
}

// PatternsOverlap reports whether some dialed string matches both Asterisk patterns (X Z N [..] . ! or literal).
func PatternsOverlap(a, b string) bool {
	pa, pb := parsePattern(a), parsePattern(b)
	// a tail matches anything, so only the common prefix and the length ranges decide
	for i := 0; i < len(pa.sets) && i < len(pb.sets); i++ {
		hit := false
		for c := 0; c < 256 && !hit; c++ {
			hit = pa.sets[i][c] && pb.sets[i][c]
		}
		if !hit {
			return false
		}
	}
	maxA, maxB := len(pa.sets), len(pb.sets)
	if pa.unbounded {
		maxA = 1 << 30
	}
	if pb.unbounded {
		maxB = 1 << 30
	}
	return pa.min <= maxB && pb.min <= maxA
}
