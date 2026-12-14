package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/skemono/Xorcom-Tools/pbx"
)

func TestListRunChecks(t *testing.T) {
	cur := listTarget{profileID: "p1", viciID: "v1", site: "42"}
	for name, c := range map[string]struct {
		got  *listTarget
		want string
	}{
		"nil":       {nil, "no hay vista previa"},
		"other pbx": {&listTarget{"p2", "v1", "42"}, "no corresponde"},
		"other vic": {&listTarget{"p1", "v2", "42"}, "no corresponde"},
		"other sit": {&listTarget{"p1", "v1", "43"}, "no corresponde"},
		"same":      {&listTarget{"p1", "v1", "42"}, ""},
	} {
		err := cur.check(c.got)
		if (c.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := checkResetIDs([]int{1, 2, 3}, []int{1, 2, 3}); err != nil {
		t.Errorf("same ids: %v", err)
	}
	for _, now := range [][]int{{1, 2}, {1, 2, 3, 4}, {1, 2, 4}} {
		if err := checkResetIDs([]int{1, 2, 3}, now); err == nil || !strings.Contains(err.Error(), "la lista cambió desde la vista previa") {
			t.Errorf("%v must be refused: %v", now, err)
		}
	}
}

func TestListGate(t *testing.T) {
	s := &ViciListService{}
	s.load, s.reset = &loadRun{}, &resetRun{}
	if _, err := s.begin(); err != nil || s.load != nil || s.reset != nil {
		t.Fatalf("begin must clear the previews: %v", err)
	}
	s.load = &loadRun{}
	l, _, err := s.claim()
	if err != nil || l == nil || s.load != nil {
		t.Fatalf("claim takes the preview once: %v", err)
	}
	if _, err := s.begin(); err == nil || !strings.Contains(err.Error(), "en curso") {
		t.Errorf("preview while running: %v", err)
	}
	if _, _, err := s.claim(); err == nil {
		t.Error("second Apply must be refused")
	}
	s.release()
	if _, err := s.begin(); err != nil {
		t.Errorf("after release: %v", err)
	}
}

// A slow older preview that lands after a newer one must not replace it. The stores are guarded by the
// same generation check as keep() in F-04.
func TestListGenerationOnlyNewestWins(t *testing.T) {
	s := &ViciListService{}
	old, _ := s.begin()
	cur, _ := s.begin()
	if old == cur || s.gen != cur {
		t.Fatalf("begin must hand out a new generation: %d %d (%d)", old, cur, s.gen)
	}
}

func leads(n int) []pbx.Lead {
	var l []pbx.Lead
	for i := 0; i < n; i++ {
		l = append(l, pbx.Lead{Line: i + 2, Phone: fmt.Sprintf("5555%04d", i)})
	}
	return l
}

func TestApplyLoadLoop(t *testing.T) {
	var prog []int
	add := func(_ context.Context, l pbx.Lead) error {
		switch l.Line {
		case 3:
			return fmt.Errorf("%w: ViciDial: x", pbx.ErrDuplicateLead)
		case 4:
			return errors.New("ViciDial: ERROR boom")
		}
		return nil
	}
	res := runLoad(context.Background(), leads(60), add, func(n int) { prog = append(prog, n) })
	if res.Done != 58 || res.Already != 1 || len(res.Failed) != 1 || res.Failed[0].Line != 4 || res.Failed[0].Phone != "55550002" || !strings.Contains(res.Failed[0].Error, "boom") {
		t.Fatalf("%+v", res)
	}
	if fmt.Sprint(prog) != "[25 50]" {
		t.Errorf("progress every 25 rows: %v", prog)
	}
	// time runs out at the 3rd row: it and the rest are reported, nothing vanishes
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	res = runLoad(ctx, leads(5), func(c context.Context, _ pbx.Lead) error {
		if n++; n == 3 {
			cancel()
			return c.Err()
		}
		return nil
	}, func(int) {})
	if res.Done != 2 || len(res.Failed) != 3 || res.Failed[0].Line != 4 || !strings.Contains(res.Failed[2].Error, "no se ejecutó: se agotó el tiempo") {
		t.Fatalf("%+v", res)
	}
	if res.Done+res.Already+len(res.Failed) != 5 {
		t.Error("every row must be accounted for")
	}
}

func TestListStartNeedsHopper(t *testing.T) {
	var mu sync.Mutex
	var calls []url.Values
	hopper := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		mu.Lock()
		calls = append(calls, r.PostForm)
		mu.Unlock()
		switch r.PostForm.Get("function") {
		case "hopper_list":
			fmt.Fprint(w, hopper)
		default:
			fmt.Fprint(w, "SUCCESS: ok")
		}
	}))
	defer srv.Close()
	api := pbx.NewViciAPI(srv.URL, "api", "s3cret")
	hopper = "ERROR: hopper_list THERE ARE NO LEADS IN THE HOPPER FOR THIS CAMPAIGN: api|XCOM42"
	if _, err := startDialer(context.Background(), api, "XCOM42", "94201", func() (int, error) { return 7, nil }); err == nil || !strings.Contains(err.Error(), "No hay números en el hopper") {
		t.Fatalf("empty hopper: %v", err)
	}
	for _, c := range calls {
		if c.Get("function") == "update_remote_agent" {
			t.Fatal("an empty hopper must not start the agent")
		}
	}
	hopper = "order\tlead_id\tphone_number\tstatus\tpriority\n1\t7\t55551234\tNEW\t0"
	got, err := startDialer(context.Background(), api, "XCOM42", "94201", func() (int, error) { return 7, nil })
	if err != nil {
		t.Fatal(err)
	}
	if got.Folio != 7 || !strings.Contains(got.Message, "1 números") {
		t.Errorf("%+v", got)
	}
	last := calls[len(calls)-1]
	if last.Get("function") != "update_remote_agent" || last.Get("agent_user") != "94201" || last.Get("status") != "ACTIVE" {
		t.Errorf("%v", last)
	}
}

