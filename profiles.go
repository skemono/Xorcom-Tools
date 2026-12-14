package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/skemono/Xorcom-Tools/pbx"
)

// ProfileService owns the profile store. The frontend never receives stored secrets.
type ProfileService struct {
	mu    sync.Mutex
	store *pbx.Store
}

type SecretFlags struct {
	API    bool `json:"api"`
	SSH    bool `json:"ssh"`
	SSHKey bool `json:"sshKey"`
	AMI    bool `json:"ami"`
}

type ProfileView struct {
	Profile pbx.Profile `json:"profile"`
	Has     SecretFlags `json:"has"`
}

type ViciSecretFlags struct {
	Web    bool `json:"web"`
	SSH    bool `json:"ssh"`
	SSHKey bool `json:"sshKey"`
}

type ViciView struct {
	Profile pbx.ViciProfile `json:"profile"`
	Has     ViciSecretFlags `json:"has"`
}

type ProfilesView struct {
	Active    string        `json:"active"`
	Profiles  []ProfileView `json:"profiles"`
	Vicis     []ViciView    `json:"vicis"`
	Recovered string        `json:"recovered"` // backup path of a corrupt profiles file, reported once
}

func NewProfileService() (*ProfileService, error) {
	path, err := pbx.DefaultPath()
	if err != nil {
		return nil, err
	}
	st, err := pbx.OpenStore(path)
	if err != nil {
		return nil, err
	}
	return &ProfileService{store: st}, nil
}

func (s *ProfileService) List() ProfilesView {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := ProfilesView{Active: s.store.ActiveID(), Profiles: []ProfileView{}, Vicis: []ViciView{}, Recovered: s.store.Recovered}
	s.store.Recovered = ""
	for _, p := range s.store.Profiles() {
		sec, _ := pbx.LoadSecrets(p.ID) // a keyring read failure just shows the secret as missing
		v.Profiles = append(v.Profiles, ProfileView{Profile: p, Has: SecretFlags{
			API: sec.API != "", SSH: sec.SSH != "", SSHKey: sec.SSHKey != "", AMI: sec.AMI != "",
		}})
	}
	for _, p := range s.store.Vicis() {
		sec, _ := pbx.LoadViciSecrets(p.ID)
		v.Vicis = append(v.Vicis, ViciView{Profile: p, Has: ViciSecretFlags{Web: sec.Web != "", SSH: sec.SSH != "", SSHKey: sec.SSHKey != ""}})
	}
	return v
}

// Save creates (empty ID) or updates a profile. Empty secret fields keep the stored secrets.
func (s *ProfileService) Save(p pbx.Profile, sec pbx.Secrets) (pbx.Profile, error) {
	p.Normalize()
	if err := pbx.Validate(p); err != nil {
		return pbx.Profile{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.store.Get(p.ID); ok {
		p.Vici = old.Vici // only linkPBX edits the link; a stale form must not undo it
	}
	saved, err := s.store.Put(p)
	if err != nil {
		return pbx.Profile{}, err
	}
	if err := pbx.StoreSecrets(saved.ID, sec); err != nil {
		return saved, fmt.Errorf("perfil guardado, pero no se pudo guardar la contraseña: %w", err)
	}
	return saved, nil
}

func (s *ProfileService) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.store.Delete(id); err != nil {
		return err
	}
	return pbx.DeleteSecrets(id)
}

func (s *ProfileService) SetActive(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.store.SetActive(id)
}

// NextFolio issues the work-order number for the run about to start.
func (s *ProfileService) NextFolio() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.store.NextFolio()
}

// active returns the active profile and its secrets for tools that act on the PBX over SSH.
func (s *ProfileService) active() (pbx.Profile, pbx.Secrets, error) {
	s.mu.Lock()
	p, ok := s.store.Get(s.store.ActiveID())
	s.mu.Unlock()
	if !ok {
		return pbx.Profile{}, pbx.Secrets{}, errors.New("no hay una PBX activa: elija una en el encabezado")
	}
	if !p.SSH.Enabled {
		return pbx.Profile{}, pbx.Secrets{}, errors.New("la PBX activa no tiene el canal SSH habilitado (F-01)")
	}
	sec, err := pbx.LoadSecrets(p.ID)
	if err != nil {
		return pbx.Profile{}, pbx.Secrets{}, fmt.Errorf("no se pudieron leer las contraseñas: %w", err)
	}
	return p, sec, nil
}

const portalTimeout = 60 * time.Second

