// Contract facts (.superpowers/sdd/.../vici-api-contract.md): every function but version needs source (>=2 chars) and auth;
// version runs before auth; flags are uppercase Y/N only; one reply may print NOTICE lines before SUCCESS or ERROR.
package pbx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// ErrDuplicateLead is add_lead refusing a phone already in the list.
var ErrDuplicateLead = errors.New("el teléfono ya existe en la lista")

// HopperRow is one lead waiting in a campaign's hopper; Order is its 1-based position.
type HopperRow struct {
	Order    int    `json:"order"`
	LeadID   int    `json:"leadId"`
	Priority int    `json:"priority"`
	Phone    string `json:"phone"`
	Status   string `json:"status"`
}

// ViciAPI talks to the ViciDial non_agent_api.php: one urlencoded POST per function.
type ViciAPI struct {
	base, user, pass string
	client           *http.Client // no timeout: the caller's ctx bounds each call
}

func NewViciAPI(base, user, pass string) *ViciAPI {
	return &ViciAPI{base: strings.TrimRight(base, "/"), user: user, pass: pass, client: &http.Client{}}
}

func hidePass(s, pass string) string {
	if pass == "" {
		return s
	}
	return strings.ReplaceAll(s, pass, "****")
}

// Call runs one API function and returns the trimmed reply; an "ERROR:" reply is an error.
func (a *ViciAPI) Call(ctx context.Context, function string, params [][2]string) (string, error) {
	body := []string{"source=xorcomtools", "user=" + url.QueryEscape(a.user), "pass=" + url.QueryEscape(a.pass), "function=" + url.QueryEscape(function)}
	for _, p := range params {
		body = append(body, url.QueryEscape(p[0])+"="+url.QueryEscape(p[1]))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+"/non_agent_api.php", strings.NewReader(strings.Join(body, "&")))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := a.client.Do(req)
	if err != nil {
		return "", errors.New(hidePass(err.Error(), a.pass))
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", errors.New(hidePass(err.Error(), a.pass))
	}
	text := strings.TrimSpace(string(b))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ViciDial: HTTP %d", resp.StatusCode)
	}
	for _, ln := range strings.Split(text, "\n") { // a NOTICE line may come before the ERROR line
		ln = strings.TrimSpace(ln)
		if !strings.HasPrefix(ln, "ERROR:") {
			continue
		}
		text = hidePass(ln, a.pass)
		if strings.Contains(text, "DUPLICATE") && function == "add_lead" {
			return "", fmt.Errorf("%w: ViciDial: %s", ErrDuplicateLead, text)
		}
		return "", errors.New("ViciDial: " + text)
	}
	return text, nil
}

// Version is the ViciDial version, e.g. "2.14-917a".
func (a *ViciAPI) Version(ctx context.Context) (string, error) {
	r, err := a.Call(ctx, "version", nil)
	if err != nil {
		return "", err
	}
	v, ok := strings.CutPrefix(r, "VERSION:")
	if !ok {
		return "", fmt.Errorf("ViciDial: respuesta inesperada a version: %q", hidePass(r, a.pass))
	}
	v, _, _ = strings.Cut(v, "|")
	return strings.TrimSpace(v), nil
}

func (a *ViciAPI) AddLead(ctx context.Context, listID, phone, firstName string) error {
	_, err := a.Call(ctx, "add_lead", [][2]string{{"phone_number", phone}, {"phone_code", "502"}, {"list_id", listID}, {"first_name", firstName}, {"duplicate_check", "DUPLIST"}})
	return err
}

// ResetLeads sets the leads back to NEW so the hopper dials them again, 1000 ids per call.
func (a *ViciAPI) ResetLeads(ctx context.Context, ids []int) error {
	for len(ids) > 0 {
		n := min(len(ids), 1000)
		s := make([]string, n)
		for i, id := range ids[:n] {
			s[i] = strconv.Itoa(id)
		}
		if _, err := a.Call(ctx, "batch_update_lead", [][2]string{{"lead_ids", strings.Join(s, ",")}, {"status", "NEW"}, {"reset_lead", "Y"}}); err != nil {
			return err
		}
		ids = ids[n:]
	}
	return nil
}

