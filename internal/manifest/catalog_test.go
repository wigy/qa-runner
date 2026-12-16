package manifest

import (
	"errors"
	"strings"
	"testing"
)

func specWith(sc ...Sidecar) *Spec {
	return &Spec{Version: 1, Service: Service{Port: 80, Sidecars: sc}}
}

var testCatalog = MapCatalog{"postgres": {"16", "15"}}

func TestValidateAgainstOK(t *testing.T) {
	if err := specWith(Sidecar{Name: "db", Type: "postgres", Version: "16"}).ValidateAgainst(testCatalog); err != nil {
		t.Fatal(err)
	}
}

func TestValidateAgainstUnknownType(t *testing.T) {
	err := specWith(Sidecar{Name: "db", Type: "mysql", Version: "8"}).ValidateAgainst(testCatalog)
	if err == nil || !strings.Contains(err.Error(), `service.dependencies.sidecars[0].type: unknown sidecar type "mysql" (available: postgres)`) {
		t.Fatalf("got %v", err)
	}
	if !errors.Is(err, ErrUnavailableSidecar) || !errors.Is(err, ErrInvalid) {
		t.Errorf("sentinels not matched: %v", err)
	}
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Error("not a ValidationError")
	}
	err = specWith(Sidecar{Name: "db", Type: "sqlite", Version: "3"}).ValidateAgainst(testCatalog)
	if err == nil || !strings.Contains(err.Error(), "dependencies.embedded: [sqlite]") {
		t.Fatalf("got %v", err)
	}
	err = specWith(Sidecar{Name: "db", Type: "Postgres", Version: "16"}).ValidateAgainst(testCatalog)
	if err == nil {
		t.Error("type matching must be case-sensitive")
	}
}

func TestValidateAgainstUnknownVersion(t *testing.T) {
	err := specWith(Sidecar{Name: "db", Type: "postgres", Version: "9"}).ValidateAgainst(testCatalog)
	if err == nil || !strings.Contains(err.Error(), `service.dependencies.sidecars[0].version: version "9" of postgres is not available (available: 15, 16)`) {
		t.Fatalf("got %v", err)
	}
	if !errors.Is(err, ErrUnavailableSidecar) {
		t.Error("does not wrap ErrUnavailableSidecar")
	}
	if specWith(Sidecar{Name: "db", Type: "postgres", Version: "16.3"}).ValidateAgainst(testCatalog) == nil {
		t.Error("version match must be exact")
	}
}

func TestValidateAgainstMultipleProblems(t *testing.T) {
	err := specWith(
		Sidecar{Name: "a", Type: "mysql", Version: "8"},
		Sidecar{Name: "b", Type: "postgres", Version: "16"},
		Sidecar{Name: "c", Type: "postgres", Version: "1"},
	).ValidateAgainst(testCatalog)
	var ve *ValidationError
	if !errors.As(err, &ve) || len(ve.Problems) != 2 {
		t.Fatalf("got %v", err)
	}
	if !strings.Contains(err.Error(), "sidecars[0].type") || !strings.Contains(err.Error(), "sidecars[2].version") {
		t.Errorf("got %v", err)
	}
}

func TestValidateAgainstNoSidecars(t *testing.T) {
	if err := specWith().ValidateAgainst(MapCatalog{}); err != nil {
		t.Fatal(err)
	}
}

func TestValidateAgainstNilCatalog(t *testing.T) {
	if err := specWith().ValidateAgainst(nil); err == nil {
		t.Error("expected error")
	}
}
