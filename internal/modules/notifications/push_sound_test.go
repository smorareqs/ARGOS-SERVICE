package notifications

import "testing"

func TestPushSound(t *testing.T) {
	for _, c := range []struct {
		key, channel, android string
		ios                   any
	}{
		{"", "argos_argos", "argos", "argos.wav"},
		{"campana", "argos_campana", "campana", "campana.wav"},
		{"system", "argos_default", "default", "default"},
		{"silent", "argos_silent", "", nil},
	} {
		a := androidNotification(c.key)
		if a["channel_id"] != c.channel || a["sound"] != c.android {
			t.Errorf("%q android: %v", c.key, a)
		}
		if got := apsSound(c.key)["sound"]; got != c.ios {
			t.Errorf("%q ios: %v", c.key, got)
		}
	}
}
