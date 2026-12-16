package service

import (
	"net/http/httptest"
	"testing"

	"github.com/wigy/qa-runner/internal/routing"
)

func TestAllowCertificate(t *testing.T) {
	reg, err := routing.NewRegistry("qa.example.com")
	if err != nil {
		t.Fatal(err)
	}
	al, err := reg.Allocate("d1", "app", "88ca9684b728e0b0c3d5a1f20e4c6b7a8d9e0f12")
	if err != nil {
		t.Fatal(err)
	}
	h := allowCertificate("qa.example.com", reg)
	for domain, want := range map[string]int{"qa.example.com": 200, al.Host: 200, "made-up.qa.example.com": 404, "example.org": 404, "": 404} {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest("GET", "/certificate?domain="+domain, nil))
		if rec.Code != want {
			t.Errorf("%q: %d, want %d", domain, rec.Code, want)
		}
	}
}
