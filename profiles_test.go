package main

import (
	"path/filepath"
	"testing"

	"github.com/skemono/Xorcom-Tools/pbx"
)

// Save with empty secrets never touches the OS keyring, so the service runs on a temp store.
func TestSaveKeepsStoredViciLink(t *testing.T) {
	st, err := pbx.OpenStore(filepath.Join(t.TempDir(), "profiles.json"))
	if err != nil {
		t.Fatal(err)
	}
	v, _ := st.PutVici(pbx.ViciProfile{Name: "V", Host: "10.0.0.1"})
	p, _ := st.Put(pbx.Profile{Name: "P", Host: "10.0.0.2"})
	if err := st.Link(p.ID, v.ID, "10.0.0.2", "10.0.0.1"); err != nil {
		t.Fatal(err)
	}
	svc := &ProfileService{store: st}
	stale := p // the form was opened before the link: Vici is empty
	stale.VoiceIP = "10.0.0.3"
	if _, err := svc.Save(stale, pbx.Secrets{}); err != nil {
		t.Fatal(err)
	}
	got, _ := st.Get(p.ID)
	if got.Vici != v.ID || got.VoiceIP != "10.0.0.3" {
		t.Fatalf("link must survive, voice IP must follow the form: %+v", got)
	}
}
