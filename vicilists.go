package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/skemono/Xorcom-Tools/pbx"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// ViciListService is F-05: loads leads into the active PBX's ViciDial list, resets them, and starts or stops the dialer.
type ViciListService struct {
	profiles *ProfileService
	mu       sync.Mutex
	load     *loadRun
	reset    *resetRun
	running  bool // an Apply is in progress
}

// listTarget is what a preview is tied to.
type listTarget struct{ profileID, viciID, site string }

type loadRun struct {
	listTarget
	plan pbx.LoadPlan
}

type resetRun struct {
	listTarget
	statuses []string
	ids      []int
}

type CSVHead struct {
	Header    []string   `json:"header"`
	Sample    [][]string `json:"sample"`
	PhoneCol  int        `json:"phoneCol"` // -1: no column looks like phones
	Encoding  string     `json:"encoding"`
	Separator string     `json:"separator"`
}

type LoadPreview struct {
	Plan   pbx.LoadPlan `json:"plan"`
	ListID string       `json:"listId"`
}

type ResetPreview struct {
	Counts []pbx.StatusCount `json:"counts"`
	Total  int               `json:"total"`
}

type ItemFail struct {
	Line   int    `json:"line"`
	LeadID int    `json:"leadId"`
	Phone  string `json:"phone"`
	Error  string `json:"error"`
}

type ItemsResult struct {
	Folio   int        `json:"folio"`
	Done    int        `json:"done"`
	Already int        `json:"already"`
	Failed  []ItemFail `json:"failed"`
}

const (
	listReadTimeout  = 60 * time.Second
	listApplyTimeout = 30 * time.Minute // one add_lead call per row, 10 000 rows at most
	maxLeadCSV       = 8 << 20
	progressEvery    = 25
)

var (
	errListRunning = errors.New("hay un Aplicar en curso: espere a que termine")
	errNotLinked   = errors.New("Esta PBX no está enlazada a un ViciDial (F-04)")
	errListChanged = errors.New("la lista cambió desde la vista previa: vuelva a generarla")
)

// check refuses an Apply that would not run exactly what the user previewed.
func (cur listTarget) check(prev *listTarget) error {
	if prev == nil {
		return errors.New("no hay vista previa: genérela primero")
	}
	if *prev != cur {
		return errors.New("la vista previa no corresponde a la PBX, el ViciDial o el sitio actuales: genérela de nuevo")
	}
	return nil
}

// checkResetIDs: the leads to reset must be exactly the ones previewed.
func checkResetIDs(prev, now []int) error {
	if !slices.Equal(prev, now) {
		return errListChanged
	}
	return nil
}

// ---- target ----

type listCtx struct {
	p    pbx.Profile
	v    pbx.ViciProfile
	vsec pbx.ViciSecrets
	listTarget
}

func (c listCtx) listID() string   { return c.site + "001" }
func (c listCtx) campaign() string { return "XCOM" + c.site }
func (c listCtx) agent() string    { return "9" + c.site + "01" }

func (c listCtx) api() *pbx.ViciAPI {
	return pbx.NewViciAPI(c.v.WebBase(), c.v.Web.User, c.vsec.Web)
}

// target resolves the linked Vici and the site F-04 installed for the active PBX.
func (s *ViciListService) target(ctx context.Context) (listCtx, error) {
	p, _, err := s.profiles.active()
	if err != nil {
		return listCtx{}, err
	}
	if p.Vici == "" {
		return listCtx{}, errNotLinked
	}
	v, vsec, err := s.profiles.vici(p.Vici)
	if err != nil {
		return listCtx{}, err
	}
	rctx, cancel := context.WithTimeout(ctx, listReadTimeout)
	defer cancel()
	ip := ipOf(p.VoiceIP, p.Host)
	vs, err := pbx.ReadViciState(rctx, v, vsec, pbx.ViciAsk{PBXVoiceIP: ip})
	if err != nil {
		return listCtx{}, errors.New(pbx.Describe(err))
	}
	site, ok := pbx.LinkedSite(vs, ip)
	if !ok {
		return listCtx{}, errNotLinked
	}
	return listCtx{p: p, v: v, vsec: vsec, listTarget: listTarget{p.ID, v.ID, site}}, nil
}

// begin starts a preview: refused while an Apply runs; the previous previews are no longer applicable.
func (s *ViciListService) begin() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return errListRunning
	}
	s.load, s.reset = nil, nil
	return nil
}

