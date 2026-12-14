package pbx

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
)

// queueAnswersOnEntry: a CompletePBX queue is assumed to answer the call on entry, which would defeat
// "Si nadie contesta" (the lead would be billed as answered). Refusing queue+NoAnswer is the safe default
// until the lab proves otherwise.
const queueAnswersOnEntry = true

// QueueAnswersOnEntry tells the sheet that a queue destination cannot be combined with "Si nadie contesta".
const QueueAnswersOnEntry = queueAnswersOnEntry

// LinkConfig holds the F-04 settings: the link between a CompletePBX and a ViciDial server.
type LinkConfig struct {
	ViciID       string   `json:"viciId"`
	Site         string   `json:"site"` // two-digit site code, 10-99
	PBXVoiceIP   string   `json:"pbxVoiceIp"`
	ViciVoiceIP  string   `json:"viciVoiceIp"`
	Dest         string   `json:"dest"` // "ringgroup" | "queue"
	Queue        string   `json:"queue"`
	RingGroup    string   `json:"ringGroup"`
	Members      []string `json:"members"`
	RingTime     int      `json:"ringTime"`
	MoH          bool     `json:"moh"`
	NoAnswer     bool     `json:"noAnswer"` // mark unanswered transfers SINAG in Vici
	Audio        string   `json:"audio"`    // played when nobody answers; needs NoAnswer
	RecycleDelay int      `json:"recycleDelay"`
	RecycleMax   int      `json:"recycleMax"`
	AgentName    bool     `json:"agentName"` // agent sees "Cliente <number>"
	Record       bool     `json:"record"`
	Lines        int      `json:"lines"`
	CallTime     string   `json:"callTime"`
	Prefix       string   `json:"prefix"`
	CosID        int      `json:"cosId"`
	Fail2ban     bool     `json:"fail2ban"`
	Firewall     bool     `json:"firewall"`
	NTP          bool     `json:"ntp"`
	// PBXName and ViciName are the profile names; the service fills them, they only go into object names.
	PBXName  string `json:"-"`
	ViciName string `json:"-"`
}

func DefaultLinkConfig() LinkConfig {
	return LinkConfig{
		Dest: "ringgroup", RingGroup: "8100", RingTime: 25, NoAnswer: true,
		RecycleDelay: 1800, RecycleMax: 3, AgentName: true, Lines: 1, CallTime: "9am-9pm", Prefix: "9", Fail2ban: true,
	}
}

