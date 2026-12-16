package source

import "strings"

// redact replaces every non-empty secret in s with "***". Multi-line secrets
// are replaced as a whole and also line by line, so partial echoes are hidden.
func redact(s string, secrets ...string) string {
	var all []string
	for _, sec := range secrets {
		sec = strings.TrimSpace(sec)
		if sec == "" {
			continue
		}
		all = append(all, sec)
		if strings.Contains(sec, "\n") {
			for _, line := range strings.Split(sec, "\n") {
				line = strings.TrimSpace(line)
				// Skip short lines such as PEM armor fragments' noise.
				if len(line) >= 8 && !strings.HasPrefix(line, "-----") {
					all = append(all, line)
				}
			}
		}
	}
	// Longest first so whole secrets win over their parts.
	for i := 1; i < len(all); i++ {
		for j := i; j > 0 && len(all[j]) > len(all[j-1]); j-- {
			all[j], all[j-1] = all[j-1], all[j]
		}
	}
	for _, sec := range all {
		s = strings.ReplaceAll(s, sec, "***")
	}
	return s
}