// ApplyPortal runs the portal's own Apply with the profile's API credentials (F-01). It reloads
// the PBX with ALL outstanding portal changes; the UI only calls it after a two-step confirmation.
func (s *ProfileService) ApplyPortal() (string, error) {
	p, sec, err := s.active()
	if err != nil {
		return "", err
	}
	if !p.API.Enabled || sec.API == "" {
		return "", errors.New("falta la contraseña del portal: agréguela en F-01 (canal API)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), portalTimeout)
	defer cancel()
	msg, err := pbx.PortalApplyChanges(ctx, p, sec.API)
	if err != nil {
		return "", errors.New(pbx.Describe(err))
	}
	return msg, nil
}

// PendingPortalChanges reports whether a portal Apply would also push changes someone saved in the
// portal and never applied (the portal's own Apply banner).
func (s *ProfileService) PendingPortalChanges() (bool, error) {
	p, sec, err := s.active()
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), portalTimeout)
	defer cancel()
	pending, err := pbx.PortalPending(ctx, p, sec)
	if err != nil {
		return false, errors.New(pbx.Describe(err))
	}
	return pending, nil
}

// Test checks the saved profile's enabled channels (not unsaved form edits).
func (s *ProfileService) Test(id string) ([]pbx.ChannelResult, error) {
	s.mu.Lock()
	p, ok := s.store.Get(id)
	s.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("el perfil %q no existe", id)
	}
	sec, err := pbx.LoadSecrets(id)
	if err != nil {
		return nil, fmt.Errorf("no se pudieron leer las contraseñas: %w", err)
	}
	return pbx.Check(context.Background(), p, sec), nil
}

// TrustFingerprint pins the certificate ("api") or host key ("ssh") the user just accepted.
func (s *ProfileService) TrustFingerprint(id, channel, fingerprint string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.store.Get(id)
	if !ok {
		return fmt.Errorf("el perfil %q no existe", id)
	}
	switch channel {
	case "api":
		p.API.CertSHA256 = fingerprint
	case "ssh":
		p.SSH.HostKeySHA256 = fingerprint
	default:
		return errors.New("solo los canales API y SSH usan huellas")
	}
	_, err := s.store.Put(p)
	return err
}

// SaveVici creates (empty ID) or updates a ViciDial server. Empty secret fields keep the stored secrets.
func (s *ProfileService) SaveVici(v pbx.ViciProfile, sec pbx.ViciSecrets) (pbx.ViciProfile, error) {
	v.Normalize()
	if err := pbx.ValidateVici(v); err != nil {
		return pbx.ViciProfile{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	saved, err := s.store.PutVici(v)
	if err != nil {
		return pbx.ViciProfile{}, err
	}
	if err := pbx.StoreViciSecrets(saved.ID, sec); err != nil {
		return saved, fmt.Errorf("perfil guardado, pero no se pudo guardar la contraseña: %w", err)
	}
	return saved, nil
}

func (s *ProfileService) DeleteVici(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.store.DeleteVici(id); err != nil {
		return err
	}
	return pbx.DeleteViciSecrets(id)
}

// vici returns a ViciDial server and its secrets for the tools that act on it.
func (s *ProfileService) vici(id string) (pbx.ViciProfile, pbx.ViciSecrets, error) {
	s.mu.Lock()
	v, ok := s.store.GetVici(id)
	s.mu.Unlock()
	if !ok {
		return pbx.ViciProfile{}, pbx.ViciSecrets{}, fmt.Errorf("el ViciDial %q no existe", id)
	}
	sec, err := pbx.LoadViciSecrets(id)
	if err != nil {
		return pbx.ViciProfile{}, pbx.ViciSecrets{}, fmt.Errorf("no se pudieron leer las contraseñas: %w", err)
	}
	return v, sec, nil
}

// TestVici checks the saved server's web and SSH channels (not unsaved form edits).
func (s *ProfileService) TestVici(id string) ([]pbx.ChannelResult, error) {
	v, sec, err := s.vici(id)
	if err != nil {
		return nil, err
	}
	return pbx.ViciCheck(context.Background(), v, sec), nil
}

// TrustViciFingerprint pins the SSH host key the user just accepted.
func (s *ProfileService) TrustViciFingerprint(id, fingerprint string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.store.GetVici(id)
	if !ok {
		return fmt.Errorf("el ViciDial %q no existe", id)
	}
	v.SSH.HostKeySHA256 = fingerprint
	_, err := s.store.PutVici(v)
	return err
}

// vicis lists the saved ViciDial servers.
func (s *ProfileService) vicis() []pbx.ViciProfile {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]pbx.ViciProfile{}, s.store.Vicis()...)
}

// linkPBX links a PBX to a ViciDial server and stores both voice addresses in one locked section.
func (s *ProfileService) linkPBX(pbxID, viciID, pbxVoiceIP, viciVoiceIP string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.store.Link(pbxID, viciID, pbxVoiceIP, viciVoiceIP)
}

// unlinkPBX clears a PBX's saved link to its ViciDial (after Quitar).
func (s *ProfileService) unlinkPBX(pbxID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.store.Unlink(pbxID)
}