var (
	reSite     = regexp.MustCompile(`^[1-9][0-9]$`)
	reExt      = regexp.MustCompile(`^[0-9]{2,6}$`)
	reRG       = regexp.MustCompile(`^[0-9]{3,6}$`)
	reAudio    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,50}$`)
	reCallTime = regexp.MustCompile(`^[A-Za-z0-9_-]{1,10}$`)
	rePrefix   = regexp.MustCompile(`^[0-9]{0,4}$`)
)

func isIPv4(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && ip.To4() != nil && !strings.Contains(s, ":")
}

// Validate checks every value that ends up in the dialplan, a shell command or the Vici database.
// Messages are shown to the user.
func (c LinkConfig) Validate() error {
	in := func(v, lo, hi int) bool { return v >= lo && v <= hi }
	switch {
	case !reSite.MatchString(c.Site):
		return errors.New("el código de sitio debe ser de dos dígitos, del 10 al 99")
	case !isIPv4(c.PBXVoiceIP):
		return errors.New("falta una IP de voz de la PBX válida (IPv4)")
	case !isIPv4(c.ViciVoiceIP):
		return errors.New("falta una IP de voz del ViciDial válida (IPv4)")
	case c.PBXVoiceIP == c.ViciVoiceIP:
		return errors.New("las IP de voz de la PBX y del ViciDial deben ser distintas")
	case c.Dest != "ringgroup" && c.Dest != "queue":
		return errors.New("el destino debe ser un grupo de timbrado o una cola")
	case c.Dest == "ringgroup" && !reRG.MatchString(c.RingGroup):
		return errors.New("el grupo de timbrado debe tener de 3 a 6 dígitos")
	case c.Dest == "ringgroup" && len(c.Members) == 0:
		return errors.New("el grupo de timbrado necesita miembros: agregue al menos una extensión")
	case c.Dest == "queue" && !reExt.MatchString(c.Queue):
		return errors.New("la cola debe tener de 2 a 6 dígitos")
	case c.Dest == "queue" && c.NoAnswer && queueAnswersOnEntry:
		return errors.New("la cola contesta al entrar: con «Si nadie contesta» use un grupo de timbrado")
	case !in(c.RingTime, 10, 120):
		return errors.New("el tiempo de timbre debe estar entre 10 y 120 segundos")
	case c.MoH && c.NoAnswer:
		return errors.New("con «Si nadie contesta» activo, mientras timbra debe sonar tono de llamada")
	case c.Audio != "" && !reAudio.MatchString(c.Audio):
		return errors.New("el audio solo admite letras sin tilde, números, _ y - (máx. 50)")
	case c.Audio != "" && !c.NoAnswer:
		return errors.New("el audio solo se usa con «Si nadie contesta»")
	case !in(c.Lines, 1, 50):
		return errors.New("las líneas deben estar entre 1 y 50")
	case !in(c.RecycleDelay, 120, 43199) || !in(c.RecycleMax, 1, 10):
		return errors.New("el reciclaje debe ser de 120 a 43 199 segundos y de 1 a 10 intentos")
	case !reCallTime.MatchString(c.CallTime):
		return errors.New("el horario de llamadas solo admite letras, números, _ y - (máx. 10)")
	case !rePrefix.MatchString(c.Prefix):
		return errors.New("el prefijo solo admite de 0 a 4 dígitos")
	case c.CosID < 1:
		return errors.New("falta la clase de servicio")
	}
	for _, m := range c.Members {
		if !reExt.MatchString(m) {
			return fmt.Errorf("el miembro «%s» debe tener de 2 a 6 dígitos", m)
		}
	}
	return nil
}

// carrierHostKey starts the account line that names the PBX in F-04's carrier.
// carrierProtocol is the carrier's protocol in admin.php: PJSIP on 5060 is ViciBox 13's default stack.
// carrierHostSQL reads, for any carrier, the line PJSIP matches incoming calls by: remote_hosts (PJSIP_WIZ) or
// an identify's match, as ViciDial's own examples write them ("remote_hosts = 10.10.10.15:5060").
const (
	carrierHostKey  = "remote_hosts="
	carrierProtocol = "PJSIP_WIZ"
	carrierHostSQL  = "IFNULL(REGEXP_SUBSTR(account_entry, '(?m)^[[:blank:]]*(remote_hosts|match)[[:blank:]]*=.*$'), '') AS host"
)

// carrierHost is the first host of a carrierHostSQL line, without port, mask or the rest of the list.
func carrierHost(line string) string {
	_, v, _ := strings.Cut(line, "=")
	v = strings.TrimSpace(v)
	if i := strings.IndexAny(v, ",:/ \t\r"); i >= 0 {
		v = v[:i]
	}
	return v
}

// CarrierAccount renders the account entry of the Vici carrier, a PJSIP_WIZ one: remote_hosts gives the
// endpoint a static contact (port 5060) and an identify, so the PBX's calls match it by IP, with no auth
// either way. c must be valid.
func CarrierAccount(c LinkConfig) string {
	return "[xorcom" + c.Site + "]\ntype=wizard\n" + carrierHostKey + c.PBXVoiceIP + "\nendpoint/context=trunkinbound\n" +
		"endpoint/disallow=all\nendpoint/allow=ulaw\nendpoint/direct_media=no\nendpoint/dtmf_mode=rfc4733\naor/qualify_frequency=60\n"
}

// CarrierDialplan renders the dialplan entry of the Vici carrier: the customer leg, the agent leg and the
// optional helper extensions. c must be valid.
func CarrierDialplan(c LinkConfig) string {
	s, rt := c.Site, strconv.Itoa(c.RingTime)
	const agi = "AGI(agi://127.0.0.1:4577/call_log)"
	var b strings.Builder
	l := func(ext, step, app string) { fmt.Fprintf(&b, "exten => %s,%s,%s\n", ext, step, app) }
	cust, agent := "_9"+s+"X.", "_8888"+s+"X."
	l(cust, "1", agi)
	l(cust, "n", "Dial(PJSIP/"+c.Prefix+"${EXTEN:3}@xorcom"+s+","+rt+",tTo)")
	l(cust, "n", "Hangup()")
	l(agent, "1", agi)
	if c.NoAnswer {
		l(agent, "n", "Set(CHANNEL(hangup_handler_push)=${CONTEXT},f04na"+s+",1)")
	}
	opts := "tTo"
	if c.AgentName {
		opts = "tTob(${CONTEXT}^f04cid" + s + "^1)"
	}
	l(agent, "n", "Dial(PJSIP/${EXTEN:6}@xorcom"+s+","+rt+","+opts+")")
	if c.Audio != "" {
		l(agent, "n", `GotoIf($["${DIALSTATUS}"="ANSWER"]?done)`)
		l(agent, "n", "Playback("+c.Audio+")")
		l(agent, "n(done)", "Hangup()")
	} else {
		l(agent, "n", "Hangup()")
	}
	if c.AgentName {
		// PJSIP builds the outgoing From from the callee channel's connected line, not its caller ID (lab, 969a);
		// the agent leg's own CALLERID(name) keeps the Vici's call code, which f04na reads the lead from
		l("f04cid"+s, "1", "Set(CONNECTEDLINE(name,i)=Cliente ${CONNECTEDLINE(num)})")
		l("f04cid"+s, "n", "Return()")
	}
	if c.NoAnswer {
		l("f04na"+s, "1", `GotoIf($["${DIALSTATUS}"="ANSWER"]?end)`)
		// admin.php strips ' and \ from dialplan_entry, so the SQL takes its strings as hex literals
		l("f04na"+s, "n", fmt.Sprintf(`System(mysql asterisk -e "UPDATE vicidial_list SET status=0x%X WHERE lead_id=${FILTER(0123456789,${CALLERID(name):-10})} AND list_id=%s001 AND status=0x%X")`, statusSINAG, s, "XFER"))
		l("f04na"+s, "n(end)", "Return()")
	}
	return b.String()
}

var (
	reAccSite  = regexp.MustCompile(`(?m)^\[xorcom([0-9]{2})\]$`)
	reAccHost  = regexp.MustCompile(`(?m)^` + carrierHostKey + `(.+)$`)
	reAgentDia = regexp.MustCompile(`(?m)^exten => _8888[0-9]{2}X\.,n,Dial\(.*,([0-9]+),tTo`)
	reCustDial = regexp.MustCompile(`(?m)^exten => _9[0-9]{2}X\.,n,Dial\(PJSIP/([0-9]*)\$\{EXTEN:3\}@xorcom[0-9]{2},`)
	reAudioPl  = regexp.MustCompile(`(?m)^exten => _8888[0-9]{2}X\.,n,Playback\((.+)\)$`)
)

func normalizeLines(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n") + "\n"
}

// ParseCarrier reads the settings back from an installed carrier. It pulls the values out, regenerates both
// texts and requires byte equality, so a hand-edited or foreign carrier gives false. Only Site, PBXVoiceIP,
// Prefix, RingTime, AgentName, NoAnswer and Audio are recovered.
func ParseCarrier(account, dialplan string) (LinkConfig, bool) {
	account, dialplan = normalizeLines(account), normalizeLines(dialplan)
	c := DefaultLinkConfig()
	m1, m2, m3 := reAccSite.FindStringSubmatch(account), reAccHost.FindStringSubmatch(account), reAgentDia.FindStringSubmatch(dialplan)
	if m1 == nil || m2 == nil || m3 == nil {
		return LinkConfig{}, false
	}
	c.Site, c.PBXVoiceIP = m1[1], m2[1]
	c.RingTime, _ = strconv.Atoi(m3[1])
	pm := reCustDial.FindStringSubmatch(dialplan)
	if pm == nil {
		return LinkConfig{}, false
	}
	c.Prefix = pm[1]
	c.AgentName = strings.Contains(dialplan, "f04cid")
	c.NoAnswer = strings.Contains(dialplan, "hangup_handler_push")
	if m := reAudioPl.FindStringSubmatch(dialplan); m != nil {
		c.Audio = m[1]
	}
	if !reSite.MatchString(c.Site) || !isIPv4(c.PBXVoiceIP) || !rePrefix.MatchString(c.Prefix) ||
		c.RingTime < 10 || c.RingTime > 120 || (c.Audio != "" && !reAudio.MatchString(c.Audio)) {
		return LinkConfig{}, false
	}
	if CarrierAccount(c) != account || CarrierDialplan(c) != dialplan {
		return LinkConfig{}, false
	}
	return c, true
}
