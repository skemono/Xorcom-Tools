package pbx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// ErrViciAuth is the admin web refusing the user or password.
var ErrViciAuth = errors.New("el ViciDial rechazó el usuario o la contraseña web")

// reViciRefused finds the refusal sentence admin.php prints with status 200.
// It runs on the raw HTML so the tail stops at the closing tag; the uppercase phrase is case-sensitive.
var reViciRefused = regexp.MustCompile(`\b[A-Z][A-Z0-9_ ]* NOT (?:ADDED|MODIFIED|DELETED)[^<\n]{0,120}|(?i:you do not have permission)[^<\n]{0,120}`)

// ViciWeb drives the ViciDial admin web (admin.php) with HTTP Basic auth.
type ViciWeb struct {
	base, user, pass string
	client           *http.Client // no timeout: the caller's ctx bounds each call
}

func NewViciWeb(base, user, pass string) *ViciWeb {
	return &ViciWeb{base: strings.TrimRight(base, "/"), user: user, pass: pass, client: &http.Client{}}
}

func (w *ViciWeb) do(ctx context.Context, method, rawQuery, body string) (string, error) {
	u := w.base + "/admin.php"
	if rawQuery != "" {
		u += "?" + rawQuery
	}
	req, err := http.NewRequestWithContext(ctx, method, u, strings.NewReader(body))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(w.user, w.pass)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return "", errors.New(hidePass(err.Error(), w.pass))
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", errors.New(hidePass(err.Error(), w.pass))
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return "", ErrViciAuth
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ViciDial: HTTP %d", resp.StatusCode)
	}
	page := string(b)
	if m := reViciRefused.FindString(page); m != "" {
		return page, errors.New("ViciDial: " + hidePass(plainText(m), w.pass))
	}
	return page, nil
}

func encodeFields(f [][2]string) string {
	s := make([]string, len(f))
	for i, p := range f {
		s[i] = url.QueryEscape(p[0]) + "=" + url.QueryEscape(p[1])
	}
	return strings.Join(s, "&")
}

// Get loads admin.php with the query; the page is returned as is unless it carries a refusal.
func (w *ViciWeb) Get(ctx context.Context, query [][2]string) (string, error) {
	return w.do(ctx, http.MethodGet, encodeFields(query), "")
}

// Post submits the fields urlencoded in the given order.
func (w *ViciWeb) Post(ctx context.Context, fields [][2]string) (string, error) {
	return w.do(ctx, http.MethodPost, "", encodeFields(fields))
}