func (s *ViciListService) release() {
	s.mu.Lock()
	s.running = false
	s.mu.Unlock()
}

func readLeadCSV(path string) (pbx.LeadCSV, error) {
	st, err := os.Stat(path)
	if err != nil {
		return pbx.LeadCSV{}, fmt.Errorf("no se pudo abrir el archivo: %v", err)
	}
	if st.Size() > maxLeadCSV {
		return pbx.LeadCSV{}, errors.New("el archivo pasa de 8 MB: no parece una lista de leads")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return pbx.LeadCSV{}, fmt.Errorf("no se pudo leer el archivo: %v", err)
	}
	return pbx.ParseLeadCSV(raw)
}

// ---- bound methods ----

func (s *ViciListService) Summary() (pbx.ListSummary, error) {
	t, err := s.target(context.Background())
	if err != nil {
		return pbx.ListSummary{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), listReadTimeout)
	defer cancel()
	sum, err := pbx.ReadListSummary(ctx, t.v, t.vsec, t.site)
	if err != nil {
		return pbx.ListSummary{}, errors.New(pbx.Describe(err))
	}
	sum.PBXName = t.p.Name
	return sum, nil
}

// PickCSV opens the native file dialog; "" means the user cancelled.
func (s *ViciListService) PickCSV() (string, error) {
	return application.Get().Dialog.OpenFile().
		SetTitle("Archivo CSV de leads").
		AddFilter("CSV (*.csv)", "*.csv").
		PromptForSingleSelection()
}

func (s *ViciListService) Columns(path string) (CSVHead, error) {
	c, err := readLeadCSV(path)
	if err != nil {
		return CSVHead{}, err
	}
	h := CSVHead{Header: c.Header, Sample: c.Rows[:min(3, len(c.Rows))], PhoneCol: -1, Encoding: c.Encoding, Separator: c.Separator}
	for col := range c.Header {
		ok := len(h.Sample) > 0
		for _, row := range h.Sample {
			if col >= len(row) {
				ok = false
				break
			}
			if _, good := pbx.NormalizePhone(row[col]); !good {
				ok = false
				break
			}
		}
		if ok {
			h.PhoneCol = col
			break
		}
	}
	return h, nil
}

func (s *ViciListService) PreviewLoad(path string, phoneCol, nameCol int) (LoadPreview, error) {
	if err := s.begin(); err != nil {
		return LoadPreview{}, err
	}
	c, err := readLeadCSV(path)
	if err != nil {
		return LoadPreview{}, err
	}
	if phoneCol < 0 || phoneCol >= len(c.Header) || nameCol >= len(c.Header) || nameCol == phoneCol {
		return LoadPreview{}, errors.New("elija la columna del teléfono y, si hay, la del nombre")
	}
	t, err := s.target(context.Background())
	if err != nil {
		return LoadPreview{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), listReadTimeout)
	defer cancel()
	existing, err := pbx.ListPhones(ctx, t.v, t.vsec, t.listID())
	if err != nil {
		return LoadPreview{}, errors.New(pbx.Describe(err))
	}
	plan := pbx.PlanLoad(c, phoneCol, nameCol, existing)
	s.mu.Lock()
	s.load = &loadRun{t.listTarget, plan}
	s.mu.Unlock()
	return LoadPreview{Plan: plan, ListID: t.listID()}, nil
}

// claim takes the stored previews for an Apply and marks the service busy until release.
func (s *ViciListService) claim() (*loadRun, *resetRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return nil, nil, errListRunning
	}
	s.running = true
	l, r := s.load, s.reset
	s.load, s.reset = nil, nil // claimed once: any refusal from here on needs a new preview
	return l, r, nil
}

