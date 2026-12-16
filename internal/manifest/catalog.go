package manifest

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Catalog lists the sidecar types and versions this server offers.
type Catalog interface {
	// Versions returns the available versions for a sidecar type, and false
	// if the type is unknown. Versions are concrete strings such as "15" and
	// "16"; manifests must match them exactly. Type names are lowercase and
	// case-sensitive.
	Versions(sidecarType string) ([]string, bool)
}

// ErrUnavailableSidecar is matched by errors from ValidateAgainst when a
// sidecar type or version is not offered.
var ErrUnavailableSidecar = errors.New("sidecar not available")

// typeLister is optionally implemented by a Catalog to name the available
// types in error messages.
type typeLister interface {
	Types() []string
}

func sortedStrings(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

// MapCatalog is a Catalog backed by a map from sidecar type to versions.
type MapCatalog map[string][]string

// Versions implements Catalog.
func (m MapCatalog) Versions(sidecarType string) ([]string, bool) {
	v, ok := m[sidecarType]
	return v, ok
}

// Types returns the sidecar types in the catalog.
func (m MapCatalog) Types() []string {
	var t []string
	for k := range m {
		t = append(t, k)
	}
	return t
}

// ValidateAgainst checks every sidecar against the catalog and reports all
// problems together. The returned error is a *ValidationError that matches
// both ErrInvalid and ErrUnavailableSidecar.
func (s *Spec) ValidateAgainst(c Catalog) error {
	if c == nil {
		return errors.New("sidecar catalog is not available")
	}
	var ps []Problem
	for i, sc := range s.Service.Sidecars {
		field := fmt.Sprintf("service.dependencies.sidecars[%d]", i)
		versions, ok := c.Versions(sc.Type)
		if !ok {
			msg := fmt.Sprintf("unknown sidecar type %q", sc.Type)
			if sc.Type == "sqlite" {
				msg += "; sqlite is not a sidecar, use dependencies.embedded: [sqlite]"
			} else if tl, ok := c.(typeLister); ok {
				msg += fmt.Sprintf(" (available: %s)", strings.Join(sortedStrings(tl.Types()), ", "))
			}
			ps = append(ps, Problem{Field: field + ".type", Message: msg})
			continue
		}
		found := false
		for _, v := range versions {
			if v == sc.Version {
				found = true
				break
			}
		}
		if !found {
			sorted := sortedStrings(versions)
			ps = append(ps, Problem{Field: field + ".version", Message: fmt.Sprintf(
				"version %q of %s is not available (available: %s)", sc.Version, sc.Type, strings.Join(sorted, ", "))})
		}
	}
	if len(ps) == 0 {
		return nil
	}
	return &ValidationError{Problems: ps, unavailable: true}
}
