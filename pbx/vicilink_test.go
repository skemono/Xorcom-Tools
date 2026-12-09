package pbx

import (
	"os"
	"strings"
	"testing"
)

func readRef(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

func carrierCfg() LinkConfig {
	c := DefaultLinkConfig()
	c.Site, c.PBXVoiceIP, c.ViciVoiceIP = "42", "10.0.0.2", "10.0.0.1"
	c.Members, c.CosID = []string{"2003"}, 10
	return c
}

func TestCarrierDialplanReference(t *testing.T) {
	c := carrierCfg()
	if got, want := CarrierDialplan(c), readRef(t, "vici_carrier_default.txt"); got != want {
		t.Errorf("dialplan differs:\n%s\nwant:\n%s", got, want)
	}
	if got, want := CarrierAccount(c), readRef(t, "vici_account_default.txt"); got != want {
		t.Errorf("account differs:\n%s\nwant:\n%s", got, want)
	}
}

func TestCarrierDialplanVariants(t *testing.T) {
	c := carrierCfg()
	c.AgentName = false
	d := CarrierDialplan(c)
	if strings.Contains(d, "f04cid42") || !strings.Contains(d, ",25,tTo)\nexten => _888842X.,n,Hangup()") {
		t.Errorf("AgentName=false:\n%s", d)
	}
	c = carrierCfg()
	c.NoAnswer = false
	if d := CarrierDialplan(c); strings.Contains(d, "hangup_handler_push") || strings.Contains(d, "f04na42") {
		t.Errorf("NoAnswer=false:\n%s", d)
	}
	c = carrierCfg()
	c.Audio = "le_llamaremos"
	want := "exten => _888842X.,n,GotoIf($[\"${DIALSTATUS}\"=\"ANSWER\"]?done)\nexten => _888842X.,n,Playback(le_llamaremos)\nexten => _888842X.,n(done),Hangup()\n"
	if d := CarrierDialplan(c); !strings.Contains(d, want) {
		t.Errorf("Audio:\n%s", d)
	}
	c = carrierCfg()
	c.Prefix = ""
	if d := CarrierDialplan(c); !strings.Contains(d, "exten => _942X.,1,") || !strings.Contains(d, "Dial(SIP/xorcom42/${EXTEN:3},25,tTo)") {
		t.Errorf("Prefix empty: %s", d)
	}
	c.Prefix = "0"
	if d := CarrierDialplan(c); !strings.Contains(d, "exten => _942X.,1,") || !strings.Contains(d, "Dial(SIP/xorcom42/0${EXTEN:3},25,tTo)") {
		t.Errorf("Prefix 0: %s", d)
	}
}

func variants() []LinkConfig {
	a := carrierCfg()
	b := carrierCfg()
	b.AgentName, b.NoAnswer, b.Prefix, b.RingTime = false, false, "", 60
	c := carrierCfg()
	c.Audio, c.Prefix, c.Site, c.PBXVoiceIP = "le_llamaremos", "0123", "17", "10.0.0.9"
	return []LinkConfig{a, b, c}
}

func TestParseCarrierRoundTrip(t *testing.T) {
	for i, c := range variants() {
		for _, crlf := range []bool{false, true} {
			acc, dp := CarrierAccount(c), CarrierDialplan(c)
			if crlf {
				acc, dp = strings.ReplaceAll(acc, "\n", "\r\n"), strings.ReplaceAll(dp, "\n", "\r\n")
			}
			g, ok := ParseCarrier(acc, dp)
			if !ok || g.Site != c.Site || g.PBXVoiceIP != c.PBXVoiceIP || g.Prefix != c.Prefix || g.RingTime != c.RingTime ||
				g.AgentName != c.AgentName || g.NoAnswer != c.NoAnswer || g.Audio != c.Audio {
				t.Errorf("variant %d crlf=%v: ok=%v got %+v", i, crlf, ok, g)
			}
		}
	}
}

func TestParseCarrierRejectsHandEdit(t *testing.T) {
	c := carrierCfg()
	dp := strings.Replace(CarrierDialplan(c), ",25,tTo)", ",30,tTo)", 1) // only the customer leg
	if _, ok := ParseCarrier(CarrierAccount(c), dp); ok {
		t.Error("hand-edited dialplan accepted")
	}
}

func TestLinkConfigValidate(t *testing.T) {
	rows := []struct {
		name string
		mod  func(*LinkConfig)
		want string
	}{
		{"site 9", func(c *LinkConfig) { c.Site = "9" }, "código de sitio"},
		{"site 100", func(c *LinkConfig) { c.Site = "100" }, "código de sitio"},
		{"site 4a", func(c *LinkConfig) { c.Site = "4a" }, "código de sitio"},
		{"pbx ip empty", func(c *LinkConfig) { c.PBXVoiceIP = "" }, "IP de voz de la PBX"},
		{"same ips", func(c *LinkConfig) { c.ViciVoiceIP = c.PBXVoiceIP }, "distintas"},
		{"no members", func(c *LinkConfig) { c.Members = nil }, "miembros"},
		{"ring 5", func(c *LinkConfig) { c.RingTime = 5 }, "timbre"},
		{"ring 121", func(c *LinkConfig) { c.RingTime = 121 }, "timbre"},
		{"moh+noanswer", func(c *LinkConfig) { c.MoH = true }, "con «Si nadie contesta» activo, mientras timbra debe sonar tono de llamada"},
		{"audio space", func(c *LinkConfig) { c.Audio = "a b" }, "audio"},
		{"audio w/o noanswer", func(c *LinkConfig) { c.Audio, c.NoAnswer = "x", false }, "solo se usa con «Si nadie contesta»"},
		{"lines 0", func(c *LinkConfig) { c.Lines = 0 }, "líneas"},
		{"lines 51", func(c *LinkConfig) { c.Lines = 51 }, "líneas"},
		{"delay 60", func(c *LinkConfig) { c.RecycleDelay = 60 }, "reciclaje"},
		{"max 11", func(c *LinkConfig) { c.RecycleMax = 11 }, "reciclaje"},
		{"calltime", func(c *LinkConfig) { c.CallTime = "9am 9pm" }, "horario"},
		{"prefix", func(c *LinkConfig) { c.Prefix = "9a" }, "prefijo"},
		{"cos 0", func(c *LinkConfig) { c.CosID = 0 }, "clase de servicio"},
		{"queue answers", func(c *LinkConfig) { c.Dest, c.Queue = "queue", "600" }, "la cola contesta al entrar"},
	}
	for _, r := range rows {
		c := carrierCfg()
		r.mod(&c)
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), r.want) {
			t.Errorf("%s: err=%v, want %q", r.name, err, r.want)
		}
	}
	if err := carrierCfg().Validate(); err != nil {
		t.Errorf("default valid config: %v", err)
	}
}