func (s *ViciListService) ApplyLoad() (ItemsResult, error) {
	run, _, err := s.claim()
	if err != nil {
		return ItemsResult{}, err
	}
	defer s.release()
	t, err := s.target(context.Background())
	if err != nil {
		return ItemsResult{}, err
	}
	var prev *listTarget
	if run != nil {
		prev = &run.listTarget
	}
	if err := t.check(prev); err != nil {
		return ItemsResult{}, err
	}
	if len(run.plan.Valid) == 0 {
		return ItemsResult{}, errors.New("no hay teléfonos nuevos para cargar")
	}
	folio, err := s.profiles.NextFolio()
	if err != nil {
		return ItemsResult{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), listApplyTimeout)
	defer cancel()
	api, res := t.api(), ItemsResult{Folio: folio}
	for i, l := range run.plan.Valid {
		switch err := api.AddLead(ctx, t.listID(), l.Phone, l.Name); {
		case err == nil:
			res.Done++
		case errors.Is(err, pbx.ErrDuplicateLead):
			res.Already++
		case ctx.Err() != nil: // out of time: the rest did not run
			res.Failed = append(res.Failed, ItemFail{Line: l.Line, Phone: l.Phone, Error: "se agotó el tiempo"})
			return res, nil
		default:
			res.Failed = append(res.Failed, ItemFail{Line: l.Line, Phone: l.Phone, Error: err.Error()})
		}
		if (i+1)%progressEvery == 0 {
			application.Get().Event.Emit("vicilistas:avance", i+1)
		}
	}
	return res, nil
}

func (s *ViciListService) PreviewReset(statuses []string) (ResetPreview, error) {
	if err := s.begin(); err != nil {
		return ResetPreview{}, err
	}
	if len(statuses) == 0 {
		return ResetPreview{}, errors.New("elija al menos un estado")
	}
	t, err := s.target(context.Background())
	if err != nil {
		return ResetPreview{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), listReadTimeout)
	defer cancel()
	ids, err := pbx.LeadIDsByStatus(ctx, t.v, t.vsec, t.listID(), statuses)
	if err != nil {
		return ResetPreview{}, errors.New(pbx.Describe(err))
	}
	if len(ids) == 0 {
		return ResetPreview{}, errors.New("no hay leads con esos estados")
	}
	sum, err := pbx.ReadListSummary(ctx, t.v, t.vsec, t.site)
	if err != nil {
		return ResetPreview{}, errors.New(pbx.Describe(err))
	}
	pv := ResetPreview{Total: len(ids)}
	for _, c := range sum.Statuses {
		if slices.Contains(statuses, c.Status) {
			pv.Counts = append(pv.Counts, c)
		}
	}
	s.mu.Lock()
	s.reset = &resetRun{t.listTarget, statuses, ids}
	s.mu.Unlock()
	return pv, nil
}

func (s *ViciListService) ApplyReset() (ItemsResult, error) {
	_, run, err := s.claim()
	if err != nil {
		return ItemsResult{}, err
	}
	defer s.release()
	t, err := s.target(context.Background())
	if err != nil {
		return ItemsResult{}, err
	}
	var prev *listTarget
	if run != nil {
		prev = &run.listTarget
	}
	if err := t.check(prev); err != nil {
		return ItemsResult{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), listApplyTimeout)
	defer cancel()
	now, err := pbx.LeadIDsByStatus(ctx, t.v, t.vsec, t.listID(), run.statuses)
	if err != nil {
		return ItemsResult{}, errors.New(pbx.Describe(err))
	}
	if err := checkResetIDs(run.ids, now); err != nil {
		return ItemsResult{}, err
	}
	folio, err := s.profiles.NextFolio()
	if err != nil {
		return ItemsResult{}, err
	}
	res := ItemsResult{Folio: folio}
	// ponytail: one failure for the whole call; ResetLeads does not say which chunk broke
	if err := t.api().ResetLeads(ctx, now); err != nil {
		res.Failed = []ItemFail{{Error: err.Error()}}
		return res, nil
	}
	res.Done = len(now)
	return res, nil
}

func (s *ViciListService) Hopper() ([]pbx.HopperRow, error) {
	t, err := s.target(context.Background())
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), listReadTimeout)
	defer cancel()
	rows, err := t.api().Hopper(ctx, t.campaign())
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *ViciListService) Start() (string, error) {
	t, err := s.target(context.Background())
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), listReadTimeout)
	defer cancel()
	rows, err := t.api().Hopper(ctx, t.campaign())
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", errors.New("No hay números en el hopper: cargue o resetee leads")
	}
	if err := t.api().SetRemoteAgent(ctx, t.agent(), true); err != nil {
		return "", err
	}
	return fmt.Sprintf("Marcación iniciada: agente remoto %s activo con %d números en el hopper", t.agent(), len(rows)), nil
}

func (s *ViciListService) Stop() (string, error) {
	t, err := s.target(context.Background())
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), listReadTimeout)
	defer cancel()
	if err := t.api().SetRemoteAgent(ctx, t.agent(), false); err != nil {
		return "", err
	}
	return fmt.Sprintf("Marcación detenida: agente remoto %s inactivo", t.agent()), nil
}
