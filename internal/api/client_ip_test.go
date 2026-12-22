package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientIP(t *testing.T) {
	cases := []struct {
		name      string
		forwarded []string
		trust     bool
		want      string
	}{
		{"sin proxy ignora la cabecera", []string{"1.2.3.4"}, false, "10.0.0.9"},
		{"una sola direccion", []string{"1.2.3.4"}, true, "1.2.3.4"},
		{"la que escribe el cliente no cuenta", []string{"9.9.9.9, 1.2.3.4"}, true, "1.2.3.4"},
		{"cabecera repetida", []string{"9.9.9.9", "1.2.3.4"}, true, "1.2.3.4"},
		{"ipv6", []string{"2001:db8::1"}, true, "2001:db8::1"},
		{"invalida usa la conexion", []string{"no-es-ip"}, true, "10.0.0.9"},
		{"ausente usa la conexion", nil, true, "10.0.0.9"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = "10.0.0.9:51000"
			for _, v := range tc.forwarded {
				r.Header.Add("X-Forwarded-For", v)
			}
			if got := clientIP(r, tc.trust); got != tc.want {
				t.Errorf("clientIP = %q, want %q", got, tc.want)
			}
		})
	}
}
