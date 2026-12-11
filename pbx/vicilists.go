package pbx

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var (
	reSciPhone = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?[eE]\+?[0-9]+$`)
	reStatus   = regexp.MustCompile(`^[A-Z0-9]{1,6}$`)
	rePhoneCut = strings.NewReplacer(" ", "", ".", "", "-", "", "(", "", ")", "")
)

// NormalizePhone returns the 8-digit Guatemalan number (first digit 2 to 7) hidden in s: spaces . - ( ) and a
// +502/502 prefix are dropped, and Excel's scientific notation ("5.5551234E+07") is expanded.
func NormalizePhone(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if reSciPhone.MatchString(s) {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || f != float64(int64(f)) {
			return "", false
		}
		mant, _, _ := strings.Cut(strings.ToLower(s), "e")
		res := strconv.FormatInt(int64(f), 10)
		// "5.56E+07" is 55600000: only a mantissa whose digits are all the number's digits is a real phone
		if len(strings.Replace(mant, ".", "", 1)) != len(res) {
			return "", false
		}
		s = res
	}
	s = strings.TrimPrefix(rePhoneCut.Replace(s), "+")
	if len(s) == 11 && strings.HasPrefix(s, "502") {
		s = s[3:]
	}
	if len(s) != 8 || !reDigits.MatchString(s) || s[0] < '2' || s[0] > '7' {
		return "", false
	}
	return s, true
}

// CleanLeadName keeps printable characters, collapses blanks and cuts at 30 runes.
func CleanLeadName(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsPrint(r):
			return -1
		}
		return r
	}, s)
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > 30 {
		r = r[:30]
	}
	return strings.TrimSpace(string(r))
}

type LeadCSV struct {
	Encoding  string     `json:"encoding"`
	Separator string     `json:"separator"`
	Header    []string   `json:"header"`
	Rows      [][]string `json:"rows"`
	Lines     []int      `json:"lines"` // the file's line number of each row
}

// ParseLeadCSV reads a leads file: the first row is the header; blank lines are skipped but keep their numbers.
func ParseLeadCSV(raw []byte) (LeadCSV, error) {
	text, enc := decodeText(raw)
	sep, name := detectSeparator(text)
	c := LeadCSV{Encoding: enc, Separator: name}
	r := csv.NewReader(strings.NewReader(text))
	r.Comma, r.FieldsPerRecord, r.LazyQuotes = sep, -1, true
	for {
		fields, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return LeadCSV{}, fmt.Errorf("no se pudo leer el CSV: %v", err)
		}
		if strings.TrimSpace(strings.Join(fields, "")) == "" {
			continue
		}
		if c.Header == nil {
			c.Header = fields
			continue
		}
		if len(c.Rows) == maxPinRows {
			return LeadCSV{}, fmt.Errorf("el archivo tiene más de %d filas", maxPinRows)
		}
		line, _ := r.FieldPos(0)
		c.Rows, c.Lines = append(c.Rows, fields), append(c.Lines, line)
	}
	if c.Header == nil {
		return LeadCSV{}, errors.New("el archivo está vacío")
	}
	return c, nil
}

type Lead struct {
	Line  int    `json:"line"`
	Phone string `json:"phone"`
	Name  string `json:"name"`
}

type LoadPlan struct {
	Valid     []Lead `json:"valid"`
	DupInFile []int  `json:"dupInFile"` // lines repeating an earlier number of the file
	InList    []int  `json:"inList"`    // lines whose number is already in the list
	Invalid   []int  `json:"invalid"`
}

// PlanLoad sorts every row by its phone cell; nameCol -1 means no name column.
func PlanLoad(c LeadCSV, phoneCol, nameCol int, existing map[string]bool) LoadPlan {
	var p LoadPlan
	seen := map[string]bool{}
	cell := func(row []string, i int) string {
		if i >= 0 && i < len(row) {
			return row[i]
		}
		return ""
	}
	for i, row := range c.Rows {
		line := c.Lines[i]
		ph, ok := NormalizePhone(cell(row, phoneCol))
		switch {
		case !ok:
			p.Invalid = append(p.Invalid, line)
		case seen[ph]:
			p.DupInFile = append(p.DupInFile, line)
		case existing[ph]:
			seen[ph] = true
			p.InList = append(p.InList, line)
		default:
			seen[ph] = true
			p.Valid = append(p.Valid, Lead{Line: line, Phone: ph, Name: CleanLeadName(cell(row, nameCol))})
		}
	}
	return p
}

type StatusCount struct {
	Status string `json:"status"`
	Count  int    `json:"count"`
}

type ListSummary struct {
	Site        string        `json:"site"`
	Campaign    string        `json:"campaign"`
	ListID      string        `json:"listId"`
	PBXName     string        `json:"pbxName"`
	Statuses    []StatusCount `json:"statuses"`
	Total       int           `json:"total"`
	Hopper      int           `json:"hopper"`
	LiveCalls   int           `json:"liveCalls"`
	AgentActive bool          `json:"agentActive"`
}

// ReadListSummary reads, in one SSH session, what F-05 shows for the site's campaign XCOM<S>, list <S>001 and
// remote agent 9<S>01.
func ReadListSummary(ctx context.Context, v ViciProfile, sec ViciSecrets, site string) (ListSummary, error) {
	if !reSiteCode.MatchString(site) {
		return ListSummary{}, fmt.Errorf("sitio inválido «%s»", site)
	}
	s := ListSummary{Site: site, Campaign: "XCOM" + site, ListID: site + "001"}
	var b strings.Builder
	q := func(name, sql string) { sqlSectionDB(&b, "asterisk", name, sql) }
	q("statuses", "SELECT IFNULL(status, '') AS status, COUNT(*) AS n FROM vicidial_list WHERE list_id = '"+s.ListID+"' GROUP BY status ORDER BY status;")
	q("hopper", "SELECT COUNT(*) AS n FROM vicidial_hopper WHERE campaign_id = '"+s.Campaign+"';")
	q("live", "SELECT COUNT(*) AS n FROM vicidial_auto_calls WHERE campaign_id = '"+s.Campaign+"';")
	q("agent", "SELECT IFNULL(status, '') AS status FROM vicidial_remote_agents WHERE user_start = '9"+site+"01';")
	out, err := SSHExec(ctx, v.SSHTarget(), sec.SSH, sec.SSHKey, "bash -s", strings.NewReader(b.String()))
	if err != nil {
		return ListSummary{}, fmt.Errorf("no se pudo leer la lista del ViciDial: %w", err)
	}
	secs, err := splitSections(out)
	if err != nil {
		return ListSummary{}, err
	}
	if err := needSections(secs, "del ViciDial", "statuses", "hopper", "live", "agent"); err != nil {
		return ListSummary{}, err
	}
	for _, r := range parseBatch(secs["statuses"]) {
		n := atoiS(r["n"])
		s.Statuses = append(s.Statuses, StatusCount{r["status"], n})
		s.Total += n
	}
	if r := parseBatch(secs["hopper"]); len(r) == 1 {
		s.Hopper = atoiS(r[0]["n"])
	}
	if r := parseBatch(secs["live"]); len(r) == 1 {
		s.LiveCalls = atoiS(r[0]["n"])
	}
	if r := parseBatch(secs["agent"]); len(r) == 1 {
		s.AgentActive = r[0]["status"] == "ACTIVE"
	}
	return s, nil
}

// LinkedSiteOf finds the site of the F-04 carrier whose host is this PBX with one slim query, not the whole
// state read: F-05 must work (Stop above all) even when an unrelated part of the server does not answer.
func LinkedSiteOf(ctx context.Context, v ViciProfile, sec ViciSecrets, pbxVoiceIP string) (string, bool, error) {
	rows, err := ViciMySQL(ctx, v, sec, "SELECT carrier_id, carrier_name, IFNULL(carrier_description, '') AS carrier_description, "+
		"IFNULL(REGEXP_SUBSTR(account_entry, '(?m)^"+carrierHostKey+".*$'), '') AS host FROM vicidial_server_carriers WHERE carrier_description = '"+ViciCarrierDesc+"';")
	if err != nil {
		return "", false, err
	}
	var vs ViciState
	for _, r := range rows {
		vs.Carriers = append(vs.Carriers, ViciCarrier{ID: r["carrier_id"], Name: r["carrier_name"], Description: r["carrier_description"],
			Host: strings.TrimRight(strings.TrimPrefix(r["host"], carrierHostKey), "\r")})
	}
	site, ok := LinkedSite(vs, pbxVoiceIP)
	return site, ok, nil
}

// ListPhones is the set of phone numbers already in the list.
func ListPhones(ctx context.Context, v ViciProfile, sec ViciSecrets, listID string) (map[string]bool, error) {
	if !reDigits.MatchString(listID) || len(listID) > 12 {
		return nil, fmt.Errorf("lista inválida «%s»", listID)
	}
	rows, err := ViciMySQL(ctx, v, sec, "SELECT phone_number FROM vicidial_list WHERE list_id = '"+listID+"';")
	if err != nil {
		return nil, err
	}
	m := make(map[string]bool, len(rows))
	for _, r := range rows {
		m[r["phone_number"]] = true
	}
	return m, nil
}

// LeadIDsByStatus lists the list's lead ids in order; nil or empty statuses means every lead (NULL status too).
func LeadIDsByStatus(ctx context.Context, v ViciProfile, sec ViciSecrets, listID string, statuses []string) ([]int, error) {
	if !reDigits.MatchString(listID) || len(listID) > 12 {
		return nil, fmt.Errorf("lista inválida «%s»", listID)
	}
	sql := "SELECT lead_id FROM vicidial_list WHERE list_id = '" + listID + "'"
	if len(statuses) > 0 {
		q := make([]string, len(statuses))
		for i, st := range statuses {
			if !reStatus.MatchString(st) {
				return nil, fmt.Errorf("estado inválido «%s»", st)
			}
			q[i] = "'" + st + "'"
		}
		sql += " AND status IN (" + strings.Join(q, ",") + ")"
	}
	rows, err := ViciMySQL(ctx, v, sec, sql+" ORDER BY lead_id;")
	if err != nil {
		return nil, err
	}
	ids := make([]int, len(rows))
	for i, r := range rows {
		ids[i] = atoiS(r["lead_id"])
	}
	return ids, nil
}
