package selector

import (
	"crypto/x509"
	"crypto/x509/pkix"
	"testing"
	"time"
)

func TestBodyHashesAndSize(t *testing.T) {
	resp := &Response{Body: []byte("hello\n")}
	for sel, want := range map[string]Value{
		"body.sha256": {"5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03", KindString},
		"body.md5":    {"b1946ac92492d2347c6235b4d2611184", KindString},
		"body.size":   {"6", KindNumber},
	} {
		got, ok, err := SelectValue(resp, sel)
		if err != nil || !ok || got != want {
			t.Errorf("%s = %+v %v %v, want %+v", sel, got, ok, err, want)
		}
		if err := Check(sel); err != nil {
			t.Errorf("Check(%s): %v", sel, err)
		}
	}
	// An empty body has a hash and a size too.
	if got, ok, _ := SelectValue(&Response{}, "body.size"); !ok || got.Text != "0" {
		t.Errorf("an empty body's size: %+v %v", got, ok)
	}
}

func TestCertificateFields(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	cert := &x509.Certificate{
		Subject:   pkix.Name{CommonName: "api.example.com", Organization: []string{"Example"}},
		Issuer:    pkix.Name{CommonName: "Example CA"},
		NotBefore: now.Add(-24 * time.Hour), NotAfter: now.Add(36 * time.Hour),
	}
	for field, want := range map[string]Value{
		"subject":   {"CN=api.example.com,O=Example", KindString},
		"issuer":    {"CN=Example CA", KindString},
		"notBefore": {"2026-12-23T12:00:00Z", KindString},
		"notAfter":  {"2026-12-26T00:00:00Z", KindString},
		"daysLeft":  {"1", KindNumber},
	} {
		got, ok, err := certificate(cert, field, now)
		if err != nil || !ok || got != want {
			t.Errorf("%s = %+v %v %v, want %+v", field, got, ok, err, want)
		}
		if err := Check("certificate." + field); err != nil {
			t.Errorf("Check: %v", err)
		}
	}
	// An expired certificate has days left below zero, from the moment it expires.
	for after, want := range map[time.Duration]string{time.Minute: "-1", 25 * time.Hour: "-2"} {
		if got, _, _ := certificate(cert, "daysLeft", cert.NotAfter.Add(after)); got.Text != want {
			t.Errorf("%s after expiry: %s days left, want %s", after, got.Text, want)
		}
	}
	// No TLS, no certificate: nothing there, which an assertion fails on.
	if _, ok, err := SelectValue(&Response{}, "certificate.daysLeft"); ok || err != nil {
		t.Errorf("no certificate: ok=%v err=%v", ok, err)
	}
	if err := Check("certificate.colour"); err == nil {
		t.Error("an unknown field was accepted")
	}
	if _, _, err := SelectValue(&Response{Cert: cert}, "certificate."); err == nil {
		t.Error("an empty field was accepted")
	}
}
