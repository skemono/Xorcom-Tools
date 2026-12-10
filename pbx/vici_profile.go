package pbx

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/zalando/go-keyring"
)

type ViciWebConfig struct {
	BaseURL string `json:"baseURL"`
	User    string `json:"user"`
}

// ViciProfile is a ViciDial server: its admin web/API and the SSH used to read its database.
type ViciProfile struct {
	ID      string        `json:"id"`
	Name    string        `json:"name"`
	Host    string        `json:"host"`
	VoiceIP string        `json:"voiceIP"`
	Web     ViciWebConfig `json:"web"`
	SSH     SSHConfig     `json:"ssh"`
}

func (v *ViciProfile) Normalize() {
	v.Name, v.Host, v.VoiceIP = strings.TrimSpace(v.Name), strings.TrimSpace(v.Host), strings.TrimSpace(v.VoiceIP)
	v.Web.BaseURL = strings.TrimRight(strings.TrimSpace(v.Web.BaseURL), "/")
	v.Web.User = strings.TrimSpace(v.Web.User)
	if v.SSH.Port == 0 {
		v.SSH.Port = 22
	}
}

// WebBase is the typed web URL, or http://<host>/vicidial.
func (v ViciProfile) WebBase() string {
	if v.Web.BaseURL != "" {
		return strings.TrimRight(v.Web.BaseURL, "/")
	}
	host := v.Host
	if strings.Contains(host, ":") { // bare IPv6
		host = "[" + host + "]"
	}
	return "http://" + host + "/vicidial"
}

// SSHTarget is the SSH view of the server, for the shared SSH helpers.
func (v ViciProfile) SSHTarget() Profile {
	return Profile{ID: "vici-" + v.ID, Name: v.Name, Host: v.Host, SSH: v.SSH}
}

// ValidateVici rejects servers the channels cannot use. Messages are shown to the user.
func ValidateVici(v ViciProfile) error {
	if err := validNameHost(v.Name, v.Host, v.VoiceIP); err != nil {
		return err
	}
	u, err := url.Parse(v.WebBase())
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return errors.New("la URL web del ViciDial debe empezar con http:// o https://")
	}
	if strings.TrimSpace(v.Web.User) == "" {
		return errors.New("falta el usuario web del ViciDial")
	}
	if !v.SSH.Enabled {
		return errors.New("el SSH del ViciDial es obligatorio")
	}
	if v.SSH.Port < 1 || v.SSH.Port > 65535 {
		return fmt.Errorf("puerto SSH inválido: %d", v.SSH.Port)
	}
	if strings.TrimSpace(v.SSH.User) == "" {
		return errors.New("falta el usuario SSH")
	}
	return nil
}

func (s *Store) Vicis() []ViciProfile { return append([]ViciProfile(nil), s.data.Vicis...) }

func (s *Store) GetVici(id string) (ViciProfile, bool) {
	if i := s.viciIndex(id); i >= 0 {
		return s.data.Vicis[i], true
	}
	return ViciProfile{}, false
}

// PutVici inserts (empty ID) or replaces a server and saves.
func (s *Store) PutVici(v ViciProfile) (ViciProfile, error) {
	v.Normalize()
	if v.ID == "" {
		v.ID = newID()
		s.data.Vicis = append(s.data.Vicis, v)
	} else {
		i := s.viciIndex(v.ID)
		if i < 0 {
			return ViciProfile{}, fmt.Errorf("el ViciDial %q no existe", v.ID)
		}
		s.data.Vicis[i] = v
	}
	return v, s.save()
}

// DeleteVici refuses while a PBX is linked to the server.
func (s *Store) DeleteVici(id string) error {
	i := s.viciIndex(id)
	if i < 0 {
		return fmt.Errorf("el ViciDial %q no existe", id)
	}
	for _, p := range s.data.Profiles {
		if p.Vici == id {
			return fmt.Errorf("el ViciDial %q está enlazado a la PBX %q: quite el enlace primero", s.data.Vicis[i].Name, p.Name)
		}
	}
	s.data.Vicis = append(s.data.Vicis[:i], s.data.Vicis[i+1:]...)
	return s.save()
}

