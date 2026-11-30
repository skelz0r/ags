package locale

import "strings"

const Fallback = "en_US.UTF-8"

var variables = []string{"LC_ALL", "LC_CTYPE", "LANG"}

func UTF8(env []string) bool {
	values := map[string]string{}
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		values[name] = value
	}
	for _, name := range variables {
		if value := values[name]; value != "" {
			value = strings.ToUpper(value)
			return strings.Contains(value, "UTF-8") || strings.Contains(value, "UTF8")
		}
	}
	return false
}

func Ensure(env []string) []string {
	if UTF8(env) {
		return env
	}
	kept := env[:0:0]
	for _, kv := range env {
		if name, _, _ := strings.Cut(kv, "="); name != "LC_ALL" {
			kept = append(kept, kv)
		}
	}
	return append(kept, "LC_ALL="+Fallback)
}