func (a *ViciAPI) SetRemoteAgent(ctx context.Context, userStart string, active bool) error {
	st := "INACTIVE"
	if active {
		st = "ACTIVE"
	}
	_, err := a.Call(ctx, "update_remote_agent", [][2]string{{"agent_user", userStart}, {"status", st}})
	if err != nil && strings.Contains(err.Error(), "NO UPDATES DEFINED") { // already in that status
		return nil
	}
	return err
}

// Hopper lists the campaign's hopper; the reply is tab-separated with a header line naming the columns.
func (a *ViciAPI) Hopper(ctx context.Context, campaign string) ([]HopperRow, error) {
	r, err := a.Call(ctx, "hopper_list", [][2]string{{"campaign_id", campaign}, {"header", "YES"}, {"stage", "tab"}})
	if err != nil && strings.Contains(err.Error(), "NO LEADS IN THE HOPPER") {
		return []HopperRow{}, nil
	}
	if err != nil {
		return nil, err
	}
	lines := strings.Split(r, "\n")
	col := map[string]int{}
	for i, h := range strings.Split(lines[0], "\t") {
		col[strings.TrimSpace(h)] = i
	}
	for _, need := range []string{"lead_id", "phone_number", "status", "priority"} {
		if _, ok := col[need]; !ok {
			return nil, fmt.Errorf("ViciDial: hopper_list sin la columna %s", need)
		}
	}
	var rows []HopperRow
	for _, ln := range lines[1:] {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		f := strings.Split(ln, "\t")
		get := func(n string) string {
			if col[n] < len(f) {
				return strings.TrimSpace(f[col[n]])
			}
			return ""
		}
		id, e1 := strconv.Atoi(get("lead_id"))
		pr, e2 := strconv.Atoi(get("priority"))
		if e1 != nil || e2 != nil {
			return nil, fmt.Errorf("ViciDial: fila del hopper ilegible: %q", ln)
		}
		rows = append(rows, HopperRow{Order: len(rows) + 1, LeadID: id, Priority: pr, Phone: get("phone_number"), Status: get("status")})
	}
	return rows, nil
}

func (a *ViciAPI) AddList(ctx context.Context, listID, name, campaign string) error {
	_, err := a.Call(ctx, "add_list", [][2]string{{"list_id", listID}, {"list_name", name}, {"campaign_id", campaign}, {"active", "N"}})
	return err
}

func (a *ViciAPI) SetListActive(ctx context.Context, listID string, active bool) error {
	return a.SetList(ctx, listID, active, "")
}

// SetList is update_list: active, and the campaign too when one is given.
func (a *ViciAPI) SetList(ctx context.Context, listID string, active bool, campaign string) error {
	v := "N"
	if active {
		v = "Y"
	}
	p := [][2]string{{"list_id", listID}, {"active", v}}
	if campaign != "" {
		p = append(p, [2]string{"campaign_id", campaign})
	}
	_, err := a.Call(ctx, "update_list", p)
	return err
}

func (a *ViciAPI) AddUser(ctx context.Context, user, pass, fullName string) error {
	_, err := a.Call(ctx, "add_user", [][2]string{{"agent_user", user}, {"agent_pass", pass}, {"agent_user_level", "4"}, {"agent_full_name", fullName}, {"agent_user_group", "ADMIN"}})
	if err != nil && len(pass) >= 4 { // add_user echoes agent_pass in its replies
		return errors.New(hidePass(err.Error(), pass))
	}
	return err
}

func (a *ViciAPI) DeleteUser(ctx context.Context, user string) error {
	_, err := a.Call(ctx, "update_user", [][2]string{{"agent_user", user}, {"delete_user", "Y"}})
	return err
}