// F-05 finds the link by content on the saved servers when the profile has none (another machine made it).
func TestFirstLinked(t *testing.T) {
	ask := func(answers map[string]string) func(string) (string, bool, error) {
		return func(id string) (string, bool, error) {
			switch a := answers[id]; a {
			case "down":
				return "", false, errors.New("sin respuesta")
			case "":
				return "", false, nil
			default:
				return a, true, nil
			}
		}
	}
	if id, site, err := firstLinked([]string{"v1", "v2", "v3"}, ask(map[string]string{"v1": "down", "v2": "42", "v3": "43"})); err != nil || id != "v2" || site != "42" {
		t.Errorf("first match: %q %q %v", id, site, err)
	}
	if _, _, err := firstLinked([]string{"v1", "v2"}, ask(map[string]string{"v1": "down"})); err == nil || !strings.Contains(err.Error(), "sin respuesta") {
		t.Errorf("no match and a server down: the error says why: %v", err)
	}
	if _, _, err := firstLinked([]string{"v1"}, ask(nil)); !errors.Is(err, errNotLinked) {
		t.Errorf("no match: %v", err)
	}
	if _, _, err := firstLinked(nil, ask(nil)); !errors.Is(err, errNotLinked) {
		t.Errorf("no servers: %v", err)
	}
}

// A failed write after the folio was taken names the folio.
func TestDialerFailureNamesFolio(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.PostForm.Get("function") == "hopper_list" {
			fmt.Fprint(w, "order\tlead_id\tphone_number\tstatus\tpriority\n1\t7\t55551234\tNEW\t0")
			return
		}
		fmt.Fprint(w, "ERROR: update_remote_agent USER DOES NOT HAVE PERMISSION")
	}))
	defer srv.Close()
	api := pbx.NewViciAPI(srv.URL, "api", "s3cret")
	folio := func() (int, error) { return 7, nil }
	if _, err := startDialer(context.Background(), api, "XCOM42", "94201", folio); err == nil || !strings.HasPrefix(err.Error(), "folio 7: ") {
		t.Errorf("start: %v", err)
	}
	if _, err := stopDialer(context.Background(), api, "94201", folio); err == nil || !strings.HasPrefix(err.Error(), "folio 7: ") {
		t.Errorf("stop: %v", err)
	}
}
