// Package routing owns the mapping of deployments to subdomains and
// internal upstream addresses.
package routing

import (
	"strconv"
	"strings"
)

const (
	maxLabelLen  = 63
	shortHashLen = 12
	defaultSlug  = "app"
)

// Label builds the DNS label "<short-hash>-<project-slug>" for a deployment.
// n is the collision counter: n <= 1 adds no suffix, n >= 2 appends "-n".
// The slug is truncated so the whole label is at most 63 characters.
func Label(project, hash string, n int) string {
	hash = strings.ToLower(hash)
	if len(hash) > shortHashLen {
		hash = hash[:shortHashLen]
	}
	suffix := ""
	if n >= 2 {
		suffix = "-" + strconv.Itoa(n)
	}
	slug := slugify(project)
	if max := maxLabelLen - len(hash) - 1 - len(suffix); len(slug) > max {
		if max < 0 {
			max = 0
		}
		slug = strings.Trim(slug[:max], "-")
	}
	if slug == "" {
		// Fallback must still fit; "app" always fits with a 12-char hash.
		slug = defaultSlug
	}
	return hash + "-" + slug + suffix
}

// slugify lowercases s, turns each run of characters outside [a-z0-9] into a
// single '-', trims leading/trailing '-', and falls back to "app" if empty.
func slugify(s string) string {
	var b strings.Builder
	pendingDash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if pendingDash && b.Len() > 0 {
				b.WriteByte('-')
			}
			pendingDash = false
			b.WriteRune(r)
		} else {
			pendingDash = true
		}
	}
	if b.Len() == 0 {
		return defaultSlug
	}
	return b.String()
}