// Link ties a PBX to a ViciDial server and sets both voice addresses with one save.
func (s *Store) Link(pbxID, viciID, pbxVoiceIP, viciVoiceIP string) error {
	pi, vi := s.index(pbxID), s.viciIndex(viciID)
	if pi < 0 {
		return fmt.Errorf("el perfil %q no existe", pbxID)
	}
	if vi < 0 {
		return fmt.Errorf("el ViciDial %q no existe", viciID)
	}
	for _, ip := range []string{pbxVoiceIP, viciVoiceIP} {
		if net.ParseIP(ip) == nil {
			return fmt.Errorf("la IP de voz %q no es una dirección IP válida", ip)
		}
	}
	oldP, oldV := s.data.Profiles[pi], s.data.Vicis[vi]
	s.data.Profiles[pi].Vici, s.data.Profiles[pi].VoiceIP, s.data.Vicis[vi].VoiceIP = viciID, pbxVoiceIP, viciVoiceIP
	if err := s.save(); err != nil {
		s.data.Profiles[pi], s.data.Vicis[vi] = oldP, oldV
		return err
	}
	return nil
}

func (s *Store) viciIndex(id string) int {
	for i, v := range s.data.Vicis {
		if v.ID == id {
			return i
		}
	}
	return -1
}

// ViciSecrets travel UI -> Go only. An empty field means "keep what is stored".
type ViciSecrets struct {
	Web    string `json:"web"`
	SSH    string `json:"ssh"`
	SSHKey string `json:"sshKey"` // passphrase of the SSH key file
}

var viciSecretKinds = []string{"web", "ssh", "sshkey"}

func (s *ViciSecrets) fields() []*string { return []*string{&s.Web, &s.SSH, &s.SSHKey} }

func LoadViciSecrets(id string) (ViciSecrets, error) {
	var s ViciSecrets
	for i, f := range s.fields() {
		v, err := keyring.Get(keyringService, "vici-"+id+"/"+viciSecretKinds[i])
		if err != nil && !errors.Is(err, keyring.ErrNotFound) {
			return s, err
		}
		*f = v
	}
	return s, nil
}

func StoreViciSecrets(id string, s ViciSecrets) error {
	for i, f := range s.fields() {
		if *f == "" {
			continue
		}
		if err := keyring.Set(keyringService, "vici-"+id+"/"+viciSecretKinds[i], *f); err != nil {
			return err
		}
	}
	return nil
}

func DeleteViciSecrets(id string) error {
	for _, kind := range viciSecretKinds {
		if err := keyring.Delete(keyringService, "vici-"+id+"/"+kind); err != nil && !errors.Is(err, keyring.ErrNotFound) {
			return err
		}
	}
	return nil
}

// ViciCheck probes the admin web and the SSH + database channels concurrently.
func ViciCheck(ctx context.Context, v ViciProfile, sec ViciSecrets) []ChannelResult {
	return runProbes(ctx, []probe{
		{"web", true, func(ctx context.Context) (string, error) {
			ver, err := NewViciAPI(v.WebBase(), v.Web.User, sec.Web).Version(ctx)
			if err != nil {
				return "", err
			}
			if _, err := NewViciWeb(v.WebBase(), v.Web.User, sec.Web).Get(ctx, nil); err != nil {
				return "", err
			}
			return "API " + ver + " · admin.php aceptado", nil
		}},
		{"ssh", v.SSH.Enabled, func(ctx context.Context) (string, error) {
			host, err := SSHRun(ctx, v.SSHTarget(), sec.SSH, sec.SSHKey, "uname -n")
			if err != nil {
				return "", err
			}
			if _, err := ViciMySQL(ctx, v, sec, "SELECT 1;"); err != nil {
				return "", err
			}
			return "sesión iniciada en " + strings.TrimSpace(host) + " · base asterisk accesible", nil
		}},
	})
}

// Unlink clears a PBX's link to its ViciDial server (after Quitar). Both voice addresses stay.
func (s *Store) Unlink(pbxID string) error {
	pi := s.index(pbxID)
	if pi < 0 {
		return fmt.Errorf("el perfil %q no existe", pbxID)
	}
	old := s.data.Profiles[pi]
	s.data.Profiles[pi].Vici = ""
	if err := s.save(); err != nil {
		s.data.Profiles[pi] = old
		return err
	}
	return nil
}
