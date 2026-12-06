package symbols

import "strings"

// Base strips common broker suffixes (m, .pro, #, etc.) to a 6-letter pair when possible.
func Base(sym string) string {
	s := strings.ToUpper(strings.TrimSpace(sym))
	if s == "" {
		return s
	}
	// remove separators
	s = strings.ReplaceAll(s, ".", "")
	s = strings.ReplaceAll(s, "#", "")
	s = strings.ReplaceAll(s, "_", "")
	s = strings.ReplaceAll(s, "-", "")

	// known micro / suffix endings
	for _, suf := range []string{"MINI", "MICRO", "PRO", "ECN", "RAW", "STP", "M"} {
		if strings.HasSuffix(s, suf) && len(s) > len(suf)+5 {
			cand := strings.TrimSuffix(s, suf)
			if len(cand) >= 6 {
				return cand[:6]
			}
		}
	}
	if len(s) >= 6 {
		return s[:6]
	}
	return s
}

func Currencies(sym string) []string {
	b := Base(sym)
	if len(b) >= 6 {
		return []string{b[:3], b[3:6]}
	}
	return nil
}

// Index maps base -> broker symbol from a list of live symbols.
func Index(brokerSymbols []string) map[string]string {
	out := map[string]string{}
	for _, s := range brokerSymbols {
		b := Base(s)
		if b == "" {
			continue
		}
		if _, exists := out[b]; !exists {
			out[b] = s
		}
	}
	return out
}

func Resolve(index map[string]string, baseOrBroker string) string {
	if index == nil {
		return baseOrBroker
	}
	if v, ok := index[Base(baseOrBroker)]; ok {
		return v
	}
	if v, ok := index[baseOrBroker]; ok {
		return v
	}
	return baseOrBroker
}
